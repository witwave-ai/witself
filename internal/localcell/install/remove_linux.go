package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/hostentry"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

var (
	removeAdapter = localcell.NewServiceAdapter
	removeOpen    = trust.OpenRemoval
)

const removeTimeout = 60 * time.Second

// Remove stops and unregisters an owned service and deletes its installation.
// Before calling, the caller must disclose that removal deletes every checkpoint
// below recovery/, including checkpoints from other installations.
// Retry with the same identity after an interrupted deletion. A missing record
// means no installation remains, even if an empty directory was left behind.
func Remove(ctx context.Context, r RemoveRequest) (result RemoveResult, err error) {
	if ctx.Err() != nil {
		return result, RemoveCancelled
	}
	root, err := lockfile.InstallationPhysicalPath(r.Root)
	if err != nil || r.InstallationID == "" {
		return result, RemoveRequestInvalid
	}
	removal, err := removeOpen(root)
	if errors.Is(err, os.ErrNotExist) {
		return result, RemoveNotInstalled
	}
	if err != nil {
		return result, RemoveUnreadable
	}
	defer func() { _ = removal.Close() }()
	if removal.ID() != r.InstallationID {
		return result, RemoveOtherInstallation
	}
	if err := removal.Check(); err == trust.ReasonInstallationForeign {
		return result, RemoveForeignContent
	} else if err != nil {
		return result, RemoveUnreadable
	}
	cell, err := localcell.New(localcell.Config{Root: root, Timeout: removeTimeout})
	if err != nil {
		return result, RemoveUnreadable
	}
	first, err := cell.Inspect(ctx)
	if first.Manifest != nil {
		result.AccountID = first.Manifest.AccountID
	}
	if ctx.Err() != nil {
		return result, RemoveCancelled
	}
	if err != nil {
		return result, RemoveUnreadable
	}
	if first.Manifest != nil && first.Manifest.InstallationID != r.InstallationID {
		return result, RemoveOtherInstallation
	}
	// A record alone may also precede the first install journal entry. No
	// program outlives the installer at that point, and a live installer
	// still holds the session locks.
	service, err := removeInspectService(ctx, root, cell, first)
	if err != nil {
		return result, err
	}
	// Only a descriptor-free install may remain open through deletion.
	var pending *localcell.Interruption
	if first.Interrupted != nil && first.Interrupted.Operation == "install" {
		pending = first.Interrupted
		if err := removeStopInstall(ctx, root, cell, first); err != nil {
			return result, err
		}
	} else if err := cell.ReconcileRemovalBoot(ctx, first); err != nil {
		return result, removeLockError(ctx, err)
	}
	// Both repair and adapter removal take cell locks themselves.
	if err := removeStopService(ctx, cell, service); err != nil {
		return result, err
	}
	if ctx.Err() != nil {
		return result, RemoveCancelled
	}
	hold, err := cell.HoldForRemoval(ctx)
	if err != nil {
		return result, removeLockError(ctx, err)
	}
	defer func() { _ = hold.Close() }()
	if err := removal.Lock(ctx); err != nil {
		return result, removeLockError(ctx, err)
	}
	if err := removal.Check(); err != nil {
		return result, removeLockError(ctx, err)
	}
	last, err := cell.Inspect(ctx)
	if last.Manifest != nil {
		result.AccountID = last.Manifest.AccountID
	}
	sameOperation := last.Interrupted == nil && pending == nil ||
		last.Interrupted != nil && pending != nil && *last.Interrupted == *pending
	// HoldForRemoval can succeed without an owner lock for a partial tree.
	// A surviving manifest still needs exclusion from other cell commands.
	same := first.Manifest == nil && last.Manifest == nil && !last.PGDataPresent
	if first.Manifest != nil && last.Manifest != nil {
		same = last.Locked && last.Manifest.InstallationID == r.InstallationID
	}
	ready := err == nil && sameOperation && same && removeUnregistered(ctx, cell, root, service)
	if ctx.Err() != nil {
		return result, RemoveCancelled
	}
	if !ready {
		return result, RemoveFailed
	}
	if removal.Delete() != nil {
		return result, RemoveFailed
	}
	return result, nil
}

func removeLockError(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return RemoveCancelled
	case errors.Is(err, localcell.ErrLocked), errors.Is(err, localcell.ErrCellNotStopped), errors.Is(err, trust.ReasonInstallationBusy):
		return RemoveBusy
	default:
		return RemoveFailed
	}
}

type removeService struct {
	descriptor localcell.ServiceDescriptor
	adapter    localcell.ServiceAdapter
	registered bool
	repair     bool
}

