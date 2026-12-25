package daemon

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pxmr/hardvoxel/internal/config"
	"github.com/pxmr/hardvoxel/internal/deployer"
	"github.com/pxmr/hardvoxel/internal/ingress"
	"github.com/pxmr/hardvoxel/internal/runtime"
	"github.com/pxmr/hardvoxel/internal/state"
)

type stubRuntime struct {
	containers []runtime.ContainerInfo
}

func (s *stubRuntime) Pull(context.Context, string) error          { return nil }
func (s *stubRuntime) EnsureNetwork(context.Context, string) error { return nil }
func (s *stubRuntime) RemoveNetwork(context.Context, string) error { return nil }
func (s *stubRuntime) RemoveVolume(context.Context, string) error  { return nil }
func (s *stubRuntime) Create(context.Context, runtime.Container) (string, error) {
	return "container-id", nil
}
func (s *stubRuntime) Start(context.Context, string) error     { return nil }
func (s *stubRuntime) Stop(context.Context, string, int) error { return nil }
func (s *stubRuntime) Remove(context.Context, string) error    { return nil }
func (s *stubRuntime) Inspect(context.Context, string) (*runtime.ContainerInfo, error) {
	running := true
	return &runtime.ContainerInfo{ID: "container-id", State: &runtime.ContainerState{Running: &running}}, nil
}
func (s *stubRuntime) ListContainers(context.Context, string) ([]runtime.ContainerInfo, error) {
	return append([]runtime.ContainerInfo{}, s.containers...), nil
}
func (s *stubRuntime) ImageDigest(context.Context, string) (string, error) { return "sha256:test", nil }
func (s *stubRuntime) Logs(context.Context, string, bool, int) (*runtime.LogStream, error) {
	return &runtime.LogStream{}, nil
}

type flakyIngress struct {
	mu        sync.Mutex
	failCalls int
	calls     int
	routes    []ingress.Route
	updated   chan struct{}
}

func (f *flakyIngress) SetRoutes(_ context.Context, routes []ingress.Route) error {
	f.mu.Lock()
	f.calls++
	if f.calls <= f.failCalls {
		f.mu.Unlock()
		return errors.New("caddy unavailable")
	}
	f.routes = append([]ingress.Route{}, routes...)
	f.mu.Unlock()
	select {
	case f.updated <- struct{}{}:
	default:
	}
	return nil
}

func (f *flakyIngress) snapshot() (int, []ingress.Route) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, append([]ingress.Route{}, f.routes...)
}

