package preview

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/pxmr/hardvoxel/internal/config"
	"github.com/pxmr/hardvoxel/internal/deployer"
	"github.com/pxmr/hardvoxel/internal/runtime"
	"github.com/pxmr/hardvoxel/internal/secrets"
	"github.com/pxmr/hardvoxel/internal/state"
)

type stubRuntime struct{}

func (stubRuntime) Pull(context.Context, string) error          { return nil }
func (stubRuntime) EnsureNetwork(context.Context, string) error { return nil }
func (stubRuntime) RemoveNetwork(context.Context, string) error { return nil }
func (stubRuntime) RemoveVolume(context.Context, string) error  { return nil }
func (stubRuntime) Create(context.Context, runtime.Container) (string, error) {
	return "id", nil
}
func (stubRuntime) Start(context.Context, string) error     { return nil }
func (stubRuntime) Stop(context.Context, string, int) error { return nil }
func (stubRuntime) Remove(context.Context, string) error    { return nil }
func (stubRuntime) Inspect(context.Context, string) (*runtime.ContainerInfo, error) {
	return &runtime.ContainerInfo{}, nil
}
func (stubRuntime) ListContainers(context.Context, string) ([]runtime.ContainerInfo, error) {
	return nil, nil
}
func (stubRuntime) ImageDigest(context.Context, string) (string, error) { return "", nil }
func (stubRuntime) Logs(context.Context, string, bool, int) (*exec.Cmd, error) {
	return exec.Command("true"), nil
}

func TestManagerCreateAndExpire(t *testing.T) {
	dir := t.TempDir()
	store, err := state.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	secretStore := secrets.NewStore(filepath.Join(dir, "secrets"))
	deployerClient, err := deployer.New(deployer.Options{
		State: store, Runtime: stubRuntime{},
		SecretRoot: filepath.Join(dir, "secrets"), SecretRunRoot: filepath.Join(dir, "run"),
		HealthCheck: func(context.Context, runtime.Interface, string, config.Service, string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	host := "app.example.com"
	port := 80
	spec := config.Config{
		Version: 1, Project: "my-app",
		Services: map[string]config.Service{"web": {
			Image: "nginx", Domain: &host, Port: &port, Restart: "unless-stopped", Strategy: "rolling",
		}},
	}
	source, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SucceedDeployment(source.ID); err != nil {
		t.Fatal(err)
	}
	manager := NewManager(store, deployerClient, secretStore)
	now := time.Now().UTC()
	manager.Now = func() time.Time { return now }
	result, err := manager.Create("my-app", source.ID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if result.Preview.Name == "" || len(result.Preview.Hosts) != 1 ||
		result.Preview.Hosts[0] != "preview-"+result.Preview.Name[len(result.Preview.Name)-8:]+".app.example.com" {
		t.Fatalf("preview = %#v", result.Preview)
	}
	if err := store.SetDeploymentDigests(result.Deployment.ID, map[string]string{}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateDeployment(result.Deployment.ID, "succeeded", nil); err != nil {
		t.Fatal(err)
	}
	if err := store.SucceedDeployment(result.Deployment.ID); err != nil {
		t.Fatal(err)
	}

	manager.Now = func() time.Time { return now.Add(2 * time.Hour) }
	if err := manager.CleanupExpired(context.Background()); err != nil {
		t.Fatal(err)
	}
	if record, _ := store.GetPreview(result.Preview.Name); record != nil {
		t.Fatalf("expired preview remains: %#v", record)
	}
	if project, _ := store.GetProject(result.Preview.Name); project != nil {
		t.Fatalf("expired preview project remains: %#v", project)
	}
}
