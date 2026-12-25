package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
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
