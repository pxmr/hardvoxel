package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pxmr/hardvoxel/internal/auth"
	"github.com/pxmr/hardvoxel/internal/config"
	"github.com/pxmr/hardvoxel/internal/decision"
	"github.com/pxmr/hardvoxel/internal/deployer"
	"github.com/pxmr/hardvoxel/internal/preview"
	"github.com/pxmr/hardvoxel/internal/runtime"
	"github.com/pxmr/hardvoxel/internal/secrets"
	"github.com/pxmr/hardvoxel/internal/state"
)

const maxBodyBytes = 1024 * 1024

var allowedScopes = map[string]bool{"deploy": true, "read": true}

// Handler serves the loopback API or the local admin socket.
type Handler struct {
	State         *state.Store
	Version       string
	Admin         bool
	Deployer      *deployer.Deployer
	Runtime       runtime.Interface
	Secrets       *secrets.Store
	Previews      *preview.Manager
	ControlHost   string
	AccessLogPath string
	Logger        *slog.Logger
	limiter       *limiter
	domainMu      sync.Mutex
	local         bool
	configOptions config.Options
}

type httpError struct {
	status  int
	message string
}

func (e *httpError) Error() string { return e.message }

func fail(status int, message string) error {
	return &httpError{status: status, message: message}
}

// New creates a handler.
func New(stateStore *state.Store, version string, admin bool, deployer *deployer.Deployer, runtimeClient runtime.Interface, secretStore *secrets.Store, controlHost string, logger *slog.Logger) *Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handler{
		State:         stateStore,
		Version:       version,
		Admin:         admin,
		Deployer:      deployer,
		Runtime:       runtimeClient,
		Secrets:       secretStore,
		Previews:      preview.NewManager(stateStore, deployer, secretStore),
		ControlHost:   controlHost,
		Logger:        logger,
		limiter:       newLimiter(10, time.Minute),
		configOptions: config.Options{Capabilities: config.ServerCapabilities},
	}
}

// NewLocal creates a handler for the embedded local node. Local requests are
// not network-exposed and run with full local capabilities.
func NewLocal(stateStore *state.Store, version string, deployerClient *deployer.Deployer, runtimeClient runtime.Interface, secretStore *secrets.Store, logger *slog.Logger) *Handler {
	h := New(stateStore, version, false, deployerClient, runtimeClient, secretStore, "", logger)
	h.local = true
	h.configOptions = config.Options{Capabilities: config.LocalCapabilities}
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	parts := splitPath(r.URL.EscapedPath())
	var err error
	if h.Admin {
		err = h.handleAdmin(w, r, parts)
	} else {
		err = h.handleAPI(w, r, parts)
	}
	if err == nil {
		return
	}

	var httpErr *httpError
	if errors.As(err, &httpErr) {
		headers := map[string]string{}
		if httpErr.status == http.StatusUnauthorized {
			headers["www-authenticate"] = "Bearer"
		}
		writeJSON(w, httpErr.status, map[string]string{"error": httpErr.message}, headers)
		return
	}
	var secretErr *secrets.Error
	if errors.As(err, &secretErr) {
		writeJSON(w, secretErr.Status, map[string]string{"error": secretErr.Message}, nil)
		return
	}
	var previewErr *preview.Error
	if errors.As(err, &previewErr) {
		writeJSON(w, previewErr.Status, map[string]string{"error": previewErr.Message}, nil)
		return
	}
	h.Logger.Error("daemon request failed", "error", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"}, nil)
}

// deployAsync runs a deployment without blocking the request. A panic is
// contained so a bad deploy cannot take down the daemon.
func (h *Handler) deployAsync(project string, spec config.Config, deploymentID string, images map[string]string, secretVersions map[string]string) {
	go func() {
		defer func() {
			if value := recover(); value != nil {
				h.Logger.Error("deployment panicked", "deployment", deploymentID, "panic", value)
				message := fmt.Sprintf("deployment panicked: %v", value)
				_ = h.State.UpdateDeployment(deploymentID, "failed", &message)
				if err := h.Deployer.Reconcile(context.Background()); err != nil {
					h.Logger.Warn("could not restore routes after a deployment panic", "error", err)
				}
			}
		}()
		if err := h.Deployer.DeployWithSecretVersions(context.Background(), project, spec, deploymentID, images, secretVersions); err != nil {
			h.Logger.Error("deployment failed", "deployment", deploymentID, "error", err)
		}
	}()
}

func splitPath(path string) []string {
	trimmed := strings.Trim(path, "/")
	if trimmed == "" {
		return []string{}
	}
	raw := strings.Split(trimmed, "/")
	parts := make([]string, len(raw))
	for i, part := range raw {
		decoded, err := url.PathUnescape(part)
		if err != nil {
			return []string{"__invalid__"}
		}
		parts[i] = decoded
	}
	return parts
}

func writeJSON(w http.ResponseWriter, status int, body any, headers map[string]string) {
	payload, err := json.Marshal(body)
	if err != nil {
		status = http.StatusInternalServerError
		payload = []byte(`{"error":"internal error"}`)
	}
	w.Header().Set("content-type", "application/json; charset=utf-8")
	w.Header().Set("cache-control", "no-store")
	w.Header().Set("x-content-type-options", "nosniff")
	for key, value := range headers {
		w.Header().Set(key, value)
	}
	w.WriteHeader(status)
	_, _ = w.Write(payload)
}

func readBody(r *http.Request) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		return nil, fail(http.StatusBadRequest, "could not read request body")
	}
	if len(data) > maxBodyBytes {
		return nil, fail(http.StatusRequestEntityTooLarge, "request body is too large")
	}
	if len(data) == 0 {
		return nil, fail(http.StatusBadRequest, "request body is required")
	}
	return data, nil
}

