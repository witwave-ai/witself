package localcell

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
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
	if err := c.removalBoundary("before_interrupted_install_stop"); err != nil {
		return err
	}
	if err := c.RemovalAllows(ctx); err != nil {
		return err
	}
	progress, err := c.readJournal(ctx)
	if err != nil {
		return err
	}
	marker, err := os.Lstat(c.path(".witself-installation.json"))
	if err != nil || !marker.Mode().IsRegular() || progress.pending == nil || progress.pending.Operation != "install" {
		return errRecordedInstall
	}
	// A power cut can end an install while PostgreSQL writes postmaster.pid.
	// Such an install has never served, so a file without a whole third line goes.
	invalid := errors.New("invalid PostgreSQL process record")
	data, err := readRegular(ctx, openPostgresReader, postmasterBounded, c.path("pg", "postmaster.pid"),
		invalid, invalid, errors.New("cannot read PostgreSQL process record"))
	if err == nil && len(postmasterLines(data)) < 4 {
		err = removePrivateFile(c.path("pg", "postmaster.pid"))
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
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

func linuxRecordBoot(start string) string {
	rest, ok := strings.CutPrefix(start, "linux:")
	id, ticks, found := strings.Cut(rest, ":")
	if !ok || !found || id == "" {
		return ""
	}
	if n, err := strconv.ParseUint(ticks, 10, 64); err != nil || n == 0 {
		return ""
	}
	return "linux:" + id
}

// ReconcileRemovalBoot discards evidence of a previous Linux boot before
// service repair or interrupted-install recovery can use a recycled PID.
// The observation selects a candidate only. Recheck the entire set under
// the existing owner lock, including the postmaster's own PID file.
func (c *Cell) ReconcileRemovalBoot(ctx context.Context, observed Inspection) error {
	if observed.earlierBoot == "" {
		return nil
	}
	lock, err := acquireLock(ctx, c.cfg.Root, false)
	if err != nil {
		return err
	}
	if lock == nil {
		return ErrCellNotStopped
	}
	defer func() { _ = lock.Close() }()
	if err := c.removalBoundary("before_boot_reconciliation"); err != nil {
		return err
	}
	if err := c.RemovalAllows(ctx); err != nil {
		return err
	}
	boot, err := serviceBootID()
	if err != nil {
		return err
	}
	if err := c.reconcileOldBoot(ctx, observed.earlierBoot, boot); err != nil {
		if errors.Is(err, ErrServiceOwnershipConflict) {
			// Mixed records cannot be discarded together. Prove each
			// PID dead under this lock and leave the records intact.
			return c.proveStopped(ctx)
		}
		return err
	}
	return nil
}
