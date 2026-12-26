#!/usr/bin/env bash
set -euo pipefail

# Real runtime + Caddy smoke test. This is not part of `bun test` because it
# needs Podman or Docker, a container image, and a Caddy binary.
#
# Usage:
#   test/e2e.sh
#
# Environment:
#   HARDVOXEL_DOCKER          podman or docker (default: auto-detect)
#   HARDVOXEL_DAEMON          path to hardvoxel-daemon (default: dist/hardvoxel-daemon)
#   HARDVOXEL_CLI             path to hardvoxel (default: dist/hardvoxel)
#   HARDVOXEL_CADDY           path to an existing Caddy 2.x binary
#   HARDVOXEL_E2E_HTTP_PORT   Caddy listener (default: 18080)
#   HARDVOXEL_E2E_API_PORT    daemon API (default: 18787)
#   HARDVOXEL_E2E_KEEP=1      keep the temporary directory

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
source "$ROOT/test/lib.sh"
source "$ROOT/deploy/caddy/release.env"

detect_arch

BASE="${HARDVOXEL_E2E_DIR:-$(mktemp -d /tmp/hardvoxel-e2e.XXXXXX)}"
RUN="$BASE/run"
STATE="$BASE/state"
HTTP_PORT="${HARDVOXEL_E2E_HTTP_PORT:-18080}"
API_PORT="${HARDVOXEL_E2E_API_PORT:-18787}"
PROJECT_A="hve2e-a-$$"
PROJECT_B="hve2e-b-$$"
DAEMON_PID=""
CADDY_PID=""
TMP="$BASE/tmp"

mkdir -p "$RUN" "$STATE" "$TMP"

RUNTIME="${HARDVOXEL_DOCKER:-}"
if [[ -z "$RUNTIME" ]]; then
  if command -v podman >/dev/null 2>&1; then
    RUNTIME="podman"
  elif command -v docker >/dev/null 2>&1; then
    RUNTIME="docker"
  else
    die "podman or docker is required"
  fi
fi

if ss -ltn 2>/dev/null | awk '{print $4}' | grep -Eq ":(${HTTP_PORT}|${API_PORT})$"; then
  die "ports ${HTTP_PORT} or ${API_PORT} are already in use"
fi

# Force the Engine API path when the rootful Docker socket is available.
if [[ "$RUNTIME" == "docker" && -S /var/run/docker.sock ]]; then
  export HARDVOXEL_RUNTIME=engine
fi

