package deployer

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/pxmr/hardvoxel/internal/config"
	"github.com/pxmr/hardvoxel/internal/ingress"
	"github.com/pxmr/hardvoxel/internal/runtime"
	"github.com/pxmr/hardvoxel/internal/secrets"
	"github.com/pxmr/hardvoxel/internal/state"
)

type fakeRuntime struct {
	containers map[string][]runtime.ContainerInfo
	events     []string
	failCreate bool
}

func (f *fakeRuntime) Pull(ctx context.Context, image string) error {
	f.events = append(f.events, "pull:"+image)
	return nil
}

func (f *fakeRuntime) EnsureNetwork(ctx context.Context, project string) error {
	f.events = append(f.events, "network:"+project)
	return nil
}

func (f *fakeRuntime) RemoveNetwork(ctx context.Context, project string) error {
	f.events = append(f.events, "remove-network:"+project)
	return nil
}

func (f *fakeRuntime) RemoveVolume(ctx context.Context, name string) error { return nil }

func (f *fakeRuntime) Create(ctx context.Context, container runtime.Container) (string, error) {
	if f.failCreate {
		return "", errors.New("create failed")
	}
	id := "id-" + container.Name
	f.events = append(f.events, "create:"+container.Image)
	return id, nil
}

func (f *fakeRuntime) Start(ctx context.Context, id string) error {
	f.events = append(f.events, "start:"+id)
	return nil
}

func (f *fakeRuntime) Stop(ctx context.Context, id string, timeout int) error {
	f.events = append(f.events, "stop:"+id)
	return nil
}

func (f *fakeRuntime) Remove(ctx context.Context, id string) error {
	f.events = append(f.events, "remove:"+id)
	return nil
}

func (f *fakeRuntime) Inspect(ctx context.Context, id string) (*runtime.ContainerInfo, error) {
	running := true
	return &runtime.ContainerInfo{
		ID:    id,
		State: &runtime.ContainerState{Running: &running},
		NetworkSettings: &runtime.NetworkSettings{
			Networks: map[string]runtime.Network{"hv-my-app": {IPAddress: "10.0.0.2"}},
			Ports:    map[string][]runtime.PortBinding{"80/tcp": {{HostPort: "18080"}}},
		},
	}, nil
}

func (f *fakeRuntime) ListContainers(ctx context.Context, project string) ([]runtime.ContainerInfo, error) {
	return append([]runtime.ContainerInfo{}, f.containers[project]...), nil
}

func (f *fakeRuntime) ImageDigest(ctx context.Context, image string) (string, error) {
	return "sha256:" + image, nil
}

func (f *fakeRuntime) Logs(ctx context.Context, id string, follow bool, tail int) (*exec.Cmd, error) {
	return exec.Command("true"), nil
}

type fakeIngress struct {
	routes      []ingress.Route
	onSetRoutes func() error
}

func (f *fakeIngress) SetRoutes(ctx context.Context, routes []ingress.Route) error {
	if f.onSetRoutes != nil {
		if err := f.onSetRoutes(); err != nil {
			return err
		}
	}
	f.routes = append([]ingress.Route{}, routes...)
	return nil
}

func specFor(project, domain string) config.Config {
	host := domain
	port := 80
	return config.Config{
		Version: 1,
		Project: project,
		Services: map[string]config.Service{
			"web": {
				Image: "nginx:1.27-alpine", Domain: &host, Port: &port,
				Restart: "unless-stopped", Strategy: "rolling",
			},
		},
	}
}

func newTestDeployer(t *testing.T, runtimeClient runtime.Interface, routeIngress Ingress, health HealthCheck) (*Deployer, *state.Store) {
	t.Helper()
	client, store, _, _ := newTestDeployerWithRoots(t, runtimeClient, routeIngress, health)
	return client, store
}

func newTestDeployerWithRoots(t *testing.T, runtimeClient runtime.Interface, routeIngress Ingress, health HealthCheck) (*Deployer, *state.Store, string, string) {
	t.Helper()
	store, err := state.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	secretRoot := filepath.Join(t.TempDir(), "secrets")
	runRoot := filepath.Join(t.TempDir(), "run")
	client, err := New(Options{
		State: store, Runtime: runtimeClient, Ingress: routeIngress, HealthCheck: health,
		SecretRoot: secretRoot, SecretRunRoot: runRoot,
	})
	if err != nil {
		t.Fatal(err)
	}
	return client, store, secretRoot, runRoot
}

