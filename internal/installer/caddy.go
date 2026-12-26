package installer

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pxmr/hardvoxel/deploy"
)

type caddyReleaseInfo struct {
	version string
	amd64   string
	arm64   string
}

func caddyRelease() (caddyReleaseInfo, error) {
	data, err := deploy.FS.ReadFile("caddy/release.env")
	if err != nil {
		return caddyReleaseInfo{}, err
	}
	values := map[string]string{}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		values[strings.TrimSpace(key)] = strings.Trim(strings.TrimSpace(value), `"'`)
	}
	info := caddyReleaseInfo{
		version: values["CADDY_VERSION"],
		amd64:   values["CADDY_SHA_AMD64"],
		arm64:   values["CADDY_SHA_ARM64"],
	}
	if info.version == "" || info.amd64 == "" || info.arm64 == "" {
		return caddyReleaseInfo{}, errors.New("embedded Caddy release metadata is incomplete")
	}
	return info, nil
}

func detectCaddyProfile(data []byte) string {
	var config struct {
		Apps struct {
			TLS *struct {
				Automation *struct {
					Policies []struct {
						Issuers []struct {
							Module  string   `json:"module"`
							CA      string   `json:"ca"`
							Trusted []string `json:"trusted_roots_pem_files"`
						} `json:"issuers"`
					} `json:"policies"`
				} `json:"automation"`
			} `json:"tls"`
		} `json:"apps"`
	}
	if err := json.Unmarshal(data, &config); err != nil || config.Apps.TLS == nil || config.Apps.TLS.Automation == nil {
		return "production"
	}
	for _, policy := range config.Apps.TLS.Automation.Policies {
		for _, issuer := range policy.Issuers {
			if issuer.Module == "internal" {
				return "internal"
			}
			if len(issuer.Trusted) > 0 || strings.Contains(strings.ToLower(issuer.CA), "pebble") {
				return "pebble"
			}
		}
	}
	return "production"
}

