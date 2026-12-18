#!/usr/bin/env bash
set -euo pipefail

# Runs inside the disposable Debian VM created by test/vm/run.sh.
# It is not intended to be run directly on the host.

VERSION_A="${HARDVOXEL_VM_VERSION_A:?missing HARDVOXEL_VM_VERSION_A}"
VERSION_B="${HARDVOXEL_VM_VERSION_B:?missing HARDVOXEL_VM_VERSION_B}"
ROOT="${HOME}/hv"

log() { printf '\n==> %s\n' "$*"; }
die() { printf 'guest error: %s\n' "$*" >&2; exit 1; }

on_exit() {
  local status
  status=$?
  if [[ $status -ne 0 ]]; then
    set +e
    echo "--- guest failure (exit $status) ---" >&2
    sudo systemctl status hardvoxel-daemon.service hardvoxel-caddy.service --no-pager >&2 2>&1
    sudo journalctl -u hardvoxel-daemon.service -u hardvoxel-caddy.service -n 80 --no-pager >&2 2>&1
  fi
}
trap on_exit EXIT

wait_https() {
  local url="$1" expected="$2" body
  for _ in $(seq 1 60); do
    if body="$(curl -fsS --max-time 3 "$url" 2>/dev/null)"; then
      if [[ "$body" == *"$expected"* ]]; then
        return 0
      fi
    fi
    sleep 1
  done
  return 1
}

assert_services_active() {
  local unit
  for unit in hardvoxel-daemon.service hardvoxel-caddy.service; do
    systemctl is-active --quiet "$unit" || die "$unit is not active"
    systemctl is-enabled --quiet "$unit" || die "$unit is not enabled"
  done
}

log "Installing Docker and prerequisites"
sudo apt-get update -qq
sudo env DEBIAN_FRONTEND=noninteractive apt-get install -y -qq ca-certificates curl docker.io >/dev/null
sudo systemctl enable --now docker
sudo docker info >/dev/null

if ! grep -qE '(^|[[:space:]])control\.test([[:space:]]|$)' /etc/hosts; then
  echo '127.0.0.1 control.test app.test' | sudo tee -a /etc/hosts >/dev/null
fi

log "Fresh install ($VERSION_A)"
sudo env HARDVOXEL_BIN_DIR="$ROOT/release-a" HARDVOXEL_VERSION="$VERSION_A" \
  bash "$ROOT/install.sh" --control-host control.test --caddy-profile internal --runtime docker
assert_services_active
[[ "$(hardvoxel version)" == "$("$ROOT/release-a/hardvoxel" version)" ]] || die "installed CLI version mismatch"
[[ -x /usr/local/bin/caddy ]] || die "Caddy was not installed"

log "Trusting Caddy internal CA"
CA_ROOT=""
for _ in $(seq 1 60); do
  CA_ROOT="$(sudo find /var/lib/hardvoxel-caddy -type f -name root.crt 2>/dev/null | head -n 1)"
  [[ -n "$CA_ROOT" ]] && break
  curl -ksS --max-time 2 https://control.test/v1/health >/dev/null 2>&1 || true
  sleep 1
done
[[ -n "$CA_ROOT" ]] || die "Caddy internal root certificate was not created"
sudo install -m 0644 "$CA_ROOT" /usr/local/share/ca-certificates/hardvoxel-internal.crt
sudo update-ca-certificates >/dev/null
for _ in $(seq 1 30); do
  curl -fsS --max-time 3 https://control.test/v1/health >/dev/null 2>&1 && break
  sleep 1
done
curl -fsS --max-time 3 https://control.test/v1/health >/dev/null || die "control plane TLS check failed"

log "Creating token and logging in"
TOKEN="$(sudo hardvoxel admin token create --name vm-test | sed -n 's/^Token created: //p')"
[[ -n "$TOKEN" ]] || die "admin token creation failed"
printf '%s' "$TOKEN" | hardvoxel login https://control.test --token-stdin

log "Deploying nginx with a secret"
mkdir -p "$HOME/app"
cat > "$HOME/app/hardvoxel.json" <<'JSON'
{
  "project": "vmtest",
  "services": {
    "web": {
      "image": "nginx:1.27-alpine",
      "domain": "app.test",
      "port": 80,
      "secrets": ["db_password"],
      "env_from_secrets": {"DB_PASSWORD": "db_password"},
      "healthcheck": {"path": "/", "interval": 2, "timeout": 2, "retries": 20, "start_period": 1},
      "restart": "unless-stopped"
    }
  }
}
JSON
printf 'vm-secret\n' | sudo hardvoxel secret set db_password --project vmtest
(
  cd "$HOME/app"
  hardvoxel up --json > "$HOME/up1.json"
)
grep -Eq '"status"[[:space:]]*:[[:space:]]*"succeeded"' "$HOME/up1.json" || die "initial deployment failed"
wait_https https://app.test/ "Welcome to nginx" || die "app HTTPS check failed"

