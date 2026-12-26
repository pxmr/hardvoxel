package installer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const transactionVersion = 1

type transaction struct {
	Version         int    `json:"version"`
	Action          string `json:"action"`
	Phase           string `json:"phase"`
	PreviousRelease string `json:"previous_release,omitempty"`
	NewRelease      string `json:"new_release,omitempty"`
	BackupDir       string `json:"backup_dir,omitempty"`
	UpgradeBinaries bool   `json:"upgrade_binaries,omitempty"`
	StartedAt       string `json:"started_at"`
}

func (i *Installer) readTransaction() (*transaction, error) {
	data, err := os.ReadFile(i.paths.TransactionPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var tx transaction
	if err := json.Unmarshal(data, &tx); err != nil {
		return nil, fmt.Errorf("could not parse installer transaction: %w", err)
	}
	if tx.Version != transactionVersion || tx.Action != "upgrade" {
		return nil, fmt.Errorf("unsupported installer transaction in %s", i.paths.TransactionPath)
	}
	return &tx, nil
}

func (i *Installer) writeTransaction(tx *transaction) error {
	if tx == nil {
		return nil
	}
	data, err := json.MarshalIndent(tx, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := writeFileAtomic(i.paths.TransactionPath, data, 0o600); err != nil {
		return err
	}
	return applyOwner(i.paths.TransactionPath, "root", "root")
}

func (i *Installer) updateTransaction(phase string) error {
	if i.transaction == nil {
		return nil
	}
	i.transaction.Phase = phase
	return i.writeTransaction(i.transaction)
}

func (i *Installer) clearTransaction() error {
	if err := os.Remove(i.paths.TransactionPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	i.transaction = nil
	return nil
}

func (i *Installer) recoverInterrupted(ctx context.Context, restart bool) (bool, error) {
	tx, err := i.readTransaction()
	if err != nil {
		return false, err
	}
	if tx == nil {
		return false, nil
	}
	i.logf("Recovering interrupted upgrade transaction")
	i.transaction = tx
	i.previousRelease = tx.PreviousRelease
	i.releaseDir = tx.NewRelease
	i.backupDir = tx.BackupDir
	if tx.Phase == "committed" {
		i.cleanupCaddyBackups()
		i.cleanupReleases()
		if err := i.clearTransaction(); err != nil {
			return true, err
		}
		i.logf("Finished interrupted upgrade cleanup")
		return true, nil
	}
	if tx.PreviousRelease == "" {
		return true, errors.New("interrupted upgrade has no previous release")
	}
	if err := i.restoreTransaction(ctx, tx, restart); err != nil {
		return true, fmt.Errorf("could not recover interrupted upgrade: %w", err)
	}
	if err := i.clearTransaction(); err != nil {
		return true, err
	}
	i.logf("Rolled back interrupted upgrade to %s", filepath.Base(tx.PreviousRelease))
	return true, nil
}

func (i *Installer) restoreTransaction(ctx context.Context, tx *transaction, restart bool) error {
	_, _, _ = i.run(ctx, time.Minute, "systemctl", "stop", "hardvoxel-daemon.service")

	restoredCaddy := i.restoreCaddyBinaries()
	if restoredCaddy && restart {
		if _, stderr, err := i.run(ctx, time.Minute, "systemctl", "restart", "hardvoxel-caddy.service"); err != nil {
			return i.commandError("systemctl", []string{"restart", "hardvoxel-caddy.service"}, stderr, err)
		}
		if err := i.waitCaddy(ctx); err != nil {
			return err
		}
	}

	if tx.BackupDir != "" {
		backupPath := filepath.Join(tx.BackupDir, "state.db")
		if _, err := os.Stat(backupPath); err != nil {
			return fmt.Errorf("state backup is missing: %w", err)
		}
		i.backupDir = tx.BackupDir
		if err := i.restoreState(ctx); err != nil {
			return fmt.Errorf("state restore failed: %w", err)
		}
	}

	if tx.PreviousRelease == "" {
		return errors.New("no previous release is available")
	}
	if _, err := os.Stat(tx.PreviousRelease); err != nil {
		return fmt.Errorf("previous release is missing: %w", err)
	}
	if err := i.switchRelease(tx.PreviousRelease); err != nil {
		return err
	}
	i.releaseDir = tx.NewRelease
	i.previousRelease = tx.PreviousRelease
	i.removeFailedRelease()

	if restart {
		if _, stderr, err := i.run(ctx, time.Minute, "systemctl", "restart", "hardvoxel-daemon.service"); err != nil {
			return i.commandError("systemctl", []string{"restart", "hardvoxel-daemon.service"}, stderr, err)
		}
		if err := i.waitDaemon(ctx); err != nil {
			return err
		}
	}
	return nil
}
