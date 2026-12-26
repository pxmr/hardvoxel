#!/usr/bin/env bash
set -euo pipefail

# Real Debian 13 VM install/upgrade test.
#
# Boots a disposable Debian 13 cloud image with QEMU/KVM and cloud-init,
# installs Hardvoxel with systemd units and Caddy (internal CA profile),
# deploys an app with a secret, upgrades, forces a failed upgrade to exercise
# rollback, then uninstalls and purges.
#
# Usage:
#   test/vm/run.sh [--keep]
#
# Environment:
#   HARDVOXEL_CLI              hardvoxel binary (default: dist/hardvoxel)
#   HARDVOXEL_DAEMON           hardvoxel-daemon binary (default: dist/hardvoxel-daemon)
#   HARDVOXEL_VM_CACHE         cloud image cache (default: ~/.cache/hardvoxel-vm)
#   HARDVOXEL_VM_IMAGE         existing Debian 13 genericcloud qcow2 (skips download)
#   HARDVOXEL_VM_VERSION_A     version passed to the fresh install (default: CLI version)
#   HARDVOXEL_VM_VERSION_B     version passed to the upgrade (default: <A>-upgrade)
#   HARDVOXEL_VM_ACCEL         kvm or tcg (default: kvm)
#   HARDVOXEL_VM_MEM           guest memory in MiB (default: 4096)
#   HARDVOXEL_VM_CPUS          guest vCPUs (default: 2)
#   HARDVOXEL_VM_DISK_SIZE     overlay disk size (default: 10G)
#   HARDVOXEL_VM_SSH_PORT      localhost SSH port (default: random free port)
#   HARDVOXEL_VM_BOOT_TIMEOUT  seconds to wait for SSH (default: 240)
#   HARDVOXEL_VM_KEEP=1        keep the VM and working directory after the test

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
source "$ROOT/test/lib.sh"

usage() {
  cat <<'EOF'
Usage: test/vm/run.sh [--keep]

Boots a disposable Debian 13 VM with QEMU/KVM, installs Hardvoxel,
deploys an app with a secret, upgrades, tests failed-upgrade rollback,
and uninstalls.

  --keep    keep the VM and working directory; prints the SSH command

Environment: see the header of test/vm/run.sh.
EOF
}

KEEP="${HARDVOXEL_VM_KEEP:-0}"
while (($#)); do
  case "$1" in
    --keep)
      KEEP=1
      shift
      ;;
    -h | --help)
      usage
      exit 0
      ;;
    *)
      die "unknown argument: $1"
      ;;
  esac
done

need() {
  command -v "$1" >/dev/null 2>&1 || die "missing required command: $1"
}

for cmd in qemu-system-x86_64 qemu-img mkfs.vfat mcopy curl ssh ssh-keygen sha512sum tar ss timeout; do
  need "$cmd"
done

[[ "$(uname -m)" == "x86_64" ]] || die "test/vm is x86_64 only"
ACCEL="${HARDVOXEL_VM_ACCEL:-kvm}"
if [[ "$ACCEL" == "kvm" ]]; then
  [[ -r /dev/kvm && -w /dev/kvm ]] ||
    die "/dev/kvm is not accessible; add your user to the kvm group or set HARDVOXEL_VM_ACCEL=tcg"
elif [[ "$ACCEL" != "tcg" ]]; then
  die "HARDVOXEL_VM_ACCEL must be kvm or tcg"
fi

CLI="${HARDVOXEL_CLI:-$ROOT/dist/hardvoxel}"
DAEMON="${HARDVOXEL_DAEMON:-$ROOT/dist/hardvoxel-daemon}"
if [[ ! -x "$CLI" || ! -x "$DAEMON" ]]; then
  command -v make >/dev/null 2>&1 || die "make is required to build the binaries"
  log "Building Hardvoxel binaries"
  make -C "$ROOT" build
fi
VERSION_A="${HARDVOXEL_VM_VERSION_A:-$("$CLI" version)}"
VERSION_B="${HARDVOXEL_VM_VERSION_B:-${VERSION_A}-upgrade}"
[[ "$VERSION_A" =~ ^v?[A-Za-z0-9._-]+$ ]] || die "invalid HARDVOXEL_VM_VERSION_A: $VERSION_A"
[[ "$VERSION_B" =~ ^v?[A-Za-z0-9._-]+$ ]] || die "invalid HARDVOXEL_VM_VERSION_B: $VERSION_B"
[[ "$VERSION_B" != "$VERSION_A" ]] || die "HARDVOXEL_VM_VERSION_B must differ from HARDVOXEL_VM_VERSION_A"

