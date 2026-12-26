#!/usr/bin/env bash
set -euo pipefail

CADDY_VERSION="2.11.9"
# shellcheck disable=SC2034  # referenced through indirect expansion below
CADDY_SHA_AMD64="0e85544340290a16ce4bfb76fe7d65e9de1bf3a6e67f5ccfff30b30d27ea4c73e078077b7bf3e58ae60b6b12e44327705287059c775bca5782e8ee85ea7edd75"
# shellcheck disable=SC2034  # referenced through indirect expansion below
CADDY_SHA_ARM64="9e5e76d7888542924de2c25353ae87c5f77e2a22c5b1198633cae13688922282e05383d142599205c88d8d80eee5e967d291214d7abce4835329a191b20dd6e0"

INSTALL_ROOT="/opt/hardvoxel"
RELEASES_DIR="${INSTALL_ROOT}/releases"
CURRENT_LINK="${INSTALL_ROOT}/current"
STATE_DIR="/var/lib/hardvoxel"
CADDY_STATE_DIR="/var/lib/hardvoxel-caddy"
CONFIG_DIR="/etc/hardvoxel"
SYSTEMD_DIR="/etc/systemd/system"
ADMIN_GROUP="hardvoxel"

CONTROL_HOST=""
RUNTIME=""
CADDY_PROFILE="${HARDVOXEL_CADDY_PROFILE:-production}"
UNINSTALL=0
PURGE=0
ASSUME_YES=0
UPGRADE=0
UPGRADE_BINARIES=0
RUNTIME_EXPLICIT=0
RELEASE_DIR=""
RELEASE_VERSION=""
SOURCE_BIN_DIR=""
PREVIOUS_RELEASE=""
BACKUP_DIR=""
TMP=""

SCRIPT_DIR=""
if ! SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" >/dev/null 2>&1 && pwd)"; then
  SCRIPT_DIR="$PWD"
fi

usage() {
  cat <<'EOF'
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
  HARDVOXEL_SHA256        Optional SHA-256 of the release archive.
EOF
}

log() {
  printf '\n==> %s\n' "$*"
}

warn() {
  printf 'warning: %s\n' "$*" >&2
}

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

parse_args() {
  while (($#)); do
    case "$1" in
      --control-host)
        [[ $# -ge 2 ]] || die "--control-host needs a value"
        CONTROL_HOST="$2"
        shift 2
        ;;
      --control-host=*)
        CONTROL_HOST="${1#*=}"
        shift
        ;;
      --runtime)
        [[ $# -ge 2 ]] || die "--runtime needs a value"
        RUNTIME="$2"
        RUNTIME_EXPLICIT=1
        shift 2
        ;;
      --runtime=*)
        RUNTIME="${1#*=}"
        RUNTIME_EXPLICIT=1
        shift
        ;;
      --caddy-profile)
        [[ $# -ge 2 ]] || die "--caddy-profile needs a value"
        CADDY_PROFILE="$2"
        shift 2
        ;;
      --caddy-profile=*)
        CADDY_PROFILE="${1#*=}"
        shift
        ;;
      --upgrade)
        UPGRADE=1
        shift
        ;;
      --upgrade-binaries)
        UPGRADE_BINARIES=1
        shift
        ;;
      --uninstall)
        UNINSTALL=1
        shift
        ;;
      --purge)
        PURGE=1
        shift
        ;;
      --yes | -y)
        ASSUME_YES=1
        shift
        ;;
      -h | --help)
        usage
        exit 0
        ;;
      *)
        die "unknown option: $1"
        ;;
    esac
  done

  if [[ $PURGE -eq 1 && $UNINSTALL -eq 0 ]]; then
    die "--purge is only valid with --uninstall"
  fi
  if [[ $PURGE -eq 1 && $ASSUME_YES -ne 1 ]]; then
    die "--purge requires --yes"
  fi
  if [[ $UPGRADE_BINARIES -eq 1 && $UPGRADE -eq 0 ]]; then
    die "--upgrade-binaries is only valid with --upgrade"
  fi
  if [[ $UNINSTALL -eq 0 ]]; then
    CONTROL_HOST="${CONTROL_HOST,,}"
    CONTROL_HOST="${CONTROL_HOST%.}"
    if [[ -z "$CONTROL_HOST" && $UPGRADE -eq 0 && ! -e "$CURRENT_LINK" ]]; then
      die "--control-host is required"
    fi
  fi
  if [[ -n "$RUNTIME" && "$RUNTIME" != "docker" && "$RUNTIME" != "podman" ]]; then
    die "--runtime must be docker or podman"
  fi
  if [[ ! "$CADDY_PROFILE" =~ ^[a-z0-9-]+$ ]]; then
    die "--caddy-profile must be a lowercase profile name"
  fi
}

