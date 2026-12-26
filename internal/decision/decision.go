package decision

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pxmr/hardvoxel/internal/config"
	"github.com/pxmr/hardvoxel/internal/ingress"
	"github.com/pxmr/hardvoxel/internal/runtime"
)

// Project is the routing view of a project.
type Project struct {
	Name        string
	Spec        config.Config
	DesiredSpec config.Config
	Stopped     bool
}

// DeploymentAge is the retention view of a deployment.
type DeploymentAge struct {
	ID        string
	Status    string
	CreatedAt string
}

// DomainConflict describes two projects claiming the same domain.
type DomainConflict struct {
	Domain  string
	Project string
}

// VolumeConflict describes two projects claiming the same named volume.
type VolumeConflict struct {
	Volume  string
	Project string
}

// baselineCapabilities are the only Linux capabilities added back after
// dropping all others. They keep ordinary root-run images functional while
// removing NET_RAW, MKNOD, SYS_CHROOT, SETFCAP, SETPCAP, and AUDIT_WRITE.
var baselineCapabilities = []string{
	"CHOWN",
	"DAC_OVERRIDE",
	"FOWNER",
	"FSETID",
	"KILL",
	"NET_BIND_SERVICE",
	"SETGID",
	"SETUID",
}

// BuildContainer turns a service spec into a runtime create request.
func BuildContainer(project, serviceName, deploymentID string, service config.Service, env map[string]string, mounts []runtime.Mount) runtime.Container {
	ports := append([]string{}, service.Ports...)
	for _, port := range LoopbackPorts(service) {
		ports = append(ports, "127.0.0.1::"+strconv.Itoa(port))
	}
	pidsLimit := config.DefaultPIDsLimit
	if service.Resources != nil && service.Resources.PIDs != nil {
		pidsLimit = *service.Resources.PIDs
	}

	container := runtime.Container{
		Name:    runtime.ContainerName(project, serviceName, deploymentID),
		Image:   service.Image,
		Network: runtime.NetworkName(project),
		Aliases: []string{runtime.NetworkAlias(project, serviceName)},
		Labels: map[string]string{
			"hardvoxel.project":    project,
			"hardvoxel.service":    serviceName,
			"hardvoxel.deployment": deploymentID,
		},
		Env:             env,
		Volumes:         service.Volumes,
		Ports:           ports,
		Restart:         service.Restart,
		SecurityOptions: []string{"no-new-privileges:true"},
		CapDrop:         []string{"ALL"},
		CapAdd:          append([]string(nil), baselineCapabilities...),
		PIDsLimit:       &pidsLimit,
		ReadOnly:        service.ReadOnly,
		Mounts:          mounts,
	}
	if service.Resources != nil {
		container.CPUs = service.Resources.CPUs
		container.Memory = service.Resources.Memory
	}
	return container
}

// LoopbackPorts returns the ports that need a random loopback binding.
func LoopbackPorts(service config.Service) []int {
	ports := []int{}
	add := func(port int) {
		for _, existing := range ports {
			if existing == port {
				return
			}
		}
		ports = append(ports, port)
	}

	if service.Domain != nil && service.Port != nil {
		add(*service.Port)
	}
	if service.Healthcheck != nil {
		port := 80
		if service.Healthcheck.Port != nil {
			port = *service.Healthcheck.Port
		} else if service.Port != nil {
			port = *service.Port
		}
		add(port)
	}
	return ports
}

// MergeEnv combines explicit environment values with secret-derived values.
// Secret-derived values win, matching the deployer's existing behavior.
func MergeEnv(service config.Service, secretEnv map[string]string) map[string]string {
	env := make(map[string]string, len(service.Env)+len(secretEnv))
	for key, value := range service.Env {
		env[key] = value
	}
	for key, value := range secretEnv {
		env[key] = value
	}
	return env
}

// ContainerIsRoutable reports whether a container belongs to a finished deployment.
func ContainerIsRoutable(container runtime.ContainerInfo, deploymentStatus map[string]string) bool {
	deploymentID := ""
	if container.Config != nil {
		deploymentID = container.Config.Labels["hardvoxel.deployment"]
	}
	if deploymentID == "" {
		return true
	}
	status, ok := deploymentStatus[deploymentID]
	return !ok || status == "succeeded"
}

// NewestByService returns the newest running container for each service.
func NewestByService(containers []runtime.ContainerInfo) map[string]*runtime.ContainerInfo {
	result := map[string]*runtime.ContainerInfo{}
	for i := range containers {
		container := &containers[i]
		if !container.Running() {
			continue
		}
		service := ""
		if container.Config != nil {
			service = container.Config.Labels["hardvoxel.service"]
		}
		if service == "" {
			continue
		}
		previous := result[service]
		if previous == nil || container.Created > previous.Created {
			result[service] = container
		}
	}
	return result
}

// PublishedPort returns the host port bound to a container port.
func PublishedPort(container *runtime.ContainerInfo, containerPort int) string {
	if container == nil || container.NetworkSettings == nil {
		return ""
	}
	for _, binding := range container.NetworkSettings.Ports[strconv.Itoa(containerPort)+"/tcp"] {
		if binding.HostPort != "" {
			return binding.HostPort
		}
	}
	return ""
}