func decodeJSON(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fail(http.StatusBadRequest, "request body must be valid JSON")
	}
	return nil
}

func (h *Handler) handleAPI(w http.ResponseWriter, r *http.Request, parts []string) error {
	authToken := func(scope string) (*auth.Token, error) {
		return h.requireToken(r, scope)
	}

	if r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "v1" && parts[1] == "health" {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": h.Version}, nil)
		return nil
	}

	if r.Method == http.MethodPost && len(parts) == 4 && parts[0] == "v1" && parts[1] == "projects" && parts[3] == "apply" {
		token, err := authToken("deploy")
		if err != nil {
			return err
		}
		project := parts[2]
		data, err := readBody(r)
		if err != nil {
			return err
		}
		spec, err := config.Parse(data, "request body", config.Options{
			Capabilities: h.configOptions.Capabilities, ControlHost: h.ControlHost,
		})
		if err != nil {
			return fail(http.StatusBadRequest, err.Error())
		}
		if spec.Project != project {
			return fail(http.StatusBadRequest, fmt.Sprintf("spec project %q does not match path project %q", spec.Project, project))
		}
		if h.Deployer == nil {
			return fail(http.StatusInternalServerError, "deployer is not configured")
		}
		deployment, unchanged, err := h.applySpec(project, spec, r.URL.Query().Get("force") == "1")
		if err != nil {
			return err
		}
		if unchanged {
			writeJSON(w, http.StatusOK, map[string]any{
				"deployment_id": deployment.ID,
				"project":       project,
				"status":        deployment.Status,
				"unchanged":     true,
			}, nil)
			return nil
		}
		h.audit(stringPtr(token.Name), "deployment.apply", stringPtr(project), &deployment.ID)
		h.deployAsync(project, spec, deployment.ID, nil, nil)
		writeJSON(w, http.StatusAccepted, map[string]any{
			"deployment_id": deployment.ID,
			"project":       project,
			"status":        deployment.Status,
		}, nil)
		return nil
	}

	if r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "v1" && parts[1] == "projects" {
		if _, err := authToken("read"); err != nil {
			return err
		}
		projects, err := h.State.ListProjects()
		if err != nil {
			return err
		}
		if projects == nil {
			projects = []state.Project{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"projects": projects}, nil)
		return nil
	}

	if r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "v1" && parts[1] == "projects" {
		if _, err := authToken("read"); err != nil {
			return err
		}
		record, err := h.State.GetProject(parts[2])
		if err != nil {
			return err
		}
		if record == nil {
			return fail(http.StatusNotFound, "project not found")
		}
		writeJSON(w, http.StatusOK, record, nil)
		return nil
	}

	if r.Method == http.MethodGet && len(parts) == 4 && parts[0] == "v1" && parts[1] == "projects" && parts[3] == "deployments" {
		if _, err := authToken("read"); err != nil {
			return err
		}
		deployments, err := h.State.ListDeployments(parts[2])
		if err != nil {
			return err
		}
		views := make([]deploymentView, 0, len(deployments))
		for i := range deployments {
			views = append(views, summarizeDeployment(&deployments[i]))
		}
		writeJSON(w, http.StatusOK, map[string]any{"deployments": views}, nil)
		return nil
	}

	if r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "v1" && parts[1] == "deployments" {
		if _, err := authToken("read"); err != nil {
			return err
		}
		deployment, err := h.State.GetDeployment(parts[2])
		if err != nil {
			return err
		}
		if deployment == nil {
			return fail(http.StatusNotFound, "deployment not found")
		}
		writeJSON(w, http.StatusOK, deployment, nil)
		return nil
	}

	if r.Method == http.MethodPost && len(parts) == 4 && parts[0] == "v1" && parts[1] == "projects" {
		project := parts[2]
		switch parts[3] {
		case "rollback":
			token, err := authToken("deploy")
			if err != nil {
				return err
			}
			record, err := h.State.GetProject(project)
			if err != nil {
				return err
			}
			if record == nil {
				return fail(http.StatusNotFound, "project not found")
			}
			data, err := readBody(r)
			if err != nil {
				return err
			}
			var body struct {
				DeploymentID string `json:"deployment_id"`
			}
			if err := decodeJSON(data, &body); err != nil {
				return err
			}
			if body.DeploymentID == "" {
				return fail(http.StatusBadRequest, "deployment_id is required")
			}
			target, err := h.State.GetDeployment(body.DeploymentID)
			if err != nil {
				return err
			}
			if target == nil || target.Project != project {
				return fail(http.StatusNotFound, "deployment not found")
			}
			if target.Status != "succeeded" {
				return fail(http.StatusBadRequest, "only succeeded deployments can be rolled back")
			}
			if h.Deployer == nil {
				return fail(http.StatusInternalServerError, "deployer is not configured")
			}
			deployment, err := h.createRollback(project, target.Spec)
			if err != nil {
				return err
			}
			h.audit(stringPtr(token.Name), "deployment.rollback", stringPtr(project), stringPtr(deployment.ID+" <- "+body.DeploymentID))
			h.deployAsync(project, target.Spec, deployment.ID, target.ImageDigests, target.SecretVersions)
			writeJSON(w, http.StatusAccepted, map[string]any{
				"deployment_id": deployment.ID,
				"project":       project,
				"status":        deployment.Status,
			}, nil)
			return nil

		case "stop":
			token, err := authToken("deploy")
			if err != nil {
				return err
			}
			record, err := h.State.GetProject(project)
			if err != nil {
				return err
			}
			if record == nil {
				return fail(http.StatusNotFound, "project not found")
			}
			if h.Deployer == nil {
				return fail(http.StatusInternalServerError, "deployer is not configured")
			}
			if err := h.Deployer.Stop(context.Background(), project); err != nil {
				return err
			}
			h.audit(stringPtr(token.Name), "project.stop", stringPtr(project), nil)
			writeJSON(w, http.StatusOK, map[string]any{"project": project, "stopped": true}, nil)
			return nil
		}
	}

	if r.Method == http.MethodDelete && len(parts) == 3 && parts[0] == "v1" && parts[1] == "projects" {
		token, err := authToken("deploy")
		if err != nil {
			return err
		}
		project := parts[2]
		record, err := h.State.GetProject(project)
		if err != nil {
			return err
		}
		if record == nil {
			return fail(http.StatusNotFound, "project not found")
		}
		if h.Deployer == nil {
			return fail(http.StatusInternalServerError, "deployer is not configured")
		}
		if err := h.Deployer.Down(context.Background(), project); err != nil {
			return err
		}
		h.audit(stringPtr(token.Name), "project.down", stringPtr(project), nil)
		writeJSON(w, http.StatusOK, map[string]any{"project": project, "removed": true}, nil)
		return nil
	}

	if r.Method == http.MethodPost && len(parts) == 4 && parts[0] == "v1" && parts[1] == "projects" && parts[3] == "previews" {
		token, err := authToken("deploy")
		if err != nil {
			return err
		}
		project := parts[2]
		data, err := readBody(r)
		if err != nil {
			return err
		}
		var body struct {
			DeploymentID string `json:"deployment_id"`
			TTLSeconds   *int   `json:"ttl_seconds"`
		}
		if err := decodeJSON(data, &body); err != nil {
			return err
		}
		if body.DeploymentID == "" {
			return fail(http.StatusBadRequest, "deployment_id is required")
		}
		ttl := 24 * time.Hour
		if body.TTLSeconds != nil {
			if *body.TTLSeconds <= 0 {
				return fail(http.StatusBadRequest, "ttl_seconds must be positive")
			}
			ttl = time.Duration(*body.TTLSeconds) * time.Second
		}
		if h.Previews == nil {
			return fail(http.StatusInternalServerError, "previews are not configured")
		}
		result, err := h.Previews.Create(project, body.DeploymentID, ttl)
		if err != nil {
			return err
		}
		h.deployAsync(result.Preview.Name, result.Spec, result.Deployment.ID, result.Images, nil)
		h.audit(stringPtr(token.Name), "preview.create", stringPtr(project), stringPtr(result.Preview.Name))
		writeJSON(w, http.StatusAccepted, map[string]any{
			"preview":              result.Preview.Name,
			"project":              project,
			"deployment_id":        result.Deployment.ID,
			"source_deployment_id": body.DeploymentID,
			"hosts":                result.Preview.Hosts,
			"expires_at":           result.Preview.ExpiresAt,
		}, nil)
		return nil
	}

	if r.Method == http.MethodGet && len(parts) == 4 && parts[0] == "v1" && parts[1] == "projects" && parts[3] == "previews" {
		if _, err := authToken("read"); err != nil {
			return err
		}
		previews, err := h.State.ListPreviews(parts[2])
		if err != nil {
			return err
		}
		if previews == nil {
			previews = []state.Preview{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"previews": previews}, nil)
		return nil
	}

	if r.Method == http.MethodDelete && len(parts) == 5 && parts[0] == "v1" && parts[1] == "projects" && parts[3] == "previews" {
		token, err := authToken("deploy")
		if err != nil {
			return err
		}
		project, name := parts[2], parts[4]
		record, err := h.State.GetPreview(name)
		if err != nil {
			return err
		}
		if record == nil || record.Project != project {
			return fail(http.StatusNotFound, "preview not found")
		}
		if h.Previews == nil {
			return fail(http.StatusInternalServerError, "previews are not configured")
		}
		if err := h.Previews.Delete(r.Context(), name); err != nil {
			return err
		}
		h.audit(stringPtr(token.Name), "preview.remove", stringPtr(project), stringPtr(name))
		writeJSON(w, http.StatusOK, map[string]any{"project": project, "preview": name, "removed": true}, nil)
		return nil
	}

	if r.Method == http.MethodGet && len(parts) == 4 && parts[0] == "v1" && parts[1] == "projects" && parts[3] == "access-logs" {
		if _, err := authToken("read"); err != nil {
			return err
		}
		return h.handleAccessLogs(w, r, parts[2])
	}

	if r.Method == http.MethodGet && len(parts) == 4 && parts[0] == "v1" && parts[1] == "projects" && parts[3] == "metrics" {
		if _, err := authToken("read"); err != nil {
			return err
		}
		return h.handleMetrics(w, r, parts[2])
	}

	if r.Method == http.MethodGet && len(parts) == 4 && parts[0] == "v1" && parts[1] == "projects" && parts[3] == "logs" {
		if _, err := authToken("read"); err != nil {
			return err
		}
		project := parts[2]
		service := r.URL.Query().Get("service")
		if service == "" {
			return fail(http.StatusBadRequest, "service query parameter is required")
		}
		record, err := h.State.GetProject(project)
		if err != nil {
			return err
		}
		if record == nil {
			return fail(http.StatusNotFound, "project not found")
		}
		containers, err := h.Runtime.ListContainers(r.Context(), project)
		if err != nil {
			return err
		}
		var selected *runtime.ContainerInfo
		for i := range containers {
			container := &containers[i]
			if label(container, "hardvoxel.service") != service || !container.Running() {
				continue
			}
			if selected == nil || container.Created > selected.Created {
				selected = container
			}
		}
		if selected == nil {
			return fail(http.StatusNotFound, fmt.Sprintf("no running container for service %q", service))
		}
		follow := r.URL.Query().Get("follow") == "1" || r.URL.Query().Get("follow") == "true"
		tail := 200
		if raw := r.URL.Query().Get("tail"); raw != "" {
			if value, err := strconv.Atoi(raw); err == nil && value > 0 {
				tail = value
				if tail > 10_000 {
					tail = 10_000
				}
			}
		}
		return h.streamLogs(w, r, selected.ID, follow, tail)
	}

	return fail(http.StatusNotFound, "not found")
}

