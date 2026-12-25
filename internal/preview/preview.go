// Package preview manages temporary preview deployments derived from succeeded
// project snapshots.
package preview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/pxmr/hardvoxel/internal/auth"
	"github.com/pxmr/hardvoxel/internal/config"
	"github.com/pxmr/hardvoxel/internal/deployer"
	"github.com/pxmr/hardvoxel/internal/secrets"
	"github.com/pxmr/hardvoxel/internal/state"
)

// Error carries an HTTP status for preview operations.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

// Manager creates and removes preview deployments.
type Manager struct {
	State    *state.Store
	Deployer *deployer.Deployer
	Secrets  *secrets.Store
	Now      func() time.Time
}

// NewManager creates a preview manager.
func NewManager(store *state.Store, deployerClient *deployer.Deployer, secretStore *secrets.Store) *Manager {
	return &Manager{State: store, Deployer: deployerClient, Secrets: secretStore, Now: time.Now}
}

// Result describes a created preview.
type Result struct {
	Preview    state.Preview
	Spec       config.Config
	Deployment *state.Deployment
	Images     map[string]string
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

// Create derives a preview project from a succeeded deployment snapshot and
// records a pending deployment for it.
func (m *Manager) Create(project, deploymentID string, ttl time.Duration) (*Result, error) {
	if ttl <= 0 {
		return nil, &Error{Status: 400, Message: "preview ttl must be positive"}
	}
	target, err := m.State.GetDeployment(deploymentID)
	if err != nil {
		return nil, err
	}
	if target == nil || target.Project != project {
		return nil, &Error{Status: 404, Message: "deployment not found"}
	}
	if target.Status != "succeeded" {
		return nil, &Error{Status: 400, Message: "only succeeded deployments can be previewed"}
	}

	token := strings.SplitN(auth.NewUUID(), "-", 2)[0]
	suffix := "-preview-" + token
	base := project
	maxBase := 63 - len(suffix)
	if len(base) > maxBase {
		base = strings.TrimRight(base[:maxBase], "-")
	}
	name := base + suffix
	if existing, err := m.State.GetProject(name); err != nil {
		return nil, err
	} else if existing != nil {
		return nil, &Error{Status: 409, Message: "preview name collision; retry"}
	}

	data, err := json.Marshal(target.Spec)
	if err != nil {
		return nil, err
	}
	var spec config.Config
	if err := json.Unmarshal(data, &spec); err != nil {
		return nil, err
	}
	spec.Project = name
	hosts := []string{}
	for serviceName, service := range spec.Services {
		if service.Domain == nil {
			continue
		}
		host := "preview-" + token + "." + *service.Domain
		service.Domain = &host
		spec.Services[serviceName] = service
		hosts = append(hosts, host)
	}
	if len(hosts) == 0 {
		return nil, &Error{Status: 400, Message: "deployment has no routed services to preview"}
	}
	sort.Strings(hosts)

	copiedSecrets := []string{}
	removeSecrets := func() {
		for _, secret := range copiedSecrets {
			_ = m.Secrets.Remove(name, secret)
		}
	}
	secretNames := map[string]bool{}
	for _, service := range spec.Services {
		for _, secret := range service.Secrets {
			secretNames[secret] = true
		}
		for _, secret := range service.EnvFromSecret {
			secretNames[secret] = true
		}
	}
	for secret := range secretNames {
		value, err := m.Secrets.Read(project, secret)
		if err != nil {
			removeSecrets()
			return nil, err
		}
		if _, err := m.Secrets.Set(name, secret, value); err != nil {
			removeSecrets()
			return nil, err
		}
		copiedSecrets = append(copiedSecrets, secret)
	}

	deployment, err := m.State.ApplyProject(name, spec)
	if err != nil {
		removeSecrets()
		return nil, err
	}
	created := m.now().UTC()
	expires := created.Add(ttl).Format(time.RFC3339Nano)
	record := state.Preview{
		Name: name, Project: project, DeploymentID: deploymentID,
		Hosts: hosts, ExpiresAt: &expires, CreatedAt: created.Format(time.RFC3339Nano),
	}
	if err := m.State.CreatePreview(record); err != nil {
		_ = m.State.DeleteProject(name)
		removeSecrets()
		return nil, err
	}
	return &Result{Preview: record, Spec: spec, Deployment: deployment, Images: target.ImageDigests}, nil
}

// Delete removes a preview's containers, routes, project state, and secrets.
func (m *Manager) Delete(ctx context.Context, name string) error {
	record, err := m.State.GetPreview(name)
	if err != nil {
		return err
	}
	if record == nil {
		return &Error{Status: 404, Message: "preview not found"}
	}
	if m.Deployer != nil {
		if err := m.Deployer.Down(ctx, name); err != nil {
			return err
		}
	}
	if err := m.State.DeletePreview(name); err != nil {
		return err
	}
	if err := m.State.DeleteProject(name); err != nil {
		return err
	}
	if m.Secrets != nil {
		if infos, err := m.Secrets.List(name); err == nil {
			for _, info := range infos {
				_ = m.Secrets.Remove(name, info.Name)
			}
		}
	}
	return nil
}

// CleanupExpired removes previews whose expiry has passed.
func (m *Manager) CleanupExpired(ctx context.Context) error {
	previews, err := m.State.ListAllPreviews()
	if err != nil {
		return err
	}
	now := m.now()
	var errs []error
	for _, record := range previews {
		if !record.PreviewExpired(now) {
			continue
		}
		if err := m.Delete(ctx, record.Name); err != nil {
			errs = append(errs, fmt.Errorf("preview %s: %w", record.Name, err))
		}
	}
	return errors.Join(errs...)
}
