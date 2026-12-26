package installer

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pxmr/hardvoxel/deploy"
	"github.com/pxmr/hardvoxel/internal/state"
)

func rootDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestInstallerScriptsSyntax(t *testing.T) {
	root := rootDir(t)
	for _, script := range []string{"install.sh", "test/lib.sh", "test/e2e.sh", "test/vm/run.sh", "test/sandbox/run.sh"} {
		command := exec.Command("bash", "-n", script)
		command.Dir = root
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("%s: %s", script, output)
		}
	}
}

func TestInstallerBootstrapIsThin(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(rootDir(t), "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	for _, expected := range []string{
		"HARDVOXEL_BIN_DIR",
		"HARDVOXEL_SHA256",
		"sha256sum",
		"system \"$mode\"",
		"hardvoxel-daemon",
	} {
		if !strings.Contains(script, expected) {
			t.Fatalf("install.sh is missing %q", expected)
		}
	}
	for _, forbidden := range []string{
		"systemctl ", "groupadd ", "useradd ", "backup_state", "restore_state",
		"install_units", "render_caddy", "switch_release",
	} {
		if strings.Contains(script, forbidden) {
			t.Fatalf("install.sh still contains installer logic %q", forbidden)
		}
	}
}

func TestInstallerBootstrapForwardsToGo(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(root, "args")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" > %s\nexit 0\n", record)
	for _, name := range []string{"hardvoxel", "hardvoxel-daemon"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	command := exec.Command("bash", filepath.Join(rootDir(t), "install.sh"), "--upgrade", "--runtime", "docker", "--control-host", "app.example.com")
	command.Env = append(os.Environ(),
		"HARDVOXEL_BIN_DIR="+source,
		"HARDVOXEL_VERSION=1.2.3",
	)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("install.sh failed: %v\n%s", err, output)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Fields(string(data))
	foundSystem := false
	for _, arg := range args {
		if arg == "system" {
			foundSystem = true
			break
		}
	}
	if !foundSystem || !containsString(args, "upgrade") || !containsString(args, "--source-dir") ||
		!containsString(args, "--version") || !containsString(args, "1.2.3") {
		t.Fatalf("forwarded args = %#v", args)
	}

	command = exec.Command("bash", filepath.Join(rootDir(t), "install.sh"), "--uninstall", "--purge", "--yes")
	command.Env = append(os.Environ(), "HARDVOXEL_BIN_DIR="+source)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("uninstall bootstrap failed: %v\n%s", err, output)
	}
	data, _ = os.ReadFile(record)
	args = strings.Fields(string(data))
	if !containsString(args, "uninstall") || !containsString(args, "system") {
		t.Fatalf("uninstall args = %#v", args)
	}
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func TestCaddyProfilesAndReleaseMetadata(t *testing.T) {
	for _, name := range []string{"production", "internal", "pebble"} {
		data, err := deploy.FS.ReadFile("caddy/" + name + ".json")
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
						Logs   map[string]any `json:"logs"`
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
		server := config.Apps.HTTP.Servers["srv0"]
		if len(server.Routes) != 3 || server.Routes[0].ID != "hardvoxel-control" || server.Routes[1].ID != "hardvoxel-apps" {
			t.Fatalf("%s: routes = %#v", name, server.Routes)
		}
		if server.Logs["default_logger_name"] != "access" {
			t.Fatalf("%s: missing access log logger", name)
		}
		if name != "production" && len(config.Apps.TLS) == 0 {
			t.Fatalf("%s: missing tls automation", name)
		}
	}
	release, err := caddyRelease()
	if err != nil {
		t.Fatal(err)
	}
	if release.version != "2.11.9" || len(release.amd64) != 128 || len(release.arm64) != 128 {
		t.Fatalf("caddy release = %#v", release)
	}
}

type recordedCall struct {
	name string
	args []string
}

type fakeRunner struct {
	mu    sync.Mutex
	calls []recordedCall
	run   func(name string, args []string) (string, string, error)
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) (string, string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, recordedCall{name: name, args: append([]string{}, args...)})
	f.mu.Unlock()
	if f.run != nil {
		return f.run(name, args)
	}
	return "", "", nil
}

func (f *fakeRunner) snapshot() []recordedCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedCall{}, f.calls...)
}