func newReconcileTestDaemon(t *testing.T, failCalls int) (*Daemon, *flakyIngress) {
	t.Helper()
	dir := t.TempDir()
	store, err := state.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	host := "app.example.com"
	port := 80
	spec := config.Config{
		Version: 1, Project: "my-app",
		Services: map[string]config.Service{
			"web": {Image: "nginx", Domain: &host, Port: &port, Restart: "unless-stopped", Strategy: "rolling"},
		},
	}
	deployment, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SucceedDeployment(deployment.ID); err != nil {
		t.Fatal(err)
	}

	running := true
	runtimeClient := &stubRuntime{containers: []runtime.ContainerInfo{{
		ID: "container-id", Name: "/hv-my-app-web-" + deployment.ID, Created: "2026-01-01T00:00:00Z",
		State: &runtime.ContainerState{Running: &running},
		Config: &runtime.ContainerConfig{Labels: map[string]string{
			"hardvoxel.service":    "web",
			"hardvoxel.deployment": deployment.ID,
		}},
		NetworkSettings: &runtime.NetworkSettings{
			Ports: map[string][]runtime.PortBinding{"80/tcp": {{HostPort: "18080"}}},
		},
	}}}
	routeIngress := &flakyIngress{
		failCalls: failCalls,
		routes:    []ingress.Route{{Host: "stale.example.com", Upstream: "127.0.0.1:19999"}},
		updated:   make(chan struct{}, 1),
	}
	deployerClient, err := deployer.New(deployer.Options{
		State: store, Runtime: runtimeClient, Ingress: routeIngress,
		SecretRoot: filepath.Join(dir, "secrets"), SecretRunRoot: filepath.Join(dir, "run"),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return &Daemon{
		State: store, Deployer: deployerClient,
		interval: 10 * time.Millisecond,
		logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		stop:     make(chan struct{}),
	}, routeIngress
}

func TestNewUsesEngineEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_ping" {
			t.Fatalf("path = %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, "OK")
	}))
	defer server.Close()
	dir := t.TempDir()
	d, err := New(Options{
		StatePath:         filepath.Join(dir, "state.db"),
		APIHost:           "127.0.0.1",
		APIPort:           18788,
		AdminSocket:       filepath.Join(dir, "admin.sock"),
		SecretRoot:        filepath.Join(dir, "secrets"),
		SecretRunRoot:     filepath.Join(dir, "run"),
		EngineURL:         server.URL,
		ReconcileInterval: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close(context.Background())
	if _, ok := d.Runtime.(*runtime.Engine); !ok {
		t.Fatalf("runtime = %T, want *runtime.Engine", d.Runtime)
	}
}

func TestNewRejectsUnavailableEngine(t *testing.T) {
	dir := t.TempDir()
	_, err := New(Options{
		StatePath:     filepath.Join(dir, "state.db"),
		AdminSocket:   filepath.Join(dir, "admin.sock"),
		SecretRoot:    filepath.Join(dir, "secrets"),
		SecretRunRoot: filepath.Join(dir, "run"),
		EngineURL:     "http://127.0.0.1:1",
	})
	if err == nil || !strings.Contains(err.Error(), "engine API") {
		t.Fatalf("error = %v", err)
	}
}

func TestStartAndClose(t *testing.T) {
	dir := t.TempDir()
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()
	adminSocket := filepath.Join(dir, "admin.sock")
	d, err := New(Options{
		StatePath:         filepath.Join(dir, "state.db"),
		APIHost:           "127.0.0.1",
		APIPort:           port,
		AdminSocket:       adminSocket,
		SecretRoot:        filepath.Join(dir, "secrets"),
		SecretRunRoot:     filepath.Join(dir, "run"),
		ReconcileInterval: 0,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(adminSocket)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o660 {
		t.Fatalf("admin socket mode = %o", info.Mode().Perm())
	}
	address := d.APIAddr()
	if address == nil {
		t.Fatal("daemon did not bind an API listener")
	}
	response, err := http.Get("http://" + address.String() + "/v1/health")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("health status = %d", response.StatusCode)
	}
	if err := d.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(adminSocket); !os.IsNotExist(err) {
		t.Fatalf("admin socket still exists: err = %v", err)
	}
}

func TestNewAndClose(t *testing.T) {
	dir := t.TempDir()
	d, err := New(Options{
		StatePath:         filepath.Join(dir, "state.db"),
		APIHost:           "127.0.0.1",
		APIPort:           18787,
		AdminSocket:       filepath.Join(dir, "admin.sock"),
		SecretRoot:        filepath.Join(dir, "secrets"),
		SecretRunRoot:     filepath.Join(dir, "run"),
		ReconcileInterval: 2 * time.Second,
		RetentionKeep:     5,
		RetentionDays:     7,
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.Deployer == nil || d.interval != 2*time.Second {
		t.Fatalf("daemon = %#v", d)
	}
	if err := d.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestReconcileLoopRepairsDriftedRoutes(t *testing.T) {
	d, routeIngress := newReconcileTestDaemon(t, 0)
	done := make(chan struct{})
	go func() {
		d.reconcileLoop()
		close(done)
	}()
	t.Cleanup(func() {
		close(d.stop)
		<-done
	})

	select {
	case <-routeIngress.updated:
	case <-time.After(2 * time.Second):
		t.Fatal("periodic reconcile did not update routes")
	}
	_, routes := routeIngress.snapshot()
	want := []ingress.Route{{Host: "app.example.com", Upstream: "127.0.0.1:18080"}}
	if len(routes) != 1 || routes[0] != want[0] {
		t.Fatalf("routes = %#v, want %#v", routes, want)
	}
}

func TestReconcileLoopRetriesCaddyFailure(t *testing.T) {
	d, routeIngress := newReconcileTestDaemon(t, 1)
	done := make(chan struct{})
	go func() {
		d.reconcileLoop()
		close(done)
	}()
	t.Cleanup(func() {
		close(d.stop)
		<-done
	})

	select {
	case <-routeIngress.updated:
	case <-time.After(2 * time.Second):
		t.Fatal("periodic reconcile did not recover after a Caddy failure")
	}
	calls, routes := routeIngress.snapshot()
	if calls < 2 {
		t.Fatalf("calls = %d, expected a retry", calls)
	}
	want := []ingress.Route{{Host: "app.example.com", Upstream: "127.0.0.1:18080"}}
	if len(routes) != 1 || routes[0] != want[0] {
		t.Fatalf("routes = %#v, want %#v", routes, want)
	}
}