func (h *Handler) streamLogs(w http.ResponseWriter, r *http.Request, id string, follow bool, tail int) error {
	stream, err := h.Runtime.Logs(r.Context(), id, follow, tail)
	if err != nil {
		return err
	}
	defer stream.Close()
	stdout := stream.Stdout
	if stdout == nil {
		stdout = io.NopCloser(strings.NewReader(""))
	}
	stderr := stream.Stderr
	if stderr == nil {
		stderr = io.NopCloser(strings.NewReader(""))
	}

	w.Header().Set("content-type", "text/plain; charset=utf-8")
	w.Header().Set("cache-control", "no-store")
	w.Header().Set("x-content-type-options", "nosniff")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)

	var writeMu sync.Mutex
	pipe := func(reader io.Reader) {
		buffer := make([]byte, 32*1024)
		for {
			count, readErr := reader.Read(buffer)
			if count > 0 {
				writeMu.Lock()
				_, _ = w.Write(buffer[:count])
				if flusher != nil {
					flusher.Flush()
				}
				writeMu.Unlock()
			}
			if readErr != nil {
				return
			}
		}
	}
	var wait sync.WaitGroup
	wait.Add(2)
	go func() { defer wait.Done(); pipe(stdout) }()
	go func() { defer wait.Done(); pipe(stderr) }()
	wait.Wait()
	_ = stream.Wait()
	return nil
}

