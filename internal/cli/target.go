package cli

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/pxmr/hardvoxel/internal/config"
	"github.com/pxmr/hardvoxel/internal/localnode"
	"github.com/pxmr/hardvoxel/internal/runtime"
	"github.com/pxmr/hardvoxel/internal/version"
)

func resolveTarget(flags Flags) (Server, error) {
	saved, err := ReadClientConfig()
	if err != nil {
		return Server{}, err
	}
	return ResolveServer(saved, flags.Server)
}

func configDir(file string) string {
	cwd, _ := os.Getwd()
	if file == "" {
		file = "hardvoxel.json"
	}
	if !filepath.IsAbs(file) {
		file = filepath.Join(cwd, file)
	}
	return filepath.Dir(file)
}

func localRuntimeCommand() string {
	if value := os.Getenv("HARDVOXEL_DOCKER"); value != "" {
		return value
	}
	return "docker"
}

func openClient(server Server, flags Flags, deps Dependencies) (*APIClient, error) {
	if !server.Local {
		return NewAPIClient(server), nil
	}
	runtimeClient := runtime.New(localRuntimeCommand())
	if deps.Exec != nil {
		runtimeClient.Runner = deps.Exec
	}
	node, err := localnode.Start(configDir(flags.Config), version.Version, runtimeClient)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			dialer := net.Dialer{Timeout: 10 * time.Second}
			return dialer.DialContext(ctx, "unix", node.Socket())
		},
	}
	return &APIClient{
		Server:    Server{URL: "http://local", Token: "local", Local: true},
		HTTP:      &http.Client{Transport: transport, Timeout: 30 * time.Second},
		closeFunc: node.Close,
	}, nil
}

func apiFor(flags Flags, deps Dependencies) (*APIClient, error) {
	server, err := resolveTarget(flags)
	if err != nil {
		return nil, err
	}
	return openClient(server, flags, deps)
}

func configCapabilities(server Server) config.Capabilities {
	if server.Local {
		return config.LocalCapabilities
	}
	return config.ServerCapabilities
}
