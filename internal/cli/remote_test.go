package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := RunWith(context.Background(), args, &out, &out,
		Dependencies{Exec: &fakeExec{}, SSH: &fakeSSH{}})
	return out.String(), err
}

func startAPITestServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	t.Setenv("HARDVOXEL_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	t.Setenv("HARDVOXEL_URL", server.URL)
	t.Setenv("HARDVOXEL_TOKEN", "hv_test_token")
	return server
}

func checkTestAuth(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("authorization") != "Bearer hv_test_token" {
		w.Header().Set("content-type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid token"}`))
		return false
	}
	return true
}

func TestRemoteUpAndUnchanged(t *testing.T) {
	configPath := writeLocalConfig(t, `{
	  "project": "my-app",
	  "services": {"web": {"image": "nginx:1.27-alpine", "domain": "app.example.com", "port": 80}}
	}`)
	var requests []string
	server := startAPITestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if !checkTestAuth(w, r) {
			return
		}
		requests = append(requests, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("content-type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/projects/my-app/apply":
			if r.URL.Query().Get("force") == "1" {
				_, _ = w.Write([]byte(`{"deployment_id":"dep-2","project":"my-app","status":"pending"}`))
				return
			}
			_, _ = w.Write([]byte(`{"deployment_id":"dep-1","project":"my-app","status":"pending"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/deployments/dep-1":
			_, _ = w.Write([]byte(`{"id":"dep-1","project":"my-app","status":"succeeded"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/deployments/dep-2":
			_, _ = w.Write([]byte(`{"id":"dep-2","project":"my-app","status":"succeeded"}`))
		default:
			http.NotFound(w, r)
		}
	})
	_ = server

	out, err := runCLI(t, "up", "--config", configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Deploying my-app") || !strings.Contains(out, "Deployed my-app") {
		t.Fatalf("output = %q", out)
	}

	out, err = runCLI(t, "up", "--config", configPath, "--force", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"status": "succeeded"`) {
		t.Fatalf("output = %q", out)
	}
	wantRequests := []string{
		"POST /v1/projects/my-app/apply",
		"GET /v1/deployments/dep-1",
		"POST /v1/projects/my-app/apply?force=1",
		"GET /v1/deployments/dep-2",
	}
	if strings.Join(requests, "\n") != strings.Join(wantRequests, "\n") {
		t.Fatalf("requests = %#v, want %#v", requests, wantRequests)
	}

	// Unchanged response returns without polling a deployment.
	configPath2 := writeLocalConfig(t, `{
	  "project": "my-app",
	  "services": {"web": {"image": "nginx", "domain": "app.example.com", "port": 80}}
	}`)
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !checkTestAuth(w, r) {
			return
		}
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`{"deployment_id":"dep-1","project":"my-app","status":"succeeded","unchanged":true}`))
	})
	out, err = runCLI(t, "up", "--config", configPath2, "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"unchanged": true`) {
		t.Fatalf("output = %q", out)
	}
}

