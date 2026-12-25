package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/pxmr/hardvoxel/internal/command"
)

func TestParseArgs(t *testing.T) {
	flags, positional, err := ParseArgs([]string{
		"admin", "token", "create", "--name", "ci", "--scopes", "deploy",
		"--no-expiry", "--json",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(positional) != 3 || positional[0] != "admin" {
		t.Fatalf("positional = %#v", positional)
	}
	if flags.Name != "ci" || flags.Scopes != "deploy" || !flags.JSON {
		t.Fatalf("flags = %#v", flags)
	}
	if flags.ExpiresInDays != nil {
		t.Fatal("--no-expiry should clear the expiry")
	}
}

func TestParseForce(t *testing.T) {
	flags, positional, err := ParseArgs([]string{"up", "--force"})
	if err != nil {
		t.Fatal(err)
	}
	if len(positional) != 1 || positional[0] != "up" || !flags.Force {
		t.Fatalf("flags = %#v, positional = %#v", flags, positional)
	}
}

func TestNormalizeURL(t *testing.T) {
	value, err := NormalizeURL("deploy.example.com")
	if err != nil || value != "https://deploy.example.com" {
		t.Fatalf("value = %q, err = %v", value, err)
	}
	if _, err := NormalizeURL("ftp://example.com"); err == nil {
		t.Fatal("expected an unsupported scheme error")
	}
}

func TestConfigRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("HARDVOXEL_CONFIG", path)
	config := ClientConfig{
		Default: "prod",
		Servers: map[string]Server{
			"prod": {URL: "https://deploy.example.com", Token: "hv_test", SSH: "deploy@example.com"},
		},
	}
	if err := WriteClientConfig(config); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o", info.Mode().Perm())
	}
	loaded, err := ReadClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Default != "prod" || loaded.Servers["prod"].Token != "hv_test" {
		t.Fatalf("loaded = %#v", loaded)
	}
}

type fakeSSH struct {
	target string
	args   []string
}

func (f *fakeSSH) Run(ctx context.Context, target string, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	f.target = target
	f.args = append([]string{}, args...)
	return nil
}

type fakeExec struct {
	calls    [][]string
	psOutput string
}

func (f *fakeExec) Run(ctx context.Context, name string, args []string, stdout, stderr io.Writer) error {
	f.calls = append(f.calls, append([]string{name}, args...))
	if len(args) > 0 && args[0] == "ps" && f.psOutput != "" {
		_, _ = io.WriteString(stdout, f.psOutput)
	}
	return nil
}

func writeLocalConfig(t *testing.T, document string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hardvoxel.json")
	if err := os.WriteFile(path, []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLocalUp(t *testing.T) {
	t.Setenv("HARDVOXEL_DOCKER", "podman")
	path := writeLocalConfig(t, `{
	  "project": "my-app",
	  "services": {
	    "web": {
	      "image": "nginx:1.27-alpine",
	      "ports": ["8080:80"],
	      "env": {"B": "2", "A": "1"},
	      "volumes": ["./data:/data"],
	      "restart": "unless-stopped"
	    }
	  }
	}`)
	runner := &fakeExec{}
	var out, errOut bytes.Buffer
	err := RunWith(context.Background(), []string{"--local", "up", "--config", path}, &out, &errOut,
		Dependencies{Exec: runner, SSH: &fakeSSH{}})
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"podman", "pull", "nginx:1.27-alpine"},
		{"podman", "rm", "-f", "my-app-web"},
		{"podman", "run", "-d", "--name", "my-app-web",
			"--label", "hardvoxel.project=my-app",
			"--label", "hardvoxel.service=web",
			"--restart", "unless-stopped",
			"-p", "8080:80",
			"-e", "A=1", "-e", "B=2",
			"-v", "./data:/data",
			"nginx:1.27-alpine"},
	}
	if !reflect.DeepEqual(runner.calls, want) {
		t.Fatalf("calls = %#v, want %#v", runner.calls, want)
	}
	if !strings.Contains(out.String(), "done") || !strings.Contains(out.String(), "pulling nginx:1.27-alpine") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestLocalDown(t *testing.T) {
	t.Setenv("HARDVOXEL_DOCKER", "docker")
	path := writeLocalConfig(t, `{"project":"my-app","services":{"web":{"image":"nginx"}}}`)
	runner := &fakeExec{psOutput: "id1\nid2\n"}
	var out bytes.Buffer
	err := RunWith(context.Background(), []string{"--local", "down", "--config", path}, &out, &out,
		Dependencies{Exec: runner, SSH: &fakeSSH{}})
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"docker", "ps", "-aq", "--filter", "label=hardvoxel.project=my-app"},
		{"docker", "rm", "-f", "id1", "id2"},
	}
	if !reflect.DeepEqual(runner.calls, want) {
		t.Fatalf("calls = %#v, want %#v", runner.calls, want)
	}
	if !strings.Contains(out.String(), "removed 2 container(s)") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestLocalDownNoContainers(t *testing.T) {
	t.Setenv("HARDVOXEL_DOCKER", "docker")
	path := writeLocalConfig(t, `{"project":"my-app","services":{"web":{"image":"nginx"}}}`)
	runner := &fakeExec{}
	var out bytes.Buffer
	err := RunWith(context.Background(), []string{"--local", "down", "--config", path}, &out, &out,
		Dependencies{Exec: runner, SSH: &fakeSSH{}})
	if err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 1 || !strings.Contains(out.String(), "no containers for my-app") {
		t.Fatalf("calls = %#v, output = %q", runner.calls, out.String())
	}
}