require_root() {
  if [[ "${EUID:-$(id -u)}" -ne 0 ]]; then
    die "run as root (sudo ./install.sh ...)"
  fi
}

require_commands() {
  local command
  for command in systemctl journalctl curl tar sha256sum sha512sum getent install timeout awk grep sed groupadd useradd mktemp seq date cmp readlink ln; do
    command -v "$command" >/dev/null 2>&1 || die "missing required command: $command"
  done
}

detect_arch() {
  case "$(uname -m)" in
    x86_64 | amd64)
      CADDY_ARCH="amd64"
      ;;
    aarch64 | arm64)
      CADDY_ARCH="arm64"
      ;;
    *)
      die "unsupported architecture: $(uname -m)"
      ;;
  esac
}

check_os() {
  [[ "$(uname -s)" == "Linux" ]] || die "Hardvoxel installs on Linux only"
  require_commands
}

check_runtime() {
  if [[ $UPGRADE -eq 1 && $RUNTIME_EXPLICIT -eq 0 && -f "${CONFIG_DIR}/daemon.env" ]]; then
    RUNTIME="$(sed -n 's/^HARDVOXEL_DOCKER=//p' "${CONFIG_DIR}/daemon.env" | tail -n 1)"
  fi

  if [[ -z "$RUNTIME" ]]; then
    if command -v docker >/dev/null 2>&1 && timeout 5 docker info >/dev/null 2>&1; then
      RUNTIME="docker"
    elif command -v podman >/dev/null 2>&1 && timeout 10 podman info >/dev/null 2>&1; then
      RUNTIME="podman"
    else
      die "Docker Engine or rootful Podman is required. Install one and rerun."
    fi
  fi

  if ! timeout 10 "$RUNTIME" info >/dev/null 2>&1; then
    die "$RUNTIME is installed but not usable as root"
  fi
}

detect_install() {
  if [[ $UPGRADE -eq 0 && -e "$CURRENT_LINK" ]]; then
    log "Existing installation detected; upgrading it"
    UPGRADE=1
  fi

  if [[ $UPGRADE -eq 1 && ! -e "$CURRENT_LINK" ]]; then
    die "no existing Hardvoxel installation was found"
  fi
}

check_encryption() {
  if command -v lsblk >/dev/null 2>&1 && lsblk -o TYPE -n 2>/dev/null | grep -qx crypt; then
    return
  fi

  warn "full-disk encryption was not detected; state and secrets are stored unencrypted at rest"
}

stop_existing() {
  if [[ -f "${SYSTEMD_DIR}/hardvoxel-daemon.service" || -f "${SYSTEMD_DIR}/hardvoxel-caddy.service" ]]; then
    log "Stopping existing Hardvoxel services"
    systemctl stop hardvoxel-daemon.service hardvoxel-caddy.service 2>/dev/null || true
  fi
}

check_ports() {
  if ! command -v ss >/dev/null 2>&1; then
    warn "ss is not available; cannot check whether ports 80/443/8787 are free"
    return
  fi

  if ss -ltn 2>/dev/null | awk '{print $4}' | grep -Eq ':(80|443|8787)$'; then
    die "ports 80, 443, or 8787 are already in use. Stop the other service and rerun."
  fi
}

check_dns() {
  [[ "$CONTROL_HOST" == *.* ]] || die "control host must be a DNS name, not a single label"
  [[ "$CONTROL_HOST" =~ ^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$ ]] ||
    die "control host is not a valid DNS name"

  if ! getent ahosts "$CONTROL_HOST" >/dev/null 2>&1; then
    warn "$CONTROL_HOST does not resolve yet; Caddy will not be able to issue TLS until it does"
  fi
}

