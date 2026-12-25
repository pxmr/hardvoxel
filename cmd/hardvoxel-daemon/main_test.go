package main

import (
	"strings"
	"testing"
	"time"
)

func TestParseArgsDefaults(t *testing.T) {
	options, help, err := parseArgs(nil)
	if err != nil {
		t.Fatal(err)
	}
	if help {
		t.Fatal("unexpected help")
	}
	if options.APIHost != "127.0.0.1" || options.APIPort != 8787 {
		t.Fatalf("api = %s:%d", options.APIHost, options.APIPort)
	}
	if options.ReconcileInterval != 30*time.Second {
		t.Fatalf("reconcile interval = %s", options.ReconcileInterval)
	}
	if reason := options.AccessLogPath; reason != "/var/lib/hardvoxel-caddy/access.log" {
		t.Fatalf("access log path = %q", reason)
	}
	if options.RetentionKeep != 10 || options.RetentionDays != 30 {
		t.Fatalf("retention = %d/%d", options.RetentionKeep, options.RetentionDays)
	}
}

func TestParseArgsRetentionFlags(t *testing.T) {
	options, help, err := parseArgs([]string{
		"--retention-keep", "4",
		"--retention-days", "14",
		"--reconcile-interval", "0",
		"--api", "127.0.0.1:9000",
	})
	if err != nil {
		t.Fatal(err)
	}
	if help {
		t.Fatal("unexpected help")
	}
	if options.RetentionKeep != 4 || options.RetentionDays != 14 {
		t.Fatalf("retention = %d/%d", options.RetentionKeep, options.RetentionDays)
	}
	if options.ReconcileInterval != 0 {
		t.Fatalf("reconcile interval = %s", options.ReconcileInterval)
	}
	if options.APIPort != 9000 {
		t.Fatalf("api port = %d", options.APIPort)
	}
}

func TestParseArgsEngineURL(t *testing.T) {
	options, help, err := parseArgs([]string{"--engine-url", "unix:///tmp/engine.sock"})
	if err != nil {
		t.Fatal(err)
	}
	if help || options.EngineURL != "unix:///tmp/engine.sock" {
		t.Fatalf("help = %v, options = %#v", help, options)
	}
}

func TestParseArgsRejectsInvalidRetention(t *testing.T) {
	for _, args := range [][]string{
		{"--retention-keep", "0"},
		{"--retention-keep", "-1"},
		{"--retention-days", "0"},
		{"--retention-days", "-2"},
	} {
		if _, _, err := parseArgs(args); err == nil {
			t.Fatalf("args %v should fail", args)
		}
	}
}

func TestParseArgsHelp(t *testing.T) {
	options, help, err := parseArgs([]string{"--help"})
	if err != nil {
		t.Fatal(err)
	}
	if !help || options.RetentionKeep != 10 {
		t.Fatalf("help = %v, options = %#v", help, options)
	}
}

func TestParseAPI(t *testing.T) {
	host, port, err := parseAPI(":9000")
	if err != nil || host != "127.0.0.1" || port != 9000 {
		t.Fatalf("host = %q, port = %d, err = %v", host, port, err)
	}
	for _, value := range []string{"missing-port", "127.0.0.1:70000", "127.0.0.1:abc"} {
		if _, _, err := parseAPI(value); err == nil || !strings.Contains(err.Error(), "--api") {
			t.Fatalf("parseAPI(%q) error = %v", value, err)
		}
	}
}
