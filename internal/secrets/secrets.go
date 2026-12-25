package secrets

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"time"
)

var (
	projectRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	secretRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	versionRE = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

const maxSecretBytes = 64 * 1024

// Error carries an HTTP status for the local admin API.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

// Info describes a stored secret without exposing its value.
type Info struct {
	Name      string `json:"name"`
	Version   string `json:"version,omitempty"`
	Size      int64  `json:"size"`
	UpdatedAt string `json:"updated_at"`
}

// Store manages project-scoped secret files.
type Store struct {
	root string
}

func NewStore(root string) *Store {
	return &Store{root: root}
}

func (s *Store) projectDir(project string) (string, error) {
	if !projectRE.MatchString(project) {
		return "", &Error{Status: 400, Message: fmt.Sprintf("invalid project name %q", project)}
	}
	return filepath.Join(s.root, project), nil
}

func (s *Store) secretPath(project, name string) (string, error) {
	if !secretRE.MatchString(name) {
		return "", &Error{
			Status:  400,
			Message: fmt.Sprintf("invalid secret name %q; use lowercase letters, digits, \"_\" or \"-\"", name),
		}
	}
	directory, err := s.projectDir(project)
	if err != nil {
		return "", err
	}
	return filepath.Join(directory, name), nil
}

func (s *Store) versionDir(project, name string) (string, error) {
	directory, err := s.projectDir(project)
	if err != nil {
		return "", err
	}
	if !secretRE.MatchString(name) {
		return "", &Error{Status: 400, Message: fmt.Sprintf("invalid secret name %q", name)}
	}
	return filepath.Join(directory, ".versions", name), nil
}

func (s *Store) versionPath(project, name, version string) (string, error) {
	if !versionRE.MatchString(version) {
		return "", &Error{Status: 400, Message: "invalid secret version"}
	}
	directory, err := s.versionDir(project, name)
	if err != nil {
		return "", err
	}
	return filepath.Join(directory, version), nil
}

func writeSecretFile(path, value string) error {
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(directory, 0o700)
	temporary, err := os.CreateTemp(directory, "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(temporaryPath)
		}
	}()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.WriteString(value); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return err
	}
	cleanup = false
	return os.Chmod(path, 0o600)
}

func versionDigest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// List returns secret names and metadata, never values.
func (s *Store) List(project string) ([]Info, error) {
	directory, err := s.projectDir(project)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []Info{}, nil
		}
		return nil, err
	}

	result := make([]Info, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || entry.Name()[0] == '.' {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			continue
		}
		result = append(result, Info{
			Name:      entry.Name(),
			Size:      info.Size(),
			UpdatedAt: info.ModTime().UTC().Format(time.RFC3339Nano),
		})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, nil
}

// Set atomically writes a secret with mode 0600.
func (s *Store) Set(project, name, value string) (Info, error) {
	if value == "" {
		return Info{}, &Error{Status: 400, Message: "secret value is required"}
	}
	if len(value) > maxSecretBytes {
		return Info{}, &Error{Status: 400, Message: "secret value is too large"}
	}

	directory, err := s.projectDir(project)
	if err != nil {
		return Info{}, err
	}
	path, err := s.secretPath(project, name)
	if err != nil {
		return Info{}, err
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return Info{}, err
	}
	_ = os.Chmod(directory, 0o700)

	version := versionDigest(value)
	versionPath, err := s.versionPath(project, name, version)
	if err != nil {
		return Info{}, err
	}
	if err := writeSecretFile(versionPath, value); err != nil {
		return Info{}, err
	}
	if err := writeSecretFile(path, value); err != nil {
		return Info{}, err
	}
	return Info{
		Name: name, Version: version, Size: int64(len(value)),
		UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}, nil
}

// Version returns the content-addressed version of the current secret,
// creating the immutable version file if needed.
func (s *Store) Version(project, name string) (string, error) {
	value, err := s.Read(project, name)
	if err != nil {
		return "", err
	}
	version := versionDigest(value)
	path, err := s.versionPath(project, name, version)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := writeSecretFile(path, value); err != nil {
			return "", err
		}
	} else if err != nil {
		return "", err
	}
	return version, nil
}

// ReadVersion reads an immutable version of a secret.
func (s *Store) ReadVersion(project, name, version string) (string, error) {
	path, err := s.versionPath(project, name, version)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", &Error{Status: 404, Message: "secret version not found"}
		}
		return "", err
	}
	return string(data), nil
}

// Read returns a secret value.
func (s *Store) Read(project, name string) (string, error) {
	path, err := s.secretPath(project, name)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", &Error{Status: 404, Message: "secret not found"}
		}
		return "", err
	}
	return string(data), nil
}

// Remove deletes a secret.
func (s *Store) Remove(project, name string) error {
	path, err := s.secretPath(project, name)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &Error{Status: 404, Message: "secret not found"}
		}
		return err
	}
	if directory, err := s.versionDir(project, name); err == nil {
		_ = os.RemoveAll(directory)
	}
	return nil
}
