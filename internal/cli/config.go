package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Server is a saved API endpoint or the built-in embedded local node.
type Server struct {
	URL   string `json:"url"`
	Token string `json:"token"`
	SSH   string `json:"ssh,omitempty"`
	Local bool   `json:"-"`
}

// ClientConfig is the local CLI configuration.
type ClientConfig struct {
	Default string            `json:"default"`
	Servers map[string]Server `json:"servers"`
}

// ConfigPath returns the CLI config path.
func ConfigPath() string {
	if value := os.Getenv("HARDVOXEL_CONFIG"); value != "" {
		return value
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			base = "."
		} else {
			base = filepath.Join(home, ".config")
		}
	}
	return filepath.Join(base, "hardvoxel", "config.json")
}

// ReadClientConfig loads the CLI config, returning an empty config when missing.
func ReadClientConfig() (ClientConfig, error) {
	data, err := os.ReadFile(ConfigPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ClientConfig{Servers: map[string]Server{}}, nil
		}
		return ClientConfig{}, err
	}
	var config ClientConfig
	if err := json.Unmarshal(data, &config); err != nil {
		return ClientConfig{}, fmt.Errorf("invalid CLI config: %s", ConfigPath())
	}
	if config.Servers == nil {
		config.Servers = map[string]Server{}
	}
	return config, nil
}

// WriteClientConfig writes the CLI config atomically with mode 0600.
func WriteClientConfig(config ClientConfig) error {
	path := ConfigPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return err
	}
	temporary := path + ".tmp"
	if err := os.WriteFile(temporary, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		os.Remove(temporary)
		return err
	}
	return os.Chmod(path, 0o600)
}

// NormalizeURL adds a scheme and removes a trailing slash.
func NormalizeURL(value string) (string, error) {
	raw := value
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid server URL: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return "", fmt.Errorf("server URL must use http or https")
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

// ResolveServer selects a saved or environment-provided server.
func ResolveServer(config ClientConfig, name string) (Server, error) {
	envURL := os.Getenv("HARDVOXEL_URL")
	envToken := os.Getenv("HARDVOXEL_TOKEN")
	if envURL != "" && envToken != "" {
		normalized, err := NormalizeURL(envURL)
		if err != nil {
			return Server{}, err
		}
		return Server{URL: normalized, Token: envToken, SSH: os.Getenv("HARDVOXEL_SSH")}, nil
	}

	key := name
	if key == "" {
		key = config.Default
	}
	if key == "" || key == "local" {
		return Server{Local: true}, nil
	}
	server, ok := config.Servers[key]
	if !ok {
		return Server{}, fmt.Errorf(`unknown server %q. Run "hardvoxel server list"`, key)
	}
	if server.URL == "" || server.Token == "" {
		return Server{}, fmt.Errorf(`server %q is missing a URL or token`, key)
	}
	normalized, err := NormalizeURL(server.URL)
	if err != nil {
		return Server{}, err
	}
	server.URL = normalized
	return server, nil
}
