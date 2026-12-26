#!/usr/bin/env bash
set -euo pipefail

# Offline ACME sandbox.
#
# Starts Pebble (a local ACME test CA), a host Caddy using the pebble profile,
# the Hardvoxel daemon, and a demo nginx project. The app certificate is issued
# through a real HTTP-01 challenge; nothing contacts a public CA.
#
# Usage:
#   test/sandbox/run.sh           # start and stay running
#   test/sandbox/run.sh --check   # verify, then tear down
#
# Environment:
#   HARDVOXEL_CADDY          existing Caddy binary (otherwise download 2.11.9)
#   HARDVOXEL_CLI            hardvoxel binary (default: dist/hardvoxel)
#   HARDVOXEL_DAEMON         hardvoxel-daemon binary (default: dist/hardvoxel-daemon)
#   HARDVOXEL_DOCKER         podman or docker (default: podman)
#   HARDVOXEL_SANDBOX_KEEP=1 keep the temporary directory

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
source "$ROOT/test/lib.sh"
source "$ROOT/deploy/caddy/release.env"

BASE="${HARDVOXEL_SANDBOX_DIR:-$(mktemp -d /tmp/hardvoxel-sandbox.XXXXXX)}"
API_PORT=18787
HTTP_PORT=18080
HTTPS_PORT=18443
CONTAINER="${HARDVOXEL_DOCKER:-}"
if [[ -z "$CONTAINER" ]]; then
  if command -v podman >/dev/null 2>&1; then
    CONTAINER="podman"
  elif command -v docker >/dev/null 2>&1; then
    CONTAINER="docker"
  else
    die "Podman or Docker is required"
  fi
fi
SANDBOX_PROJECT="sandbox"
PEBBLE_CONTAINER="hardvoxel-sandbox-pebble"
CADDY_PID=""
DAEMON_PID=""
CHECK=0

if [[ "${1:-}" == "--check" ]]; then
  CHECK=1
fi

