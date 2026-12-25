package state

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/pxmr/hardvoxel/internal/auth"
	"github.com/pxmr/hardvoxel/internal/config"
)

func testSpec() config.Config {
	return config.Config{
		Version: 1,
		Project: "my-app",
		Services: map[string]config.Service{
			"web": {Image: "nginx:1.27-alpine", Restart: "unless-stopped", Strategy: "rolling"},
		},
	}
}

func openTest(t *testing.T) *Store {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func TestApplyProjectAndLatestSucceeded(t *testing.T) {
	store := openTest(t)
	deployment, err := store.ApplyProject("my-app", testSpec())
	if err != nil {
		t.Fatal(err)
	}
	project, err := store.GetProject("my-app")
	if err != nil || project == nil {
		t.Fatalf("project = %v, err = %v", project, err)
	}
	if project.Spec.Project != "my-app" {
		t.Fatalf("spec = %#v", project.Spec)
	}

	latest, err := store.LatestSucceededDeployment("my-app")
	if err != nil || latest != nil {
		t.Fatalf("unexpected latest: %v %v", latest, err)
	}
	if err := store.UpdateDeployment(deployment.ID, "succeeded", nil); err != nil {
		t.Fatal(err)
	}
	latest, err = store.LatestSucceededDeployment("my-app")
	if err != nil || latest == nil || latest.ID != deployment.ID {
		t.Fatalf("latest = %v, err = %v", latest, err)
	}
}

func TestDeploymentRetention(t *testing.T) {
	store := openTest(t)
	first, _ := store.ApplyProject("my-app", testSpec())
	_ = store.UpdateDeployment(first.ID, "succeeded", nil)
	second, _ := store.ApplyProject("my-app", testSpec())
	_ = store.UpdateDeployment(second.ID, "succeeded", nil)
	third, _ := store.ApplyProject("my-app", testSpec())

	removed, err := store.PruneDeployments("my-app", 2, 30, time.Now().Add(31*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("removed = %d", removed)
	}
	if deployment, _ := store.GetDeployment(first.ID); deployment != nil {
		t.Fatal("first deployment should be pruned")
	}
	if deployment, _ := store.GetDeployment(second.ID); deployment == nil {
		t.Fatal("second deployment should remain")
	}
	if deployment, _ := store.GetDeployment(third.ID); deployment == nil {
		t.Fatal("pending deployment should remain")
	}
}

func TestPrunePreservesCurrentDeployment(t *testing.T) {
	store := openTest(t)
	spec := testSpec()
	first, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SucceedDeployment(first.ID); err != nil {
		t.Fatal(err)
	}
	removed, err := store.PruneDeployments("my-app", 0, 30, time.Now().Add(31*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if removed != 0 {
		t.Fatalf("removed current deployment: %d", removed)
	}
	if deployment, _ := store.GetDeployment(first.ID); deployment == nil {
		t.Fatal("current deployment was pruned")
	}

	second, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SucceedDeployment(second.ID); err != nil {
		t.Fatal(err)
	}
	removed, err = store.PruneDeployments("my-app", 1, 30, time.Now().Add(31*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatalf("removed = %d", removed)
	}
	if deployment, _ := store.GetDeployment(first.ID); deployment != nil {
		t.Fatal("old deployment should be pruned")
	}
	if deployment, _ := store.GetDeployment(second.ID); deployment == nil {
		t.Fatal("current deployment should remain")
	}
}

func TestAuditRetention(t *testing.T) {
	store := openTest(t)
	for _, action := range []string{"first", "second", "third"} {
		if err := store.RecordAudit(nil, action, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.PruneAudit(2, 90, time.Now()); err != nil {
		t.Fatal(err)
	}
	events, err := store.ListAudit(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].Action != "third" {
		t.Fatalf("events = %#v", events)
	}
}

func TestTokens(t *testing.T) {
	store := openTest(t)
	token, err := auth.CreateTokenRecord("test", []string{"read"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateToken(token); err != nil {
		t.Fatal(err)
	}
	found, err := store.FindToken(token.ID)
	if err != nil || found == nil || found.Name != "test" {
		t.Fatalf("found = %#v, err = %v", found, err)
	}
	if err := store.RevokeToken(token.ID); err != nil {
		t.Fatal(err)
	}
	found, _ = store.FindToken(token.ID)
	if found.RevokedAt == nil {
		t.Fatal("token should be revoked")
	}
}

func testSpecWithImage(image string) config.Config {
	spec := testSpec()
	service := spec.Services["web"]
	service.Image = image
	spec.Services["web"] = service
	return spec
}

func TestSucceedDeploymentPublishesCurrent(t *testing.T) {
	store := openTest(t)
	firstSpec := testSpecWithImage("nginx:1.27-alpine")
	first, err := store.ApplyProject("my-app", firstSpec)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SucceedDeployment(first.ID); err != nil {
		t.Fatal(err)
	}
	project, err := store.GetProject("my-app")
	if err != nil || project == nil {
		t.Fatalf("project = %v, err = %v", project, err)
	}
	if project.CurrentDeploymentID == nil || *project.CurrentDeploymentID != first.ID {
		t.Fatalf("current deployment = %v", project.CurrentDeploymentID)
	}
	if project.Spec.Services["web"].Image != "nginx:1.27-alpine" {
		t.Fatalf("spec = %#v", project.Spec)
	}

	secondSpec := testSpecWithImage("nginx:1.28-alpine")
	second, err := store.ApplyProject("my-app", secondSpec)
	if err != nil {
		t.Fatal(err)
	}
	message := "boom"
	if err := store.UpdateDeployment(second.ID, "failed", &message); err != nil {
		t.Fatal(err)
	}
	project, err = store.GetProject("my-app")
	if err != nil {
		t.Fatal(err)
	}
	if project.Spec.Services["web"].Image != "nginx:1.27-alpine" {
		t.Fatalf("failed spec was published: %#v", project.Spec)
	}
	if project.CurrentDeploymentID == nil || *project.CurrentDeploymentID != first.ID {
		t.Fatalf("current deployment changed after failure: %v", project.CurrentDeploymentID)
	}

	rollback, err := store.CreateDeployment("my-app", secondSpec)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SucceedDeployment(rollback.ID); err != nil {
		t.Fatal(err)
	}
	project, err = store.GetProject("my-app")
	if err != nil {
		t.Fatal(err)
	}
	if project.Spec.Services["web"].Image != "nginx:1.28-alpine" {
		t.Fatalf("rollback spec was not published: %#v", project.Spec)
	}
	if project.CurrentDeploymentID == nil || *project.CurrentDeploymentID != rollback.ID {
		t.Fatalf("current deployment = %v", project.CurrentDeploymentID)
	}
}

func TestCreateDeploymentClearsStopped(t *testing.T) {
	store := openTest(t)
	spec := testSpec()
	first, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SucceedDeployment(first.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkProjectStopped("my-app"); err != nil {
		t.Fatal(err)
	}
	project, err := store.GetProject("my-app")
	if err != nil {
		t.Fatal(err)
	}
	if project.StoppedAt == nil {
		t.Fatal("project should be stopped")
	}

	rollback, err := store.CreateDeployment("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if rollback.Status != "pending" {
		t.Fatalf("status = %s", rollback.Status)
	}
	project, err = store.GetProject("my-app")
	if err != nil {
		t.Fatal(err)
	}
	if project.StoppedAt != nil {
		t.Fatal("rollback must clear stopped_at")
	}
}

func TestUnchangedDeployment(t *testing.T) {
	store := openTest(t)
	spec := testSpec()
	if current, err := store.UnchangedDeployment("my-app", SpecHash(spec)); err != nil || current != nil {
		t.Fatalf("unexpected current: %v, err = %v", current, err)
	}

	first, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SucceedDeployment(first.ID); err != nil {
		t.Fatal(err)
	}
	current, err := store.UnchangedDeployment("my-app", SpecHash(spec))
	if err != nil || current == nil || current.ID != first.ID {
		t.Fatalf("current = %v, err = %v", current, err)
	}

	second, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if current, err := store.UnchangedDeployment("my-app", SpecHash(spec)); err != nil || current != nil {
		t.Fatalf("pending deployment must block unchanged: %v, err = %v", current, err)
	}
	if err := store.SucceedDeployment(second.ID); err != nil {
		t.Fatal(err)
	}

	changed := testSpecWithImage("nginx:1.28-alpine")
	if current, err := store.UnchangedDeployment("my-app", SpecHash(changed)); err != nil || current != nil {
		t.Fatalf("changed spec must deploy: %v, err = %v", current, err)
	}

	failed, err := store.ApplyProject("my-app", changed)
	if err != nil {
		t.Fatal(err)
	}
	message := "boom"
	if err := store.UpdateDeployment(failed.ID, "failed", &message); err != nil {
		t.Fatal(err)
	}
	if current, err := store.UnchangedDeployment("my-app", SpecHash(spec)); err != nil || current != nil {
		t.Fatalf("failed deployment must block unchanged: %v, err = %v", current, err)
	}

	if err := store.MarkProjectStopped("my-app"); err != nil {
		t.Fatal(err)
	}
	if current, err := store.UnchangedDeployment("my-app", SpecHash(spec)); err != nil || current != nil {
		t.Fatalf("stopped project must deploy: %v, err = %v", current, err)
	}
}

func TestMigrationBackfillsCurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	desired := testSpecWithImage("nginx:failed")
	succeeded := testSpecWithImage("nginx:current")
	desiredJSON, _ := json.Marshal(desired)
	succeededJSON, _ := json.Marshal(succeeded)

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	statements := []string{
		`CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
		`CREATE TABLE projects (name TEXT PRIMARY KEY, spec_json TEXT NOT NULL, spec_hash TEXT NOT NULL, updated_at TEXT NOT NULL, stopped_at TEXT)`,
		`CREATE TABLE deployments (id TEXT PRIMARY KEY, project TEXT NOT NULL, spec_json TEXT NOT NULL, image_digests_json TEXT, status TEXT NOT NULL, created_at TEXT NOT NULL, finished_at TEXT, error TEXT)`,
	}
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(
		`INSERT INTO meta (key, value) VALUES ('schema_version', '2')`,
	); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if _, err := db.Exec(
		`INSERT INTO projects (name, spec_json, spec_hash, updated_at) VALUES ('my-app', ?, ?, '2026-01-01T00:00:00Z')`,
		string(desiredJSON), hashJSON(string(desiredJSON)),
	); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if _, err := db.Exec(
		`INSERT INTO deployments (id, project, spec_json, status, created_at) VALUES ('dep-1', 'my-app', ?, 'succeeded', '2026-01-01T00:00:00Z')`,
		string(succeededJSON),
	); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	project, err := store.GetProject("my-app")
	if err != nil || project == nil {
		t.Fatalf("project = %v, err = %v", project, err)
	}
	if project.CurrentDeploymentID == nil || *project.CurrentDeploymentID != "dep-1" {
		t.Fatalf("current deployment = %v", project.CurrentDeploymentID)
	}
	if project.Spec.Services["web"].Image != "nginx:current" {
		t.Fatalf("current spec = %#v", project.Spec)
	}
}

func TestApplyRejectsConcurrentDeployment(t *testing.T) {
	store := openTest(t)
	first, err := store.ApplyProject("my-app", testSpec())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyProject("my-app", testSpec()); !errors.Is(err, ErrDeploymentInProgress) {
		t.Fatalf("second apply error = %v", err)
	}
	if _, err := store.CreateDeployment("my-app", testSpec()); !errors.Is(err, ErrDeploymentInProgress) {
		t.Fatalf("concurrent rollback error = %v", err)
	}
	if err := store.UpdateDeployment(first.ID, "failed", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ApplyProject("my-app", testSpec()); err != nil {
		t.Fatalf("apply after failure: %v", err)
	}
}

func TestNewerSchemaRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec("UPDATE meta SET value = '99' WHERE key = 'schema_version'"); err != nil {
		t.Fatal(err)
	}
	store.Close()
	if _, err := Open(path); err == nil {
		t.Fatal("expected a newer schema error")
	}
}