CID="$(sudo docker ps -q --filter label=hardvoxel.project=vmtest --filter label=hardvoxel.service=web)"
[[ -n "$CID" ]] || die "app container not found"
[[ "$(sudo docker exec "$CID" cat /run/secrets/db_password)" == "vm-secret" ]] || die "secret file missing"
[[ "$(sudo docker exec "$CID" printenv DB_PASSWORD)" == "vm-secret" ]] || die "secret env missing"
[[ "$(cd "$HOME/app" && hardvoxel up)" == "Unchanged vmtest" ]] || die "unchanged up was not skipped"

log "Upgrade to $VERSION_B"
CURRENT_BEFORE="$(readlink -f /opt/hardvoxel/current)"
sudo env HARDVOXEL_BIN_DIR="$ROOT/release-b" HARDVOXEL_VERSION="$VERSION_B" \
  bash "$ROOT/install.sh" --upgrade --runtime docker
CURRENT_AFTER="$(readlink -f /opt/hardvoxel/current)"
[[ "$CURRENT_AFTER" != "$CURRENT_BEFORE" ]] || die "release did not change"
[[ "$CURRENT_AFTER" == *"/${VERSION_B}-"* ]] || die "unexpected release path: $CURRENT_AFTER"
[[ "$(sudo docker ps -q --filter label=hardvoxel.project=vmtest --filter label=hardvoxel.service=web)" == "$CID" ]] ||
  die "app container was replaced during upgrade"
assert_services_active
curl -fsS --max-time 3 https://control.test/v1/health >/dev/null || die "control plane unhealthy after upgrade"
wait_https https://app.test/ "Welcome to nginx" || die "app unavailable after upgrade"
grep -q 'vmtest' <(hardvoxel status vmtest) || die "deployment state was not preserved"
sudo find /var/lib/hardvoxel/backups -mindepth 1 -maxdepth 1 -type d | grep -q . || die "state backup missing"

log "Broken upgrade rolls back"
CURRENT_GOOD="$CURRENT_AFTER"
set +e
UPGRADE_LOG="$(sudo env HARDVOXEL_BIN_DIR="$ROOT/release-bad" HARDVOXEL_VERSION="0.9.9-vmtest-bad" \
  bash "$ROOT/install.sh" --upgrade --runtime docker 2>&1)"
UPGRADE_RC=$?
set -e
[[ $UPGRADE_RC -ne 0 ]] || die "broken upgrade unexpectedly succeeded"
if [[ "$UPGRADE_LOG" != *"rolled back to"* ]]; then
  printf '%s\n' "$UPGRADE_LOG" >&2
  die "broken upgrade did not report a rollback"
fi
[[ "$(readlink -f /opt/hardvoxel/current)" == "$CURRENT_GOOD" ]] || die "upgrade did not switch back"
if compgen -G "/opt/hardvoxel/releases/*vmtest-bad*" >/dev/null; then
  die "failed release directory was not removed"
fi
assert_services_active
curl -fsS --max-time 3 https://control.test/v1/health >/dev/null || die "control plane unhealthy after rollback"
[[ "$(sudo docker ps -q --filter label=hardvoxel.project=vmtest --filter label=hardvoxel.service=web)" == "$CID" ]] ||
  die "app container changed during failed upgrade"
wait_https https://app.test/ "Welcome to nginx" || die "app unavailable after rollback"

log "Uninstall and purge"
sudo bash "$ROOT/install.sh" --uninstall --purge --yes
for path in /opt/hardvoxel /var/lib/hardvoxel /var/lib/hardvoxel-caddy /etc/hardvoxel; do
  [[ ! -e "$path" ]] || die "$path was not removed"
done
[[ -z "$(sudo docker ps -aq --filter label=hardvoxel.project=vmtest)" ]] || die "app container was not removed"
[[ ! -e /usr/local/bin/hardvoxel ]] || die "CLI wrapper was not removed"
[[ ! -e /etc/systemd/system/hardvoxel-daemon.service ]] || die "daemon unit was not removed"

log "Guest install test passed"
