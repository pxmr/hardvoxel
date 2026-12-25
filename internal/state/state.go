package state

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/pxmr/hardvoxel/internal/auth"
	"github.com/pxmr/hardvoxel/internal/config"
	"github.com/pxmr/hardvoxel/internal/decision"
)

const schemaVersion = 5

const timestampFormat = "2006-01-02T15:04:05.000000000Z07:00"

const schema = `
CREATE TABLE IF NOT EXISTS meta (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS projects (
  name TEXT PRIMARY KEY,
  spec_json TEXT NOT NULL,
  spec_hash TEXT NOT NULL,
  updated_at TEXT NOT NULL,
  stopped_at TEXT,
  current_spec_json TEXT,
  current_deployment_id TEXT
);

CREATE TABLE IF NOT EXISTS deployments (
  id TEXT PRIMARY KEY,
  project TEXT NOT NULL,
  spec_json TEXT NOT NULL,
  image_digests_json TEXT,
  secret_versions_json TEXT,
  status TEXT NOT NULL,
  created_at TEXT NOT NULL,
  finished_at TEXT,
  error TEXT
);

CREATE INDEX IF NOT EXISTS deployments_project_created
  ON deployments(project, created_at DESC);

CREATE TABLE IF NOT EXISTS tokens (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  hash TEXT NOT NULL,
  scopes TEXT NOT NULL,
  created_at TEXT NOT NULL,
  last_used_at TEXT,
  expires_at TEXT,
  revoked_at TEXT
);

CREATE TABLE IF NOT EXISTS audit (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  created_at TEXT NOT NULL,
  actor TEXT,
  action TEXT NOT NULL,
  target TEXT,
  detail TEXT
);

CREATE INDEX IF NOT EXISTS audit_created
  ON audit(created_at DESC);

CREATE TABLE IF NOT EXISTS previews (
  name TEXT PRIMARY KEY,
  project TEXT NOT NULL,
  deployment_id TEXT NOT NULL,
  hosts_json TEXT NOT NULL,
  expires_at TEXT,
  created_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS previews_project
  ON previews(project);
`

// Project is the current successful spec for a project.
type Project struct {
	Project             string        `json:"project"`
	Spec                config.Config `json:"spec"`
	SpecHash            string        `json:"spec_hash"`
	UpdatedAt           string        `json:"updated_at"`
	StoppedAt           *string       `json:"stopped_at"`
	CurrentDeploymentID *string       `json:"current_deployment_id"`
}

// Deployment is an immutable snapshot of an apply or rollback.
type Deployment struct {
	ID             string            `json:"id"`
	Project        string            `json:"project"`
	Spec           config.Config     `json:"spec"`
	ImageDigests   map[string]string `json:"image_digests"`
	SecretVersions map[string]string `json:"secret_versions,omitempty"`
	Status         string            `json:"status"`
	CreatedAt      string            `json:"created_at"`
	FinishedAt     *string           `json:"finished_at"`
	Error          *string           `json:"error"`
}

// AuditEvent is one local audit record.
type AuditEvent struct {
	ID        int64   `json:"id"`
	CreatedAt string  `json:"created_at"`
	Actor     *string `json:"actor"`
	Action    string  `json:"action"`
	Target    *string `json:"target"`
	Detail    *string `json:"detail"`
}

// Store owns the SQLite database.
type Store struct {
	db *sql.DB
}

// Open creates or migrates the state database.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)

	store := &Store{db: db}
	if err := store.prepare(); err != nil {
		db.Close()
		return nil, err
	}
	return store, nil
}

func (s *Store) prepare() error {
	if _, err := s.db.Exec("PRAGMA journal_mode = WAL"); err != nil {
		return err
	}
	if _, err := s.db.Exec("PRAGMA busy_timeout = 5000"); err != nil {
		return err
	}
	if _, err := s.db.Exec(schema); err != nil {
		return err
	}
	return s.migrate()
}