func controlHostFromCaddy(data []byte) string {
	var config struct {
		Apps struct {
			HTTP struct {
				Servers map[string]struct {
					Routes []struct {
						ID    string `json:"@id"`
						Match []struct {
							Host []string `json:"host"`
						} `json:"match"`
					} `json:"routes"`
				} `json:"servers"`
			} `json:"http"`
		} `json:"apps"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		return ""
	}
	for _, server := range config.Apps.HTTP.Servers {
		for _, route := range server.Routes {
			if route.ID != "hardvoxel-control" {
				continue
			}
			for _, match := range route.Match {
				if len(match.Host) > 0 {
					return normalizeControlHost(match.Host[0])
				}
			}
		}
	}
	return ""
}

func caddyTemplate(profile string) ([]byte, error) {
	data, err := deploy.FS.ReadFile("caddy/" + profile + ".json")
	if err != nil {
		return nil, fmt.Errorf("caddy profile not found: %s", profile)
	}
	return data, nil
}

func (i *Installer) renderCaddy(ctx context.Context) error {
	if i.hooks.renderCaddy != nil {
		return i.hooks.renderCaddy(ctx)
	}
	i.logf("Writing Caddy bootstrap config (%s)", i.options.CaddyProfile)
	configPath := filepath.Join(i.paths.ConfigDir, "caddy.json")
	backupPath := ""
	if data, err := os.ReadFile(configPath); err == nil {
		backupPath = fmt.Sprintf("%s.bak.%d", configPath, i.now().Unix())
		_ = copyFile(configPath, backupPath, 0o644)
		_ = data
	}
	template, err := caddyTemplate(i.options.CaddyProfile)
	if err != nil {
		return err
	}
	rendered := strings.ReplaceAll(string(template), "deploy.example.com", i.options.ControlHost)
	if err := writeFileAtomic(configPath, []byte(rendered), 0o644); err != nil {
		return err
	}
	_ = os.Remove(filepath.Join(i.paths.CaddyStateDir, "caddy", "autosave.json"))
	_ = os.Remove(filepath.Join(i.paths.CaddyStateDir, ".config", "caddy", "autosave.json"))
	if err := i.validateCaddy(ctx, configPath); err != nil {
		if backupPath != "" {
			_ = copyFile(backupPath, configPath, 0o644)
		}
		return err
	}
	return nil
}

func (i *Installer) upgradeCaddyConfig(ctx context.Context) error {
	if i.hooks.upgradeCaddyConfig != nil {
		return i.hooks.upgradeCaddyConfig(ctx)
	}
	configPath := filepath.Join(i.paths.ConfigDir, "caddy.json")
	existing, err := os.ReadFile(configPath)
	if err != nil {
		i.warnf("Caddy bootstrap config is missing; keeping the running configuration")
		return nil
	}
	profile := detectCaddyProfile(existing)
	template, err := caddyTemplate(profile)
	if err != nil {
		i.warnf("Caddy profile %s was not found; keeping existing Caddy configuration", profile)
		return nil
	}
	controlHost := ""
	if data, err := os.ReadFile(filepath.Join(i.paths.ConfigDir, "control-host")); err == nil {
		controlHost = normalizeControlHost(string(data))
	}
	if controlHost == "" {
		controlHost = i.options.ControlHost
	}
	if controlHost == "" {
		controlHost = controlHostFromCaddy(existing)
	}
	i.logf("Updating Caddy bootstrap config (%s)", profile)
	backupPath := fmt.Sprintf("%s.bak.%d", configPath, i.now().Unix())
	if err := copyFile(configPath, backupPath, 0o644); err != nil {
		return err
	}
	rendered := string(template)
	if controlHost != "" {
		rendered = strings.ReplaceAll(rendered, "deploy.example.com", controlHost)
	} else {
		i.warnf("control-plane hostname is unknown; keeping the template control hostname")
	}
	if err := writeFileAtomic(configPath, []byte(rendered), 0o644); err != nil {
		return err
	}
	if err := i.validateCaddy(ctx, configPath); err != nil {
		_ = copyFile(backupPath, configPath, 0o644)
		i.warnf("new Caddy bootstrap config was rejected; restored the previous config")
		return err
	}
	if err := i.patchLiveCaddyLogging(ctx); err != nil {
		i.warnf("%v", err)
	}
	return nil
}

func (i *Installer) validateCaddy(ctx context.Context, configPath string) error {
	if i.lookPath("runuser") == "" {
		i.warnf("runuser is not available; skipping Caddy config validation")
		return nil
	}
	args := []string{
		"-u", adminGroup, "--", "env",
		"XDG_DATA_HOME=" + i.paths.CaddyStateDir,
		"XDG_CONFIG_HOME=" + i.paths.CaddyStateDir,
		i.paths.CaddyPath, "validate", "--config", configPath,
	}
	stdout, stderr, err := i.run(ctx, time.Minute, "runuser", args...)
	if err != nil {
		if strings.TrimSpace(stderr) != "" {
			fmt.Fprintln(i.errOut, strings.TrimRight(stderr, "\n"))
		}
		if strings.TrimSpace(stdout) != "" {
			fmt.Fprintln(i.errOut, strings.TrimRight(stdout, "\n"))
		}
		return fmt.Errorf("caddy rejected the config: %w", err)
	}
	return nil
}

func (i *Installer) patchLiveCaddyLogging(ctx context.Context) error {
	info, err := os.Stat(i.paths.CaddyAdminSocket)
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return nil
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			dialer := net.Dialer{Timeout: 10 * time.Second}
			return dialer.DialContext(ctx, "unix", i.paths.CaddyAdminSocket)
		},
	}
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	defer transport.CloseIdleConnections()
	loggingPayload := map[string]any{
		"logs": map[string]any{
			"access": map[string]any{
				"level":   "INFO",
				"include": []string{"http.log.access"},
				"writer": map[string]any{
					"output":         "file",
					"filename":       filepath.ToSlash(filepath.Join(i.paths.CaddyStateDir, "access.log")),
					"roll":           true,
					"roll_size_mb":   50,
					"roll_keep":      5,
					"roll_keep_days": 30,
				},
			},
		},
	}
	if err := postCaddyConfig(ctx, client, "http://localhost/config/logging", loggingPayload); err != nil {
		return fmt.Errorf("could not apply Caddy access logging to the running config: %w", err)
	}
	if err := postCaddyConfig(ctx, client, "http://localhost/config/apps/http/servers/srv0/logs", map[string]any{"default_logger_name": "access"}); err != nil {
		return fmt.Errorf("could not enable the Caddy access log on srv0: %w", err)
	}
	return nil
}

func postCaddyConfig(ctx context.Context, client *http.Client, endpoint string, payload any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(data))
	if err != nil {
		return err
	}
	request.Header.Set("content-type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("caddy returned %d", response.StatusCode)
	}
	return nil
}
