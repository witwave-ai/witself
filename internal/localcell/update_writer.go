package localcell

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

// ErrUpdateOpen says that an update of the installation has begun and has not
// ended.
var ErrUpdateOpen = errors.New("local cell update unfinished")

// MaintenanceAdvice is a closed answer about an ordinary writer's admission.
type MaintenanceAdvice string

// Only MaintenanceClear admits an ordinary writer.
const (
	MaintenanceClear      MaintenanceAdvice = "clear"
	MaintenanceActive     MaintenanceAdvice = "maintenance"
	MaintenanceUnreadable MaintenanceAdvice = "unreadable"
	MaintenanceCancelled  MaintenanceAdvice = "cancelled"
)

// OrdinaryWriterAdvice checks the caller's hold at this root, then the fence
// and journal. The caller keeps the checked hold through the effect. For
// repair of a partial installation, revalidate must also check any lock names
// that were absent at acquisition.
func (c *Cell) OrdinaryWriterAdvice(ctx context.Context, revalidate func(context.Context, string) error) MaintenanceAdvice {
	if ctx.Err() != nil {
		return MaintenanceCancelled
	}
	if revalidate == nil {
		return MaintenanceUnreadable
	}
	err := revalidate(ctx, c.cfg.Root)
	if ctx.Err() != nil {
		return MaintenanceCancelled
	}
	if err != nil {
		return MaintenanceUnreadable
	}
	// Ordinary admission requires proved absence, including when the reader
	// cannot validate an observed fence.
	fence, err := c.readMaintenanceFence(ctx)
	if ctx.Err() != nil {
		return MaintenanceCancelled
	}
	if fence != nil || errors.Is(err, errMaintenanceFenceActive) {
		return MaintenanceActive
	}
	if err != nil {
		return MaintenanceUnreadable
	}
	err = c.updateLineAllows(ctx)
	switch {
	case ctx.Err() != nil:
		return MaintenanceCancelled
	case errors.Is(err, ErrUpdateOpen):
		return MaintenanceActive
	case err != nil:
		return MaintenanceUnreadable
	default:
		return MaintenanceClear
	}
}

// updateLineAllows admits an effect that belongs to no update, as far as the
// operation journal is concerned: no update's line is open. It stands beside
// maintenanceFenceAllows, because an update has two times without the fence, one
// after its line opens and one before its line closes.
//
// The caller keeps the hold that excludes update publication through the
// effect: the operation lock, the owner lock, or the host's lifetime lock.
// A journal that cannot be read admits nothing. A torn last line opens
// nothing. Another open operation is the caller's own matter.
func (c *Cell) updateLineAllows(ctx context.Context) error {
	evidence := journalUpdateEvidence{ctx: ctx, prefix: sha256.New()}
	progress, err := c.readJournal(ctx, &evidence)
	if err != nil {
		return err
	}
	if progress.pending != nil && progress.pending.Operation == "update" {
		return ErrUpdateOpen
	}
	if evidence.closureLine != "" && evidence.closureEnd == progress.durableBytes {
		return c.settleUpdateJournalClosure(ctx, progress.readFile, &evidence)
	}
	return ctx.Err()
}

func (c *Cell) settleUpdateJournalClosure(ctx context.Context, seen os.FileInfo, evidence *journalUpdateEvidence) error {
	refused := errors.New("cannot settle local cell journal")
	path := c.path("journal", "operations.jsonl")
	// Sync needs a write handle on Windows. Open it only for an observed close.
	f, err := openRegularWriter(ctx, path, os.O_RDWR, 0, refused, refused)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(seen, opened) || syncFile(f) != nil {
		return refused
	}
	again := journalUpdateEvidence{ctx: ctx, prefix: sha256.New()}
	if _, err := parseJournalFile(f, &again); err != nil {
		return err
	}
	named, err := os.Lstat(path)
	if err != nil || !os.SameFile(opened, named) || !bytes.Equal(evidence.prefix.Sum(nil), again.prefix.Sum(nil)) ||
		evidence.tail != again.tail || evidence.padding != again.padding {
		return refused
	}
	return ctx.Err()
}

// AdmitServiceRegistration reads the maintenance fence and operation journal.
// The caller holds the owner lock through the registration effect.
func (c *Cell) AdmitServiceRegistration(ctx context.Context) error {
	if err := c.maintenanceFenceAllows(ctx, 0); err != nil {
		return err
	}
	if err := c.updateLineAllows(ctx); err != nil {
		return err
	}
	return nil
}

// ErrRemovalBlocked identifies an update or maintenance fence that prevents removal.
var ErrRemovalBlocked = errors.New("local cell removal blocked")

type guardedRemovalKey struct{}

// WithGuardedRemoval marks calls shared with other operations. The caller
// must retain the installation record lock until those calls return.
func WithGuardedRemoval(ctx context.Context) context.Context {
	return context.WithValue(ctx, guardedRemovalKey{}, true)
}

func guardedRemoval(ctx context.Context) bool { return ctx.Value(guardedRemovalKey{}) == true }

// RemovalAllows reads the fence and then the operation journal. The caller holds
// the operation lock through the effect when available. Without it, the caller
// holds the installation record lock and checks immediately before the effect.
func (c *Cell) RemovalAllows(ctx context.Context) error {
	err := c.maintenanceFenceAllows(ctx, 0)
	if err == nil {
		err = c.updateLineAllows(ctx)
	}
	if errors.Is(err, errMaintenanceFenceActive) || errors.Is(err, ErrUpdateOpen) {
		if begun, markErr := c.RemovalBegun(ctx); markErr == nil && begun {
			return nil
		}
		return errors.Join(ErrRemovalBlocked, err)
	}
	return err
}

// RemovalBegun reports whether the durable removal mark has been established.
// The caller must hold the operation lock, or the installation record lock if
// removal has already deleted the operation lock, to rely on the answer.
func (c *Cell) RemovalBegun(ctx context.Context) (bool, error) {
	mark, err := c.readUpdateMark(ctx)
	return mark == update.NextExact, err
}
