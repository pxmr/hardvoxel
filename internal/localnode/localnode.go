// Package localnode runs an embedded Hardvoxel node for local development.
// It uses the same state store, deployer, and HTTP API as the daemon but binds
// an ephemeral Unix socket and disables TLS and external ingress.
package localnode

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/pxmr/hardvoxel/internal/api"
	"github.com/pxmr/hardvoxel/internal/deployer"
	"github.com/pxmr/hardvoxel/internal/runtime"
	"github.com/pxmr/hardvoxel/internal/secrets"
	"github.com/pxmr/hardvoxel/internal/state"
)

// Node is an embedded local Hardvoxel control plane.
type Node struct {
	state    *state.Store
	deployer *deployer.Deployer
	server   *http.Server
	listener net.Listener
	dir      string
	socket   string
	tempDir  string
}

// Start opens the project's local state directory and starts an in-process API
// server on an ephemeral Unix socket.
func Start(projectDir string, version string, runtimeClient runtime.Interface) (*Node, error) {
	base := filepath.Join(projectDir, ".hardvoxel")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return nil, err
	}
	secretRoot := filepath.Join(base, "secrets")
	secretRunRoot := filepath.Join(base, "run")
	store, err := state.Open(filepath.Join(base, "state.db"))
	if err != nil {
		return nil, err
	}
	deployerClient, err := deployer.New(deployer.Options{
		State: store, Runtime: runtimeClient,
		SecretRoot: secretRoot, SecretRunRoot: secretRunRoot,
	})
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	secretStore := secrets.NewStore(secretRoot)
	handler := api.NewLocal(store, version, deployerClient, runtimeClient, secretStore, nil)

	tempDir, err := os.MkdirTemp("", "hardvoxel-local-*")
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	socket := filepath.Join(tempDir, "api.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		_ = os.RemoveAll(tempDir)
		_ = store.Close()
		return nil, err
	}
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       5 * time.Second,
	}
	go func() {
		_ = server.Serve(listener)
	}()
	return &Node{
		state: store, deployer: deployerClient, server: server,
		listener: listener, dir: base, socket: socket, tempDir: tempDir,
	}, nil
}

// Socket returns the ephemeral API Unix socket path.
func (n *Node) Socket() string { return n.socket }

// StateDir returns the project-local state directory.
func (n *Node) StateDir() string { return n.dir }

// Close drains local work, stops the embedded server, and closes state.
func (n *Node) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var err error
	if n.server != nil {
		if closeErr := n.server.Shutdown(ctx); closeErr != nil && !errors.Is(closeErr, http.ErrServerClosed) {
			err = closeErr
		}
	}
	if n.deployer != nil {
		drainCtx, drainCancel := context.WithTimeout(context.Background(), 20*time.Second)
		if !n.deployer.Drain(drainCtx, 20*time.Second) {
			if err == nil {
				err = errors.New("local deployments still running at close")
			}
		}
		drainCancel()
	}
	_ = os.RemoveAll(n.tempDir)
	if n.state != nil {
		if closeErr := n.state.Close(); closeErr != nil && err == nil {
			err = closeErr
		}
	}
	return err
}
