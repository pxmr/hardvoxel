package secrets

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStoreLifecycle(t *testing.T) {
	store := NewStore(t.TempDir())
	info, err := store.Set("my-app", "db_password", "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	if info.Name != "db_password" || info.Size != 6 {
		t.Fatalf("info = %#v", info)
	}
	path := filepath.Join(store.root, "my-app", "db_password")
	stat, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if stat.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o", stat.Mode().Perm())
	}
	value, err := store.Read("my-app", "db_password")
	if err != nil || value != "s3cret" {
		t.Fatalf("value = %q, err = %v", value, err)
	}
	items, err := store.List("my-app")
	if err != nil || len(items) != 1 {
		t.Fatalf("items = %#v, err = %v", items, err)
	}
	if err := store.Remove("my-app", "db_password"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Read("my-app", "db_password"); err == nil {
		t.Fatal("expected a missing secret error")
	}
}

func TestSecretVersions(t *testing.T) {
	store := NewStore(t.TempDir())
	first, err := store.Set("my-app", "db_password", "old")
	if err != nil || first.Version == "" {
		t.Fatalf("info = %#v, err = %v", first, err)
	}
	second, err := store.Set("my-app", "db_password", "new")
	if err != nil || second.Version == "" || second.Version == first.Version {
		t.Fatalf("info = %#v, err = %v", second, err)
	}
	if value, err := store.ReadVersion("my-app", "db_password", first.Version); err != nil || value != "old" {
		t.Fatalf("old version = %q, err = %v", value, err)
	}
	if current, err := store.Version("my-app", "db_password"); err != nil || current != second.Version {
		t.Fatalf("current version = %q, err = %v", current, err)
	}
	if value, err := store.Read("my-app", "db_password"); err != nil || value != "new" {
		t.Fatalf("current = %q, err = %v", value, err)
	}
	if err := store.Remove("my-app", "db_password"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadVersion("my-app", "db_password", first.Version); err == nil {
		t.Fatal("removed secret should remove versions")
	}
}

func TestInvalidNames(t *testing.T) {
	store := NewStore(t.TempDir())
	if _, err := store.Set("../bad", "name", "x"); err == nil {
		t.Fatal("invalid project should fail")
	}
	if _, err := store.Set("my-app", "Bad Name", "x"); err == nil {
		t.Fatal("invalid secret should fail")
	}
}
