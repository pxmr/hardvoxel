package deployer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pxmr/hardvoxel/internal/config"
	"github.com/pxmr/hardvoxel/internal/decision"
	"github.com/pxmr/hardvoxel/internal/ingress"
	"github.com/pxmr/hardvoxel/internal/runtime"
	"github.com/pxmr/hardvoxel/internal/secrets"
	"github.com/pxmr/hardvoxel/internal/state"
)

// Error is a deploy failure.
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

// Ingress is the Caddy client boundary.
type Ingress interface {
	SetRoutes(ctx context.Context, routes []ingress.Route) error
}

// HealthCheck probes a new container.
type HealthCheck func(ctx context.Context, client runtime.Interface, id string, service config.Service, network string) error

// Options configures the deployer.
type Options struct {
	State         *state.Store
	Runtime       runtime.Interface
	Ingress       Ingress
	SecretRoot    string
	SecretRunRoot string
	HealthCheck   HealthCheck
	RetentionKeep int
	RetentionDays int
	Logger        *slog.Logger
}

// Deployer owns deploy, rollback, stop, down, and recovery.
type Deployer struct {
	state         *state.Store
	runtime       runtime.Interface
	ingress       Ingress
	secretRoot    string
	secretRunRoot string
	secrets       *secrets.Store
	health        HealthCheck
	keep          int
	maxAgeDays    int
	logger        *slog.Logger

	projectMu   sync.Mutex
	projectLock map[string]*sync.Mutex

	routeMu sync.Mutex
	active  int64
}