IMAGE_PATH="${HARDVOXEL_VM_IMAGE:-}"
if [[ -z "$IMAGE_PATH" ]]; then
  CACHE="${HARDVOXEL_VM_CACHE:-${XDG_CACHE_HOME:-$HOME/.cache}/hardvoxel-vm}"
  mkdir -p "$CACHE"
  IMAGE_PATH="$CACHE/debian-13-genericcloud-amd64.qcow2"
  SUMS="$CACHE/SHA512SUMS"
  BASE_URL="https://cloud.debian.org/images/cloud/trixie/latest"
  fetch_sums() {
    log "Fetching Debian 13 checksums"
    download "$BASE_URL/SHA512SUMS" "$SUMS.tmp"
    mv "$SUMS.tmp" "$SUMS"
  }
  if [[ ! -f "$IMAGE_PATH" ]]; then
    fetch_sums
  elif [[ ! -s "$SUMS" ]]; then
    fetch_sums
  fi
  EXPECTED="$(awk '$2 == "debian-13-genericcloud-amd64.qcow2" {print $1}' "$SUMS")"
  [[ -n "$EXPECTED" ]] || die "checksum not found in $SUMS"
  if [[ ! -f "$IMAGE_PATH" ]]; then
    log "Downloading Debian 13 cloud image"
    if ! download "$BASE_URL/debian-13-genericcloud-amd64.qcow2" "$IMAGE_PATH.tmp"; then
      rm -f "$IMAGE_PATH.tmp"
      die "failed to download Debian 13 cloud image"
    fi
    if ! verify_sha512 "$IMAGE_PATH.tmp" "$EXPECTED"; then
      rm -f "$IMAGE_PATH.tmp"
      die "Debian 13 cloud image checksum mismatch"
    fi
    mv "$IMAGE_PATH.tmp" "$IMAGE_PATH"
  else
    log "Verifying cached Debian 13 cloud image"
    verify_sha512 "$IMAGE_PATH" "$EXPECTED" || die "cached Debian cloud image checksum mismatch: $IMAGE_PATH"
  fi
fi
[[ -f "$IMAGE_PATH" ]] || die "VM image not found: $IMAGE_PATH"
IMAGE_PATH="$(readlink -f "$IMAGE_PATH")"

BASE="$(mktemp -d /tmp/hardvoxel-vm.XXXXXX)"
QEMU_PID=""
SSH_PORT="${HARDVOXEL_VM_SSH_PORT:-}"
MEM="${HARDVOXEL_VM_MEM:-4096}"
CPUS="${HARDVOXEL_VM_CPUS:-2}"
DISK_SIZE="${HARDVOXEL_VM_DISK_SIZE:-10G}"
BOOT_TIMEOUT="${HARDVOXEL_VM_BOOT_TIMEOUT:-240}"

cleanup() {
  local status
  status=$?
  set +e
  if [[ -f "$BASE/console.log" ]]; then
    if [[ $status -ne 0 ]]; then
      echo "--- guest console tail ---" >&2
      tail -n 80 "$BASE/console.log" >&2
    fi
  fi
  if [[ "$KEEP" == "1" ]]; then
    echo "VM kept: $BASE"
    if [[ -n "$QEMU_PID" ]] && kill -0 "$QEMU_PID" 2>/dev/null; then
      echo "ssh -i $BASE/id_ed25519 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -p $SSH_PORT debian@127.0.0.1"
      echo "stop: kill $QEMU_PID"
    fi
  else
    if [[ -n "$QEMU_PID" ]] && kill -0 "$QEMU_PID" 2>/dev/null; then
      kill "$QEMU_PID" 2>/dev/null
      wait "$QEMU_PID" 2>/dev/null
    fi
    rm -rf "$BASE"
  fi
}
trap cleanup EXIT

if [[ -z "$SSH_PORT" ]]; then
  for _ in $(seq 1 100); do
    candidate=$((20000 + RANDOM % 40000))
    if ! ss -H -ltn "sport = :$candidate" 2>/dev/null | grep -q .; then
      SSH_PORT="$candidate"
      break
    fi
  done
  [[ -n "$SSH_PORT" ]] || die "could not find a free local port for SSH"
fi
if ss -H -ltn "sport = :$SSH_PORT" 2>/dev/null | grep -q .; then
  die "SSH port $SSH_PORT is already in use"
fi

STAGE="$BASE/stage"
mkdir -p "$STAGE/release-a" "$STAGE/release-b" "$STAGE/release-bad"
for dir in release-a release-b; do
  cp "$CLI" "$DAEMON" "$STAGE/$dir/"
  cp -a "$ROOT/deploy" "$STAGE/$dir/deploy"
