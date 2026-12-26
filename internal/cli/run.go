package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/pxmr/hardvoxel/internal/config"
	"github.com/pxmr/hardvoxel/internal/installer"
	"github.com/pxmr/hardvoxel/internal/version"
)

// Run executes the CLI with the host process dependencies.
func Run(ctx context.Context, args []string, out, errOut io.Writer) error {
	return RunWith(ctx, args, out, errOut, DefaultDependencies())
}

// RunWith executes the CLI with explicit process dependencies.
func RunWith(ctx context.Context, args []string, out, errOut io.Writer, deps Dependencies) error {
	if len(args) > 0 && args[0] == "system" {
		return installer.RunCLI(ctx, args[1:], out, errOut)
	}
	flags, positional, err := ParseArgs(args)
	if err != nil {
		return err
	}
	if flags.Version {
		fmt.Fprintln(out, version.Version)
		return nil
	}
	if flags.Help || len(positional) == 0 {
		fmt.Fprint(out, helpText())
		return nil
	}

	commandName := positional[0]
	rest := positional[1:]
	if commandName == "help" {
		fmt.Fprint(out, helpText())
		return nil
	}
	if commandName == "version" {
		fmt.Fprintln(out, version.Version)
		return nil
	}

	switch commandName {
	case "login":
		return login(ctx, rest, flags, out)
	case "init":
		return initCommand(rest, flags, out)
	case "up":
		return up(ctx, flags, out, deps)
	case "status":
		return status(ctx, rest, flags, out, deps)
	case "deployments":
		return deployments(ctx, rest, flags, out, deps)
	case "logs":
		return logs(ctx, rest, flags, out, deps)
	case "access-logs":
		return accessLogs(ctx, rest, flags, out, deps)
	case "metrics":
		return metrics(ctx, rest, flags, out, deps)
	case "down":
		return down(ctx, rest, flags, out, deps)
	case "stop":
		return stop(ctx, rest, flags, out, deps)
	case "rollback":
		return rollback(ctx, rest, flags, out, deps)
	case "preview":
		return previewCommand(ctx, rest, flags, out, deps)
	case "server":
		return serverCommand(rest, flags, out)
	case "admin":
		return adminCommand(ctx, rest, flags, out, deps)
	case "secret":
		return secretCommand(ctx, rest, flags, out, deps)
	case "backup":
		return backupCommand(ctx, flags, out)
	case "restore":
		return restoreCommand(ctx, flags, out)
	case "control-host":
		return controlHostCommand(ctx, flags, out)
	default:
		return fmt.Errorf("unknown command %q. Run \"hardvoxel help\"", commandName)
	}
}

