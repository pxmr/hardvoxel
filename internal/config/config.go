package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var (
	nameRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	secretRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	domainRE   = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
	portRE     = regexp.MustCompile(`^(?:(\[[^\]]+\]|[^:]+):)?(\d{1,5}):(\d{1,5})(?:/(?:tcp|udp))?$`)
	memoryRE   = regexp.MustCompile(`(?i)^\d+(?:\.\d+)?[kmg]?$`)
	envRE      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	namedVolRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}:/[^\s:]+$`)
)

var restartPolicies = map[string]bool{
	"no": true, "always": true, "unless-stopped": true, "on-failure": true,
}

var strategies = map[string]bool{"rolling": true, "recreate": true}

const (
	// DefaultPIDsLimit bounds process creation for every container.
	DefaultPIDsLimit = 512
	// MaxPIDsLimit is the largest process limit a config may request.
	MaxPIDsLimit = 4096
)

// Config is a validated hardvoxel.json document.
type Config struct {
	Version  int                `json:"version"`
	Project  string             `json:"project"`
	Services map[string]Service `json:"services"`
}

// Service is one container in a project.
type Service struct {
	Image         string            `json:"image"`
	Ports         []string          `json:"ports,omitempty"`
	Domain        *string           `json:"domain,omitempty"`
	Port          *int              `json:"port,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	Secrets       []string          `json:"secrets,omitempty"`
	EnvFromSecret map[string]string `json:"env_from_secrets,omitempty"`
	Volumes       []string          `json:"volumes,omitempty"`
	Restart       string            `json:"restart,omitempty"`
	Healthcheck   *Healthcheck      `json:"healthcheck,omitempty"`
	Resources     *Resources        `json:"resources,omitempty"`
	Strategy      string            `json:"strategy,omitempty"`
	ReadOnly      bool              `json:"read_only,omitempty"`
	UID           int               `json:"uid,omitempty"`
	GID           int               `json:"gid,omitempty"`
}

// Healthcheck is an HTTP probe.
type Healthcheck struct {
	Path        string `json:"path"`
	Port        *int   `json:"port,omitempty"`
	Interval    int    `json:"interval"`
	Timeout     int    `json:"timeout"`
	Retries     int    `json:"retries"`
	StartPeriod int    `json:"start_period"`
}

// Resources limits a container.
type Resources struct {
	CPUs   *float64 `json:"cpus,omitempty"`
	Memory string   `json:"memory,omitempty"`
	PIDs   *int     `json:"pids,omitempty"`
}

// Capabilities describe what a target supports.
type Capabilities struct {
	BindMounts bool
}

// ServerCapabilities are the restrictions for a server daemon target.
var ServerCapabilities = Capabilities{}

// LocalCapabilities are the broader capabilities of an embedded local target.
var LocalCapabilities = Capabilities{BindMounts: true}

// Options changes validation for a target.
type Options struct {
	Capabilities Capabilities
	ControlHost  string
	Environment  string
}

type rawConfig struct {
	Version  *int                  `json:"version"`
	Project  string                `json:"project"`
	Services map[string]rawService `json:"services"`
}

type rawService struct {
	Image         string            `json:"image"`
	Ports         []string          `json:"ports"`
	Domain        *string           `json:"domain"`
	Port          *int              `json:"port"`
	Env           map[string]any    `json:"env"`
	Secrets       []string          `json:"secrets"`
	EnvFromSecret map[string]string `json:"env_from_secrets"`
	Volumes       []string          `json:"volumes"`
	Restart       *string           `json:"restart"`
	Healthcheck   *rawHealthcheck   `json:"healthcheck"`
	Resources     *rawResources     `json:"resources"`
	Strategy      *string           `json:"strategy"`
	ReadOnly      bool              `json:"read_only"`
	UID           *int              `json:"uid"`
	GID           *int              `json:"gid"`
}

type rawHealthcheck struct {
	Path        string `json:"path"`
	Port        *int   `json:"port"`
	Interval    *int   `json:"interval"`
	Timeout     *int   `json:"timeout"`
	Retries     *int   `json:"retries"`
	StartPeriod *int   `json:"start_period"`
}

