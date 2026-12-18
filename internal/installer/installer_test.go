package installer

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func rootDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestInstallerSyntax(t *testing.T) {
	root := rootDir(t)
	for _, script := range []string{"install.sh", "test/e2e.sh"} {
		command := exec.Command("bash", "-n", script)
		command.Dir = root
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("%s: %s", script, output)
		}
	}
}

func TestInstallerUsesGoReleases(t *testing.T) {
	root := rootDir(t)
	data, err := os.ReadFile(filepath.Join(root, "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	for _, expected := range []string{
		"HARDVOXEL_BIN_DIR",
		"HARDVOXEL_SHA256",
		"HARDVOXEL_CADDY_PROFILE",
		"hardvoxel_${RELEASE_VERSION}_linux_${CADDY_ARCH}.tar.gz",
		"${CURRENT_LINK}/bin/hardvoxel",
		"hardvoxel-daemon",
		"hardvoxel\" backup",
	} {
		if !strings.Contains(script, expected) {
			t.Fatalf("install.sh is missing %q", expected)
		}
	}
	if strings.Contains(script, "npm") || strings.Contains(script, "node/bin") {
		t.Fatal("install.sh still references Node")
	}
}

func TestCaddyProfiles(t *testing.T) {
	root := rootDir(t)
	for _, name := range []string{"production", "internal", "pebble"} {
		path := filepath.Join(root, "deploy", "caddy", name+".json")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var config struct {
			Admin struct {
				Listen string `json:"listen"`
			} `json:"admin"`
			Apps struct {
				TLS  map[string]any `json:"tls"`
				HTTP struct {
					Servers map[string]struct {
						Routes []struct {
							ID string `json:"@id"`
						} `json:"routes"`
					} `json:"servers"`
				} `json:"http"`
			} `json:"apps"`
		}
		if err := json.Unmarshal(data, &config); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if config.Admin.Listen != "unix//run/hardvoxel-caddy/admin.sock" {
			t.Fatalf("%s: admin listen = %q", name, config.Admin.Listen)
		}
		routes := config.Apps.HTTP.Servers["srv0"].Routes
		if len(routes) != 3 || routes[0].ID != "hardvoxel-control" || routes[1].ID != "hardvoxel-apps" {
			t.Fatalf("%s: routes = %#v", name, routes)
		}
		if name != "production" && len(config.Apps.TLS) == 0 {
			t.Fatalf("%s: missing tls automation", name)
		}
	}
}

func TestUpgradeFailureRollsBack(t *testing.T) {
	const harness = `#!/usr/bin/env bash
set -euo pipefail
ROOT="$1"
MODE="$2"
source "$ROOT/install.sh"

INSTALL_ROOT="$ROOT/opt/hardvoxel"
RELEASES_DIR="$INSTALL_ROOT/releases"
CURRENT_LINK="$INSTALL_ROOT/current"
APP_DIR="$INSTALL_ROOT/app"
STATE_DIR="$ROOT/var/lib/hardvoxel"
CONFIG_DIR="$ROOT/etc/hardvoxel"
SYSTEMD_DIR="$ROOT/etc/systemd"
TMP="$ROOT/tmp"
ADMIN_GROUP="hardvoxel"
RUNTIME="docker"
UPGRADE=1
UPGRADE_BINARIES=0
RELEASE_DIR=""
RELEASE_VERSION="0.1.1"
SOURCE_BIN_DIR="$ROOT/src"
PREVIOUS_RELEASE=""
BACKUP_DIR=""
LOG="$ROOT/log"

mkdir -p "$RELEASES_DIR/prev/bin" "$STATE_DIR" "$CONFIG_DIR" "$SYSTEMD_DIR" "$TMP"
ln -sfn "$RELEASES_DIR/prev" "$CURRENT_LINK"

install_user() { :; }
install_dirs() { :; }
fetch_release() { SOURCE_BIN_DIR="$ROOT/src"; }
install_release() {
  RELEASE_DIR="$RELEASES_DIR/new"
  mkdir -p "$RELEASE_DIR/bin"
  if [[ "$MODE" != "missing_deploy" ]]; then
    mkdir -p "$RELEASE_DIR/deploy/systemd"
    : > "$RELEASE_DIR/deploy/systemd/hardvoxel-daemon.service"
  fi
}
install_caddy() { :; }
systemctl() {
  printf 'systemctl %s\n' "$*" >> "$LOG"
  if [[ "${1:-}" == "is-active" ]]; then return 0; fi
  return 0
}
backup_state() {
  BACKUP_DIR="$STATE_DIR/backups/test"
  mkdir -p "$BACKUP_DIR"
  echo backup > "$BACKUP_DIR/state.db"
}
restore_state() {
  printf 'restore_state\n' >> "$LOG"
  echo restored > "$STATE_DIR/restored"
  return 0
}
prepare_current() {
  PREVIOUS_RELEASE="$(readlink -f "$CURRENT_LINK")"
}
install_units() {
  printf 'install_units\n' >> "$LOG"
  [[ "$MODE" != "install_units" ]]
}
write_env() { :; }
write_control_host() { :; }
switch_release() {
  log "switching to $1"
  ln -sfn "$1" "$CURRENT_LINK"
}
install_wrappers() { :; }
cleanup_binaries() { :; }
cleanup_releases() { :; }
summary_upgrade() { :; }
start_services() {
  printf 'start_services\n' >> "$LOG"
  [[ "$MODE" != "start_services" ]]
}
wait_for_daemon() {
  printf 'wait_for_daemon\n' >> "$LOG"
  return 0
}
wait_for_caddy() { return 0; }
restore_binaries() { :; }

set +e
( upgrade_hardvoxel ) >"$ROOT/out" 2>"$ROOT/err"
printf '%s\n' "$?" > "$ROOT/rc"
set -e
readlink -f "$CURRENT_LINK" > "$ROOT/current"
`

	for _, mode := range []string{"install_units", "start_services", "missing_deploy"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			source, err := os.ReadFile(filepath.Join(rootDir(t), "install.sh"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "install.sh"), source, 0o755); err != nil {
				t.Fatal(err)
			}
			script := filepath.Join(root, "harness.sh")
			if err := os.WriteFile(script, []byte(harness), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", script, root, mode)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("harness failed: %v\n%s", err, output)
			}

			read := func(name string) string {
				t.Helper()
				data, err := os.ReadFile(filepath.Join(root, name))
				if err != nil {
					t.Fatal(err)
				}
				return string(data)
			}
			if rc := strings.TrimSpace(read("rc")); rc != "1" {
				t.Fatalf("installer exit = %s, want 1\nout: %s\nerr: %s", rc, read("out"), read("err"))
			}
			prev, err := filepath.EvalSymlinks(filepath.Join(root, "opt", "hardvoxel", "releases", "prev"))
			if err != nil {
				t.Fatal(err)
			}
			if current := strings.TrimSpace(read("current")); current != prev {
				t.Fatalf("current release = %s, want %s", current, prev)
			}
			if _, err := os.Stat(filepath.Join(root, "opt", "hardvoxel", "releases", "new")); !os.IsNotExist(err) {
				t.Fatalf("failed release directory was not removed: %v", err)
			}
			logBytes, _ := os.ReadFile(filepath.Join(root, "log"))
			logText := string(logBytes)
			errText := read("err")
			if mode == "missing_deploy" {
				if !strings.Contains(errText, "deploy assets not found") {
					t.Fatalf("expected deploy assets error, got: %s", errText)
				}
				if strings.Contains(logText, "systemctl stop") {
					t.Fatalf("daemon was stopped before deploy assets were validated:\n%s", logText)
				}
				return
			}
			if !strings.Contains(errText, "rolling back") || !strings.Contains(errText, "rolled back to prev") {
				t.Fatalf("expected rollback messages, got: %s", errText)
			}
			if !strings.Contains(logText, "restore_state") {
				t.Fatalf("state was not restored:\n%s", logText)
			}
			if _, err := os.Stat(filepath.Join(root, "var", "lib", "hardvoxel", "restored")); err != nil {
				t.Fatalf("restore_state was not called: %v", err)
			}
			if !strings.Contains(logText, "systemctl restart hardvoxel-daemon.service") {
				t.Fatalf("daemon was not restarted after rollback:\n%s", logText)
			}
		})
	}
}
