package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pxmr/hardvoxel/internal/command"
	"github.com/pxmr/hardvoxel/internal/config"
)

func adminCommand(ctx context.Context, args []string, flags Flags, out io.Writer, deps Dependencies) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: hardvoxel admin token|audit|volume")
	}
	section := args[0]
	action := ""
	if len(args) > 1 {
		action = args[1]
	}
	rest := []string{}
	if len(args) > 2 {
		rest = args[2:]
	}

	ssh, err := sshTarget(flags)
	if err != nil {
		return err
	}
	hasLocal := fileExists(flags.AdminSocket)

	remote := []string{"admin", section, action}
	switch section {
	case "audit":
		remote = []string{"admin", "audit", "--limit", strconv.Itoa(flags.Limit)}
		appendJSONFlag(&remote, flags.JSON)
	case "token":
		switch action {
		case "create":
			if flags.Name == "" {
				return fmt.Errorf("--name is required")
			}
			remote = append(remote, "--name", flags.Name, "--scopes", flags.Scopes)
			appendExpiryFlags(&remote, flags)
		case "rotate":
			if len(rest) == 0 {
				return fmt.Errorf("usage: hardvoxel admin token rotate <id>")
			}
			remote = append(remote, rest[0])
			appendExpiryFlags(&remote, flags)
		case "revoke":
			if len(rest) == 0 {
				return fmt.Errorf("usage: hardvoxel admin token revoke <id>")
			}
			remote = append(remote, rest[0])
		case "list":
		default:
			return fmt.Errorf("usage: hardvoxel admin token create|rotate|list|revoke")
		}
		appendJSONFlag(&remote, flags.JSON)
	case "volume":
		if action != "rm" && action != "backup" && action != "restore" {
			return fmt.Errorf("usage: hardvoxel admin volume rm|backup|restore <name> --project <name>")
		}
		if len(rest) == 0 {
			return fmt.Errorf("usage: hardvoxel admin volume %s <name> --project <name>", action)
		}
		if flags.Project == "" {
			return fmt.Errorf("--project is required")
		}
		switch action {
		case "rm":
			if !flags.Yes {
				return fmt.Errorf("--yes is required to delete a volume")
			}
			remote = append(remote, rest[0], "--project", flags.Project, "--yes")
		case "backup":
			if flags.To == "" {
				return fmt.Errorf("--to is required for volume backup")
			}
			remote = append(remote, rest[0], "--project", flags.Project, "--to", flags.To)
		case "restore":
			if flags.From == "" {
				return fmt.Errorf("--from is required for volume restore")
			}
			if !flags.Yes {
				return fmt.Errorf("--yes is required to restore a volume")
			}
			remote = append(remote, rest[0], "--project", flags.Project, "--from", flags.From, "--yes")
		}
		appendJSONFlag(&remote, flags.JSON)
	default:
		return fmt.Errorf("usage: hardvoxel admin token|audit|volume")
	}

	if ssh != "" && !hasLocal {
		sshRunner := deps.SSH
		if sshRunner == nil {
			sshRunner = command.SSH{}
		}
		remoteCommand := append([]string{"hardvoxel"}, remote...)
		if err := sshRunner.Run(ctx, ssh, remoteCommand, nil, out, os.Stderr); err != nil {
			return fmt.Errorf("remote admin command failed: %w", err)
		}
		return nil
	}
	client, cleanup, err := openAdminClient(flags, deps, "admin")
	if err != nil {
		return err
	}
	defer cleanup()
	switch section {
	case "audit":
		data, err := client.Do(ctx, http.MethodGet, "/v1/admin/audit?limit="+strconv.Itoa(flags.Limit), nil)
		if err != nil {
			return err
		}
		if flags.JSON {
			return printRawJSON(out, data)
		}
		var result struct {
			Events []struct {
				CreatedAt string  `json:"created_at"`
				Actor     *string `json:"actor"`
				Action    string  `json:"action"`
				Target    *string `json:"target"`
			} `json:"events"`
		}
		if err := json.Unmarshal(data, &result); err != nil {
			return err
		}
		fmt.Fprintln(out, "CREATED                     ACTOR         ACTION                 TARGET")
		for _, event := range result.Events {
			actor := "-"
			if event.Actor != nil {
				actor = *event.Actor
			}
			target := "-"
			if event.Target != nil {
				target = *event.Target
			}
			fmt.Fprintf(out, "%s  %-12s %-22s %s\n", event.CreatedAt, actor, event.Action, target)
		}
		return nil
	case "token":
		return adminToken(ctx, client, action, rest, flags, out)
	case "volume":
		base := "/v1/admin/projects/" + url.PathEscape(flags.Project) + "/volumes/" + url.PathEscape(rest[0])
		switch action {
		case "rm":
			data, err := client.Do(ctx, http.MethodDelete, base, nil)
			if err != nil {
				return err
			}
			if flags.JSON {
				return printRawJSON(out, data)
			}
			fmt.Fprintf(out, "Deleted volume %s from %s\n", rest[0], flags.Project)
			return nil
		case "backup":
			body, err := client.Stream(ctx, base+"/backup")
			if err != nil {
				return err
			}
			defer body.Close()
			directory := filepath.Dir(flags.To)
			temporary, err := os.CreateTemp(directory, ".hardvoxel-volume-*.tar")
			if err != nil {
				return err
			}
			temporaryPath := temporary.Name()
			removeTemporary := true
			defer func() {
				if removeTemporary {
					_ = os.Remove(temporaryPath)
				}
			}()
			if err := temporary.Chmod(0o600); err != nil {
				_ = temporary.Close()
				return err
			}
			if _, err := io.Copy(temporary, body); err != nil {
				_ = temporary.Close()
				return err
			}
			if err := temporary.Close(); err != nil {
				return err
			}
			if err := os.Rename(temporaryPath, flags.To); err != nil {
				return err
			}
			removeTemporary = false
			if flags.JSON {
				return printJSON(out, map[string]string{"project": flags.Project, "name": rest[0], "file": flags.To})
			}
			fmt.Fprintf(out, "Backed up volume %s from %s to %s\n", rest[0], flags.Project, flags.To)
			return nil
		case "restore":
			file, err := os.Open(flags.From)
			if err != nil {
				return err
			}
			defer file.Close()
			data, err := client.Upload(ctx, http.MethodPost, base+"/restore?yes=1", "application/x-tar", file)
			if err != nil {
				return err
			}
			if flags.JSON {
				return printRawJSON(out, data)
			}
			fmt.Fprintf(out, "Restored volume %s for %s from %s\n", rest[0], flags.Project, flags.From)
			return nil
		}
	}
	return nil
}