done
cp "$CLI" "$STAGE/release-bad/hardvoxel"
printf '#!/bin/sh\nexit 1\n' > "$STAGE/release-bad/hardvoxel-daemon"
chmod 0755 "$STAGE/release-bad/hardvoxel-daemon"
cp -a "$ROOT/deploy" "$STAGE/release-bad/deploy"
cp "$ROOT/install.sh" "$STAGE/install.sh"
cp "$ROOT/test/vm/guest.sh" "$STAGE/guest.sh"
chmod 0755 "$STAGE/guest.sh"

SSH_KEY="$BASE/id_ed25519"
ssh-keygen -q -t ed25519 -N '' -C hardvoxel-vm -f "$SSH_KEY"
PUBKEY="$(cat "$SSH_KEY.pub")"
cat > "$BASE/user-data" <<EOF
#cloud-config
hostname: hardvoxel-vm
users:
  - name: debian
    gecos: Debian
    shell: /bin/bash
    sudo: ALL=(ALL) NOPASSWD:ALL
    lock_passwd: true
    ssh_authorized_keys:
      - ${PUBKEY}
ssh_pwauth: false
disable_root: true
package_update: false
runcmd:
  - systemctl enable --now ssh
EOF
cat > "$BASE/meta-data" <<EOF
instance-id: hardvoxel-vm-$$
local-hostname: hardvoxel-vm
EOF

truncate -s 1M "$BASE/seed.img"
mkfs.vfat -n CIDATA "$BASE/seed.img" >/dev/null
MTOOLS_SKIP_CHECK=1 mcopy -i "$BASE/seed.img" "$BASE/user-data" ::user-data
MTOOLS_SKIP_CHECK=1 mcopy -i "$BASE/seed.img" "$BASE/meta-data" ::meta-data

qemu-img create -q -f qcow2 -F qcow2 -b "$IMAGE_PATH" "$BASE/disk.qcow2" "$DISK_SIZE"

QEMU_ACCEL=()
if [[ "$ACCEL" == "kvm" ]]; then
  QEMU_ACCEL=(-enable-kvm -cpu host)
else
  QEMU_ACCEL=(-accel tcg -cpu max)
fi
log "Booting Debian 13 VM with $ACCEL (SSH port $SSH_PORT)"
qemu-system-x86_64 \
  "${QEMU_ACCEL[@]}" \
  -m "$MEM" -smp "$CPUS" \
  -drive "file=$BASE/disk.qcow2,if=virtio,format=qcow2" \
  -drive "file=$BASE/seed.img,if=virtio,format=raw,readonly=on" \
  -netdev "user,id=net0,hostfwd=tcp:127.0.0.1:${SSH_PORT}-:22" \
  -device virtio-net-pci,netdev=net0 \
  -display none \
  -serial "file:$BASE/console.log" \
  -monitor "unix:$BASE/monitor.sock,server,nowait" \
  >"$BASE/qemu.log" 2>&1 &
QEMU_PID=$!

SSH_OPTS=(
  -i "$SSH_KEY"
  -p "$SSH_PORT"
  -o StrictHostKeyChecking=no
  -o UserKnownHostsFile=/dev/null
  -o LogLevel=ERROR
  -o ConnectTimeout=3
  -o BatchMode=yes
  -o ServerAliveInterval=15
  -o ServerAliveCountMax=4
)

log "Waiting for SSH"
DEADLINE=$((SECONDS + BOOT_TIMEOUT))
while ! ssh "${SSH_OPTS[@]}" debian@127.0.0.1 true >/dev/null 2>&1; do
  if ! kill -0 "$QEMU_PID" 2>/dev/null; then
    tail -n 80 "$BASE/console.log" >&2 || true
    die "VM exited before SSH became available"
  fi
  if ((SECONDS >= DEADLINE)); then
    tail -n 80 "$BASE/console.log" >&2 || true
    die "timed out waiting for VM SSH"
  fi
  sleep 2
done

log "Waiting for cloud-init"
timeout 300 ssh "${SSH_OPTS[@]}" debian@127.0.0.1 'sudo cloud-init status --wait' >/dev/null ||
  die "cloud-init did not finish"

log "Copying test files into the VM"
tar -C "$STAGE" -czf - . |
  ssh "${SSH_OPTS[@]}" debian@127.0.0.1 'rm -rf "$HOME/hv" && mkdir -p "$HOME/hv" && tar -xzf - -C "$HOME/hv"'

log "Running guest install/upgrade test"
ssh "${SSH_OPTS[@]}" debian@127.0.0.1 \
  "HARDVOXEL_VM_VERSION_A='$VERSION_A' HARDVOXEL_VM_VERSION_B='$VERSION_B' bash ~/hv/guest.sh"

log "VM install test passed"
