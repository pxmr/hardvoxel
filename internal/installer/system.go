package installer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pxmr/hardvoxel/deploy"
	"github.com/pxmr/hardvoxel/internal/state"
)

func (i *Installer) stopExisting(ctx context.Context) error {
	if _, err := os.Stat(filepath.Join(i.paths.SystemdDir, "hardvoxel-daemon.service")); err == nil {
		i.logf("Stopping existing Hardvoxel services")
		_, _, _ = i.run(ctx, time.Minute, "systemctl", "stop", "hardvoxel-daemon.service", "hardvoxel-caddy.service")
		return nil
	}
	if _, err := os.Stat(filepath.Join(i.paths.SystemdDir, "hardvoxel-caddy.service")); err == nil {
		i.logf("Stopping existing Hardvoxel services")
		_, _, _ = i.run(ctx, time.Minute, "systemctl", "stop", "hardvoxel-daemon.service", "hardvoxel-caddy.service")
	}
	return nil
}

func (i *Installer) installUser() error {
	if _, _, err := i.run(context.Background(), 10*time.Second, "getent", "group", adminGroup); err != nil {
		if _, stderr, err := i.run(context.Background(), 10*time.Second, "groupadd", "--system", adminGroup); err != nil {
			return i.commandError("groupadd", []string{"--system", adminGroup}, stderr, err)
		}
	}
	if _, _, err := i.run(context.Background(), 10*time.Second, "id", "-u", adminGroup); err != nil {
		nologin := i.lookPath("nologin")
		if nologin == "" {
			nologin = "/usr/sbin/nologin"
		}
		args := []string{"--system", "--gid", adminGroup, "--home-dir", i.paths.CaddyStateDir, "--shell", nologin, adminGroup}
		if _, stderr, err := i.run(context.Background(), 10*time.Second, "useradd", args...); err != nil {
			return i.commandError("useradd", args, stderr, err)
		}
	}
	sudoUser := i.env("SUDO_USER")
	if sudoUser == "" || sudoUser == "root" {
		return nil
	}
	if stdout, _, err := i.run(context.Background(), 10*time.Second, "id", "-nG", sudoUser); err == nil {
		for _, group := range strings.Fields(stdout) {
			if group == adminGroup {
				return nil
			}
		}
	}
	if i.lookPath("usermod") != "" {
		if _, _, err := i.run(context.Background(), 10*time.Second, "usermod", "-aG", adminGroup, sudoUser); err == nil {
			i.warnf("added %s to the %s group; log out and back in to use the admin socket", sudoUser, adminGroup)
		}
	} else {
		i.warnf("add %s to the %s group manually to use the admin socket", sudoUser, adminGroup)
	}
	return nil
}

func (i *Installer) installDirs() error {
	type directory struct {
		path  string
		perm  os.FileMode
		owner string
		group string
	}
	dirs := []directory{
		{i.paths.StateDir, 0o700, "root", adminGroup},
		{i.paths.CaddyStateDir, 0o700, adminGroup, adminGroup},
		{i.paths.ConfigDir, 0o755, "root", "root"},
		{i.paths.RuntimeDir, 0o750, "root", adminGroup},
		{i.paths.CaddyRuntimeDir, 0o750, adminGroup, adminGroup},
		{i.paths.InstallRoot, 0o755, "root", "root"},
		{i.paths.ReleasesDir, 0o755, "root", "root"},
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir.path, dir.perm); err != nil {
			return err
		}
		if err := os.Chmod(dir.path, dir.perm); err != nil {
			return err
		}
		if err := applyOwner(dir.path, dir.owner, dir.group); err != nil {
			return err
		}
	}
	return nil
}

func applyOwner(path, owner, group string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	uid := -1
	gid := -1
	if owner != "" {
		account, err := user.Lookup(owner)
		if err != nil {
			return err
		}
		uid, err = strconv.Atoi(account.Uid)
		if err != nil {
			return err
		}
	}
	if group != "" {
		entry, err := user.LookupGroup(group)
		if err != nil {
			return err
		}
		gid, err = strconv.Atoi(entry.Gid)
		if err != nil {
			return err
		}
	}
	return os.Chown(path, uid, gid)
}