// ComputeRoutes builds the complete Caddy app route set from project specs and
// observed containers. It has no IO and no knowledge of Caddy's admin API.
func ComputeRoutes(projects []Project, containers map[string][]runtime.ContainerInfo, deploymentStatus map[string]string, overrides map[string]ingress.Route) ([]ingress.Route, error) {
	routes := []ingress.Route{}
	hosts := map[string]bool{}

	ordered := append([]Project{}, projects...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Name < ordered[j].Name })

	for _, project := range ordered {
		if project.Stopped {
			continue
		}
		filtered := make([]runtime.ContainerInfo, 0, len(containers[project.Name]))
		for _, container := range containers[project.Name] {
			if ContainerIsRoutable(container, deploymentStatus) {
				filtered = append(filtered, container)
			}
		}
		byService := NewestByService(filtered)

		serviceNames := make([]string, 0, len(project.Spec.Services))
		for name := range project.Spec.Services {
			serviceNames = append(serviceNames, name)
		}
		sort.Strings(serviceNames)

		for _, serviceName := range serviceNames {
			service := project.Spec.Services[serviceName]
			if service.Domain == nil || service.Port == nil {
				continue
			}
			if hosts[*service.Domain] {
				return nil, fmt.Errorf("domain %q is claimed by more than one project", *service.Domain)
			}

			if override, ok := overrides[project.Name+"/"+serviceName]; ok {
				hosts[override.Host] = true
				routes = append(routes, override)
				continue
			}

			container := byService[serviceName]
			if container == nil {
				continue
			}
			hostPort := PublishedPort(container, *service.Port)
			if hostPort == "" {
				continue
			}
			hosts[*service.Domain] = true
			routes = append(routes, ingress.Route{
				Host:     *service.Domain,
				Upstream: "127.0.0.1:" + hostPort,
			})
		}
	}

	return routes, nil
}

// FindDomainConflict checks whether a spec claims a domain used by another
// active project.
func FindDomainConflict(project string, spec config.Config, projects []Project) *DomainConflict {
	desired := map[string]bool{}
	for _, service := range spec.Services {
		if service.Domain != nil {
			desired[*service.Domain] = true
		}
	}
	if len(desired) == 0 {
		return nil
	}

	ordered := append([]Project{}, projects...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Name < ordered[j].Name })

	for _, candidate := range ordered {
		if candidate.Name == project || candidate.Stopped {
			continue
		}
		serviceNames := make([]string, 0, len(candidate.Spec.Services))
		for name := range candidate.Spec.Services {
			serviceNames = append(serviceNames, name)
		}
		sort.Strings(serviceNames)
		for _, serviceName := range serviceNames {
			service := candidate.Spec.Services[serviceName]
			if service.Domain != nil && desired[*service.Domain] {
				return &DomainConflict{Domain: *service.Domain, Project: candidate.Name}
			}
		}
	}
	return nil
}

// FindVolumeConflict checks whether a spec claims a named volume used by
// another project. Both current and desired specs reserve volumes so a pending
// apply cannot race with another project; stopped projects keep their data.
func FindVolumeConflict(project string, spec config.Config, projects []Project) *VolumeConflict {
	desired := map[string]bool{}
	for _, volume := range volumeNames(spec) {
		desired[volume] = true
	}
	if len(desired) == 0 {
		return nil
	}

	ordered := append([]Project{}, projects...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Name < ordered[j].Name })
	for _, candidate := range ordered {
		if candidate.Name == project {
			continue
		}
		claimed := map[string]bool{}
		for _, volume := range volumeNames(candidate.Spec) {
			claimed[volume] = true
		}
		for _, volume := range volumeNames(candidate.DesiredSpec) {
			claimed[volume] = true
		}
		names := make([]string, 0, len(claimed))
		for name := range claimed {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if desired[name] {
				return &VolumeConflict{Volume: name, Project: candidate.Name}
			}
		}
	}
	return nil
}

func volumeNames(spec config.Config) []string {
	names := map[string]bool{}
	for _, service := range spec.Services {
		for _, volume := range service.Volumes {
			name, _, _ := strings.Cut(volume, ":")
			if name != "" {
				names[name] = true
			}
		}
	}
	result := make([]string, 0, len(names))
	for name := range names {
		result = append(result, name)
	}
	sort.Strings(result)
	return result
}

// SelectPrunable returns deployment IDs beyond the keep count and age window.
func SelectPrunable(rows []DeploymentAge, keep, maxAgeDays int, now time.Time) []string {
	if keep < 0 {
		keep = 0
	}
	if len(rows) <= keep {
		return nil
	}

	ordered := append([]DeploymentAge{}, rows...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].CreatedAt == ordered[j].CreatedAt {
			return ordered[i].ID > ordered[j].ID
		}
		return ordered[i].CreatedAt > ordered[j].CreatedAt
	})

	cutoff := now.Add(-time.Duration(maxAgeDays) * 24 * time.Hour).UTC()
	prunable := []string{}
	for _, row := range ordered[keep:] {
		if row.Status != "succeeded" && row.Status != "failed" {
			continue
		}
		created, err := time.Parse(time.RFC3339Nano, row.CreatedAt)
		if err != nil {
			if row.CreatedAt >= cutoff.Format(time.RFC3339Nano) {
				continue
			}
		} else if !created.Before(cutoff) {
			continue
		}
		prunable = append(prunable, row.ID)
	}
	return prunable
}
