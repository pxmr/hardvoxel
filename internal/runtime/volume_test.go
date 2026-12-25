package runtime

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func mountpointRunner(t *testing.T, mountpoint string) *fakeRunner {
	t.Helper()
	data, err := json.Marshal([]map[string]string{{"Mountpoint": mountpoint}})
	if err != nil {
		t.Fatal(err)
	}
	return &fakeRunner{stdout: string(data)}
}

func TestVolumeBackupRestore(t *testing.T) {
	source := t.TempDir()
	if err := os.MkdirAll(filepath.Join(source, "nested"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "nested", "data.txt"), []byte("hello"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("nested/data.txt", filepath.Join(source, "link")); err != nil {
		t.Fatal(err)
	}
	client := &CLI{Command: "docker", Runner: mountpointRunner(t, source)}
	var archive bytes.Buffer
	if err := client.BackupVolume(context.Background(), "data", &archive); err != nil {
		t.Fatal(err)
	}

	target := t.TempDir()
	if err := os.WriteFile(filepath.Join(target, "stale.txt"), []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	client.Runner = mountpointRunner(t, target)
	if err := client.RestoreVolume(context.Background(), "data", bytes.NewReader(archive.Bytes())); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(target, "stale.txt")); !os.IsNotExist(err) {
		t.Fatalf("stale file still exists: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(target, "nested", "data.txt"))
	if err != nil || string(data) != "hello" {
		t.Fatalf("data = %q, err = %v", data, err)
	}
	info, err := os.Stat(filepath.Join(target, "nested", "data.txt"))
	if err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("mode = %v, err = %v", info, err)
	}
	link, err := os.Readlink(filepath.Join(target, "link"))
	if err != nil || link != "nested/data.txt" {
		t.Fatalf("link = %q, err = %v", link, err)
	}
}

func TestVolumeRestoreRejectsTraversal(t *testing.T) {
	target := t.TempDir()
	client := &CLI{Command: "docker", Runner: mountpointRunner(t, target)}
	var archive bytes.Buffer
	writer := tar.NewWriter(&archive)
	if err := writer.WriteHeader(&tar.Header{Name: "../escape.txt", Mode: 0o600, Size: 1, Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := client.RestoreVolume(context.Background(), "data", bytes.NewReader(archive.Bytes())); err == nil {
		t.Fatal("expected traversal error")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(target), "escape.txt")); !os.IsNotExist(err) {
		t.Fatalf("escaped file exists: %v", err)
	}
}
