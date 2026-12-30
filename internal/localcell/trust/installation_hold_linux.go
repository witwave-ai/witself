package trust

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

// InstallationHold pins an installation record independently of its session fences.
type InstallationHold struct {
	mu     sync.Mutex
	guard  *lockfile.Guard
	view   *installationView
	failed error
}

// HoldInstallation makes one attempt to lock the existing installation marker.
func HoldInstallation(ctx context.Context, root string) (*InstallationHold, error) {
	if os.Geteuid() == 0 {
		return nil, ReasonInstallationInvalid
	}
	physical, err := lockfile.InstallationPhysicalPath(root)
	if err != nil {
		return nil, ReasonInstallationInvalid
	}
	if _, err := os.Lstat(filepath.Join(physical, installationMarker)); errors.Is(err, os.ErrNotExist) {
		return nil, os.ErrNotExist
	} else if err != nil {
		return nil, ReasonInstallationInvalid
	}
	guard, err := lockfile.AcquireExisting(ctx, physical, installationMarker)
	switch {
	case errors.Is(err, lockfile.ErrAbsent):
		return nil, os.ErrNotExist
	case errors.Is(err, lockfile.ErrBusy):
		return nil, ReasonInstallationBusy
	case err != nil:
		return nil, ReasonInstallationInvalid
	}
	// Open and decode the marker under the lock, then verify that the lock still
	// names that installation.
	view, err := openInstallationRecord(physical)
	if err != nil {
		_ = guard.Close()
		return nil, err
	}
	hold := &InstallationHold{guard: guard, view: view}
	if err := hold.Revalidate(ctx); err != nil {
		_ = hold.Close()
		return nil, err
	}
	return hold, nil
}

// ID returns the installation ID recorded when the hold was acquired.
func (h *InstallationHold) ID() string { return h.view.id }

// Revalidate checks the guard and the pinned marker bytes. A failure ends
// admission permanently, even if the original marker later returns.
func (h *InstallationHold) Revalidate(ctx context.Context) error {
	if h == nil {
		return ReasonInstallationInvalid
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.guard == nil {
		return ReasonInstallationInvalid
	}
	if h.failed == nil && (!h.view.matches() || h.guard.Revalidate(ctx) != nil) {
		h.failed = ReasonInstallationInvalid
	}
	return h.failed
}

// Close releases the record lock and pinned handles.
func (h *InstallationHold) Close() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.guard == nil {
		return nil
	}
	err := errors.Join(h.view.release(), h.guard.Close())
	h.guard = nil
	if err != nil {
		return ReasonStateIO
	}
	return nil
}