func TestRemoteStatusDeploymentsLogsStopDown(t *testing.T) {
	var requests []string
	var logQuery string
	record := `{"project":"my-app","spec":{"version":1,"project":"my-app","services":{"web":{"image":"nginx","domain":"app.example.com","port":80,"strategy":"rolling"}}},"current_deployment_id":"dep-1"}`
	deployments := `{"deployments":[{"id":"dep-1","status":"succeeded","created_at":"2026-01-01T00:00:00Z"}]}`
	startAPITestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if !checkTestAuth(w, r) {
			return
		}
		requests = append(requests, r.Method+" "+r.URL.RequestURI())
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/projects/my-app":
			w.Header().Set("content-type", "application/json")
			_, _ = w.Write([]byte(record))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/projects/my-app/deployments":
			w.Header().Set("content-type", "application/json")
			_, _ = w.Write([]byte(deployments))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/projects/my-app/logs":
			logQuery = r.URL.RawQuery
			_, _ = w.Write([]byte("log line\n"))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/projects/my-app":
			w.Header().Set("content-type", "application/json")
			_, _ = w.Write([]byte(`{"removed":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/projects/my-app/stop":
			w.Header().Set("content-type", "application/json")
			_, _ = w.Write([]byte(`{"stopped":true}`))
		default:
			http.NotFound(w, r)
		}
	})

	out, err := runCLI(t, "status", "my-app")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"my-app", "dep-1", "web", "app.example.com"} {
		if !strings.Contains(out, want) {
			t.Fatalf("status output %q missing %q", out, want)
		}
	}

	out, err = runCLI(t, "status", "my-app", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"deployments"`) {
		t.Fatalf("json status output = %q", out)
	}

	out, err = runCLI(t, "deployments", "my-app")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "dep-1") || !strings.Contains(out, "succeeded") {
		t.Fatalf("deployments output = %q", out)
	}
	if _, err := runCLI(t, "deployments", "my-app", "--json"); err != nil {
		t.Fatal(err)
	}

	out, err = runCLI(t, "logs", "web", "--project", "my-app")
	if err != nil {
		t.Fatal(err)
	}
	if out != "log line\n" || logQuery != "follow=1&service=web" {
		t.Fatalf("logs output = %q, query = %q", out, logQuery)
	}
	if _, err := runCLI(t, "logs", "web", "--project", "my-app", "--no-follow"); err != nil {
		t.Fatal(err)
	}
	if logQuery != "service=web" {
		t.Fatalf("no-follow query = %q", logQuery)
	}

	out, err = runCLI(t, "down", "my-app")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "removed its containers") {
		t.Fatalf("down output = %q", out)
	}
	if _, err := runCLI(t, "down", "my-app", "--json"); err != nil {
		t.Fatal(err)
	}

	out, err = runCLI(t, "stop", "my-app")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Stopped my-app") {
		t.Fatalf("stop output = %q", out)
	}
	if _, err := runCLI(t, "stop", "my-app", "--json"); err != nil {
		t.Fatal(err)
	}
	if len(requests) == 0 {
		t.Fatal("no remote requests recorded")
	}
}

func TestRemoteRollbackAndErrors(t *testing.T) {
	var requests []string
	startAPITestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if !checkTestAuth(w, r) {
			return
		}
		requests = append(requests, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("content-type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/projects/my-app/rollback":
			var body struct {
				DeploymentID string `json:"deployment_id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.DeploymentID == "bad" {
				_, _ = w.Write([]byte(`{"deployment_id":"dep-fail"}`))
				return
			}
			_, _ = w.Write([]byte(`{"deployment_id":"dep-2"}`))
		case r.URL.Path == "/v1/deployments/dep-2":
			_, _ = w.Write([]byte(`{"id":"dep-2","project":"my-app","status":"succeeded"}`))
		case r.URL.Path == "/v1/deployments/dep-fail":
			_, _ = w.Write([]byte(`{"id":"dep-fail","project":"my-app","status":"failed","error":"boom"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/projects/my-app":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid token"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/projects/my-app/logs":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"service not found"}`))
		default:
			http.NotFound(w, r)
		}
	})

	out, err := runCLI(t, "rollback", "dep-1", "--project", "my-app")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Rolled back my-app") {
		t.Fatalf("rollback output = %q", out)
	}
	if _, err := runCLI(t, "rollback", "bad", "--project", "my-app"); err == nil || err.Error() != "boom" {
		t.Fatalf("failed rollback error = %v", err)
	}
	if _, err := runCLI(t, "status", "my-app"); err == nil || !strings.Contains(err.Error(), "invalid token") {
		t.Fatalf("status error = %v", err)
	}
	if _, err := runCLI(t, "logs", "web", "--project", "my-app"); err == nil || !strings.Contains(err.Error(), "service not found") {
		t.Fatalf("logs error = %v", err)
	}
	if len(requests) == 0 {
		t.Fatal("no remote requests recorded")
	}
}

func startAdminTestServer(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "admin.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: handler}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		_ = server.Close()
		_ = os.Remove(socket)
	})
	return socket
}

func TestRemoteAccessLogsAndMetrics(t *testing.T) {
	var query string
	startAPITestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if !checkTestAuth(w, r) {
			return
		}
		switch r.URL.Path {
		case "/v1/projects/my-app/access-logs":
			query = r.URL.RawQuery
			w.Header().Set("content-type", "application/x-ndjson")
			_, _ = w.Write([]byte(`{"time":"2026-01-01T00:00:00Z","host":"app.example.com","method":"GET","path":"/","status":200,"duration_ms":12.5,"remote_ip":"203.0.113.4"}` + "\n"))
		case "/v1/projects/my-app/metrics":
			w.Header().Set("content-type", "application/json")
			_, _ = w.Write([]byte(`{"project":"my-app","stopped":false,"current_deployment_id":"dep-1","deployment_count":2,"deployment_statuses":{"succeeded":2},"containers":[{"service":"web","name":"hv-my-app-web-1","cpu_percent":"1.5%","memory_usage":"10MiB / 1GiB","net_io":"1kB / 2kB","block_io":"0B / 0B","pids":"3"}]}`))
		default:
			http.NotFound(w, r)
		}
	})
	out, err := runCLI(t, "access-logs", "--project", "my-app", "--no-follow", "--lines", "5")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "app.example.com") || !strings.Contains(out, "200") || query != "lines=5" {
		t.Fatalf("access logs output = %q, query = %q", out, query)
	}
	out, err = runCLI(t, "metrics", "my-app")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Project: my-app") || !strings.Contains(out, "1.5%") {
		t.Fatalf("metrics output = %q", out)
	}
}

