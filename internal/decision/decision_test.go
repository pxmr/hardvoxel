package decision

import (
	"reflect"
	"testing"
	"time"

	"github.com/pxmr/hardvoxel/internal/config"
	"github.com/pxmr/hardvoxel/internal/ingress"
	"github.com/pxmr/hardvoxel/internal/runtime"
)

func strPtr(value string) *string { return &value }
func intPtr(value int) *int       { return &value }

func service(domain string, port int) config.Service {
	return config.Service{
		Image:    "nginx:1.27-alpine",
		Domain:   strPtr(domain),
		Port:     intPtr(port),
		Restart:  "unless-stopped",
		Strategy: "rolling",
	}
}

func TestBuildContainer(t *testing.T) {
	cpus := 0.5
	pids := 128
	spec := service("app.example.com", 80)
	spec.Ports = []string{"127.0.0.1:8080:80"}
	spec.Env = map[string]string{"A": "1"}
	spec.Secrets = []string{"db_password"}
	spec.Volumes = []string{"data:/data"}
	spec.ReadOnly = true
	spec.Healthcheck = &config.Healthcheck{Path: "/health", Port: intPtr(80), Interval: 5, Timeout: 3, Retries: 3}
	spec.Resources = &config.Resources{CPUs: &cpus, Memory: "256m", PIDs: &pids}

	container := BuildContainer("my-app", "web", "12345678-aaaa", spec, MergeEnv(spec, map[string]string{"SECRET": "x"}),
		[]runtime.Mount{{Source: "/tmp/secret", Target: "/run/secrets/db_password"}})

	if container.Name != "hv-my-app-web-12345678" {
		t.Fatalf("name = %s", container.Name)
	}
	if container.Network != "hv-my-app" || !reflect.DeepEqual(container.Aliases, []string{"hv-my-app-web"}) {
		t.Fatalf("network = %#v", container)
	}
	if !reflect.DeepEqual(container.Ports, []string{"127.0.0.1:8080:80", "127.0.0.1::80"}) {
		t.Fatalf("ports = %#v", container.Ports)
	}
	if container.Env["SECRET"] != "x" || container.Env["A"] != "1" {
		t.Fatalf("env = %#v", container.Env)
	}
	if container.CPUs == nil || *container.CPUs != 0.5 || container.Memory != "256m" {
		t.Fatalf("resources = %#v", container)
	}
	if !reflect.DeepEqual(container.SecurityOptions, []string{"no-new-privileges:true"}) ||
		!reflect.DeepEqual(container.CapDrop, []string{"ALL"}) ||
		!reflect.DeepEqual(container.CapAdd, baselineCapabilities) ||
		container.PIDsLimit == nil || *container.PIDsLimit != 128 || !container.ReadOnly {
		t.Fatalf("isolation = %#v", container)
	}
	if len(container.Mounts) != 1 || container.Labels["hardvoxel.deployment"] != "12345678-aaaa" {
		t.Fatalf("container = %#v", container)
	}
}

func TestBuildContainerDefaultsPIDsLimit(t *testing.T) {
	container := BuildContainer("my-app", "web", "12345678-aaaa", service("app.example.com", 80), nil, nil)
	if container.PIDsLimit == nil || *container.PIDsLimit != config.DefaultPIDsLimit {
		t.Fatalf("pids limit = %v", container.PIDsLimit)
	}
	if container.ReadOnly {
		t.Fatal("root filesystem should be writable by default")
	}
}

func TestLoopbackPortsDeduplicate(t *testing.T) {
	spec := service("app.example.com", 80)
	spec.Healthcheck = &config.Healthcheck{Path: "/health", Port: intPtr(80)}
	if ports := LoopbackPorts(spec); !reflect.DeepEqual(ports, []int{80}) {
		t.Fatalf("ports = %#v", ports)
	}
}

func TestMergeEnvSecretsWin(t *testing.T) {
	spec := config.Service{Env: map[string]string{"A": "1", "B": "2"}}
	env := MergeEnv(spec, map[string]string{"B": "secret"})
	if env["A"] != "1" || env["B"] != "secret" {
		t.Fatalf("env = %#v", env)
	}
}

