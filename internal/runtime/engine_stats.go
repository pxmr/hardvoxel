package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type engineCPUStats struct {
	CPUUsage struct {
		TotalUsage uint64 `json:"total_usage"`
	} `json:"cpu_usage"`
	SystemCPUUsage uint64 `json:"system_cpu_usage"`
	OnlineCPUs     uint32 `json:"online_cpus"`
}

type engineStats struct {
	CPUStats    engineCPUStats `json:"cpu_stats"`
	PreCPUStats engineCPUStats `json:"precpu_stats"`
	MemoryStats struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
	Networks map[string]struct {
		RxBytes uint64 `json:"rx_bytes"`
		TxBytes uint64 `json:"tx_bytes"`
	} `json:"networks"`
	BlkioStats struct {
		IOServiceBytesRecursive []struct {
			Op    string `json:"op"`
			Value uint64 `json:"value"`
		} `json:"io_service_bytes_recursive"`
	} `json:"blkio_stats"`
	PIDsStats struct {
		Current uint64 `json:"current"`
	} `json:"pids_stats"`
}

func formatMetricBytes(value uint64) string {
	const unit = 1024.0
	if value < 1024 {
		return fmt.Sprintf("%dB", value)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB", "PiB"}
	scaled := float64(value)
	index := -1
	for scaled >= unit && index < len(units)-1 {
		scaled /= unit
		index++
	}
	if scaled >= 100 || scaled == math.Trunc(scaled) {
		return fmt.Sprintf("%.0f%s", scaled, units[index])
	}
	return fmt.Sprintf("%.1f%s", scaled, units[index])
}

func engineCPUPercent(current, previous engineCPUStats) string {
	percent := 0.0
	if current.CPUUsage.TotalUsage >= previous.CPUUsage.TotalUsage &&
		current.SystemCPUUsage > previous.SystemCPUUsage {
		cpuDelta := float64(current.CPUUsage.TotalUsage - previous.CPUUsage.TotalUsage)
		systemDelta := float64(current.SystemCPUUsage - previous.SystemCPUUsage)
		online := current.OnlineCPUs
		if online == 0 {
			online = 1
		}
		percent = (cpuDelta / systemDelta) * float64(online) * 100
	}
	return fmt.Sprintf("%.2f%%", percent)
}

func (s engineStats) metric(info ContainerInfo, project string) ContainerMetric {
	memoryUsed := s.MemoryStats.Usage
	if cache := s.MemoryStats.Stats["inactive_file"]; cache > 0 && cache <= memoryUsed {
		memoryUsed -= cache
	} else if cache := s.MemoryStats.Stats["cache"]; cache > 0 && cache <= memoryUsed {
		memoryUsed -= cache
	}
	var rx, tx uint64
	for _, network := range s.Networks {
		rx += network.RxBytes
		tx += network.TxBytes
	}
	var readBytes, writeBytes uint64
	for _, entry := range s.BlkioStats.IOServiceBytesRecursive {
		switch strings.ToLower(entry.Op) {
		case "read":
			readBytes += entry.Value
		case "write":
			writeBytes += entry.Value
		}
	}
	service := ""
	if info.Config != nil {
		service = info.Config.Labels["hardvoxel.service"]
	}
	name := strings.TrimPrefix(info.Name, "/")
	if service == "" {
		service = name
	}
	return ContainerMetric{
		ID:          info.ID,
		Name:        name,
		Project:     project,
		Service:     service,
		CPUPercent:  engineCPUPercent(s.CPUStats, s.PreCPUStats),
		MemoryUsage: formatMetricBytes(memoryUsed) + " / " + formatMetricBytes(s.MemoryStats.Limit),
		NetIO:       formatMetricBytes(rx) + " / " + formatMetricBytes(tx),
		BlockIO:     formatMetricBytes(readBytes) + " / " + formatMetricBytes(writeBytes),
		PIDs:        strconv.FormatUint(s.PIDsStats.Current, 10),
	}
}

func (e *Engine) ContainerStats(ctx context.Context, project string) ([]ContainerMetric, error) {
	containers, err := e.ListContainers(ctx, project)
	if err != nil {
		return nil, err
	}
	metrics := make([]ContainerMetric, 0, len(containers))
	for _, container := range containers {
		query := url.Values{}
		query.Set("stream", "0")
		response, err := e.do(ctx, http.MethodGet, containerAPIPath(container.ID, "stats"), query, nil, time.Minute)
		if err != nil {
			if IsCode(err, "not_found") {
				continue
			}
			return nil, err
		}
		var sample engineStats
		if err := json.Unmarshal(response.Body, &sample); err != nil {
			return nil, &Error{Code: "failed", Message: "engine stats returned invalid JSON"}
		}
		metrics = append(metrics, sample.metric(container, project))
	}
	return metrics, nil
}
