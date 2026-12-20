package localcell

import (
	"context"
	"errors"
	"os"
)

// ErrCellNotStopped means removal could not rule out a live child.
var ErrCellNotStopped = errors.New("localcell: cell not proven stopped")

// RemovalHold retains the existing cell locks through removal.
type RemovalHold struct {
	lock *operationLock
}

// StopInterruptedInstall stops children of an abandoned recorded install.
// The caller pins the installation and supplies only verified binaries. Keep
// the open journal intact so every subsequent attempt still requires removal.
func (c *Cell) StopInterruptedInstall(ctx context.Context) error {
	if err := c.validateRoot(false); err != nil {
		return err
	}
	lock, err := acquireLock(ctx, c.cfg.Root, false)
	if err != nil {
		return err
	}
	if lock == nil {
		return ErrCellNotStopped
	}
	defer func() { _ = lock.Close() }()
	progress, err := c.readJournal(ctx)
	if err != nil {
		return err
	}
	marker, err := os.Lstat(c.path(".witself-installation.json"))
	if err != nil || !marker.Mode().IsRegular() || progress.pending == nil || progress.pending.Operation != "install" {
		return errRecordedInstall
	}
	if err := c.recoverPostgresRecord(ctx); err != nil {
		return err
	}
	stopCtx, cancel := c.deadline(ctx)
	defer cancel()
	return c.stopAll(stopCtx)
}

// HoldForRemoval takes only existing locks. A partially removed root may
// have neither lock, in which case the caller still needs its installation lock.
func (c *Cell) HoldForRemoval(ctx context.Context) (*RemovalHold, error) {
	lock, err := acquireLock(ctx, c.cfg.Root, false)
	if err != nil {
		return nil, err
	}
	if err := c.proveStopped(ctx); err != nil {
		_ = lock.Close()
		return nil, err
	}
	return &RemovalHold{lock: lock}, nil
}

// Close releases any locks acquired by HoldForRemoval.
func (h *RemovalHold) Close() error { return h.lock.Close() }

func (c *Cell) proveStopped(ctx context.Context) error {
	for _, component := range []string{"worker", "server", "postgres"} {
		if err := ctx.Err(); err != nil {
			return err
		}
		var record ProcessRecord
		err := readJSON(ctx, c.path("run", component+".json"), &record)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || record.Root != c.cfg.Root || record.Component != component ||
			record.PID <= 1 || record.StartTime == "" || record.LaunchPending {
			return ErrCellNotStopped
		}
		// Even a reused PID prevents deletion. Never signal it here.
		if _, alive, err := processIdentity(record.PID); err != nil || alive {
			return ErrCellNotStopped
		}
	}
	// PostgreSQL can publish its PID before the host records the child.
	pid, err := c.postmaster(ctx)
	if err != nil {
		return ErrCellNotStopped
	}
	if pid != 0 {
		if _, alive, err := processIdentity(pid); err != nil || alive {
			return ErrCellNotStopped
		}
	}
	return ctx.Err()
}