func testPaths(root string) Paths {
	base := filepath.Join(root, "opt", "hardvoxel")
	return Paths{
		InstallRoot:      base,
		ReleasesDir:      filepath.Join(base, "releases"),
		CurrentLink:      filepath.Join(base, "current"),
		StateDir:         filepath.Join(root, "var", "lib", "hardvoxel"),
		CaddyStateDir:    filepath.Join(root, "var", "lib", "hardvoxel-caddy"),
		ConfigDir:        filepath.Join(root, "etc", "hardvoxel"),
		SystemdDir:       filepath.Join(root, "etc", "systemd"),
		BinDir:           filepath.Join(root, "usr", "local", "bin"),
		RuntimeDir:       filepath.Join(root, "run", "hardvoxel"),
		CaddyRuntimeDir:  filepath.Join(root, "run", "hardvoxel-caddy"),
		AdminSocket:      filepath.Join(root, "run", "hardvoxel", "admin.sock"),
		CaddyAdminSocket: filepath.Join(root, "run", "hardvoxel-caddy", "admin.sock"),
		CaddyPath:        filepath.Join(root, "usr", "local", "bin", "caddy"),
		LockPath:         filepath.Join(root, "run", "installer.lock"),
		TransactionPath:  filepath.Join(root, "var", "lib", "hardvoxel", "installer-transaction.json"),
	}
}

func testHost(r *fakeRunner) Host {
	return Host{
		Runner: r,
		LookPath: func(name string) (string, error) {
			switch name {
			case "docker":
				return "/usr/bin/docker", nil
			case "lsblk", "ss", "runuser", "nologin", "usermod":
				return "", os.ErrNotExist
			}
			return "", os.ErrNotExist
		},
		Euid:   func() int { return 0 },
		Getenv: func(string) string { return "" },
		Now:    func() time.Time { return time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC) },
		LookupHost: func(context.Context, string) ([]string, error) {
			return []string{"192.0.2.1"}, nil
		},
		HTTP: &http.Client{Timeout: time.Second},
	}
}