cleanup() {
  set +e
  local ids
  mapfile -t ids < <("$RUNTIME" ps -aq --filter "label=hardvoxel.project=$PROJECT_A" 2>/dev/null)
  [[ ${#ids[@]} -gt 0 ]] && "$RUNTIME" rm -f "${ids[@]}" >/dev/null 2>&1
  mapfile -t ids < <("$RUNTIME" ps -aq --filter "label=hardvoxel.project=$PROJECT_B" 2>/dev/null)
  [[ ${#ids[@]} -gt 0 ]] && "$RUNTIME" rm -f "${ids[@]}" >/dev/null 2>&1
  "$RUNTIME" network rm "hv-$PROJECT_A" "hv-$PROJECT_B" >/dev/null 2>&1
  "$RUNTIME" volume rm "$PROJECT_B-cache" "$PROJECT_B-run" >/dev/null 2>&1
  [[ -n "$DAEMON_PID" ]] && kill "$DAEMON_PID" 2>/dev/null
  [[ -n "$CADDY_PID" ]] && kill "$CADDY_PID" 2>/dev/null
  wait 2>/dev/null
  [[ "${HARDVOXEL_E2E_KEEP:-0}" == "1" ]] || rm -rf "$BASE"
}
trap cleanup EXIT

CADDY_BIN="${HARDVOXEL_CADDY:-}"
if [[ -z "$CADDY_BIN" ]]; then
  CADDY_BIN="$TMP/caddy"
  download \
    "https://github.com/caddyserver/caddy/releases/download/v${CADDY_VERSION}/caddy_${CADDY_VERSION}_linux_${CADDY_ARCH}.tar.gz" \
    "$TMP/caddy.tar.gz"
  case "$CADDY_ARCH" in
    amd64) caddy_sha="$CADDY_SHA_AMD64" ;;
    arm64) caddy_sha="$CADDY_SHA_ARM64" ;;
    *) die "unsupported architecture: $CADDY_ARCH" ;;
  esac
  verify_sha512 "$TMP/caddy.tar.gz" "$caddy_sha"
  tar -xzf "$TMP/caddy.tar.gz" -C "$TMP" caddy
fi
[[ -x "$CADDY_BIN" ]] || die "Caddy is not executable: $CADDY_BIN"

cat >"$BASE/caddy.json" <<JSON
{
  "admin": { "listen": "unix/$RUN/caddy-admin.sock" },
  "logging": {
    "logs": {
      "access": {
        "level": "INFO",
        "include": ["http.log.access"],
        "writer": { "output": "file", "filename": "$BASE/access.log" }
      }
    }
  },
  "apps": {
    "http": {
      "servers": {
        "srv0": {
          "listen": ["127.0.0.1:${HTTP_PORT}"],
          "automatic_https": { "disable": true },
          "logs": { "default_logger_name": "access" },
          "routes": [
            {
              "@id": "hardvoxel-control",
              "match": [{ "host": ["deploy.test"] }],
              "handle": [
                { "handler": "reverse_proxy", "upstreams": [{ "dial": "127.0.0.1:${API_PORT}" }] }
              ]
            },
            { "@id": "hardvoxel-apps", "handle": [{ "handler": "subroute", "routes": [] }] },
            { "handle": [{ "handler": "static_response", "status_code": 404 }] }
          ]
        }
      }
    }
  }
}
JSON

XDG_DATA_HOME="$RUN/caddy/data" XDG_CONFIG_HOME="$RUN/caddy/config" \
  "$CADDY_BIN" run --config "$BASE/caddy.json" >"$BASE/caddy.log" 2>&1 &
CADDY_PID=$!
for _ in $(seq 1 50); do [[ -S "$RUN/caddy-admin.sock" ]] && break; sleep 0.1; done
[[ -S "$RUN/caddy-admin.sock" ]] || { cat "$BASE/caddy.log"; die "Caddy did not start"; }

start_daemon() {
  HARDVOXEL_DOCKER="$RUNTIME" "$HARDVOXEL_DAEMON" \
    --state "$STATE/state.db" \
    --api "127.0.0.1:${API_PORT}" \
    --admin-socket "$RUN/admin.sock" \
    --secret-root "$STATE/secrets" \
    --secret-run-root "$STATE/run/secrets" \
    --caddy-admin "unix/$RUN/caddy-admin.sock" \
    --access-log "$BASE/access.log" \
    --reconcile-interval 0 \
    >"$BASE/daemon.log" 2>&1 &
  DAEMON_PID=$!

  for _ in $(seq 1 100); do
    curl -fsS "http://127.0.0.1:${API_PORT}/v1/health" >/dev/null 2>&1 && return 0
    sleep 0.1
  done
  tail -n 50 "$BASE/daemon.log" >&2 || true
  return 1
}

cli() {
  "$HARDVOXEL_CLI" "$@"
}

route_status() {
  curl -s -o /dev/null -w '%{http_code}' -H "Host: $1" "http://127.0.0.1:${HTTP_PORT}/"
}

assert_ok() {
  [[ "$(route_status "$1")" == "200" ]] || die "expected 200 for $1"
  curl -fsS -H "Host: $1" "http://127.0.0.1:${HTTP_PORT}/" | grep -q 'Welcome to nginx'
}

assert_missing() {
  [[ "$(route_status "$1")" == "404" ]] || die "expected 404 for $1"
}

assert_hardening() {
  local project="$1" pids="$2" readonly="$3" container
  container="$("$RUNTIME" ps -q --filter "label=hardvoxel.project=$project" --filter label=hardvoxel.service=web | head -n 1)"
  [[ -n "$container" ]] || die "container for $project was not created"
  "$RUNTIME" inspect "$container" | python3 -c '
import json, sys
host = json.load(sys.stdin)[0]["HostConfig"]
expected_pids = int(sys.argv[1])
expected_readonly = sys.argv[2] == "true"
if int(host.get("PidsLimit") or 0) != expected_pids:
    raise SystemExit("pids limit = %s, want %s" % (host.get("PidsLimit"), expected_pids))
options = host.get("SecurityOpt") or []
if not any("no-new-privileges" in str(option) for option in options):
    raise SystemExit(f"missing no-new-privileges: {options}")
if bool(host.get("Privileged")):
    raise SystemExit("container is privileged")
if bool(host.get("ReadonlyRootfs")) != expected_readonly:
    raise SystemExit("readonly root = %s, want %s" % (host.get("ReadonlyRootfs"), expected_readonly))
' "$pids" "$readonly" || die "container hardening check failed for $project"
}

start_daemon
export HARDVOXEL_CONFIG="$BASE/cli.json"

TOKEN="$(
  cli admin token create --name e2e --admin-socket "$RUN/admin.sock" --json |
    python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])'
)"
printf '%s\n' "$TOKEN" | cli login "http://127.0.0.1:${API_PORT}" --token-stdin --server e2e >/dev/null