func helpText() string {
	return `hardvoxel — single-server container platform

Usage:
  hardvoxel login <url> [--server <name>] [--ssh <user@host>]
  hardvoxel init [project] [--config <file>] [--force]
  hardvoxel up [--config <file>] [--env <name>] [--server <name>] [--force] [--json]
  hardvoxel status [project] [--server <name>] [--json]
  hardvoxel deployments [project] [--server <name>] [--json]
  hardvoxel logs <service> [--project <name>] [--no-follow] [--server <name>]
  hardvoxel access-logs [project] [--lines <n>] [--no-follow] [--json]
  hardvoxel metrics [project] [--json]
  hardvoxel down [project] [--server <name>] [--json]
  hardvoxel stop [project] [--server <name>] [--json]
  hardvoxel rollback <deployment-id> [--project <name>] [--server <name>] [--json]
  hardvoxel preview <deployment-id> [--ttl <duration>] [--project <name>] [--json]
  hardvoxel preview list [project] [--project <name>] [--json]
  hardvoxel preview rm <preview> [--project <name>] [--json]
  hardvoxel server list|use|remove
  hardvoxel admin token create --name <name> [--scopes deploy,read] [--no-expiry]
  hardvoxel admin token rotate <id> [--no-expiry]
  hardvoxel admin token list
  hardvoxel admin token revoke <id>
  hardvoxel admin audit [--limit 100]
  hardvoxel admin volume rm <name> --project <name> --yes
  hardvoxel admin volume backup <name> --project <name> --to <file>
  hardvoxel admin volume restore <name> --project <name> --from <file> --yes
  hardvoxel secret set <name> [--project <name>] [--ssh <target>]
  hardvoxel secret rotate <name> [--restart] [--project <name>] [--ssh <target>]
  hardvoxel secret list [--project <name>] [--ssh <target>]
  hardvoxel secret rm <name> [--project <name>] [--ssh <target>]
  hardvoxel backup --state <path> --to <path> [--include-secrets --secrets <dir>]
  hardvoxel restore --from <archive> --state <path> --secrets <dir> --yes
  hardvoxel help
  hardvoxel version

Options:
  -c, --config <file>       Config file for up (default: hardvoxel.json)
  --server <name>           Saved server to use
  --json                    Machine-readable output
  --project <name>          Project for logs/status
  --force                   Redeploy even when the spec is unchanged
  --env <name>              Apply an environment overlay from hardvoxel.json
  --restart                 Restart the project after rotating a secret
  --follow / --no-follow    Follow logs (default: follow)
  --lines <n>               Access log lines to tail (default: 100)
  --ssh <target>            SSH target for admin and secret commands
  --admin-socket <path>     Local admin socket (default: ` + defaultAdminSocket + `)
  --token-stdin             Read the login token from stdin
  --to <file>               Backup destination file
  --from <file>             Restore source file
  --ttl <duration>          Preview lifetime (default: 24h)
  --include-secrets         Include secrets in an encrypted backup archive
  --secrets <dir>           Secrets directory for backup/restore
  --passphrase-file <file>  Read backup passphrase from a file
  -h, --help                Show this message
  --version                 Show the version

Targets:
  With no configured server, commands use an embedded local node in .hardvoxel/.
  Use "hardvoxel server use local" to switch back to local development.
`
}

func login(ctx context.Context, args []string, flags Flags, out io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: hardvoxel login <url>")
	}
	normalized, err := NormalizeURL(args[0])
	if err != nil {
		return err
	}

	var token string
	if flags.TokenStdin {
		value, err := ReadStdin()
		if err != nil {
			return err
		}
		token = strings.TrimSpace(value)
	} else {
		value, err := PromptHidden("Token: ", false)
		if err != nil {
			return err
		}
		token = strings.TrimSpace(value)
	}
	if token == "" {
		return fmt.Errorf("a token is required")
	}

	server := Server{URL: normalized, Token: token, SSH: flags.SSH}
	client := NewAPIClient(server)
	if _, err := client.Do(ctx, http.MethodGet, "/v1/projects", nil); err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusUnauthorized {
			return fmt.Errorf("the token was rejected; create one with hardvoxel admin token create")
		}
		if !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden {
			return err
		}
	}

	name := flags.Server
	if name == "" {
		name = "default"
	}
	saved, err := ReadClientConfig()
	if err != nil {
		return err
	}
	existing := saved.Servers[name]
	if server.SSH == "" {
		server.SSH = existing.SSH
	}
	saved.Servers[name] = server
	saved.Default = name
	if err := WriteClientConfig(saved); err != nil {
		return err
	}

	if flags.JSON {
		return printJSON(out, map[string]string{"server": name, "url": normalized})
	}
	fmt.Fprintf(out, "Saved %q → %s\n", name, normalized)
	fmt.Fprintf(out, "Config: %s\n", ConfigPath())
	return nil
}

