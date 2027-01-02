package trust

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

// InstallationHold pins an installation record independently of its session fences.
type InstallationHold struct {
	mu       sync.Mutex
	view     installationView
	ancestry channelAncestry
	failed   error
}

// HoldInstallation makes one attempt to lock the existing installation marker.
func HoldInstallation(ctx context.Context, root string) (_ *InstallationHold, err error) {
	if os.Geteuid() == 0 {
		return nil, ReasonInstallationInvalid
	}
	physical, err := lockfile.InstallationPhysicalPath(root)
	if err != nil {
		return nil, ReasonInstallationInvalid
	}
	ancestry, err := observeChannelAncestry(physical)
	if err != nil {
		return nil, ReasonInstallationInvalid
	}
	path := filepath.Join(physical, installationMarker)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) && ancestry.recheck() == nil {
		return nil, os.ErrNotExist
	} else if err != nil || ctx.Err() != nil {
		return nil, ReasonInstallationInvalid
	}
	dir, err := openInstallationRoot(physical)
	if err != nil {
		return nil, err
	}
	hold := &InstallationHold{view: installationView{root: physical, dir: dir}, ancestry: ancestry}
	defer func() {
		if err != nil {
			_ = hold.Close()
		}
	}()
	marker, err := os.OpenFile(path, os.O_RDWR|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if errors.Is(err, os.ErrNotExist) && installationRootMatches(dir) && ancestry.recheck() == nil {
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, ReasonInstallationInvalid
	}
	hold.view.marker = marker
	info, err := marker.Stat()
	named, nameErr := os.Lstat(path)
	if err != nil || !installationFile(info) || nameErr != nil || !installationFile(named) || !os.SameFile(info, named) ||
		!installationRootMatches(dir) || ancestry.recheck() != nil || ctx.Err() != nil {
		return nil, ReasonInstallationInvalid
	}
	if err := unix.Flock(int(marker.Fd()), unix.LOCK_EX|unix.LOCK_NB); errors.Is(err, unix.EWOULDBLOCK) {
		return nil, ReasonInstallationBusy
	} else if err != nil || ctx.Err() != nil {
		return nil, ReasonInstallationInvalid
	}
	hold.view.raw, err = hold.view.readMarker()
	if err != nil {
		return nil, err
	}
	hold.view.id, err = lockfile.DecodeInstallationRecord(hold.view.raw, physical, strconv.Itoa(os.Geteuid()))
	if err != nil {
		return nil, ReasonInstallationInvalid
	}
	if err := hold.RevalidateInstallation(ctx, root); err != nil {
		return nil, err
	}
	return hold, nil
}

// ID returns the installation ID recorded when the hold was acquired.
func (h *InstallationHold) ID() string { return h.view.id }

// RevalidateInstallation checks the caller's root and the locked marker bytes.
// A failure ends admission permanently, even if the original marker returns.
func (h *InstallationHold) RevalidateInstallation(ctx context.Context, root string) error {
	if h == nil {
		return ReasonInstallationInvalid
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.view.marker == nil {
		return ReasonInstallationInvalid
	}
	if h.failed == nil {
		physical, err := lockfile.InstallationPhysicalPath(root)
		if err != nil || physical != h.view.root || !h.view.matches() || h.ancestry.recheck() != nil || ctx.Err() != nil {
			h.failed = ReasonInstallationInvalid
		}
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
	if h.view.dir == nil {
		return nil
	}
	// Closing the marker's sole handle releases its flock.
	if h.view.release() != nil {
		return ReasonStateIO
	}
	return nil
}
