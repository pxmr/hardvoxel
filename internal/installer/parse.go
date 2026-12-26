package installer

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

var profileRE = regexp.MustCompile(`^[a-z0-9-]+$`)

// RunCLI parses `hardvoxel system ...` arguments and runs the installer.
func RunCLI(ctx context.Context, args []string, out, errOut io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(out, Usage())
		return nil
	}
	command := args[0]
	switch command {
	case "install", "upgrade", "uninstall", "recover":
	default:
		return fmt.Errorf("unknown system command %q\n%s", command, Usage())
	}
	fs := flag.NewFlagSet("hardvoxel system "+command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	controlHost := fs.String("control-host", "", "")
	runtimeName := fs.String("runtime", "", "")
	caddyProfile := fs.String("caddy-profile", os.Getenv("HARDVOXEL_CADDY_PROFILE"), "")
	upgrade := fs.Bool("upgrade", false, "")
	upgradeBinaries := fs.Bool("upgrade-binaries", false, "")
	uninstall := fs.Bool("uninstall", false, "")
	purge := fs.Bool("purge", false, "")
	yes := fs.Bool("yes", false, "")
	yesShort := fs.Bool("y", false, "")
	sourceDir := fs.String("source-dir", "", "")
	version := fs.String("version", "", "")
	boot := fs.Bool("boot", false, "")
	help := fs.Bool("help", false, "")
	helpShort := fs.Bool("h", false, "")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *help || *helpShort {
		fmt.Fprint(out, Usage())
		return nil
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unknown argument %q", fs.Arg(0))
	}
	options := Options{
		Command:         command,
		Boot:            *boot,
		ControlHost:     normalizeControlHost(*controlHost),
		Runtime:         *runtimeName,
		RuntimeExplicit: *runtimeName != "",
		CaddyProfile:    *caddyProfile,
		UpgradeBinaries: *upgradeBinaries,
		Purge:           *purge,
		Yes:             *yes || *yesShort,
		SourceDir:       *sourceDir,
		Version:         *version,
		Out:             out,
		ErrOut:          errOut,
	}
	if options.CaddyProfile == "" {
		options.CaddyProfile = "production"
	}
	if options.Command == "install" && *upgrade {
		options.Command = "upgrade"
	}
	if *uninstall && options.Command == "install" {
		options.Command = "uninstall"
	}
	if options.Purge && options.Command != "uninstall" {
		return fmt.Errorf("--purge is only valid with --uninstall")
	}
	if options.Purge && !options.Yes {
		return fmt.Errorf("--purge requires --yes")
	}
	if options.UpgradeBinaries && options.Command != "upgrade" {
		return fmt.Errorf("--upgrade-binaries is only valid with --upgrade")
	}
	if options.Boot && options.Command != "recover" {
		return fmt.Errorf("--boot is only valid with recover")
	}
	if options.Runtime != "" && options.Runtime != "docker" && options.Runtime != "podman" {
		return fmt.Errorf("--runtime must be docker or podman")
	}
	if !profileRE.MatchString(options.CaddyProfile) {
		return fmt.Errorf("--caddy-profile must be a lowercase profile name")
	}
	installer := newInstaller(options)
	return installer.Run(ctx)
}

func normalizeControlHost(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	return strings.TrimSuffix(host, ".")
}

// Usage returns installer help text.
func Usage() string {
	return `Hardvoxel installer

Usage:
  sudo ./install.sh --control-host deploy.example.com [options]
  sudo ./install.sh --upgrade [--upgrade-binaries]
  sudo ./install.sh --uninstall [--purge --yes]

Options:
  --control-host <host>   Control-plane DNS name (required for a fresh install)
  --runtime <name>        docker or podman (default: auto-detect)
  --caddy-profile <name>  Caddy bootstrap profile: production, pebble, internal
                          (default: production)
  --upgrade               Upgrade an existing install without reinstalling
  --upgrade-binaries      With --upgrade, also update Caddy
  --uninstall             Stop and remove Hardvoxel services and binaries
  --purge                 With --uninstall, remove state, config, and data
  --yes, -y               Non-interactive confirmation
  -h, --help              Show this message

Environment:
  HARDVOXEL_VERSION       Release version to install (required unless
                          HARDVOXEL_BIN_DIR is set)
  HARDVOXEL_BIN_DIR       Directory containing hardvoxel and hardvoxel-daemon
                          binaries. Skips the release download; useful in CI.
  HARDVOXEL_CADDY_PROFILE Caddy bootstrap profile (default: production)
  HARDVOXEL_RELEASE_URL   Release download base URL
  HARDVOXEL_SHA256        Optional SHA-256 of the release archive.
`
}

func newInstaller(options Options) *Installer {
	options.normalize()
	return &Installer{
		options: options,
		paths:   options.Paths,
		host:    options.Host,
		out:     options.Out,
		errOut:  options.ErrOut,
	}
}