func adminToken(ctx context.Context, client *AdminClient, action string, rest []string, flags Flags, out io.Writer) error {
	switch action {
	case "create":
		if flags.Name == "" {
			return fmt.Errorf("--name is required")
		}
		scopes, err := parseScopes(flags.Scopes)
		if err != nil {
			return err
		}
		data, err := client.Do(ctx, http.MethodPost, "/v1/admin/tokens", map[string]any{
			"name": flags.Name, "scopes": scopes, "expires_in_days": flags.ExpiresInDays,
		})
		if err != nil {
			return err
		}
		return printTokenResponse(out, data, flags.JSON, "created")
	case "rotate":
		if len(rest) == 0 {
			return fmt.Errorf("usage: hardvoxel admin token rotate <id>")
		}
		data, err := client.Do(ctx, http.MethodPost,
			"/v1/admin/tokens/"+url.PathEscape(rest[0])+"/rotate",
			map[string]any{"expires_in_days": flags.ExpiresInDays})
		if err != nil {
			return err
		}
		return printTokenResponse(out, data, flags.JSON, "rotated")
	case "list":
		data, err := client.Do(ctx, http.MethodGet, "/v1/admin/tokens", nil)
		if err != nil {
			return err
		}
		if flags.JSON {
			return printRawJSON(out, data)
		}
		var result struct {
			Tokens []tokenView `json:"tokens"`
		}
		if err := json.Unmarshal(data, &result); err != nil {
			return err
		}
		fmt.Fprintln(out, "ID                NAME                 SCOPES          EXPIRES     STATUS         LAST USED")
		for _, token := range result.Tokens {
			expires := "never"
			if token.ExpiresRaw != nil {
				if parsed, err := time.Parse(time.RFC3339Nano, *token.ExpiresRaw); err == nil {
					expires = parsed.Format("2006-01-02")
				} else {
					expires = *token.ExpiresRaw
				}
			}
			fmt.Fprintf(out, "%s  %-20s %-15s %-11s %-14s %s\n",
				token.ID, token.Name, strings.Join(token.Scopes, ","), expires,
				token.Status(), token.LastUsedLabel())
		}
		var expiring []string
		for _, token := range result.Tokens {
			if token.Status() == "expiring" {
				expiring = append(expiring, token.Name)
			}
		}
		if len(expiring) > 0 {
			fmt.Fprintf(out, "\nwarning: %s. Run \"hardvoxel admin token rotate <id>\".\n",
				strings.Join(expiring, ", "))
		}
		return nil
	case "revoke":
		if len(rest) == 0 {
			return fmt.Errorf("usage: hardvoxel admin token revoke <id>")
		}
		data, err := client.Do(ctx, http.MethodDelete, "/v1/admin/tokens/"+url.PathEscape(rest[0]), nil)
		if err != nil {
			return err
		}
		if flags.JSON {
			return printRawJSON(out, data)
		}
		fmt.Fprintf(out, "Revoked %s\n", rest[0])
		return nil
	default:
		return fmt.Errorf("usage: hardvoxel admin token create|rotate|list|revoke")
	}
}