type rawResources struct {
	CPUs   *float64 `json:"cpus"`
	Memory *string  `json:"memory"`
	PIDs   *int     `json:"pids"`
}

// Parse decodes and validates a JSON document, optionally applying a named
// environment overlay before validation.
func Parse(data []byte, source string, options Options) (Config, error) {
	if source == "" {
		source = "hardvoxel.json"
	}
	base, environments, err := parseDocument(data, source)
	if err != nil {
		return Config{}, err
	}
	if options.Environment != "" {
		overlay, ok := environments[options.Environment]
		if !ok {
			names := make([]string, 0, len(environments))
			for name := range environments {
				names = append(names, name)
			}
			sort.Strings(names)
			if len(names) == 0 {
				return Config{}, fail(source, fmt.Sprintf("unknown environment %q (no environments defined)", options.Environment))
			}
			return Config{}, fail(source, fmt.Sprintf("unknown environment %q; available: %s", options.Environment, strings.Join(names, ", ")))
		}
		return validateDocument(base, overlay, source, options)
	}
	config, err := validateDocument(base, nil, source, options)
	if err != nil {
		return Config{}, err
	}
	for name, overlay := range environments {
		if _, err := validateDocument(base, overlay, source, options); err != nil {
			return Config{}, fmt.Errorf("environment %q: %w", name, err)
		}
	}
	return config, nil
}

func parseDocument(data []byte, source string) (map[string]any, map[string]map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var base map[string]any
	if err := decoder.Decode(&base); err != nil {
		return nil, nil, fmt.Errorf("%s: invalid JSON: %w", source, err)
	}
	if base == nil {
		return nil, nil, fmt.Errorf("%s: invalid JSON: expected an object", source)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, nil, fmt.Errorf("%s: invalid JSON: multiple documents", source)
	}
	environments := map[string]map[string]any{}
	rawEnvironments, ok := base["environments"]
	delete(base, "environments")
	if !ok {
		return base, environments, nil
	}
	entries, ok := rawEnvironments.(map[string]any)
	if !ok {
		return nil, nil, fail(source, "environments must be an object")
	}
	for name, value := range entries {
		if !nameRE.MatchString(name) {
			return nil, nil, fail(source, fmt.Sprintf("environment name %q must match %s", name, nameRE))
		}
		overlay, ok := value.(map[string]any)
		if !ok {
			return nil, nil, fail(source, fmt.Sprintf("environment %q must be an object", name))
		}
		if _, nested := overlay["environments"]; nested {
			return nil, nil, fail(source, fmt.Sprintf("environment %q cannot contain environments", name))
		}
		environments[name] = overlay
	}
	return base, environments, nil
}

func validateDocument(base, overlay map[string]any, source string, options Options) (Config, error) {
	merged := cloneMap(base)
	if overlay != nil {
		mergeMap(merged, overlay)
	}
	data, err := json.Marshal(merged)
	if err != nil {
		return Config{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	decoder.UseNumber()
	var raw rawConfig
	if err := decoder.Decode(&raw); err != nil {
		return Config{}, fmt.Errorf("%s: invalid JSON: %w", source, err)
	}
	return validate(raw, source, options)
}

func cloneMap(source map[string]any) map[string]any {
	result := make(map[string]any, len(source))
	for key, value := range source {
		switch typed := value.(type) {
		case map[string]any:
			result[key] = cloneMap(typed)
		case []any:
			items := make([]any, len(typed))
			for i, item := range typed {
				if nested, ok := item.(map[string]any); ok {
					items[i] = cloneMap(nested)
				} else {
					items[i] = item
				}
			}
			result[key] = items
		default:
			result[key] = value
		}
	}
	return result
}

func mergeMap(target, overlay map[string]any) {
	for key, value := range overlay {
		if nestedOverlay, ok := value.(map[string]any); ok {
			if nestedTarget, ok := target[key].(map[string]any); ok {
				mergeMap(nestedTarget, nestedOverlay)
				continue
			}
			target[key] = cloneMap(nestedOverlay)
			continue
		}
		target[key] = value
	}
}

// Load reads and validates a config file.
func Load(cwd, file string, options Options) (Config, error) {
	if file == "" {
		file = "hardvoxel.json"
	}
	path := file
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, file)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Config{}, fmt.Errorf("config not found: %s", path)
		}
		return Config{}, err
	}
	return Parse(data, path, options)
}

