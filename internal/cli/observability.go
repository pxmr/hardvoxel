package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

func accessLogs(ctx context.Context, args []string, flags Flags, out io.Writer, deps Dependencies) error {
	project, err := projectName(flags, first(args))
	if err != nil {
		return err
	}
	client, err := apiFor(flags, deps)
	if err != nil {
		return err
	}
	defer client.Close()
	query := url.Values{}
	query.Set("lines", strconv.Itoa(flags.Lines))
	if flags.Follow {
		query.Set("follow", "1")
	}
	body, err := client.Stream(ctx, "/v1/projects/"+url.PathEscape(project)+"/access-logs?"+query.Encode())
	if err != nil {
		return err
	}
	defer body.Close()
	if flags.JSON {
		_, err = io.Copy(out, body)
		return err
	}
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var event struct {
			Time       string  `json:"time"`
			Host       string  `json:"host"`
			Method     string  `json:"method"`
			Path       string  `json:"path"`
			Status     int     `json:"status"`
			DurationMS float64 `json:"duration_ms"`
			RemoteIP   string  `json:"remote_ip"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			continue
		}
		fmt.Fprintf(out, "%s  %-6s %-24s %-24s %3d  %7.1fms  %s\n",
			event.Time, event.Method, event.Host, event.Path, event.Status, event.DurationMS, event.RemoteIP)
	}
	return scanner.Err()
}

func metrics(ctx context.Context, args []string, flags Flags, out io.Writer, deps Dependencies) error {
	project, err := projectName(flags, first(args))
	if err != nil {
		return err
	}
	client, err := apiFor(flags, deps)
	if err != nil {
		return err
	}
	defer client.Close()
	data, err := client.Do(ctx, http.MethodGet, "/v1/projects/"+url.PathEscape(project)+"/metrics", nil)
	if err != nil {
		return err
	}
	if flags.JSON {
		return printRawJSON(out, data)
	}
	var result struct {
		Project             string         `json:"project"`
		Stopped             bool           `json:"stopped"`
		CurrentDeploymentID *string        `json:"current_deployment_id"`
		DeploymentCount     int            `json:"deployment_count"`
		DeploymentStatuses  map[string]int `json:"deployment_statuses"`
		Containers          []struct {
			Service     string `json:"service"`
			Name        string `json:"name"`
			CPUPercent  string `json:"cpu_percent"`
			MemoryUsage string `json:"memory_usage"`
			NetIO       string `json:"net_io"`
			BlockIO     string `json:"block_io"`
			PIDs        string `json:"pids"`
		} `json:"containers"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return err
	}
	state := "active"
	if result.Stopped {
		state = "stopped"
	}
	current := "-"
	if result.CurrentDeploymentID != nil {
		current = *result.CurrentDeploymentID
	}
	fmt.Fprintf(out, "Project: %s (%s)\n", result.Project, state)
	fmt.Fprintf(out, "Current: %s\n", current)
	fmt.Fprintf(out, "Deployments: %d", result.DeploymentCount)
	statuses := make([]string, 0, len(result.DeploymentStatuses))
	for status := range result.DeploymentStatuses {
		statuses = append(statuses, status)
	}
	sort.Strings(statuses)
	for _, status := range statuses {
		fmt.Fprintf(out, "  %s=%d", status, result.DeploymentStatuses[status])
	}
	fmt.Fprintln(out)
	if len(result.Containers) == 0 {
		fmt.Fprintln(out, "no running containers")
		return nil
	}
	fmt.Fprintln(out, "SERVICE      NAME                              CPU      MEMORY            NET IO           BLOCK IO         PIDS")
	for _, container := range result.Containers {
		fmt.Fprintf(out, "%-12s %-32s %-8s %-17s %-16s %-16s %s\n",
			container.Service, container.Name, container.CPUPercent, container.MemoryUsage,
			container.NetIO, container.BlockIO, container.PIDs)
	}
	return nil
}
