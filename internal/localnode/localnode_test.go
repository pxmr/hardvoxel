package localnode

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pxmr/hardvoxel/internal/runtime"
)

type noopRuntime struct{}

func (noopRuntime) Pull(context.Context, string) error          { return nil }
func (noopRuntime) EnsureNetwork(context.Context, string) error { return nil }
func (noopRuntime) RemoveNetwork(context.Context, string) error { return nil }
func (noopRuntime) RemoveVolume(context.Context, string) error  { return nil }
func (noopRuntime) Create(context.Context, runtime.Container) (string, error) {
	return "id", nil
}
func (noopRuntime) Start(context.Context, string) error     { return nil }
func (noopRuntime) Stop(context.Context, string, int) error { return nil }
func (noopRuntime) Remove(context.Context, string) error    { return nil }
func (noopRuntime) Inspect(context.Context, string) (*runtime.ContainerInfo, error) {
	return &runtime.ContainerInfo{}, nil
}
func (noopRuntime) ListContainers(context.Context, string) ([]runtime.ContainerInfo, error) {
	return nil, nil
}
func (noopRuntime) ImageDigest(context.Context, string) (string, error) { return "", nil }
func (noopRuntime) Logs(context.Context, string, bool, int) (*exec.Cmd, error) {
	return exec.Command("true"), nil
}

func TestNodeStateDirectoryAndLock(t *testing.T) {
	dir := t.TempDir()
	first, err := Start(dir, "test", noopRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".hardvoxel", "state.db")); err != nil {
		t.Fatal(err)
	}
	if _, err := Start(dir, "test", noopRuntime{}); err == nil || !strings.Contains(err.Error(), "another local Hardvoxel command") {
		t.Fatalf("second start error = %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := Start(dir, "test", noopRuntime{})
	if err != nil {
		t.Fatal(err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
}
