package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pxmr/hardvoxel/internal/auth"
	"github.com/pxmr/hardvoxel/internal/config"
	"github.com/pxmr/hardvoxel/internal/deployer"
	"github.com/pxmr/hardvoxel/internal/runtime"
	"github.com/pxmr/hardvoxel/internal/secrets"
	"github.com/pxmr/hardvoxel/internal/state"
)

type fakeRuntime struct {
	removed    []string
	backupData []byte
	metrics    []runtime.ContainerMetric
}

func (f *fakeRuntime) ContainerStats(context.Context, string) ([]runtime.ContainerMetric, error) {
	return append([]runtime.ContainerMetric{}, f.metrics...), nil
}

func (f *fakeRuntime) BackupVolume(_ context.Context, _ string, w io.Writer) error {
	_, err := w.Write(f.backupData)
	return err
}

func (f *fakeRuntime) RestoreVolume(_ context.Context, _ string, r io.Reader) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	f.backupData = data
	return nil
}

func (f *fakeRuntime) Pull(context.Context, string) error          { return nil }
func (f *fakeRuntime) EnsureNetwork(context.Context, string) error { return nil }
func (f *fakeRuntime) RemoveNetwork(context.Context, string) error { return nil }
func (f *fakeRuntime) RemoveVolume(_ context.Context, name string) error {
	f.removed = append(f.removed, name)
	return nil
}
func (f *fakeRuntime) Create(context.Context, runtime.Container) (string, error) { return "id", nil }
func (f *fakeRuntime) Start(context.Context, string) error                       { return nil }
func (f *fakeRuntime) Stop(context.Context, string, int) error                   { return nil }
func (f *fakeRuntime) Remove(context.Context, string) error                      { return nil }
func (f *fakeRuntime) Inspect(context.Context, string) (*runtime.ContainerInfo, error) {
	running := true
	return &runtime.ContainerInfo{ID: "id", State: &runtime.ContainerState{Running: &running}}, nil
}
func (f *fakeRuntime) ListContainers(context.Context, string) ([]runtime.ContainerInfo, error) {
	return []runtime.ContainerInfo{}, nil
}
func (f *fakeRuntime) ImageDigest(context.Context, string) (string, error) { return "sha256:test", nil }
func (f *fakeRuntime) Logs(context.Context, string, bool, int) (*exec.Cmd, error) {
	return exec.Command("true"), nil
}

type testServer struct {
	api        *httptest.Server
	admin      *httptest.Server
	state      *state.Store
	runtime    *fakeRuntime
	dir        string
	apiHandler *Handler
}

