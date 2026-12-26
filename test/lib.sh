#!/usr/bin/env bash
# Shared shell helpers for integration tests.
set -euo pipefail

log() { printf '\n==> %s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }

download() {
  local url="$1" destination="$2" proto="=https"
  if [[ "$url" == http://* ]]; then
    proto="=http,https"
  fi
  curl -fL --proto "$proto" --tlsv1.2 --retry 3 --retry-delay 2 \
    --connect-timeout 15 -o "$destination" "$url"
}

verify_sha() {
  local file="$1" expected="$2"
  printf '%s  %s\n' "$expected" "$file" | sha256sum -c - >/dev/null
}

verify_sha512() {
  local file="$1" expected="$2"
  printf '%s  %s\n' "$expected" "$file" | sha512sum -c - >/dev/null
}

detect_arch() {
  # shellcheck disable=SC2034  # consumed by callers after sourcing
  case "$(uname -m)" in
    x86_64 | amd64) CADDY_ARCH="amd64" ;;
    aarch64 | arm64) CADDY_ARCH="arm64" ;;
    *) die "unsupported architecture: $(uname -m)" ;;
  esac
}
