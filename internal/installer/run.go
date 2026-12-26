package installer

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/pxmr/hardvoxel/internal/version"
)

// Run performs the configured installer command.
func (i *Installer) Run(ctx context.Context) error {
	if i.euid() != 0 {
		return errors.New("run as root (sudo ./install.sh ...)")
	}
	if err := i.acquireLock(); err != nil {
		return err
	}
	defer i.releaseLock()
	if i.options.Command == "uninstall" {
		return i.Uninstall(ctx)
	}
	if runtime.GOOS != "linux" {
		return errors.New("hardvoxel installs on Linux only")
	}
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		return fmt.Errorf("unsupported architecture: %s", runtime.GOARCH)
	}

	if i.options.Command == "install" {
		if _, err := os.Lstat(i.paths.CurrentLink); err == nil {
			i.options.Command = "upgrade"
			i.logf("Existing installation detected; upgrading it")
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	if i.options.Command == "upgrade" {
		info, err := os.Lstat(i.paths.CurrentLink)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			return errors.New("no existing Hardvoxel installation was found")
		}
	}
	if i.options.Command == "install" && i.options.ControlHost == "" {
		return errors.New("--control-host is required")
	}
	if i.options.ControlHost != "" {
		if err := validateControlHost(i.options.ControlHost); err != nil {
			return err
		}
	}

	if err := i.checkRuntime(ctx); err != nil {
		return err
	}
	i.checkEncryption()
	if err := i.validateSource(); err != nil {
		return err
	}

	if i.options.Command == "upgrade" {
		return i.Upgrade(ctx)
	}
	return i.Install(ctx)
}

func (i *Installer) acquireLock() error {
	if err := os.MkdirAll(filepath.Dir(i.paths.LockPath), 0o755); err != nil {
		return err
	}
	file, err := os.OpenFile(i.paths.LockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return errors.New("another Hardvoxel installer operation is already running")
		}
		return err
	}
	i.lockFile = file
	return nil
}

func (i *Installer) releaseLock() {
	if i.lockFile == nil {
		return
	}
	_ = syscall.Flock(int(i.lockFile.Fd()), syscall.LOCK_UN)
	_ = i.lockFile.Close()
	i.lockFile = nil
}

func validateControlHost(host string) error {
	if !strings.Contains(host, ".") {
		return errors.New("control host must be a DNS name, not a single label")
	}
	if strings.HasPrefix(host, "-") || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.HasSuffix(host, "-") {
		return errors.New("control host is not a valid DNS name")
	}
	for _, part := range strings.Split(host, ".") {
		if part == "" || strings.HasPrefix(part, "-") || strings.HasSuffix(part, "-") {
			return errors.New("control host is not a valid DNS name")
		}
		for _, char := range part {
			if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '-' {
				return errors.New("control host is not a valid DNS name")
			}
		}
	}
	return nil
}

func (i *Installer) validateSource() error {
	if i.options.SourceDir == "" {
		return errors.New("--source-dir is required")
	}
	source := i.options.SourceDir
	for _, name := range []string{"hardvoxel", "hardvoxel-daemon"} {
		path := filepath.Join(source, name)
		info, err := os.Stat(path)
		if err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("missing %s", path)
			}
			return err
		}
		if !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
			return fmt.Errorf("missing executable %s", path)
		}
	}
	if i.options.Version == "" {
		i.options.Version = version.Version
	}
	return nil
}