func (h *Handler) validateProjectVolume(project, name string) (*state.Project, error) {
	if !volumeNameRE.MatchString(name) {
		return nil, fail(http.StatusBadRequest, "invalid volume name")
	}
	record, err := h.State.GetProject(project)
	if err != nil {
		return nil, err
	}
	if record == nil {
		return nil, fail(http.StatusNotFound, "project not found")
	}
	referenced := map[string]bool{}
	addVolumes := func(spec config.Config) {
		for _, service := range spec.Services {
			for _, volume := range service.Volumes {
				referenced[strings.SplitN(volume, ":", 2)[0]] = true
			}
		}
	}
	addVolumes(record.Spec)
	if latest, err := h.State.LatestSucceededDeployment(project); err == nil && latest != nil {
		addVolumes(latest.Spec)
	}
	if !referenced[name] {
		return nil, fail(http.StatusConflict, "volume is not referenced by this project")
	}
	return record, nil
}

func (h *Handler) handleAdmin(w http.ResponseWriter, r *http.Request, parts []string) error {
	if r.Method == http.MethodPost && len(parts) == 3 && parts[0] == "v1" && parts[1] == "admin" && parts[2] == "tokens" {
		data, err := readBody(r)
		if err != nil {
			return err
		}
		var body adminTokenRequest
		if err := decodeJSON(data, &body); err != nil {
			return err
		}
		name := strings.TrimSpace(body.Name)
		if name == "" || len(name) > 64 {
			return fail(http.StatusBadRequest, "name is required and must be at most 64 characters")
		}
		scopes, err := parseScopes(body.Scopes)
		if err != nil {
			return err
		}
		expires, err := parseExpiry(body.ExpiresInDays)
		if err != nil {
			return err
		}
		token, err := auth.CreateTokenRecord(name, scopes, expires)
		if err != nil {
			return err
		}
		if err := h.State.CreateToken(token); err != nil {
			return err
		}
		h.audit(stringPtr("local-admin"), "token.create", stringPtr(token.Name), stringPtr(token.ID))
		writeJSON(w, http.StatusCreated, tokenResponse(token), nil)
		return nil
	}

	if r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "v1" && parts[1] == "admin" && parts[2] == "tokens" {
		tokens, err := h.State.ListTokens()
		if err != nil {
			return err
		}
		views := make([]tokenView, 0, len(tokens))
		for i := range tokens {
			views = append(views, viewToken(&tokens[i]))
		}
		writeJSON(w, http.StatusOK, map[string]any{"tokens": views}, nil)
		return nil
	}

	if r.Method == http.MethodPost && len(parts) == 5 && parts[0] == "v1" && parts[1] == "admin" && parts[2] == "tokens" && parts[4] == "rotate" {
		id := parts[3]
		if !validTokenID(id) {
			return fail(http.StatusBadRequest, "invalid token id")
		}
		existing, err := h.State.FindToken(id)
		if err != nil {
			return err
		}
		if existing == nil {
			return fail(http.StatusNotFound, "token not found")
		}
		if existing.RevokedAt != nil {
			return fail(http.StatusBadRequest, "token is already revoked")
		}
		data, err := readBody(r)
		if err != nil {
			return err
		}
		var body adminTokenRequest
		if err := decodeJSON(data, &body); err != nil {
			return err
		}
		expires, err := parseExpiry(body.ExpiresInDays)
		if err != nil {
			return err
		}
		token, err := auth.CreateTokenRecord(existing.Name, existing.Scopes, expires)
		if err != nil {
			return err
		}
		if err := h.State.CreateToken(token); err != nil {
			return err
		}
		if err := h.State.RevokeToken(id); err != nil {
			return err
		}
		h.audit(stringPtr("local-admin"), "token.rotate", stringPtr(existing.Name), stringPtr(token.ID+" <- "+id))
		writeJSON(w, http.StatusCreated, tokenResponse(token), nil)
		return nil
	}

	if r.Method == http.MethodDelete && len(parts) == 4 && parts[0] == "v1" && parts[1] == "admin" && parts[2] == "tokens" {
		id := parts[3]
		if !validTokenID(id) {
			return fail(http.StatusBadRequest, "invalid token id")
		}
		existing, err := h.State.FindToken(id)
		if err != nil {
			return err
		}
		if existing == nil {
			return fail(http.StatusNotFound, "token not found")
		}
		if err := h.State.RevokeToken(id); err != nil {
			return err
		}
		h.audit(stringPtr("local-admin"), "token.revoke", stringPtr(id), nil)
		writeJSON(w, http.StatusOK, map[string]any{"revoked": true}, nil)
		return nil
	}

	if r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "v1" && parts[1] == "admin" && parts[2] == "audit" {
		limit := 100
		if raw := r.URL.Query().Get("limit"); raw != "" {
			if value, err := strconv.Atoi(raw); err == nil && value > 0 {
				limit = value
			}
		}
		events, err := h.State.ListAudit(limit)
		if err != nil {
			return err
		}
		if events == nil {
			events = []state.AuditEvent{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"events": events}, nil)
		return nil
	}

	if r.Method == http.MethodPost && len(parts) == 6 && parts[0] == "v1" && parts[1] == "admin" && parts[2] == "secrets" && parts[5] == "rotate" {
		project, name := parts[3], parts[4]
		if _, err := h.Secrets.Read(project, name); err != nil {
			return err
		}
		data, err := readBody(r)
		if err != nil {
			return err
		}
		var body struct {
			Value   string `json:"value"`
			Restart bool   `json:"restart"`
		}
		if err := decodeJSON(data, &body); err != nil {
			return err
		}
		if _, err := h.Secrets.Set(project, name, body.Value); err != nil {
			return err
		}
		result := map[string]any{"saved": true, "name": name, "restarted": false}
		detail := ""
		if body.Restart {
			record, err := h.State.GetProject(project)
			if err != nil {
				return err
			}
			if record == nil || record.CurrentDeploymentID == nil {
				return fail(http.StatusConflict, "project has no succeeded deployment to restart")
			}
			if record.StoppedAt != nil {
				return fail(http.StatusConflict, "project is stopped")
			}
			current, err := h.State.GetDeployment(*record.CurrentDeploymentID)
			if err != nil {
				return err
			}
			if current == nil || current.Status != "succeeded" {
				return fail(http.StatusConflict, "project has no succeeded deployment to restart")
			}
			deployment, err := h.State.CreateDeployment(project, current.Spec)
			if errors.Is(err, state.ErrDeploymentInProgress) {
				return fail(http.StatusConflict, "a deployment is already in progress for this project")
			}
			if err != nil {
				return err
			}
			h.deployAsync(project, current.Spec, deployment.ID, current.ImageDigests, nil)
			result["restarted"] = true
			result["deployment_id"] = deployment.ID
			detail = "restart:" + deployment.ID
		}
		h.audit(stringPtr("local-admin"), "secret.rotate", stringPtr(project+"/"+name), stringPtr(detail))
		writeJSON(w, http.StatusOK, result, nil)
		return nil
	}

	if r.Method == http.MethodGet && len(parts) == 4 && parts[0] == "v1" && parts[1] == "admin" && parts[2] == "secrets" {
		items, err := h.Secrets.List(parts[3])
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"secrets": items}, nil)
		return nil
	}

	if r.Method == http.MethodPut && len(parts) == 5 && parts[0] == "v1" && parts[1] == "admin" && parts[2] == "secrets" {
		data, err := readBody(r)
		if err != nil {
			return err
		}
		var body struct {
			Value string `json:"value"`
		}
		if err := decodeJSON(data, &body); err != nil {
			return err
		}
		info, err := h.Secrets.Set(parts[3], parts[4], body.Value)
		if err != nil {
			return err
		}
		h.audit(stringPtr("local-admin"), "secret.set", stringPtr(parts[3]+"/"+parts[4]), nil)
		writeJSON(w, http.StatusOK, map[string]any{"saved": true, "name": info.Name}, nil)
		return nil
	}

	if r.Method == http.MethodDelete && len(parts) == 5 && parts[0] == "v1" && parts[1] == "admin" && parts[2] == "secrets" {
		if err := h.Secrets.Remove(parts[3], parts[4]); err != nil {
			return err
		}
		h.audit(stringPtr("local-admin"), "secret.remove", stringPtr(parts[3]+"/"+parts[4]), nil)
		writeJSON(w, http.StatusOK, map[string]any{"removed": true}, nil)
		return nil
	}

	if len(parts) == 7 && parts[0] == "v1" && parts[1] == "admin" && parts[2] == "projects" && parts[4] == "volumes" {
		project, name, action := parts[3], parts[5], parts[6]
		if (action == "backup" && r.Method == http.MethodGet) || (action == "restore" && r.Method == http.MethodPost) {
			if action == "restore" && r.URL.Query().Get("yes") != "1" {
				return fail(http.StatusBadRequest, "volume restore requires yes=1")
			}
			if _, err := h.validateProjectVolume(project, name); err != nil {
				return err
			}
			transfer, ok := h.Runtime.(runtime.VolumeTransfer)
			if !ok {
				return fail(http.StatusNotImplemented, "runtime does not support volume backup and restore")
			}
			if action == "backup" {
				temporary, err := os.CreateTemp("", "hardvoxel-volume-*.tar")
				if err != nil {
					return err
				}
				defer os.Remove(temporary.Name())
				defer temporary.Close()
				if err := temporary.Chmod(0o600); err != nil {
					return err
				}
				if err := transfer.BackupVolume(r.Context(), name, temporary); err != nil {
					if runtime.IsCode(err, "not_found") {
						return fail(http.StatusNotFound, "volume not found")
					}
					return err
				}
				if _, err := temporary.Seek(0, io.SeekStart); err != nil {
					return err
				}
				w.Header().Set("content-type", "application/x-tar")
				w.Header().Set("content-disposition", `attachment; filename="`+name+`.tar"`)
				w.Header().Set("cache-control", "no-store")
				w.WriteHeader(http.StatusOK)
				_, _ = io.Copy(w, temporary)
				h.audit(stringPtr("local-admin"), "volume.backup", stringPtr(project+"/"+name), nil)
				return nil
			}
			if err := transfer.RestoreVolume(r.Context(), name, r.Body); err != nil {
				if runtime.IsCode(err, "not_found") {
					return fail(http.StatusNotFound, "volume not found")
				}
				return fail(http.StatusBadRequest, "could not restore volume: "+err.Error())
			}
			h.audit(stringPtr("local-admin"), "volume.restore", stringPtr(project+"/"+name), nil)
			writeJSON(w, http.StatusOK, map[string]any{"project": project, "name": name, "restored": true}, nil)
			return nil
		}
	}

	if r.Method == http.MethodDelete && len(parts) == 6 && parts[0] == "v1" && parts[1] == "admin" && parts[2] == "projects" && parts[4] == "volumes" {
		project := parts[3]
		name := parts[5]
		if _, err := h.validateProjectVolume(project, name); err != nil {
			return err
		}
		if err := h.Runtime.RemoveVolume(r.Context(), name); err != nil {
			if runtime.IsCode(err, "not_found") {
				return fail(http.StatusNotFound, "volume not found")
			}
			if runtime.IsCode(err, "conflict") {
				return fail(http.StatusConflict, "volume is still in use")
			}
			return err
		}
		h.audit(stringPtr("local-admin"), "volume.remove", stringPtr(project+"/"+name), nil)
		writeJSON(w, http.StatusOK, map[string]any{"project": project, "name": name, "removed": true}, nil)
		return nil
	}

	return fail(http.StatusNotFound, "not found")
}

