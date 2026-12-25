package cli

import (
	"archive/tar"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/pxmr/hardvoxel/internal/localnode"
	"github.com/pxmr/hardvoxel/internal/runtime"
)

type localDocker struct {
	mu         sync.Mutex
	seq        int
	containers map[string]localContainer
	volumes    map[string]string
	calls      [][]string
}

type localContainer struct {
	name    string
	image   string
	labels  map[string]string
	running bool
	ports   map[string]string
}

func newLocalDocker() *localDocker {
	return &localDocker{containers: map[string]localContainer{}, volumes: map[string]string{}}
}

func (d *localDocker) Run(_ context.Context, name string, args []string, stdout, stderr io.Writer) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, append([]string{name}, args...))
	if len(args) == 0 {
		return nil
	}
	switch args[0] {
	case "pull", "network":
		return nil
	case "volume":
		if len(args) >= 3 && args[1] == "inspect" {
			mountpoint, ok := d.volumes[args[2]]
			if !ok {
				return fmt.Errorf("no such volume %s", args[2])
			}
			data, _ := json.Marshal([]map[string]string{{"Mountpoint": mountpoint}})
			_, _ = stdout.Write(data)
			return nil
		}
		return nil
	case "start":
		id := args[1]
		if container, ok := d.containers[id]; ok {
			container.running = true
			d.containers[id] = container
		}
		return nil
	case "image":
		_, _ = io.WriteString(stdout, "[]")
		return nil
	case "create":
		return d.create(args, stdout)
	case "inspect":
		return d.inspect(args[1:], stdout)
	case "ps":
		return d.ps(args, stdout)
	case "stop":
		id := args[len(args)-1]
		if container, ok := d.containers[id]; ok {
			container.running = false
			d.containers[id] = container
		}
		return nil
	case "rm":
		for _, arg := range args[1:] {
			if arg != "-f" {
				delete(d.containers, arg)
			}
		}
		return nil
	case "logs":
		return nil
	default:
		return fmt.Errorf("unexpected docker command: %v", args)
	}
}

func (d *localDocker) create(args []string, stdout io.Writer) error {
	d.seq++
	id := fmt.Sprintf("container-%d", d.seq)
	container := localContainer{labels: map[string]string{}, ports: map[string]string{}}
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--name":
			i++
			container.name = args[i]
		case "--label":
			i++
			key, value, _ := strings.Cut(args[i], "=")
			container.labels[key] = value
		case "--publish":
			i++
			container.ports[args[i]] = "18080"
		}
	}
	container.image = args[len(args)-1]
	d.containers[id] = container
	_, _ = io.WriteString(stdout, id+"\n")
	return nil
}

func (d *localDocker) inspect(ids []string, stdout io.Writer) error {
	infos := make([]runtime.ContainerInfo, 0, len(ids))
	for _, id := range ids {
		container, ok := d.containers[id]
		if !ok {
			return fmt.Errorf("no such container %s", id)
		}
		running := container.running
		ports := map[string][]runtime.PortBinding{}
		for published := range container.ports {
			ports["8080/tcp"] = []runtime.PortBinding{{HostPort: published}}
		}
		infos = append(infos, runtime.ContainerInfo{
			ID: id, Name: "/" + container.name, Created: "2026-01-01T00:00:00Z",
			State: &runtime.ContainerState{Running: &running},
			Config: &runtime.ContainerConfig{
				Labels: container.labels,
				Image:  container.image,
			},
			NetworkSettings: &runtime.NetworkSettings{Ports: ports},
		})
	}
	data, err := json.Marshal(infos)
	if err != nil {
		return err
	}
	_, _ = stdout.Write(data)
	return nil
}

func (d *localDocker) ps(args []string, stdout io.Writer) error {
	project := ""
	for i := 0; i < len(args); i++ {
		if args[i] == "--filter" && i+1 < len(args) {
			if value, ok := strings.CutPrefix(args[i+1], "label=hardvoxel.project="); ok {
				project = value
			}
		}
	}
	ids := make([]string, 0)
	for id, container := range d.containers {
		if project == "" || container.labels["hardvoxel.project"] == project {
			ids = append(ids, id)
		}
	}
	_, _ = io.WriteString(stdout, strings.Join(ids, "\n"))
	return nil
}

