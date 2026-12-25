package runtime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Engine is a Docker/Podman Engine API runtime over a Unix socket or HTTP
// endpoint.
type Engine struct {
	Endpoint string
	BaseURL  string
	Client   *http.Client
}

var _ Interface = (*Engine)(nil)
var _ StatsProvider = (*Engine)(nil)
var _ Interface = (*CLI)(nil)
var _ StatsProvider = (*CLI)(nil)

// NewEngine creates an Engine API client for a unix://, tcp://, http://, or
// https:// endpoint.
func NewEngine(endpoint string) (*Engine, error) {
	if endpoint == "" {
		endpoint = "unix:///var/run/docker.sock"
	}
	switch {
	case strings.HasPrefix(endpoint, "unix://"):
		socket := strings.TrimPrefix(endpoint, "unix://")
		if socket == "" || !strings.HasPrefix(socket, "/") {
			return nil, fmt.Errorf("invalid engine socket %q", endpoint)
		}
		transport := &http.Transport{
			Proxy: nil,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				dialer := net.Dialer{Timeout: 10 * time.Second}
				return dialer.DialContext(ctx, "unix", socket)
			},
			DisableCompression: true,
			ForceAttemptHTTP2:  false,
			MaxIdleConns:       10,
			IdleConnTimeout:    90 * time.Second,
		}
		return &Engine{
			Endpoint: endpoint,
			BaseURL:  "http://engine",
			Client:   &http.Client{Transport: transport},
		}, nil
	case strings.HasPrefix(endpoint, "tcp://"):
		endpoint = "http://" + strings.TrimPrefix(endpoint, "tcp://")
		fallthrough
	case strings.HasPrefix(endpoint, "http://"), strings.HasPrefix(endpoint, "https://"):
		parsed, err := url.Parse(endpoint)
		if err != nil || parsed.Host == "" {
			return nil, fmt.Errorf("invalid engine endpoint %q", endpoint)
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = http.ProxyFromEnvironment
		return &Engine{
			Endpoint: endpoint,
			BaseURL:  strings.TrimRight(endpoint, "/"),
			Client:   &http.Client{Transport: transport},
		}, nil
	default:
		return nil, fmt.Errorf("unsupported engine endpoint %q", endpoint)
	}
}

// Ping checks that the engine API is reachable.
func (e *Engine) Ping(ctx context.Context) error {
	_, err := e.do(ctx, http.MethodGet, "/_ping", nil, nil, 5*time.Second)
	return err
}

type apiResponse struct {
	Status int
	Header http.Header
	Body   []byte
}

func (e *Engine) endpoint(path string, query url.Values) string {
	target := e.BaseURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	return target
}

func (e *Engine) transportError(method, path string, ctx context.Context, err error) error {
	code := "unavailable"
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		code = "timeout"
	} else if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		code = "failed"
	} else if classifyMessage(err.Error()) == "unavailable" {
		code = "unavailable"
	}
	return &Error{
		Code:    code,
		Message: fmt.Sprintf("engine %s %s failed: %v", method, path, err),
	}
}

func engineHTTPError(method, path string, status int, body []byte) *Error {
	message := ""
	var parsed struct {
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(body, &parsed) == nil {
		if parsed.Message != "" {
			message = parsed.Message
		} else if parsed.Error != "" {
			message = parsed.Error
		}
	}
	if message == "" {
		message = strings.TrimSpace(string(body))
	}
	if message == "" {
		message = http.StatusText(status)
	}
	code := classifyMessage(message)
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		code = "auth"
	case http.StatusNotFound:
		code = "not_found"
	case http.StatusConflict:
		code = "conflict"
	}
	return &Error{
		Code:    code,
		Message: fmt.Sprintf("engine %s %s failed: %s", method, path, message),
		Stderr:  string(body),
	}
}

func engineMessageError(operation, message string) *Error {
	return &Error{
		Code:    classifyMessage(message),
		Message: fmt.Sprintf("%s failed: %s", operation, message),
		Stderr:  message,
	}
}