func up(ctx context.Context, flags Flags, out io.Writer, deps Dependencies) error {
	target, err := resolveTarget(flags)
	if err != nil {
		return err
	}
	cwd, _ := os.Getwd()
	spec, err := config.Load(cwd, flags.Config, config.Options{Capabilities: configCapabilities(target), Environment: flags.Environment})
	if err != nil {
		return err
	}
	client, err := openClient(target, flags, deps)
	if err != nil {
		return err
	}
	defer client.Close()
	path := "/v1/projects/" + url.PathEscape(spec.Project) + "/apply"
	if flags.Force {
		path += "?force=1"
	}
	data, err := client.Do(ctx, http.MethodPost, path, spec)
	if err != nil {
		return err
	}
	var applied struct {
		DeploymentID string `json:"deployment_id"`
		Unchanged    bool   `json:"unchanged"`
	}
	if err := json.Unmarshal(data, &applied); err != nil {
		return err
	}
	if applied.Unchanged {
		if flags.JSON {
			return printRawJSON(out, data)
		}
		fmt.Fprintf(out, "Unchanged %s\n", spec.Project)
		return nil
	}
	if !flags.JSON {
		fmt.Fprintf(out, "Deploying %s to %s\n", spec.Project, client.Server.URL)
	}
	return waitForDeployment(ctx, client, applied.DeploymentID, flags.JSON, "Deployed", out)
}

func status(ctx context.Context, args []string, flags Flags, out io.Writer, deps Dependencies) error {
	project, err := projectName(flags, first(args))
	if err != nil {
		return err
	}
	client, err := apiFor(flags, deps)
	if err != nil {
		return err
	}
	defer client.Close()
	recordData, err := client.Do(ctx, http.MethodGet, "/v1/projects/"+url.PathEscape(project), nil)
	if err != nil {
		return err
	}
	deploymentsData, err := client.Do(ctx, http.MethodGet, "/v1/projects/"+url.PathEscape(project)+"/deployments", nil)
	if err != nil {
		return err
	}
	if flags.JSON {
		var record map[string]any
		if err := json.Unmarshal(recordData, &record); err != nil {
			return err
		}
		var deployments struct {
			Deployments []any `json:"deployments"`
		}
		if err := json.Unmarshal(deploymentsData, &deployments); err != nil {
			return err
		}
		record["deployments"] = deployments.Deployments
		return printJSON(out, record)
	}

	var record struct {
		Project             string        `json:"project"`
		Spec                config.Config `json:"spec"`
		StoppedAt           *string       `json:"stopped_at"`
		CurrentDeploymentID *string       `json:"current_deployment_id"`
	}
	if err := json.Unmarshal(recordData, &record); err != nil {
		return err
	}
	var deployments struct {
		Deployments []struct {
			ID        string  `json:"id"`
			Status    string  `json:"status"`
			CreatedAt string  `json:"created_at"`
			Error     *string `json:"error"`
		} `json:"deployments"`
	}
	if err := json.Unmarshal(deploymentsData, &deployments); err != nil {
		return err
	}
	fmt.Fprintf(out, "%s  %s\n", record.Project, client.Server.URL)
	if record.StoppedAt != nil {
		fmt.Fprintf(out, "  state       stopped  %s\n", *record.StoppedAt)
	}
	if record.CurrentDeploymentID == nil {
		fmt.Fprintln(out, "  current     none")
	} else {
		fmt.Fprintf(out, "  current     %s\n", *record.CurrentDeploymentID)
	}
	if len(deployments.Deployments) == 0 {
		fmt.Fprintln(out, "  deployment  none")
	} else {
		latest := deployments.Deployments[0]
		line := fmt.Sprintf("  deployment  %s  %s  %s", latest.ID, latest.Status, latest.CreatedAt)
		if latest.Error != nil {
			line += "  " + *latest.Error
		}
		fmt.Fprintln(out, line)
	}
	names := make([]string, 0, len(record.Spec.Services))
	for name := range record.Spec.Services {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		service := record.Spec.Services[name]
		domain := "-"
		if service.Domain != nil {
			domain = *service.Domain
		}
		fmt.Fprintf(out, "  service     %-12s %s  %s  %s\n",
			name, service.Image, domain, service.Strategy)
	}
	return nil
}