func TestLocalStatus(t *testing.T) {
	t.Setenv("HARDVOXEL_DOCKER", "docker")
	path := writeLocalConfig(t, `{"project":"my-app","services":{"web":{"image":"nginx"}}}`)
	runner := &fakeExec{psOutput: "NAMES STATUS IMAGE\nmy-app-web Up nginx\n"}
	var out bytes.Buffer
	err := RunWith(context.Background(), []string{"--local", "status", "--config", path}, &out, &out,
		Dependencies{Exec: runner, SSH: &fakeSSH{}})
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{
		"docker", "ps", "-a",
		"--filter", "label=hardvoxel.project=my-app",
		"--format", "table {{.Names}}\t{{.Status}}\t{{.Image}}",
	}}
	if !reflect.DeepEqual(runner.calls, want) {
		t.Fatalf("calls = %#v, want %#v", runner.calls, want)
	}
	if !strings.Contains(out.String(), "my-app-web") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestLocalLogs(t *testing.T) {
	t.Setenv("HARDVOXEL_DOCKER", "docker")
	path := writeLocalConfig(t, `{"project":"my-app","services":{"web":{"image":"nginx"}}}`)
	runner := &fakeExec{}
	var out bytes.Buffer
	err := RunWith(context.Background(), []string{"--local", "logs", "web", "--config", path}, &out, &out,
		Dependencies{Exec: runner, SSH: &fakeSSH{}})
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"docker", "logs", "-f", "my-app-web"}}
	if !reflect.DeepEqual(runner.calls, want) {
		t.Fatalf("calls = %#v, want %#v", runner.calls, want)
	}

	for _, args := range [][]string{
		{"--local", "logs", "--config", path},
		{"--local", "logs", "missing", "--config", path},
		{"--local", "bogus", "--config", path},
	} {
		var output bytes.Buffer
		if err := RunWith(context.Background(), args, &output, &output,
			Dependencies{Exec: runner, SSH: &fakeSSH{}}); err == nil {
			t.Fatalf("args %v should fail", args)
		}
	}
}

func TestRemoteAdminUsesInjectedSSH(t *testing.T) {
	t.Setenv("HARDVOXEL_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	ssh := &fakeSSH{}
	deps := Dependencies{SSH: ssh, Exec: command.OS{}}
	var out bytes.Buffer
	err := RunWith(context.Background(), []string{
		"admin", "token", "list",
		"--ssh", "deploy@example.com",
		"--admin-socket", filepath.Join(t.TempDir(), "missing.sock"),
	}, &out, &out, deps)
	if err != nil {
		t.Fatal(err)
	}
	if ssh.target != "deploy@example.com" {
		t.Fatalf("target = %q", ssh.target)
	}
	expected := []string{"hardvoxel", "admin", "token", "list"}
	if !reflect.DeepEqual(ssh.args, expected) {
		t.Fatalf("args = %#v", ssh.args)
	}
}

func TestRemoteSecretUsesInjectedSSH(t *testing.T) {
	t.Setenv("HARDVOXEL_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	ssh := &fakeSSH{}
	deps := Dependencies{SSH: ssh, Exec: command.OS{}}
	var out bytes.Buffer
	err := RunWith(context.Background(), []string{
		"secret", "list",
		"--project", "my-app",
		"--ssh", "deploy@example.com",
	}, &out, &out, deps)
	if err != nil {
		t.Fatal(err)
	}
	if ssh.target != "deploy@example.com" {
		t.Fatalf("target = %q", ssh.target)
	}
	expected := []string{"hardvoxel", "secret", "list", "--project", "my-app"}
	if !reflect.DeepEqual(ssh.args, expected) {
		t.Fatalf("args = %#v", ssh.args)
	}
}
