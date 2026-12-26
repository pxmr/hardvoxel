package installer

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"runtime"
	"strings"
)

func runtimeArch() string {
	return runtime.GOARCH
}

func (i *Installer) client() *http.Client {
	if i.host.HTTP != nil {
		return i.host.HTTP
	}
	return &http.Client{}
}

func downloadToFile(ctx context.Context, client *http.Client, url string, destination io.Writer) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("download %s returned %s", url, response.Status)
	}
	_, err = io.Copy(destination, response.Body)
	return err
}

func verifyFileHash(path, expected, algorithm string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	var hasher hash.Hash
	switch algorithm {
	case "sha256":
		hasher = sha256.New()
	case "sha512":
		hasher = sha512.New()
	default:
		return fmt.Errorf("unsupported hash algorithm %s", algorithm)
	}
	if _, err := io.Copy(hasher, file); err != nil {
		return err
	}
	actual := hex.EncodeToString(hasher.Sum(nil))
	if !strings.EqualFold(actual, expected) {
		return fmt.Errorf("%s mismatch: got %s, want %s", algorithm, actual, expected)
	}
	return nil
}

func extractCaddy(archivePath, target string) error {
	// Implemented in caddy_extract.go to keep tar/gzip imports local.
	return extractCaddyBinary(archivePath, target)
}

func newRequest(ctx context.Context, url string) (*http.Request, error) {
	return http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
}