func (s *Store) migrate() error {
	var raw string
	err := s.db.QueryRow("SELECT value FROM meta WHERE key = 'schema_version'").Scan(&raw)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	current := 0
	if err == nil {
		if _, scanErr := fmt.Sscanf(raw, "%d", &current); scanErr != nil {
			return fmt.Errorf("state database has an invalid schema version")
		}
	}
	if current > schemaVersion {
		return fmt.Errorf("state database schema %d is newer than this release (%d)", current, schemaVersion)
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if current < 2 {
		if !hasColumn(tx, "deployments", "image_digests_json") {
			if _, err := tx.Exec("ALTER TABLE deployments ADD COLUMN image_digests_json TEXT"); err != nil {
				return err
			}
		}
		if !hasColumn(tx, "projects", "stopped_at") {
			if _, err := tx.Exec("ALTER TABLE projects ADD COLUMN stopped_at TEXT"); err != nil {
				return err
			}
		}
	}
	if current < 3 {
		if !hasColumn(tx, "projects", "current_spec_json") {
			if _, err := tx.Exec("ALTER TABLE projects ADD COLUMN current_spec_json TEXT"); err != nil {
				return err
			}
		}
		if !hasColumn(tx, "projects", "current_deployment_id") {
			if _, err := tx.Exec("ALTER TABLE projects ADD COLUMN current_deployment_id TEXT"); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`
			UPDATE projects SET
			  current_spec_json = COALESCE(current_spec_json, (
			    SELECT spec_json FROM deployments
			    WHERE project = projects.name AND status = 'succeeded'
			    ORDER BY created_at DESC, rowid DESC LIMIT 1
			  )),
			  current_deployment_id = COALESCE(current_deployment_id, (
			    SELECT id FROM deployments
			    WHERE project = projects.name AND status = 'succeeded'
			    ORDER BY created_at DESC, rowid DESC LIMIT 1
			  ))`); err != nil {
			return err
		}
	}
	if current < 5 {
		if !hasColumn(tx, "deployments", "secret_versions_json") {
			if _, err := tx.Exec("ALTER TABLE deployments ADD COLUMN secret_versions_json TEXT"); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(
		`INSERT INTO meta (key, value) VALUES ('schema_version', ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		fmt.Sprint(schemaVersion),
	); err != nil {
		return err
	}
	return tx.Commit()
}

type queryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

func hasColumn(db queryer, table, column string) bool {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var defaultValue any
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defaultValue, &pk); err != nil {
			return false
		}
		if name == column {
			return true
		}
	}
	return false
}

func (s *Store) Close() error {
	return s.db.Close()
}

func now() string {
	return time.Now().UTC().Format(timestampFormat)
}

func hashSpec(spec config.Config) string {
	data, _ := json.Marshal(spec)
	return hashJSON(string(data))
}

func hashJSON(data string) string {
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}

// SpecHash returns the stable hash used for unchanged-deployment checks.
func SpecHash(spec config.Config) string {
	return hashSpec(spec)
}

var ErrDeploymentInProgress = errors.New("deployment already in progress")

func ensureNoActiveDeployment(tx *sql.Tx, project string) error {
	var count int
	if err := tx.QueryRow(
		`SELECT COUNT(*) FROM deployments
		 WHERE project = ? AND status IN ('pending', 'running')`, project,
	).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return ErrDeploymentInProgress
	}
	return nil
}

// ApplyProject records the desired spec and creates a deployment. The current
// spec is only published after the deployment succeeds.
func (s *Store) ApplyProject(project string, spec config.Config) (*Deployment, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	if err := ensureNoActiveDeployment(tx, project); err != nil {
		return nil, err
	}

	data, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	created := now()
	if _, err := tx.Exec(
		`INSERT INTO projects (name, spec_json, spec_hash, updated_at, stopped_at)
		 VALUES (?, ?, ?, ?, NULL)
		 ON CONFLICT(name) DO UPDATE SET
		   spec_json = excluded.spec_json,
		   spec_hash = excluded.spec_hash,
		   updated_at = excluded.updated_at`,
		project, string(data), hashSpec(spec), created,
	); err != nil {
		return nil, err
	}

	deployment := &Deployment{
		ID:           newUUID(),
		Project:      project,
		Spec:         spec,
		ImageDigests: map[string]string{},
		Status:       "pending",
		CreatedAt:    created,
	}
	if _, err := tx.Exec(
		`INSERT INTO deployments (id, project, spec_json, status, created_at)
		 VALUES (?, ?, ?, ?, ?)`,
		deployment.ID, project, string(data), deployment.Status, deployment.CreatedAt,
	); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return deployment, nil
}

func (s *Store) CreateDeployment(project string, spec config.Config) (*Deployment, error) {
	data, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	deployment := &Deployment{
		ID:           newUUID(),
		Project:      project,
		Spec:         spec,
		ImageDigests: map[string]string{},
		Status:       "pending",
		CreatedAt:    now(),
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := ensureNoActiveDeployment(tx, project); err != nil {
		return nil, err
	}
	if _, err := tx.Exec("UPDATE projects SET stopped_at = NULL WHERE name = ?", project); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(
		`INSERT INTO deployments (id, project, spec_json, status, created_at)
		 VALUES (?, ?, ?, ?, ?)`,
		deployment.ID, project, string(data), deployment.Status, deployment.CreatedAt,
	); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return deployment, nil
}

func (s *Store) GetProject(project string) (*Project, error) {
	row := s.db.QueryRow(
		`SELECT name, spec_json, updated_at, stopped_at, current_spec_json, current_deployment_id
		 FROM projects WHERE name = ?`, project,
	)
	record, err := scanProject(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return record, err
}

func scanProject(scanner interface{ Scan(...any) error }) (*Project, error) {
	var record Project
	var desiredJSON string
	var currentJSON, currentID sql.NullString
	if err := scanner.Scan(
		&record.Project, &desiredJSON, &record.UpdatedAt, &record.StoppedAt,
		&currentJSON, &currentID,
	); err != nil {
		return nil, err
	}
	specJSON := desiredJSON
	if currentJSON.Valid {
		specJSON = currentJSON.String
	}
	if err := json.Unmarshal([]byte(specJSON), &record.Spec); err != nil {
		return nil, err
	}
	record.SpecHash = hashJSON(specJSON)
	if currentID.Valid {
		record.CurrentDeploymentID = &currentID.String
	}
	return &record, nil
}

func (s *Store) ListProjects() ([]Project, error) {
	rows, err := s.db.Query(
		`SELECT name, spec_json, updated_at, stopped_at, current_spec_json, current_deployment_id
		 FROM projects ORDER BY name`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var projects []Project
	for rows.Next() {
		record, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		projects = append(projects, *record)
	}
	return projects, rows.Err()
}

func (s *Store) MarkProjectStopped(project string) error {
	_, err := s.db.Exec("UPDATE projects SET stopped_at = ? WHERE name = ?", now(), project)
	return err
}

// SucceedDeployment marks a deployment as succeeded and publishes its spec as
// the project's current spec in the same transaction.
func (s *Store) SucceedDeployment(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var project, specJSON string
	if err := tx.QueryRow(
		`SELECT project, spec_json FROM deployments WHERE id = ?`, id,
	).Scan(&project, &specJSON); err != nil {
		if err == sql.ErrNoRows {
			return fmt.Errorf("deployment %s not found", id)
		}
		return err
	}

	finished := now()
	if _, err := tx.Exec(
		`UPDATE deployments SET status = 'succeeded', error = NULL, finished_at = ? WHERE id = ?`,
		finished, id,
	); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`INSERT INTO projects (name, spec_json, spec_hash, updated_at, stopped_at, current_spec_json, current_deployment_id)
		 VALUES (?, ?, ?, ?, NULL, ?, ?)
		 ON CONFLICT(name) DO UPDATE SET
		   spec_json = excluded.spec_json,
		   spec_hash = excluded.spec_hash,
		   current_spec_json = excluded.current_spec_json,
		   current_deployment_id = excluded.current_deployment_id,
		   updated_at = excluded.updated_at,
		   stopped_at = NULL`,
		project, specJSON, hashJSON(specJSON), finished, specJSON, id,
	); err != nil {
		return err
	}
	return tx.Commit()
}

// UnchangedDeployment returns the current deployment when the project already
// runs the requested spec and no newer attempt is pending or failed.
func (s *Store) UnchangedDeployment(project, specHash string) (*Deployment, error) {
	var currentID, currentSpec, stoppedAt sql.NullString
	err := s.db.QueryRow(
		`SELECT current_deployment_id, current_spec_json, stopped_at
		 FROM projects WHERE name = ?`, project,
	).Scan(&currentID, &currentSpec, &stoppedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !currentID.Valid || !currentSpec.Valid || stoppedAt.Valid {
		return nil, nil
	}
	if hashJSON(currentSpec.String) != specHash {
		return nil, nil
	}
	latest, err := s.LatestDeployment(project)
	if err != nil {
		return nil, err
	}
	if latest == nil || latest.ID != currentID.String || latest.Status != "succeeded" {
		return nil, nil
	}
	return latest, nil
}

func scanDeployment(scanner interface{ Scan(...any) error }) (*Deployment, error) {
	var record Deployment
	var specJSON string
	var digestsJSON, secretVersionsJSON sql.NullString
	var finishedAt, deploymentErr sql.NullString
	if err := scanner.Scan(
		&record.ID, &record.Project, &specJSON, &digestsJSON, &secretVersionsJSON, &record.Status,
		&record.CreatedAt, &finishedAt, &deploymentErr,
	); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(specJSON), &record.Spec); err != nil {
		return nil, err
	}
	record.ImageDigests = map[string]string{}
	if digestsJSON.Valid {
		if err := json.Unmarshal([]byte(digestsJSON.String), &record.ImageDigests); err != nil {
			return nil, err
		}
	}
	record.SecretVersions = map[string]string{}
	if secretVersionsJSON.Valid {
		if err := json.Unmarshal([]byte(secretVersionsJSON.String), &record.SecretVersions); err != nil {
			return nil, err
		}
	}
	if finishedAt.Valid {
		record.FinishedAt = &finishedAt.String
	}
	if deploymentErr.Valid {
		record.Error = &deploymentErr.String
	}
	return &record, nil
}

func (s *Store) GetDeployment(id string) (*Deployment, error) {
	row := s.db.QueryRow(
		`SELECT id, project, spec_json, image_digests_json, secret_versions_json, status, created_at, finished_at, error
		 FROM deployments WHERE id = ?`, id,
	)
	record, err := scanDeployment(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return record, err
}

func (s *Store) LatestDeployment(project string) (*Deployment, error) {
	row := s.db.QueryRow(
		`SELECT id, project, spec_json, image_digests_json, secret_versions_json, status, created_at, finished_at, error
		 FROM deployments
		 WHERE project = ?
		 ORDER BY created_at DESC, rowid DESC LIMIT 1`, project,
	)
	record, err := scanDeployment(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return record, err
}

func (s *Store) LatestSucceededDeployment(project string) (*Deployment, error) {
	row := s.db.QueryRow(
		`SELECT id, project, spec_json, image_digests_json, secret_versions_json, status, created_at, finished_at, error
		 FROM deployments
		 WHERE project = ? AND status = 'succeeded'
		 ORDER BY created_at DESC, rowid DESC LIMIT 1`, project,
	)
	record, err := scanDeployment(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return record, err
}

func (s *Store) ListDeployments(project string) ([]Deployment, error) {
	rows, err := s.db.Query(
		`SELECT id, project, spec_json, image_digests_json, secret_versions_json, status, created_at, finished_at, error
		 FROM deployments WHERE project = ?
		 ORDER BY created_at DESC, rowid DESC`, project,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []Deployment
	for rows.Next() {
		record, err := scanDeployment(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, *record)
	}
	return result, rows.Err()
}

func (s *Store) UpdateDeployment(id, status string, deploymentErr *string) error {
	var finishedAt *string
	if status == "succeeded" || status == "failed" {
		value := now()
		finishedAt = &value
	}
	_, err := s.db.Exec(
		"UPDATE deployments SET status = ?, error = ?, finished_at = ? WHERE id = ?",
		status, deploymentErr, finishedAt, id,
	)
	return err
}

func (s *Store) SetDeploymentDigests(id string, digests map[string]string) error {
	data, err := json.Marshal(digests)
	if err != nil {
		return err
	}
	_, err = s.db.Exec("UPDATE deployments SET image_digests_json = ? WHERE id = ?", string(data), id)
	return err
}

// SetDeploymentSecretVersions records the secret versions a deployment used.
func (s *Store) SetDeploymentSecretVersions(id string, versions map[string]string) error {
	if versions == nil {
		versions = map[string]string{}
	}
	data, err := json.Marshal(versions)
	if err != nil {
		return err
	}
	_, err = s.db.Exec("UPDATE deployments SET secret_versions_json = ? WHERE id = ?", string(data), id)
	return err
}

func (s *Store) MarkInterruptedDeployments() error {
	_, err := s.db.Exec(
		`UPDATE deployments
		 SET status = 'failed', error = ?, finished_at = ?
		 WHERE status IN ('pending', 'running')`,
		"daemon restarted before the deployment finished", now(),
	)
	return err
}

func (s *Store) PruneDeployments(project string, keep, maxAgeDays int, at time.Time) (int, error) {
	rows, err := s.db.Query(
		`SELECT id, status, created_at FROM deployments
		 WHERE project = ? ORDER BY created_at DESC, rowid DESC`, project,
	)
	if err != nil {
		return 0, err
	}
	var deployments []decision.DeploymentAge
	for rows.Next() {
		var value decision.DeploymentAge
		if err := rows.Scan(&value.ID, &value.Status, &value.CreatedAt); err != nil {
			rows.Close()
			return 0, err
		}
		deployments = append(deployments, value)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}

	prunable := decision.SelectPrunable(deployments, keep, maxAgeDays, at)
	if len(prunable) == 0 {
		return 0, nil
	}

	var currentID sql.NullString
	if err := s.db.QueryRow(
		`SELECT current_deployment_id FROM projects WHERE name = ?`, project,
	).Scan(&currentID); err != nil && err != sql.ErrNoRows {
		return 0, err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	removed := 0
	for _, id := range prunable {
		if currentID.Valid && id == currentID.String {
			continue
		}
		result, err := tx.Exec("DELETE FROM deployments WHERE id = ?", id)
		if err != nil {
			return 0, err
		}
		count, _ := result.RowsAffected()
		removed += int(count)
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return removed, nil
}

func (s *Store) CreateToken(token *auth.Token) error {
	scopes, err := json.Marshal(token.Scopes)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO tokens (id, name, hash, scopes, created_at, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		token.ID, token.Name, token.Hash, string(scopes), token.CreatedAt, token.ExpiresAt,
	)
	return err
}

func (s *Store) FindToken(id string) (*auth.Token, error) {
	row := s.db.QueryRow("SELECT * FROM tokens WHERE id = ?", id)
	return scanToken(row)
}

func scanToken(scanner interface{ Scan(...any) error }) (*auth.Token, error) {
	var token auth.Token
	var scopesJSON string
	var lastUsed, expires, revoked sql.NullString
	if err := scanner.Scan(
		&token.ID, &token.Name, &token.Hash, &scopesJSON, &token.CreatedAt,
		&lastUsed, &expires, &revoked,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	if err := json.Unmarshal([]byte(scopesJSON), &token.Scopes); err != nil {
		return nil, err
	}
	token.LastUsedAt = nullable(lastUsed)
	token.ExpiresAt = nullable(expires)
	token.RevokedAt = nullable(revoked)
	return &token, nil
}

func (s *Store) TouchToken(id string) error {
	_, err := s.db.Exec("UPDATE tokens SET last_used_at = ? WHERE id = ?", now(), id)
	return err
}

func (s *Store) ListTokens() ([]auth.Token, error) {
	rows, err := s.db.Query(
		`SELECT id, name, hash, scopes, created_at, last_used_at, expires_at, revoked_at
		 FROM tokens ORDER BY created_at DESC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tokens []auth.Token
	for rows.Next() {
		token, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, *token)
	}
	return tokens, rows.Err()
}

func (s *Store) RevokeToken(id string) error {
	_, err := s.db.Exec(
		"UPDATE tokens SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL", now(), id,
	)
	return err
}

func (s *Store) RecordAudit(actor *string, action string, target, detail *string) error {
	_, err := s.db.Exec(
		`INSERT INTO audit (created_at, actor, action, target, detail)
		 VALUES (?, ?, ?, ?, ?)`, now(), actor, action, target, detail,
	)
	return err
}

func (s *Store) ListAudit(limit int) ([]AuditEvent, error) {
	if limit < 1 {
		limit = 100
	}
	if limit > 1000 {
		limit = 1000
	}
	rows, err := s.db.Query(
		`SELECT id, created_at, actor, action, target, detail
		 FROM audit ORDER BY id DESC LIMIT ?`, limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var events []AuditEvent
	for rows.Next() {
		var event AuditEvent
		if err := rows.Scan(
			&event.ID, &event.CreatedAt, &event.Actor, &event.Action, &event.Target, &event.Detail,
		); err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

func (s *Store) PruneAudit(keep, maxAgeDays int, at time.Time) error {
	cutoff := at.Add(-time.Duration(maxAgeDays) * 24 * time.Hour).UTC().Format(timestampFormat)
	if _, err := s.db.Exec("DELETE FROM audit WHERE created_at < ?", cutoff); err != nil {
		return err
	}
	var count int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM audit").Scan(&count); err != nil {
		return err
	}
	excess := count - keep
	if excess <= 0 {
		return nil
	}
	_, err := s.db.Exec(
		`DELETE FROM audit WHERE id IN (
		   SELECT id FROM audit ORDER BY id ASC LIMIT ?
		 )`, excess,
	)
	return err
}

// Backup writes a consistent copy of the database with VACUUM INTO.
func (s *Store) Backup(ctx context.Context, target string) error {
	escaped := strings.ReplaceAll(target, "'", "''")
	_, err := s.db.ExecContext(ctx, "VACUUM INTO '"+escaped+"'")
	return err
}

func nullable(value sql.NullString) *string {
	if value.Valid {
		return &value.String
	}
	return nil
}

func newUUID() string {
	return auth.NewUUID()
}
