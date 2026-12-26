package installer

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func extractCaddyBinary(archivePath, target string) error {
	archive, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer archive.Close()
	gzipReader, err := gzip.NewReader(archive)
	if err != nil {
		return err
	}
	defer gzipReader.Close()
	reader := tar.NewReader(gzipReader)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return fmt.Errorf("caddy archive does not contain caddy binary")
		}
		if err != nil {
			return err
		}
		if filepath.Base(header.Name) != "caddy" || header.Typeflag != tar.TypeReg {
			continue
		}
		if header.Size < 0 || header.Size > 512<<20 {
			return fmt.Errorf("caddy archive entry has invalid size")
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		output, err := os.CreateTemp(filepath.Dir(target), ".caddy-extract-*")
		if err != nil {
			return err
		}
		tempPath := output.Name()
		success := false
		defer func() {
			_ = output.Close()
			if !success {
				_ = os.Remove(tempPath)
			}
		}()
		if _, err := io.Copy(output, reader); err != nil {
			return err
		}
		if err := output.Chmod(0o755); err != nil {
			return err
		}
		if err := output.Close(); err != nil {
			return err
		}
		if err := os.Rename(tempPath, target); err != nil {
			return err
		}
		success = true
		return nil
	}
}