func runCLIWithRunner(t *testing.T, runner interface {
	Run(context.Context, string, []string, io.Writer, io.Writer) error
}, args ...string) (string, error) {
	t.Helper()
	var out strings.Builder
	err := RunWith(context.Background(), args, &out, &out,
		Dependencies{Exec: runner, SSH: &fakeSSH{}})
	return out.String(), err
}

func TestLocalTargetUpStatusDown(t *testing.T) {
	configPath := writeLocalConfig(t, `{
	  "project": "my-app",
	  "services": {
	    "web": {
	      "image": "nginx:1.27-alpine",
	      "ports": ["8080:80"],
	      "env": {"A": "1"},
	      "volumes": ["./data:/data"],
	      "restart": "unless-stopped"
	    }
	  }
	}`)
	t.Setenv("HARDVOXEL_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	t.Setenv("HARDVOXEL_URL", "")
	t.Setenv("HARDVOXEL_TOKEN", "")
	t.Setenv("HARDVOXEL_DOCKER", "docker")
	docker := newLocalDocker()

	out, err := runCLIWithRunner(t, docker, "up", "--config", configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Deploying my-app") || !strings.Contains(out, "Deployed my-app") {
		t.Fatalf("up output = %q", out)
	}
	stateDir := filepath.Join(filepath.Dir(configPath), ".hardvoxel")
	if _, err := os.Stat(filepath.Join(stateDir, "state.db")); err != nil {
		t.Fatalf("local state db: %v", err)
	}
	created := false
	for _, call := range docker.calls {
		if len(call) > 0 && call[1] == "create" {
			created = true
			if !strings.Contains(strings.Join(call, " "), "--volume ./data:/data") ||
				!strings.Contains(strings.Join(call, " "), "--publish 127.0.0.1:8080:80") {
				t.Fatalf("create call = %#v", call)
			}
		}
	}
	if !created {
		t.Fatalf("docker create was not called: %#v", docker.calls)
	}

	out, err = runCLIWithRunner(t, docker, "status", "my-app", "--config", configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "my-app") || !strings.Contains(out, "succeeded") {
		t.Fatalf("status output = %q", out)
	}

	out, err = runCLIWithRunner(t, docker, "down", "my-app", "--config", configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "removed its containers") {
		t.Fatalf("down output = %q", out)
	}
	if len(docker.containers) != 0 {
		t.Fatalf("containers not removed: %#v", docker.containers)
	}
}

func TestLocalTargetAdminAndSecret(t *testing.T) {
	configPath := writeLocalConfig(t, `{"project":"my-app","services":{"web":{"image":"nginx"}}}`)
	t.Setenv("HARDVOXEL_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	t.Setenv("HARDVOXEL_URL", "")
	t.Setenv("HARDVOXEL_TOKEN", "")
	docker := newLocalDocker()

	out, err := runCLIWithRunner(t, docker, "admin", "token", "create", "--name", "ci", "--scopes", "read", "--config", configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Token created") {
		t.Fatalf("token create output = %q", out)
	}
	out, err = runCLIWithRunner(t, docker, "admin", "token", "list", "--config", configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "ci") || !strings.Contains(out, "read") {
		t.Fatalf("token list output = %q", out)
	}
	out, err = runCLIWithRunner(t, docker, "admin", "audit", "--config", configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "token.create") {
		t.Fatalf("audit output = %q", out)
	}
	out, err = runCLIWithRunner(t, docker, "secret", "list", "--project", "my-app", "--config", configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "no secrets for my-app") {
		t.Fatalf("secret list output = %q", out)
	}
}

func TestLocalTargetStopDeploymentsRollbackAndLogs(t *testing.T) {
	configPath := writeLocalConfig(t, `{
	  "project": "my-app",
	  "services": {"web": {"image": "nginx:1.27-alpine", "ports": ["8080:80"]}}
	}`)
	logScript := filepath.Join(t.TempDir(), "fake-docker")
	if err := os.WriteFile(logScript, []byte("#!/bin/sh\necho 'log line'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HARDVOXEL_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	t.Setenv("HARDVOXEL_URL", "")
	t.Setenv("HARDVOXEL_TOKEN", "")
	t.Setenv("HARDVOXEL_DOCKER", logScript)
	docker := newLocalDocker()

	if _, err := runCLIWithRunner(t, docker, "up", "--config", configPath); err != nil {
		t.Fatal(err)
	}
	out, err := runCLIWithRunner(t, docker, "deployments", "my-app", "--config", configPath, "--json")
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Deployments []struct {
			ID string `json:"id"`
		} `json:"deployments"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil || len(list.Deployments) == 0 {
		t.Fatalf("deployments output = %q, error = %v", out, err)
	}
	id := list.Deployments[0].ID

	out, err = runCLIWithRunner(t, docker, "logs", "web", "--project", "my-app", "--config", configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "log line") {
		t.Fatalf("logs output = %q", out)
	}
	out, err = runCLIWithRunner(t, docker, "stop", "my-app", "--config", configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Stopped my-app") {
		t.Fatalf("stop output = %q", out)
	}
	out, err = runCLIWithRunner(t, docker, "rollback", id, "--project", "my-app", "--config", configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Rolled back my-app") {
		t.Fatalf("rollback output = %q", out)
	}
	if _, err := runCLIWithRunner(t, docker, "down", "my-app", "--config", configPath); err != nil {
		t.Fatal(err)
	}
}

func runCLIWithInput(t *testing.T, runner interface {
	Run(context.Context, string, []string, io.Writer, io.Writer) error
}, input string, args ...string) (string, error) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(writer, input); err != nil {
		t.Fatal(err)
	}
	_ = writer.Close()
	previous := os.Stdin
	os.Stdin = reader
	defer func() {
		os.Stdin = previous
		_ = reader.Close()
	}()
	return runCLIWithRunner(t, runner, args...)
}

func TestLocalTargetSecretRotateRestart(t *testing.T) {
	configPath := writeLocalConfig(t, `{
	  "project": "my-app",
	  "services": {"web": {"image": "nginx:1.27-alpine", "ports": ["8080:80"], "secrets": ["db_password"]}}
	}`)
	stateDir := filepath.Join(filepath.Dir(configPath), ".hardvoxel")
	if err := os.MkdirAll(filepath.Join(stateDir, "secrets", "my-app"), 0o700); err != nil {
		t.Fatal(err)
	}
	secretPath := filepath.Join(stateDir, "secrets", "my-app", "db_password")
	if err := os.WriteFile(secretPath, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HARDVOXEL_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	t.Setenv("HARDVOXEL_URL", "")
	t.Setenv("HARDVOXEL_TOKEN", "")
	docker := newLocalDocker()
	if _, err := runCLIWithRunner(t, docker, "up", "--config", configPath); err != nil {
		t.Fatal(err)
	}
	out, err := runCLIWithInput(t, docker, "new\n",
		"secret", "rotate", "db_password", "--restart", "--project", "my-app", "--config", configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Rotated db_password for my-app") || !strings.Contains(out, "Restarting my-app") {
		t.Fatalf("rotate output = %q", out)
	}
	if data, err := os.ReadFile(secretPath); err != nil || string(data) != "new" {
		t.Fatalf("secret = %q, err = %v", data, err)
	}
	out, err = runCLIWithRunner(t, docker, "deployments", "my-app", "--config", configPath, "--json")
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Deployments []struct {
			Status string `json:"status"`
		} `json:"deployments"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil || len(list.Deployments) < 2 {
		t.Fatalf("deployments = %q, err = %v", out, err)
	}
}

func TestLocalTargetPreview(t *testing.T) {
	configPath := writeLocalConfig(t, `{
	  "project": "my-app",
	  "services": {"web": {"image": "nginx:1.27-alpine", "domain": "app.example.com", "port": 80}}
	}`)
	t.Setenv("HARDVOXEL_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	t.Setenv("HARDVOXEL_URL", "")
	t.Setenv("HARDVOXEL_TOKEN", "")
	docker := newLocalDocker()
	if _, err := runCLIWithRunner(t, docker, "up", "--config", configPath); err != nil {
		t.Fatal(err)
	}
	out, err := runCLIWithRunner(t, docker, "deployments", "my-app", "--config", configPath, "--json")
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Deployments []struct {
			ID string `json:"id"`
		} `json:"deployments"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil || len(list.Deployments) == 0 {
		t.Fatalf("deployments = %q, err = %v", out, err)
	}
	out, err = runCLIWithRunner(t, docker, "preview", list.Deployments[0].ID, "--ttl", "1h", "--config", configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Preview ") || !strings.Contains(out, "Host: preview-") ||
		!strings.Contains(out, ".app.example.com") {
		t.Fatalf("preview output = %q", out)
	}
	fields := strings.Fields(strings.Split(out, "\n")[0])
	if len(fields) < 2 {
		t.Fatalf("preview output = %q", out)
	}
	name := fields[1]
	out, err = runCLIWithRunner(t, docker, "preview", "list", "--config", configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, name) {
		t.Fatalf("preview list = %q", out)
	}
	out, err = runCLIWithRunner(t, docker, "preview", "rm", name, "--config", configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Removed preview "+name) {
		t.Fatalf("preview rm = %q", out)
	}
	out, err = runCLIWithRunner(t, docker, "preview", "list", "--config", configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "no previews for my-app") {
		t.Fatalf("preview list after rm = %q", out)
	}
}

func TestLocalTargetVolumeBackupRestore(t *testing.T) {
	configPath := writeLocalConfig(t, `{
	  "project": "my-app",
	  "services": {"web": {"image": "nginx:1.27-alpine", "ports": ["8080:80"], "volumes": ["data:/data"]}}
	}`)
	t.Setenv("HARDVOXEL_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	t.Setenv("HARDVOXEL_URL", "")
	t.Setenv("HARDVOXEL_TOKEN", "")
	docker := newLocalDocker()
	mountpoint := t.TempDir()
	docker.volumes["data"] = mountpoint
	if err := os.WriteFile(filepath.Join(mountpoint, "old.txt"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLIWithRunner(t, docker, "up", "--config", configPath); err != nil {
		t.Fatal(err)
	}
	backupPath := filepath.Join(t.TempDir(), "data.tar")
	out, err := runCLIWithRunner(t, docker, "admin", "volume", "backup", "data", "--project", "my-app", "--to", backupPath, "--config", configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Backed up volume data from my-app") {
		t.Fatalf("backup output = %q", out)
	}
	info, err := os.Stat(backupPath)
	if err != nil || info.Size() == 0 || info.Mode().Perm() != 0o600 {
		t.Fatalf("backup file = %v, err = %v", info, err)
	}

	restorePath := filepath.Join(t.TempDir(), "restore.tar")
	file, err := os.Create(restorePath)
	if err != nil {
		t.Fatal(err)
	}
	writer := tar.NewWriter(file)
	if err := writer.WriteHeader(&tar.Header{Name: "restored.txt", Mode: 0o600, Size: 3, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("new")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLIWithRunner(t, docker, "admin", "volume", "restore", "data", "--project", "my-app", "--from", restorePath, "--config", configPath); err == nil {
		t.Fatal("restore without --yes should fail")
	}
	out, err = runCLIWithRunner(t, docker, "admin", "volume", "restore", "data", "--project", "my-app", "--from", restorePath, "--yes", "--config", configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Restored volume data for my-app") {
		t.Fatalf("restore output = %q", out)
	}
	data, err := os.ReadFile(filepath.Join(mountpoint, "restored.txt"))
	if err != nil || string(data) != "new" {
		t.Fatalf("restored data = %q, err = %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(mountpoint, "old.txt")); !os.IsNotExist(err) {
		t.Fatalf("old file still exists: %v", err)
	}
}

func TestServerTargetRejectsBindMounts(t *testing.T) {
	configPath := writeLocalConfig(t, `{
	  "project": "my-app",
	  "services": {"web": {"image": "nginx", "domain": "app.example.com", "port": 80, "volumes": ["./data:/data"]}}
	}`)
	t.Setenv("HARDVOXEL_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	t.Setenv("HARDVOXEL_URL", "https://deploy.example.com")
	t.Setenv("HARDVOXEL_TOKEN", "hv_test")
	if _, err := runCLI(t, "up", "--config", configPath); err == nil || !strings.Contains(err.Error(), "bind mounts require a local target") {
		t.Fatalf("bind mount error = %v", err)
	}
}

func TestLocalTargetLockRejectsConcurrentCommand(t *testing.T) {
	configPath := writeLocalConfig(t, `{"project":"my-app","services":{"web":{"image":"nginx"}}}`)
	t.Setenv("HARDVOXEL_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	t.Setenv("HARDVOXEL_URL", "")
	t.Setenv("HARDVOXEL_TOKEN", "")
	node, err := localnode.Start(filepath.Dir(configPath), "test", runtime.New("docker"))
	if err != nil {
		t.Fatal(err)
	}
	defer node.Close()
	if _, err := runCLIWithRunner(t, newLocalDocker(), "status", "my-app", "--config", configPath); err == nil ||
		!strings.Contains(err.Error(), "another local Hardvoxel command") {
		t.Fatalf("concurrent command error = %v", err)
	}
}

func TestServerCommandAndResolution(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("HARDVOXEL_CONFIG", configPath)
	t.Setenv("HARDVOXEL_URL", "")
	t.Setenv("HARDVOXEL_TOKEN", "")
	if err := WriteClientConfig(ClientConfig{
		Default: "prod",
		Servers: map[string]Server{"prod": {URL: "https://deploy.example.com", Token: "tok"}},
	}); err != nil {
		t.Fatal(err)
	}
	out, err := runCLI(t, "server", "list")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "* prod") || !strings.Contains(out, " local") {
		t.Fatalf("server list = %q", out)
	}
	out, err = runCLI(t, "server", "list", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"local"`) || !strings.Contains(out, `"prod"`) {
		t.Fatalf("server list json = %q", out)
	}
	if _, err := runCLI(t, "server", "use", "local"); err != nil {
		t.Fatal(err)
	}
	saved, err := ReadClientConfig()
	if err != nil || saved.Default != "local" {
		t.Fatalf("saved = %#v, err = %v", saved, err)
	}
	server, err := ResolveServer(saved, "")
	if err != nil || !server.Local {
		t.Fatalf("resolved = %#v, err = %v", server, err)
	}
	if _, err := runCLI(t, "server", "remove", "prod"); err != nil {
		t.Fatal(err)
	}
	saved, _ = ReadClientConfig()
	if len(saved.Servers) != 0 {
		t.Fatalf("servers = %#v", saved.Servers)
	}
	if _, err := ResolveServer(saved, "missing"); err == nil {
		t.Fatal("unknown server should fail")
	}
}

func TestServerLocalTargetSelection(t *testing.T) {
	envConfigPath := writeLocalConfig(t, `{
	  "project": "my-app",
	  "services": {"web": {"image": "nginx"}},
	  "environments": {"staging": {"project": "my-app-staging"}}
	}`)
	if project, err := projectName(Flags{Config: envConfigPath, Environment: "staging"}, ""); err != nil || project != "my-app-staging" {
		t.Fatalf("project = %q, err = %v", project, err)
	}
	if project, err := projectName(Flags{Config: envConfigPath}, ""); err != nil || project != "my-app" {
		t.Fatalf("base project = %q, err = %v", project, err)
	}
	configPath := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("HARDVOXEL_CONFIG", configPath)
	t.Setenv("HARDVOXEL_URL", "")
	t.Setenv("HARDVOXEL_TOKEN", "")

	out, err := runCLI(t, "server", "list")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "* local") {
		t.Fatalf("server list = %q", out)
	}
	out, err = runCLI(t, "server", "use", "local")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `Using "local"`) {
		t.Fatalf("server use = %q", out)
	}
	saved, err := ReadClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	if saved.Default != "local" {
		t.Fatalf("default = %q", saved.Default)
	}
	if _, err := runCLI(t, "server", "remove", "local"); err == nil {
		t.Fatal("local target should not be removable")
	}
	if _, err := runCLI(t, "--local", "up"); err == nil || !strings.Contains(err.Error(), "unknown option") {
		t.Fatalf("--local error = %v", err)
	}
}