printf 's3cret\n' | cli secret set db_password --project "$PROJECT_A" --admin-socket "$RUN/admin.sock" >/dev/null

cat >"$BASE/app-a.json" <<JSON
{
  "version": 1,
  "project": "$PROJECT_A",
  "services": {
    "web": {
      "image": "nginx:1.27-alpine",
      "domain": "a.test",
      "port": 80,
      "secrets": ["db_password"],
      "env_from_secrets": { "DB_PASSWORD": "db_password" }
    }
  }
}
JSON
cat >"$BASE/beta.json" <<JSON
{
  "version": 1,
  "project": "$PROJECT_B",
  "services": { "web": {
    "image": "nginx:1.27-alpine",
    "domain": "b.test",
    "port": 80,
    "read_only": true,
    "resources": {"pids": 256},
    "volumes": ["$PROJECT_B-cache:/var/cache/nginx", "$PROJECT_B-run:/run"]
  } }
}
JSON

cli up --config "$BASE/app-a.json" --server e2e >/dev/null
assert_ok a.test

for _ in $(seq 1 20); do
  cli access-logs --project "$PROJECT_A" --no-follow --lines 20 --server e2e 2>/dev/null | grep -q "a.test" && break
  sleep 0.1
done
cli access-logs --project "$PROJECT_A" --no-follow --lines 20 --server e2e | grep -q "a.test" ||
  die "access logs did not include a.test"
cli metrics "$PROJECT_A" --server e2e --json | grep -q '"service": "web"' ||
  die "metrics did not include the web service"

for _ in $(seq 1 30); do
  cli logs web --project "$PROJECT_A" --no-follow --server e2e 2>/dev/null | grep -q 'GET / HTTP' && break
  sleep 0.1
done
cli logs web --project "$PROJECT_A" --no-follow --server e2e | grep -q 'GET / HTTP' ||
  die "container logs did not include the request"

CONTAINER="$("$RUNTIME" ps -q --filter "label=hardvoxel.project=$PROJECT_A" --filter label=hardvoxel.service=web | head -n 1)"
[[ -n "$CONTAINER" ]] || die "container was not created"
[[ "$("$RUNTIME" exec "$CONTAINER" cat /run/secrets/db_password)" == "s3cret" ]] ||
  die "secret file was not mounted"
[[ "$("$RUNTIME" exec "$CONTAINER" printenv DB_PASSWORD)" == "s3cret" ]] ||
  die "secret environment variable was not set"
assert_hardening "$PROJECT_A" 512 false

cli up --config "$BASE/beta.json" --server e2e >/dev/null
assert_ok a.test
assert_ok b.test
assert_hardening "$PROJECT_B" 256 true

cli up --config "$BASE/app-a.json" --server e2e >/dev/null
assert_ok b.test

cat >"$BASE/app-a-bad.json" <<JSON
{
  "version": 1,
  "project": "$PROJECT_A",
  "services": { "web": { "image": "nginx:definitely-missing-tag", "domain": "broken.test", "port": 80 } }
}
JSON
if cli up --config "$BASE/app-a-bad.json" --server e2e >/dev/null 2>&1; then
  die "expected the bad deploy to fail"
fi
assert_ok a.test
assert_ok b.test

cat >"$BASE/app-a-new-domain.json" <<JSON
{
  "version": 1,
  "project": "$PROJECT_A",
  "services": { "web": { "image": "nginx:1.27-alpine", "domain": "a2.test", "port": 80 } }
}
JSON
cli up --config "$BASE/app-a-new-domain.json" --server e2e >/dev/null
assert_ok a2.test
assert_missing a.test

FIRST_A="$(
  cli deployments --project "$PROJECT_A" --server e2e --json |
    python3 -c 'import json,sys; print(json.load(sys.stdin)["deployments"][-1]["id"])'
)"
cli rollback "$FIRST_A" --config "$BASE/app-a.json" --server e2e >/dev/null
assert_ok a.test
assert_missing a2.test
assert_ok b.test

cli down --project "$PROJECT_B" --server e2e >/dev/null
assert_missing b.test
assert_ok a.test

kill "$DAEMON_PID"
wait "$DAEMON_PID" 2>/dev/null || true
DAEMON_PID=""
assert_ok a.test

start_daemon
assert_ok a.test

echo "e2e ok"
