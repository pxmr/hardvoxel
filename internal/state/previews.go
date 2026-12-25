package state

import (
	"database/sql"
	"encoding/json"
	"time"
)

// Preview describes a temporary preview deployment derived from a project snapshot.
type Preview struct {
	Name         string   `json:"name"`
	Project      string   `json:"project"`
	DeploymentID string   `json:"deployment_id"`
	Hosts        []string `json:"hosts"`
	ExpiresAt    *string  `json:"expires_at"`
	CreatedAt    string   `json:"created_at"`
}

// CreatePreview records a preview deployment.
func (s *Store) CreatePreview(preview Preview) error {
	hosts, err := json.Marshal(preview.Hosts)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(
		`INSERT INTO previews (name, project, deployment_id, hosts_json, expires_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?)`,
		preview.Name, preview.Project, preview.DeploymentID, string(hosts), preview.ExpiresAt, preview.CreatedAt,
	)
	return err
}

func scanPreview(scanner interface{ Scan(...any) error }) (*Preview, error) {
	var preview Preview
	var hostsJSON string
	var expires sql.NullString
	if err := scanner.Scan(
		&preview.Name, &preview.Project, &preview.DeploymentID, &hostsJSON, &expires, &preview.CreatedAt,
	); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, err
	}
	if err := json.Unmarshal([]byte(hostsJSON), &preview.Hosts); err != nil {
		return nil, err
	}
	if expires.Valid {
		preview.ExpiresAt = &expires.String
	}
	return &preview, nil
}

// GetPreview returns one preview by name.
func (s *Store) GetPreview(name string) (*Preview, error) {
	row := s.db.QueryRow(
		`SELECT name, project, deployment_id, hosts_json, expires_at, created_at
		 FROM previews WHERE name = ?`, name,
	)
	return scanPreview(row)
}

// ListPreviews returns previews for a source project, oldest first.
func (s *Store) ListPreviews(project string) ([]Preview, error) {
	rows, err := s.db.Query(
		`SELECT name, project, deployment_id, hosts_json, expires_at, created_at
		 FROM previews WHERE project = ? ORDER BY created_at ASC, name ASC`, project,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	previews := []Preview{}
	for rows.Next() {
		preview, err := scanPreview(rows)
		if err != nil {
			return nil, err
		}
		previews = append(previews, *preview)
	}
	return previews, rows.Err()
}

// ListAllPreviews returns all preview records.
func (s *Store) ListAllPreviews() ([]Preview, error) {
	rows, err := s.db.Query(
		`SELECT name, project, deployment_id, hosts_json, expires_at, created_at
		 FROM previews ORDER BY created_at ASC, name ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	previews := []Preview{}
	for rows.Next() {
		preview, err := scanPreview(rows)
		if err != nil {
			return nil, err
		}
		previews = append(previews, *preview)
	}
	return previews, rows.Err()
}

// DeletePreview removes a preview record.
func (s *Store) DeletePreview(name string) error {
	_, err := s.db.Exec("DELETE FROM previews WHERE name = ?", name)
	return err
}

// DeleteProject removes a project and its deployment history.
func (s *Store) DeleteProject(project string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("DELETE FROM deployments WHERE project = ?", project); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM previews WHERE name = ?", project); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM projects WHERE name = ?", project); err != nil {
		return err
	}
	return tx.Commit()
}

// PreviewExpired reports whether a preview is expired at the given time.
func (p Preview) PreviewExpired(at time.Time) bool {
	if p.ExpiresAt == nil {
		return false
	}
	expiry, err := time.Parse(time.RFC3339Nano, *p.ExpiresAt)
	return err == nil && !expiry.After(at)
}