func TestComputeRoutes(t *testing.T) {
	projects := []Project{
		{Name: "beta", Spec: config.Config{Project: "beta", Services: map[string]config.Service{"web": service("b.test", 80)}}},
		{Name: "app-a", Spec: config.Config{Project: "app-a", Services: map[string]config.Service{"web": service("a.test", 80)}}},
	}
	containers := map[string][]runtime.ContainerInfo{
		"app-a": {{ID: "a", Created: "2026-01-01", State: running(), Config: labels("web", "good"), NetworkSettings: ports("18080")}},
		"beta":  {{ID: "b", Created: "2026-01-01", State: running(), Config: labels("web", "good"), NetworkSettings: ports("18081")}},
	}
	routes, err := ComputeRoutes(projects, containers, map[string]string{"good": "succeeded"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	expected := []ingress.Route{
		{Host: "a.test", Upstream: "127.0.0.1:18080"},
		{Host: "b.test", Upstream: "127.0.0.1:18081"},
	}
	if !reflect.DeepEqual(routes, expected) {
		t.Fatalf("routes = %#v", routes)
	}
}

func TestComputeRoutesSkipsUnfinishedDeployment(t *testing.T) {
	projects := []Project{
		{Name: "app-a", Spec: config.Config{Project: "app-a", Services: map[string]config.Service{"web": service("a.test", 80)}}},
	}
	containers := map[string][]runtime.ContainerInfo{
		"app-a": {{ID: "a", Created: "2026-01-01", State: running(), Config: labels("web", "running"), NetworkSettings: ports("18080")}},
	}
	routes, err := ComputeRoutes(projects, containers, map[string]string{"running": "running"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 0 {
		t.Fatalf("routes = %#v", routes)
	}
}

func TestComputeRoutesSkipsStoppedProject(t *testing.T) {
	projects := []Project{
		{Name: "app-a", Stopped: true, Spec: config.Config{Project: "app-a", Services: map[string]config.Service{"web": service("a.test", 80)}}},
	}
	containers := map[string][]runtime.ContainerInfo{
		"app-a": {{ID: "a", Created: "2026-01-01", State: running(), Config: labels("web", "good"), NetworkSettings: ports("18080")}},
	}
	routes, err := ComputeRoutes(projects, containers, map[string]string{"good": "succeeded"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 0 {
		t.Fatalf("stopped project was routed: %#v", routes)
	}
}

func TestComputeRoutesRejectsDuplicateDomain(t *testing.T) {
	projects := []Project{
		{Name: "app-a", Spec: config.Config{Project: "app-a", Services: map[string]config.Service{"web": service("same.test", 80)}}},
		{Name: "beta", Spec: config.Config{Project: "beta", Services: map[string]config.Service{"web": service("same.test", 80)}}},
	}
	containers := map[string][]runtime.ContainerInfo{
		"app-a": {{ID: "a", Created: "2026-01-01", State: running(), Config: labels("web", ""), NetworkSettings: ports("18080")}},
		"beta":  {{ID: "b", Created: "2026-01-01", State: running(), Config: labels("web", ""), NetworkSettings: ports("18081")}},
	}
	if _, err := ComputeRoutes(projects, containers, nil, nil); err == nil {
		t.Fatal("expected a duplicate domain error")
	}
}

func TestComputeRoutesOverride(t *testing.T) {
	projects := []Project{
		{Name: "app-a", Spec: config.Config{Project: "app-a", Services: map[string]config.Service{"web": service("a.test", 80)}}},
	}
	overrides := map[string]ingress.Route{
		"app-a/web": {Host: "a.test", Upstream: "127.0.0.1:19000"},
	}
	routes, err := ComputeRoutes(projects, nil, nil, overrides)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(routes, []ingress.Route{{Host: "a.test", Upstream: "127.0.0.1:19000"}}) {
		t.Fatalf("routes = %#v", routes)
	}
}

func TestFindDomainConflict(t *testing.T) {
	projects := []Project{
		{Name: "app-a", Spec: config.Config{Project: "app-a", Services: map[string]config.Service{"web": service("same.test", 80)}}},
		{Name: "stopped", Stopped: true, Spec: config.Config{Project: "stopped", Services: map[string]config.Service{"web": service("other.test", 80)}}},
	}
	spec := config.Config{Project: "new", Services: map[string]config.Service{"web": service("same.test", 80)}}
	conflict := FindDomainConflict("new", spec, projects)
	if conflict == nil || conflict.Domain != "same.test" || conflict.Project != "app-a" {
		t.Fatalf("conflict = %#v", conflict)
	}
	if FindDomainConflict("app-a", spec, projects) != nil {
		t.Fatal("same project should not conflict")
	}
	stoppedSpec := config.Config{Project: "new", Services: map[string]config.Service{"web": service("other.test", 80)}}
	if FindDomainConflict("new", stoppedSpec, projects) != nil {
		t.Fatal("stopped project should not conflict")
	}
}

func TestSelectPrunable(t *testing.T) {
	now := time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)
	rows := []DeploymentAge{
		{ID: "new", Status: "succeeded", CreatedAt: "2026-01-30T00:00:00.000000000Z"},
		{ID: "old", Status: "succeeded", CreatedAt: "2025-12-01T00:00:00.000000000Z"},
		{ID: "pending", Status: "pending", CreatedAt: "2025-11-01T00:00:00.000000000Z"},
	}
	prunable := SelectPrunable(rows, 1, 30, now)
	if !reflect.DeepEqual(prunable, []string{"old"}) {
		t.Fatalf("prunable = %#v", prunable)
	}
	if SelectPrunable(rows, 3, 30, now) != nil {
		t.Fatal("nothing should be pruned when keep covers all rows")
	}
}

func running() *runtime.ContainerState {
	value := true
	return &runtime.ContainerState{Running: &value}
}

func labels(service, deployment string) *runtime.ContainerConfig {
	return &runtime.ContainerConfig{Labels: map[string]string{
		"hardvoxel.service": service, "hardvoxel.deployment": deployment,
	}}
}

func ports(hostPort string) *runtime.NetworkSettings {
	return &runtime.NetworkSettings{Ports: map[string][]runtime.PortBinding{
		"80/tcp": {{HostPort: hostPort}},
	}}
}

func TestFindVolumeConflict(t *testing.T) {
	volumeSpec := func(project, volume string) config.Config {
		return config.Config{Project: project, Services: map[string]config.Service{
			"web": {Image: "nginx", Volumes: []string{volume + ":/data"}},
		}}
	}
	projects := []Project{
		{Name: "app-a", Spec: volumeSpec("app-a", "shared")},
		{Name: "stopped", Stopped: true, Spec: volumeSpec("stopped", "stopped-data")},
		{Name: "pending", Spec: volumeSpec("pending", "old"),
			DesiredSpec: volumeSpec("pending", "pending-data")},
	}
	conflict := FindVolumeConflict("new", volumeSpec("new", "shared"), projects)
	if conflict == nil || conflict.Volume != "shared" || conflict.Project != "app-a" {
		t.Fatalf("conflict = %#v", conflict)
	}
	if FindVolumeConflict("app-a", volumeSpec("app-a", "shared"), projects) != nil {
		t.Fatal("same project should not conflict")
	}
	conflict = FindVolumeConflict("new", volumeSpec("new", "stopped-data"), projects)
	if conflict == nil || conflict.Project != "stopped" {
		t.Fatalf("stopped project volume conflict = %#v", conflict)
	}
	conflict = FindVolumeConflict("new", volumeSpec("new", "pending-data"), projects)
	if conflict == nil || conflict.Project != "pending" {
		t.Fatalf("pending desired volume conflict = %#v", conflict)
	}
	if FindVolumeConflict("new", volumeSpec("new", "free"), projects) != nil {
		t.Fatal("unused volume should not conflict")
	}
}
