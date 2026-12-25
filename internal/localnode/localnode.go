// Package localnode runs an embedded Hardvoxel node for local development.
// It uses the same state store, deployer, and HTTP API as the daemon but binds
// an ephemeral Unix socket and disables TLS and external ingress.
package localnode

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/pxmr/hardvoxel/internal/api"
	"github.com/pxmr/hardvoxel/internal/deployer"
	"github.com/pxmr/hardvoxel/internal/preview"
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
	lock     *os.File
	dir      string
	socket   string
	tempDir  string
}

// Start opens the project's local state directory and starts an in-process API
// server on an ephemeral Unix socket. Only one local process can hold a
// project's state directory at a time.
func Start(projectDir string, version string, runtimeClient runtime.Interface) (*Node, error) {
	base := filepath.Join(projectDir, ".hardvoxel")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return nil, err
	}
	lock, err := lockStateDir(base)
	if err != nil {
		return nil, err
	}
	cleanup := func() {
		_ = lock.Close()
	}
	secretRoot := filepath.Join(base, "secrets")
	secretRunRoot := filepath.Join(base, "run")
	store, err := state.Open(filepath.Join(base, "state.db"))
	if err != nil {
		cleanup()
		return nil, err
	}
	deployerClient, err := deployer.New(deployer.Options{
		State: store, Runtime: runtimeClient,
		SecretRoot: secretRoot, SecretRunRoot: secretRunRoot,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		cleanup()
		_ = store.Close()
		return nil, err
	}
	secretStore := secrets.NewStore(secretRoot)
	previewManager := preview.NewManager(store, deployerClient, secretStore)
	_ = previewManager.CleanupExpired(context.Background())
	apiHandler := api.NewLocal(store, version, deployerClient, runtimeClient, secretStore, nil)
	adminHandler := api.New(store, version, true, deployerClient, runtimeClient, secretStore, "", nil)
	mux := http.NewServeMux()
	mux.Handle("/v1/admin/", adminHandler)
	mux.Handle("/", apiHandler)

	tempDir, err := os.MkdirTemp("", "hardvoxel-local-*")
	if err != nil {
		cleanup()
		_ = store.Close()
		return nil, err
	}
	socket := filepath.Join(tempDir, "api.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		cleanup()
		_ = os.RemoveAll(tempDir)
		_ = store.Close()
		return nil, err
	}
	server := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       5 * time.Second,
	}
	go func() {
		_ = server.Serve(listener)
	}()
	return &Node{
		state: store, deployer: deployerClient, server: server,
		listener: listener, lock: lock, dir: base, socket: socket, tempDir: tempDir,
	}, nil
}

func lockStateDir(base string) (*os.File, error) {
	file, err := os.OpenFile(filepath.Join(base, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("another local Hardvoxel command is running for this project")
		}
		return nil, err
	}
	return file, nil
}

// Socket returns the ephemeral API Unix socket path.
func (n *Node) Socket() string { return n.socket }

// StateDir returns the project-local state directory.
func (n *Node) StateDir() string { return n.dir }

// Close drains local work, stops the embedded server, closes state, and releases
// the local project lock.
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
	if n.lock != nil {
		_ = syscall.Flock(int(n.lock.Fd()), syscall.LOCK_UN)
		_ = n.lock.Close()
	}
	return err
}
