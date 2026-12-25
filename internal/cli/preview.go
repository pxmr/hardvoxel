package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type previewResponse struct {
	Preview      string   `json:"preview"`
	Project      string   `json:"project"`
	DeploymentID string   `json:"deployment_id"`
	Hosts        []string `json:"hosts"`
	ExpiresAt    *string  `json:"expires_at"`
}

func previewCommand(ctx context.Context, args []string, flags Flags, out io.Writer, deps Dependencies) error {
	action := first(args)
	switch action {
	case "list":
		projectArg := ""
		if len(args) > 1 {
			projectArg = args[1]
		}
		project, err := projectName(flags, projectArg)
		if err != nil {
			return err
		}
		client, err := apiFor(flags, deps)
		if err != nil {
			return err
		}
		defer client.Close()
		data, err := client.Do(ctx, http.MethodGet, "/v1/projects/"+url.PathEscape(project)+"/previews", nil)
		if err != nil {
			return err
		}
		if flags.JSON {
			return printRawJSON(out, data)
		}
		var result struct {
			Previews []struct {
				Name      string   `json:"name"`
				Hosts     []string `json:"hosts"`
				ExpiresAt *string  `json:"expires_at"`
			} `json:"previews"`
		}
		if err := json.Unmarshal(data, &result); err != nil {
			return err
		}
		if len(result.Previews) == 0 {
			fmt.Fprintf(out, "no previews for %s\n", project)
			return nil
		}
		for _, preview := range result.Previews {
			expires := "never"
			if preview.ExpiresAt != nil {
				expires = *preview.ExpiresAt
			}
			fmt.Fprintf(out, "%s  %s  %s\n", preview.Name, strings.Join(preview.Hosts, ","), expires)
		}
		return nil
	case "rm":
		if len(args) < 2 {
			return fmt.Errorf("usage: hardvoxel preview rm <preview>")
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
		data, err := client.Do(ctx, http.MethodDelete,
			"/v1/projects/"+url.PathEscape(project)+"/previews/"+url.PathEscape(args[1]), nil)
		if err != nil {
			return err
		}
		if flags.JSON {
			return printRawJSON(out, data)
		}
		fmt.Fprintf(out, "Removed preview %s for %s\n", args[1], project)
		return nil
	case "":
		return fmt.Errorf("usage: hardvoxel preview <deployment-id> | list | rm <preview>")
	}

	deploymentID := action
	project, err := projectName(flags, "")
	if err != nil {
		return err
	}
	ttl, err := time.ParseDuration(flags.TTL)
	if err != nil || ttl <= 0 {
		return fmt.Errorf("--ttl must be a positive duration")
	}
	client, err := apiFor(flags, deps)
	if err != nil {
		return err
	}
	defer client.Close()
	data, err := client.Do(ctx, http.MethodPost, "/v1/projects/"+url.PathEscape(project)+"/previews",
		map[string]any{"deployment_id": deploymentID, "ttl_seconds": int(ttl.Seconds())})
	if err != nil {
		return err
	}
	var result previewResponse
	if err := json.Unmarshal(data, &result); err != nil {
		return err
	}
	if err := waitPreviewDeployment(ctx, client, result.DeploymentID); err != nil {
		return err
	}
	if flags.JSON {
		return printJSON(out, result)
	}
	fmt.Fprintf(out, "Preview %s for %s\n", result.Preview, project)
	for _, host := range result.Hosts {
		fmt.Fprintf(out, "Host: %s\n", host)
	}
	if result.ExpiresAt != nil {
		fmt.Fprintf(out, "Expires: %s\n", *result.ExpiresAt)
	}
	return nil
}

func waitPreviewDeployment(ctx context.Context, client *APIClient, id string) error {
	deadline := time.Now().Add(15 * time.Minute)
	for {
		data, err := client.Do(ctx, http.MethodGet, "/v1/deployments/"+url.PathEscape(id), nil)
		if err != nil {
			return err
		}
		var deployment struct {
			Status string  `json:"status"`
			Error  *string `json:"error"`
		}
		if err := json.Unmarshal(data, &deployment); err != nil {
			return err
		}
		if deployment.Status == "succeeded" {
			return nil
		}
		if deployment.Status == "failed" {
			if deployment.Error != nil {
				return fmt.Errorf("%s", *deployment.Error)
			}
			return fmt.Errorf("preview deployment failed")
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("preview deployment timed out")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
