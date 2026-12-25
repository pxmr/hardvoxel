package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pxmr/hardvoxel/internal/api"
	"github.com/pxmr/hardvoxel/internal/deployer"
	"github.com/pxmr/hardvoxel/internal/ingress"
	"github.com/pxmr/hardvoxel/internal/preview"
	"github.com/pxmr/hardvoxel/internal/runtime"
	"github.com/pxmr/hardvoxel/internal/secrets"
	"github.com/pxmr/hardvoxel/internal/state"
	"github.com/pxmr/hardvoxel/internal/version"
)

// Options configures the daemon.
type Options struct {
	StatePath         string
	APIHost           string
	APIPort           int
	AdminSocket       string
	SecretRoot        string
	SecretRunRoot     string
	CaddyAdminURL     string
	CaddyAdminSocket  string
	AccessLogPath     string
	ControlHost       string
	ReconcileInterval time.Duration
	RetentionKeep     int
	RetentionDays     int
	RuntimeCommand    string
	EngineURL         string
	Version           string
	Logger            *slog.Logger
}

// Daemon is the Hardvoxel control plane.
type Daemon struct {
	State         *state.Store
	Runtime       runtime.Interface
	Ingress       *ingress.Client
	Deployer      *deployer.Deployer
	Previews      *preview.Manager
	apiServer     *http.Server
	adminServer   *http.Server
	apiListener   net.Listener
	adminListener net.Listener
	adminSocket   string
	apiHost       string
	apiPort       int
	interval      time.Duration
	logger        *slog.Logger
	stop          chan struct{}
	closeOnce     sync.Once
}

// New creates a daemon.
func New(options Options) (*Daemon, error) {
	if options.StatePath == "" {
		options.StatePath = "/var/lib/hardvoxel/state.db"
	}
	if options.APIHost == "" {
		options.APIHost = "127.0.0.1"
	}
	if options.APIPort == 0 {
		options.APIPort = 8787
	}
	if options.AdminSocket == "" {
		options.AdminSocket = "/run/hardvoxel/admin.sock"
	}
	if options.SecretRoot == "" {
		options.SecretRoot = "/var/lib/hardvoxel/secrets"
	}
	if options.SecretRunRoot == "" {
		options.SecretRunRoot = "/var/lib/hardvoxel/run/secrets"
	}
	if options.ReconcileInterval < 0 {
		options.ReconcileInterval = 0
	}
	if options.RetentionKeep <= 0 {
		options.RetentionKeep = 10
	}
	if options.RetentionDays <= 0 {
		options.RetentionDays = 30
	}
	if options.Version == "" {
		options.Version = version.Version
	}
	if options.Logger == nil {
		options.Logger = slog.Default()
	}
	if options.ControlHost == "" {
		options.ControlHost = readControlHost()
	}
	if options.AccessLogPath == "" {
		options.AccessLogPath = "/var/lib/hardvoxel-caddy/access.log"
	}
	if options.RuntimeCommand == "" {
		options.RuntimeCommand = os.Getenv("HARDVOXEL_DOCKER")
	}

	store, err := state.Open(options.StatePath)
	if err != nil {
		return nil, err
	}

	runtimeClient, err := runtime.Open(options.RuntimeCommand, options.EngineURL)
	if err != nil {
		store.Close()
		return nil, err
	}
	var ingressClient *ingress.Client
	if options.CaddyAdminURL != "" || options.CaddyAdminSocket != "" {
		ingressClient = ingress.New(options.CaddyAdminURL, options.CaddyAdminSocket, "")
	}

	var routeIngress deployer.Ingress
	if ingressClient != nil {
		routeIngress = ingressClient
	}

	deployerClient, err := deployer.New(deployer.Options{
		State:         store,
		Runtime:       runtimeClient,
		Ingress:       routeIngress,
		SecretRoot:    options.SecretRoot,
		SecretRunRoot: options.SecretRunRoot,
		RetentionKeep: options.RetentionKeep,
		RetentionDays: options.RetentionDays,
		Logger:        options.Logger,
	})
	if err != nil {
		store.Close()
		return nil, err
	}

	secretStore := secrets.NewStore(options.SecretRoot)
	previewManager := preview.NewManager(store, deployerClient, secretStore)
	apiHandler := api.New(store, options.Version, false, deployerClient, runtimeClient, secretStore, options.ControlHost, options.Logger)
	apiHandler.AccessLogPath = options.AccessLogPath
	adminHandler := api.New(store, options.Version, true, deployerClient, runtimeClient, secretStore, options.ControlHost, options.Logger)

	return &Daemon{
		State:       store,
		Runtime:     runtimeClient,
		Ingress:     ingressClient,
		Deployer:    deployerClient,
		Previews:    previewManager,
		apiServer:   &http.Server{Handler: apiHandler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 5 * time.Second},
		adminServer: &http.Server{Handler: adminHandler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 5 * time.Second},
		adminSocket: options.AdminSocket,
		interval:    options.ReconcileInterval,
		logger:      options.Logger,
		stop:        make(chan struct{}),
		apiHost:     options.APIHost,
		apiPort:     options.APIPort,
	}, nil
}