func (e *Engine) do(ctx context.Context, method, path string, query url.Values, payload any, timeout time.Duration) (*apiResponse, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	var reader io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, &Error{Code: "failed", Message: "could not encode engine request: " + err.Error()}
		}
		reader = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, e.endpoint(path, query), reader)
	if err != nil {
		return nil, &Error{Code: "failed", Message: "could not build engine request: " + err.Error()}
	}
	if payload != nil {
		request.Header.Set("content-type", "application/json")
	}
	response, err := e.Client.Do(request)
	if err != nil {
		return nil, e.transportError(method, path, ctx, err)
	}
	defer response.Body.Close()
	body, readErr := io.ReadAll(response.Body)
	if readErr != nil {
		return nil, e.transportError(method, path, ctx, readErr)
	}
	if response.StatusCode >= 400 {
		return nil, engineHTTPError(method, path, response.StatusCode, body)
	}
	return &apiResponse{Status: response.StatusCode, Header: response.Header, Body: body}, nil
}

// Open selects an Engine API runtime when an endpoint is configured or a
// Docker/Podman socket is reachable, otherwise falling back to the CLI
// adapter. HARDVOXEL_RUNTIME=cli forces the CLI; HARDVOXEL_RUNTIME=engine
// requires an Engine endpoint.
func Open(commandName, engineURL string) (Interface, error) {
	if commandName == "" {
		commandName = "docker"
	}
	if strings.Contains(commandName, "://") && engineURL == "" {
		engineURL = commandName
		commandName = "docker"
	}
	if engineURL == "" {
		engineURL = os.Getenv("HARDVOXEL_ENGINE_URL")
	}
	mode := strings.ToLower(strings.TrimSpace(os.Getenv("HARDVOXEL_RUNTIME")))
	switch mode {
	case "cli", "command":
		return New(commandName), nil
	case "", "auto", "engine", "api":
	default:
		return nil, fmt.Errorf("HARDVOXEL_RUNTIME must be auto, cli, or engine")
	}

	probe := func(endpoint string) (*Engine, error) {
		if strings.HasPrefix(endpoint, "unix://") {
			socket := strings.TrimPrefix(endpoint, "unix://")
			if info, err := os.Stat(socket); err != nil || info.Mode()&os.ModeSocket == 0 {
				if err != nil {
					return nil, err
				}
				return nil, fmt.Errorf("%s is not a socket", socket)
			}
		}
		engine, err := NewEngine(endpoint)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := engine.Ping(ctx); err != nil {
			return nil, err
		}
		return engine, nil
	}

	if engineURL != "" {
		engine, err := probe(engineURL)
		if err != nil {
			return nil, fmt.Errorf("engine API %s is unavailable: %w", engineURL, err)
		}
		return engine, nil
	}

	candidates := engineCandidates(commandName)
	if len(candidates) == 0 {
		if mode == "engine" || mode == "api" {
			return nil, fmt.Errorf("no engine socket candidates for runtime %q", commandName)
		}
		return New(commandName), nil
	}
	var lastErr error
	for _, endpoint := range candidates {
		engine, err := probe(endpoint)
		if err == nil {
			return engine, nil
		}
		lastErr = err
	}
	if mode == "engine" || mode == "api" {
		if lastErr == nil {
			lastErr = errors.New("no reachable engine socket")
		}
		return nil, fmt.Errorf("engine API is unavailable: %w", lastErr)
	}
	return New(commandName), nil
}

func engineCandidates(commandName string) []string {
	var endpoints []string
	add := func(parts ...string) {
		endpoint := "unix://" + filepath.Join(parts...)
		for _, existing := range endpoints {
			if existing == endpoint {
				return
			}
		}
		endpoints = append(endpoints, endpoint)
	}
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		switch commandName {
		case "docker":
			add(xdg, "docker.sock")
		case "podman":
			add(xdg, "podman", "podman.sock")
		}
	}
	if uid := os.Getuid(); uid >= 0 {
		switch commandName {
		case "docker":
			add("/run/user/"+strconv.Itoa(uid), "docker.sock")
		case "podman":
			add("/run/user/"+strconv.Itoa(uid), "podman", "podman.sock")
		}
	}
	switch commandName {
	case "docker":
		add("/var/run/docker.sock")
	case "podman":
		add("/run/podman/podman.sock")
	}
	return endpoints
}