func newTestServer(t *testing.T) *testServer {
	t.Helper()
	dir := t.TempDir()
	store, err := state.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })

	runtimeClient := &fakeRuntime{}
	deployerClient, err := deployer.New(deployer.Options{
		State: store, Runtime: runtimeClient,
		SecretRoot: filepath.Join(dir, "secrets"), SecretRunRoot: filepath.Join(dir, "run"),
		HealthCheck: func(context.Context, runtime.Interface, string, config.Service, string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	secretStore := secrets.NewStore(filepath.Join(dir, "secrets"))
	apiHandler := New(store, "test", false, deployerClient, runtimeClient, secretStore, "deploy.example.com", nil)
	adminHandler := New(store, "test", true, deployerClient, runtimeClient, secretStore, "deploy.example.com", nil)
	result := &testServer{api: httptest.NewServer(apiHandler), admin: httptest.NewServer(adminHandler), state: store, runtime: runtimeClient, dir: dir, apiHandler: apiHandler}
	t.Cleanup(func() { result.api.Close(); result.admin.Close() })
	return result
}

func request(t *testing.T, method, url string, body any, token string) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("content-type", "application/json")
	}
	if token != "" {
		req.Header.Set("authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(response.Body)
	return response.StatusCode, data
}

func createToken(t *testing.T, server *testServer, scopes []string) string {
	t.Helper()
	status, data := request(t, http.MethodPost, server.admin.URL+"/v1/admin/tokens",
		map[string]any{"name": "test", "scopes": scopes}, "")
	if status != http.StatusCreated {
		t.Fatalf("token status = %d: %s", status, data)
	}
	var result struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	return result.Token
}

func TestAccessLogsAndMetrics(t *testing.T) {
	server := newTestServer(t)
	token := createToken(t, server, []string{"read"})
	host := "app.example.com"
	port := 80
	spec := config.Config{
		Version: 1, Project: "my-app",
		Services: map[string]config.Service{"web": {
			Image: "nginx", Domain: &host, Port: &port, Restart: "unless-stopped", Strategy: "rolling",
		}},
	}
	deployment, err := server.state.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.state.SucceedDeployment(deployment.ID); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "access.log")
	logData := `{"ts":1700000000,"status":200,"duration":0.125,"size":42,"request":{"host":"app.example.com","method":"GET","uri":"/","remote_ip":"203.0.113.4"}}
{"ts":1700000001,"status":404,"duration":0.01,"size":0,"request":{"host":"other.example.com","method":"GET","uri":"/x","remote_ip":"203.0.113.5"}}
`
	if err := os.WriteFile(logPath, []byte(logData), 0o600); err != nil {
		t.Fatal(err)
	}
	server.apiHandler.AccessLogPath = logPath

	status, data := request(t, http.MethodGet, server.api.URL+"/v1/projects/my-app/access-logs?lines=10", nil, token)
	if status != http.StatusOK {
		t.Fatalf("access log status = %d: %s", status, data)
	}
	if !strings.Contains(string(data), `"path":"/"`) || !strings.Contains(string(data), `"host":"app.example.com"`) ||
		strings.Contains(string(data), "other.example.com") {
		t.Fatalf("access log body = %s", data)
	}

	server.runtime.metrics = []runtime.ContainerMetric{{
		ID: "cid", Name: "hv-my-app-web-1", Project: "my-app", Service: "web",
		CPUPercent: "1.5%", MemoryUsage: "10MiB / 1GiB", PIDs: "3",
	}}
	status, data = request(t, http.MethodGet, server.api.URL+"/v1/projects/my-app/metrics", nil, token)
	if status != http.StatusOK {
		t.Fatalf("metrics status = %d: %s", status, data)
	}
	if !strings.Contains(string(data), `"service":"web"`) || !strings.Contains(string(data), `"cpu_percent":"1.5%"`) {
		t.Fatalf("metrics body = %s", data)
	}
}

func TestHealthIsPublic(t *testing.T) {
	server := newTestServer(t)
	status, data := request(t, http.MethodGet, server.api.URL+"/v1/health", nil, "")
	if status != http.StatusOK {
		t.Fatalf("status = %d: %s", status, data)
	}
}

func TestTokenAuthAndScopes(t *testing.T) {
	server := newTestServer(t)
	token := createToken(t, server, []string{"read"})
	if status, _ := request(t, http.MethodGet, server.api.URL+"/v1/projects", nil, token); status != http.StatusOK {
		t.Fatalf("read status = %d", status)
	}
	if status, _ := request(t, http.MethodPost, server.api.URL+"/v1/projects/my-app/apply",
		map[string]any{"version": 1, "project": "my-app", "services": map[string]any{"web": map[string]any{"image": "nginx"}}}, token); status != http.StatusForbidden {
		t.Fatalf("apply status = %d", status)
	}
	if status, _ := request(t, http.MethodGet, server.api.URL+"/v1/projects", nil, ""); status != http.StatusUnauthorized {
		t.Fatalf("missing token status = %d", status)
	}
}

func TestApplyAndDomainConflict(t *testing.T) {
	server := newTestServer(t)
	token := createToken(t, server, []string{"deploy", "read"})
	spec := map[string]any{
		"version": 1, "project": "my-app",
		"services": map[string]any{"web": map[string]any{
			"image": "nginx", "domain": "app.example.com", "port": 80,
		}},
	}
	status, data := request(t, http.MethodPost, server.api.URL+"/v1/projects/my-app/apply", spec, token)
	if status != http.StatusAccepted {
		t.Fatalf("apply status = %d: %s", status, data)
	}
	time.Sleep(100 * time.Millisecond)

	other := map[string]any{
		"version": 1, "project": "other-app",
		"services": map[string]any{"web": map[string]any{
			"image": "nginx", "domain": "app.example.com", "port": 80,
		}},
	}
	status, data = request(t, http.MethodPost, server.api.URL+"/v1/projects/other-app/apply", other, token)
	if status != http.StatusConflict {
		t.Fatalf("conflict status = %d: %s", status, data)
	}
}

func TestConcurrentApplyDomainConflict(t *testing.T) {
	server := newTestServer(t)
	token := createToken(t, server, []string{"deploy", "read"})

	type result struct {
		status int
		body   []byte
		err    error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for _, project := range []string{"race-a", "race-b"} {
		project := project
		payload, err := json.Marshal(map[string]any{
			"version": 1, "project": project,
			"services": map[string]any{"web": map[string]any{
				"image": "nginx", "domain": "shared.example.com", "port": 80,
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			<-start
			req, err := http.NewRequest(http.MethodPost,
				server.api.URL+"/v1/projects/"+project+"/apply", bytes.NewReader(payload))
			if err != nil {
				results <- result{err: err}
				return
			}
			req.Header.Set("content-type", "application/json")
			req.Header.Set("authorization", "Bearer "+token)
			response, err := http.DefaultClient.Do(req)
			if err != nil {
				results <- result{err: err}
				return
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			results <- result{status: response.StatusCode, body: body, err: err}
		}()
	}
	close(start)

	statuses := map[int]int{}
	var acceptedBody []byte
	for i := 0; i < 2; i++ {
		res := <-results
		if res.err != nil {
			t.Fatal(res.err)
		}
		statuses[res.status]++
		if res.status == http.StatusAccepted {
			acceptedBody = res.body
		}
	}
	if statuses[http.StatusAccepted] != 1 || statuses[http.StatusConflict] != 1 {
		t.Fatalf("statuses = %#v", statuses)
	}
	var accepted struct {
		DeploymentID string `json:"deployment_id"`
	}
	if err := json.Unmarshal(acceptedBody, &accepted); err != nil {
		t.Fatal(err)
	}
	waitDeployment(t, server, accepted.DeploymentID, token)
}

func TestRollbackAndDomainConflict(t *testing.T) {
	server := newTestServer(t)
	token := createToken(t, server, []string{"deploy", "read"})
	spec := func(project, domain string) map[string]any {
		return map[string]any{
			"version": 1, "project": project,
			"services": map[string]any{"web": map[string]any{
				"image": "nginx", "domain": domain, "port": 80,
			}},
		}
	}
	apply := func(project, domain string) string {
		t.Helper()
		status, data := request(t, http.MethodPost, server.api.URL+"/v1/projects/"+project+"/apply", spec(project, domain), token)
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

	first := apply("my-app", "app.example.com")
	apply("my-app", "app2.example.com")

	status, data := request(t, http.MethodPost, server.api.URL+"/v1/projects/my-app/rollback",
		map[string]any{"deployment_id": first}, token)
	if status != http.StatusAccepted {
		t.Fatalf("rollback status = %d: %s", status, data)
	}
	var rollback struct {
		DeploymentID string `json:"deployment_id"`
	}
	if err := json.Unmarshal(data, &rollback); err != nil {
		t.Fatal(err)
	}
	waitDeployment(t, server, rollback.DeploymentID, token)

	apply("my-app", "app3.example.com")
	apply("other-app", "app.example.com")
	status, data = request(t, http.MethodPost, server.api.URL+"/v1/projects/my-app/rollback",
		map[string]any{"deployment_id": first}, token)
	if status != http.StatusConflict {
		t.Fatalf("conflicting rollback status = %d: %s", status, data)
	}
}

func waitDeployment(t *testing.T, server *testServer, id, token string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		status, data := request(t, http.MethodGet, server.api.URL+"/v1/deployments/"+id, nil, token)
		if status != http.StatusOK {
			t.Fatalf("deployment status = %d: %s", status, data)
		}
		var deployment struct {
			Status string  `json:"status"`
			Error  *string `json:"error"`
		}
		if err := json.Unmarshal(data, &deployment); err != nil {
			t.Fatal(err)
		}
		if deployment.Status == "succeeded" {
			return
		}
		if deployment.Status == "failed" {
			t.Fatalf("deployment failed: %v", deployment.Error)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("deployment timed out")
}

func TestApplyIsIdempotent(t *testing.T) {
	server := newTestServer(t)
	token := createToken(t, server, []string{"deploy", "read"})
	spec := map[string]any{
		"version": 1, "project": "my-app",
		"services": map[string]any{"web": map[string]any{
			"image": "nginx", "domain": "app.example.com", "port": 80,
		}},
	}

	status, data := request(t, http.MethodPost, server.api.URL+"/v1/projects/my-app/apply", spec, token)
	if status != http.StatusAccepted {
		t.Fatalf("apply status = %d: %s", status, data)
	}
	var first struct {
		DeploymentID string `json:"deployment_id"`
	}
	if err := json.Unmarshal(data, &first); err != nil {
		t.Fatal(err)
	}
	waitDeployment(t, server, first.DeploymentID, token)

	status, data = request(t, http.MethodPost, server.api.URL+"/v1/projects/my-app/apply", spec, token)
	if status != http.StatusOK {
		t.Fatalf("unchanged status = %d: %s", status, data)
	}
	var unchanged struct {
		DeploymentID string `json:"deployment_id"`
		Unchanged    bool   `json:"unchanged"`
	}
	if err := json.Unmarshal(data, &unchanged); err != nil {
		t.Fatal(err)
	}
	if !unchanged.Unchanged || unchanged.DeploymentID != first.DeploymentID {
		t.Fatalf("unchanged = %#v", unchanged)
	}

	status, data = request(t, http.MethodPost, server.api.URL+"/v1/projects/my-app/apply?force=1", spec, token)
	if status != http.StatusAccepted {
		t.Fatalf("forced status = %d: %s", status, data)
	}
	var forced struct {
		DeploymentID string `json:"deployment_id"`
	}
	if err := json.Unmarshal(data, &forced); err != nil {
		t.Fatal(err)
	}
	if forced.DeploymentID == first.DeploymentID {
		t.Fatal("force did not create a new deployment")
	}
	waitDeployment(t, server, forced.DeploymentID, token)
}

func TestApplyRejectsActiveDeployment(t *testing.T) {
	server := newTestServer(t)
	token := createToken(t, server, []string{"deploy", "read"})
	spec := config.Config{
		Version: 1, Project: "my-app",
		Services: map[string]config.Service{"web": {
			Image: "nginx", Restart: "unless-stopped", Strategy: "rolling",
		}},
	}
	if _, err := server.state.ApplyProject("my-app", spec); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{
		"version": 1, "project": "my-app",
		"services": map[string]any{"web": map[string]any{"image": "nginx"}},
	}
	status, data := request(t, http.MethodPost, server.api.URL+"/v1/projects/my-app/apply", body, token)
	if status != http.StatusConflict {
		t.Fatalf("status = %d: %s", status, data)
	}
}

func TestClientAddressUsesNearestProxy(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("x-forwarded-for", "203.0.113.9, 198.51.100.7")
	if got := clientAddress(req); got != "198.51.100.7" {
		t.Fatalf("client address = %q", got)
	}
	req.Header.Del("x-forwarded-for")
	if got := clientAddress(req); got != "127.0.0.1" {
		t.Fatalf("remote address = %q", got)
	}
}

type panicRuntime struct{ *fakeRuntime }

func (p *panicRuntime) EnsureNetwork(context.Context, string) error { panic("boom") }

func TestDeployAsyncRecoversPanic(t *testing.T) {
	dir := t.TempDir()
	store, err := state.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	runtimeClient := &panicRuntime{fakeRuntime: &fakeRuntime{}}
	deployerClient, err := deployer.New(deployer.Options{
		State: store, Runtime: runtimeClient,
		SecretRoot: filepath.Join(dir, "secrets"), SecretRunRoot: filepath.Join(dir, "run"),
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := New(store, "test", false, deployerClient, runtimeClient,
		secrets.NewStore(filepath.Join(dir, "secrets")), "", nil)
	spec := config.Config{
		Version: 1, Project: "my-app",
		Services: map[string]config.Service{"web": {
			Image: "nginx", Restart: "unless-stopped", Strategy: "rolling",
		}},
	}
	deployment, err := store.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	handler.deployAsync("my-app", spec, deployment.ID, nil, nil)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		current, err := store.GetDeployment(deployment.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.Status == "failed" {
			if current.Error == nil || !strings.Contains(*current.Error, "panicked") {
				t.Fatalf("error = %v", current.Error)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("deployment did not fail after a panic")
}

func TestSecretsOverAdmin(t *testing.T) {
	server := newTestServer(t)
	status, _ := request(t, http.MethodPut, server.admin.URL+"/v1/admin/secrets/my-app/db_password",
		map[string]string{"value": "s3cret"}, "")
	if status != http.StatusOK {
		t.Fatalf("set status = %d", status)
	}
	status, data := request(t, http.MethodGet, server.admin.URL+"/v1/admin/secrets/my-app", nil, "")
	if status != http.StatusOK {
		t.Fatalf("list status = %d", status)
	}
	var result struct {
		Secrets []struct {
			Name string `json:"name"`
		} `json:"secrets"`
	}
	_ = json.Unmarshal(data, &result)
	if len(result.Secrets) != 1 || result.Secrets[0].Name != "db_password" {
		t.Fatalf("secrets = %#v", result)
	}
}

func TestVolumeDeletionRequiresReference(t *testing.T) {
	server := newTestServer(t)
	spec := config.Config{
		Version: 1, Project: "my-app",
		Services: map[string]config.Service{"web": {
			Image: "nginx", Volumes: []string{"data:/data"}, Restart: "unless-stopped", Strategy: "recreate",
		}},
	}
	deployment, err := server.state.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	_ = server.state.UpdateDeployment(deployment.ID, "succeeded", nil)

	status, _ := request(t, http.MethodDelete, server.admin.URL+"/v1/admin/projects/my-app/volumes/other", nil, "")
	if status != http.StatusConflict {
		t.Fatalf("unreferenced status = %d", status)
	}
	status, _ = request(t, http.MethodDelete, server.admin.URL+"/v1/admin/projects/my-app/volumes/data", nil, "")
	if status != http.StatusOK || len(server.runtime.removed) != 1 {
		t.Fatalf("remove status = %d, removed = %#v", status, server.runtime.removed)
	}
}

func TestAdminVolumeBackupRestore(t *testing.T) {
	server := newTestServer(t)
	spec := config.Config{
		Version: 1, Project: "my-app",
		Services: map[string]config.Service{"web": {
			Image: "nginx", Volumes: []string{"data:/data"}, Restart: "unless-stopped", Strategy: "recreate",
		}},
	}
	deployment, err := server.state.ApplyProject("my-app", spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.state.SucceedDeployment(deployment.ID); err != nil {
		t.Fatal(err)
	}
	server.runtime.backupData = []byte("tar-data")

	status, data := request(t, http.MethodGet,
		server.admin.URL+"/v1/admin/projects/my-app/volumes/data/backup", nil, "")
	if status != http.StatusOK || string(data) != "tar-data" {
		t.Fatalf("backup status = %d, body = %q", status, data)
	}

	restoreURL := server.admin.URL + "/v1/admin/projects/my-app/volumes/data/restore"
	response, err := http.Post(restoreURL, "application/x-tar", bytes.NewReader([]byte("new-tar")))
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("restore without confirmation status = %d", response.StatusCode)
	}
	response, err = http.Post(restoreURL+"?yes=1", "application/x-tar", bytes.NewReader([]byte("new-tar")))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || string(server.runtime.backupData) != "new-tar" {
		t.Fatalf("restore status = %d, body = %s", response.StatusCode, body)
	}
	if status, _ := request(t, http.MethodGet,
		server.admin.URL+"/v1/admin/projects/my-app/volumes/other/backup", nil, ""); status != http.StatusConflict {
		t.Fatalf("unreferenced backup status = %d", status)
	}
	if status, _ := request(t, http.MethodGet,
		server.admin.URL+"/v1/admin/projects/my-app/volumes/bad!/backup", nil, ""); status != http.StatusBadRequest {
		t.Fatalf("bad name backup status = %d", status)
	}
}

func TestRateLimitsInvalidTokens(t *testing.T) {
	server := newTestServer(t)
	for i := 0; i < 10; i++ {
		status, _ := request(t, http.MethodGet, server.api.URL+"/v1/projects", nil, "hv_0000000000000000_bad")
		if status != http.StatusUnauthorized {
			t.Fatalf("attempt %d status = %d", i, status)
		}
	}
	status, _ := request(t, http.MethodGet, server.api.URL+"/v1/projects", nil, "hv_0000000000000000_bad")
	if status != http.StatusTooManyRequests {
		t.Fatalf("blocked status = %d", status)
	}
}

func TestAdminTokensDoNotLeakPlaintextAndRevocation(t *testing.T) {
	server := newTestServer(t)
	status, data := request(t, http.MethodPost, server.admin.URL+"/v1/admin/tokens",
		map[string]any{"name": "laptop", "scopes": []string{"read"}}, "")
	if status != http.StatusCreated {
		t.Fatalf("create status = %d: %s", status, data)
	}
	var created struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(data, &created); err != nil {
		t.Fatal(err)
	}
	parts := strings.SplitN(strings.TrimPrefix(created.Token, "hv_"), "_", 2)
	if len(parts) != 2 || !validTokenID(parts[0]) {
		t.Fatalf("token format = %q", created.Token)
	}
	id, secret := parts[0], parts[1]

	status, list := request(t, http.MethodGet, server.admin.URL+"/v1/admin/tokens", nil, "")
	if status != http.StatusOK {
		t.Fatalf("list status = %d: %s", status, list)
	}
	if strings.Contains(string(list), created.Token) || strings.Contains(string(list), secret) {
		t.Fatalf("token list leaked plaintext: %s", list)
	}
	status, audit := request(t, http.MethodGet, server.admin.URL+"/v1/admin/audit", nil, "")
	if status != http.StatusOK || strings.Contains(string(audit), created.Token) || strings.Contains(string(audit), secret) {
		t.Fatalf("audit leaked plaintext: status = %d, body = %s", status, audit)
	}
	if status, _ := request(t, http.MethodGet, server.api.URL+"/v1/projects", nil, created.Token); status != http.StatusOK {
		t.Fatalf("valid token status = %d", status)
	}
	if status, _ := request(t, http.MethodDelete, server.admin.URL+"/v1/admin/tokens/"+id, nil, ""); status != http.StatusOK {
		t.Fatalf("revoke status = %d", status)
	}
	if status, _ := request(t, http.MethodGet, server.api.URL+"/v1/projects", nil, created.Token); status != http.StatusUnauthorized {
		t.Fatalf("revoked token status = %d", status)
	}

	expired, err := auth.CreateTokenRecord("expired", []string{"read"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	expired.ExpiresAt = &past
	if err := server.state.CreateToken(expired); err != nil {
		t.Fatal(err)
	}
	if status, _ := request(t, http.MethodGet, server.api.URL+"/v1/projects", nil, expired.Plaintext); status != http.StatusUnauthorized {
		t.Fatalf("expired token status = %d", status)
	}
}

func TestRollbackRestoresSecretVersions(t *testing.T) {
	server := newTestServer(t)
	token := createToken(t, server, []string{"deploy", "read"})
	if status, _ := request(t, http.MethodPut, server.admin.URL+"/v1/admin/secrets/my-app/db_password",
		map[string]string{"value": "old"}, ""); status != http.StatusOK {
		t.Fatalf("set status = %d", status)
	}
	spec := map[string]any{
		"version": 1, "project": "my-app",
		"services": map[string]any{"web": map[string]any{
			"image": "nginx", "domain": "app.example.com", "port": 80, "secrets": []string{"db_password"},
		}},
	}
	apply := func(path string) string {
		t.Helper()
		status, data := request(t, http.MethodPost, server.api.URL+path, spec, token)
		if status != http.StatusAccepted {
			t.Fatalf("apply %s status = %d: %s", path, status, data)
		}
		var result struct {
			DeploymentID string `json:"deployment_id"`
		}
		_ = json.Unmarshal(data, &result)
		waitDeployment(t, server, result.DeploymentID, token)
		return result.DeploymentID
	}
	first := apply("/v1/projects/my-app/apply")
	firstRecord, _ := server.state.GetDeployment(first)
	firstVersion := firstRecord.SecretVersions["db_password"]
	if firstVersion == "" {
		t.Fatal("first deployment has no secret version")
	}
	if status, _ := request(t, http.MethodPut, server.admin.URL+"/v1/admin/secrets/my-app/db_password",
		map[string]string{"value": "new"}, ""); status != http.StatusOK {
		t.Fatalf("rotate secret status = %d", status)
	}
	second := apply("/v1/projects/my-app/apply?force=1")
	secondRecord, _ := server.state.GetDeployment(second)
	if secondRecord.SecretVersions["db_password"] == firstVersion {
		t.Fatal("second deployment should record new secret version")
	}

	status, data := request(t, http.MethodPost, server.api.URL+"/v1/projects/my-app/rollback",
		map[string]any{"deployment_id": first}, token)
	if status != http.StatusAccepted {
		t.Fatalf("rollback status = %d: %s", status, data)
	}
	var rolled struct {
		DeploymentID string `json:"deployment_id"`
	}
	_ = json.Unmarshal(data, &rolled)
	waitDeployment(t, server, rolled.DeploymentID, token)
	rolledRecord, _ := server.state.GetDeployment(rolled.DeploymentID)
	if rolledRecord.SecretVersions["db_password"] != firstVersion {
		t.Fatalf("rolled versions = %#v", rolledRecord.SecretVersions)
	}
	copyPath := filepath.Join(server.dir, "run", runtime.ContainerName("my-app", "web", rolled.DeploymentID), "db_password")
	if value, err := os.ReadFile(copyPath); err != nil || string(value) != "old" {
		t.Fatalf("rolled secret copy = %q, err = %v", value, err)
	}
	current, err := os.ReadFile(filepath.Join(server.dir, "secrets", "my-app", "db_password"))
	if err != nil || string(current) != "new" {
		t.Fatalf("current secret = %q, err = %v", current, err)
	}
}

func TestApplyRejectsUnsafeRuntimeOptions(t *testing.T) {
	server := newTestServer(t)
	token := createToken(t, server, []string{"deploy", "read"})
	for _, tc := range []struct {
		key   string
		value any
	}{
		{"privileged", true},
		{"cap_add", []string{"NET_ADMIN"}},
		{"network_mode", "host"},
		{"pid", "host"},
		{"devices", []string{"/dev/kmsg:/dev/kmsg"}},
		{"volumes", []string{"./host:/host"}},
	} {
		spec := map[string]any{
			"version": 1, "project": "my-app",
			"services": map[string]any{"web": map[string]any{
				"image": "nginx", "domain": "app.example.com", "port": 80, tc.key: tc.value,
			}},
		}
		status, data := request(t, http.MethodPost, server.api.URL+"/v1/projects/my-app/apply", spec, token)
		if status != http.StatusBadRequest {
			t.Fatalf("%s status = %d: %s", tc.key, status, data)
		}
	}
}

func TestPreviews(t *testing.T) {
	server := newTestServer(t)
	token := createToken(t, server, []string{"deploy", "read"})
	if status, _ := request(t, http.MethodPut, server.admin.URL+"/v1/admin/secrets/my-app/db_password",
		map[string]string{"value": "s3cret"}, ""); status != http.StatusOK {
		t.Fatalf("set secret status = %d", status)
	}
	spec := map[string]any{
		"version": 1, "project": "my-app",
		"services": map[string]any{"web": map[string]any{
			"image": "nginx", "domain": "app.example.com", "port": 80, "secrets": []string{"db_password"},
		}},
	}
	status, data := request(t, http.MethodPost, server.api.URL+"/v1/projects/my-app/apply", spec, token)
	if status != http.StatusAccepted {
		t.Fatalf("apply status = %d: %s", status, data)
	}
	var applied struct {
		DeploymentID string `json:"deployment_id"`
	}
	_ = json.Unmarshal(data, &applied)
	waitDeployment(t, server, applied.DeploymentID, token)

	status, data = request(t, http.MethodPost, server.api.URL+"/v1/projects/my-app/previews",
		map[string]any{"deployment_id": applied.DeploymentID, "ttl_seconds": 60}, token)
	if status != http.StatusAccepted {
		t.Fatalf("preview status = %d: %s", status, data)
	}
	var created struct {
		Preview      string   `json:"preview"`
		DeploymentID string   `json:"deployment_id"`
		Hosts        []string `json:"hosts"`
		ExpiresAt    *string  `json:"expires_at"`
	}
	if err := json.Unmarshal(data, &created); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(created.Preview, "-preview-") || created.DeploymentID == "" || created.ExpiresAt == nil {
		t.Fatalf("created = %#v", created)
	}
	if len(created.Hosts) != 1 || !strings.HasPrefix(created.Hosts[0], "preview-") ||
		!strings.HasSuffix(created.Hosts[0], ".app.example.com") {
		t.Fatalf("hosts = %#v", created.Hosts)
	}
	waitDeployment(t, server, created.DeploymentID, token)

	status, data = request(t, http.MethodGet, server.api.URL+"/v1/projects/my-app/previews", nil, token)
	if status != http.StatusOK || !strings.Contains(string(data), created.Preview) {
		t.Fatalf("preview list status = %d: %s", status, data)
	}
	status, data = request(t, http.MethodDelete, server.api.URL+"/v1/projects/my-app/previews/"+created.Preview, nil, token)
	if status != http.StatusOK {
		t.Fatalf("preview remove status = %d: %s", status, data)
	}
	status, data = request(t, http.MethodGet, server.api.URL+"/v1/projects/my-app/previews", nil, token)
	if status != http.StatusOK || strings.Contains(string(data), created.Preview) {
		t.Fatalf("preview list after remove = %d: %s", status, data)
	}
	status, data = request(t, http.MethodGet, server.admin.URL+"/v1/admin/secrets/"+created.Preview, nil, "")
	if status != http.StatusOK || !strings.Contains(string(data), `"secrets":[]`) {
		t.Fatalf("preview secrets = %d: %s", status, data)
	}
	if status, _ := request(t, http.MethodPost, server.api.URL+"/v1/projects/my-app/previews",
		map[string]any{"deployment_id": "missing"}, token); status != http.StatusNotFound {
		t.Fatalf("missing deployment status = %d", status)
	}
}

func TestAdminSecretRotate(t *testing.T) {
	server := newTestServer(t)
	token := createToken(t, server, []string{"deploy", "read"})
	status, _ := request(t, http.MethodPut, server.admin.URL+"/v1/admin/secrets/my-app/db_password",
		map[string]string{"value": "old"}, "")
	if status != http.StatusOK {
		t.Fatalf("set status = %d", status)
	}
	spec := map[string]any{
		"version": 1, "project": "my-app",
		"services": map[string]any{"web": map[string]any{
			"image": "nginx", "domain": "app.example.com", "port": 80, "secrets": []string{"db_password"},
		}},
	}
	status, data := request(t, http.MethodPost, server.api.URL+"/v1/projects/my-app/apply", spec, token)
	if status != http.StatusAccepted {
		t.Fatalf("apply status = %d: %s", status, data)
	}
	var applied struct {
		DeploymentID string `json:"deployment_id"`
	}
	_ = json.Unmarshal(data, &applied)
	waitDeployment(t, server, applied.DeploymentID, token)

	secretPath := filepath.Join(server.dir, "secrets", "my-app", "db_password")
	status, data = request(t, http.MethodPost, server.admin.URL+"/v1/admin/secrets/my-app/db_password/rotate",
		map[string]any{"value": "new", "restart": false}, "")
	if status != http.StatusOK {
		t.Fatalf("rotate status = %d: %s", status, data)
	}
	if value, err := os.ReadFile(secretPath); err != nil || string(value) != "new" {
		t.Fatalf("secret = %q, err = %v", value, err)
	}

	status, data = request(t, http.MethodPost, server.admin.URL+"/v1/admin/secrets/my-app/db_password/rotate",
		map[string]any{"value": "newer", "restart": true}, "")
	if status != http.StatusOK {
		t.Fatalf("rotate restart status = %d: %s", status, data)
	}
	var rotated struct {
		Restarted    bool   `json:"restarted"`
		DeploymentID string `json:"deployment_id"`
	}
	if err := json.Unmarshal(data, &rotated); err != nil {
		t.Fatal(err)
	}
	if !rotated.Restarted || rotated.DeploymentID == "" || rotated.DeploymentID == applied.DeploymentID {
		t.Fatalf("rotate response = %#v", rotated)
	}
	waitDeployment(t, server, rotated.DeploymentID, token)
	if value, err := os.ReadFile(secretPath); err != nil || string(value) != "newer" {
		t.Fatalf("secret = %q, err = %v", value, err)
	}

	status, _ = request(t, http.MethodPost, server.admin.URL+"/v1/admin/secrets/my-app/missing/rotate",
		map[string]any{"value": "x"}, "")
	if status != http.StatusNotFound {
		t.Fatalf("missing secret status = %d", status)
	}
	status, _ = request(t, http.MethodPost, server.admin.URL+"/v1/admin/secrets/other-app/db_password/rotate",
		map[string]any{"value": "x", "restart": true}, "")
	if status != http.StatusNotFound {
		t.Fatalf("other missing secret status = %d", status)
	}
	if status, _ := request(t, http.MethodPost, server.api.URL+"/v1/projects/my-app/stop", nil, token); status != http.StatusOK {
		t.Fatalf("stop status = %d", status)
	}
	status, _ = request(t, http.MethodPost, server.admin.URL+"/v1/admin/secrets/my-app/db_password/rotate",
		map[string]any{"value": "newest", "restart": true}, "")
	if status != http.StatusConflict {
		t.Fatalf("stopped project restart status = %d", status)
	}
}

func TestAdminSecretPermissions(t *testing.T) {
	server := newTestServer(t)
	_, _ = request(t, http.MethodPut, server.admin.URL+"/v1/admin/secrets/my-app/db_password", map[string]string{"value": "s3cret"}, "")
	path := filepath.Join(server.dir, "secrets", "my-app", "db_password")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o", info.Mode().Perm())
	}
}