func deployments(ctx context.Context, args []string, flags Flags, out io.Writer, deps Dependencies) error {
	project, err := projectName(flags, first(args))
	if err != nil {
		return err
	}
	client, err := apiFor(flags, deps)
	if err != nil {
		return err
	}
	defer client.Close()
	data, err := client.Do(ctx, http.MethodGet, "/v1/projects/"+url.PathEscape(project)+"/deployments", nil)
	if err != nil {
		return err
	}
	if flags.JSON {
		return printRawJSON(out, data)
	}
	var result struct {
		Deployments []struct {
			ID        string `json:"id"`
			Status    string `json:"status"`
			CreatedAt string `json:"created_at"`
		} `json:"deployments"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return err
	}
	if len(result.Deployments) == 0 {
		fmt.Fprintf(out, "no deployments for %s\n", project)
		return nil
	}
	fmt.Fprintln(out, "ID                                    STATUS     CREATED")
	for _, deployment := range result.Deployments {
		fmt.Fprintf(out, "%s  %-9s  %s\n", deployment.ID, deployment.Status, deployment.CreatedAt)
	}
	return nil
}

func logs(ctx context.Context, args []string, flags Flags, out io.Writer, deps Dependencies) error {
	service := first(args)
	if service == "" {
		return fmt.Errorf("usage: hardvoxel logs <service>")
	}
	project, err := projectName(flags, "")
	if err != nil {
		return err
	}
	client, err := apiFor(flags, deps)
	if err != nil {
		return err
	}
	defer client.Close()
	query := url.Values{}
	query.Set("service", service)
	if flags.Follow {
		query.Set("follow", "1")
	}
	body, err := client.Stream(ctx, "/v1/projects/"+url.PathEscape(project)+"/logs?"+query.Encode())
	if err != nil {
		return err
	}
	defer body.Close()
	_, err = io.Copy(out, body)
	return err
}

func down(ctx context.Context, args []string, flags Flags, out io.Writer, deps Dependencies) error {
	project, err := projectName(flags, first(args))
	if err != nil {
		return err
	}
	client, err := apiFor(flags, deps)
	if err != nil {
		return err
	}
	defer client.Close()
	data, err := client.Do(ctx, http.MethodDelete, "/v1/projects/"+url.PathEscape(project), nil)
	if err != nil {
		return err
	}
	if flags.JSON {
		return printRawJSON(out, data)
	}
	fmt.Fprintf(out, "Stopped %s and removed its containers\n", project)
	return nil
}

func stop(ctx context.Context, args []string, flags Flags, out io.Writer, deps Dependencies) error {
	project, err := projectName(flags, first(args))
	if err != nil {
		return err
	}
	client, err := apiFor(flags, deps)
	if err != nil {
		return err
	}
	defer client.Close()
	data, err := client.Do(ctx, http.MethodPost, "/v1/projects/"+url.PathEscape(project)+"/stop", nil)
	if err != nil {
		return err
	}
	if flags.JSON {
		return printRawJSON(out, data)
	}
	fmt.Fprintf(out, "Stopped %s\n", project)
	return nil
}

func rollback(ctx context.Context, args []string, flags Flags, out io.Writer, deps Dependencies) error {
	deploymentID := first(args)
	if deploymentID == "" {
		return fmt.Errorf("usage: hardvoxel rollback <deployment-id>")
	}
	project, err := projectName(flags, "")
	if err != nil {
		return err
	}
	client, err := apiFor(flags, deps)
	if err != nil {
		return err
	}
	defer client.Close()
	data, err := client.Do(ctx, http.MethodPost, "/v1/projects/"+url.PathEscape(project)+"/rollback",
		map[string]string{"deployment_id": deploymentID})
	if err != nil {
		return err
	}
	var applied struct {
		DeploymentID string `json:"deployment_id"`
	}
	if err := json.Unmarshal(data, &applied); err != nil {
		return err
	}
	return waitForDeployment(ctx, client, applied.DeploymentID, flags.JSON, "Rolled back", out)
}

func waitForDeployment(ctx context.Context, client *APIClient, id string, jsonOutput bool, verb string, out io.Writer) error {
	deadline := time.Now().Add(15 * time.Minute)
	lastStatus := ""
	for {
		data, err := client.Do(ctx, http.MethodGet, "/v1/deployments/"+url.PathEscape(id), nil)
		if err != nil {
			return err
		}
		var deployment struct {
			Project string  `json:"project"`
			Status  string  `json:"status"`
			Error   *string `json:"error"`
		}
		if err := json.Unmarshal(data, &deployment); err != nil {
			return err
		}
		if deployment.Status != lastStatus {
			if !jsonOutput {
				fmt.Fprintf(out, "  %s\n", deployment.Status)
			}
			lastStatus = deployment.Status
		}
		if deployment.Status == "succeeded" {
			if jsonOutput {
				return printRawJSON(out, data)
			}
			fmt.Fprintf(out, "%s %s\n", verb, deployment.Project)
			return nil
		}
		if deployment.Status == "failed" {
			if jsonOutput {
				_ = printRawJSON(out, data)
			}
			if deployment.Error != nil {
				return errors.New(*deployment.Error)
			}
			return fmt.Errorf("deployment failed")
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("deployment timed out")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func serverCommand(args []string, flags Flags, out io.Writer) error {
	action := first(args)
	name := ""
	if len(args) > 1 {
		name = args[1]
	}
	saved, err := ReadClientConfig()
	if err != nil {
		return err
	}

	if action == "" || action == "list" {
		if flags.JSON {
			servers := map[string]map[string]any{
				"local": {"url": "embedded", "ssh": nil},
			}
			for key, server := range saved.Servers {
				entry := map[string]any{"url": server.URL}
				if server.SSH != "" {
					entry["ssh"] = server.SSH
				} else {
					entry["ssh"] = nil
				}
				servers[key] = entry
			}
			return printJSON(out, map[string]any{"default": saved.Default, "servers": servers})
		}
		localMarker := " "
		if saved.Default == "" || saved.Default == "local" {
			localMarker = "*"
		}
		fmt.Fprintf(out, "%s local  embedded node\n", localMarker)
		names := make([]string, 0, len(saved.Servers))
		for key := range saved.Servers {
			names = append(names, key)
		}
		sort.Strings(names)
		for _, key := range names {
			marker := " "
			if key == saved.Default {
				marker = "*"
			}
			fmt.Fprintf(out, "%s %s  %s\n", marker, key, saved.Servers[key].URL)
		}
		return nil
	}

	if action == "use" {
		if name == "" {
			return fmt.Errorf("usage: hardvoxel server use <name>")
		}
		if name != "local" {
			if _, ok := saved.Servers[name]; !ok {
				return fmt.Errorf("unknown server %q", name)
			}
		}
		saved.Default = name
		if err := WriteClientConfig(saved); err != nil {
			return err
		}
		fmt.Fprintf(out, "Using %q\n", name)
		return nil
	}

	if action == "remove" {
		if name == "" {
			return fmt.Errorf("usage: hardvoxel server remove <name>")
		}
		if name == "local" {
			return fmt.Errorf("cannot remove the built-in local target")
		}
		if _, ok := saved.Servers[name]; !ok {
			return fmt.Errorf("unknown server %q", name)
		}
		delete(saved.Servers, name)
		if saved.Default == name {
			saved.Default = ""
			for key := range saved.Servers {
				saved.Default = key
				break
			}
		}
		if err := WriteClientConfig(saved); err != nil {
			return err
		}
		fmt.Fprintf(out, "Removed %q\n", name)
		return nil
	}

	return fmt.Errorf("usage: hardvoxel server list|use|remove")
}

func projectName(flags Flags, argument string) (string, error) {
	if argument != "" {
		return argument, nil
	}
	if flags.Project != "" {
		return flags.Project, nil
	}
	cwd, _ := os.Getwd()
	spec, err := config.Load(cwd, flags.Config, config.Options{Capabilities: config.LocalCapabilities, Environment: flags.Environment})
	if err != nil {
		return "", err
	}
	return spec.Project, nil
}

func first(values []string) string {
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

func printJSON(out io.Writer, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, string(data))
	return err
}

func printRawJSON(out io.Writer, data []byte) error {
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		_, writeErr := out.Write(data)
		return writeErr
	}
	return printJSON(out, value)
}
