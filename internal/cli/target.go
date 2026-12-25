package cli

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/pxmr/hardvoxel/internal/command"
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

func startLocalNode(flags Flags, deps Dependencies) (*localnode.Node, error) {
	commandName := localRuntimeCommand()
	var runtimeClient runtime.Interface
	if deps.Exec != nil {
		if _, isOS := deps.Exec.(command.OS); !isOS {
			cliRuntime := runtime.New(commandName)
			cliRuntime.Runner = deps.Exec
			runtimeClient = cliRuntime
		}
	}
	if runtimeClient == nil {
		opened, err := runtime.Open(commandName, "")
		if err != nil {
			return nil, err
		}
		runtimeClient = opened
	}
	return localnode.Start(configDir(flags.Config), version.Version, runtimeClient)
}

func localTransport(socket string) *http.Transport {
	transport := &http.Transport{}
	transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		dialer := net.Dialer{Timeout: 10 * time.Second}
		return dialer.DialContext(ctx, "unix", socket)
	}
	return transport
}

func openClient(server Server, flags Flags, deps Dependencies) (*APIClient, error) {
	if !server.Local {
		return NewAPIClient(server), nil
	}
	node, err := startLocalNode(flags, deps)
	if err != nil {
		return nil, err
	}
	return &APIClient{
		Server:    Server{URL: "http://local", Token: "local", Local: true},
		HTTP:      &http.Client{Transport: localTransport(node.Socket()), Timeout: 30 * time.Second},
		closeFunc: node.Close,
	}, nil
}

func openAdminClient(flags Flags, deps Dependencies, kind string) (*AdminClient, func() error, error) {
	if fileExists(flags.AdminSocket) {
		return NewAdminClient(flags.AdminSocket), func() error { return nil }, nil
	}
	server, err := resolveTarget(flags)
	if err != nil {
		return nil, nil, err
	}
	if !server.Local {
		return nil, nil, fmt.Errorf("%s commands need the local admin socket at %s or --ssh <target>", kind, flags.AdminSocket)
	}
	node, err := startLocalNode(flags, deps)
	if err != nil {
		return nil, nil, err
	}
	client := &AdminClient{
		Socket: node.Socket(),
		HTTP:   &http.Client{Transport: localTransport(node.Socket()), Timeout: 30 * time.Second},
	}
	return client, node.Close, nil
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