type adminTokenRequest struct {
	Name          string          `json:"name"`
	Scopes        []string        `json:"scopes"`
	ExpiresInDays json.RawMessage `json:"expires_in_days"`
}

type tokenView struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Scopes     []string `json:"scopes"`
	CreatedAt  string   `json:"created_at"`
	LastUsedAt *string  `json:"last_used_at"`
	ExpiresAt  *string  `json:"expires_at"`
	RevokedAt  *string  `json:"revoked_at"`
}

func viewToken(token *auth.Token) tokenView {
	return tokenView{
		ID: token.ID, Name: token.Name, Scopes: token.Scopes, CreatedAt: token.CreatedAt,
		LastUsedAt: token.LastUsedAt, ExpiresAt: token.ExpiresAt, RevokedAt: token.RevokedAt,
	}
}

func tokenResponse(token *auth.Token) map[string]any {
	return map[string]any{
		"id": token.ID, "token": token.Plaintext, "name": token.Name,
		"scopes": token.Scopes, "expires_at": token.ExpiresAt,
	}
}

type deploymentView struct {
	ID           string            `json:"id"`
	Project      string            `json:"project"`
	ImageDigests map[string]string `json:"image_digests"`
	Status       string            `json:"status"`
	CreatedAt    string            `json:"created_at"`
	FinishedAt   *string           `json:"finished_at"`
	Error        *string           `json:"error"`
}

