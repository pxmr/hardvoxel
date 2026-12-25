package api

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/pxmr/hardvoxel/internal/runtime"
)

type accessEvent struct {
	Time         string  `json:"time"`
	Host         string  `json:"host"`
	Method       string  `json:"method"`
	Path         string  `json:"path"`
	Status       int     `json:"status"`
	DurationMS   float64 `json:"duration_ms"`
	RemoteIP     string  `json:"remote_ip"`
	ResponseSize int     `json:"response_size"`
}

func (h *Handler) handleAccessLogs(w http.ResponseWriter, r *http.Request, project string) error {
	record, err := h.State.GetProject(project)
	if err != nil {
		return err
	}
	if record == nil {
		return fail(http.StatusNotFound, "project not found")
	}
	if h.AccessLogPath == "" {
		return fail(http.StatusNotFound, "access logs are not configured for this target")
	}
	hosts := map[string]bool{}
	for _, service := range record.Spec.Services {
		if service.Domain != nil {
			hosts[strings.ToLower(*service.Domain)] = true
		}
	}
	lines := 100
	if raw := r.URL.Query().Get("lines"); raw != "" {
		if value, err := strconv.Atoi(raw); err == nil && value > 0 {
			lines = value
			if lines > 5000 {
				lines = 5000
			}
		}
	}
	follow := r.URL.Query().Get("follow") == "1" || r.URL.Query().Get("follow") == "true"
	if follow {
		return h.followAccessLog(w, r, hosts)
	}
	events, err := readAccessLog(h.AccessLogPath, hosts, lines)
	if err != nil {
		return err
	}
	w.Header().Set("content-type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("cache-control", "no-store")
	w.Header().Set("x-content-type-options", "nosniff")
	w.WriteHeader(http.StatusOK)
	encoder := json.NewEncoder(w)
	for _, event := range events {
		_ = encoder.Encode(event)
	}
	return nil
}

func readAccessLog(path string, hosts map[string]bool, limit int) ([]accessEvent, error) {
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []accessEvent{}, nil
		}
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	const maxTailBytes = int64(4 << 20)
	start := int64(0)
	if info.Size() > maxTailBytes {
		start = info.Size() - maxTailBytes
		if _, err := file.Seek(start, io.SeekStart); err != nil {
			return nil, err
		}
	}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	events := []accessEvent{}
	first := true
	for scanner.Scan() {
		line := scanner.Text()
		if first && start > 0 {
			first = false
			continue
		}
		first = false
		event, ok := parseAccessLine(line, hosts)
		if !ok {
			continue
		}
		events = append(events, event)
		if len(events) > limit {
			events = events[len(events)-limit:]
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return events, nil
}

func parseAccessLine(line string, hosts map[string]bool) (accessEvent, bool) {
	var raw struct {
		TS       float64 `json:"ts"`
		Status   int     `json:"status"`
		Size     int     `json:"size"`
		Duration float64 `json:"duration"`
		Request  struct {
			Host     string `json:"host"`
			Method   string `json:"method"`
			URI      string `json:"uri"`
			RemoteIP string `json:"remote_ip"`
			ClientIP string `json:"client_ip"`
		} `json:"request"`
	}
	if err := json.Unmarshal([]byte(line), &raw); err != nil || raw.Request.Host == "" {
		return accessEvent{}, false
	}
	host := strings.ToLower(raw.Request.Host)
	if index := strings.LastIndex(host, ":"); index > 0 && !strings.Contains(host[index:], "]") {
		host = host[:index]
	}
	if !hosts[host] {
		return accessEvent{}, false
	}
	remote := raw.Request.RemoteIP
	if remote == "" {
		remote = raw.Request.ClientIP
	}
	event := accessEvent{
		Time:         time.Unix(0, int64(raw.TS*1e9)).UTC().Format(time.RFC3339Nano),
		Host:         host,
		Method:       raw.Request.Method,
		Path:         raw.Request.URI,
		Status:       raw.Status,
		DurationMS:   raw.Duration * 1000,
		RemoteIP:     remote,
		ResponseSize: raw.Size,
	}
	return event, true
}

func (h *Handler) followAccessLog(w http.ResponseWriter, r *http.Request, hosts map[string]bool) error {
	file, err := os.Open(h.AccessLogPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			w.Header().Set("content-type", "application/x-ndjson; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			return nil
		}
		return err
	}
	defer file.Close()
	if _, err := file.Seek(0, io.SeekEnd); err != nil {
		return err
	}
	w.Header().Set("content-type", "application/x-ndjson; charset=utf-8")
	w.Header().Set("cache-control", "no-store")
	w.Header().Set("x-content-type-options", "nosniff")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	reader := bufio.NewReader(file)
	encoder := json.NewEncoder(w)
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	var offset int64
	for {
		for {
			line, readErr := reader.ReadString('\n')
			if len(line) > 0 && strings.HasSuffix(line, "\n") {
				if event, ok := parseAccessLine(strings.TrimSpace(line), hosts); ok {
					_ = encoder.Encode(event)
					if flusher != nil {
						flusher.Flush()
					}
				}
			}
			if readErr != nil {
				break
			}
		}
		current, err := file.Seek(0, io.SeekCurrent)
		if err == nil {
			offset = current
		}
		select {
		case <-r.Context().Done():
			return nil
		case <-ticker.C:
			if info, err := file.Stat(); err == nil && info.Size() < offset {
				_, _ = file.Seek(0, io.SeekStart)
				reader.Reset(file)
				offset = 0
			}
		}
	}
}

func (h *Handler) handleMetrics(w http.ResponseWriter, r *http.Request, project string) error {
	record, err := h.State.GetProject(project)
	if err != nil {
		return err
	}
	if record == nil {
		return fail(http.StatusNotFound, "project not found")
	}
	provider, ok := h.Runtime.(runtime.StatsProvider)
	if !ok {
		return fail(http.StatusNotImplemented, "runtime does not support metrics")
	}
	containers, err := provider.ContainerStats(r.Context(), project)
	if err != nil {
		return err
	}
	deployments, err := h.State.ListDeployments(project)
	if err != nil {
		return err
	}
	counts := map[string]int{}
	for _, deployment := range deployments {
		counts[deployment.Status]++
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"project":               project,
		"stopped":               record.StoppedAt != nil,
		"current_deployment_id": record.CurrentDeploymentID,
		"deployment_count":      len(deployments),
		"deployment_statuses":   counts,
		"containers":            containers,
	}, nil)
	return nil
}
