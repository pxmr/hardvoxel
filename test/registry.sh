#!/usr/bin/env bash
set -euo pipefail

# Real private-registry integration test.
#
# Starts a local registry with htpasswd auth, pushes an nginx image, then:
#   1. deploys with no registry credentials and expects a failure;
#   2. restarts the daemon with credentials and expects a working container.
#
# This exercises the runtime's real pull path. It does not use Caddy; route
# behavior is covered by test/e2e.sh.
#
# Environment:
#   HARDVOXEL_DOCKER          podman or docker (default: auto-detect)
#   HARDVOXEL_CLI             hardvoxel binary (default: dist/hardvoxel)
#   HARDVOXEL_DAEMON          hardvoxel-daemon binary (default: dist/hardvoxel-daemon)
#   HARDVOXEL_REGISTRY_PORT   registry listener (default: 15000)
#   HARDVOXEL_REGISTRY_API_PORT daemon API (default: 18789)
#   HARDVOXEL_REGISTRY_KEEP=1 keep the temporary directory

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BASE="$(mktemp -d /tmp/hardvoxel-registry.XXXXXX)"
RUNTIME="${HARDVOXEL_DOCKER:-}"
if [[ -z "$RUNTIME" ]]; then
  if command -v podman >/dev/null 2>&1; then
    RUNTIME=podman
  elif command -v docker >/dev/null 2>&1; then
    RUNTIME=docker
  else
    echo "error: Podman or Docker is required" >&2
    exit 1
  fi
fi

# Force the Engine API path when the rootful Docker socket is available.
if [[ "$RUNTIME" == "docker" && -S /var/run/docker.sock ]]; then
  export HARDVOXEL_RUNTIME=engine
fi

REGISTRY_PORT="${HARDVOXEL_REGISTRY_PORT:-15000}"
API_PORT="${HARDVOXEL_REGISTRY_API_PORT:-18789}"
REGISTRY_HOST="127.0.0.1:${REGISTRY_PORT}"
REGISTRY_NAME="hv-registry-$$"
REGISTRY_USER="e2e"
REGISTRY_PASSWORD="e2e-secret"
PROJECT="hvreg-$$"
CLI="${HARDVOXEL_CLI:-$ROOT/dist/hardvoxel}"
DAEMON="${HARDVOXEL_DAEMON:-$ROOT/dist/hardvoxel-daemon}"
DAEMON_PID=""
REGISTRY_IMAGE="${REGISTRY_HOST}/hardvoxel/nginx:1"