func summarizeDeployment(deployment *state.Deployment) deploymentView {
	return deploymentView{
		ID: deployment.ID, Project: deployment.Project, ImageDigests: deployment.ImageDigests,
		Status: deployment.Status, CreatedAt: deployment.CreatedAt,
		FinishedAt: deployment.FinishedAt, Error: deployment.Error,
	}
}

func parseScopes(scopes []string) ([]string, error) {
	if len(scopes) == 0 {
		return []string{"deploy", "read"}, nil
	}
	seen := map[string]bool{}
	result := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		if !allowedScopes[scope] {
			return nil, fail(http.StatusBadRequest, "scopes may only contain deploy and read")
		}
		if !seen[scope] {
			seen[scope] = true
			result = append(result, scope)
		}
	}
	return result, nil
}

func parseExpiry(raw json.RawMessage) (*int, error) {
	if len(raw) == 0 {
		value := 90
		return &value, nil
	}
	if string(raw) == "null" {
		return nil, nil
	}
	var value int
	if err := json.Unmarshal(raw, &value); err != nil || value < 1 {
		return nil, fail(http.StatusBadRequest, "expires_in_days must be a positive integer or null")
	}
	return &value, nil
}

func validTokenID(id string) bool {
	if len(id) != 16 {
		return false
	}
	for _, char := range id {
		if !strings.ContainsRune("0123456789abcdef", char) {
			return false
		}
	}
	return true
}

var volumeNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// applySpec serializes domain claims with project creation so two concurrent
// applies/rollbacks cannot both pass the pre-write conflict check.
func (h *Handler) applySpec(project string, spec config.Config, force bool) (*state.Deployment, bool, error) {
	h.domainMu.Lock()
	defer h.domainMu.Unlock()
	if conflict := h.domainConflict(project, spec); conflict != nil {
		return nil, false, fail(http.StatusConflict, fmt.Sprintf("domain %q is already used by project %q", conflict.Domain, conflict.Project))
	}
	if !force {
		current, err := h.State.UnchangedDeployment(project, state.SpecHash(spec))
		if err != nil {
			return nil, false, err
		}
		if current != nil {
			return current, true, nil
		}
	}
	deployment, err := h.State.ApplyProject(project, spec)
	if errors.Is(err, state.ErrDeploymentInProgress) {
		return nil, false, fail(http.StatusConflict, "a deployment is already in progress for this project")
	}
	if err != nil {
		return nil, false, err
	}
	return deployment, false, nil
}

func (h *Handler) createRollback(project string, spec config.Config) (*state.Deployment, error) {
	h.domainMu.Lock()
	defer h.domainMu.Unlock()
	if conflict := h.domainConflict(project, spec); conflict != nil {
		return nil, fail(http.StatusConflict, fmt.Sprintf("domain %q is already used by project %q", conflict.Domain, conflict.Project))
	}
	deployment, err := h.State.CreateDeployment(project, spec)
	if errors.Is(err, state.ErrDeploymentInProgress) {
		return nil, fail(http.StatusConflict, "a deployment is already in progress for this project")
	}
	if err != nil {
		return nil, err
	}
	return deployment, nil
}