func (i *Installer) checkRuntime(ctx context.Context) error {
	runtimeName := i.options.Runtime
	if i.options.Command == "upgrade" && !i.options.RuntimeExplicit {
		if data, err := os.ReadFile(filepath.Join(i.paths.ConfigDir, "daemon.env")); err == nil {
			lines := strings.Split(string(data), "\n")
			for index := len(lines) - 1; index >= 0; index-- {
				if value, ok := strings.CutPrefix(lines[index], "HARDVOXEL_DOCKER="); ok {
					runtimeName = strings.TrimSpace(value)
					break
				}
			}
		}
	}
	if runtimeName == "" {
		if i.lookPath("docker") != "" {
			if _, _, err := i.run(ctx, 5*time.Second, "docker", "info"); err == nil {
				runtimeName = "docker"
			}
		}
		if runtimeName == "" && i.lookPath("podman") != "" {
			if _, _, err := i.run(ctx, 10*time.Second, "podman", "info"); err == nil {
				runtimeName = "podman"
			}
		}
		if runtimeName == "" {
			return errors.New("runtime unavailable: Docker Engine or rootful Podman is required; install one and rerun")
		}
	}
	if runtimeName != "docker" && runtimeName != "podman" {
		return fmt.Errorf("--runtime must be docker or podman")
	}
	if _, _, err := i.run(ctx, 10*time.Second, runtimeName, "info"); err != nil {
		return fmt.Errorf("%s is installed but not usable as root", runtimeName)
	}
	i.options.Runtime = runtimeName
	return nil
}

func (i *Installer) checkEncryption() {
	if i.lookPath("lsblk") != "" {
		stdout, _, err := i.run(context.Background(), 10*time.Second, "lsblk", "-o", "TYPE", "-n")
		if err == nil {
			for _, line := range strings.Split(stdout, "\n") {
				if strings.TrimSpace(line) == "crypt" {
					return
				}
			}
		}
	}
	i.warnf("full-disk encryption was not detected; state and secrets are stored unencrypted at rest")
}

func (i *Installer) checkPorts(ctx context.Context) error {
	if i.lookPath("ss") == "" {
		i.warnf("ss is not available; cannot check whether ports 80/443/8787 are free")
		return nil
	}
	stdout, _, err := i.run(ctx, 10*time.Second, "ss", "-ltn")
	if err != nil {
		return i.commandError("ss", []string{"-ltn"}, "", err)
	}
	for _, line := range strings.Split(stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		address := fields[3]
		if strings.HasSuffix(address, ":80") || strings.HasSuffix(address, ":443") || strings.HasSuffix(address, ":8787") {
			return errors.New("ports 80, 443, or 8787 are already in use; stop the other service and rerun")
		}
	}
	return nil
}