func readControlHost() string {
	data, err := os.ReadFile("/etc/hardvoxel/control-host")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// Start recovers state, binds listeners, and starts serving.
func (d *Daemon) Start(ctx context.Context) error {
	if err := d.State.MarkInterruptedDeployments(); err != nil {
		return err
	}
	if err := d.Deployer.Recover(ctx); err != nil {
		d.logger.Warn("deployment recovery failed", "error", err)
	}
	if err := d.State.PruneAudit(10_000, 90, time.Now()); err != nil {
		d.logger.Warn("audit prune failed", "error", err)
	}
	if err := d.Deployer.Reconcile(ctx); err != nil {
		d.logger.Warn("route reconcile failed", "error", err)
	}
	if d.Previews != nil {
		if err := d.Previews.CleanupExpired(ctx); err != nil {
			d.logger.Warn("preview cleanup failed", "error", err)
		}
	}

	if err := os.MkdirAll(filepath.Dir(d.adminSocket), 0o750); err != nil {
		return err
	}
	_ = os.Remove(d.adminSocket)

	apiListener, err := net.Listen("tcp", net.JoinHostPort(d.apiHost, strconv.Itoa(d.apiPort)))
	if err != nil {
		return err
	}
	adminListener, err := net.Listen("unix", d.adminSocket)
	if err != nil {
		apiListener.Close()
		return err
	}
	if err := os.Chmod(d.adminSocket, 0o660); err != nil {
		apiListener.Close()
		adminListener.Close()
		return err
	}

	d.apiListener = apiListener
	d.adminListener = adminListener
	go func() {
		if err := d.apiServer.Serve(apiListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			d.logger.Error("api server stopped", "error", err)
		}
	}()
	go func() {
		if err := d.adminServer.Serve(adminListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			d.logger.Error("admin server stopped", "error", err)
		}
	}()

	if d.interval > 0 && d.Deployer != nil {
		go d.reconcileLoop()
	}
	return nil
}

func (d *Daemon) reconcileLoop() {
	ticker := time.NewTicker(d.interval)
	defer ticker.Stop()
	for {
		select {
		case <-d.stop:
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			err := d.Deployer.Reconcile(ctx)
			if err == nil && d.Previews != nil {
				err = d.Previews.CleanupExpired(ctx)
			}
			cancel()
			if err != nil {
				d.logger.Warn("periodic reconcile failed", "error", err)
			}
		}
	}
}

// APIAddr returns the bound API address.
func (d *Daemon) APIAddr() net.Addr {
	if d.apiListener == nil {
		return nil
	}
	return d.apiListener.Addr()
}

// Close stops serving, drains deploys, and closes state.
func (d *Daemon) Close(ctx context.Context) error {
	var closeErr error
	d.closeOnce.Do(func() {
		close(d.stop)

		shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := d.apiServer.Shutdown(shutdownCtx); err != nil {
			d.apiServer.Close()
		}
		if err := d.adminServer.Shutdown(shutdownCtx); err != nil {
			d.adminServer.Close()
		}

		drainCtx, drainCancel := context.WithTimeout(ctx, 20*time.Second)
		if !d.Deployer.Drain(drainCtx, 20*time.Second) {
			d.logger.Warn("deployments still running at shutdown")
		}
		drainCancel()

		_ = os.Remove(d.adminSocket)
		if err := d.State.Close(); err != nil {
			closeErr = err
		}
	})
	return closeErr
}