func (h *Handler) domainConflict(project string, spec config.Config) *decision.DomainConflict {
	projects, err := h.State.ListProjects()
	if err != nil {
		return nil
	}
	views := make([]decision.Project, 0, len(projects))
	for _, record := range projects {
		views = append(views, decision.Project{
			Name:    record.Project,
			Spec:    record.Spec,
			Stopped: record.StoppedAt != nil,
		})
	}
	return decision.FindDomainConflict(project, spec, views)
}

func (h *Handler) audit(actor *string, action string, target *string, detail *string) {
	if err := h.State.RecordAudit(actor, action, target, detail); err != nil {
		h.Logger.Error("could not write audit event", "error", err)
	}
}

func (h *Handler) requireToken(r *http.Request, scope string) (*auth.Token, error) {
	if h.local {
		return &auth.Token{Name: "local", Scopes: []string{"deploy", "read"}}, nil
	}
	address := clientAddress(r)
	if h.limiter.blocked(address) {
		return nil, fail(http.StatusTooManyRequests, "too many failed authentication attempts")
	}

	id, secret, ok := auth.ParseBearer(r.Header.Get("authorization"))
	if !ok {
		h.failAuth(address, "missing token")
		return nil, fail(http.StatusUnauthorized, "missing bearer token")
	}
	record, err := h.State.FindToken(id)
	if err != nil {
		return nil, err
	}
	if record == nil || !auth.VerifyToken(record, secret) {
		h.failAuth(address, "invalid token")
		return nil, fail(http.StatusUnauthorized, "invalid token")
	}
	h.limiter.reset(address)

	if scope != "" && !auth.HasScope(record, scope) {
		h.audit(stringPtr(record.Name), "auth.denied", stringPtr(address), stringPtr("missing scope: "+scope))
		return nil, fail(http.StatusForbidden, "token lacks the "+scope+" scope")
	}
	_ = h.State.TouchToken(record.ID)
	return record, nil
}

func (h *Handler) failAuth(address, detail string) {
	if h.limiter.fail(address) {
		h.audit(nil, "auth.rate_limited", stringPtr(address), stringPtr("too many failed authentication attempts"))
	}
	h.audit(nil, "auth.failure", stringPtr(address), stringPtr(detail))
}

func clientAddress(r *http.Request) string {
	if forwarded := r.Header.Get("x-forwarded-for"); forwarded != "" {
		values := strings.Split(forwarded, ",")
		for index := len(values) - 1; index >= 0; index-- {
			if value := strings.TrimSpace(values[index]); value != "" {
				return value
			}
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	if r.RemoteAddr != "" {
		return r.RemoteAddr
	}
	return "unknown"
}

func stringPtr(value string) *string { return &value }

func label(container *runtime.ContainerInfo, key string) string {
	if container == nil || container.Config == nil || container.Config.Labels == nil {
		return ""
	}
	return container.Config.Labels[key]
}

type limiterEntry struct {
	started time.Time
	count   int
}

type limiter struct {
	mu      sync.Mutex
	max     int
	window  time.Duration
	entries map[string]limiterEntry
}

func newLimiter(max int, window time.Duration) *limiter {
	return &limiter{max: max, window: window, entries: map[string]limiterEntry{}}
}

func (l *limiter) blocked(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry, ok := l.entries[key]
	if !ok {
		return false
	}
	if time.Since(entry.started) > l.window {
		delete(l.entries, key)
		return false
	}
	return entry.count >= l.max
}

func (l *limiter) fail(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry, ok := l.entries[key]
	if !ok || time.Since(entry.started) > l.window {
		l.entries[key] = limiterEntry{started: time.Now(), count: 1}
		return l.max == 1
	}
	entry.count++
	l.entries[key] = entry
	return entry.count == l.max
}

func (l *limiter) reset(key string) {
	l.mu.Lock()
	delete(l.entries, key)
	l.mu.Unlock()
}
