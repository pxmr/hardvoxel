// Package backup creates and restores authenticated, encrypted backups
// containing SQLite state and project secret files.
package backup

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/pxmr/hardvoxel/internal/state"
)

var (
	magic             = []byte("HVBAK001")
	formatVersion     = 1
	pbkdf2Iterations  = 600_000
	maxArchiveEntries = 100_000
	maxManifestBytes  = 1 << 20
	chunkSize         = 64 * 1024
	projectNameRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	secretNameRE      = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	secretVersionRE   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type manifest struct {
	Format          string   `json:"format"`
	Version         int      `json:"version"`
	CreatedAt       string   `json:"created_at"`
	IncludesSecrets bool     `json:"includes_secrets"`
	Entries         []string `json:"entries"`
}

// CreateEncrypted writes an encrypted archive containing the SQLite state,
// project secret files, and a manifest. It never writes unencrypted data to
// the destination path.
func CreateEncrypted(ctx context.Context, statePath, secretsPath, target, passphrase string) error {
	if passphrase == "" {
		return errors.New("a backup passphrase is required")
	}
	if target == "" {
		return errors.New("backup target is required")
	}
	if info, err := os.Stat(secretsPath); err != nil {
		return fmt.Errorf("secrets directory: %w", err)
	} else if !info.IsDir() {
		return fmt.Errorf("secrets path is not a directory: %s", secretsPath)
	}

	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	workDir, err := os.MkdirTemp(dir, ".hardvoxel-backup-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(workDir)
	if err := os.Chmod(workDir, 0o700); err != nil {
		return err
	}

	plaintextPath := filepath.Join(workDir, "archive.tar.gz")
	if err := buildArchive(ctx, statePath, secretsPath, plaintextPath); err != nil {
		return err
	}
	defer os.Remove(plaintextPath)

	temporary, err := os.CreateTemp(dir, ".hardvoxel-backup-target-*")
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
	if err := encryptFile(plaintextPath, temporary, passphrase); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, target); err != nil {
		return err
	}
	cleanup = false
	return os.Chmod(target, 0o600)
}

func buildArchive(ctx context.Context, statePath, secretsPath, target string) error {
	store, err := state.Open(statePath)
	if err != nil {
		return err
	}
	workDir, err := os.MkdirTemp(filepath.Dir(target), ".hardvoxel-state-*")
	if err != nil {
		_ = store.Close()
		return err
	}
	defer os.RemoveAll(workDir)
	backupState := filepath.Join(workDir, "state.db")
	if err := store.Backup(ctx, backupState); err != nil {
		_ = store.Close()
		return err
	}
	if err := store.Close(); err != nil {
		return err
	}
	if err := os.Chmod(backupState, 0o600); err != nil {
		return err
	}

	type secretEntry struct {
		rel  string
		path string
	}
	entries := []secretEntry{}
	err = filepath.WalkDir(secretsPath, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if path == secretsPath {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(secretsPath, path)
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("secrets directory contains unsupported file: %s", rel)
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		validCurrent := len(parts) == 2 && projectNameRE.MatchString(parts[0]) && secretNameRE.MatchString(parts[1])
		validVersion := len(parts) == 4 && parts[1] == ".versions" &&
			projectNameRE.MatchString(parts[0]) && secretNameRE.MatchString(parts[2]) &&
			secretVersionRE.MatchString(parts[3])
		if !validCurrent && !validVersion {
			return fmt.Errorf("invalid secret path: %s", rel)
		}
		entries = append(entries, secretEntry{rel: filepath.ToSlash(rel), path: path})
		return nil
	})
	if err != nil {
		return err
	}

	file, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	gzipWriter := gzip.NewWriter(file)
	tarWriter := tar.NewWriter(gzipWriter)
	names := []string{"manifest.json", "state.db"}
	for _, entry := range entries {
		names = append(names, "secrets/"+entry.rel)
	}
	manifestData, err := json.Marshal(manifest{
		Format: "hardvoxel-backup", Version: formatVersion,
		CreatedAt:       time.Now().UTC().Format(time.RFC3339Nano),
		IncludesSecrets: true, Entries: names,
	})
	if err != nil {
		_ = file.Close()
		return err
	}
	closeWithErr := func(writeErr error) error {
		if closeErr := tarWriter.Close(); writeErr == nil {
			writeErr = closeErr
		}
		if closeErr := gzipWriter.Close(); writeErr == nil {
			writeErr = closeErr
		}
		if closeErr := file.Close(); writeErr == nil {
			writeErr = closeErr
		}
		return writeErr
	}
	if err := writeBytesTar(tarWriter, "manifest.json", manifestData, 0o600); err != nil {
		return closeWithErr(err)
	}
	if err := writeFileTar(tarWriter, "state.db", backupState); err != nil {
		return closeWithErr(err)
	}
	for _, entry := range entries {
		if err := writeFileTar(tarWriter, "secrets/"+entry.rel, entry.path); err != nil {
			return closeWithErr(err)
		}
	}
	return closeWithErr(nil)
}

func writeBytesTar(tarWriter *tar.Writer, name string, data []byte, mode int64) error {
	if err := tarWriter.WriteHeader(&tar.Header{
		Name: name, Mode: mode, Size: int64(len(data)), Typeflag: tar.TypeReg,
	}); err != nil {
		return err
	}
	_, err := tarWriter.Write(data)
	return err
}

func writeFileTar(tarWriter *tar.Writer, name, path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if err := tarWriter.WriteHeader(&tar.Header{
		Name: name, Mode: 0o600, Size: info.Size(), Typeflag: tar.TypeReg,
	}); err != nil {
		return err
	}
	_, err = io.Copy(tarWriter, file)
	return err
}

func encryptFile(plaintextPath string, output io.Writer, passphrase string) error {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	noncePrefix := make([]byte, 4)
	if _, err := rand.Read(noncePrefix); err != nil {
		return err
	}
	key, err := pbkdf2.Key(sha256.New, passphrase, salt, pbkdf2Iterations, 32)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	header := make([]byte, 0, len(magic)+1+len(salt)+len(noncePrefix)+4)
	header = append(header, magic...)
	header = append(header, byte(formatVersion))
	header = append(header, salt...)
	header = append(header, noncePrefix...)
	header = binary.BigEndian.AppendUint32(header, uint32(pbkdf2Iterations))
	if _, err := output.Write(header); err != nil {
		return err
	}

	plaintext, err := os.Open(plaintextPath)
	if err != nil {
		return err
	}
	defer plaintext.Close()
	reader := bufio.NewReaderSize(plaintext, chunkSize*2)
	buffer := make([]byte, chunkSize)
	index := uint64(0)
	for {
		n, readErr := io.ReadFull(reader, buffer)
		if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
			return readErr
		}
		final := false
		if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
			final = true
		} else {
			if _, peekErr := reader.Peek(1); peekErr == io.EOF {
				final = true
			} else if peekErr != nil {
				return peekErr
			}
		}
		nonce := makeNonce(noncePrefix, index)
		aad := makeAAD(header, index, final)
		sealed := aead.Seal(nil, nonce, buffer[:n], aad)
		record := make([]byte, 5+len(sealed))
		if final {
			record[0] = 1
		}
		binary.BigEndian.PutUint32(record[1:5], uint32(len(sealed)))
		copy(record[5:], sealed)
		if _, err := output.Write(record); err != nil {
			return err
		}
		index++
		if final {
			return nil
		}
	}
}