cleanup() {
  set +e
  "$CONTAINER" rm -f "$PEBBLE_CONTAINER" >/dev/null 2>&1
  local ids
  mapfile -t ids < <("$CONTAINER" ps -aq --filter "label=hardvoxel.project=$SANDBOX_PROJECT" 2>/dev/null)
  [[ ${#ids[@]} -gt 0 ]] && "$CONTAINER" rm -f "${ids[@]}" >/dev/null 2>&1
  "$CONTAINER" network rm "hv-$SANDBOX_PROJECT" >/dev/null 2>&1
  [[ -n "$DAEMON_PID" ]] && kill "$DAEMON_PID" 2>/dev/null
  [[ -n "$CADDY_PID" ]] && kill "$CADDY_PID" 2>/dev/null
  wait 2>/dev/null
  if [[ "${HARDVOXEL_SANDBOX_KEEP:-0}" != "1" ]]; then
    rm -rf "$BASE"
  else
    echo "sandbox files kept at $BASE"
  fi
}
trap cleanup EXIT

need() {
  command -v "$1" >/dev/null 2>&1 || die "missing required command: $1"
}

need curl
need python3
need "$CONTAINER"
need ss

for port in 14000 15000 "$HTTP_PORT" "$HTTPS_PORT" 5002; do
  if ss -ltn 2>/dev/null | awk '{print $4}' | grep -Eq ":${port}$"; then
    die "port ${port} is already in use"
  fi
done

if [[ ! -x "$ROOT/dist/hardvoxel" || ! -x "$ROOT/dist/hardvoxel-daemon" ]]; then
  command -v make >/dev/null 2>&1 || die "make is required to build the binaries"
  log "Building Hardvoxel binaries"
  make -C "$ROOT" build
fi

CADDY_BIN="${HARDVOXEL_CADDY:-}"
if [[ -z "$CADDY_BIN" ]]; then
  CADDY_BIN="$BASE/caddy-bin/caddy"
  detect_arch
  mkdir -p "$BASE/caddy-download" "$BASE/caddy-bin"
  log "Downloading Caddy v${CADDY_VERSION}"
  download \
    "https://github.com/caddyserver/caddy/releases/download/v${CADDY_VERSION}/caddy_${CADDY_VERSION}_linux_${CADDY_ARCH}.tar.gz" \
    "$BASE/caddy-download/caddy.tar.gz"
  local_sha="CADDY_SHA_${CADDY_ARCH^^}"
  verify_sha512 "$BASE/caddy-download/caddy.tar.gz" "${!local_sha}"
  tar -xzf "$BASE/caddy-download/caddy.tar.gz" -C "$BASE/caddy-download" caddy
  install -m 0755 "$BASE/caddy-download/caddy" "$CADDY_BIN"
fi
[[ -x "$CADDY_BIN" ]] || die "Caddy is not executable: $CADDY_BIN"

mkdir -p "$BASE/caddy/data" "$BASE/caddy/config" "$BASE/secrets"
cat >"$BASE/pebble.json" <<'JSON'
{
  "pebble": {
    "listenAddress": "0.0.0.0:14000",
    "managementListenAddress": "0.0.0.0:15000",
    "certificate": "test/certs/localhost/cert.pem",
    "privateKey": "test/certs/localhost/key.pem",
    "httpPort": 5002,
    "tlsPort": 5001,
    "ocspResponderURL": "",
    "externalAccountBindingRequired": false,
    "domainBlocklist": [],
    "keyAlgorithm": "ecdsa"
  }
}
JSON

log "Starting Pebble"
"$CONTAINER" run -d --name "$PEBBLE_CONTAINER" \
  --add-host app.test:host-gateway \
  --add-host deploy.test:host-gateway \
  -e PEBBLE_VA_NOSLEEP=1 \
  -e PEBBLE_WFE_NONCEREJECT=0 \
  -p 127.0.0.1:14000:14000 \
  -p 127.0.0.1:15000:15000 \
  -v "$BASE/pebble.json:/test/config/sandbox.json:ro,Z" \
  ghcr.io/letsencrypt/pebble:latest -config /test/config/sandbox.json >/dev/null

for _ in $(seq 1 100); do
  if curl -fk https://127.0.0.1:15000/roots/0 -o "$BASE/root.crt" 2>/dev/null; then
    break
  fi
  sleep 0.2
done
[[ -s "$BASE/root.crt" ]] || {
  "$CONTAINER" logs "$PEBBLE_CONTAINER" >&2 || true
  die "Pebble did not start"
}
"$CONTAINER" cp "$PEBBLE_CONTAINER:/test/certs/pebble.minica.pem" "$BASE/minica.pem" >/dev/null

sed \
  -e "s/deploy\\.example\\.com/deploy.test/g" \
  -e "s#https://pebble:14000/dir#https://127.0.0.1:14000/dir#" \
  -e "s#/etc/hardvoxel/pebble-root.crt#$BASE/minica.pem#" \
  -e "s#unix//run/hardvoxel-caddy/admin.sock#unix/$BASE/caddy-admin.sock#" \
  -e "s#/var/lib/hardvoxel-caddy/access.log#$BASE/caddy/access.log#" \
  -e "s#127.0.0.1:8787#127.0.0.1:$API_PORT#" \
  "$ROOT/deploy/caddy/pebble.json" >"$BASE/caddy.json"

log "Starting Caddy"
XDG_DATA_HOME="$BASE/caddy/data" XDG_CONFIG_HOME="$BASE/caddy/config" \
  "$CADDY_BIN" run --config "$BASE/caddy.json" >"$BASE/caddy.log" 2>&1 &
CADDY_PID=$!
for _ in $(seq 1 50); do [[ -S "$BASE/caddy-admin.sock" ]] && break; sleep 0.1; done
[[ -S "$BASE/caddy-admin.sock" ]] || { cat "$BASE/caddy.log"; die "Caddy did not start"; }

log "Starting Hardvoxel daemon"
HARDVOXEL_DOCKER="$CONTAINER" "$ROOT/dist/hardvoxel-daemon" \
  --state "$BASE/state.db" \
  --api "127.0.0.1:$API_PORT" \
  --admin-socket "$BASE/admin.sock" \
  --secret-root "$BASE/secrets" \
  --secret-run-root "$BASE/run" \
  --caddy-admin "unix/$BASE/caddy-admin.sock" \
  --reconcile-interval 0 >"$BASE/daemon.log" 2>&1 &
DAEMON_PID=$!
for _ in $(seq 1 50); do
  curl -fsS "http://127.0.0.1:$API_PORT/v1/health" >/dev/null 2>&1 && [[ -S "$BASE/admin.sock" ]] && break
  sleep 0.1
done
[[ -S "$BASE/admin.sock" ]] || { cat "$BASE/daemon.log" >&2; die "daemon admin socket did not start"; }

export HARDVOXEL_CONFIG="$BASE/cli.json"
TOKEN="$("$ROOT/dist/hardvoxel" admin token create --name sandbox --admin-socket "$BASE/admin.sock" --json |
  python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])')"
printf '%s\n' "$TOKEN" | "$ROOT/dist/hardvoxel" login "http://127.0.0.1:$API_PORT" --token-stdin --server sandbox >/dev/null

cat >"$BASE/hardvoxel.json" <<'JSON'
{
  "version": 1,
  "project": "sandbox",
  "services": {
    "web": {
      "image": "nginx:1.27-alpine",
      "domain": "app.test",
      "port": 80
    }
  }
}
JSON
"$ROOT/dist/hardvoxel" up --config "$BASE/hardvoxel.json" --server sandbox >/dev/null

log "Waiting for the Pebble-issued app certificate"
for _ in $(seq 1 150); do
  if curl -fsS --cacert "$BASE/root.crt" \
    --resolve "app.test:$HTTPS_PORT:127.0.0.1" \
    "https://app.test:$HTTPS_PORT/" >/dev/null 2>&1; then
    break
  fi
  sleep 0.2
done
curl -fsS --cacert "$BASE/root.crt" \
  --resolve "app.test:$HTTPS_PORT:127.0.0.1" \
  "https://app.test:$HTTPS_PORT/" | grep -q 'Welcome to nginx'
curl -fsS --cacert "$BASE/root.crt" \
  --resolve "deploy.test:$HTTPS_PORT:127.0.0.1" \
  "https://deploy.test:$HTTPS_PORT/v1/health" >/dev/null
STATUS="$(curl -s -o /dev/null -w '%{http_code}' \
  --resolve "app.test:$HTTP_PORT:127.0.0.1" \
  "http://app.test:$HTTP_PORT/")"
[[ "$STATUS" == "308" || "$STATUS" == "301" ]] || die "HTTP did not redirect to HTTPS (status $STATUS)"

if [[ $CHECK -eq 1 ]]; then
  echo "sandbox ok"
  exit 0
fi

cat <<EOF

ACME sandbox is running.

App:       https://app.test:${HTTPS_PORT}
Control:   https://deploy.test:${HTTPS_PORT}
CA cert:   ${BASE}/root.crt
Project:   ${BASE}/hardvoxel.json

For a browser, add these to /etc/hosts:

  127.0.0.1 app.test deploy.test

Trust ${BASE}/root.crt in the browser, or use curl with --cacert.
Press Ctrl-C to stop and remove the sandbox.
EOF

wait "$CADDY_PID"