// New creates a deployer.
func New(options Options) (*Deployer, error) {
	if options.State == nil || options.Runtime == nil {
		return nil, errors.New("state and runtime are required")
	}
	if options.SecretRoot == "" {
		options.SecretRoot = "/var/lib/hardvoxel/secrets"
	}
	if options.SecretRunRoot == "" {
		options.SecretRunRoot = "/var/lib/hardvoxel/run/secrets"
	}
	if options.HealthCheck == nil {
		options.HealthCheck = WaitForHealth
	}
	if options.RetentionKeep <= 0 {
		options.RetentionKeep = 10
	}
	if options.RetentionDays <= 0 {
		options.RetentionDays = 30
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	return &Deployer{
		state:         options.State,
		runtime:       options.Runtime,
		ingress:       options.Ingress,
		secretRoot:    options.SecretRoot,
		secretRunRoot: options.SecretRunRoot,
		secrets:       secrets.NewStore(options.SecretRoot),
		health:        options.HealthCheck,
		keep:          options.RetentionKeep,
		maxAgeDays:    options.RetentionDays,
		logger:        options.Logger,
		projectLock:   map[string]*sync.Mutex{},
	}, nil
}

func (d *Deployer) lock(project string) *sync.Mutex {
	d.projectMu.Lock()
	defer d.projectMu.Unlock()
	if lock, ok := d.projectLock[project]; ok {
		return lock
	}
	lock := &sync.Mutex{}
	d.projectLock[project] = lock
	return lock
}

func (d *Deployer) begin() {
	d.projectMu.Lock()
	d.active++
	d.projectMu.Unlock()
}

func (d *Deployer) end() {
	d.projectMu.Lock()
	if d.active > 0 {
		d.active--
	}
	d.projectMu.Unlock()
}

func (d *Deployer) busy() bool {
	d.projectMu.Lock()
	defer d.projectMu.Unlock()
	return d.active > 0
}

// Deploy applies a spec and records the deployment result using current secret versions.
func (d *Deployer) Deploy(ctx context.Context, project string, spec config.Config, deploymentID string, images map[string]string) error {
	return d.DeployWithSecretVersions(ctx, project, spec, deploymentID, images, nil)
}

// DeployWithSecretVersions applies a spec and optionally pins secret versions
// from a previous deployment snapshot.
func (d *Deployer) DeployWithSecretVersions(ctx context.Context, project string, spec config.Config, deploymentID string, images map[string]string, secretVersions map[string]string) error {
	lock := d.lock(project)
	lock.Lock()
	defer lock.Unlock()
	d.begin()
	defer d.end()

	if err := d.state.UpdateDeployment(deploymentID, "running", nil); err != nil {
		return err
	}

	prepared := []preparedContainer{}
	digests := map[string]string{}
	stopped := []runtime.ContainerInfo{}
	var existing []runtime.ContainerInfo
	var currentName string

	fail := func(deployErr error) error {
		for _, item := range prepared {
			_ = d.runtime.Remove(ctx, item.id)
			d.cleanupSecretCopies(item.name)
		}
		if currentName != "" {
			d.cleanupSecretCopies(currentName)
		}
		for _, old := range stopped {
			_ = d.runtime.Start(ctx, old.ID)
		}
		if d.ingress != nil {
			if err := d.reconcileRoutes(ctx); err != nil {
				d.logger.Warn("could not restore routes after a failed deploy", "error", err)
			}
		}
		message := deployErr.Error()
		_ = d.state.UpdateDeployment(deploymentID, "failed", &message)
		d.prune(project)
		return deployErr
	}

	secretValues, usedVersions, err := d.resolveSecrets(project, spec, secretVersions)
	if err != nil {
		return fail(err)
	}
	if err := d.state.SetDeploymentSecretVersions(deploymentID, usedVersions); err != nil {
		return fail(err)
	}

	if err := d.runtime.EnsureNetwork(ctx, project); err != nil {
		return fail(err)
	}
	existing, err = d.runtime.ListContainers(ctx, project)
	if err != nil {
		return fail(err)
	}

	serviceNames := make([]string, 0, len(spec.Services))
	for name := range spec.Services {
		serviceNames = append(serviceNames, name)
	}
	sort.Strings(serviceNames)

	for _, serviceName := range serviceNames {
		service := spec.Services[serviceName]
		image := service.Image
		if pinned, ok := images[serviceName]; ok && strings.Contains(pinned, "@") {
			image = pinned
		}

		if err := d.runtime.Pull(ctx, image); err != nil {
			return fail(err)
		}
		if digest, err := d.runtime.ImageDigest(ctx, image); err == nil && digest != "" {
			digests[serviceName] = digest
		}

		strategy := service.Strategy
		if strategy == "" {
			if len(service.Volumes) > 0 {
				strategy = "recreate"
			} else {
				strategy = "rolling"
			}
		}
		for _, old := range existing {
			if !old.Running() || label(old.Config, "hardvoxel.service") != serviceName {
				continue
			}
			if strategy != "recreate" {
				continue
			}
			if err := d.runtime.Stop(ctx, old.ID, 10); err != nil {
				return fail(err)
			}
			stopped = append(stopped, old)
		}

		name := runtime.ContainerName(project, serviceName, deploymentID)
		currentName = name
		mounts, err := d.prepareSecretMounts(project, service, name, secretValues)
		if err != nil {
			return fail(err)
		}
		secretEnv, err := d.readEnvSecrets(project, service, secretValues)
		if err != nil {
			return fail(err)
		}
		env := decision.MergeEnv(service, secretEnv)

		containerService := service
		containerService.Image = image
		container := decision.BuildContainer(project, serviceName, deploymentID, containerService, env, mounts)

		id, err := d.runtime.Create(ctx, container)
		if err != nil {
			return fail(err)
		}
		prepared = append(prepared, preparedContainer{id: id, name: name, service: serviceName})
		currentName = ""
		if err := d.runtime.Start(ctx, id); err != nil {
			return fail(err)
		}
		if err := d.health(ctx, d.runtime, id, service, runtime.NetworkName(project)); err != nil {
			return fail(err)
		}
	}

	if err := d.state.SetDeploymentDigests(deploymentID, digests); err != nil {
		return fail(err)
	}

	overrides := map[string]ingress.Route{}
	if d.ingress != nil {
		for _, item := range prepared {
			service := spec.Services[item.service]
			if service.Domain == nil || service.Port == nil {
				continue
			}
			info, err := d.runtime.Inspect(ctx, item.id)
			if err != nil {
				return fail(err)
			}
			hostPort := decision.PublishedPort(info, *service.Port)
			if hostPort == "" {
				return fail(fmt.Errorf("no loopback port found for %s", item.name))
			}
			overrides[project+"/"+item.service] = ingress.Route{
				Host:     *service.Domain,
				Upstream: "127.0.0.1:" + hostPort,
			}
		}
	}
	if err := d.activateDeployment(ctx, project, spec, overrides, deploymentID); err != nil {
		return fail(err)
	}

	for _, old := range existing {
		if containsPrepared(prepared, old.ID) {
			continue
		}
		if old.Running() && !containsStopped(stopped, old.ID) {
			if err := d.runtime.Stop(ctx, old.ID, 10); err != nil {
				d.logger.Warn("could not stop old container; leaving it running",
					"id", old.ID, "error", err)
				continue
			}
		}
		if err := d.runtime.Remove(ctx, old.ID); err != nil {
			d.logger.Warn("could not remove old container", "id", old.ID, "error", err)
			continue
		}
		d.cleanupSecretCopies(strings.TrimPrefix(old.Name, "/"))
	}

	d.prune(project)
	return nil
}

type preparedContainer struct {
	id      string
	name    string
	service string
}

func containsPrepared(prepared []preparedContainer, id string) bool {
	for _, item := range prepared {
		if item.id == id {
			return true
		}
	}
	return false
}

func containsStopped(stopped []runtime.ContainerInfo, id string) bool {
	for _, container := range stopped {
		if container.ID == id {
			return true
		}
	}
	return false
}

func (d *Deployer) prune(project string) {
	if _, err := d.state.PruneDeployments(project, d.keep, d.maxAgeDays, time.Now()); err != nil {
		d.logger.Warn("could not prune deployments", "project", project, "error", err)
	}
}

func (d *Deployer) prepareSecretMounts(project string, service config.Service, containerName string, secretValues map[string]string) ([]runtime.Mount, error) {
	mounts := make([]runtime.Mount, 0, len(service.Secrets))
	for _, secret := range service.Secrets {
		var value string
		if secretValues != nil {
			loaded, ok := secretValues[secret]
			if !ok {
				return nil, fmt.Errorf("secret %q was not found for project %q", secret, project)
			}
			value = loaded
		} else {
			source := filepath.Join(d.secretRoot, project, secret)
			info, err := os.Stat(source)
			if err != nil {
				if os.IsNotExist(err) {
					return nil, fmt.Errorf("secret %q was not found for project %q", secret, project)
				}
				return nil, err
			}
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("secret %q is not a file", secret)
			}
			data, err := os.ReadFile(source)
			if err != nil {
				return nil, err
			}
			value = string(data)
		}

		directory := filepath.Join(d.secretRunRoot, containerName)
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return nil, err
		}
		target := filepath.Join(directory, secret)
		if err := os.WriteFile(target, []byte(value), 0o400); err != nil {
			return nil, err
		}
		if err := os.Chmod(target, 0o400); err != nil {
			return nil, err
		}
		if os.Geteuid() == 0 {
			if err := os.Chown(target, service.UID, service.GID); err != nil {
				return nil, err
			}
		}
		mounts = append(mounts, runtime.Mount{Source: target, Target: "/run/secrets/" + secret})
	}
	return mounts, nil
}