download() {
  local url="$1"
  local destination="$2"
  local protocols="=https"
  if [[ "$url" == http://* ]]; then
    protocols="=http,https"
  fi
  curl -fL --proto "$protocols" --tlsv1.2 --retry 3 --retry-delay 2 \
    --connect-timeout 15 -o "$destination" "$url"
}

verify_sha() {
  local file="$1"
  local expected="$2"
  printf '%s  %s\n' "$expected" "$file" | sha256sum -c - >/dev/null
}

verify_sha512() {
  local file="$1"
  local expected="$2"
  printf '%s  %s\n' "$expected" "$file" | sha512sum -c - >/dev/null
}

install_user() {
  if ! getent group "$ADMIN_GROUP" >/dev/null 2>&1; then
    groupadd --system "$ADMIN_GROUP"
  fi

  if ! id -u "$ADMIN_GROUP" >/dev/null 2>&1; then
    local nologin
    nologin="$(command -v nologin || echo /usr/sbin/nologin)"
    useradd --system --gid "$ADMIN_GROUP" --home-dir "$CADDY_STATE_DIR" \
      --shell "$nologin" "$ADMIN_GROUP"
  fi

  if [[ -n "${SUDO_USER:-}" && "${SUDO_USER}" != "root" ]]; then
    if command -v usermod >/dev/null 2>&1; then
      usermod -aG "$ADMIN_GROUP" "$SUDO_USER"
      warn "added ${SUDO_USER} to the ${ADMIN_GROUP} group; log out and back in to use the admin socket"
    else
      warn "add ${SUDO_USER} to the ${ADMIN_GROUP} group manually to use the admin socket"
    fi
  fi
}

install_dirs() {
  install -d -o root -g "$ADMIN_GROUP" -m 0700 "$STATE_DIR"
  install -d -o "$ADMIN_GROUP" -g "$ADMIN_GROUP" -m 0700 "$CADDY_STATE_DIR"
  install -d -o root -g root -m 0755 "$CONFIG_DIR"
  install -d -o root -g "$ADMIN_GROUP" -m 0750 /run/hardvoxel
  install -d -o "$ADMIN_GROUP" -g "$ADMIN_GROUP" -m 0750 /run/hardvoxel-caddy
  install -d -m 0755 "$INSTALL_ROOT" "$RELEASES_DIR"
}

install_caddy() {
  if [[ -x /usr/local/bin/caddy ]] &&
    /usr/local/bin/caddy version 2>/dev/null | grep -q "v${CADDY_VERSION}"; then
    log "Caddy v${CADDY_VERSION} already installed"
    return
  fi

  log "Installing Caddy v${CADDY_VERSION}"
  local archive="${TMP}/caddy.tar.gz"
  download "https://github.com/caddyserver/caddy/releases/download/v${CADDY_VERSION}/caddy_${CADDY_VERSION}_linux_${CADDY_ARCH}.tar.gz" "$archive"
  local sha_var="CADDY_SHA_${CADDY_ARCH^^}"
  verify_sha512 "$archive" "${!sha_var}"

  rm -rf "${TMP}/caddy"
  mkdir -p "${TMP}/caddy"
  tar -xzf "$archive" -C "${TMP}/caddy"
  if [[ -x /usr/local/bin/caddy ]]; then
    cp -a /usr/local/bin/caddy /usr/local/bin/caddy.previous
  fi
  install -m 0755 "${TMP}/caddy/caddy" /usr/local/bin/caddy
  /usr/local/bin/caddy version
}

fetch_release() {
  if [[ -n "${HARDVOXEL_BIN_DIR:-}" ]]; then
    SOURCE_BIN_DIR="$HARDVOXEL_BIN_DIR"
    [[ -x "${SOURCE_BIN_DIR}/hardvoxel" ]] || die "missing ${SOURCE_BIN_DIR}/hardvoxel"
    [[ -x "${SOURCE_BIN_DIR}/hardvoxel-daemon" ]] || die "missing ${SOURCE_BIN_DIR}/hardvoxel-daemon"
    log "Using Hardvoxel binaries from ${SOURCE_BIN_DIR}"
    RELEASE_VERSION="${HARDVOXEL_VERSION:-$("${SOURCE_BIN_DIR}/hardvoxel" version)}"
    return
  fi

  [[ -n "${HARDVOXEL_VERSION:-}" ]] || die "HARDVOXEL_VERSION is required (or set HARDVOXEL_BIN_DIR)"
  [[ "$HARDVOXEL_VERSION" =~ ^v?[A-Za-z0-9._-]+$ ]] || die "HARDVOXEL_VERSION contains invalid characters"
  RELEASE_VERSION="${HARDVOXEL_VERSION#v}"

  local archive="${TMP}/hardvoxel.tar.gz"
  local release_base="${HARDVOXEL_RELEASE_URL:-https://github.com/pxmr/hardvoxel/releases/download}"
  log "Downloading Hardvoxel ${HARDVOXEL_VERSION}"
  download "${release_base}/v${RELEASE_VERSION}/hardvoxel_${RELEASE_VERSION}_linux_${CADDY_ARCH}.tar.gz" "$archive"
  if [[ -n "${HARDVOXEL_SHA256:-}" ]]; then
    verify_sha "$archive" "$HARDVOXEL_SHA256"
  fi

  rm -rf "${TMP}/hardvoxel"
  mkdir -p "${TMP}/hardvoxel"
  tar -xzf "$archive" -C "${TMP}/hardvoxel"
  SOURCE_BIN_DIR="${TMP}/hardvoxel"
  [[ -x "${SOURCE_BIN_DIR}/hardvoxel" ]] || die "release is missing the hardvoxel binary"
  [[ -x "${SOURCE_BIN_DIR}/hardvoxel-daemon" ]] || die "release is missing the hardvoxel-daemon binary"
}

sanitize_release_name() {
  printf '%s' "$1" | sed 's/[^A-Za-z0-9._-]/-/g' | cut -c1-64
}

install_release() {
  local base
  base="$(sanitize_release_name "${RELEASE_VERSION:-dev}")"
  [[ -n "$base" ]] || base="dev"
  base="${base}-$(date +%Y%m%d%H%M%S)"
  RELEASE_DIR="${RELEASES_DIR}/${base}"
  if [[ -e "$RELEASE_DIR" ]]; then
    RELEASE_DIR="${RELEASES_DIR}/${base}-$$"
  fi

  log "Installing release ${RELEASE_DIR##*/}"
  install -d -m 0755 "${RELEASE_DIR}/bin"
  install -m 0755 "${SOURCE_BIN_DIR}/hardvoxel" "${RELEASE_DIR}/bin/hardvoxel"
  install -m 0755 "${SOURCE_BIN_DIR}/hardvoxel-daemon" "${RELEASE_DIR}/bin/hardvoxel-daemon"
  if [[ -d "${SOURCE_BIN_DIR}/deploy" ]]; then
    cp -a "${SOURCE_BIN_DIR}/deploy" "${RELEASE_DIR}/"
  fi

  printf '{"version":"%s","installed_at":"%s"}\n' \
    "$RELEASE_VERSION" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >"${RELEASE_DIR}/release.json"
  chmod 0644 "${RELEASE_DIR}/release.json"
  chown -R root:root "$RELEASE_DIR"
}

deploy_assets() {
  if [[ -d "${RELEASE_DIR}/deploy" ]]; then
    printf '%s' "${RELEASE_DIR}/deploy"
  else
    printf '%s' "${SCRIPT_DIR}/deploy"
  fi
}

switch_release() {
  local target="$1"
  local temporary="${CURRENT_LINK}.tmp.$$"
  ln -sfn "$target" "$temporary"
  mv -Tf "$temporary" "$CURRENT_LINK"
}

prepare_current() {
  if [[ -L "$CURRENT_LINK" ]]; then
    PREVIOUS_RELEASE="$(readlink -f "$CURRENT_LINK" || true)"
    return
  fi

  if [[ -e "$CURRENT_LINK" ]]; then
    die "${CURRENT_LINK} exists and is not a symlink"
  fi

}

install_wrappers() {
  log "Installing CLI binaries"
  rm -f /usr/local/bin/hardvoxel /usr/local/bin/hardvoxel-daemon
  ln -sfn "${CURRENT_LINK}/bin/hardvoxel" /usr/local/bin/hardvoxel
  ln -sfn "${CURRENT_LINK}/bin/hardvoxel-daemon" /usr/local/bin/hardvoxel-daemon
  hardvoxel version
}

install_units() {
  log "Installing systemd units"
  local changed=0
  local unit
  local assets
  assets="$(deploy_assets)"
  for unit in hardvoxel-daemon.service hardvoxel-caddy.service; do
    if [[ -f "${SYSTEMD_DIR}/${unit}" ]] &&
      cmp -s "${assets}/systemd/${unit}" "${SYSTEMD_DIR}/${unit}"; then
      continue
    fi
    install -m 0644 "${assets}/systemd/${unit}" "$SYSTEMD_DIR/"
    changed=1
  done
  if [[ $changed -eq 1 ]]; then
    systemctl daemon-reload
  fi
}

write_env() {
  if [[ $UPGRADE -eq 1 && $RUNTIME_EXPLICIT -eq 0 && -f "${CONFIG_DIR}/daemon.env" ]]; then
    log "Keeping existing daemon environment"
    return
  fi

  printf 'HARDVOXEL_DOCKER=%s\n' "$RUNTIME" >"${CONFIG_DIR}/daemon.env"
  chmod 0644 "${CONFIG_DIR}/daemon.env"
}

write_control_host() {
  if [[ -n "$CONTROL_HOST" ]]; then
    printf '%s\n' "$CONTROL_HOST" >"${CONFIG_DIR}/control-host"
    chmod 0644 "${CONFIG_DIR}/control-host"
    return
  fi

  if [[ ! -f "${CONFIG_DIR}/control-host" && -f "${CONFIG_DIR}/caddy.json" ]]; then
    CONTROL_HOST="$(
      "${RELEASE_DIR}/bin/hardvoxel" control-host --config "${CONFIG_DIR}/caddy.json" 2>/dev/null || true
    )"
    if [[ -n "$CONTROL_HOST" ]]; then
      printf '%s\n' "$CONTROL_HOST" >"${CONFIG_DIR}/control-host"
      chmod 0644 "${CONFIG_DIR}/control-host"
      log "Recorded control-plane hostname ${CONTROL_HOST}"
      return
    fi
  fi

  if [[ ! -f "${CONFIG_DIR}/control-host" ]]; then
    warn "control-plane hostname is unknown; app domains will not be checked against it"
  fi
}

render_caddy() {
  if [[ $UPGRADE -eq 1 ]]; then
    log "Keeping existing Caddy configuration"
    return
  fi

  log "Writing Caddy bootstrap config (${CADDY_PROFILE})"
  if [[ -f "${CONFIG_DIR}/caddy.json" ]]; then
    cp -a "${CONFIG_DIR}/caddy.json" "${CONFIG_DIR}/caddy.json.bak.$(date +%s)"
  fi

  local caddy_source
  caddy_source="$(deploy_assets)/caddy/${CADDY_PROFILE}.json"
  [[ -f "$caddy_source" ]] || die "Caddy profile not found: ${CADDY_PROFILE}"
  install -m 0644 "$caddy_source" "${CONFIG_DIR}/caddy.json"
  sed -i "s/deploy\\.example\\.com/${CONTROL_HOST}/g" "${CONFIG_DIR}/caddy.json"

  rm -f "${CADDY_STATE_DIR}/caddy/autosave.json" \
    "${CADDY_STATE_DIR}/.config/caddy/autosave.json"

  if command -v runuser >/dev/null 2>&1; then
    runuser -u "$ADMIN_GROUP" -- env \
      XDG_DATA_HOME="$CADDY_STATE_DIR" \
      XDG_CONFIG_HOME="$CADDY_STATE_DIR" \
      /usr/local/bin/caddy validate --config "${CONFIG_DIR}/caddy.json"
  else
    warn "runuser is not available; skipping Caddy config validation"
  fi
}

upgrade_caddy_config() {
  local config="${CONFIG_DIR}/caddy.json"
  if [[ ! -f "$config" ]]; then
    warn "Caddy bootstrap config is missing; keeping the running configuration"
    return 0
  fi

  local profile="production"
  if grep -Eq '"trusted_roots_pem_files"|"ca"[[:space:]]*:[[:space:]]*"https?://pebble' "$config"; then
    profile="pebble"
  elif grep -Eq '"module"[[:space:]]*:[[:space:]]*"internal"' "$config"; then
    profile="internal"
  fi
  local source
  source="$(deploy_assets)/caddy/${profile}.json"
  if [[ ! -f "$source" ]]; then
    warn "Caddy profile ${profile} was not found; keeping existing Caddy configuration"
    return 0
  fi

  local control_host=""
  if [[ -f "${CONFIG_DIR}/control-host" ]]; then
    control_host="$(tr -d '[:space:]' <"${CONFIG_DIR}/control-host")"
  fi
  if [[ -z "$control_host" && -n "${CONTROL_HOST:-}" ]]; then
    control_host="$CONTROL_HOST"
  fi
  if [[ -z "$control_host" ]]; then
    control_host="$("${RELEASE_DIR}/bin/hardvoxel" control-host --config "$config" 2>/dev/null || true)"
  fi

  log "Updating Caddy bootstrap config (${profile})"
  local backup
  backup="${config}.bak.$(date +%s)"
  cp -a "$config" "$backup"
  install -m 0644 "$source" "$config"
  if [[ -n "$control_host" ]]; then
    sed -i "s/deploy\.example\.com/${control_host}/g" "$config"
  else
    warn "control-plane hostname is unknown; keeping the template control hostname"
  fi

  if command -v runuser >/dev/null 2>&1; then
    if ! runuser -u "$ADMIN_GROUP" -- env \
      XDG_DATA_HOME="$CADDY_STATE_DIR" \
      XDG_CONFIG_HOME="$CADDY_STATE_DIR" \
      /usr/local/bin/caddy validate --config "$config"; then
      cp -a "$backup" "$config"
      warn "new Caddy bootstrap config was rejected; restored the previous config"
      return 1
    fi
  fi

  if [[ -S /run/hardvoxel-caddy/admin.sock ]]; then
    local logging='{"logs":{"access":{"level":"INFO","include":["http.log.access"],"writer":{"output":"file","filename":"/var/lib/hardvoxel-caddy/access.log","roll":true,"roll_size_mb":50,"roll_keep":5,"roll_keep_days":30}}}}'
    if ! curl -fsS --max-time 10 --unix-socket /run/hardvoxel-caddy/admin.sock \
      -X POST -H "content-type: application/json" --data-binary "$logging" \
      http://localhost/config/logging >/dev/null; then
      warn "could not apply Caddy access logging to the running config"
    fi
    if ! curl -fsS --max-time 10 --unix-socket /run/hardvoxel-caddy/admin.sock \
      -X POST -H "content-type: application/json" \
      --data-binary '{"default_logger_name":"access"}' \
      http://localhost/config/apps/http/servers/srv0/logs >/dev/null; then
      warn "could not enable the Caddy access log on srv0"
    fi
  fi
}

wait_for_daemon() {
  for _ in $(seq 1 60); do
    if curl -fsS http://127.0.0.1:8787/v1/health >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.5
  done
  return 1
}

wait_for_caddy() {
  for _ in $(seq 1 30); do
    [[ -S /run/hardvoxel-caddy/admin.sock ]] && return 0
    sleep 0.5
  done
  return 1
}

start_services() {
  log "Starting services"
  systemctl enable hardvoxel-caddy.service hardvoxel-daemon.service >/dev/null

  if [[ $UPGRADE -eq 0 ]]; then
    rm -f /run/hardvoxel-caddy/admin.sock /run/hardvoxel/admin.sock
    systemctl restart hardvoxel-caddy.service

    if ! wait_for_caddy; then
      journalctl -u hardvoxel-caddy.service -n 50 --no-pager >&2 || true
      return 1
    fi
  elif [[ $UPGRADE_BINARIES -eq 1 ]]; then
    log "Restarting Caddy for the binary update"
    systemctl restart hardvoxel-caddy.service
    if ! wait_for_caddy; then
      journalctl -u hardvoxel-caddy.service -n 50 --no-pager >&2 || true
      return 1
    fi
  elif ! systemctl is-active --quiet hardvoxel-caddy.service; then
    warn "Caddy was not running; starting it"
    systemctl start hardvoxel-caddy.service
  fi

  systemctl restart hardvoxel-daemon.service
  if ! wait_for_daemon; then
    journalctl -u hardvoxel-daemon.service -n 50 --no-pager >&2 || true
    return 1
  fi
}

backup_state() {
  if [[ ! -f "${STATE_DIR}/state.db" ]]; then
    log "No state database yet; nothing to back up"
    return 0
  fi

  BACKUP_DIR="${STATE_DIR}/backups/$(date +%Y%m%d%H%M%S)-$$"
  install -d -m 0700 "$BACKUP_DIR"
  if "${RELEASE_DIR}/bin/hardvoxel" backup \
    --state "${STATE_DIR}/state.db" --to "${BACKUP_DIR}/state.db" >/dev/null 2>&1; then
    chmod 0600 "${BACKUP_DIR}/state.db"
    log "Backed up state to ${BACKUP_DIR}/state.db"
    return 0
  fi

  rm -f "${BACKUP_DIR}/state.db"
  warn "binary backup failed; copying the database files directly"
  cp -a "${STATE_DIR}/state.db" "${BACKUP_DIR}/state.db" || return 1
  if [[ -f "${STATE_DIR}/state.db-wal" ]]; then
    cp -a "${STATE_DIR}/state.db-wal" "${BACKUP_DIR}/state.db-wal" || return 1
  fi
  if [[ -f "${STATE_DIR}/state.db-shm" ]]; then
    cp -a "${STATE_DIR}/state.db-shm" "${BACKUP_DIR}/state.db-shm" || return 1
  fi
  if [[ -f "${STATE_DIR}/state.db-journal" ]]; then
    cp -a "${STATE_DIR}/state.db-journal" "${BACKUP_DIR}/state.db-journal" || return 1
  fi
  log "Backed up state files to ${BACKUP_DIR}"
}

restore_state() {
  if [[ -z "$BACKUP_DIR" || ! -f "${BACKUP_DIR}/state.db" ]]; then
    warn "no state backup is available to restore"
    return 1
  fi

  log "Restoring state from ${BACKUP_DIR}"
  systemctl stop hardvoxel-daemon.service 2>/dev/null || true
  rm -f "${STATE_DIR}/state.db" "${STATE_DIR}/state.db-wal" "${STATE_DIR}/state.db-shm" \
    "${STATE_DIR}/state.db-journal" || return 1
  cp -a "${BACKUP_DIR}/state.db" "${STATE_DIR}/state.db" || return 1
  if [[ -f "${BACKUP_DIR}/state.db-wal" ]]; then
    cp -a "${BACKUP_DIR}/state.db-wal" "${STATE_DIR}/state.db-wal" || return 1
  fi
  if [[ -f "${BACKUP_DIR}/state.db-shm" ]]; then
    cp -a "${BACKUP_DIR}/state.db-shm" "${STATE_DIR}/state.db-shm" || return 1
  fi
  if [[ -f "${BACKUP_DIR}/state.db-journal" ]]; then
    cp -a "${BACKUP_DIR}/state.db-journal" "${STATE_DIR}/state.db-journal" || return 1
  fi

  chown root:"$ADMIN_GROUP" "${STATE_DIR}/state.db" || return 1
  chmod 0600 "${STATE_DIR}/state.db" || return 1
}

restore_binaries() {
  if [[ -x /usr/local/bin/caddy.previous ]]; then
    install -m 0755 /usr/local/bin/caddy.previous /usr/local/bin/caddy
  fi
}

cleanup_binaries() {
  rm -f /usr/local/bin/caddy.previous
}

cleanup_releases() {
  local resolved
  resolved="$(readlink -f "$CURRENT_LINK" 2>/dev/null || true)"

  local old
  while IFS= read -r old; do
    [[ -z "$old" ]] && continue
    [[ "$(readlink -f "$old")" == "$resolved" ]] && continue
    rm -rf "$old"
  done < <(ls -1dt "${RELEASES_DIR}"/*/ 2>/dev/null | tail -n +6)
}

summary_upgrade() {
  cat <<EOF

Hardvoxel was upgraded to ${RELEASE_VERSION}.

Release:   ${RELEASE_DIR}
Previous:  ${PREVIOUS_RELEASE:-none}
State:     ${STATE_DIR}
Backup:    ${BACKUP_DIR:-not needed}

Applications kept running. Only the daemon restarted.$([[ $UPGRADE_BINARIES -eq 1 ]] && echo " Caddy also restarted for the binary update.")
EOF
}

remove_failed_release() {
  [[ -n "$RELEASE_DIR" && "$RELEASE_DIR" == "${RELEASES_DIR}/"* ]] || return 0
  if [[ -n "$PREVIOUS_RELEASE" ]] &&
    [[ "$(readlink -f "$RELEASE_DIR" 2>/dev/null || true)" == "$(readlink -f "$PREVIOUS_RELEASE" 2>/dev/null || true)" ]]; then
    return 0
  fi
  rm -rf "$RELEASE_DIR" 2>/dev/null || true
}

rollback_upgrade() {
  local reason="$1"
  trap - ERR
  warn "$reason"
  systemctl stop hardvoxel-daemon.service 2>/dev/null || true
  if [[ $UPGRADE_BINARIES -eq 1 ]]; then
    restore_binaries
    systemctl restart hardvoxel-caddy.service 2>/dev/null || true
    wait_for_caddy || true
  fi
  if [[ -n "$BACKUP_DIR" ]] && ! restore_state; then
    die "upgrade failed and the state restore failed; manual recovery is required"
  fi

  if [[ -n "$PREVIOUS_RELEASE" && -d "$PREVIOUS_RELEASE" ]]; then
    switch_release "$PREVIOUS_RELEASE" || true
    remove_failed_release
    systemctl restart hardvoxel-daemon.service 2>/dev/null || true
    if wait_for_daemon; then
      die "upgrade failed; rolled back to ${PREVIOUS_RELEASE##*/}"
    fi
    die "upgrade failed and the rollback is not healthy; inspect journalctl -u hardvoxel-daemon"
  fi

  die "upgrade failed and no previous Go release is available; inspect journalctl -u hardvoxel-daemon"
}

on_upgrade_error() {
  local status=$?
  rollback_upgrade "upgrade failed (exit ${status}); rolling back"
}

upgrade_hardvoxel() {
  install_user
  install_dirs
  fetch_release
  if [[ -L "$CURRENT_LINK" ]]; then
    PREVIOUS_RELEASE="$(readlink -f "$CURRENT_LINK" || true)"
  fi
  install_release

  if [[ ! -d "$(deploy_assets)/systemd" ]]; then
    remove_failed_release
    die "deploy assets not found at $(deploy_assets); set HARDVOXEL_BIN_DIR to a release directory that includes deploy/"
  fi

  if [[ $UPGRADE_BINARIES -eq 1 ]]; then
    install_caddy
  else
    log "Keeping the current Caddy (use --upgrade-binaries to update)"
    [[ -x /usr/local/bin/caddy ]] || install_caddy
  fi

  log "Stopping the daemon (applications and ingress stay online)"
  systemctl stop hardvoxel-daemon.service 2>/dev/null || true

  if ! backup_state; then
    restore_binaries
    remove_failed_release
    systemctl start hardvoxel-daemon.service 2>/dev/null || true
    die "could not back up state; the existing release was not changed"
  fi

  set -E
  trap 'on_upgrade_error' ERR
  prepare_current
  install_units
  write_env
  write_control_host
  upgrade_caddy_config
  switch_release "$RELEASE_DIR"
  install_wrappers
  trap - ERR

  if start_services; then
    cleanup_binaries
    cleanup_releases
    summary_upgrade
    return
  fi

  rollback_upgrade "the new release did not become healthy; rolling back"
}

summary() {
  cat <<EOF

Hardvoxel is installed.

Control plane: https://${CONTROL_HOST}
Runtime:       ${RUNTIME}
Release:       ${RELEASE_DIR}
Caddy profile: ${CADDY_PROFILE}
State:         ${STATE_DIR}
Caddy data:    ${CADDY_STATE_DIR}

Next, on this server:

  hardvoxel admin token create --name laptop

Then, from your project directory:

  hardvoxel login https://${CONTROL_HOST}
  hardvoxel up

Make sure ${CONTROL_HOST} and your app hostnames point at this server, and that
ports 80 and 443 are open in the firewall. Caddy will issue TLS once DNS is correct.
EOF
}

uninstall_hardvoxel() {
  require_root
  log "Stopping and disabling services"
  systemctl disable --now hardvoxel-daemon.service hardvoxel-caddy.service 2>/dev/null || true

  local runtime=""
  if command -v docker >/dev/null 2>&1 && timeout 5 docker info >/dev/null 2>&1; then
    runtime="docker"
  elif command -v podman >/dev/null 2>&1 && timeout 10 podman info >/dev/null 2>&1; then
    runtime="podman"
  fi

  if [[ -n "$runtime" ]]; then
    log "Removing Hardvoxel containers and networks"
    local containers
    containers="$("$runtime" ps -aq --filter label=hardvoxel.project 2>/dev/null || true)"
    if [[ -n "$containers" ]]; then
      # Word splitting is intentional: these are container IDs.
      "$runtime" rm -f $containers >/dev/null 2>&1 || true
    fi

    local networks network
    networks="$("$runtime" network ls -q --filter label=hardvoxel.project 2>/dev/null || true)"
    for network in $networks; do
      "$runtime" network rm "$network" >/dev/null 2>&1 || true
    done
  else
    warn "could not detect a usable container runtime; containers were not removed"
  fi

  rm -f "${SYSTEMD_DIR}/hardvoxel-daemon.service" "${SYSTEMD_DIR}/hardvoxel-caddy.service"
  systemctl daemon-reload
  rm -f /usr/local/bin/hardvoxel /usr/local/bin/hardvoxel-daemon /usr/local/bin/caddy.previous
  rm -rf "$INSTALL_ROOT" /run/hardvoxel /run/hardvoxel-caddy

  if [[ $PURGE -eq 1 ]]; then
    log "Removing state, config, and Caddy data"
    rm -rf "$STATE_DIR" "$CADDY_STATE_DIR" "$CONFIG_DIR"
    rm -f /usr/local/bin/caddy
  fi

  echo
  echo "Hardvoxel services and binaries removed."
  if [[ $PURGE -eq 0 ]]; then
    echo "State and configuration were preserved. Use --purge --yes to remove them."
  fi
}

main() {
  parse_args "$@"

  if [[ $UNINSTALL -eq 1 ]]; then
    uninstall_hardvoxel
    return
  fi

  require_root
  check_os
  detect_arch
  detect_install
  check_runtime
  check_encryption

  TMP="$(mktemp -d /tmp/hardvoxel-install.XXXXXX)"
  trap 'rm -rf "$TMP"' EXIT

  if [[ $UPGRADE -eq 1 ]]; then
    upgrade_hardvoxel
    return
  fi

  stop_existing
  check_ports
  check_dns

  install_user
  install_dirs
  install_caddy
  fetch_release
  install_release
  switch_release "$RELEASE_DIR"
  install_wrappers
  install_units
  write_env
  write_control_host
  render_caddy
  if ! start_services; then
    die "services did not start; inspect journalctl -u hardvoxel-daemon"
  fi
  cleanup_binaries
  summary
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  main "$@"
fi