func TestLocalAdminAndSecretCommands(t *testing.T) {
	expiring := time.Now().UTC().Add(5 * 24 * time.Hour).Format(time.RFC3339Nano)
	tokenList := map[string]any{"tokens": []map[string]any{
		{"id": "tok-1", "name": "laptop", "scopes": []string{"deploy", "read"}, "created_at": "2026-01-01T00:00:00Z", "expires_at": expiring},
		{"id": "tok-2", "name": "ci", "scopes": []string{"read"}, "created_at": "2026-01-01T00:00:00Z", "revoked_at": "2026-01-02T00:00:00Z"},
	}}
	audit := `{"events":[{"created_at":"2026-01-01T00:00:00Z","actor":"laptop","action":"deployment.apply","target":"my-app"}]}`
	socket := startAdminTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/tokens":
			_ = json.NewEncoder(w).Encode(tokenList)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/tokens":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["name"] != "ci" {
				http.Error(w, "bad name", http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"token":"hv_1_secret","name":"ci","scopes":["deploy"],"expires_at":null}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/admin/tokens/tok-1/rotate":
			_, _ = w.Write([]byte(`{"token":"hv_2_secret","name":"laptop","scopes":["deploy","read"],"expires_at":"2027-01-01T00:00:00Z"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/admin/tokens/tok-1":
			_, _ = w.Write([]byte(`{"revoked":"tok-1"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/audit":
			if r.URL.Query().Get("limit") != "5" {
				http.Error(w, "bad limit", http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(audit))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/admin/projects/my-app/volumes/data":
			_, _ = w.Write([]byte(`{"removed":true}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/admin/secrets/my-app":
			_, _ = w.Write([]byte(`{"secrets":[{"name":"db_password","updated_at":"2026-01-01T00:00:00Z"}]}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/admin/secrets/my-app/db_password":
			_, _ = w.Write([]byte(`{"removed":"db_password"}`))
		default:
			http.NotFound(w, r)
		}
	})

	out, err := runCLI(t, "admin", "token", "list", "--admin-socket", socket)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"tok-1", "laptop", "expiring", "tok-2", "revoked"} {
		if !strings.Contains(out, want) {
			t.Fatalf("token list output %q missing %q", out, want)
		}
	}
	if _, err := runCLI(t, "admin", "token", "list", "--admin-socket", socket, "--json"); err != nil {
		t.Fatal(err)
	}

	out, err = runCLI(t, "admin", "token", "create", "--name", "ci", "--scopes", "deploy",
		"--no-expiry", "--admin-socket", socket)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Token created") || !strings.Contains(out, "does not expire") {
		t.Fatalf("token create output = %q", out)
	}
	if _, err := runCLI(t, "admin", "token", "rotate", "tok-1", "--admin-socket", socket); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, "admin", "token", "revoke", "tok-1", "--admin-socket", socket); err != nil {
		t.Fatal(err)
	}
	out, err = runCLI(t, "admin", "audit", "--limit", "5", "--admin-socket", socket)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "deployment.apply") {
		t.Fatalf("audit output = %q", out)
	}
	out, err = runCLI(t, "admin", "volume", "rm", "data", "--project", "my-app", "--yes", "--admin-socket", socket)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Deleted volume data from my-app") {
		t.Fatalf("volume output = %q", out)
	}
	out, err = runCLI(t, "secret", "list", "--project", "my-app", "--admin-socket", socket)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "db_password") {
		t.Fatalf("secret list output = %q", out)
	}
	out, err = runCLI(t, "secret", "rm", "db_password", "--project", "my-app", "--admin-socket", socket)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Removed db_password from my-app") {
		t.Fatalf("secret rm output = %q", out)
	}
}
