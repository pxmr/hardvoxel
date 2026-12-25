package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseValidConfig(t *testing.T) {
	document := `{
	  "version": 1,
	  "project": "my-app",
	  "services": {
	    "web": {
	      "image": "nginx:1.27-alpine",
	      "domain": "app.example.com",
	      "port": 80,
	      "env": {"DEBUG": false, "PORT": 8080},
	      "healthcheck": {"path": "/health"},
	      "resources": {"cpus": 0.5, "memory": "256m"}
	    }
	  }
	}`
	parsed, err := Parse([]byte(document), "hardvoxel.json", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Project != "my-app" {
		t.Fatalf("project = %q", parsed.Project)
	}
	service := parsed.Services["web"]
	if service.Domain == nil || *service.Domain != "app.example.com" {
		t.Fatalf("domain = %v", service.Domain)
	}
	if service.Env["DEBUG"] != "false" || service.Env["PORT"] != "8080" {
		t.Fatalf("env = %#v", service.Env)
	}
	if service.Healthcheck.Interval != 5 || service.Healthcheck.Retries != 3 {
		t.Fatalf("healthcheck defaults = %#v", service.Healthcheck)
	}
	if service.Restart != "unless-stopped" || service.Strategy != "rolling" {
		t.Fatalf("defaults = %#v", service)
	}
}

func TestParseIsolationOptions(t *testing.T) {
	document := `{"project":"my-app","services":{"web":{
	  "image":"nginx:1.27-alpine",
	  "read_only":true,
	  "resources":{"pids":128}
	}}}`
	parsed, err := Parse([]byte(document), "hardvoxel.json", Options{})
	if err != nil {
		t.Fatal(err)
	}
	service := parsed.Services["web"]
	if !service.ReadOnly || service.Resources == nil || service.Resources.PIDs == nil || *service.Resources.PIDs != 128 {
		t.Fatalf("service = %#v", service)
	}
	for _, pids := range []string{"0", "-1", "4097"} {
		document := `{"project":"my-app","services":{"web":{"image":"nginx","resources":{"pids":` + pids + `}}}}`
		if _, err := Parse([]byte(document), "config", Options{}); err == nil || !strings.Contains(err.Error(), "pids must be an integer") {
			t.Fatalf("pids %s error = %v", pids, err)
		}
	}
}

func TestParseRejectsDangerousRuntimeOptions(t *testing.T) {
	for _, field := range []string{
		`"privileged":true`,
		`"cap_add":["NET_ADMIN"]`,
		`"network_mode":"host"`,
		`"pid":"host"`,
		`"devices":["/dev/kmsg:/dev/kmsg"]`,
	} {
		document := `{"project":"my-app","services":{"web":{"image":"nginx",` + field + `}}}`
		if _, err := Parse([]byte(document), "config", Options{}); err == nil {
			t.Fatalf("expected %s to be rejected", field)
		}
	}
}

func TestParseRejectsUnknownField(t *testing.T) {
	document := `{"project":"my-app","services":{"web":{"image":"nginx","extra":true}}}`
	if _, err := Parse([]byte(document), "config", Options{}); err == nil {
		t.Fatal("expected an error")
	}
}

func TestParsePortHostValidation(t *testing.T) {
	accept := `{"project":"my-app","services":{"web":{"image":"nginx","ports":["127.0.0.1:8080:80","[::1]:9000:9000"]}}}`
	if _, err := Parse([]byte(accept), "config", Options{}); err != nil {
		t.Fatal(err)
	}

	reject := `{"project":"my-app","services":{"web":{"image":"nginx","ports":["localhost:8080:80"]}}}`
	if _, err := Parse([]byte(reject), "config", Options{}); err == nil || !strings.Contains(err.Error(), "host must be an IP") {
		t.Fatalf("error = %v", err)
	}
}

func TestParseRejectsDuplicateDomains(t *testing.T) {
	document := `{"project":"my-app","services":{
	  "web":{"image":"nginx","domain":"app.example.com","port":80},
	  "api":{"image":"nginx","domain":"app.example.com","port":8080}
	}}`
	if _, err := Parse([]byte(document), "config", Options{}); err == nil || !strings.Contains(err.Error(), "both use domain") {
		t.Fatalf("error = %v", err)
	}
}

func TestParseRejectsControlHostDomain(t *testing.T) {
	document := `{"project":"my-app","services":{"web":{"image":"nginx","domain":"deploy.example.com","port":80}}}`
	if _, err := Parse([]byte(document), "config", Options{ControlHost: "deploy.example.com"}); err == nil || !strings.Contains(err.Error(), "control-plane hostname") {
		t.Fatalf("error = %v", err)
	}
}

func TestParseRejectsFlagLikeImage(t *testing.T) {
	document := `{"project":"my-app","services":{"web":{"image":"--privileged"}}}`
	if _, err := Parse([]byte(document), "config", Options{}); err == nil || !strings.Contains(err.Error(), "OCI image reference") {
		t.Fatalf("error = %v", err)
	}
}

func TestParseLocalConfig(t *testing.T) {
	document := `{"project":"my-app","services":{"web":{
	  "image":"nginx:1.27-alpine",
	  "ports":["8080:80"],
	  "env":{"NODE_ENV":"production","DEBUG":false},
	  "volumes":["./data:/data"],
	  "restart":"unless-stopped"
	}}}`
	parsed, err := Parse([]byte(document), "hardvoxel.json", Options{Capabilities: LocalCapabilities})
	if err != nil {
		t.Fatal(err)
	}
	service := parsed.Services["web"]
	if parsed.Version != 1 || service.Restart != "unless-stopped" {
		t.Fatalf("parsed = %#v", parsed)
	}
	if !reflect.DeepEqual(service.Ports, []string{"8080:80"}) {
		t.Fatalf("ports = %#v", service.Ports)
	}
	if service.Env["NODE_ENV"] != "production" || service.Env["DEBUG"] != "false" {
		t.Fatalf("env = %#v", service.Env)
	}
	if !reflect.DeepEqual(service.Volumes, []string{"./data:/data"}) {
		t.Fatalf("volumes = %#v", service.Volumes)
	}
	if _, err := Parse([]byte(document), "hardvoxel.json", Options{}); err == nil ||
		!strings.Contains(err.Error(), "bind mounts require a local target") {
		t.Fatalf("server parse error = %v", err)
	}
}

func TestParseRejectsUnnamedVolumeInDaemonMode(t *testing.T) {
	document := `{"project":"my-app","services":{"web":{"image":"nginx","volumes":["./data:/data"]}}}`
	if _, err := Parse([]byte(document), "config", Options{}); err == nil {
		t.Fatal("expected an error")
	}
}

func TestParseRejectsMissingSecretReference(t *testing.T) {
	document := `{"project":"my-app","services":{"web":{
	  "image":"nginx","secrets":["db_password"],"env_from_secrets":{"DB_PASSWORD":"other"}
	}}}`
	if _, err := Parse([]byte(document), "config", Options{}); err == nil || !strings.Contains(err.Error(), "not in secrets") {
		t.Fatalf("error = %v", err)
	}
}

func TestParseRejectsLongAlias(t *testing.T) {
	document := `{"project":"` + strings.Repeat("a", 60) + `","services":{"web":{"image":"nginx"}}}`
	if _, err := Parse([]byte(document), "config", Options{}); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("error = %v", err)
	}
}