func makeNonce(prefix []byte, index uint64) []byte {
	nonce := make([]byte, 12)
	copy(nonce[:4], prefix)
	binary.BigEndian.PutUint64(nonce[4:], index)
	return nonce
}

func makeAAD(header []byte, index uint64, final bool) []byte {
	aad := make([]byte, len(header)+9)
	copy(aad, header)
	binary.BigEndian.PutUint64(aad[len(header):len(header)+8], index)
	if final {
		aad[len(aad)-1] = 1
	}
	return aad
}

// RestoreEncrypted decrypts an archive and restores state.db and the secrets
// directory. The caller must confirm overwrite when targets exist.
func RestoreEncrypted(archivePath, statePath, secretsPath, passphrase string, overwrite bool) error {
	if passphrase == "" {
		return errors.New("a backup passphrase is required")
	}
	if statePath == "" || secretsPath == "" {
		return errors.New("state and secrets paths are required")
	}
	if !overwrite {
		if _, err := os.Stat(statePath); err == nil {
			return fmt.Errorf("state file already exists: %s (use --yes to overwrite)", statePath)
		} else if !os.IsNotExist(err) {
			return err
		}
		if _, err := os.Stat(secretsPath); err == nil {
			return fmt.Errorf("secrets directory already exists: %s (use --yes to overwrite)", secretsPath)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	source, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer source.Close()
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(secretsPath), 0o700); err != nil {
		return err
	}
	workDir, err := os.MkdirTemp(filepath.Dir(statePath), ".hardvoxel-restore-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(workDir)
	if err := os.Chmod(workDir, 0o700); err != nil {
		return err
	}
	plaintextPath := filepath.Join(workDir, "archive.tar.gz")
	plaintext, err := os.OpenFile(plaintextPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := decryptStream(source, plaintext, passphrase); err != nil {
		_ = plaintext.Close()
		return err
	}
	if err := plaintext.Close(); err != nil {
		return err
	}
	if err := extractArchive(plaintextPath, workDir); err != nil {
		return err
	}
	extractedState := filepath.Join(workDir, "state.db")
	extractedSecrets := filepath.Join(workDir, "secrets")
	if _, err := os.Stat(extractedState); err != nil {
		return errors.New("archive does not contain state.db")
	}
	if _, err := os.Stat(extractedSecrets); os.IsNotExist(err) {
		if err := os.Mkdir(extractedSecrets, 0o700); err != nil {
			return err
		}
	}
	if overwrite {
		_ = os.RemoveAll(secretsPath)
	}
	if err := os.Rename(extractedSecrets, secretsPath); err != nil {
		return err
	}
	if err := os.Chmod(secretsPath, 0o700); err != nil {
		return err
	}
	if err := os.Rename(extractedState, statePath); err != nil {
		return err
	}
	return os.Chmod(statePath, 0o600)
}

func decryptStream(source io.Reader, output io.Writer, passphrase string) error {
	headerLen := len(magic) + 1 + 16 + 4 + 4
	header := make([]byte, headerLen)
	if _, err := io.ReadFull(source, header); err != nil {
		return errors.New("invalid backup archive header")
	}
	if string(header[:len(magic)]) != string(magic) || int(header[len(magic)]) != formatVersion {
		return errors.New("unsupported backup archive format")
	}
	salt := header[len(magic)+1 : len(magic)+17]
	noncePrefix := header[len(magic)+17 : len(magic)+21]
	iterations := int(binary.BigEndian.Uint32(header[len(magic)+21 : headerLen]))
	if iterations < 100_000 || iterations > 2_000_000 {
		return errors.New("unsupported backup archive key derivation settings")
	}
	key, err := pbkdf2.Key(sha256.New, passphrase, salt, iterations, 32)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	index := uint64(0)
	for {
		recordHeader := make([]byte, 5)
		if _, err := io.ReadFull(source, recordHeader); err != nil {
			return errors.New("backup archive is truncated or corrupt")
		}
		final := recordHeader[0] == 1
		if recordHeader[0] != 0 && recordHeader[0] != 1 {
			return errors.New("backup archive is corrupt")
		}
		sealedLen := int(binary.BigEndian.Uint32(recordHeader[1:5]))
		if sealedLen < aead.Overhead() || sealedLen > chunkSize+aead.Overhead() {
			return errors.New("backup archive is corrupt")
		}
		sealed := make([]byte, sealedLen)
		if _, err := io.ReadFull(source, sealed); err != nil {
			return errors.New("backup archive is truncated or corrupt")
		}
		nonce := makeNonce(noncePrefix, index)
		plaintext, err := aead.Open(nil, nonce, sealed, makeAAD(header, index, final))
		if err != nil {
			return errors.New("could not decrypt backup archive: wrong passphrase or corrupt archive")
		}
		if _, err := output.Write(plaintext); err != nil {
			return err
		}
		index++
		if final {
			var extra [1]byte
			if _, err := source.Read(extra[:]); err != io.EOF {
				return errors.New("backup archive has trailing data")
			}
			return nil
		}
	}
}

func extractArchive(archivePath, workDir string) error {
	file, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer file.Close()
	gzipReader, err := gzip.NewReader(file)
	if err != nil {
		return fmt.Errorf("invalid backup archive: %w", err)
	}
	defer gzipReader.Close()
	reader := tar.NewReader(gzipReader)
	seenManifest := false
	seenState := false
	entries := 0
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("invalid backup archive: %w", err)
		}
		entries++
		if entries > maxArchiveEntries {
			return errors.New("backup archive contains too many entries")
		}
		if header.Typeflag != tar.TypeReg {
			return fmt.Errorf("backup archive contains unsupported entry %q", header.Name)
		}
		switch {
		case header.Name == "manifest.json":
			if seenManifest {
				return errors.New("backup archive has duplicate manifest")
			}
			seenManifest = true
			data, err := readLimited(reader, int64(maxManifestBytes))
			if err != nil {
				return err
			}
			var manifestValue manifest
			if err := json.Unmarshal(data, &manifestValue); err != nil || manifestValue.Format != "hardvoxel-backup" ||
				manifestValue.Version != formatVersion || !manifestValue.IncludesSecrets {
				return errors.New("backup archive manifest is invalid")
			}
		case header.Name == "state.db":
			if seenState {
				return errors.New("backup archive has duplicate state")
			}
			seenState = true
			target := filepath.Join(workDir, "state.db")
			if err := extractRegularFile(reader, target); err != nil {
				return err
			}
		case strings.HasPrefix(header.Name, "secrets/"):
			rel := strings.TrimPrefix(header.Name, "secrets/")
			parts := strings.Split(rel, "/")
			validCurrent := len(parts) == 2 && projectNameRE.MatchString(parts[0]) && secretNameRE.MatchString(parts[1])
			validVersion := len(parts) == 4 && parts[1] == ".versions" &&
				projectNameRE.MatchString(parts[0]) && secretNameRE.MatchString(parts[2]) &&
				secretVersionRE.MatchString(parts[3])
			if !validCurrent && !validVersion {
				return fmt.Errorf("backup archive contains invalid secret path %q", header.Name)
			}
			target := filepath.Join(append([]string{workDir, "secrets"}, parts...)...)
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return err
			}
			if err := extractRegularFile(reader, target); err != nil {
				return err
			}
		default:
			return fmt.Errorf("backup archive contains unexpected entry %q", header.Name)
		}
	}
	if !seenManifest {
		return errors.New("backup archive is missing manifest")
	}
	if !seenState {
		return errors.New("backup archive is missing state.db")
	}
	return nil
}

func readLimited(reader io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("backup archive entry is too large")
	}
	return data, nil
}

func extractRegularFile(reader io.Reader, target string) error {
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
	return os.Chmod(target, 0o600)
}