func makeSource(t *testing.T, root string) string {
	t.Helper()
	source := filepath.Join(root, "source")
	if err := os.MkdirAll(source, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"hardvoxel", "hardvoxel-daemon"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte("binary-"+name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return source
}

func TestFreshInstall(t *testing.T) {
	root := t.TempDir()
	paths := testPaths(root)
	source := makeSource(t, root)
	runner := &fakeRunner{run: func(name string, args []string) (string, string, error) {
		switch name {
		case "getent":
			return "hardvoxel:x:999:\n", "", nil
		case "id":
			if len(args) > 0 && args[0] == "-u" {
				return "999\n", "", nil
			}
		case "docker":
			if len(args) > 0 && args[0] == "info" {
				return "", "", nil
			}
		}
		return "", "", nil
	}}
	installer := newInstaller(Options{
		Command:      "install",
		ControlHost:  "app.example.com",
		CaddyProfile: "production",
		SourceDir:    source,
		Version:      "0.2.0",
		Paths:        paths,
		Host:         testHost(runner),
	})
	installer.out = io.Discard
	installer.errOut = io.Discard
	installer.hooks.installCaddy = func(context.Context) error { return nil }
	installer.hooks.waitCaddy = func(context.Context) error { return nil }
	installer.hooks.waitDaemon = func(context.Context) error { return nil }
	if err := installer.Run(context.Background()); err != nil {
		t.Fatal(err)
	}

	release, err := filepath.EvalSymlinks(paths.CurrentLink)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(release) != "0.2.0-20261226120000" {
		t.Fatalf("release = %s", release)
	}
	if info, err := os.Stat(filepath.Join(release, "bin", "hardvoxel")); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("release binary = %v, %v", info, err)
	}
	releaseData, err := os.ReadFile(filepath.Join(release, "release.json"))
	if err != nil || !strings.Contains(string(releaseData), `"version":"0.2.0"`) {
		t.Fatalf("release.json = %q, %v", releaseData, err)
	}
	if target, err := os.Readlink(filepath.Join(paths.BinDir, "hardvoxel")); err != nil || target != filepath.Join(paths.CurrentLink, "bin", "hardvoxel") {
		t.Fatalf("wrapper = %q, %v", target, err)
	}
	configData, err := os.ReadFile(filepath.Join(paths.ConfigDir, "caddy.json"))
	if err != nil || !strings.Contains(string(configData), "app.example.com") || strings.Contains(string(configData), "deploy.example.com") {
		t.Fatalf("caddy config = %q, %v", configData, err)
	}
	if data, err := os.ReadFile(filepath.Join(paths.ConfigDir, "daemon.env")); err != nil || string(data) != "HARDVOXEL_DOCKER=docker\n" {
		t.Fatalf("daemon.env = %q, %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(paths.ConfigDir, "control-host")); err != nil || string(data) != "app.example.com\n" {
		t.Fatalf("control-host = %q, %v", data, err)
	}
	for _, unit := range []string{"hardvoxel-daemon.service", "hardvoxel-caddy.service", "hardvoxel-recover.service"} {
		if _, err := os.Stat(filepath.Join(paths.SystemdDir, unit)); err != nil {
			t.Fatalf("missing unit %s: %v", unit, err)
		}
	}
	calls := runner.snapshot()
	if !hasCall(calls, "systemctl", "enable", "hardvoxel-caddy.service", "hardvoxel-recover.service", "hardvoxel-daemon.service") ||
		!hasCall(calls, "systemctl", "restart", "hardvoxel-caddy.service") ||
		!hasCall(calls, "systemctl", "restart", "hardvoxel-daemon.service") {
		t.Fatalf("systemctl calls = %#v", calls)
	}
}

func hasCall(calls []recordedCall, name string, args ...string) bool {
	for _, call := range calls {
		if call.name == name && reflect.DeepEqual(call.args, args) {
			return true
		}
	}
	return false
}

func setupUpgrade(t *testing.T) (*Installer, *fakeRunner, Paths, string) {
	t.Helper()
	root := t.TempDir()
	paths := testPaths(root)
	previous := filepath.Join(paths.ReleasesDir, "prev")
	if err := os.MkdirAll(filepath.Join(previous, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.InstallRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(previous, paths.CurrentLink); err != nil {
		t.Fatal(err)
	}
	source := makeSource(t, root)
	if err := os.MkdirAll(paths.StateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(filepath.Join(paths.StateDir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{run: func(name string, args []string) (string, string, error) {
		switch name {
		case "getent":
			return "hardvoxel:x:999:\n", "", nil
		case "id":
			if len(args) > 0 && args[0] == "-u" {
				return "999\n", "", nil
			}
		case "docker":
			if len(args) > 0 && args[0] == "info" {
				return "", "", nil
			}
		}
		return "", "", nil
	}}
	installer := newInstaller(Options{
		Command:         "upgrade",
		Runtime:         "docker",
		RuntimeExplicit: true,
		SourceDir:       source,
		Version:         "0.2.1",
		Paths:           paths,
		Host:            testHost(runner),
	})
	installer.out = io.Discard
	installer.errOut = io.Discard
	installer.hooks.installCaddy = func(context.Context) error { return nil }
	installer.hooks.waitDaemon = func(context.Context) error { return nil }
	installer.hooks.waitCaddy = func(context.Context) error { return nil }
	return installer, runner, paths, previous
}

func TestUpgradeFailureRollsBack(t *testing.T) {
	for _, mode := range []string{"install_units", "start_services"} {
		t.Run(mode, func(t *testing.T) {
			installer, runner, paths, previous := setupUpgrade(t)
			if mode == "install_units" {
				installer.hooks.installUnits = func() error {
					data, err := os.ReadFile(paths.TransactionPath)
					if err != nil || !strings.Contains(string(data), `"phase": "backed_up"`) {
						t.Fatalf("transaction journal missing backed_up phase: %q, %v", data, err)
					}
					return errors.New("unit install failed")
				}
			} else {
				installer.hooks.startServices = func(context.Context) error { return errors.New("daemon unhealthy") }
			}
			err := installer.Run(context.Background())
			if err == nil || !strings.Contains(err.Error(), "rolled back to prev") {
				t.Fatalf("upgrade error = %v", err)
			}
			resolved, err := filepath.EvalSymlinks(paths.CurrentLink)
			if err != nil {
				t.Fatal(err)
			}
			if resolved != previous {
				t.Fatalf("current release = %s, want %s", resolved, previous)
			}
			entries, err := os.ReadDir(paths.ReleasesDir)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if entry.Name() != "prev" {
					t.Fatalf("failed release remains: %s", entry.Name())
				}
			}
			if _, err := os.Stat(filepath.Join(paths.StateDir, "state.db")); err != nil {
				t.Fatalf("state missing after rollback: %v", err)
			}
			backups, err := os.ReadDir(filepath.Join(paths.StateDir, "backups"))
			if err != nil || len(backups) == 0 {
				t.Fatalf("state backup missing: %v", err)
			}
			if _, err := os.Stat(paths.TransactionPath); !os.IsNotExist(err) {
				t.Fatalf("installer transaction was not cleared: %v", err)
			}
			calls := runner.snapshot()
			if !hasCall(calls, "systemctl", "restart", "hardvoxel-daemon.service") {
				t.Fatalf("daemon was not restarted after rollback: %#v", calls)
			}
		})
	}
}

func TestUpgradeRejectsMissingSource(t *testing.T) {
	installer, _, _, _ := setupUpgrade(t)
	installer.options.SourceDir = filepath.Join(t.TempDir(), "missing")
	if err := installer.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("error = %v", err)
	}
}

func TestUninstallPurge(t *testing.T) {
	root := t.TempDir()
	paths := testPaths(root)
	for _, dir := range []string{paths.InstallRoot, paths.StateDir, paths.CaddyStateDir, paths.ConfigDir, paths.SystemdDir, paths.BinDir, paths.RuntimeDir, paths.CaddyRuntimeDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range []string{
		filepath.Join(paths.BinDir, "hardvoxel"),
		filepath.Join(paths.BinDir, "hardvoxel-daemon"),
		filepath.Join(paths.BinDir, "caddy.previous"),
		paths.CaddyPath,
		filepath.Join(paths.SystemdDir, "hardvoxel-daemon.service"),
		filepath.Join(paths.SystemdDir, "hardvoxel-caddy.service"),
	} {
		if err := os.WriteFile(file, []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	runner := &fakeRunner{run: func(name string, args []string) (string, string, error) {
		switch name {
		case "docker":
			switch {
			case len(args) > 0 && args[0] == "info":
				return "", "", nil
			case len(args) > 0 && args[0] == "ps":
				return "cid1\ncid2\n", "", nil
			case len(args) > 0 && args[0] == "network":
				return "net1\n", "", nil
			}
		}
		return "", "", nil
	}}
	installer := newInstaller(Options{
		Command: "uninstall",
		Purge:   true,
		Yes:     true,
		Paths:   paths,
		Host: func() Host {
			h := testHost(runner)
			h.LookPath = func(name string) (string, error) {
				if name == "docker" {
					return "/usr/bin/docker", nil
				}
				return "", os.ErrNotExist
			}
			return h
		}(),
	})
	installer.out = io.Discard
	installer.errOut = io.Discard
	if err := installer.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{paths.InstallRoot, paths.StateDir, paths.CaddyStateDir, paths.ConfigDir, paths.RuntimeDir, paths.CaddyRuntimeDir, paths.CaddyPath, filepath.Join(paths.BinDir, "hardvoxel")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s was not removed: %v", path, err)
		}
	}
	calls := runner.snapshot()
	if !hasCall(calls, "docker", "rm", "-f", "cid1", "cid2") || !hasCall(calls, "docker", "network", "rm", "net1") {
		t.Fatalf("runtime cleanup calls = %#v", calls)
	}
	if !hasCall(calls, "systemctl", "disable", "--now", "hardvoxel-daemon.service", "hardvoxel-caddy.service", "hardvoxel-recover.service") {
		t.Fatalf("systemctl calls = %#v", calls)
	}
}

func TestCaddyUpgradeMigrationAndValidationFailure(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	paths := testPaths(root)
	if err := os.MkdirAll(paths.ConfigDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(paths.CaddyStateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	oldConfig := `{"admin":{"listen":"unix//run/hardvoxel-caddy/admin.sock"},"apps":{"http":{"servers":{"srv0":{"routes":[{"@id":"hardvoxel-control","match":[{"host":["old.example.com"]}]}]}}}}}`
	if err := os.WriteFile(filepath.Join(paths.ConfigDir, "caddy.json"), []byte(oldConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paths.ConfigDir, "control-host"), []byte("new.example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{run: func(name string, args []string) (string, string, error) {
		if name == "runuser" {
			if len(args) > 0 && args[0] == "-u" {
				return "", "", nil
			}
		}
		return "", "", nil
	}}
	installer := newInstaller(Options{
		Command: "upgrade",
		Paths:   paths,
		Host: func() Host {
			h := testHost(runner)
			h.LookPath = func(name string) (string, error) {
				switch name {
				case "runuser":
					return "/usr/sbin/runuser", nil
				case "ss", "lsblk", "nologin", "usermod":
					return "", os.ErrNotExist
				}
				return "", os.ErrNotExist
			}
			return h
		}(),
	})
	installer.out = io.Discard
	installer.errOut = io.Discard
	if err := installer.upgradeCaddyConfig(ctx); err != nil {
		t.Fatal(err)
	}
	newConfig, err := os.ReadFile(filepath.Join(paths.ConfigDir, "caddy.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(newConfig), `"logging"`) || !strings.Contains(string(newConfig), "new.example.com") || strings.Contains(string(newConfig), "old.example.com") {
		t.Fatalf("new caddy config = %s", newConfig)
	}
	backups, err := filepath.Glob(filepath.Join(paths.ConfigDir, "caddy.json.bak.*"))
	if err != nil || len(backups) == 0 {
		t.Fatalf("backup missing: %v, %v", backups, err)
	}
	if !hasCallPrefix(runner.snapshot(), "runuser") {
		t.Fatalf("caddy validation was not invoked: %#v", runner.snapshot())
	}

	// Validation failure restores the old config.
	if err := os.WriteFile(filepath.Join(paths.ConfigDir, "caddy.json"), []byte(oldConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	failingRunner := &fakeRunner{run: func(name string, args []string) (string, string, error) {
		if name == "runuser" {
			return "", "invalid config", errors.New("exit status 1")
		}
		return "", "", nil
	}}
	failing := newInstaller(Options{
		Command: "upgrade",
		Paths:   paths,
		Host: func() Host {
			h := testHost(failingRunner)
			h.LookPath = func(name string) (string, error) {
				if name == "runuser" {
					return "/usr/sbin/runuser", nil
				}
				return "", os.ErrNotExist
			}
			return h
		}(),
	})
	failing.out = io.Discard
	failing.errOut = io.Discard
	if err := failing.upgradeCaddyConfig(ctx); err == nil {
		t.Fatal("expected validation failure")
	}
	restored, _ := os.ReadFile(filepath.Join(paths.ConfigDir, "caddy.json"))
	if string(restored) != oldConfig {
		t.Fatalf("config was not restored: %s", restored)
	}
}

func hasCallPrefix(calls []recordedCall, name string) bool {
	for _, call := range calls {
		if call.name == name {
			return true
		}
	}
	return false
}

func TestLiveCaddyLoggingPatch(t *testing.T) {
	root := t.TempDir()
	paths := testPaths(root)
	if err := os.MkdirAll(filepath.Dir(paths.CaddyAdminSocket), 0o755); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", paths.CaddyAdminSocket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	type request struct {
		path string
		body map[string]any
	}
	requests := make(chan request, 2)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(data, &body)
		requests <- request{path: r.URL.Path, body: body}
		w.WriteHeader(http.StatusOK)
	})}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	installer := newInstaller(Options{Paths: paths, Host: testHost(&fakeRunner{})})
	if err := installer.patchLiveCaddyLogging(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := <-requests
	second := <-requests
	if first.path != "/config/logging" || second.path != "/config/apps/http/servers/srv0/logs" {
		t.Fatalf("paths = %s, %s", first.path, second.path)
	}
	if second.body["default_logger_name"] != "access" {
		t.Fatalf("server logs body = %#v", second.body)
	}
	data, _ := json.Marshal(first.body)
	if !strings.Contains(string(data), filepath.ToSlash(filepath.Join(paths.CaddyStateDir, "access.log"))) {
		t.Fatalf("logging body = %s", data)
	}
}

func TestStagedReleaseAndLocking(t *testing.T) {
	root := t.TempDir()
	paths := testPaths(root)
	source := makeSource(t, root)
	installer := newInstaller(Options{
		Command:     "install",
		ControlHost: "app.example.com",
		SourceDir:   source,
		Version:     "0.2.0",
		Paths:       paths,
		Host:        testHost(&fakeRunner{}),
	})
	installer.out = io.Discard
	installer.errOut = io.Discard
	if err := os.MkdirAll(filepath.Dir(paths.LockPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := installer.acquireLock(); err != nil {
		t.Fatal(err)
	}
	defer installer.releaseLock()
	second := newInstaller(installer.options)
	if err := second.acquireLock(); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("second lock error = %v", err)
	}
	// Source and release installation need no network or root-only operations.
	if err := installer.installDirs(); err != nil {
		t.Fatal(err)
	}
	if err := installer.installRelease(); err != nil {
		t.Fatal(err)
	}
	if installer.releaseDir == "" || !directoryExists(installer.releaseDir) {
		t.Fatalf("release dir = %q", installer.releaseDir)
	}
}

func TestReadmeStillDocumentsOperationsAndBacklog(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(rootDir(t), "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("OPERATIONS.md")) {
		t.Fatal("README is missing OPERATIONS.md link")
	}
}

func TestInstallerBootstrapDownloadsAndVerifiesRelease(t *testing.T) {
	root := t.TempDir()
	record := filepath.Join(root, "forwarded")
	sourceTar := filepath.Join(root, "release.tar.gz")
	create := func() error {
		file, err := os.Create(sourceTar)
		if err != nil {
			return err
		}
		gzipWriter := gzip.NewWriter(file)
		tarWriter := tar.NewWriter(gzipWriter)
		script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" > %s\n", record)
		for _, name := range []string{"hardvoxel", "hardvoxel-daemon"} {
			body := []byte("dummy")
			mode := int64(0o755)
			if name == "hardvoxel" {
				body = []byte(script)
				mode = 0o755
			}
			if err := tarWriter.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(body))}); err != nil {
				return err
			}
			if _, err := tarWriter.Write(body); err != nil {
				return err
			}
		}
		if err := tarWriter.Close(); err != nil {
			return err
		}
		if err := gzipWriter.Close(); err != nil {
			return err
		}
		return file.Close()
	}
	if err := create(); err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile(sourceTar)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(archive)
	arch := runtime.GOARCH
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := "/releases/v9.9.9/hardvoxel_9.9.9_linux_" + arch + ".tar.gz"
		switch r.URL.Path {
		case path:
			_, _ = w.Write(archive)
		case path + ".sha256":
			fmt.Fprintf(w, "%s  hardvoxel.tar.gz\n", hex.EncodeToString(digest[:]))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	command := exec.Command("bash", filepath.Join(rootDir(t), "install.sh"), "--control-host", "app.example.com")
	command.Env = append(os.Environ(),
		"HARDVOXEL_VERSION=v9.9.9",
		"HARDVOXEL_RELEASE_URL="+server.URL+"/releases",
		"HARDVOXEL_BIN_DIR=",
	)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("install.sh download failed: %v\n%s", err, output)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Fields(string(data))
	if !containsString(args, "system") || !containsString(args, "install") || !containsString(args, "9.9.9") {
		t.Fatalf("forwarded args = %#v", args)
	}
}

func TestDetectCaddyProfileFromEmbeddedTemplates(t *testing.T) {
	for name, expected := range map[string]string{
		"production.json": "production",
		"internal.json":   "internal",
		"pebble.json":     "pebble",
	} {
		data, err := deploy.FS.ReadFile("caddy/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if actual := detectCaddyProfile(data); actual != expected {
			t.Fatalf("%s profile = %s, want %s", name, actual, expected)
		}
	}
}

func TestExtractCaddyAndVerifyHash(t *testing.T) {
	root := t.TempDir()
	archivePath := filepath.Join(root, "caddy.tar.gz")
	file, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	gzipWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzipWriter)
	body := []byte("#!/bin/sh\necho v9.9.9\n")
	if err := tarWriter.WriteHeader(&tar.Header{Name: "caddy", Mode: 0o755, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tarWriter.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := verifyFileHash(archivePath, "bad", "sha512"); err == nil {
		t.Fatal("expected checksum failure")
	}
	target := filepath.Join(root, "bin", "caddy")
	if err := extractCaddyBinary(archivePath, target); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != string(body) {
		t.Fatalf("extracted = %q, %v", data, err)
	}
}

func TestRunCLIValidationAndHelp(t *testing.T) {
	var out bytes.Buffer
	if err := RunCLI(context.Background(), []string{"--help"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Hardvoxel installer") {
		t.Fatalf("help = %q", out.String())
	}
	for _, args := range [][]string{
		{"install", "--purge", "--yes"},
		{"install", "--upgrade-binaries"},
		{"install", "--runtime", "containerd"},
		{"install", "--caddy-profile", "Bad!"},
		{"unknown"},
	} {
		if err := RunCLI(context.Background(), args, io.Discard, io.Discard); err == nil {
			t.Fatalf("args %#v should fail", args)
		}
	}
}

func TestBootstrapRejectsChecksumMismatch(t *testing.T) {
	root := t.TempDir()
	archive := []byte("not a real release")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			_, _ = io.WriteString(w, "0000000000000000000000000000000000000000000000000000000000000000  hardvoxel.tar.gz\n")
			return
		}
		_, _ = w.Write(archive)
	}))
	defer server.Close()
	command := exec.Command("bash", filepath.Join(rootDir(t), "install.sh"), "--control-host", "app.example.com")
	command.Env = append(os.Environ(),
		"HARDVOXEL_VERSION=9.9.9",
		"HARDVOXEL_RELEASE_URL="+server.URL,
		"HARDVOXEL_BIN_DIR=",
	)
	output, err := command.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "checksum mismatch") {
		t.Fatalf("error = %v, output = %s", err, output)
	}
	_ = root
}

func writeTransactionFile(t *testing.T, paths Paths, tx *transaction) {
	t.Helper()
	data, err := json.Marshal(tx)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(paths.TransactionPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.TransactionPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func recoveryFixture(t *testing.T) (*Installer, *fakeRunner, Paths, string, string) {
	t.Helper()
	root := t.TempDir()
	paths := testPaths(root)
	previous := filepath.Join(paths.ReleasesDir, "prev")
	newRelease := filepath.Join(paths.ReleasesDir, "new")
	for _, dir := range []string{filepath.Join(previous, "bin"), filepath.Join(newRelease, "bin"), filepath.Dir(paths.BinDir), paths.RunDirForTest(), paths.StateDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(previous, paths.CurrentLink); err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{}
	installer := newInstaller(Options{
		Command: "recover",
		Paths:   paths,
		Host:    testHost(runner),
	})
	installer.out = io.Discard
	installer.errOut = io.Discard
	installer.hooks.waitDaemon = func(context.Context) error { return nil }
	installer.hooks.waitCaddy = func(context.Context) error { return nil }
	return installer, runner, paths, previous, newRelease
}

func (p Paths) RunDirForTest() string {
	return filepath.Dir(p.LockPath)
}

func TestRecoverInterruptedTransaction(t *testing.T) {
	t.Run("staging", func(t *testing.T) {
		installer, runner, paths, previous, newRelease := recoveryFixture(t)
		writeTransactionFile(t, paths, &transaction{
			Version: transactionVersion, Action: "upgrade", Phase: "staging",
			PreviousRelease: previous, NewRelease: newRelease,
		})
		if err := installer.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(newRelease); !os.IsNotExist(err) {
			t.Fatalf("staged release remains: %v", err)
		}
		if current, _ := filepath.EvalSymlinks(paths.CurrentLink); current != previous {
			t.Fatalf("current = %s, want %s", current, previous)
		}
		if _, err := os.Stat(paths.TransactionPath); !os.IsNotExist(err) {
			t.Fatalf("transaction remains: %v", err)
		}
		if !hasCall(runner.snapshot(), "systemctl", "restart", "hardvoxel-daemon.service") {
			t.Fatalf("calls = %#v", runner.snapshot())
		}
	})

	t.Run("switched", func(t *testing.T) {
		installer, runner, paths, previous, newRelease := recoveryFixture(t)
		if err := os.Remove(paths.CurrentLink); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(newRelease, paths.CurrentLink); err != nil {
			t.Fatal(err)
		}
		backupDir := filepath.Join(paths.StateDir, "backups", "tx")
		if err := os.MkdirAll(backupDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(backupDir, "state.db"), []byte("restored-state"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(paths.StateDir, "state.db"), []byte("changed-state"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(paths.CaddyPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(paths.CaddyPath, []byte("new-caddy"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(paths.CaddyPath+".previous", []byte("old-caddy"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeTransactionFile(t, paths, &transaction{
			Version: transactionVersion, Action: "upgrade", Phase: "starting",
			PreviousRelease: previous, NewRelease: newRelease, BackupDir: backupDir,
			UpgradeBinaries: true,
		})
		if err := installer.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if data, _ := os.ReadFile(filepath.Join(paths.StateDir, "state.db")); string(data) != "restored-state" {
			t.Fatalf("state = %q", data)
		}
		if data, _ := os.ReadFile(paths.CaddyPath); string(data) != "old-caddy" {
			t.Fatalf("caddy = %q", data)
		}
		if current, _ := filepath.EvalSymlinks(paths.CurrentLink); current != previous {
			t.Fatalf("current = %s, want %s", current, previous)
		}
		if _, err := os.Stat(newRelease); !os.IsNotExist(err) {
			t.Fatalf("new release remains: %v", err)
		}
		calls := runner.snapshot()
		if !hasCall(calls, "systemctl", "restart", "hardvoxel-caddy.service") || !hasCall(calls, "systemctl", "restart", "hardvoxel-daemon.service") {
			t.Fatalf("calls = %#v", calls)
		}
	})

	t.Run("boot", func(t *testing.T) {
		installer, runner, paths, previous, newRelease := recoveryFixture(t)
		if err := os.Remove(paths.CurrentLink); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(newRelease, paths.CurrentLink); err != nil {
			t.Fatal(err)
		}
		writeTransactionFile(t, paths, &transaction{
			Version: transactionVersion, Action: "upgrade", Phase: "switching",
			PreviousRelease: previous, NewRelease: newRelease,
		})
		installer.options.Boot = true
		if err := installer.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if current, _ := filepath.EvalSymlinks(paths.CurrentLink); current != previous {
			t.Fatalf("current = %s, want %s", current, previous)
		}
		for _, call := range runner.snapshot() {
			if call.name == "systemctl" && len(call.args) > 0 && (call.args[0] == "restart" || call.args[0] == "start") {
				t.Fatalf("boot recovery restarted a service: %#v", call)
			}
		}
	})

	t.Run("committed", func(t *testing.T) {
		installer, runner, paths, _, newRelease := recoveryFixture(t)
		if err := os.Remove(paths.CurrentLink); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(newRelease, paths.CurrentLink); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(paths.CaddyPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(paths.CaddyPath+".previous", []byte("old"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeTransactionFile(t, paths, &transaction{
			Version: transactionVersion, Action: "upgrade", Phase: "committed",
			PreviousRelease: filepath.Join(paths.ReleasesDir, "prev"), NewRelease: newRelease,
		})
		if err := installer.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if current, _ := filepath.EvalSymlinks(paths.CurrentLink); current != newRelease {
			t.Fatalf("current = %s, want %s", current, newRelease)
		}
		if _, err := os.Stat(paths.CaddyPath + ".previous"); !os.IsNotExist(err) {
			t.Fatalf("caddy backup remains: %v", err)
		}
		if len(runner.snapshot()) != 0 {
			t.Fatalf("committed recovery ran commands: %#v", runner.snapshot())
		}
	})

	t.Run("missing backup keeps journal", func(t *testing.T) {
		installer, _, paths, previous, newRelease := recoveryFixture(t)
		backupDir := filepath.Join(paths.StateDir, "backups", "missing")
		writeTransactionFile(t, paths, &transaction{
			Version: transactionVersion, Action: "upgrade", Phase: "backed_up",
			PreviousRelease: previous, NewRelease: newRelease, BackupDir: backupDir,
		})
		if err := installer.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "state backup is missing") {
			t.Fatalf("error = %v", err)
		}
		if _, err := os.Stat(paths.TransactionPath); err != nil {
			t.Fatalf("journal should be retained for manual recovery: %v", err)
		}
	})
}
