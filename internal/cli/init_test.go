package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/pxmr/hardvoxel/internal/config"
)

func TestInitCommand(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hardvoxel.json")
	t.Setenv("HARDVOXEL_CONFIG", filepath.Join(dir, "client.json"))
	t.Setenv("HARDVOXEL_URL", "")
	t.Setenv("HARDVOXEL_TOKEN", "")

	out, err := runCLI(t, "init", "my-app", "--config", path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Wrote ") || !strings.Contains(out, "Project: my-app") {
		t.Fatalf("output = %q", out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := config.Parse(data, path, config.Options{Capabilities: config.LocalCapabilities})
	if err != nil {
		t.Fatal(err)
	}
	service := spec.Services["web"]
	if spec.Project != "my-app" || !reflect.DeepEqual(service.Ports, []string{"8080:80"}) ||
		service.Domain != nil || service.Restart != "unless-stopped" {
		t.Fatalf("local spec = %#v", spec)
	}

	if _, err := runCLI(t, "init", "my-app", "--config", path); err == nil ||
		!strings.Contains(err.Error(), "already exists") {
		t.Fatalf("existing file error = %v", err)
	}
	if err := WriteClientConfig(ClientConfig{
		Default: "prod",
		Servers: map[string]Server{"prod": {URL: "https://deploy.example.com", Token: "tok"}},
	}); err != nil {
		t.Fatal(err)
	}
	out, err = runCLI(t, "init", "other-app", "--config", path, "--force", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Config  string `json:"config"`
		Project string `json:"project"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatal(err)
	}
	if result.Project != "other-app" || result.Config != path {
		t.Fatalf("result = %#v", result)
	}
	data, _ = os.ReadFile(path)
	spec, err = config.Parse(data, path, config.Options{})
	if err != nil || spec.Project != "other-app" {
		t.Fatalf("spec = %#v, err = %v", spec, err)
	}
	service = spec.Services["web"]
	if service.Domain == nil || *service.Domain != "app.example.com" || service.Port == nil || *service.Port != 80 {
		t.Fatalf("server spec = %#v", spec)
	}

	if _, err := runCLI(t, "init", "Bad_Project", "--config", filepath.Join(dir, "bad.json")); err == nil {
		t.Fatal("invalid project should fail")
	}
}