func (i *Installer) checkDNS(ctx context.Context) {
	lookup := i.host.LookupHost
	if lookup == nil {
		lookup = func(ctx context.Context, host string) ([]string, error) {
			return net.DefaultResolver.LookupHost(ctx, host)
		}
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := lookup(lookupCtx, i.options.ControlHost); err != nil {
		i.warnf("%s does not resolve yet; Caddy will not be able to issue TLS until it does", i.options.ControlHost)
	}
}

func (i *Installer) Install(ctx context.Context) error {
	if err := i.stopExisting(ctx); err != nil {
		return err
	}
	if err := i.checkPorts(ctx); err != nil {
		return err
	}
	i.checkDNS(ctx)
	if err := i.installUser(); err != nil {
		return err
	}
	if err := i.installDirs(); err != nil {
		return err
	}
	if err := i.installCaddyIfNeeded(ctx); err != nil {
		return err
	}
	if err := i.installRelease(); err != nil {
		return err
	}
	if err := i.switchRelease(i.releaseDir); err != nil {
		return err
	}
	if err := i.installWrappers(); err != nil {
		return err
	}
	if err := i.installUnits(); err != nil {
		return err
	}
	if err := i.writeEnv(); err != nil {
		return err
	}
	if err := i.writeControlHost(); err != nil {
		return err
	}
	if err := i.renderCaddy(ctx); err != nil {
		return err
	}
	if err := i.startServices(ctx); err != nil {
		return fmt.Errorf("services did not start: %w; inspect journalctl -u hardvoxel-daemon", err)
	}
	i.cleanupCaddyBackups()
	i.logSummary()
	return nil
}

func (i *Installer) Upgrade(ctx context.Context) error {
	if err := i.installUser(); err != nil {
		return err
	}
	if err := i.installDirs(); err != nil {
		return err
	}
	if previous, err := filepath.EvalSymlinks(i.paths.CurrentLink); err == nil {
		i.previousRelease = previous
	}
	if err := i.installRelease(); err != nil {
		return err
	}
	if i.options.UpgradeBinaries {
		if err := i.installCaddyIfNeeded(ctx); err != nil {
			i.removeFailedRelease()
			return err
		}
	} else {
		i.logf("Keeping the current Caddy (use --upgrade-binaries to update)")
		if info, err := os.Stat(i.paths.CaddyPath); err != nil || info.Mode()&0o111 == 0 {
			if err := i.installCaddyIfNeeded(ctx); err != nil {
				i.removeFailedRelease()
				return err
			}
		}
	}
	i.logf("Stopping the daemon (applications and ingress stay online)")
	_, _, _ = i.run(ctx, time.Minute, "systemctl", "stop", "hardvoxel-daemon.service")

	if err := i.backupState(ctx); err != nil {
		i.restoreCaddyBinaries()
		i.removeFailedRelease()
		_, _, _ = i.run(ctx, time.Minute, "systemctl", "start", "hardvoxel-daemon.service")
		return errors.New("could not back up state; the existing release was not changed")
	}

	steps := []func() error{
		i.installUnits,
		i.writeEnv,
		i.writeControlHost,
		func() error { return i.upgradeCaddyConfig(ctx) },
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return i.rollbackUpgrade(ctx, fmt.Errorf("upgrade failed (%w); rolling back", err))
		}
	}
	if err := i.switchRelease(i.releaseDir); err != nil {
		return i.rollbackUpgrade(ctx, fmt.Errorf("upgrade failed (%w); rolling back", err))
	}
	if err := i.installWrappers(); err != nil {
		return i.rollbackUpgrade(ctx, fmt.Errorf("upgrade failed (%w); rolling back", err))
	}
	if err := i.startServices(ctx); err != nil {
		return i.rollbackUpgrade(ctx, errors.New("the new release did not become healthy; rolling back"))
	}
	i.cleanupCaddyBackups()
	i.cleanupReleases()
	i.logUpgradeSummary()
	return nil
}

func (i *Installer) rollbackUpgrade(ctx context.Context, reason error) error {
	i.warnf("%v", reason)
	_, _, _ = i.run(ctx, time.Minute, "systemctl", "stop", "hardvoxel-daemon.service")
	if i.options.UpgradeBinaries {
		i.restoreCaddyBinaries()
		_, _, _ = i.run(ctx, time.Minute, "systemctl", "restart", "hardvoxel-caddy.service")
		_ = i.waitCaddy(ctx)
	}
	if i.backupDir != "" {
		if err := i.restoreState(ctx); err != nil {
			return fmt.Errorf("upgrade failed and the state restore failed: %w; manual recovery is required", err)
		}
	} else {
		i.warnf("no state backup is available to restore")
	}
	if i.previousRelease != "" {
		if _, err := os.Stat(i.previousRelease); err == nil {
			_ = i.switchRelease(i.previousRelease)
			i.removeFailedRelease()
			_, _, _ = i.run(ctx, time.Minute, "systemctl", "restart", "hardvoxel-daemon.service")
			if err := i.waitDaemon(ctx); err == nil {
				return fmt.Errorf("upgrade failed; rolled back to %s", filepath.Base(i.previousRelease))
			}
			return errors.New("upgrade failed and the rollback is not healthy; inspect journalctl -u hardvoxel-daemon")
		}
	}
	return errors.New("upgrade failed and no previous Go release is available; inspect journalctl -u hardvoxel-daemon")
}

func (i *Installer) logSummary() {
	fmt.Fprintf(i.out, `
Hardvoxel is installed.

Control plane: https://%s
Runtime:       %s
Release:       %s
Caddy profile: %s
State:         %s
Caddy data:    %s

Next, on this server:

  hardvoxel admin token create --name laptop

Then, from your project directory:

  hardvoxel login https://%s
  hardvoxel up

Make sure %s and your app hostnames point at this server, and that
ports 80 and 443 are open in the firewall. Caddy will issue TLS once DNS is correct.
`, i.options.ControlHost, i.options.Runtime, i.releaseDir, i.options.CaddyProfile,
		i.paths.StateDir, i.paths.CaddyStateDir, i.options.ControlHost, i.options.ControlHost)
}

