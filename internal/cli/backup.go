package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/pxmr/hardvoxel/internal/backup"
	"github.com/pxmr/hardvoxel/internal/state"
)

func backupCommand(ctx context.Context, flags Flags, out io.Writer) error {
	if flags.StatePath == "" || flags.To == "" {
		return fmt.Errorf("usage: hardvoxel backup --state <path> --to <path>")
	}
	if flags.IncludeSecrets {
		if flags.SecretsPath == "" {
			return fmt.Errorf("--secrets is required with --include-secrets")
		}
		passphrase, err := readPassphrase(flags, "Backup passphrase: ")
		if err != nil {
			return err
		}
		if err := backup.CreateEncrypted(ctx, flags.StatePath, flags.SecretsPath, flags.To, passphrase); err != nil {
			return err
		}
		fmt.Fprintf(out, "Backed up state and encrypted secrets to %s\n", flags.To)
		fmt.Fprintln(out, "warning: archive contains encrypted secrets; store the passphrase separately.")
		return nil
	}
	store, err := state.Open(flags.StatePath)
	if err != nil {
		return err
	}
	defer store.Close()

	if err := store.Backup(ctx, flags.To); err != nil {
		return err
	}
	if err := os.Chmod(flags.To, 0o600); err != nil {
		return err
	}
	fmt.Fprintf(out, "Backed up state to %s\n", flags.To)
	return nil
}

func restoreCommand(ctx context.Context, flags Flags, out io.Writer) error {
	_ = ctx
	if flags.From == "" || flags.StatePath == "" || flags.SecretsPath == "" || !flags.Yes {
		return fmt.Errorf("usage: hardvoxel restore --from <archive> --state <path> --secrets <dir> --passphrase-file <file> --yes")
	}
	passphrase, err := readPassphrase(flags, "Backup passphrase: ")
	if err != nil {
		return err
	}
	if err := backup.RestoreEncrypted(flags.From, flags.StatePath, flags.SecretsPath, passphrase, flags.Yes); err != nil {
		return err
	}
	fmt.Fprintf(out, "Restored state and secrets from %s\n", flags.From)
	return nil
}

func readPassphrase(flags Flags, label string) (string, error) {
	if flags.PassphraseFile != "" {
		data, err := os.ReadFile(flags.PassphraseFile)
		if err != nil {
			return "", err
		}
		value := strings.TrimRight(string(data), "\r\n")
		if value == "" {
			return "", fmt.Errorf("passphrase file is empty")
		}
		return value, nil
	}
	value, err := PromptHidden(label, true)
	if err != nil {
		return "", err
	}
	if value == "" {
		return "", fmt.Errorf("a backup passphrase is required")
	}
	return value, nil
}
