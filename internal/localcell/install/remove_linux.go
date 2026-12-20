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

var removeAdapter = localcell.NewServiceAdapter

const removeTimeout = 60 * time.Second

// Remove stops and unregisters an owned service and deletes its installation.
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
	removal, err := trust.OpenRemoval(root)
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
	if removal.Check() != nil {
		return result, RemoveFailed
	}
	last, err := cell.Inspect(ctx)
	if last.Manifest != nil {
		result.AccountID = last.Manifest.AccountID
	}
	if err != nil || last.Interrupted != nil || (last.Manifest == nil) != (first.Manifest == nil) ||
		last.Manifest != nil && last.Manifest.InstallationID != r.InstallationID ||
		!removeUnregistered(ctx, cell, root, service) {
		return result, RemoveFailed
	}
	if ctx.Err() != nil {
		return result, RemoveCancelled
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
	if op := first.Interrupted; op != nil && (op.Operation == "install" || op.Operation == "update" || !exists) {
		if first.Locked {
			return s, RemoveBusy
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
	cfg := localcell.Config{Root: d.Root, Timeout: removeTimeout}
	g, err := trust.LoadGeneration(d.Root, d.Payload.Generation)
	if err != nil || trust.RecheckGeneration(d.Root, g) != nil {
		return cfg
	}
	if layout, err := hostentry.Map(d.Root, g); err == nil {
		cfg.Binaries = layout.Config.Binaries
	}
	return cfg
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
			return removeServiceError(ctx, cell, err)
		}
	}
	if s.registered {
		fresh, err := cell.ServiceDescriptor()
		if err != nil {
			return removeServiceError(ctx, cell, err)
		}
		if fresh.InstallationID != s.descriptor.InstallationID || fresh.Adapter != s.descriptor.Adapter {
			return RemoveFailed
		}
		if err := s.adapter.Remove(ctx, fresh); err != nil {
			return removeServiceError(ctx, cell, err)
		}
	}
	return nil
}

func removeServiceError(ctx context.Context, cell *localcell.Cell, err error) error {
	if ctx.Err() != nil {
		return RemoveCancelled
	}
	if errors.Is(err, localcell.ErrLocked) || errors.Is(err, localcell.ErrServiceHostActive) {
		return RemoveBusy
	}
	if after, _ := cell.Inspect(ctx); removeAlive(after) {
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
