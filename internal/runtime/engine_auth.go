package runtime

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type registryAuthEntry struct {
	Auth          string `json:"auth"`
	Username      string `json:"username"`
	Password      string `json:"password"`
	IdentityToken string `json:"identitytoken"`
	RegistryToken string `json:"registrytoken"`
}

type engineAuthConfig struct {
	Username      string `json:"username,omitempty"`
	Password      string `json:"password,omitempty"`
	ServerAddress string `json:"serveraddress,omitempty"`
	IdentityToken string `json:"identitytoken,omitempty"`
	RegistryToken string `json:"registrytoken,omitempty"`
}

func imageRegistry(ref string) string {
	repository := imageRepository(ref)
	if repository == "" {
		return ""
	}
	registry, _, ok := strings.Cut(repository, "/")
	if !ok {
		return "docker.io"
	}
	return registry
}

func normalizeRegistryKey(key string) string {
	key = strings.TrimSpace(key)
	key = strings.TrimPrefix(key, "https://")
	key = strings.TrimPrefix(key, "http://")
	key = strings.TrimRight(key, "/")
	switch key {
	case "index.docker.io/v1", "index.docker.io", "registry-1.docker.io", "registry-1.docker.io/v1", "docker.io":
		return "docker.io"
	}
	if registry, _, ok := strings.Cut(key, "/"); ok {
		return registry
	}
	return key
}

func registryAuthPaths() []string {
	var paths []string
	seen := map[string]bool{}
	add := func(path string) {
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		paths = append(paths, path)
	}
	if dir := os.Getenv("DOCKER_CONFIG"); dir != "" {
		add(filepath.Join(dir, "config.json"))
	}
	if file := os.Getenv("REGISTRY_AUTH_FILE"); file != "" {
		add(file)
	}
	if home, err := os.UserHomeDir(); err == nil {
		add(filepath.Join(home, ".docker", "config.json"))
		add(filepath.Join(home, ".config", "containers", "auth.json"))
	}
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		add(filepath.Join(dir, "containers", "auth.json"))
	}
	return paths
}

func encodeRegistryAuth(server string, entry registryAuthEntry) (string, error) {
	auth := engineAuthConfig{
		Username:      entry.Username,
		Password:      entry.Password,
		ServerAddress: server,
		IdentityToken: entry.IdentityToken,
		RegistryToken: entry.RegistryToken,
	}
	if entry.Auth != "" && auth.Username == "" && auth.Password == "" {
		decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(entry.Auth))
		if err != nil {
			return "", fmt.Errorf("invalid registry auth entry for %s", server)
		}
		username, password, ok := strings.Cut(string(decoded), ":")
		if !ok {
			return "", fmt.Errorf("invalid registry auth entry for %s", server)
		}
		auth.Username = username
		auth.Password = password
	}
	if auth.Username == "" && auth.Password == "" && auth.IdentityToken == "" && auth.RegistryToken == "" {
		return "", nil
	}
	payload, err := json.Marshal(auth)
	if err != nil {
		return "", err
	}
	return base64.URLEncoding.EncodeToString(payload), nil
}

// registryAuthHeader loads credentials for the image registry from Docker or
// Podman auth files. It returns an empty string when no credentials are
// configured.
func registryServerAddress(registry string) string {
	if registry == "docker.io" {
		return "https://index.docker.io/v1/"
	}
	return registry
}

func credentialHelperAuth(ctx context.Context, helper, registry string) (string, error) {
	helperCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	command := exec.CommandContext(helperCtx, "docker-credential-"+helper, "get")
	command.Stdin = strings.NewReader(registryServerAddress(registry) + "\n")
	output, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("credential helper %s failed: %w", helper, err)
	}
	var response struct {
		Username string `json:"Username"`
		Secret   string `json:"Secret"`
	}
	if err := json.Unmarshal(output, &response); err != nil {
		return "", fmt.Errorf("credential helper %s returned invalid JSON", helper)
	}
	return encodeRegistryAuth(registry, registryAuthEntry{
		Username: response.Username,
		Password: response.Secret,
	})
}

func registryAuthHeader(ctx context.Context, image string) (string, error) {
	registry := imageRegistry(image)
	if registry == "" {
		return "", nil
	}
	for _, path := range registryAuthPaths() {
		data, err := os.ReadFile(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return "", err
		}
		var config struct {
			Auths       map[string]registryAuthEntry `json:"auths"`
			CredsStore  string                       `json:"credsStore"`
			CredHelpers map[string]string            `json:"credHelpers"`
		}
		if err := json.Unmarshal(data, &config); err != nil {
			return "", fmt.Errorf("could not parse registry auth file %s: %w", path, err)
		}
		keys := make([]string, 0, len(config.Auths))
		for key := range config.Auths {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if normalizeRegistryKey(key) != registry {
				continue
			}
			encoded, err := encodeRegistryAuth(registry, config.Auths[key])
			if err != nil {
				return "", err
			}
			if encoded != "" {
				return encoded, nil
			}
		}
		helper := config.CredsStore
		helperKeys := make([]string, 0, len(config.CredHelpers))
		for key := range config.CredHelpers {
			helperKeys = append(helperKeys, key)
		}
		sort.Strings(helperKeys)
		for _, key := range helperKeys {
			if normalizeRegistryKey(key) == registry && config.CredHelpers[key] != "" {
				helper = config.CredHelpers[key]
				break
			}
		}
		if helper != "" {
			encoded, err := credentialHelperAuth(ctx, helper, registry)
			if err != nil {
				return "", err
			}
			if encoded != "" {
				return encoded, nil
			}
		}
	}
	return "", nil
}