func (d *Deployer) readEnvSecrets(project string, service config.Service, secretValues map[string]string) (map[string]string, error) {
	env := map[string]string{}
	for key, secret := range service.EnvFromSecret {
		if secretValues != nil {
			value, ok := secretValues[secret]
			if !ok {
				return nil, fmt.Errorf("secret %q was not found for project %q", secret, project)
			}
			env[key] = value
			continue
		}
		path := filepath.Join(d.secretRoot, project, secret)
		data, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, fmt.Errorf("secret %q was not found for project %q", secret, project)
			}
			return nil, err
		}
		env[key] = string(data)
	}
	return env, nil
}

func (d *Deployer) resolveSecrets(project string, spec config.Config, requested map[string]string) (map[string]string, map[string]string, error) {
	names := map[string]bool{}
	for _, service := range spec.Services {
		for _, secret := range service.Secrets {
			names[secret] = true
		}
		for _, secret := range service.EnvFromSecret {
			names[secret] = true
		}
	}
	values := map[string]string{}
	versions := map[string]string{}
	if len(names) == 0 {
		return values, versions, nil
	}
	if d.secrets == nil {
		return nil, nil, errors.New("secret store is not configured")
	}
	for name := range names {
		version := ""
		if requested != nil {
			version = requested[name]
		}
		if version == "" {
			ensured, err := d.secrets.Version(project, name)
			if err != nil {
				return nil, nil, err
			}
			version = ensured
		}
		value, err := d.secrets.ReadVersion(project, name, version)
		if err != nil {
			return nil, nil, err
		}
		values[name] = value
		versions[name] = version
	}
	return values, versions, nil
}