func (i *Installer) installCaddyIfNeeded(ctx context.Context) error {
	if i.hooks.installCaddy != nil {
		return i.hooks.installCaddy(ctx)
	}
	release, err := caddyRelease()
	if err != nil {
		return err
	}
	if stdout, _, err := i.run(ctx, 10*time.Second, i.paths.CaddyPath, "version"); err == nil && strings.Contains(stdout, "v"+release.version) {
		i.logf("Caddy v%s already installed", release.version)
		return nil
	}
	sha := release.amd64
	if runtimeArch() == "arm64" {
		sha = release.arm64
	}
	i.logf("Installing Caddy v%s", release.version)
	if err := i.downloadCaddy(ctx, release.version, sha); err != nil {
		return err
	}
	if info, err := os.Stat(i.paths.CaddyPath); err == nil && info.Mode().IsRegular() {
		if err := copyFile(i.paths.CaddyPath, i.paths.CaddyPath+".previous", info.Mode().Perm()); err != nil {
			return err
		}
	}
	// downloadCaddy leaves the extracted binary at caddyStagedPath.
	if err := os.Rename(caddyStagedPath(i.paths.BinDir), i.paths.CaddyPath); err != nil {
		return err
	}
	if err := os.Chmod(i.paths.CaddyPath, 0o755); err != nil {
		return err
	}
	if stdout, stderr, err := i.run(ctx, 10*time.Second, i.paths.CaddyPath, "version"); err != nil {
		return i.commandError(i.paths.CaddyPath, []string{"version"}, stderr, err)
	} else {
		fmt.Fprintln(i.out, strings.TrimSpace(stdout))
	}
	return nil
}

func caddyStagedPath(binDir string) string {
	return filepath.Join(binDir, ".caddy.new")
}

func (i *Installer) downloadCaddy(ctx context.Context, version, expectedSHA string) error {
	arch := runtimeArch()
	if arch != "amd64" && arch != "arm64" {
		return fmt.Errorf("unsupported architecture: %s", arch)
	}
	url := fmt.Sprintf("https://github.com/caddyserver/caddy/releases/download/v%s/caddy_%s_linux_%s.tar.gz", version, version, arch)
	if err := os.MkdirAll(i.paths.BinDir, 0o755); err != nil {
		return err
	}
	archive, err := os.CreateTemp("", "hardvoxel-caddy-*.tar.gz")
	if err != nil {
		return err
	}
	archivePath := archive.Name()
	defer os.Remove(archivePath)
	if err := downloadToFile(ctx, i.client(), url, archive); err != nil {
		_ = archive.Close()
		return err
	}
	if err := archive.Close(); err != nil {
		return err
	}
	if err := verifyFileHash(archivePath, expectedSHA, "sha512"); err != nil {
		return fmt.Errorf("caddy download failed verification: %w", err)
	}
	staged := caddyStagedPath(i.paths.BinDir)
	_ = os.Remove(staged)
	if err := extractCaddy(archivePath, staged); err != nil {
		return err
	}
	return nil
}

func (i *Installer) nextReleaseDir() string {
	base := sanitizeReleaseName(i.options.Version)
	if base == "" {
		base = "dev"
	}
	base += "-" + i.now().Format("20060102150405")
	dir := filepath.Join(i.paths.ReleasesDir, base)
	if _, err := os.Stat(dir); err == nil {
		dir = filepath.Join(i.paths.ReleasesDir, fmt.Sprintf("%s-%d", base, os.Getpid()))
	}
	return dir
}

func (i *Installer) installRelease() error {
	return i.installReleaseAt(i.nextReleaseDir())
}

func (i *Installer) installReleaseAt(dir string) error {
	i.logf("Installing release %s", filepath.Base(dir))
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		return err
	}
	for _, name := range []string{"hardvoxel", "hardvoxel-daemon"} {
		if err := copyFile(filepath.Join(i.options.SourceDir, name), filepath.Join(dir, "bin", name), 0o755); err != nil {
			return err
		}
	}
	if sourceDeploy := filepath.Join(i.options.SourceDir, "deploy"); directoryExists(sourceDeploy) {
		if err := copyTree(sourceDeploy, filepath.Join(dir, "deploy")); err != nil {
			return err
		}
	}
	releaseJSON := fmt.Sprintf("{\"version\":%q,\"installed_at\":%q}\n", i.options.Version, i.now().UTC().Format(time.RFC3339))
	if err := os.WriteFile(filepath.Join(dir, "release.json"), []byte(releaseJSON), 0o644); err != nil {
		return err
	}
	if err := chownTree(dir, 0, 0); err != nil {
		return err
	}
	i.releaseDir = dir
	return nil
}

func chownTree(root string, uid, gid int) error {
	if os.Geteuid() != 0 {
		return nil
	}
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(path, uid, gid)
	})
}