func (e *Engine) Pull(ctx context.Context, image string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	query := url.Values{}
	query.Set("fromImage", image)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, e.endpoint("/images/create", query), nil)
	if err != nil {
		return &Error{Code: "failed", Message: "could not build engine pull request: " + err.Error()}
	}
	auth, err := registryAuthHeader(ctx, image)
	if err != nil {
		return &Error{Code: "failed", Message: "could not load registry credentials: " + err.Error()}
	}
	if auth != "" {
		request.Header.Set("X-Registry-Auth", auth)
	}
	response, err := e.Client.Do(request)
	if err != nil {
		return e.transportError(http.MethodPost, "/images/create", ctx, err)
	}
	defer response.Body.Close()
	if response.StatusCode >= 400 {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 1<<20))
		return engineHTTPError(http.MethodPost, "/images/create", response.StatusCode, body)
	}
	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var progress struct {
			Error       string `json:"error"`
			ErrorDetail struct {
				Message string `json:"message"`
			} `json:"errorDetail"`
		}
		if json.Unmarshal(line, &progress) != nil {
			continue
		}
		message := progress.Error
		if message == "" {
			message = progress.ErrorDetail.Message
		}
		if message != "" {
			return engineMessageError("engine pull "+image, message)
		}
	}
	if err := scanner.Err(); err != nil {
		return e.transportError(http.MethodPost, "/images/create", ctx, err)
	}
	return nil
}

func networkAPIPath(name string) string {
	return "/networks/" + url.PathEscape(name)
}

func (e *Engine) EnsureNetwork(ctx context.Context, project string) error {
	name := NetworkName(project)
	_, err := e.do(ctx, http.MethodGet, networkAPIPath(name), nil, nil, time.Minute)
	if err == nil {
		return nil
	}
	if !IsCode(err, "not_found") {
		return err
	}
	payload := map[string]any{
		"Name":           name,
		"Labels":         map[string]string{"hardvoxel.project": project},
		"CheckDuplicate": true,
	}
	_, err = e.do(ctx, http.MethodPost, "/networks/create", nil, payload, time.Minute)
	return err
}

func (e *Engine) RemoveNetwork(ctx context.Context, project string) error {
	_, err := e.do(ctx, http.MethodDelete, networkAPIPath(NetworkName(project)), nil, nil, time.Minute)
	if IsCode(err, "not_found") {
		return nil
	}
	return err
}

func (e *Engine) RemoveVolume(ctx context.Context, name string) error {
	_, err := e.do(ctx, http.MethodDelete, "/volumes/"+url.PathEscape(name), nil, nil, time.Minute)
	return err
}

type engineRestartPolicy struct {
	Name              string `json:"Name"`
	MaximumRetryCount int    `json:"MaximumRetryCount,omitempty"`
}

type engineHostConfig struct {
	NetworkMode    string                   `json:"NetworkMode,omitempty"`
	RestartPolicy  *engineRestartPolicy     `json:"RestartPolicy,omitempty"`
	Binds          []string                 `json:"Binds,omitempty"`
	PortBindings   map[string][]PortBinding `json:"PortBindings,omitempty"`
	NanoCPUs       int64                    `json:"NanoCpus,omitempty"`
	Memory         int64                    `json:"Memory,omitempty"`
	SecurityOpt    []string                 `json:"SecurityOpt,omitempty"`
	CapDrop        []string                 `json:"CapDrop,omitempty"`
	CapAdd         []string                 `json:"CapAdd,omitempty"`
	PIDsLimit      *int                     `json:"PidsLimit,omitempty"`
	ReadonlyRootfs bool                     `json:"ReadonlyRootfs,omitempty"`
}