func (d *Deployer) cleanupSecretCopies(name string) {
	if name == "" {
		return
	}
	_ = os.RemoveAll(filepath.Join(d.secretRunRoot, name))
}

func label(cfg *runtime.ContainerConfig, key string) string {
	if cfg == nil || cfg.Labels == nil {
		return ""
	}
	return cfg.Labels[key]
}

func containerIP(info *runtime.ContainerInfo, network string) string {
	if info == nil || info.NetworkSettings == nil {
		return ""
	}
	if entry, ok := info.NetworkSettings.Networks[network]; ok {
		return entry.IPAddress
	}
	for _, entry := range info.NetworkSettings.Networks {
		return entry.IPAddress
	}
	return ""
}

// WaitForHealth waits for a container to become healthy.
func WaitForHealth(ctx context.Context, client runtime.Interface, id string, service config.Service, network string) error {
	info, err := client.Inspect(ctx, id)
	if err != nil {
		return err
	}

	if service.Healthcheck != nil {
		health := service.Healthcheck
		port := 80
		if health.Port != nil {
			port = *health.Port
		} else if service.Port != nil {
			port = *service.Port
		}
		timeout := time.Duration(health.Timeout) * time.Second
		interval := time.Duration(health.Interval) * time.Second
		deadline := time.Now().Add(time.Duration(health.StartPeriod+health.Interval*(health.Retries+1)) * time.Second)
		var lastErr error

		for time.Now().Before(deadline) {
			current, err := client.Inspect(ctx, id)
			if err != nil {
				return err
			}
			if current.State != nil && current.State.Running != nil && !*current.State.Running {
				return &Error{Message: "container exited before becoming healthy"}
			}
			if current.State != nil && current.State.Status == "exited" {
				return &Error{Message: "container exited before becoming healthy"}
			}

			ip := containerIP(current, network)
			hostPort := decision.PublishedPort(current, port)
			if ip != "" || hostPort != "" {
				target := ""
				if hostPort != "" {
					target = "127.0.0.1:" + hostPort
				} else {
					target = net.JoinHostPort(ip, strconv.Itoa(port))
				}
				host := ""
				if service.Domain != nil {
					host = *service.Domain
				}
				status, err := probeHealth(ctx, "http://"+target+health.Path, host, timeout)
				if err == nil && status >= 200 && status < 400 {
					return nil
				}
				if err != nil {
					lastErr = err
				} else {
					lastErr = fmt.Errorf("health check returned %d", status)
				}
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(interval):
			}
		}
		if lastErr != nil {
			return &Error{Message: fmt.Sprintf("health check timed out for %s: %s", health.Path, lastErr)}
		}
		return &Error{Message: "health check timed out for " + health.Path}
	}

	if info.State != nil && info.State.Health != nil && info.State.Health.Status != "" {
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			current, err := client.Inspect(ctx, id)
			if err != nil {
				return err
			}
			status := ""
			if current.State != nil && current.State.Health != nil {
				status = current.State.Health.Status
			}
			if status == "healthy" {
				return nil
			}
			if status == "unhealthy" {
				return &Error{Message: "container health check reported unhealthy"}
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Second):
			}
		}
		return &Error{Message: "container health check timed out"}
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Second):
	}
	current, err := client.Inspect(ctx, id)
	if err != nil {
		return err
	}
	if current.State == nil || current.State.Running == nil || !*current.State.Running {
		return &Error{Message: "container is not running"}
	}
	return nil
}