type tokenResponse struct {
	Token     string   `json:"token"`
	Name      string   `json:"name"`
	Scopes    []string `json:"scopes"`
	ExpiresAt *string  `json:"expires_at"`
}

func printTokenResponse(out io.Writer, data []byte, jsonOutput bool, verb string) error {
	if jsonOutput {
		return printRawJSON(out, data)
	}
	var response tokenResponse
	if err := json.Unmarshal(data, &response); err != nil {
		return err
	}
	fmt.Fprintf(out, "Token %s: %s\n", verb, response.Token)
	fmt.Fprintf(out, "Name:   %s\n", response.Name)
	fmt.Fprintf(out, "Scopes: %s\n", strings.Join(response.Scopes, ", "))
	expires := "never"
	if response.ExpiresAt != nil {
		expires = *response.ExpiresAt
	}
	fmt.Fprintf(out, "Expires: %s\n", expires)
	fmt.Fprintln(out, "Store it now; it is shown once.")
	if response.ExpiresAt == nil {
		fmt.Fprintln(out, "warning: this token does not expire")
	}
	return nil
}

type tokenView struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Scopes     []string `json:"scopes"`
	CreatedAt  string   `json:"created_at"`
	LastUsedAt *string  `json:"last_used_at"`
	ExpiresRaw *string  `json:"expires_at"`
	RevokedAt  *string  `json:"revoked_at"`
}

func (t tokenView) Status() string {
	if t.RevokedAt != nil {
		return "revoked"
	}
	if t.ExpiresRaw == nil {
		return "never"
	}
	expiry, err := time.Parse(time.RFC3339Nano, *t.ExpiresRaw)
	if err != nil {
		return "unknown"
	}
	remaining := time.Until(expiry)
	if remaining <= 0 {
		return "expired"
	}
	days := int(remaining.Hours()/24) + 1
	if days <= 14 {
		return "expiring"
	}
	return "active"
}

func (t tokenView) LastUsedLabel() string {
	if t.LastUsedAt == nil {
		return "-"
	}
	return *t.LastUsedAt
}