type engineEndpointConfig struct {
	Aliases []string `json:"Aliases,omitempty"`
}

type engineNetworkingConfig struct {
	EndpointsConfig map[string]engineEndpointConfig `json:"EndpointsConfig"`
}

type engineCreateRequest struct {
	Image            string                  `json:"Image"`
	Env              []string                `json:"Env,omitempty"`
	Labels           map[string]string       `json:"Labels,omitempty"`
	ExposedPorts     map[string]struct{}     `json:"ExposedPorts,omitempty"`
	HostConfig       engineHostConfig        `json:"HostConfig"`
	NetworkingConfig *engineNetworkingConfig `json:"NetworkingConfig,omitempty"`
}

func parsePublish(publish string) (hostIP, hostPort, containerPort, protocol string, err error) {
	protocol = "tcp"
	spec := NormalizePublish(publish)
	if index := strings.LastIndex(spec, "/"); index >= 0 {
		protocol = strings.ToLower(spec[index+1:])
		spec = spec[:index]
	}
	if protocol != "tcp" && protocol != "udp" {
		return "", "", "", "", fmt.Errorf("unsupported port protocol %q", protocol)
	}
	if strings.HasPrefix(spec, "[") {
		end := strings.Index(spec, "]")
		if end < 0 || end+1 >= len(spec) || spec[end+1] != ':' {
			return "", "", "", "", fmt.Errorf("invalid published port %q", publish)
		}
		hostIP = spec[1:end]
		rest := spec[end+2:]
		parts := strings.SplitN(rest, ":", 2)
		if len(parts) != 2 {
			return "", "", "", "", fmt.Errorf("invalid published port %q", publish)
		}
		hostPort, containerPort = parts[0], parts[1]
	} else {
		parts := strings.Split(spec, ":")
		switch len(parts) {
		case 2:
			hostPort, containerPort = "", parts[1]
		case 3:
			hostIP, hostPort, containerPort = parts[0], parts[1], parts[2]
		default:
			return "", "", "", "", fmt.Errorf("invalid published port %q", publish)
		}
	}
	if containerPort == "" {
		return "", "", "", "", fmt.Errorf("invalid published port %q", publish)
	}
	containerNumber, parseErr := strconv.Atoi(containerPort)
	if parseErr != nil || containerNumber < 1 || containerNumber > 65535 {
		return "", "", "", "", fmt.Errorf("invalid published port %q", publish)
	}
	if hostPort != "" {
		hostNumber, parseErr := strconv.Atoi(hostPort)
		if parseErr != nil || hostNumber < 1 || hostNumber > 65535 {
			return "", "", "", "", fmt.Errorf("invalid published port %q", publish)
		}
	}
	return hostIP, hostPort, containerPort, protocol, nil
}

func engineVolumeBind(volume string) string {
	parts := strings.SplitN(volume, ":", 3)
	if len(parts) < 2 {
		return volume
	}
	if strings.HasPrefix(parts[0], ".") {
		if absolute, err := filepath.Abs(parts[0]); err == nil {
			parts[0] = absolute
			return strings.Join(parts, ":")
		}
	}
	return volume
}

func parseMemoryBytes(value string) (int64, error) {
	trimmed := strings.ToLower(strings.TrimSpace(value))
	if trimmed == "" {
		return 0, nil
	}
	factor := float64(1)
	number := trimmed
	switch trimmed[len(trimmed)-1] {
	case 'k':
		factor = 1024
		number = trimmed[:len(trimmed)-1]
	case 'm':
		factor = 1024 * 1024
		number = trimmed[:len(trimmed)-1]
	case 'g':
		factor = 1024 * 1024 * 1024
		number = trimmed[:len(trimmed)-1]
	}
	parsed, err := strconv.ParseFloat(number, 64)
	if err != nil || parsed <= 0 || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		return 0, fmt.Errorf("invalid memory limit %q", value)
	}
	bytes := parsed * factor
	if bytes > math.MaxInt64 || bytes < 0 {
		return 0, fmt.Errorf("memory limit %q is too large", value)
	}
	result := int64(bytes)
	if result <= 0 {
		return 0, fmt.Errorf("invalid memory limit %q", value)
	}
	return result, nil
}

