package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// APIError is a non-2xx API response.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return e.Message }

// APIClient talks to the daemon over HTTPS or an embedded local node.
type APIClient struct {
	Server    Server
	HTTP      *http.Client
	closeFunc func() error
}

// NewAPIClient creates a client for a server.
func NewAPIClient(server Server) *APIClient {
	return &APIClient{
		Server: server,
		HTTP:   &http.Client{Timeout: 30 * time.Second},
	}
}

// Close releases a client's local node resources, if any.
func (c *APIClient) Close() error {
	if c.closeFunc == nil {
		return nil
	}
	closeFunc := c.closeFunc
	c.closeFunc = nil
	return closeFunc()
}

// Do performs a JSON request.
func (c *APIClient) Do(ctx context.Context, method, path string, body any) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.Server.URL+path, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		request.Header.Set("content-type", "application/json")
	}
	request.Header.Set("authorization", "Bearer "+c.Server.Token)
	request.Header.Set("accept", "application/json")

	response, err := c.HTTP.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 16*1024*1024))
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, apiError(response.StatusCode, data)
	}
	return data, nil
}

// Stream opens a streaming endpoint.
func (c *APIClient) Stream(ctx context.Context, path string) (io.ReadCloser, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Server.URL+path, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("authorization", "Bearer "+c.Server.Token)
	client := &http.Client{Transport: c.HTTP.Transport}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(response.Body, 64*1024))
		response.Body.Close()
		return nil, apiError(response.StatusCode, data)
	}
	return response.Body, nil
}

func apiError(status int, data []byte) error {
	var body struct {
		Error string `json:"error"`
	}
	message := strings.TrimSpace(string(data))
	if json.Unmarshal(data, &body) == nil && body.Error != "" {
		message = body.Error
	}
	if message == "" {
		message = http.StatusText(status)
	}
	return &APIError{Status: status, Message: message}
}

// Stream opens a streaming admin response from the local socket.
func (c *AdminClient) Stream(ctx context.Context, path string) (io.ReadCloser, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+path, nil)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Transport: c.HTTP.Transport}
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("admin socket %s: %w", c.Socket, err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(response.Body, 64*1024))
		response.Body.Close()
		return nil, apiError(response.StatusCode, data)
	}
	return response.Body, nil
}

// Upload sends a raw admin request body such as a volume restore archive.
func (c *AdminClient) Upload(ctx context.Context, method, path, contentType string, body io.Reader) ([]byte, error) {
	request, err := http.NewRequestWithContext(ctx, method, "http://localhost"+path, body)
	if err != nil {
		return nil, err
	}
	request.Header.Set("content-type", contentType)
	client := &http.Client{Transport: c.HTTP.Transport}
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("admin socket %s: %w", c.Socket, err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 16*1024*1024))
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, apiError(response.StatusCode, data)
	}
	return data, nil
}

// AdminClient talks to the local admin Unix socket.
type AdminClient struct {
	Socket string
	HTTP   *http.Client
}

// NewAdminClient creates a local admin client.
func NewAdminClient(socket string) *AdminClient {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			dialer := net.Dialer{Timeout: 10 * time.Second}
			return dialer.DialContext(ctx, "unix", socket)
		},
	}
	return &AdminClient{
		Socket: socket,
		HTTP:   &http.Client{Transport: transport, Timeout: 30 * time.Second},
	}
}

// Do performs an admin request.
func (c *AdminClient) Do(ctx context.Context, method, path string, body any) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(data)
	}
	request, err := http.NewRequestWithContext(ctx, method, "http://localhost"+path, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		request.Header.Set("content-type", "application/json")
	}
	response, err := c.HTTP.Do(request)
	if err != nil {
		return nil, fmt.Errorf("admin socket %s: %w", c.Socket, err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 16*1024*1024))
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, apiError(response.StatusCode, data)
	}
	return data, nil
}