func validate(raw rawConfig, source string, options Options) (Config, error) {
	version := 1
	if raw.Version != nil {
		if *raw.Version != 1 {
			return Config{}, fail(source, "version must be 1")
		}
		version = *raw.Version
	}
	if raw.Project == "" || !nameRE.MatchString(raw.Project) {
		return Config{}, fail(source, "project must match "+nameRE.String())
	}
	if raw.Services == nil {
		return Config{}, fail(source, "services must be an object")
	}
	if len(raw.Services) == 0 {
		return Config{}, fail(source, "services must contain at least one service")
	}

	services := make(map[string]Service, len(raw.Services))
	domains := make(map[string]string, len(raw.Services))
	for name, service := range raw.Services {
		if !nameRE.MatchString(name) {
			return Config{}, fail(source, fmt.Sprintf("service name %q must match %s", name, nameRE))
		}
		if len("hv-"+raw.Project+"-"+name) > 63 {
			return Config{}, fail(source, fmt.Sprintf("services.%s: project and service names are too long combined", name))
		}

		parsed, err := parseService(service, source, name, options)
		if err != nil {
			return Config{}, err
		}
		if parsed.Domain != nil {
			if other, ok := domains[*parsed.Domain]; ok {
				return Config{}, fail(source, fmt.Sprintf(
					"services.%s and services.%s both use domain %q", other, name, *parsed.Domain,
				))
			}
			domains[*parsed.Domain] = name
		}
		services[name] = parsed
	}

	return Config{Version: version, Project: raw.Project, Services: services}, nil
}

func parseService(raw rawService, source, name string, options Options) (Service, error) {
	label := "services." + name

	if strings.TrimSpace(raw.Image) == "" {
		return Service{}, fail(source, label+".image is required")
	}
	if raw.Image != strings.TrimSpace(raw.Image) || strings.ContainsAny(raw.Image, " \t\r\n") ||
		strings.HasPrefix(raw.Image, "-") {
		return Service{}, fail(source, label+".image must be an OCI image reference without spaces")
	}

	ports, err := parsePorts(raw.Ports, source, label+".ports")
	if err != nil {
		return Service{}, err
	}
	domain, err := parseDomain(raw.Domain, source, label+".domain")
	if err != nil {
		return Service{}, err
	}
	port, err := parseContainerPort(raw.Port, source, label+".port")
	if err != nil {
		return Service{}, err
	}
	if options.ControlHost != "" && domain != nil && *domain == options.ControlHost {
		return Service{}, fail(source, label+".domain cannot be the control-plane hostname")
	}
	if domain != nil && port == nil {
		return Service{}, fail(source, label+".port is required when domain is set")
	}
	if domain != nil && len(ports) > 0 {
		return Service{}, fail(source, label+".ports cannot be used with domain; Caddy owns 80/443")
	}

	env, err := parseEnv(raw.Env, source, label+".env")
	if err != nil {
		return Service{}, err
	}
	secrets, err := parseSecretNames(raw.Secrets, source, label+".secrets")
	if err != nil {
		return Service{}, err
	}
	envFromSecrets, err := parseEnvFromSecrets(raw.EnvFromSecret, source, label+".env_from_secrets")
	if err != nil {
		return Service{}, err
	}
	for key, secret := range envFromSecrets {
		if _, ok := env[key]; ok {
			return Service{}, fail(source, label+"."+key+" is defined in both env and env_from_secrets")
		}
		if !contains(secrets, secret) {
			return Service{}, fail(source, fmt.Sprintf(
				"%s.env_from_secrets.%s references %q but it is not in secrets", label, key, secret,
			))
		}
	}

	volumes, err := parseVolumes(raw.Volumes, source, label+".volumes", !options.Capabilities.BindMounts)
	if err != nil {
		return Service{}, err
	}

	restart := "unless-stopped"
	if raw.Restart != nil {
		restart = *raw.Restart
	}
	if !restartPolicies[restart] {
		return Service{}, fail(source, label+".restart must be one of always, no, on-failure, unless-stopped")
	}

	healthcheck, err := parseHealthcheck(raw.Healthcheck, source, label+".healthcheck")
	if err != nil {
		return Service{}, err
	}
	resources, err := parseResources(raw.Resources, source, label+".resources")
	if err != nil {
		return Service{}, err
	}

	strategy := ""
	if raw.Strategy != nil {
		strategy = *raw.Strategy
	}
	if strategy == "" {
		if len(volumes) > 0 {
			strategy = "recreate"
		} else {
			strategy = "rolling"
		}
	}
	if !strategies[strategy] {
		return Service{}, fail(source, label+".strategy must be one of recreate, rolling")
	}

	uid := 0
	if raw.UID != nil {
		if *raw.UID < 0 {
			return Service{}, fail(source, label+".uid must be a non-negative integer")
		}
		uid = *raw.UID
	}
	gid := 0
	if raw.GID != nil {
		if *raw.GID < 0 {
			return Service{}, fail(source, label+".gid must be a non-negative integer")
		}
		gid = *raw.GID
	}

	return Service{
		Image:         raw.Image,
		Ports:         ports,
		Domain:        domain,
		Port:          port,
		Env:           env,
		Secrets:       secrets,
		EnvFromSecret: envFromSecrets,
		Volumes:       volumes,
		Restart:       restart,
		Healthcheck:   healthcheck,
		Resources:     resources,
		Strategy:      strategy,
		ReadOnly:      raw.ReadOnly,
		UID:           uid,
		GID:           gid,
	}, nil
}