// ServiceDescriptor can return ErrNotExist for a missing manifest too.
func removeHasDescriptor(root string) (bool, error) {
	_, err := os.Lstat(filepath.Join(root, "service", "descriptor.json"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func removeInspectService(ctx context.Context, root string, cell *localcell.Cell, first localcell.Inspection) (removeService, error) {
	var s removeService
	exists, err := removeHasDescriptor(root)
	if err != nil {
		return s, RemoveServiceConflict
	}
	if !exists && first.Manifest == nil && first.PGDataPresent {
		return s, RemoveUnreadable
	}
	if op := first.Interrupted; op != nil && (op.Operation == "install" || op.Operation == "update" || !exists) {
		if first.Locked {
			return s, RemoveBusy
		}
		if op.Operation == "install" && !exists {
			return s, nil
		}
		return s, RemoveUnfinished
	}
	if !exists {
		return s, nil
	}
	s.descriptor, err = cell.ServiceDescriptor()
	if err != nil {
		return s, RemoveServiceConflict
	}
	if os.Getenv("WITSELF_RUNTIME") != "local" {
		return s, RemoveRequestInvalid
	}
	if s.descriptor.Adapter != "foreground" {
		s.adapter = removeAdapter()
		obs, err := s.adapter.Inspect(ctx, s.descriptor)
		if ctx.Err() != nil {
			return s, RemoveCancelled
		}
		if errors.Is(err, localcell.ErrServiceManagerUnavailable) {
			return s, RemoveManagerUnavailable
		}
		if err != nil || obs.Registered && !obs.Owned {
			return s, RemoveServiceConflict
		}
		s.registered = obs.Registered
	}
	host, err := lockfile.AcquireExisting(ctx, root, ".service-host.lock")
	switch {
	case errors.Is(err, lockfile.ErrBusy):
		if !s.registered {
			return s, RemoveBusy
		}
	case err == nil, errors.Is(err, lockfile.ErrAbsent):
		if host.Close() != nil {
			return s, RemoveUnreadable
		}
		s.repair = first.Interrupted != nil || removeAlive(first)
	case ctx.Err() != nil:
		return s, RemoveCancelled
	default:
		return s, RemoveUnreadable
	}
	return s, nil
}

func removeAlive(inspection localcell.Inspection) bool {
	for _, state := range inspection.Processes {
		if state.Alive {
			return true
		}
	}
	return false
}

func removeConfig(d localcell.ServiceDescriptor) localcell.Config {
	return removeGenerationConfig(d.Root, d.Payload.Generation)
}

func removeGenerationConfig(root, name string) localcell.Config {
	cfg := localcell.Config{Root: root, Timeout: removeTimeout}
	g, err := trust.LoadGeneration(root, name)
	if err != nil || trust.RecheckGeneration(root, g) != nil {
		return cfg
	}
	if layout, err := hostentry.Map(root, g); err == nil {
		cfg.Binaries = layout.Config.Binaries
	}
	return cfg
}

func removeStopInstall(ctx context.Context, root string, cell *localcell.Cell, first localcell.Inspection) error {
	// The installer holds the session fences even outside the cell lock.
	name, err := trust.ReadActivatedGeneration(ctx, root)
	if ctx.Err() != nil {
		return RemoveCancelled
	}
	if errors.Is(err, trust.ReasonInstallationBusy) {
		return RemoveBusy
	}
	cfg := localcell.Config{Root: root, Timeout: removeTimeout}
	if err == nil {
		cfg = removeGenerationConfig(root, name)
	}
	if err := cell.ReconcileRemovalBoot(ctx, first); err != nil {
		return removeLockError(ctx, err)
	}
	if first.Processes["postgres"].Alive && cfg.Binaries.PostgresDir == "" {
		return RemoveBusy
	}
	stop, err := localcell.New(cfg)
	if err != nil {
		return RemoveFailed
	}
	if err := stop.StopInterruptedInstall(ctx); err != nil {
		return removeServiceError(ctx, cell, root, err)
	}
	return nil
}

func removeStopService(ctx context.Context, cell *localcell.Cell, s removeService) error {
	if ctx.Err() != nil {
		return RemoveCancelled
	}
	if s.repair {
		repair, err := localcell.New(removeConfig(s.descriptor))
		if err != nil {
			return RemoveFailed
		}
		if err := repair.RepairService(ctx); err != nil {
			return removeServiceError(ctx, cell, s.descriptor.Root, err)
		}
	}
	if s.registered {
		fresh, err := cell.ServiceDescriptor()
		if err != nil {
			return removeServiceError(ctx, cell, s.descriptor.Root, err)
		}
		if fresh.InstallationID != s.descriptor.InstallationID || fresh.Adapter != s.descriptor.Adapter {
			return RemoveFailed
		}
		if err := s.adapter.Remove(ctx, fresh); err != nil {
			return removeServiceError(ctx, cell, s.descriptor.Root, err)
		}
	}
	return nil
}

func removeServiceError(ctx context.Context, cell *localcell.Cell, root string, err error) error {
	if ctx.Err() != nil {
		return RemoveCancelled
	}
	if errors.Is(err, localcell.ErrLocked) || errors.Is(err, localcell.ErrServiceHostActive) {
		return RemoveBusy
	}
	// The manager can report a failed drain without preserving its cause.
	// Probe both locks again without creating either one.
	after, _ := cell.Inspect(ctx)
	if ctx.Err() != nil {
		return RemoveCancelled
	}
	if after.Locked || removeAlive(after) {
		return RemoveBusy
	}
	host, probe := lockfile.AcquireExisting(ctx, root, ".service-host.lock")
	_ = host.Close()
	if ctx.Err() != nil {
		return RemoveCancelled
	}
	if errors.Is(probe, lockfile.ErrBusy) {
		return RemoveBusy
	}
	return RemoveFailed
}

func removeUnregistered(ctx context.Context, cell *localcell.Cell, root string, s removeService) bool {
	exists, err := removeHasDescriptor(root)
	if err != nil || exists != (s.descriptor.Adapter != "") {
		return false
	}
	if !exists {
		return true
	}
	d, err := cell.ServiceDescriptor()
	if err != nil || d.Adapter != s.descriptor.Adapter {
		return false
	}
	if d.Adapter == "foreground" {
		return true
	}
	obs, err := s.adapter.Inspect(ctx, d)
	return err == nil && !obs.Registered
}