func secretCommand(ctx context.Context, args []string, flags Flags, out io.Writer, deps Dependencies) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: hardvoxel secret set|list|rm")
	}
	action := args[0]
	if action != "set" && action != "list" && action != "rm" && action != "rotate" {
		return fmt.Errorf("usage: hardvoxel secret set|rotate|list|rm")
	}
	hasLocal := fileExists(flags.AdminSocket)
	ssh, err := sshTarget(flags)
	if err != nil {
		return err
	}
	project := flags.Project
	if project == "" {
		cwd, _ := os.Getwd()
		spec, err := config.Load(cwd, flags.Config, config.Options{Capabilities: config.LocalCapabilities, Environment: flags.Environment})
		if err != nil {
			return err
		}
		project = spec.Project
	}
	if !hasLocal && ssh == "" {
		server, err := resolveTarget(flags)
		if err != nil {
			return err
		}
		if !server.Local {
			return fmt.Errorf("secret commands need the local admin socket at %s or --ssh <target>", flags.AdminSocket)
		}
	}
	if !hasLocal && ssh != "" {
		sshRunner := deps.SSH
		if sshRunner == nil {
			sshRunner = command.SSH{}
		}
		remote := []string{"hardvoxel", "secret", action}
		var stdin io.Reader
		switch action {
		case "set":
			if len(args) < 2 {
				return fmt.Errorf("usage: hardvoxel secret set <name>")
			}
			value, err := PromptHidden("Secret "+args[1]+": ", true)
			if err != nil {
				return err
			}
			if value == "" {
				return fmt.Errorf("secret value is required")
			}
			remote = append(remote, args[1])
			stdin = strings.NewReader(value)
		case "rm":
			if len(args) < 2 {
				return fmt.Errorf("usage: hardvoxel secret rm <name>")
			}
			remote = append(remote, args[1])
		case "rotate":
			if len(args) < 2 {
				return fmt.Errorf("usage: hardvoxel secret rotate <name>")
			}
			value, err := PromptHidden("New secret "+args[1]+": ", true)
			if err != nil {
				return err
			}
			if value == "" {
				return fmt.Errorf("secret value is required")
			}
			remote = append(remote, args[1])
			if flags.Restart {
				remote = append(remote, "--restart")
			}
			stdin = strings.NewReader(value)
		}
		remote = append(remote, "--project", project)
		appendJSONFlag(&remote, flags.JSON)
		if err := sshRunner.Run(ctx, ssh, remote, stdin, out, os.Stderr); err != nil {
			return fmt.Errorf("remote secret command failed: %w", err)
		}
		return nil
	}
	client, cleanup, err := openAdminClient(flags, deps, "secret")
	if err != nil {
		return err
	}
	defer cleanup()
	base := "/v1/admin/secrets/" + url.PathEscape(project)

	switch action {
	case "set":
		if len(args) < 2 {
			return fmt.Errorf("usage: hardvoxel secret set <name>")
		}
		value, err := PromptHidden("Secret "+args[1]+": ", true)
		if err != nil {
			return err
		}
		if value == "" {
			return fmt.Errorf("secret value is required")
		}
		data, err := client.Do(ctx, http.MethodPut, base+"/"+url.PathEscape(args[1]), map[string]string{"value": value})
		if err != nil {
			return err
		}
		if flags.JSON {
			return printRawJSON(out, data)
		}
		fmt.Fprintf(out, "Saved %s for %s\n", args[1], project)
		return nil
	case "list":
		data, err := client.Do(ctx, http.MethodGet, base, nil)
		if err != nil {
			return err
		}
		if flags.JSON {
			return printRawJSON(out, data)
		}
		var result struct {
			Secrets []struct {
				Name      string `json:"name"`
				UpdatedAt string `json:"updated_at"`
			} `json:"secrets"`
		}
		if err := json.Unmarshal(data, &result); err != nil {
			return err
		}
		if len(result.Secrets) == 0 {
			fmt.Fprintf(out, "no secrets for %s\n", project)
			return nil
		}
		fmt.Fprintln(out, "NAME                 UPDATED")
		for _, secret := range result.Secrets {
			fmt.Fprintf(out, "%-20s %s\n", secret.Name, secret.UpdatedAt)
		}
		return nil
	case "rm":
		if len(args) < 2 {
			return fmt.Errorf("usage: hardvoxel secret rm <name>")
		}
		data, err := client.Do(ctx, http.MethodDelete, base+"/"+url.PathEscape(args[1]), nil)
		if err != nil {
			return err
		}
		if flags.JSON {
			return printRawJSON(out, data)
		}
		fmt.Fprintf(out, "Removed %s from %s\n", args[1], project)
		return nil
	case "rotate":
		if len(args) < 2 {
			return fmt.Errorf("usage: hardvoxel secret rotate <name>")
		}
		value, err := PromptHidden("New secret "+args[1]+": ", true)
		if err != nil {
			return err
		}
		if value == "" {
			return fmt.Errorf("secret value is required")
		}
		data, err := client.Do(ctx, http.MethodPost, base+"/"+url.PathEscape(args[1])+"/rotate",
			map[string]any{"value": value, "restart": flags.Restart})
		if err != nil {
			return err
		}
		if flags.JSON {
			return printRawJSON(out, data)
		}
		var result struct {
			DeploymentID string `json:"deployment_id"`
		}
		_ = json.Unmarshal(data, &result)
		fmt.Fprintf(out, "Rotated %s for %s\n", args[1], project)
		if result.DeploymentID != "" {
			fmt.Fprintf(out, "Restarting %s: %s\n", project, result.DeploymentID)
		}
		return nil
	default:
		return fmt.Errorf("usage: hardvoxel secret set|rotate|list|rm")
	}
}

func appendJSONFlag(args *[]string, enabled bool) {
	if enabled {
		*args = append(*args, "--json")
	}
}

func appendExpiryFlags(args *[]string, flags Flags) {
	if flags.ExpiresInDays == nil {
		*args = append(*args, "--no-expiry")
		return
	}
	*args = append(*args, "--expires-in-days", strconv.Itoa(*flags.ExpiresInDays))
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func sshTarget(flags Flags) (string, error) {
	if flags.SSH != "" {
		return flags.SSH, nil
	}
	saved, err := ReadClientConfig()
	if err != nil {
		return "", err
	}
	if server, ok := saved.Servers[saved.Default]; ok {
		return server.SSH, nil
	}
	return "", nil
}
