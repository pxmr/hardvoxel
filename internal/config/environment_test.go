package config

import (
	"strings"
	"testing"
)

func TestEnvironments(t *testing.T) {
	document := `{
	  "project": "my-app",
	  "services": {
	    "web": {
	      "image": "nginx",
	      "domain": "prod.example.com",
	      "port": 80,
	      "env": {"A": "1", "SHARED": "base"}
	    }
	  },
	  "environments": {
	    "staging": {
	      "project": "my-app-staging",
	      "services": {
	        "web": {
	          "domain": "staging.example.com",
	          "env": {"B": "2", "SHARED": "staging"}
	        }
	      }
	    }
	  }
	}`
	base, err := Parse([]byte(document), "hardvoxel.json", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if base.Project != "my-app" || *base.Services["web"].Domain != "prod.example.com" {
		t.Fatalf("base = %#v", base)
	}
	staging, err := Parse([]byte(document), "hardvoxel.json", Options{Environment: "staging"})
	if err != nil {
		t.Fatal(err)
	}
	service := staging.Services["web"]
	if staging.Project != "my-app-staging" || *service.Domain != "staging.example.com" ||
		service.Env["A"] != "1" || service.Env["B"] != "2" || service.Env["SHARED"] != "staging" {
		t.Fatalf("staging = %#v", staging)
	}
	if _, err := Parse([]byte(document), "hardvoxel.json", Options{Environment: "missing"}); err == nil ||
		!strings.Contains(err.Error(), `unknown environment "missing"`) {
		t.Fatalf("missing env error = %v", err)
	}
}

func TestEnvironmentValidation(t *testing.T) {
	nested := `{"project":"my-app","services":{"web":{"image":"nginx"}},"environments":{"dev":{"environments":{}}}}`
	if _, err := Parse([]byte(nested), "config", Options{}); err == nil || !strings.Contains(err.Error(), "cannot contain environments") {
		t.Fatalf("nested environments error = %v", err)
	}
	invalid := `{"project":"my-app","services":{"web":{"image":"nginx"}},"environments":{"dev":{"services":{"web":{"bogus":true}}}}}`
	if _, err := Parse([]byte(invalid), "config", Options{}); err == nil || !strings.Contains(err.Error(), `environment "dev"`) {
		t.Fatalf("invalid environment error = %v", err)
	}
	badName := `{"project":"my-app","services":{"web":{"image":"nginx"}},"environments":{"Bad_Name":{}}}`
	if _, err := Parse([]byte(badName), "config", Options{}); err == nil || !strings.Contains(err.Error(), "environment name") {
		t.Fatalf("bad environment name error = %v", err)
	}
}