func probeHealth(ctx context.Context, url, host string, timeout time.Duration) (int, error) {
	probeCtx := ctx
	cancel := func() {}
	if timeout > 0 {
		probeCtx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()

	request, err := http.NewRequestWithContext(probeCtx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	if host != "" {
		request.Host = host
	}
	client := &http.Client{Transport: &http.Transport{Proxy: nil}}
	response, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	return response.StatusCode, nil
}

func (d *Deployer) withRouteLock(fn func() error) error {
	d.routeMu.Lock()
	defer d.routeMu.Unlock()
	return fn()
}

// activateDeployment switches the route and commits the deployment while
// holding the route lock. Other projects rebuild the complete route set from
// state; without holding the lock across the commit, another project could
// snapshot routes while this deployment is still running and remove its route.
func (d *Deployer) activateDeployment(ctx context.Context, project string, spec config.Config, overrides map[string]ingress.Route, deploymentID string) error {
	if d.ingress == nil {
		return d.state.SucceedDeployment(deploymentID)
	}
	return d.withRouteLock(func() error {
		routes, err := d.collectRoutes(ctx, map[string]config.Config{project: spec}, overrides)
		if err != nil {
			return err
		}
		if err := d.ingress.SetRoutes(ctx, routes); err != nil {
			return err
		}
		return d.state.SucceedDeployment(deploymentID)
	})
}

func (d *Deployer) collectRoutes(ctx context.Context, projectSpecs map[string]config.Config, overrides map[string]ingress.Route) ([]ingress.Route, error) {
	projects, err := d.state.ListProjects()
	if err != nil {
		return nil, err
	}

	views := make([]decision.Project, 0, len(projects))
	containersByProject := map[string][]runtime.ContainerInfo{}
	deploymentStatus := map[string]string{}

	for _, record := range projects {
		spec, ok := projectSpecs[record.Project]
		if !ok {
			latest, err := d.state.LatestSucceededDeployment(record.Project)
			if err != nil {
				return nil, err
			}
			if latest == nil {
				continue
			}
			spec = latest.Spec
		}

		containers, err := d.runtime.ListContainers(ctx, record.Project)
		if err != nil {
			return nil, err
		}
		containersByProject[record.Project] = containers
		for _, container := range containers {
			if container.Config == nil {
				continue
			}
			deploymentID := container.Config.Labels["hardvoxel.deployment"]
			if deploymentID == "" {
				continue
			}
			if _, seen := deploymentStatus[deploymentID]; seen {
				continue
			}
			deployment, err := d.state.GetDeployment(deploymentID)
			if err != nil {
				return nil, err
			}
			if deployment != nil {
				deploymentStatus[deploymentID] = deployment.Status
			}
		}

		views = append(views, decision.Project{
			Name:    record.Project,
			Spec:    spec,
			Stopped: record.StoppedAt != nil,
		})
	}

	return decision.ComputeRoutes(views, containersByProject, deploymentStatus, overrides)
}

func (d *Deployer) reconcileRoutes(ctx context.Context) error {
	if d.ingress == nil {
		return nil
	}
	return d.withRouteLock(func() error {
		return d.reconcileRoutesLocked(ctx)
	})
}

func (d *Deployer) reconcileRoutesLocked(ctx context.Context) error {
	if d.ingress == nil {
		return nil
	}
	routes, err := d.collectRoutes(ctx, nil, nil)
	if err != nil {
		return err
	}
	return d.ingress.SetRoutes(ctx, routes)
}

// Reconcile reapplies the current route set when no deployment is active.
func (d *Deployer) Reconcile(ctx context.Context) error {
	if d.busy() {
		return nil
	}
	return d.reconcileRoutes(ctx)
}

// Recover cleans failed containers and restarts the last successful deployment.
func (d *Deployer) Recover(ctx context.Context) error {
	projects, err := d.state.ListProjects()
	if err != nil {
		return err
	}
	for _, record := range projects {
		containers, err := d.runtime.ListContainers(ctx, record.Project)
		if err != nil {
			d.logger.Warn("could not inspect containers", "project", record.Project, "error", err)
			continue
		}

		for _, container := range containers {
			deploymentID := label(container.Config, "hardvoxel.deployment")
			if deploymentID == "" {
				continue
			}
			deployment, err := d.state.GetDeployment(deploymentID)
			if err != nil || deployment == nil || deployment.Status != "failed" {
				continue
			}
			if container.Running() {
				_ = d.runtime.Stop(ctx, container.ID, 10)
			}
			if err := d.runtime.Remove(ctx, container.ID); err != nil {
				d.logger.Warn("could not remove failed container", "id", container.ID, "error", err)
				continue
			}
			d.cleanupSecretCopies(strings.TrimPrefix(container.Name, "/"))
			d.logger.Warn("removed container from a failed deployment", "container", container.Name)
		}

		if record.StoppedAt != nil {
			continue
		}
		latest, err := d.state.LatestSucceededDeployment(record.Project)
		if err != nil || latest == nil {
			continue
		}
		for _, container := range containers {
			if label(container.Config, "hardvoxel.deployment") != latest.ID || container.Running() {
				continue
			}
			if err := d.runtime.Start(ctx, container.ID); err != nil {
				d.logger.Warn("could not restart container", "id", container.ID, "error", err)
			}
		}
	}
	return nil
}

// Stop stops a project's containers.
func (d *Deployer) Stop(ctx context.Context, project string) error {
	lock := d.lock(project)
	lock.Lock()
	defer lock.Unlock()
	d.begin()
	defer d.end()

	return d.withRouteLock(func() error {
		containers, err := d.runtime.ListContainers(ctx, project)
		if err != nil {
			return err
		}
		for _, container := range containers {
			if !container.Running() {
				continue
			}
			if err := d.runtime.Stop(ctx, container.ID, 10); err != nil {
				return err
			}
		}
		if err := d.state.MarkProjectStopped(project); err != nil {
			return err
		}
		if err := d.reconcileRoutesLocked(ctx); err != nil {
			d.logger.Warn("could not reconcile routes after stop", "error", err)
		}
		return nil
	})
}

// Down removes a project's containers and network.
func (d *Deployer) Down(ctx context.Context, project string) error {
	lock := d.lock(project)
	lock.Lock()
	defer lock.Unlock()
	d.begin()
	defer d.end()

	return d.withRouteLock(func() error {
		containers, err := d.runtime.ListContainers(ctx, project)
		if err != nil {
			return err
		}
		for _, container := range containers {
			if container.Running() {
				if err := d.runtime.Stop(ctx, container.ID, 10); err != nil {
					d.logger.Warn("could not stop container", "id", container.ID, "error", err)
				}
			}
			if err := d.runtime.Remove(ctx, container.ID); err != nil {
				d.logger.Warn("could not remove container", "id", container.ID, "error", err)
				continue
			}
			d.cleanupSecretCopies(strings.TrimPrefix(container.Name, "/"))
		}
		if err := d.runtime.RemoveNetwork(ctx, project); err != nil {
			return err
		}
		if err := d.state.MarkProjectStopped(project); err != nil {
			return err
		}
		if err := d.reconcileRoutesLocked(ctx); err != nil {
			d.logger.Warn("could not reconcile routes after down", "error", err)
		}
		return nil
	})
}

// Drain waits for active deployments to finish.
func (d *Deployer) Drain(ctx context.Context, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !d.busy() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
	return !d.busy()
}