func TestDeployRoutesAndRemovesOld(t *testing.T) {
	old := runtime.ContainerInfo{
		ID: "old-id", Name: "/hv-my-app-web-old", Created: "2026-01-01T00:00:00Z",
		State:  &runtime.ContainerState{Running: boolPtr(true)},
		Config: &runtime.ContainerConfig{Labels: map[string]string{"hardvoxel.service": "web"}},
	}
	runtimeClient := &fakeRuntime{containers: map[string][]runtime.ContainerInfo{"my-app": {old}}}
	routeIngress := &fakeIngress{}
	deployer, store := newTestDeployer(t, runtimeClient, routeIngress, func(context.Context, runtime.Interface, string, config.Service, string) error { return nil })

	deployment, err := store.ApplyProject("my-app", specFor("my-app", "app.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	spec := specFor("my-app", "app.example.com")
	if err := deployer.Deploy(context.Background(), "my-app", spec, deployment.ID, nil); err != nil {
		t.Fatal(err)
	}
	updated, _ := store.GetDeployment(deployment.ID)
	if updated.Status != "succeeded" {
		t.Fatalf("status = %s", updated.Status)
	}
	project, _ := store.GetProject("my-app")
	if project == nil || project.CurrentDeploymentID == nil || *project.CurrentDeploymentID != deployment.ID {
		t.Fatalf("current project = %#v", project)
	}
	if project.Spec.Services["web"].Domain == nil || *project.Spec.Services["web"].Domain != "app.example.com" {
		t.Fatalf("current spec = %#v", project.Spec)
	}
	if !reflect.DeepEqual(routeIngress.routes, []ingress.Route{{Host: "app.example.com", Upstream: "127.0.0.1:18080"}}) {
		t.Fatalf("routes = %#v", routeIngress.routes)
	}
	if !containsEvent(runtimeClient.events, "stop:old-id") || !containsEvent(runtimeClient.events, "remove:old-id") {
		t.Fatalf("events = %#v", runtimeClient.events)
	}
}

func TestDeployCommitFailureKeepsOldContainer(t *testing.T) {
	runtimeClient := &fakeRuntime{containers: map[string][]runtime.ContainerInfo{}}
	routeIngress := &fakeIngress{}
	deployer, store := newTestDeployer(t, runtimeClient, routeIngress, func(context.Context, runtime.Interface, string, config.Service, string) error { return nil })
	spec := specFor("my-app", "app.example.com")

	first, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := deployer.Deploy(context.Background(), "my-app", spec, first.ID, nil); err != nil {
		t.Fatal(err)
	}

	old := runtime.ContainerInfo{
		ID: "old-id", Name: "/hv-my-app-web-" + first.ID, Created: "2026-01-01T00:00:00Z",
		State: &runtime.ContainerState{Running: boolPtr(true)},
		Config: &runtime.ContainerConfig{Labels: map[string]string{
			"hardvoxel.service":    "web",
			"hardvoxel.deployment": first.ID,
		}},
	}
	runtimeClient.containers["my-app"] = []runtime.ContainerInfo{old}
	runtimeClient.events = nil
	routeIngress.onSetRoutes = func() error {
		// Force SucceedDeployment to fail after the route switch.
		return store.Close()
	}

	second, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := deployer.Deploy(context.Background(), "my-app", spec, second.ID, nil); err == nil {
		t.Fatal("expected deploy to fail when the state store is closed")
	}
	if containsEvent(runtimeClient.events, "stop:old-id") || containsEvent(runtimeClient.events, "remove:old-id") {
		t.Fatalf("old container was retired before the deployment committed: %#v", runtimeClient.events)
	}
	if !containsEvent(runtimeClient.events, "remove:id-"+runtime.ContainerName("my-app", "web", second.ID)) {
		t.Fatalf("new container was not cleaned up: %#v", runtimeClient.events)
	}
}

func TestDeployReapplyAfterStateLossRemovesOrphanContainer(t *testing.T) {
	orphan := runtime.ContainerInfo{
		ID: "orphan-id", Name: "/hv-my-app-web-orphan", Created: "2026-01-01T00:00:00Z",
		State: &runtime.ContainerState{Running: boolPtr(true)},
		Config: &runtime.ContainerConfig{Labels: map[string]string{
			"hardvoxel.project":    "my-app",
			"hardvoxel.service":    "web",
			"hardvoxel.deployment": "missing-deployment",
		}},
	}
	runtimeClient := &fakeRuntime{containers: map[string][]runtime.ContainerInfo{"my-app": {orphan}}}
	routeIngress := &fakeIngress{routes: []ingress.Route{
		{Host: "stale.example.com", Upstream: "127.0.0.1:19999"},
	}}
	deployer, store := newTestDeployer(t, runtimeClient, routeIngress,
		func(context.Context, runtime.Interface, string, config.Service, string) error { return nil })
	spec := specFor("my-app", "app.example.com")
	deployment, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := deployer.Deploy(context.Background(), "my-app", spec, deployment.ID, nil); err != nil {
		t.Fatal(err)
	}
	if !containsEvent(runtimeClient.events, "stop:orphan-id") || !containsEvent(runtimeClient.events, "remove:orphan-id") {
		t.Fatalf("orphan container was not retired: %#v", runtimeClient.events)
	}
	want := []ingress.Route{{Host: "app.example.com", Upstream: "127.0.0.1:18080"}}
	if !reflect.DeepEqual(routeIngress.routes, want) {
		t.Fatalf("routes = %#v, want %#v", routeIngress.routes, want)
	}
}

func TestReconcileRestoresDriftedRoutes(t *testing.T) {
	runtimeClient := &fakeRuntime{containers: map[string][]runtime.ContainerInfo{}}
	routeIngress := &fakeIngress{routes: []ingress.Route{
		{Host: "stale.example.com", Upstream: "127.0.0.1:19999"},
	}}
	deployer, store := newTestDeployer(t, runtimeClient, routeIngress,
		func(context.Context, runtime.Interface, string, config.Service, string) error { return nil })
	deployment, err := store.ApplyProject("my-app", specFor("my-app", "app.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SucceedDeployment(deployment.ID); err != nil {
		t.Fatal(err)
	}
	runtimeClient.containers["my-app"] = []runtime.ContainerInfo{{
		ID: "container-id", Name: "/hv-my-app-web-" + deployment.ID, Created: "2026-01-01T00:00:00Z",
		State: &runtime.ContainerState{Running: boolPtr(true)},
		Config: &runtime.ContainerConfig{Labels: map[string]string{
			"hardvoxel.service":    "web",
			"hardvoxel.deployment": deployment.ID,
		}},
		NetworkSettings: &runtime.NetworkSettings{
			Ports: map[string][]runtime.PortBinding{"80/tcp": {{HostPort: "18080"}}},
		},
	}}
	if err := deployer.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []ingress.Route{{Host: "app.example.com", Upstream: "127.0.0.1:18080"}}
	if !reflect.DeepEqual(routeIngress.routes, want) {
		t.Fatalf("routes = %#v, want %#v", routeIngress.routes, want)
	}
}

func TestDeployRouteFailureRestoresOld(t *testing.T) {
	runtimeClient := &fakeRuntime{containers: map[string][]runtime.ContainerInfo{}}
	routeIngress := &fakeIngress{}
	deployer, store := newTestDeployer(t, runtimeClient, routeIngress, func(context.Context, runtime.Interface, string, config.Service, string) error { return nil })
	spec := specFor("my-app", "app.example.com")

	first, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SucceedDeployment(first.ID); err != nil {
		t.Fatal(err)
	}
	old := runtime.ContainerInfo{
		ID: "old-id", Name: "/hv-my-app-web-" + first.ID, Created: "2026-01-01T00:00:00Z",
		State: &runtime.ContainerState{Running: boolPtr(true)},
		Config: &runtime.ContainerConfig{Labels: map[string]string{
			"hardvoxel.service":    "web",
			"hardvoxel.deployment": first.ID,
		}},
		NetworkSettings: &runtime.NetworkSettings{
			Ports: map[string][]runtime.PortBinding{"80/tcp": {{HostPort: "18080"}}},
		},
	}
	runtimeClient.containers["my-app"] = []runtime.ContainerInfo{old}
	runtimeClient.events = nil
	routeCalls := 0
	routeIngress.onSetRoutes = func() error {
		routeCalls++
		if routeCalls == 1 {
			return errors.New("caddy unavailable")
		}
		return nil
	}

	second, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := deployer.Deploy(context.Background(), "my-app", spec, second.ID, nil); err == nil {
		t.Fatal("expected deploy to fail when route update fails")
	}
	updated, err := store.GetDeployment(second.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Status != "failed" {
		t.Fatalf("status = %s", updated.Status)
	}
	if containsEvent(runtimeClient.events, "stop:old-id") || containsEvent(runtimeClient.events, "remove:old-id") {
		t.Fatalf("old container was changed after a failed route update: %#v", runtimeClient.events)
	}
	if !containsEvent(runtimeClient.events, "remove:id-"+runtime.ContainerName("my-app", "web", second.ID)) {
		t.Fatalf("new container was not cleaned up: %#v", runtimeClient.events)
	}
	want := []ingress.Route{{Host: "app.example.com", Upstream: "127.0.0.1:18080"}}
	if !reflect.DeepEqual(routeIngress.routes, want) {
		t.Fatalf("routes = %#v, want %#v", routeIngress.routes, want)
	}
}

func TestStartupRecoveryRestoresServingRoutes(t *testing.T) {
	running := true
	stopped := false
	old := runtime.ContainerInfo{
		ID: "old-id", Name: "/hv-my-app-web-old", Created: "2026-01-01T00:00:00Z",
		State: &runtime.ContainerState{Running: &stopped},
		Config: &runtime.ContainerConfig{Labels: map[string]string{
			"hardvoxel.service": "web",
		}},
		NetworkSettings: &runtime.NetworkSettings{
			Ports: map[string][]runtime.PortBinding{"80/tcp": {{HostPort: "18080"}}},
		},
	}
	bad := runtime.ContainerInfo{
		ID: "bad-id", Name: "/hv-my-app-web-bad", Created: "2026-01-02T00:00:00Z",
		State: &runtime.ContainerState{Running: &running},
		Config: &runtime.ContainerConfig{Labels: map[string]string{
			"hardvoxel.service": "web",
		}},
	}
	runtimeClient := &fakeRuntime{containers: map[string][]runtime.ContainerInfo{"my-app": {old, bad}}}
	routeIngress := &fakeIngress{routes: []ingress.Route{{Host: "stale.example.com", Upstream: "127.0.0.1:19999"}}}
	deployer, store := newTestDeployer(t, runtimeClient, routeIngress,
		func(context.Context, runtime.Interface, string, config.Service, string) error { return nil })
	spec := specFor("my-app", "app.example.com")
	first, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SucceedDeployment(first.ID); err != nil {
		t.Fatal(err)
	}
	old.Config.Labels["hardvoxel.deployment"] = first.ID
	second, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	bad.Config.Labels["hardvoxel.deployment"] = second.ID

	if err := store.MarkInterruptedDeployments(); err != nil {
		t.Fatal(err)
	}
	if err := deployer.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !containsEvent(runtimeClient.events, "stop:bad-id") || !containsEvent(runtimeClient.events, "remove:bad-id") {
		t.Fatalf("interrupted deployment container was not removed: %#v", runtimeClient.events)
	}
	if !containsEvent(runtimeClient.events, "start:old-id") {
		t.Fatalf("last successful container was not restarted: %#v", runtimeClient.events)
	}
	runtimeClient.containers["my-app"][0].State = &runtime.ContainerState{Running: boolPtr(true)}
	if err := deployer.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []ingress.Route{{Host: "app.example.com", Upstream: "127.0.0.1:18080"}}
	if !reflect.DeepEqual(routeIngress.routes, want) {
		t.Fatalf("routes = %#v, want %#v", routeIngress.routes, want)
	}
}

func TestDeployUsesPinnedImage(t *testing.T) {
	runtimeClient := &fakeRuntime{containers: map[string][]runtime.ContainerInfo{}}
	deployer, store := newTestDeployer(t, runtimeClient, nil, func(context.Context, runtime.Interface, string, config.Service, string) error { return nil })
	deployment, _ := store.ApplyProject("my-app", specFor("my-app", "app.example.com"))
	if err := deployer.Deploy(context.Background(), "my-app", specFor("my-app", "app.example.com"), deployment.ID,
		map[string]string{"web": "nginx@sha256:abc"}); err != nil {
		t.Fatal(err)
	}
	if !containsEvent(runtimeClient.events, "pull:nginx@sha256:abc") || !containsEvent(runtimeClient.events, "create:nginx@sha256:abc") {
		t.Fatalf("events = %#v", runtimeClient.events)
	}
}

func TestDeployFailureCleansNewContainer(t *testing.T) {
	old := runtime.ContainerInfo{
		ID: "old-id", Name: "/hv-my-app-web-old", Created: "2026-01-01T00:00:00Z",
		State: &runtime.ContainerState{Running: boolPtr(true)},
		Config: &runtime.ContainerConfig{Labels: map[string]string{
			"hardvoxel.service":    "web",
			"hardvoxel.deployment": "old-deployment",
		}},
	}
	runtimeClient := &fakeRuntime{containers: map[string][]runtime.ContainerInfo{"my-app": {old}}}
	deployer, store := newTestDeployer(t, runtimeClient, nil, func(context.Context, runtime.Interface, string, config.Service, string) error {
		return errors.New("unhealthy")
	})
	deployment, _ := store.ApplyProject("my-app", specFor("my-app", "app.example.com"))
	err := deployer.Deploy(context.Background(), "my-app", specFor("my-app", "app.example.com"), deployment.ID, nil)
	if err == nil {
		t.Fatal("expected a failure")
	}
	updated, _ := store.GetDeployment(deployment.ID)
	if updated.Status != "failed" {
		t.Fatalf("status = %s", updated.Status)
	}
	if containsEvent(runtimeClient.events, "stop:old-id") || containsEvent(runtimeClient.events, "remove:old-id") {
		t.Fatalf("old container must not be changed: %#v", runtimeClient.events)
	}
	if !containsEvent(runtimeClient.events, "remove:id-"+runtime.ContainerName("my-app", "web", deployment.ID)) {
		t.Fatalf("new container was not cleaned up: %#v", runtimeClient.events)
	}
}

func TestRecoverRestartsLastSuccessful(t *testing.T) {
	running := true
	stopped := false
	succeeded := runtime.ContainerInfo{
		ID: "old-id", Name: "/hv-my-app-web-old", State: &runtime.ContainerState{Running: &stopped},
		Config: &runtime.ContainerConfig{Labels: map[string]string{"hardvoxel.deployment": "dep-ok"}},
	}
	failed := runtime.ContainerInfo{
		ID: "bad-id", Name: "/hv-my-app-web-bad", State: &runtime.ContainerState{Running: &running},
		Config: &runtime.ContainerConfig{Labels: map[string]string{"hardvoxel.deployment": "dep-bad"}},
	}
	runtimeClient := &fakeRuntime{containers: map[string][]runtime.ContainerInfo{"my-app": {succeeded, failed}}}
	deployer, store := newTestDeployer(t, runtimeClient, nil, func(context.Context, runtime.Interface, string, config.Service, string) error { return nil })

	first, _ := store.ApplyProject("my-app", specFor("my-app", "app.example.com"))
	_ = store.SetDeploymentDigests(first.ID, map[string]string{})
	// Give the succeeded container the first deployment's ID by re-inserting it.
	_ = store.UpdateDeployment(first.ID, "succeeded", nil)
	succeeded.Config.Labels["hardvoxel.deployment"] = first.ID
	runtimeClient.containers["my-app"] = []runtime.ContainerInfo{succeeded, failed}

	second, _ := store.CreateDeployment("my-app", specFor("my-app", "app.example.com"))
	_ = store.UpdateDeployment(second.ID, "failed", nil)
	failed.Config.Labels["hardvoxel.deployment"] = second.ID
	runtimeClient.containers["my-app"] = []runtime.ContainerInfo{succeeded, failed}

	if err := deployer.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !containsEvent(runtimeClient.events, "remove:bad-id") || !containsEvent(runtimeClient.events, "start:old-id") {
		t.Fatalf("events = %#v", runtimeClient.events)
	}
}

func containsEvent(events []string, target string) bool {
	for _, event := range events {
		if event == target {
			return true
		}
	}
	return false
}

func boolPtr(value bool) *bool { return &value }

func writeTestSecret(t *testing.T, secretRoot string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(secretRoot, "my-app"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretRoot, "my-app", "db_password"), []byte("s3cret"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func withSecret(spec config.Config) config.Config {
	service := spec.Services["web"]
	service.Secrets = []string{"db_password"}
	service.EnvFromSecret = map[string]string{"DB_PASSWORD": "db_password"}
	spec.Services["web"] = service
	return spec
}

func TestSecretCopiesRemovedOnFailedDeploy(t *testing.T) {
	runtimeClient := &fakeRuntime{containers: map[string][]runtime.ContainerInfo{}}
	deployer, store, secretRoot, runRoot := newTestDeployerWithRoots(t, runtimeClient, nil,
		func(context.Context, runtime.Interface, string, config.Service, string) error {
			return errors.New("unhealthy")
		})
	writeTestSecret(t, secretRoot)
	spec := withSecret(specFor("my-app", "app.example.com"))
	deployment, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := deployer.Deploy(context.Background(), "my-app", spec, deployment.ID, nil); err == nil {
		t.Fatal("expected deploy failure")
	}
	copyDir := filepath.Join(runRoot, runtime.ContainerName("my-app", "web", deployment.ID))
	if _, err := os.Stat(copyDir); !os.IsNotExist(err) {
		t.Fatalf("secret copy directory still exists: err = %v", err)
	}
}

func TestDownRemovesSecretCopies(t *testing.T) {
	runtimeClient := &fakeRuntime{containers: map[string][]runtime.ContainerInfo{}}
	deployer, store, secretRoot, runRoot := newTestDeployerWithRoots(t, runtimeClient, nil,
		func(context.Context, runtime.Interface, string, config.Service, string) error { return nil })
	writeTestSecret(t, secretRoot)
	spec := withSecret(specFor("my-app", "app.example.com"))
	deployment, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := deployer.Deploy(context.Background(), "my-app", spec, deployment.ID, nil); err != nil {
		t.Fatal(err)
	}
	name := runtime.ContainerName("my-app", "web", deployment.ID)
	copyDir := filepath.Join(runRoot, name)
	if _, err := os.Stat(copyDir); err != nil {
		t.Fatalf("expected secret copy directory: %v", err)
	}
	runtimeClient.containers["my-app"] = []runtime.ContainerInfo{{
		ID: "container-id", Name: "/" + name, Created: "2026-01-01T00:00:00Z",
		State: &runtime.ContainerState{Running: boolPtr(true)},
		Config: &runtime.ContainerConfig{Labels: map[string]string{
			"hardvoxel.service":    "web",
			"hardvoxel.deployment": deployment.ID,
		}},
	}}
	if err := deployer.Down(context.Background(), "my-app"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(copyDir); !os.IsNotExist(err) {
		t.Fatalf("secret copy directory still exists after down: err = %v", err)
	}
}

func TestRecoverRemovesSecretCopiesFromFailedContainers(t *testing.T) {
	runtimeClient := &fakeRuntime{containers: map[string][]runtime.ContainerInfo{}}
	deployer, store, secretRoot, runRoot := newTestDeployerWithRoots(t, runtimeClient, nil,
		func(context.Context, runtime.Interface, string, config.Service, string) error { return nil })
	writeTestSecret(t, secretRoot)
	spec := withSecret(specFor("my-app", "app.example.com"))
	deployment, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	message := "boom"
	if err := store.UpdateDeployment(deployment.ID, "failed", &message); err != nil {
		t.Fatal(err)
	}
	name := runtime.ContainerName("my-app", "web", deployment.ID)
	if _, err := deployer.prepareSecretMounts("my-app", spec.Services["web"], name, nil); err != nil {
		t.Fatal(err)
	}
	copyDir := filepath.Join(runRoot, name)
	runtimeClient.containers["my-app"] = []runtime.ContainerInfo{{
		ID: "bad-id", Name: "/" + name, Created: "2026-01-01T00:00:00Z",
		State: &runtime.ContainerState{Running: boolPtr(true)},
		Config: &runtime.ContainerConfig{Labels: map[string]string{
			"hardvoxel.deployment": deployment.ID,
		}},
	}}
	if err := deployer.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !containsEvent(runtimeClient.events, "remove:bad-id") {
		t.Fatalf("failed container was not removed: %#v", runtimeClient.events)
	}
	if _, err := os.Stat(copyDir); !os.IsNotExist(err) {
		t.Fatalf("secret copy directory still exists after recovery: err = %v", err)
	}
}

func TestDeployPinsSecretVersions(t *testing.T) {
	runtimeClient := &fakeRuntime{containers: map[string][]runtime.ContainerInfo{}}
	deployer, store, secretRoot, runRoot := newTestDeployerWithRoots(t, runtimeClient, nil,
		func(context.Context, runtime.Interface, string, config.Service, string) error { return nil })
	secretStore := secrets.NewStore(secretRoot)
	if _, err := secretStore.Set("my-app", "db_password", "old"); err != nil {
		t.Fatal(err)
	}
	spec := withSecret(specFor("my-app", "app.example.com"))

	first, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := deployer.Deploy(context.Background(), "my-app", spec, first.ID, nil); err != nil {
		t.Fatal(err)
	}
	firstRecord, _ := store.GetDeployment(first.ID)
	firstVersion := firstRecord.SecretVersions["db_password"]
	if firstVersion == "" {
		t.Fatal("first deployment did not record secret version")
	}
	firstCopy := filepath.Join(runRoot, runtime.ContainerName("my-app", "web", first.ID), "db_password")
	if data, err := os.ReadFile(firstCopy); err != nil || string(data) != "old" {
		t.Fatalf("first copy = %q, err = %v", data, err)
	}

	if _, err := secretStore.Set("my-app", "db_password", "new"); err != nil {
		t.Fatal(err)
	}
	second, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := deployer.Deploy(context.Background(), "my-app", spec, second.ID, nil); err != nil {
		t.Fatal(err)
	}
	secondRecord, _ := store.GetDeployment(second.ID)
	secondVersion := secondRecord.SecretVersions["db_password"]
	if secondVersion == "" || secondVersion == firstVersion {
		t.Fatalf("second version = %q", secondVersion)
	}

	third, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := deployer.DeployWithSecretVersions(context.Background(), "my-app", spec, third.ID, nil,
		map[string]string{"db_password": firstVersion}); err != nil {
		t.Fatal(err)
	}
	thirdRecord, _ := store.GetDeployment(third.ID)
	if thirdRecord.SecretVersions["db_password"] != firstVersion {
		t.Fatalf("third versions = %#v", thirdRecord.SecretVersions)
	}
	thirdCopy := filepath.Join(runRoot, runtime.ContainerName("my-app", "web", third.ID), "db_password")
	if data, err := os.ReadFile(thirdCopy); err != nil || string(data) != "old" {
		t.Fatalf("pinned copy = %q, err = %v", data, err)
	}
	if current, err := secretStore.Read("my-app", "db_password"); err != nil || current != "new" {
		t.Fatalf("current secret = %q, err = %v", current, err)
	}
}

func TestSecretCopyPermissions(t *testing.T) {
	root := t.TempDir()
	secretRoot := filepath.Join(root, "secrets")
	runRoot := filepath.Join(root, "run")
	if err := os.MkdirAll(filepath.Join(secretRoot, "my-app"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretRoot, "my-app", "db_password"), []byte("s3cret"), 0o600); err != nil {
		t.Fatal(err)
	}
	service := config.Service{Secrets: []string{"db_password"}}
	deployer := &Deployer{secretRoot: secretRoot, secretRunRoot: runRoot}
	mounts, err := deployer.prepareSecretMounts("my-app", service, "container", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(mounts) != 1 {
		t.Fatalf("mounts = %#v", mounts)
	}
	info, err := os.Stat(mounts[0].Source)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o400 {
		t.Fatalf("mode = %o", info.Mode().Perm())
	}
}