func sanitizeReleaseName(value string) string {
	var builder strings.Builder
	for _, char := range value {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') || char == '.' || char == '_' || char == '-' {
			builder.WriteRune(char)
		} else {
			builder.WriteByte('-')
		}
	}
	result := builder.String()
	if len(result) > 64 {
		result = result[:64]
	}
	return result
}

func (i *Installer) switchRelease(target string) error {
	if info, err := os.Lstat(i.paths.CurrentLink); err == nil {
		if info.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("%s exists and is not a symlink", i.paths.CurrentLink)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	temporary := fmt.Sprintf("%s.tmp.%d", i.paths.CurrentLink, os.Getpid())
	_ = os.Remove(temporary)
	if err := os.Symlink(target, temporary); err != nil {
		return err
	}
	if err := os.Rename(temporary, i.paths.CurrentLink); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return nil
}

func (i *Installer) installWrappers() error {
	i.logf("Installing CLI binaries")
	pairs := [][2]string{
		{filepath.Join(i.paths.BinDir, "hardvoxel"), filepath.Join(i.paths.CurrentLink, "bin", "hardvoxel")},
		{filepath.Join(i.paths.BinDir, "hardvoxel-daemon"), filepath.Join(i.paths.CurrentLink, "bin", "hardvoxel-daemon")},
	}
	for _, pair := range pairs {
		if err := symlinkAtomic(pair[0], pair[1]); err != nil {
			return err
		}
	}
	fmt.Fprintln(i.out, i.options.Version)
	return nil
}

func symlinkAtomic(link, target string) error {
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		return err
	}
	temporary := fmt.Sprintf("%s.tmp.%d", link, os.Getpid())
	_ = os.Remove(temporary)
	if err := os.Symlink(target, temporary); err != nil {
		return err
	}
	if err := os.Rename(temporary, link); err != nil {
		_ = os.Remove(temporary)
		if info, statErr := os.Lstat(link); statErr == nil && info.IsDir() {
			return err
		}
		// Retry after removing a non-directory existing entry.
		if removeErr := os.Remove(link); removeErr == nil {
			if renameErr := os.Rename(temporary, link); renameErr == nil {
				return nil
			}
		}
		return err
	}
	return nil
}

func (i *Installer) installUnits() error {
	if i.hooks.installUnits != nil {
		return i.hooks.installUnits()
	}
	i.logf("Installing systemd units")
	changed := false
	for _, unit := range []string{"hardvoxel-daemon.service", "hardvoxel-caddy.service", "hardvoxel-recover.service"} {
		data, err := deploy.FS.ReadFile("systemd/" + unit)
		if err != nil {
			return err
		}
		path := filepath.Join(i.paths.SystemdDir, unit)
		existing, readErr := os.ReadFile(path)
		if readErr == nil && bytes.Equal(existing, data) {
			continue
		}
		if err := writeFileAtomic(path, data, 0o644); err != nil {
			return err
		}
		changed = true
	}
	if changed {
		_, _, err := i.run(context.Background(), time.Minute, "systemctl", "daemon-reload")
		if err != nil {
			return i.commandError("systemctl", []string{"daemon-reload"}, "", err)
		}
	}
	return nil
}

func (i *Installer) writeEnv() error {
	envPath := filepath.Join(i.paths.ConfigDir, "daemon.env")
	if i.options.Command == "upgrade" && !i.options.RuntimeExplicit {
		if _, err := os.Stat(envPath); err == nil {
			i.logf("Keeping existing daemon environment")
			return nil
		}
	}
	return writeFileAtomic(envPath, []byte("HARDVOXEL_DOCKER="+i.options.Runtime+"\n"), 0o644)
}

func (i *Installer) writeControlHost() error {
	path := filepath.Join(i.paths.ConfigDir, "control-host")
	if i.options.ControlHost != "" {
		return writeFileAtomic(path, []byte(i.options.ControlHost+"\n"), 0o644)
	}
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	if data, err := os.ReadFile(filepath.Join(i.paths.ConfigDir, "caddy.json")); err == nil {
		if host := controlHostFromCaddy(data); host != "" {
			if err := writeFileAtomic(path, []byte(host+"\n"), 0o644); err != nil {
				return err
			}
			i.logf("Recorded control-plane hostname %s", host)
			return nil
		}
	}
	i.warnf("control-plane hostname is unknown; app domains will not be checked against it")
	return nil
}