func (i *Installer) logUpgradeSummary() {
	extra := ""
	if i.options.UpgradeBinaries {
		extra = " Caddy also restarted for the binary update."
	}
	backup := "not needed"
	if i.backupDir != "" {
		backup = i.backupDir
	}
	previous := "none"
	if i.previousRelease != "" {
		previous = i.previousRelease
	}
	fmt.Fprintf(i.out, `
Hardvoxel was upgraded to %s.

Release:   %s
Previous:  %s
State:     %s
Backup:    %s

Applications kept running. Only the daemon restarted.%s
`, i.options.Version, i.releaseDir, previous, i.paths.StateDir, backup, extra)
}

func (i *Installer) Uninstall(ctx context.Context) error {
	if i.euid() != 0 {
		return errors.New("run as root (sudo ./install.sh ...)")
	}
	i.logf("Stopping and disabling services")
	_, _, _ = i.run(ctx, time.Minute, "systemctl", "disable", "--now", "hardvoxel-daemon.service", "hardvoxel-caddy.service")

	runtimeName := ""
	for _, candidate := range []string{"docker", "podman"} {
		if i.lookPath(candidate) == "" {
			continue
		}
		timeout := 5 * time.Second
		if candidate == "podman" {
			timeout = 10 * time.Second
		}
		if _, _, err := i.run(ctx, timeout, candidate, "info"); err == nil {
			runtimeName = candidate
			break
		}
	}
	if runtimeName != "" {
		i.logf("Removing Hardvoxel containers and networks")
		stdout, _, err := i.run(ctx, time.Minute, runtimeName, "ps", "-aq", "--filter", "label=hardvoxel.project")
		if err == nil {
			ids := strings.Fields(stdout)
			if len(ids) > 0 {
				args := append([]string{"rm", "-f"}, ids...)
				_, _, _ = i.run(ctx, time.Minute, runtimeName, args...)
			}
		}
		stdout, _, err = i.run(ctx, time.Minute, runtimeName, "network", "ls", "-q", "--filter", "label=hardvoxel.project")
		if err == nil {
			for _, network := range strings.Fields(stdout) {
				_, _, _ = i.run(ctx, time.Minute, runtimeName, "network", "rm", network)
			}
		}
	} else {
		i.warnf("could not detect a usable container runtime; containers were not removed")
	}

	_ = os.Remove(filepath.Join(i.paths.SystemdDir, "hardvoxel-daemon.service"))
	_ = os.Remove(filepath.Join(i.paths.SystemdDir, "hardvoxel-caddy.service"))
	_, _, _ = i.run(ctx, time.Minute, "systemctl", "daemon-reload")
	_ = os.Remove(filepath.Join(i.paths.BinDir, "hardvoxel"))
	_ = os.Remove(filepath.Join(i.paths.BinDir, "hardvoxel-daemon"))
	_ = os.Remove(filepath.Join(i.paths.BinDir, "caddy.previous"))
	_ = os.RemoveAll(i.paths.InstallRoot)
	_ = os.RemoveAll(i.paths.RuntimeDir)
	_ = os.RemoveAll(i.paths.CaddyRuntimeDir)
	if i.options.Purge {
		i.logf("Removing state, config, and Caddy data")
		_ = os.RemoveAll(i.paths.StateDir)
		_ = os.RemoveAll(i.paths.CaddyStateDir)
		_ = os.RemoveAll(i.paths.ConfigDir)
		_ = os.Remove(i.paths.CaddyPath)
	}
	fmt.Fprintf(i.out, "\nHardvoxel services and binaries removed.\n")
	if !i.options.Purge {
		fmt.Fprintf(i.out, "State and configuration were preserved. Use --purge --yes to remove them.\n")
	}
	return nil
}
