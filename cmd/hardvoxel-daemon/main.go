package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pxmr/hardvoxel/internal/daemon"
	"github.com/pxmr/hardvoxel/internal/version"
)

func main() {
	options, help, err := parseArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(2)
	}
	if help {
		printHelp()
		return
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	options.Logger = logger

	service, err := daemon.New(options)
	if err != nil {
		logger.Error("could not start daemon", "error", err)
		os.Exit(1)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	if err := service.Start(ctx); err != nil {
		logger.Error("could not start daemon", "error", err)
		os.Exit(1)
	}
	if address := service.APIAddr(); address != nil {
		fmt.Printf("hardvoxel-daemon listening on http://%s\n", address.String())
	} else {
		fmt.Println("hardvoxel-daemon listening")
	}
	fmt.Printf("admin socket: %s\n", options.AdminSocket)

	<-ctx.Done()
	logger.Info("shutting down", "signal", ctx.Err())
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer closeCancel()
	if err := service.Close(closeCtx); err != nil {
		logger.Error("shutdown failed", "error", err)
		os.Exit(1)
	}
}

func parseArgs(args []string) (daemon.Options, bool, error) {
	options := daemon.Options{
		StatePath:         "/var/lib/hardvoxel/state.db",
		APIHost:           "127.0.0.1",
		APIPort:           8787,
		AdminSocket:       "/run/hardvoxel/admin.sock",
		SecretRoot:        "/var/lib/hardvoxel/secrets",
		SecretRunRoot:     "/var/lib/hardvoxel/run/secrets",
		ReconcileInterval: 30 * time.Second,
		AccessLogPath:     "/var/lib/hardvoxel-caddy/access.log",
		RetentionKeep:     10,
		RetentionDays:     30,
		Version:           version.Version,
	}

	fs := flag.NewFlagSet("hardvoxel-daemon", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	statePath := fs.String("state", options.StatePath, "SQLite state file")
	api := fs.String("api", "127.0.0.1:8787", "loopback API host:port")
	adminSocket := fs.String("admin-socket", options.AdminSocket, "local admin Unix socket")
	secretRoot := fs.String("secret-root", options.SecretRoot, "secret files")
	secretRunRoot := fs.String("secret-run-root", options.SecretRunRoot, "per-container secret copies")
	caddyAdmin := fs.String("caddy-admin", "", "Caddy admin URL or unix//path")
	engineURL := fs.String("engine-url", "", "Docker/Podman Engine API URL (overrides HARDVOXEL_ENGINE_URL)")
	accessLog := fs.String("access-log", options.AccessLogPath, "Caddy JSON access log path")
	controlHost := fs.String("control-host", "", "control-plane hostname")
	reconcile := fs.Duration("reconcile-interval", options.ReconcileInterval, "route reconciliation interval; 0 disables")
	retentionKeep := fs.Int("retention-keep", options.RetentionKeep, "deployments retained per project")
	retentionDays := fs.Int("retention-days", options.RetentionDays, "deployment retention age in days")
	help := fs.Bool("help", false, "show help")
	helpShort := fs.Bool("h", false, "show help")

	if err := fs.Parse(args); err != nil {
		return options, false, err
	}
	if *help || *helpShort {
		return options, true, nil
	}
	if fs.NArg() > 0 {
		return options, false, fmt.Errorf("unknown argument %q", fs.Arg(0))
	}

	host, port, err := parseAPI(*api)
	if err != nil {
		return options, false, err
	}
	options.StatePath = *statePath
	options.APIHost = host
	options.APIPort = port
	options.AdminSocket = *adminSocket
	options.SecretRoot = *secretRoot
	options.SecretRunRoot = *secretRunRoot
	options.ControlHost = *controlHost
	options.AccessLogPath = *accessLog
	options.EngineURL = *engineURL
	options.ReconcileInterval = *reconcile
	options.RetentionKeep = *retentionKeep
	options.RetentionDays = *retentionDays
	if *caddyAdmin != "" {
		if strings.HasPrefix(*caddyAdmin, "unix//") {
			options.CaddyAdminSocket = strings.TrimPrefix(*caddyAdmin, "unix/")
		} else if strings.HasPrefix(*caddyAdmin, "unix/") {
			options.CaddyAdminSocket = strings.TrimPrefix(*caddyAdmin, "unix/")
		} else {
			options.CaddyAdminURL = *caddyAdmin
		}
	}

	if options.StatePath == "" {
		return options, false, fmt.Errorf("--state cannot be empty")
	}
	if options.AdminSocket == "" {
		return options, false, fmt.Errorf("--admin-socket cannot be empty")
	}
	if options.SecretRoot == "" {
		return options, false, fmt.Errorf("--secret-root cannot be empty")
	}
	if options.SecretRunRoot == "" {
		return options, false, fmt.Errorf("--secret-run-root cannot be empty")
	}
	if options.RetentionKeep <= 0 {
		return options, false, fmt.Errorf("--retention-keep must be positive")
	}
	if options.RetentionDays <= 0 {
		return options, false, fmt.Errorf("--retention-days must be positive")
	}
	return options, false, nil
}

func parseAPI(value string) (string, int, error) {
	host, rawPort, err := net.SplitHostPort(value)
	if err != nil {
		return "", 0, fmt.Errorf("--api must look like 127.0.0.1:8787")
	}
	if host == "" {
		host = "127.0.0.1"
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil || port < 0 || port > 65535 {
		return "", 0, fmt.Errorf("--api port must be between 0 and 65535")
	}
	return host, port, nil
}

func printHelp() {
	fmt.Print(`hardvoxel-daemon — Hardvoxel control plane

Usage:
  hardvoxel-daemon [options]

Options:
  --state <path>          SQLite state file (default: /var/lib/hardvoxel/state.db)
  --api <host:port>       Loopback API for Caddy (default: 127.0.0.1:8787)
  --admin-socket <path>   Local admin socket (default: /run/hardvoxel/admin.sock)
  --secret-root <path>    Secret files (default: /var/lib/hardvoxel/secrets)
  --secret-run-root <path>
                          Per-container secret copies (default: /var/lib/hardvoxel/run/secrets)
  --caddy-admin <url|unix//path>
                          Caddy admin API (default: disabled)
  --engine-url <url>      Docker/Podman Engine API URL (default: auto-detect)
  --access-log <path>     Caddy JSON access log (default: /var/lib/hardvoxel-caddy/access.log)
  --control-host <host>   Control-plane hostname for config validation
  --reconcile-interval <duration>
                          Route reconciliation interval (default: 30s; 0 disables)
  --retention-keep <n>    Deployments retained per project (default: 10)
  --retention-days <n>    Deployment retention age in days (default: 30)
  -h, --help              Show this message
`)
}
