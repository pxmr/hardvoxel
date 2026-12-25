package runtime

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestRegistryAuthHeader(t *testing.T) {
	home := t.TempDir()
	dockerConfig := filepath.Join(t.TempDir(), "docker")
	podmanAuth := filepath.Join(t.TempDir(), "auth.json")
	if err := os.MkdirAll(dockerConfig, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dockerConfig, "config.json"), []byte(`{
	  "auths": {
	    "https://index.docker.io/v1/": {"auth": "`+base64.StdEncoding.EncodeToString([]byte("docker-user:docker-pass"))+`"},
	    "127.0.0.1:5000": {"username": "registry-user", "password": "registry-pass"}
	  }
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(podmanAuth, []byte(`{
	  "auths": {"ghcr.io": {"auth": "`+base64.StdEncoding.EncodeToString([]byte("gh-user:gh-pass"))+`"}}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("DOCKER_CONFIG", dockerConfig)
	t.Setenv("REGISTRY_AUTH_FILE", "")
	t.Setenv("XDG_RUNTIME_DIR", "")

	headers := map[string]engineAuthConfig{}
	for _, image := range []string{"nginx:1.27-alpine", "127.0.0.1:5000/app:1"} {
		header, err := registryAuthHeader(context.Background(), image)
		if err != nil {
			t.Fatal(err)
		}
		if header == "" {
			t.Fatalf("no auth header for %s", image)
		}
		payload, err := base64.URLEncoding.DecodeString(header)
		if err != nil {
			t.Fatal(err)
		}
		var auth engineAuthConfig
		if err := json.Unmarshal(payload, &auth); err != nil {
			t.Fatal(err)
		}
		headers[image] = auth
	}
	if headers["nginx:1.27-alpine"].Username != "docker-user" ||
		headers["nginx:1.27-alpine"].Password != "docker-pass" ||
		headers["nginx:1.27-alpine"].ServerAddress != "docker.io" {
		t.Fatalf("docker hub auth = %#v", headers["nginx:1.27-alpine"])
	}
	if headers["127.0.0.1:5000/app:1"].Username != "registry-user" ||
		headers["127.0.0.1:5000/app:1"].Password != "registry-pass" {
		t.Fatalf("private registry auth = %#v", headers["127.0.0.1:5000/app:1"])
	}

	t.Setenv("DOCKER_CONFIG", filepath.Join(t.TempDir(), "missing"))
	t.Setenv("REGISTRY_AUTH_FILE", podmanAuth)
	header, err := registryAuthHeader(context.Background(), "ghcr.io/example/app:1")
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := base64.URLEncoding.DecodeString(header)
	var auth engineAuthConfig
	_ = json.Unmarshal(payload, &auth)
	if auth.Username != "gh-user" || auth.Password != "gh-pass" || auth.ServerAddress != "ghcr.io" {
		t.Fatalf("podman auth = %#v", auth)
	}

	t.Setenv("REGISTRY_AUTH_FILE", "")
	header, err = registryAuthHeader(context.Background(), "ghcr.io/example/app:1")
	if err != nil || header != "" {
		t.Fatalf("no credentials = %q, %v", header, err)
	}
}

func TestEnginePullSendsRegistryAuth(t *testing.T) {
	configDir := filepath.Join(t.TempDir(), "docker")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "config.json"), []byte(`{
	  "auths": {"127.0.0.1:5000": {"auth": "`+base64.StdEncoding.EncodeToString([]byte("user:pass"))+`"}}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DOCKER_CONFIG", configDir)
	t.Setenv("REGISTRY_AUTH_FILE", "")
	t.Setenv("XDG_RUNTIME_DIR", "")
	var gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("X-Registry-Auth")
		_, _ = io.WriteString(w, "{\"status\":\"ok\"}\n")
	}))
	defer server.Close()
	engine, _ := NewEngine(server.URL)
	if err := engine.Pull(context.Background(), "127.0.0.1:5000/app:1"); err != nil {
		t.Fatal(err)
	}
	if gotAuth == "" {
		t.Fatal("pull did not send X-Registry-Auth")
	}
	payload, err := base64.URLEncoding.DecodeString(gotAuth)
	if err != nil {
		t.Fatal(err)
	}
	var auth engineAuthConfig
	if err := json.Unmarshal(payload, &auth); err != nil || auth.Username != "user" || auth.Password != "pass" {
		t.Fatalf("auth = %#v, err = %v", auth, err)
	}
}

func TestRegistryAuthCredentialHelper(t *testing.T) {
	binDir := t.TempDir()
	helper := filepath.Join(binDir, "docker-credential-testhelper")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\ncat >/dev/null\nprintf '{\"Username\":\"helper-user\",\"Secret\":\"helper-pass\"}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	configDir := filepath.Join(t.TempDir(), "docker")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "config.json"), []byte(`{
	  "credsStore": "testhelper",
	  "credHelpers": {"registry.example.com": "testhelper"}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("DOCKER_CONFIG", configDir)
	t.Setenv("REGISTRY_AUTH_FILE", "")
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	header, err := registryAuthHeader(context.Background(), "registry.example.com/app:1")
	if err != nil {
		t.Fatal(err)
	}
	payload, err := base64.URLEncoding.DecodeString(header)
	if err != nil {
		t.Fatal(err)
	}
	var auth engineAuthConfig
	if err := json.Unmarshal(payload, &auth); err != nil {
		t.Fatal(err)
	}
	if auth.Username != "helper-user" || auth.Password != "helper-pass" || auth.ServerAddress != "registry.example.com" {
		t.Fatalf("helper auth = %#v", auth)
	}
}
