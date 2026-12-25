package runtime

import (
	"context"
	"strings"
	"time"
)

// ContainerMetric is one runtime container resource sample.
type ContainerMetric struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Project     string `json:"project"`
	Service     string `json:"service"`
	CPUPercent  string `json:"cpu_percent"`
	MemoryUsage string `json:"memory_usage"`
	NetIO       string `json:"net_io"`
	BlockIO     string `json:"block_io"`
	PIDs        string `json:"pids"`
}

// StatsProvider is implemented by runtimes that can sample container metrics.
type StatsProvider interface {
	ContainerStats(ctx context.Context, project string) ([]ContainerMetric, error)
}

// ContainerStats returns resource usage for a project's containers.
func (r *CLI) ContainerStats(ctx context.Context, project string) ([]ContainerMetric, error) {
	containers, err := r.ListContainers(ctx, project)
	if err != nil {
		return nil, err
	}
	if len(containers) == 0 {
		return []ContainerMetric{}, nil
	}
	args := []string{"stats", "--no-stream", "--format", "{{.ID}}\t{{.Name}}\t{{.CPUPerc}}\t{{.MemUsage}}\t{{.NetIO}}\t{{.BlockIO}}\t{{.PIDs}}"}
	byID := map[string]ContainerInfo{}
	for _, container := range containers {
		args = append(args, container.ID)
		byID[container.ID] = container
	}
	stdout, _, err := r.command(ctx, time.Minute, args...)
	if err != nil {
		return nil, err
	}
	metrics := []ContainerMetric{}
	for _, line := range strings.Split(strings.TrimSpace(stdout), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 7 {
			continue
		}
		id := strings.TrimSpace(fields[0])
		service := ""
		for containerID, info := range byID {
			if strings.HasPrefix(containerID, id) || strings.HasPrefix(id, containerID) {
				if info.Config != nil {
					service = info.Config.Labels["hardvoxel.service"]
				}
				break
			}
		}
		if service == "" {
			service = strings.TrimPrefix(strings.TrimSpace(fields[1]), "/")
		}
		metrics = append(metrics, ContainerMetric{
			ID: id, Name: strings.TrimSpace(fields[1]), Project: project, Service: service,
			CPUPercent: fields[2], MemoryUsage: fields[3], NetIO: fields[4], BlockIO: fields[5], PIDs: fields[6],
		})
	}
	return metrics, nil
}
