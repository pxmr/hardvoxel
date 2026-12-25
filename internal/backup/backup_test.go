package backup

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pxmr/hardvoxel/internal/config"
	"github.com/pxmr/hardvoxel/internal/secrets"
	"github.com/pxmr/hardvoxel/internal/state"
)

func prepareBackupSource(t *testing.T) (string, string) {
	t.Helper()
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
	deployment, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SucceedDeployment(deployment.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	secretsPath := filepath.Join(dir, "secrets")
	secretStore := secrets.NewStore(secretsPath)
	if _, err := secretStore.Set("my-app", "db_password", "s3cret"); err != nil {
		t.Fatal(err)
	}
	return statePath, secretsPath
}

func TestEncryptedBackupRoundTrip(t *testing.T) {
	statePath, secretsPath := prepareBackupSource(t)
	dir := t.TempDir()
	archivePath := filepath.Join(dir, "backup.hvbak")
	if err := CreateEncrypted(context.Background(), statePath, secretsPath, archivePath, "correct horse"); err != nil {
		t.Fatal(err)
	}
	version, err := secrets.NewStore(secretsPath).Version("my-app", "db_password")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(data), string(magic)) {
		t.Fatal("archive does not have encrypted magic header")
	}
	if strings.Contains(string(data), "s3cret") {
		t.Fatal("archive leaked plaintext secret")
	}
	info, err := os.Stat(archivePath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("archive mode = %v, err = %v", info, err)
	}

	restoredState := filepath.Join(dir, "restored", "state.db")
	restoredSecrets := filepath.Join(dir, "restored", "secrets")
	if err := RestoreEncrypted(archivePath, restoredState, restoredSecrets, "correct horse", false); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(restoredState)
	if err != nil {
		t.Fatal(err)
	}
	project, err := store.GetProject("my-app")
	_ = store.Close()
	if err != nil || project == nil || project.CurrentDeploymentID == nil {
		t.Fatalf("project = %#v, err = %v", project, err)
	}
	value, err := secrets.NewStore(restoredSecrets).Read("my-app", "db_password")
	if err != nil || value != "s3cret" {
		t.Fatalf("secret = %q, err = %v", value, err)
	}
	oldValue, err := secrets.NewStore(restoredSecrets).ReadVersion("my-app", "db_password", version)
	if err != nil || oldValue != "s3cret" {
		t.Fatalf("secret version = %q, err = %v", oldValue, err)
	}

	if err := RestoreEncrypted(archivePath, restoredState, restoredSecrets, "correct horse", false); err == nil {
		t.Fatal("restore should refuse to overwrite without --yes")
	}
	if err := RestoreEncrypted(archivePath, filepath.Join(dir, "wrong", "state.db"),
		filepath.Join(dir, "wrong", "secrets"), "wrong passphrase", false); err == nil {
		t.Fatal("wrong passphrase should fail")
	}
	tampered := append([]byte{}, data...)
	tampered[len(tampered)-1] ^= 0xff
	tamperedPath := filepath.Join(dir, "tampered.hvbak")
	if err := os.WriteFile(tamperedPath, tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RestoreEncrypted(tamperedPath, filepath.Join(dir, "tamper", "state.db"),
		filepath.Join(dir, "tamper", "secrets"), "correct horse", false); err == nil {
		t.Fatal("tampered archive should fail")
	}
}