func buildEngineCreateRequest(container Container) (engineCreateRequest, error) {
	if container.Name == "" || container.Image == "" || container.Network == "" {
		return engineCreateRequest{}, &Error{Code: "failed", Message: "container name, image, and network are required"}
	}
	if container.PIDsLimit != nil && *container.PIDsLimit <= 0 {
		return engineCreateRequest{}, &Error{Code: "failed", Message: "container pids limit must be positive"}
	}
	envKeys := make([]string, 0, len(container.Env))
	for key := range container.Env {
		envKeys = append(envKeys, key)
	}
	sort.Strings(envKeys)
	env := make([]string, 0, len(envKeys))
	for _, key := range envKeys {
		env = append(env, key+"="+container.Env[key])
	}
	restart := container.Restart
	if restart == "" {
		restart = "unless-stopped"
	}
	request := engineCreateRequest{
		Image:  container.Image,
		Env:    env,
		Labels: container.Labels,
		HostConfig: engineHostConfig{
			NetworkMode:    container.Network,
			RestartPolicy:  &engineRestartPolicy{Name: restart},
			SecurityOpt:    sortedCopy(container.SecurityOptions),
			CapDrop:        sortedCopy(container.CapDrop),
			CapAdd:         sortedCopy(container.CapAdd),
			PIDsLimit:      container.PIDsLimit,
			ReadonlyRootfs: container.ReadOnly,
		},
	}
	if len(container.Volumes) > 0 || len(container.Mounts) > 0 {
		for _, volume := range container.Volumes {
			request.HostConfig.Binds = append(request.HostConfig.Binds, engineVolumeBind(volume))
		}
		for _, mount := range container.Mounts {
			request.HostConfig.Binds = append(request.HostConfig.Binds, engineVolumeBind(mount.Source+":"+mount.Target+":ro,Z"))
		}
	}
	if len(container.Ports) > 0 {
		request.ExposedPorts = map[string]struct{}{}
		request.HostConfig.PortBindings = map[string][]PortBinding{}
		for _, publish := range container.Ports {
			hostIP, hostPort, containerPort, protocol, err := parsePublish(publish)
			if err != nil {
				return engineCreateRequest{}, &Error{Code: "failed", Message: err.Error()}
			}
			key := containerPort + "/" + protocol
			request.ExposedPorts[key] = struct{}{}
			request.HostConfig.PortBindings[key] = append(request.HostConfig.PortBindings[key], PortBinding{
				HostIP: hostIP, HostPort: hostPort,
			})
		}
	}
	if container.CPUs != nil {
		if *container.CPUs <= 0 || math.IsNaN(*container.CPUs) || math.IsInf(*container.CPUs, 0) {
			return engineCreateRequest{}, &Error{Code: "failed", Message: "container cpus limit must be positive"}
		}
		request.HostConfig.NanoCPUs = int64(math.Round(*container.CPUs * 1e9))
	}
	if container.Memory != "" {
		memory, err := parseMemoryBytes(container.Memory)
		if err != nil {
			return engineCreateRequest{}, &Error{Code: "failed", Message: err.Error()}
		}
		request.HostConfig.Memory = memory
	}
	if len(container.Aliases) > 0 {
		request.NetworkingConfig = &engineNetworkingConfig{
			EndpointsConfig: map[string]engineEndpointConfig{
				container.Network: {Aliases: append([]string{}, container.Aliases...)},
			},
		}
	}
	return request, nil
}