func parsePorts(values []string, source, label string) ([]string, error) {
	if values == nil {
		return nil, nil
	}
	for i, value := range values {
		if err := parsePort(value, source, fmt.Sprintf("%s[%d]", label, i)); err != nil {
			return nil, err
		}
	}
	return values, nil
}

func parsePort(value, source, label string) error {
	match := portRE.FindStringSubmatch(value)
	if match == nil {
		return fail(source, label+` must look like "8080:80" or "127.0.0.1:8080:80"`)
	}
	if match[1] != "" {
		host := strings.TrimSuffix(strings.TrimPrefix(match[1], "["), "]")
		if net.ParseIP(host) == nil {
			return fail(source, label+" host must be an IP address")
		}
	}
	host, _ := strconv.Atoi(match[2])
	container, _ := strconv.Atoi(match[3])
	if host < 1 || host > 65535 || container < 1 || container > 65535 {
		return fail(source, label+" port must be between 1 and 65535")
	}
	return nil
}

func parseEnv(values map[string]any, source, label string) (map[string]string, error) {
	if values == nil {
		return nil, nil
	}
	env := make(map[string]string, len(values))
	for key, value := range values {
		if !envRE.MatchString(key) {
			return nil, fail(source, label+"."+key+" is not a valid environment variable name")
		}
		switch typed := value.(type) {
		case string:
			env[key] = typed
		case json.Number:
			env[key] = typed.String()
		case bool:
			env[key] = strconv.FormatBool(typed)
		default:
			return nil, fail(source, label+"."+key+" must be a string, number, or boolean")
		}
	}
	return env, nil
}

func parseSecretNames(values []string, source, label string) ([]string, error) {
	if values == nil {
		return nil, nil
	}
	seen := make(map[string]bool, len(values))
	for i, secret := range values {
		if !secretRE.MatchString(secret) {
			return nil, fail(source, fmt.Sprintf("%s[%d] must match %s", label, i, secretRE))
		}
		if seen[secret] {
			return nil, fail(source, fmt.Sprintf("%s contains duplicate secret %q", label, secret))
		}
		seen[secret] = true
	}
	return values, nil
}

