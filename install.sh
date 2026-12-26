#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat <<'USAGE'
Hardvoxel installer

Usage:
  sudo ./install.sh --control-host deploy.example.com [options]
  sudo ./install.sh --upgrade [--upgrade-binaries]
  sudo ./install.sh --uninstall [--purge --yes]

Options:
  --control-host <host>   Control-plane DNS name (required for a fresh install)
  --runtime <name>        docker or podman (default: auto-detect)
  --caddy-profile <name>  Caddy bootstrap profile: production, pebble, internal
                          (default: production)
  --upgrade               Upgrade an existing install without reinstalling
  --upgrade-binaries      With --upgrade, also update Caddy
  --uninstall             Stop and remove Hardvoxel services and binaries
  --purge                 With --uninstall, remove state, config, and data
  --yes, -y               Non-interactive confirmation
  -h, --help              Show this message

Environment:
  HARDVOXEL_VERSION       Release version to install (required unless
                          HARDVOXEL_BIN_DIR is set)
                          For production, pin a tag such as v1.0.0.
  HARDVOXEL_BIN_DIR       Directory containing hardvoxel and hardvoxel-daemon
                          binaries. Skips the release download; useful in CI.
  HARDVOXEL_CADDY_PROFILE Caddy bootstrap profile (default: production)
  HARDVOXEL_RELEASE_URL   Release download base URL
                          (default: GitHub releases)
  HARDVOXEL_SHA256        Optional SHA-256 of the release archive. When unset,
                          the release .sha256 asset is downloaded and checked.
USAGE
}

log() {
  printf '\n==> %s\n' "$*"
}

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

mode="install"
saw_uninstall=0
saw_purge=0
saw_upgrade_binaries=0
for arg in "$@"; do
  case "$arg" in
    -h | --help)
      usage
      exit 0
      ;;
    --uninstall)
      mode="uninstall"
      saw_uninstall=1
      ;;
    --purge)
      saw_purge=1
      ;;
    --upgrade)
      mode="upgrade"
      ;;
    --upgrade-binaries)
      saw_upgrade_binaries=1
      ;;
  esac
done
if [[ "$saw_purge" -eq 1 && "$saw_uninstall" -eq 0 ]]; then
  die "--purge is only valid with --uninstall"
fi
if [[ "$saw_upgrade_binaries" -eq 1 && "$mode" != "upgrade" ]]; then
  die "--upgrade-binaries is only valid with --upgrade"
fi

if [[ "$mode" == "uninstall" ]]; then
  if [[ -n "${HARDVOXEL_BIN_DIR:-}" && -x "${HARDVOXEL_BIN_DIR}/hardvoxel" ]]; then
    exec "${HARDVOXEL_BIN_DIR}/hardvoxel" system uninstall "$@"
  fi
  if [[ -x /usr/local/bin/hardvoxel ]] && /usr/local/bin/hardvoxel system --help >/dev/null 2>&1; then
    exec /usr/local/bin/hardvoxel system uninstall "$@"
  fi
  die "installed hardvoxel does not support system uninstall; upgrade first or set HARDVOXEL_BIN_DIR"
fi

[[ "$(uname -s)" == "Linux" ]] || die "Hardvoxel installs on Linux only"
case "$(uname -m)" in
  x86_64 | amd64)
    arch="amd64"
    ;;
  aarch64 | arm64)
    arch="arm64"
    ;;
  *)
    die "unsupported architecture: $(uname -m)"
    ;;
esac

download() {
  local url="$1" destination="$2" proto="=https"
  if [[ "$url" == http://* ]]; then
    proto="=http,https"
  fi
  curl -fL --proto "$proto" --tlsv1.2 --retry 3 --retry-delay 2 \
    --connect-timeout 15 -o "$destination" "$url"
}

tmp="$(mktemp -d /tmp/hardvoxel-install.XXXXXX)"
trap 'rm -rf "$tmp"' EXIT

source_dir="${HARDVOXEL_BIN_DIR:-}"
if [[ -n "$source_dir" ]]; then
  [[ -x "${source_dir}/hardvoxel" ]] || die "missing ${source_dir}/hardvoxel"
  [[ -x "${source_dir}/hardvoxel-daemon" ]] || die "missing ${source_dir}/hardvoxel-daemon"
  log "Using Hardvoxel binaries from ${source_dir}"
  version="${HARDVOXEL_VERSION:-$("${source_dir}/hardvoxel" version)}"
else
  requested="${HARDVOXEL_VERSION:-}"
  [[ -n "$requested" ]] || die "HARDVOXEL_VERSION is required (or set HARDVOXEL_BIN_DIR)"
  [[ "$requested" =~ ^v?[A-Za-z0-9._-]+$ ]] || die "HARDVOXEL_VERSION contains invalid characters"
  version="${requested#v}"
  release_url="${HARDVOXEL_RELEASE_URL:-https://github.com/pxmr/hardvoxel/releases/download}/v${version}/hardvoxel_${version}_linux_${arch}.tar.gz"
  archive="${tmp}/hardvoxel.tar.gz"
  log "Downloading Hardvoxel ${version}"
  download "$release_url" "$archive"

  expected="${HARDVOXEL_SHA256:-}"
  if [[ -z "$expected" ]]; then
    checksum="${tmp}/hardvoxel.tar.gz.sha256"
    download "${release_url}.sha256" "$checksum" ||
      die "could not fetch release checksum; set HARDVOXEL_SHA256 explicitly"
    expected="$(awk 'NR == 1 { print $1 }' "$checksum")"
  fi
  [[ "$expected" =~ ^[0-9a-fA-F]{64}$ ]] || die "invalid release SHA-256"
  printf '%s  %s\n' "$expected" "$archive" | sha256sum -c - >/dev/null ||
    die "release archive checksum mismatch"
  source_dir="${tmp}/release"
  mkdir -p "$source_dir"
  tar -xzf "$archive" -C "$source_dir"
  [[ -x "${source_dir}/hardvoxel" ]] || die "release is missing hardvoxel"
  [[ -x "${source_dir}/hardvoxel-daemon" ]] || die "release is missing hardvoxel-daemon"
fi

exec "${source_dir}/hardvoxel" system "$mode" --source-dir "$source_dir" --version "$version" "$@"