func (i *Installer) startServices(ctx context.Context) error {
	if i.hooks.startServices != nil {
		return i.hooks.startServices(ctx)
	}
	i.logf("Starting services")
	if _, stderr, err := i.run(ctx, time.Minute, "systemctl", "enable", "hardvoxel-caddy.service", "hardvoxel-recover.service", "hardvoxel-daemon.service"); err != nil {
		return i.commandError("systemctl", []string{"enable", "hardvoxel-caddy.service", "hardvoxel-recover.service", "hardvoxel-daemon.service"}, stderr, err)
	}
	if i.options.Command == "install" {
		_ = os.Remove(i.paths.CaddyAdminSocket)
		_ = os.Remove(i.paths.AdminSocket)
		if _, stderr, err := i.run(ctx, time.Minute, "systemctl", "restart", "hardvoxel-caddy.service"); err != nil {
			i.journal(ctx, "hardvoxel-caddy.service")
			return i.commandError("systemctl", []string{"restart", "hardvoxel-caddy.service"}, stderr, err)
		}
		if err := i.waitCaddy(ctx); err != nil {
			i.journal(ctx, "hardvoxel-caddy.service")
			return err
		}
	} else if i.options.UpgradeBinaries {
		i.logf("Restarting Caddy for the binary update")
		if _, stderr, err := i.run(ctx, time.Minute, "systemctl", "restart", "hardvoxel-caddy.service"); err != nil {
			i.journal(ctx, "hardvoxel-caddy.service")
			return i.commandError("systemctl", []string{"restart", "hardvoxel-caddy.service"}, stderr, err)
		}
		if err := i.waitCaddy(ctx); err != nil {
			i.journal(ctx, "hardvoxel-caddy.service")
			return err
		}
	} else if _, _, err := i.run(ctx, time.Minute, "systemctl", "is-active", "--quiet", "hardvoxel-caddy.service"); err != nil {
		i.warnf("Caddy was not running; starting it")
		_, _, _ = i.run(ctx, time.Minute, "systemctl", "start", "hardvoxel-caddy.service")
	}
	if _, stderr, err := i.run(ctx, time.Minute, "systemctl", "restart", "hardvoxel-daemon.service"); err != nil {
		i.journal(ctx, "hardvoxel-daemon.service")
		return i.commandError("systemctl", []string{"restart", "hardvoxel-daemon.service"}, stderr, err)
	}
	if err := i.waitDaemon(ctx); err != nil {
		i.journal(ctx, "hardvoxel-daemon.service")
		return err
	}
	return nil
}

func (i *Installer) journal(ctx context.Context, unit string) {
	stdout, stderr, err := i.run(ctx, 10*time.Second, "journalctl", "-u", unit, "-n", "50", "--no-pager")
	if err != nil && stdout == "" {
		stdout = stderr
	}
	if strings.TrimSpace(stdout) != "" {
		fmt.Fprintln(i.errOut, strings.TrimRight(stdout, "\n"))
	}
}

