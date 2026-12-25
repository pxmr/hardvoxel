package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pxmr/hardvoxel/internal/config"
	"github.com/pxmr/hardvoxel/internal/secrets"
	"github.com/pxmr/hardvoxel/internal/state"
)

func TestEncryptedBackupRestoreCommand(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.db")
	store, err := state.Open(statePath)
	if err != nil {
		t.Fatal(err)
	}
	spec := config.Config{
		Version: 1, Project: "my-app",
		Services: map[string]config.Service{"web": {Image: "nginx", Restart: "unless-stopped", Strategy: "rolling"}},
	}
	if _, err := store.ApplyProject("my-app", spec); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	secretsPath := filepath.Join(dir, "secrets")
	if _, err := secrets.NewStore(secretsPath).Set("my-app", "db_password", "s3cret"); err != nil {
		t.Fatal(err)
	}
	passphrasePath := filepath.Join(dir, "passphrase")
	if err := os.WriteFile(passphrasePath, []byte("correct horse\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(dir, "backup.hvbak")
	out, err := runCLI(t, "backup", "--state", statePath, "--to", archivePath,
		"--include-secrets", "--secrets", secretsPath, "--passphrase-file", passphrasePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "encrypted secrets") || !strings.Contains(out, "warning:") {
		t.Fatalf("backup output = %q", out)
	}
	restoredState := filepath.Join(dir, "restored", "state.db")
	restoredSecrets := filepath.Join(dir, "restored", "secrets")
	if _, err := runCLI(t, "restore", "--from", archivePath, "--state", restoredState,
		"--secrets", restoredSecrets, "--passphrase-file", passphrasePath); err == nil {
		t.Fatal("restore without --yes should fail")
	}
	out, err = runCLI(t, "restore", "--from", archivePath, "--state", restoredState,
		"--secrets", restoredSecrets, "--passphrase-file", passphrasePath, "--yes")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Restored state and secrets") {
		t.Fatalf("restore output = %q", out)
	}
	restored, err := state.Open(restoredState)
	if err != nil {
		t.Fatal(err)
	}
	project, err := restored.GetProject("my-app")
	_ = restored.Close()
	if err != nil || project == nil {
		t.Fatalf("project = %#v, err = %v", project, err)
	}
	value, err := secrets.NewStore(restoredSecrets).Read("my-app", "db_password")
	if err != nil || value != "s3cret" {
		t.Fatalf("secret = %q, err = %v", value, err)
	}
}