cleanup() {
  set +e
  [[ -n "$DAEMON_PID" ]] && kill "$DAEMON_PID" 2>/dev/null
  local ids
  mapfile -t ids < <("$RUNTIME" ps -aq --filter "label=hardvoxel.project=$PROJECT" 2>/dev/null)
  [[ ${#ids[@]} -gt 0 ]] && "$RUNTIME" rm -f "${ids[@]}" >/dev/null 2>&1
  "$RUNTIME" network rm "hv-$PROJECT" >/dev/null 2>&1
  "$RUNTIME" rm -f "$REGISTRY_NAME" >/dev/null 2>&1
  "$RUNTIME" rmi "$REGISTRY_IMAGE" >/dev/null 2>&1
  wait 2>/dev/null
  if [[ "${HARDVOXEL_REGISTRY_KEEP:-0}" == "1" ]]; then
    echo "registry test files kept at $BASE"
  else
    rm -rf "$BASE"
  fi
}
trap cleanup EXIT

need() {
  command -v "$1" >/dev/null 2>&1 || { echo "error: missing $1" >&2; exit 1; }
}

need curl
need python3
need ss
need "$RUNTIME"

if [[ ! -x "$CLI" || ! -x "$DAEMON" ]]; then
  command -v make >/dev/null 2>&1 || { echo "error: make is required" >&2; exit 1; }
  make -C "$ROOT" build
fi

if ss -ltn 2>/dev/null | awk '{print $4}' | grep -Eq ":(${REGISTRY_PORT}|${API_PORT})$"; then
  echo "error: ports ${REGISTRY_PORT} or ${API_PORT} are already in use" >&2
  exit 1
fi

mkdir -p "$BASE/registry-auth" "$BASE/docker" "$BASE/docker-bad"
"$RUNTIME" run --rm --entrypoint htpasswd docker.io/library/httpd:2 \
  -Bbn "$REGISTRY_USER" "$REGISTRY_PASSWORD" >"$BASE/registry-auth/htpasswd"
"$RUNTIME" run -d --name "$REGISTRY_NAME" \
  -p "127.0.0.1:${REGISTRY_PORT}:5000" \
  -v "$BASE/registry-auth:/auth:ro,Z" \
  -e REGISTRY_AUTH=htpasswd \
  -e REGISTRY_AUTH_HTPASSWD_REALM=hardvoxel-e2e \
  -e REGISTRY_AUTH_HTPASSWD_PATH=/auth/htpasswd \
  docker.io/library/registry:2 >/dev/null

CODE=""
for _ in $(seq 1 100); do
  CODE="$(curl -s -o /dev/null -w '%{http_code}' "http://${REGISTRY_HOST}/v2/" || true)"
  [[ "$CODE" == "401" ]] && break
  sleep 0.1
done
[[ "$CODE" == "401" ]] || {
  "$RUNTIME" logs "$REGISTRY_NAME" >&2 || true
  echo "error: registry did not require auth (status $CODE)" >&2
  exit 1
}

cat >"$BASE/registries.conf" <<EOF
[[registry]]
location = "${REGISTRY_HOST}"
insecure = true
EOF
export CONTAINERS_REGISTRIES_CONF="$BASE/registries.conf"
export DOCKER_CONFIG="$BASE/docker"
export REGISTRY_AUTH_FILE="$BASE/auth.json"

if [[ "$RUNTIME" == "docker" ]]; then
  printf '%s' "$REGISTRY_PASSWORD" |
    "$RUNTIME" login -u "$REGISTRY_USER" --password-stdin "$REGISTRY_HOST" >/dev/null
else
  "$RUNTIME" login --tls-verify=false --authfile "$BASE/auth.json" \
    -u "$REGISTRY_USER" -p "$REGISTRY_PASSWORD" "$REGISTRY_HOST" >/dev/null
fi

"$RUNTIME" tag nginx:1.27-alpine "$REGISTRY_IMAGE"
if [[ "$RUNTIME" == "docker" ]]; then
  "$RUNTIME" push "$REGISTRY_IMAGE" >/dev/null
else
  "$RUNTIME" push --tls-verify=false "$REGISTRY_IMAGE" >/dev/null
fi
# Drop the local tag so the deploy must contact the registry.
"$RUNTIME" rmi "$REGISTRY_IMAGE" >/dev/null 2>&1 || true

start_daemon() {
  local docker_config="$1"
  local auth_file="$2"
  HARDVOXEL_DOCKER="$RUNTIME" \
    DOCKER_CONFIG="$docker_config" \
    REGISTRY_AUTH_FILE="$auth_file" \
    CONTAINERS_REGISTRIES_CONF="$CONTAINERS_REGISTRIES_CONF" \
    "$DAEMON" \
    --state "$BASE/state.db" \
    --api "127.0.0.1:${API_PORT}" \
    --admin-socket "$BASE/admin.sock" \
    --secret-root "$BASE/secrets" \
    --secret-run-root "$BASE/run/secrets" \
    --reconcile-interval 0 \
    >"$BASE/daemon.log" 2>&1 &
  DAEMON_PID=$!
  for _ in $(seq 1 100); do
    curl -fsS "http://127.0.0.1:${API_PORT}/v1/health" >/dev/null 2>&1 && [[ -S "$BASE/admin.sock" ]] && return 0
    sleep 0.1
  done
  tail -n 50 "$BASE/daemon.log" >&2 || true
  return 1
}

stop_daemon() {
  [[ -n "$DAEMON_PID" ]] || return 0
  kill "$DAEMON_PID" 2>/dev/null || true
  wait "$DAEMON_PID" 2>/dev/null || true
  DAEMON_PID=""
}

cat >"$BASE/hardvoxel.json" <<JSON
{
  "version": 1,
  "project": "$PROJECT",
  "services": {
    "web": {
      "image": "$REGISTRY_IMAGE",
      "domain": "registry.test",
      "port": 80
    }
  }
}
JSON

export HARDVOXEL_CONFIG="$BASE/cli.json"

# Phase 1: no credentials. The pull must fail before a container is created.
start_daemon "$BASE/docker-bad" "$BASE/auth-bad.json"
TOKEN="$(
  "$CLI" admin token create --name registry --admin-socket "$BASE/admin.sock" --json |
    python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])'
)"
printf '%s\n' "$TOKEN" | "$CLI" login "http://127.0.0.1:${API_PORT}" --token-stdin --server registry >/dev/null

if "$CLI" up --config "$BASE/hardvoxel.json" --server registry >/dev/null 2>"$BASE/bad-up.err"; then
  echo "error: deploy without registry credentials succeeded" >&2
  exit 1
fi
if "$RUNTIME" ps -aq --filter "label=hardvoxel.project=$PROJECT" | grep -q .; then
  echo "error: failed registry pull left a container behind" >&2
  exit 1
fi

# Phase 2: restart with credentials. The same deploy must now pull and run.
stop_daemon
start_daemon "$BASE/docker" "$BASE/auth.json"
"$CLI" up --config "$BASE/hardvoxel.json" --server registry >/dev/null

CONTAINER="$("$RUNTIME" ps -q --filter "label=hardvoxel.project=$PROJECT" --filter label=hardvoxel.service=web | head -n 1)"
[[ -n "$CONTAINER" ]] || { echo "error: container was not created" >&2; exit 1; }
IMAGE="$("$RUNTIME" inspect --format '{{.Config.Image}}' "$CONTAINER")"
[[ "$IMAGE" == "$REGISTRY_IMAGE" ]] || { echo "error: container image = $IMAGE" >&2; exit 1; }
ADDR="$("$RUNTIME" port "$CONTAINER" 80/tcp | head -n 1)"
[[ -n "$ADDR" ]] || { echo "error: no published port" >&2; exit 1; }
curl -fsS "http://${ADDR}/" | grep -q 'Welcome to nginx'

echo "registry ok"