func (e *Engine) Create(ctx context.Context, container Container) (string, error) {
	payload, err := buildEngineCreateRequest(container)
	if err != nil {
		return "", err
	}
	query := url.Values{}
	query.Set("name", container.Name)
	response, err := e.do(ctx, http.MethodPost, "/containers/create", query, payload, time.Minute)
	if err != nil {
		return "", err
	}
	var result struct {
		ID string `json:"Id"`
	}
	if err := json.Unmarshal(response.Body, &result); err != nil {
		return "", &Error{Code: "failed", Message: "engine create returned invalid JSON"}
	}
	if result.ID == "" {
		return "", &Error{Code: "failed", Message: "engine create returned no container id"}
	}
	return result.ID, nil
}

func containerAPIPath(id, action string) string {
	path := "/containers/" + url.PathEscape(id)
	if action != "" {
		path += "/" + action
	}
	return path
}

func (e *Engine) Start(ctx context.Context, id string) error {
	_, err := e.do(ctx, http.MethodPost, containerAPIPath(id, "start"), nil, nil, time.Minute)
	return err
}

func (e *Engine) Stop(ctx context.Context, id string, timeoutSeconds int) error {
	if timeoutSeconds <= 0 {
		timeoutSeconds = 10
	}
	query := url.Values{}
	query.Set("t", strconv.Itoa(timeoutSeconds))
	_, err := e.do(ctx, http.MethodPost, containerAPIPath(id, "stop"), query, nil, time.Minute)
	if IsCode(err, "not_found") {
		return nil
	}
	return err
}

func (e *Engine) Remove(ctx context.Context, id string) error {
	query := url.Values{}
	query.Set("force", "1")
	_, err := e.do(ctx, http.MethodDelete, containerAPIPath(id, ""), query, nil, time.Minute)
	if IsCode(err, "not_found") {
		return nil
	}
	return err
}

func (e *Engine) Inspect(ctx context.Context, id string) (*ContainerInfo, error) {
	response, err := e.do(ctx, http.MethodGet, containerAPIPath(id, "json"), nil, nil, time.Minute)
	if err != nil {
		return nil, err
	}
	var info ContainerInfo
	if err := json.Unmarshal(response.Body, &info); err != nil {
		return nil, &Error{Code: "failed", Message: "engine inspect returned invalid JSON"}
	}
	if info.ID == "" {
		return nil, &Error{Code: "not_found", Message: "container " + id + " was not found"}
	}
	return &info, nil
}

func (e *Engine) ListContainers(ctx context.Context, project string) ([]ContainerInfo, error) {
	filters, err := json.Marshal(map[string][]string{
		"label": {"hardvoxel.project=" + project},
	})
	if err != nil {
		return nil, &Error{Code: "failed", Message: "could not encode container filter"}
	}
	query := url.Values{}
	query.Set("all", "1")
	query.Set("filters", string(filters))
	response, err := e.do(ctx, http.MethodGet, "/containers/json", query, nil, time.Minute)
	if err != nil {
		return nil, err
	}
	var listed []struct {
		ID string `json:"Id"`
	}
	if err := json.Unmarshal(response.Body, &listed); err != nil {
		return nil, &Error{Code: "failed", Message: "engine list returned invalid JSON"}
	}
	containers := make([]ContainerInfo, 0, len(listed))
	for _, item := range listed {
		info, err := e.Inspect(ctx, item.ID)
		if err != nil {
			if IsCode(err, "not_found") {
				continue
			}
			return nil, err
		}
		containers = append(containers, *info)
	}
	return containers, nil
}

func (e *Engine) ImageDigest(ctx context.Context, image string) (string, error) {
	response, err := e.do(ctx, http.MethodGet, "/images/"+url.PathEscape(image)+"/json", nil, nil, time.Minute)
	if err != nil {
		return "", err
	}
	var parsed struct {
		RepoDigests []string `json:"RepoDigests"`
		ID          string   `json:"Id"`
	}
	if err := json.Unmarshal(response.Body, &parsed); err != nil {
		return "", &Error{Code: "failed", Message: "engine image inspect returned invalid JSON"}
	}
	if digest := selectRepoDigest(image, parsed.RepoDigests); digest != "" {
		return digest, nil
	}
	return parsed.ID, nil
}
