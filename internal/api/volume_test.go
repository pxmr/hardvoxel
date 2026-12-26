package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/pxmr/hardvoxel/internal/config"
)

func TestApplyAndVolumeConflict(t *testing.T) {
	server := newTestServer(t)
	token := createToken(t, server, []string{"deploy", "read"})
	apply := func(project string, volumes []string) (int, []byte, string) {
		t.Helper()
		service := map[string]any{"image": "nginx"}
		if len(volumes) > 0 {
			service["volumes"] = volumes
		}
		body := map[string]any{
			"version": 1, "project": project,
			"services": map[string]any{"web": service},
		}
		status, data := request(t, http.MethodPost, server.api.URL+"/v1/projects/"+project+"/apply", body, token)
		if status != http.StatusAccepted {
			return status, data, ""
		}
		var result struct {
			DeploymentID string `json:"deployment_id"`
		}
		if err := json.Unmarshal(data, &result); err != nil {
			t.Fatal(err)
		}
		waitDeployment(t, server, result.DeploymentID, token)
		return status, data, result.DeploymentID
	}

	if status, data, _ := apply("my-app", []string{"shared:/data"}); status != http.StatusAccepted {
		t.Fatalf("first apply status = %d: %s", status, data)
	}
	status, data, _ := apply("other-app", []string{"shared:/data"})
	if status != http.StatusConflict || errorMessage(t, data) != `volume "shared" is already used by project "my-app"` {
		t.Fatalf("conflicting apply status = %d: %s", status, data)
	}

	if status, data := request(t, http.MethodPost, server.api.URL+"/v1/projects/my-app/stop", nil, token); status != http.StatusOK {
		t.Fatalf("stop status = %d: %s", status, data)
	}
	status, data, _ = apply("other-app", []string{"shared:/data"})
	if status != http.StatusConflict {
		t.Fatalf("stopped project volume conflict status = %d: %s", status, data)
	}

	if status, data, _ := apply("my-app", nil); status != http.StatusAccepted {
		t.Fatalf("release apply status = %d: %s", status, data)
	}
	status, data, _ = apply("other-app", []string{"shared:/data"})
	if status != http.StatusAccepted {
		t.Fatalf("released volume apply status = %d: %s", status, data)
	}
}

func TestRollbackAndVolumeConflict(t *testing.T) {
	server := newTestServer(t)
	token := createToken(t, server, []string{"deploy", "read"})
	apply := func(project string, volumes []string) string {
		t.Helper()
		service := map[string]any{"image": "nginx"}
		if len(volumes) > 0 {
			service["volumes"] = volumes
		}
		body := map[string]any{
			"version": 1, "project": project,
			"services": map[string]any{"web": service},
		}
		status, data := request(t, http.MethodPost, server.api.URL+"/v1/projects/"+project+"/apply", body, token)
		if status != http.StatusAccepted {
			t.Fatalf("apply %s status = %d: %s", project, status, data)
		}
		var result struct {
			DeploymentID string `json:"deployment_id"`
		}
		if err := json.Unmarshal(data, &result); err != nil {
			t.Fatal(err)
		}
		waitDeployment(t, server, result.DeploymentID, token)
		return result.DeploymentID
	}

	first := apply("my-app", []string{"shared:/data"})
	apply("my-app", nil)
	apply("other-app", []string{"shared:/data"})
	status, data := request(t, http.MethodPost, server.api.URL+"/v1/projects/my-app/rollback",
		map[string]any{"deployment_id": first}, token)
	if status != http.StatusConflict || errorMessage(t, data) != `volume "shared" is already used by project "other-app"` {
		t.Fatalf("conflicting rollback status = %d: %s", status, data)
	}
}

func TestAdminVolumeRejectsSharedLegacyState(t *testing.T) {
	server := newTestServer(t)
	spec := func(project string) config.Config {
		return config.Config{
			Version: 1, Project: project,
			Services: map[string]config.Service{"web": {
				Image: "nginx", Volumes: []string{"shared:/data"},
				Restart: "unless-stopped", Strategy: "recreate",
			}},
		}
	}
	for _, project := range []string{"alpha", "beta"} {
		deployment, err := server.state.ApplyProject(project, spec(project))
		if err != nil {
			t.Fatal(err)
		}
		if err := server.state.SucceedDeployment(deployment.ID); err != nil {
			t.Fatal(err)
		}
	}
	status, data := request(t, http.MethodDelete, server.admin.URL+"/v1/admin/projects/alpha/volumes/shared", nil, "")
	if status != http.StatusConflict || errorMessage(t, data) != `volume "shared" is also used by project "beta"` {
		t.Fatalf("shared volume delete status = %d: %s", status, data)
	}
	if len(server.runtime.removed) != 0 {
		t.Fatalf("removed = %#v", server.runtime.removed)
	}
	status, data = request(t, http.MethodGet, server.admin.URL+"/v1/admin/projects/alpha/volumes/shared/backup", nil, "")
	if status != http.StatusConflict || errorMessage(t, data) != `volume "shared" is also used by project "beta"` {
		t.Fatalf("shared volume backup status = %d: %s", status, data)
	}
}

func errorMessage(t *testing.T, data []byte) string {
	t.Helper()
	var envelope struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatalf("invalid error body %q: %v", data, err)
	}
	return envelope.Error
}
