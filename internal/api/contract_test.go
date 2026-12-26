package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestPublicAPIContract(t *testing.T) {
	server := newTestServer(t)

	// Health is public, JSON, and carries the control-plane version.
	response := doContractRequest(t, http.MethodGet, server.api.URL+"/v1/health", nil, "")
	if response.status != http.StatusOK {
		t.Fatalf("health status = %d: %s", response.status, response.body)
	}
	checkJSONHeaders(t, response.header)
	var health map[string]string
	decodeContractJSON(t, response.body, &health)
	if len(health) != 2 || health["status"] != "ok" || health["version"] != "test" {
		t.Fatalf("health body = %#v", health)
	}

	// Authentication failures use the documented envelope and challenge header.
	response = doContractRequest(t, http.MethodGet, server.api.URL+"/v1/projects", nil, "")
	if response.status != http.StatusUnauthorized {
		t.Fatalf("missing token status = %d: %s", response.status, response.body)
	}
	if response.header.Get("WWW-Authenticate") != "Bearer" {
		t.Fatalf("WWW-Authenticate = %q", response.header.Get("WWW-Authenticate"))
	}
	checkJSONHeaders(t, response.header)
	checkErrorEnvelope(t, response.body)

	// Admin operations are local-only and never exposed on the HTTPS API.
	deployToken := createToken(t, server, []string{"deploy"})
	response = doContractRequest(t, http.MethodGet, server.api.URL+"/v1/admin/tokens", nil, deployToken)
	if response.status != http.StatusNotFound {
		t.Fatalf("public admin route status = %d: %s", response.status, response.body)
	}
	checkErrorEnvelope(t, response.body)

	// The deploy scope includes read access for deployment clients.
	response = doContractRequest(t, http.MethodGet, server.api.URL+"/v1/projects", nil, deployToken)
	if response.status != http.StatusOK {
		t.Fatalf("deploy token GET /v1/projects status = %d: %s", response.status, response.body)
	}
	checkJSONHeaders(t, response.header)
	for _, path := range []string{
		"/v1/projects/missing",
		"/v1/deployments/missing",
		"/v1/projects/missing/logs?service=web",
	} {
		response = doContractRequest(t, http.MethodGet, server.api.URL+path, nil, deployToken)
		if response.status != http.StatusNotFound {
			t.Fatalf("deploy token GET %s status = %d: %s", path, response.status, response.body)
		}
		checkErrorEnvelope(t, response.body)
	}

	// Read tokens cannot perform deploy operations.
	readToken := createToken(t, server, []string{"read"})
	deployRequests := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/v1/projects/my-app/apply", map[string]any{
			"version": 1, "project": "my-app",
			"services": map[string]any{"web": map[string]any{"image": "nginx"}},
		}},
		{http.MethodPost, "/v1/projects/my-app/rollback", map[string]any{"deployment_id": "missing"}},
		{http.MethodPost, "/v1/projects/my-app/stop", nil},
		{http.MethodDelete, "/v1/projects/my-app", nil},
	}
	for _, request := range deployRequests {
		response = doContractRequest(t, request.method, server.api.URL+request.path, request.body, readToken)
		if response.status != http.StatusForbidden {
			t.Fatalf("read token %s %s status = %d: %s", request.method, request.path, response.status, response.body)
		}
		checkErrorEnvelope(t, response.body)
	}

	// Apply uses the documented request/response contract and rejects unknown fields.
	spec := map[string]any{
		"version": 1, "project": "my-app",
		"services": map[string]any{"web": map[string]any{"image": "nginx"}},
	}
	response = doContractRequest(t, http.MethodPost, server.api.URL+"/v1/projects/my-app/apply", spec, deployToken)
	if response.status != http.StatusAccepted {
		t.Fatalf("apply status = %d: %s", response.status, response.body)
	}
	checkJSONHeaders(t, response.header)
	var applied struct {
		DeploymentID string `json:"deployment_id"`
		Project      string `json:"project"`
		Status       string `json:"status"`
	}
	decodeContractJSON(t, response.body, &applied)
	if applied.DeploymentID == "" || applied.Project != "my-app" || applied.Status == "" {
		t.Fatalf("apply body = %#v", applied)
	}
	waitDeployment(t, server, applied.DeploymentID, deployToken)
	for _, path := range []string{
		"/v1/projects/my-app",
		"/v1/projects/my-app/deployments",
		"/v1/deployments/" + applied.DeploymentID,
	} {
		response = doContractRequest(t, http.MethodGet, server.api.URL+path, nil, deployToken)
		if response.status != http.StatusOK {
			t.Fatalf("GET %s status = %d: %s", path, response.status, response.body)
		}
		checkJSONHeaders(t, response.header)
	}

	invalid := map[string]any{
		"version": 1, "project": "my-app",
		"services": map[string]any{"web": map[string]any{"image": "nginx", "unknown": true}},
	}
	response = doContractRequest(t, http.MethodPost, server.api.URL+"/v1/projects/my-app/apply", invalid, deployToken)
	if response.status != http.StatusBadRequest {
		t.Fatalf("invalid spec status = %d: %s", response.status, response.body)
	}
	checkJSONHeaders(t, response.header)
	checkErrorEnvelope(t, response.body)
	if !strings.Contains(string(response.body), "unknown field") {
		t.Fatalf("invalid spec error = %s", response.body)
	}
}

type contractResponse struct {
	status int
	header http.Header
	body   []byte
}

func doContractRequest(t *testing.T, method, url string, body any, token string) contractResponse {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	request, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		request.Header.Set("content-type", "application/json")
	}
	if token != "" {
		request.Header.Set("authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return contractResponse{status: response.StatusCode, header: response.Header.Clone(), body: data}
}

func checkJSONHeaders(t *testing.T, header http.Header) {
	t.Helper()
	if got := header.Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type = %q", got)
	}
	if got := header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}
	if got := header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q", got)
	}
}

func checkErrorEnvelope(t *testing.T, body []byte) {
	t.Helper()
	var envelope map[string]any
	decodeContractJSON(t, body, &envelope)
	if len(envelope) != 1 {
		t.Fatalf("error envelope = %#v", envelope)
	}
	message, ok := envelope["error"].(string)
	if !ok || message == "" {
		t.Fatalf("error envelope = %#v", envelope)
	}
}

func decodeContractJSON(t *testing.T, data []byte, target any) {
	t.Helper()
	if err := json.Unmarshal(data, target); err != nil {
		t.Fatalf("invalid JSON %q: %v", data, err)
	}
}
