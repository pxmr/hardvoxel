// Package installer implements Hardvoxel's system installer and upgrade
// transaction in Go. The shell bootstrap only downloads, verifies, extracts,
// and executes this package through `hardvoxel system ...`.
package installer

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Runner executes an external command and captures its streams.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (stdout, stderr string, err error)
}

type execRunner struct{}

func (execRunner) Run(ctx context.Context, name string, args ...string) (string, string, error) {
	command := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	return stdout.String(), stderr.String(), err
}

// Host is the process environment used by the installer. Tests replace its
// fields with fakes.
type Host struct {
	Runner     Runner
	LookPath   func(string) (string, error)
	Euid       func() int
	Getenv     func(string) string
	Now        func() time.Time
	HTTP       *http.Client
	LookupHost func(context.Context, string) ([]string, error)
}

// DefaultHost returns the real host environment.
func DefaultHost() Host {
	return Host{
		Runner:   execRunner{},
		LookPath: exec.LookPath,
		Euid:     os.Geteuid,
		Getenv:   os.Getenv,
		Now:      time.Now,
		HTTP:     &http.Client{},
		LookupHost: func(ctx context.Context, host string) ([]string, error) {
			return net.DefaultResolver.LookupHost(ctx, host)
		},
	}
}

// Paths configures filesystem locations for an installation. Tests point these
// at temporary directories.
type Paths struct {
	InstallRoot      string
	ReleasesDir      string
	CurrentLink      string
	StateDir         string
	CaddyStateDir    string
	ConfigDir        string
	SystemdDir       string
	BinDir           string
	RuntimeDir       string
	CaddyRuntimeDir  string
	AdminSocket      string
	CaddyAdminSocket string
	CaddyPath        string
	LockPath         string
	TransactionPath  string
}

// DefaultPaths returns the production filesystem layout.
func DefaultPaths() Paths {
	root := "/opt/hardvoxel"
	return Paths{
		InstallRoot:      root,
		ReleasesDir:      filepath.Join(root, "releases"),
		CurrentLink:      filepath.Join(root, "current"),
		StateDir:         "/var/lib/hardvoxel",
		CaddyStateDir:    "/var/lib/hardvoxel-caddy",
		ConfigDir:        "/etc/hardvoxel",
		SystemdDir:       "/etc/systemd/system",
		BinDir:           "/usr/local/bin",
		RuntimeDir:       "/run/hardvoxel",
		CaddyRuntimeDir:  "/run/hardvoxel-caddy",
		AdminSocket:      "/run/hardvoxel/admin.sock",
		CaddyAdminSocket: "/run/hardvoxel-caddy/admin.sock",
		CaddyPath:        "/usr/local/bin/caddy",
		LockPath:         "/run/hardvoxel-install.lock",
		TransactionPath:  "/var/lib/hardvoxel/installer-transaction.json",
	}
}

// Options configures one installer invocation.
type Options struct {
	Command         string
	Boot            bool
	ControlHost     string
	Runtime         string
	RuntimeExplicit bool
	CaddyProfile    string
	UpgradeBinaries bool
	Purge           bool
	Yes             bool
	SourceDir       string
	Version         string
	Paths           Paths
	Host            Host
	Out             io.Writer
	ErrOut          io.Writer
}

func (o *Options) normalize() {
	if o.CaddyProfile == "" {
		o.CaddyProfile = "production"
	}
	if o.Paths.InstallRoot == "" {
		o.Paths = DefaultPaths()
	}
	if o.Paths.TransactionPath == "" && o.Paths.StateDir != "" {
		o.Paths.TransactionPath = filepath.Join(o.Paths.StateDir, "installer-transaction.json")
	}
	if o.Host.Runner == nil {
		o.Host = DefaultHost()
	}
	if o.Out == nil {
		o.Out = io.Discard
	}
	if o.ErrOut == nil {
		o.ErrOut = io.Discard
	}
}

// Installer carries one installer transaction.
type Installer struct {
	options         Options
	paths           Paths
	host            Host
	out             io.Writer
	errOut          io.Writer
	releaseDir      string
	previousRelease string
	backupDir       string
	lockFile        *os.File
	transaction     *transaction

	hooks struct {
		installUnits       func() error
		renderCaddy        func(context.Context) error
		upgradeCaddyConfig func(context.Context) error
		startServices      func(context.Context) error
		waitDaemon         func(context.Context) error
		waitCaddy          func(context.Context) error
		installCaddy       func(context.Context) error
		backupState        func(context.Context) error
		restoreState       func(context.Context) error
	}
}

func (i *Installer) logf(format string, args ...any) {
	fmt.Fprintf(i.out, "\n==> "+format+"\n", args...)
}

func (i *Installer) warnf(format string, args ...any) {
	fmt.Fprintf(i.errOut, "warning: "+format+"\n", args...)
}

func (i *Installer) env(name string) string {
	if i.host.Getenv != nil {
		return i.host.Getenv(name)
	}
	return ""
}

func (i *Installer) now() time.Time {
	if i.host.Now != nil {
		return i.host.Now()
	}
	return time.Now()
}

func (i *Installer) euid() int {
	if i.host.Euid != nil {
		return i.host.Euid()
	}
	return os.Geteuid()
}

func (i *Installer) run(ctx context.Context, timeout time.Duration, name string, args ...string) (string, string, error) {
	runCtx := ctx
	cancel := func() {}
	if timeout > 0 {
		runCtx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()
	return i.host.Runner.Run(runCtx, name, args...)
}

func (i *Installer) lookPath(name string) string {
	if i.host.LookPath == nil {
		return ""
	}
	path, err := i.host.LookPath(name)
	if err != nil {
		return ""
	}
	return path
}

func (i *Installer) commandError(name string, args []string, stderr string, err error) error {
	message := strings.TrimSpace(stderr + "\n" + err.Error())
	return fmt.Errorf("%s %s failed: %s", name, strings.Join(args, " "), message)
}

var _ Runner = execRunner{}
var _ = http.DefaultClient
