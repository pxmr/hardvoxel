package runtime

import (
	"archive/tar"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// VolumeTransfer is implemented by runtimes that can back up and restore
// named volumes as tar streams.
type VolumeTransfer interface {
	BackupVolume(ctx context.Context, name string, w io.Writer) error
	RestoreVolume(ctx context.Context, name string, r io.Reader) error
}

var (
	_ VolumeTransfer = (*CLI)(nil)
	_ VolumeTransfer = (*Engine)(nil)
)

func validateVolumeRoot(name, root string) (string, error) {
	info, err := os.Stat(root)
	if err != nil {
		return "", &Error{Code: "not_found", Message: fmt.Sprintf("volume %q mountpoint is unavailable: %v", name, err)}
	}
	if !info.IsDir() {
		return "", &Error{Code: "failed", Message: fmt.Sprintf("volume %q mountpoint is not a directory", name)}
	}
	return root, nil
}

func (r *CLI) volumeMountpoint(ctx context.Context, name string) (string, error) {
	stdout, _, err := r.command(ctx, time.Minute, "volume", "inspect", name)
	if err != nil {
		return "", err
	}
	var entries []struct {
		Mountpoint string `json:"Mountpoint"`
	}
	if err := json.Unmarshal([]byte(stdout), &entries); err != nil || len(entries) == 0 || entries[0].Mountpoint == "" {
		return "", &Error{Code: "failed", Message: r.Command + " volume inspect returned invalid JSON"}
	}
	return validateVolumeRoot(name, entries[0].Mountpoint)
}

// BackupVolume writes a tar archive of the named volume to w.
func (r *CLI) BackupVolume(ctx context.Context, name string, w io.Writer) error {
	root, err := r.volumeMountpoint(ctx, name)
	if err != nil {
		return err
	}
	return backupVolumeRoot(ctx, name, root, w)
}

func backupVolumeRoot(ctx context.Context, name, root string, w io.Writer) error {
	writer := tar.NewWriter(w)
	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if path == root {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		header.Name = filepath.ToSlash(rel)
		switch {
		case info.IsDir():
			header.Name += "/"
			if err := writer.WriteHeader(header); err != nil {
				return err
			}
		case info.Mode().IsRegular():
			if err := writer.WriteHeader(header); err != nil {
				return err
			}
			file, err := os.Open(path)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(writer, file)
			closeErr := file.Close()
			if copyErr != nil {
				return copyErr
			}
			return closeErr
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			header, err = tar.FileInfoHeader(info, target)
			if err != nil {
				return err
			}
			header.Name = filepath.ToSlash(rel)
			return writer.WriteHeader(header)
		default:
			return fmt.Errorf("volume %q contains unsupported file type: %s", name, rel)
		}
		return nil
	})
	closeErr := writer.Close()
	if walkErr != nil {
		return walkErr
	}
	return closeErr
}

// RestoreVolume replaces the named volume contents from a tar stream.
func (r *CLI) RestoreVolume(ctx context.Context, name string, src io.Reader) error {
	root, err := r.volumeMountpoint(ctx, name)
	if err != nil {
		return err
	}
	return restoreVolumeRoot(ctx, name, root, src)
}

func restoreVolumeRoot(ctx context.Context, name, root string, src io.Reader) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
			return err
		}
	}

	reader := tar.NewReader(src)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := cleanTarPath(header.Name)
		if err != nil {
			return err
		}
		target := filepath.Join(root, rel)
		if err := ensureSafeParents(root, target); err != nil {
			return err
		}
		mode := os.FileMode(header.Mode) & 0o777
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			if err := os.Chmod(target, mode); err != nil {
				return err
			}
		case tar.TypeReg:
			file, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(file, reader)
			closeErr := file.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
			if err := os.Chmod(target, mode); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if _, err := os.Lstat(target); err == nil {
				return fmt.Errorf("restore archive has duplicate entry %q", rel)
			}
			if err := os.Symlink(header.Linkname, target); err != nil {
				return err
			}
		default:
			return fmt.Errorf("restore archive contains unsupported entry %q", header.Name)
		}
	}
}

func cleanTarPath(name string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(name))
	if clean == "" || clean == "." || filepath.IsAbs(clean) || clean == ".." ||
		strings.HasPrefix(clean, ".."+string(os.PathSeparator)) {
		return "", fmt.Errorf("restore archive contains unsafe path %q", name)
	}
	return clean, nil
}

func ensureSafeParents(root, target string) error {
	parent := filepath.Dir(target)
	rel, err := filepath.Rel(root, parent)
	if err != nil {
		return err
	}
	if rel == "." {
		return nil
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return fmt.Errorf("restore archive path escapes volume")
	}
	current := root
	for _, part := range strings.Split(rel, string(os.PathSeparator)) {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if os.IsNotExist(err) {
			if err := os.Mkdir(current, 0o755); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("restore archive would traverse non-directory path %q", rel)
		}
	}
	return nil
}

func (e *Engine) volumeMountpoint(ctx context.Context, name string) (string, error) {
	response, err := e.do(ctx, http.MethodGet, "/volumes/"+url.PathEscape(name), nil, nil, time.Minute)
	if err != nil {
		return "", err
	}
	var parsed struct {
		Mountpoint string `json:"Mountpoint"`
	}
	if err := json.Unmarshal(response.Body, &parsed); err != nil || parsed.Mountpoint == "" {
		return "", &Error{Code: "failed", Message: "engine volume inspect returned invalid JSON"}
	}
	return validateVolumeRoot(name, parsed.Mountpoint)
}

// BackupVolume writes a tar archive of the named volume to w.
func (e *Engine) BackupVolume(ctx context.Context, name string, w io.Writer) error {
	root, err := e.volumeMountpoint(ctx, name)
	if err != nil {
		return err
	}
	return backupVolumeRoot(ctx, name, root, w)
}

// RestoreVolume replaces the named volume contents from a tar stream.
func (e *Engine) RestoreVolume(ctx context.Context, name string, src io.Reader) error {
	root, err := e.volumeMountpoint(ctx, name)
	if err != nil {
		return err
	}
	return restoreVolumeRoot(ctx, name, root, src)
}