func (i *Installer) waitDaemon(ctx context.Context) error {
	if i.hooks.waitDaemon != nil {
		return i.hooks.waitDaemon(ctx)
	}
	baseClient := i.client()
	client := *baseClient
	client.Timeout = 2 * time.Second
	deadline := time.Now().Add(30 * time.Second)
	for {
		requestCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		request, _ := newRequest(requestCtx, "http://127.0.0.1:8787/v1/health")
		response, err := client.Do(request)
		cancel()
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == 200 {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return errors.New("daemon did not become healthy")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (i *Installer) waitCaddy(ctx context.Context) error {
	if i.hooks.waitCaddy != nil {
		return i.hooks.waitCaddy(ctx)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		if info, err := os.Stat(i.paths.CaddyAdminSocket); err == nil && info.Mode()&os.ModeSocket != 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("caddy admin socket did not become ready")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (i *Installer) backupState(ctx context.Context) error {
	if i.hooks.backupState != nil {
		return i.hooks.backupState(ctx)
	}
	statePath := filepath.Join(i.paths.StateDir, "state.db")
	if _, err := os.Stat(statePath); err != nil {
		if os.IsNotExist(err) {
			i.logf("No state database yet; nothing to back up")
			return nil
		}
		return err
	}
	base := i.now().Format("20060102150405") + "-" + strconv.Itoa(os.Getpid())
	backupDir := filepath.Join(i.paths.StateDir, "backups", base)
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return err
	}
	target := filepath.Join(backupDir, "state.db")
	store, err := state.Open(statePath)
	if err == nil {
		backupErr := store.Backup(ctx, target)
		_ = store.Close()
		if backupErr == nil {
			_ = os.Chmod(target, 0o600)
			_ = applyOwner(target, "root", adminGroup)
			i.backupDir = backupDir
			i.logf("Backed up state to %s", target)
			return nil
		}
	}
	_ = os.Remove(target)
	i.warnf("binary backup failed; copying the database files directly")
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		source := statePath + suffix
		if _, statErr := os.Stat(source); statErr != nil {
			continue
		}
		if err := copyFile(source, target+suffix, 0o600); err != nil {
			return err
		}
	}
	i.backupDir = backupDir
	i.logf("Backed up state files to %s", backupDir)
	return nil
}

func (i *Installer) restoreState(ctx context.Context) error {
	if i.hooks.restoreState != nil {
		return i.hooks.restoreState(ctx)
	}
	if i.backupDir == "" {
		return errors.New("no state backup is available to restore")
	}
	backupStatePath := filepath.Join(i.backupDir, "state.db")
	if _, err := os.Stat(backupStatePath); err != nil {
		return err
	}
	i.logf("Restoring state from %s", i.backupDir)
	_, _, _ = i.run(ctx, time.Minute, "systemctl", "stop", "hardvoxel-daemon.service")
	statePath := filepath.Join(i.paths.StateDir, "state.db")
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		_ = os.Remove(statePath + suffix)
	}
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		source := backupStatePath + suffix
		if _, err := os.Stat(source); err != nil {
			continue
		}
		if err := copyFile(source, statePath+suffix, 0o600); err != nil {
			return err
		}
	}
	if err := os.Chmod(statePath, 0o600); err != nil {
		return err
	}
	return applyOwner(statePath, "root", adminGroup)
}

func (i *Installer) restoreCaddyBinaries() bool {
	previous := i.paths.CaddyPath + ".previous"
	if info, err := os.Stat(previous); err == nil && info.Mode().IsRegular() {
		if copyFile(previous, i.paths.CaddyPath, 0o755) == nil {
			_ = os.Remove(previous)
			return true
		}
	}
	return false
}

func (i *Installer) cleanupCaddyBackups() {
	_ = os.Remove(i.paths.CaddyPath + ".previous")
}

func (i *Installer) cleanupReleases() {
	current, _ := filepath.EvalSymlinks(i.paths.CurrentLink)
	entries, err := os.ReadDir(i.paths.ReleasesDir)
	if err != nil {
		return
	}
	type releaseEntry struct {
		path string
		mod  time.Time
	}
	releases := []releaseEntry{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		releases = append(releases, releaseEntry{path: filepath.Join(i.paths.ReleasesDir, entry.Name()), mod: info.ModTime()})
	}
	sort.Slice(releases, func(a, b int) bool { return releases[a].mod.After(releases[b].mod) })
	for index, release := range releases {
		if index < 5 || release.path == current {
			continue
		}
		_ = os.RemoveAll(release.path)
	}
}

func (i *Installer) removeFailedRelease() {
	if i.releaseDir == "" {
		return
	}
	cleanRoot := filepath.Clean(i.paths.ReleasesDir) + string(os.PathSeparator)
	cleanRelease := filepath.Clean(i.releaseDir)
	if !strings.HasPrefix(cleanRelease, cleanRoot) {
		return
	}
	if i.previousRelease != "" {
		if resolved, err := filepath.EvalSymlinks(i.releaseDir); err == nil && resolved == i.previousRelease {
			return
		}
	}
	_ = os.RemoveAll(cleanRelease)
}

func copyFile(source, target string, mode os.FileMode) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	output, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".*")
	if err != nil {
		return err
	}
	tempPath := output.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tempPath)
		}
	}()
	if _, err := io.Copy(output, input); err != nil {
		_ = output.Close()
		return err
	}
	if err := output.Chmod(mode); err != nil {
		_ = output.Close()
		return err
	}
	if err := output.Sync(); err != nil {
		_ = output.Close()
		return err
	}
	if err := output.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, target); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func copyTree(source, target string) error {
	return filepath.WalkDir(source, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		destination := filepath.Join(target, rel)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		switch {
		case entry.IsDir():
			return os.MkdirAll(destination, info.Mode().Perm())
		case info.Mode().IsRegular():
			return copyFile(path, destination, info.Mode().Perm())
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, destination)
		default:
			return nil
		}
	})
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tempPath := temporary.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tempPath)
		}
	}()
	if _, err := temporary.Write(data); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Chmod(mode); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func directoryExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

const adminGroup = "hardvoxel"
