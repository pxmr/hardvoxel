package state

import (
	"database/sql"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestStateSchemaContract(t *testing.T) {
	if schemaVersion != 6 {
		t.Fatalf("schemaVersion = %d, want 6; update migration contract tests and VERSIONING.md for any migration change", schemaVersion)
	}
	store := openTest(t)
	var raw string
	if err := store.db.QueryRow("SELECT value FROM meta WHERE key = 'schema_version'").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if raw != "6" {
		t.Fatalf("stored schema_version = %q, want 6", raw)
	}
	if got, want := tableNames(t, store), []string{"audit", "deployments", "meta", "projects", "tokens"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("tables = %v, want %v", got, want)
	}
}

func TestMigrationDropsRemovedPreviewTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`INSERT INTO meta (key, value) VALUES ('schema_version', '5')`,
		`CREATE TABLE previews (name TEXT PRIMARY KEY, project TEXT NOT NULL)`,
		`INSERT INTO previews (name, project) VALUES ('preview-1', 'my-app')`,
	} {
		if _, err := db.Exec(statement); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if got := tableNames(t, store); containsString(got, "previews") {
		t.Fatalf("previews table survived migration: %v", got)
	}
	var raw string
	if err := store.db.QueryRow("SELECT value FROM meta WHERE key = 'schema_version'").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if raw != "6" {
		t.Fatalf("migrated schema_version = %q, want 6", raw)
	}
}

func tableNames(t *testing.T, store *Store) []string {
	t.Helper()
	rows, err := store.db.Query("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	sort.Strings(names)
	return names
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