func parseEnvFromSecrets(values map[string]string, source, label string) (map[string]string, error) {
	if values == nil {
		return nil, nil
	}
	for key, secret := range values {
		if !envRE.MatchString(key) {
			return nil, fail(source, label+"."+key+" is not a valid environment variable name")
		}
		if !secretRE.MatchString(secret) {
			return nil, fail(source, label+"."+key+" must be a secret name matching "+secretRE.String())
		}
	}
	return values, nil
}

func parseDomain(value *string, source, label string) (*string, error) {
	if value == nil {
		return nil, nil
	}
	if len(*value) > 253 || !domainRE.MatchString(*value) {
		return nil, fail(source, label+` must be a lowercase hostname such as "app.example.com"`)
	}
	return value, nil
}

func parseContainerPort(value *int, source, label string) (*int, error) {
	if value == nil {
		return nil, nil
	}
	if *value < 1 || *value > 65535 {
		return nil, fail(source, label+" must be an integer between 1 and 65535")
	}
	return value, nil
}

func parseVolumes(values []string, source, label string, namedOnly bool) ([]string, error) {
	if values == nil {
		return nil, nil
	}
	for i, volume := range values {
		if !strings.Contains(volume, ":") {
			return nil, fail(source, fmt.Sprintf("%s[%d] must look like \"data:/data\"", label, i))
		}
		if namedOnly && !namedVolRE.MatchString(volume) {
			return nil, fail(source, fmt.Sprintf(
				"%s[%d] must be a named volume like \"data:/data\"; bind mounts require a local target",
				label, i))
		}
	}
	return values, nil
}

func parseHealthcheck(raw *rawHealthcheck, source, label string) (*Healthcheck, error) {
	if raw == nil {
		return nil, nil
	}
	if !strings.HasPrefix(raw.Path, "/") {
		return nil, fail(source, label+`.path must be a path starting with "/"`)
	}
	port, err := parseContainerPort(raw.Port, source, label+".port")
	if err != nil {
		return nil, err
	}
	interval, err := positive(raw.Interval, 5, false, source, label+".interval")
	if err != nil {
		return nil, err
	}
	timeout, err := positive(raw.Timeout, 3, false, source, label+".timeout")
	if err != nil {
		return nil, err
	}
	retries, err := positive(raw.Retries, 3, false, source, label+".retries")
	if err != nil {
		return nil, err
	}
	start, err := positive(raw.StartPeriod, 0, true, source, label+".start_period")
	if err != nil {
		return nil, err
	}
	return &Healthcheck{
		Path: raw.Path, Port: port, Interval: interval, Timeout: timeout,
		Retries: retries, StartPeriod: start,
	}, nil
}

func positive(value *int, fallback int, allowZero bool, source, label string) (int, error) {
	if value == nil {
		return fallback, nil
	}
	minimum := 1
	if allowZero {
		minimum = 0
	}
	if *value < minimum {
		return 0, fail(source, fmt.Sprintf("%s must be an integer >= %d", label, minimum))
	}
	return *value, nil
}

func parseResources(raw *rawResources, source, label string) (*Resources, error) {
	if raw == nil {
		return nil, nil
	}
	if raw.CPUs == nil && raw.Memory == nil && raw.PIDs == nil {
		return nil, fail(source, label+" must set cpus, memory, or pids")
	}
	if raw.CPUs != nil && *raw.CPUs <= 0 {
		return nil, fail(source, label+".cpus must be a positive number")
	}
	if raw.Memory != nil && !memoryRE.MatchString(*raw.Memory) {
		return nil, fail(source, label+`.memory must look like "256m" or "1g"`)
	}
	if raw.PIDs != nil && (*raw.PIDs < 1 || *raw.PIDs > MaxPIDsLimit) {
		return nil, fail(source, fmt.Sprintf("%s.pids must be an integer between 1 and %d", label, MaxPIDsLimit))
	}
	return &Resources{CPUs: raw.CPUs, Memory: deref(raw.Memory), PIDs: raw.PIDs}, nil
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func fail(source, message string) error {
	return fmt.Errorf("%s: %s", source, message)
}
