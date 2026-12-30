package localcell

import (
	"context"
	"errors"
	"os"
	"sync"
	"syscall"
)

const (
	errUpdateHoldChanged fixedCause = "localcell: update lock identity changed"
	errUpdateHoldClosed  fixedCause = "localcell: update hold is closed"
	errUpdateLockUnsafe  fixedCause = "localcell: update lock must be a private file with one name"
)

type updateHoldPath struct {
	name string
	info os.FileInfo
}

// UpdateHold owns the existing operation lock pair. It must not be copied.
type UpdateHold struct {
	mu          sync.Mutex
	lock        *operationLock
	directories [2]updateHoldPath
	files       [2]updateHoldPath
	failure     error
}

// HoldUpdate makes one attempt to take the complete, existing operation lock
// pair. It returns os.ErrNotExist when any required name is missing.
func (c *Cell) HoldUpdate(ctx context.Context) (*UpdateHold, error) {
	return c.holdUpdate(ctx)
}

// HoldUpdateForStart retries HoldUpdate's acquisition while the pair is busy.
func (c *Cell) HoldUpdateForStart(ctx context.Context) (*UpdateHold, error) {
	var hold *UpdateHold
	err := retryServiceContention(ctx, func(ctx context.Context) error {
		var err error
		hold, err = c.holdUpdate(ctx)
		return err
	})
	return hold, err
}

func (c *Cell) holdUpdate(ctx context.Context) (*UpdateHold, error) {
	hold := &UpdateHold{
		directories: [2]updateHoldPath{{name: c.cfg.Root}, {name: c.path("run")}},
		files:       [2]updateHoldPath{{name: c.path(".owner.lock")}, {name: c.path("run", "operation.lock")}},
	}
	for i := range hold.directories {
		entry := &hold.directories[i]
		info, err := updateLockDirectory(entry.name)
		if err != nil {
			return nil, updateHoldAdmissionError(err)
		}
		entry.info = info
	}
	if err := c.validateRoot(false); err != nil {
		return nil, hold.layoutError(err)
	}
	for i := range hold.files {
		entry := &hold.files[i]
		info, err := updateLockNamedFile(entry.name)
		if err != nil {
			return nil, updateHoldAdmissionError(err)
		}
		entry.info = info
	}
	lock, err := acquireLock(ctx, c.cfg.Root, false)
	if err != nil {
		return nil, updateHoldAdmissionError(err)
	}
	if lock == nil || len(lock.files) != len(hold.files) {
		_ = lock.Close()
		return nil, os.ErrNotExist
	}
	hold.lock = lock
	if err := c.validateRoot(false); err != nil {
		_ = lock.Close()
		return nil, hold.layoutError(err)
	}
	if err := hold.check(ctx); err != nil {
		_ = lock.Close()
		return nil, updateHoldAdmissionError(err)
	}
	return hold, nil
}

func (h *UpdateHold) layoutError(err error) error {
	// Layout validation groups a vanished directory with other lookup failures.
	// Recover the missing classification for the two required directories.
	if err == errLocalDirectory || err == errLocalParentUnavailable {
		for _, directory := range h.directories {
			if _, err := os.Lstat(directory.name); errors.Is(err, os.ErrNotExist) {
				return os.ErrNotExist
			}
		}
	}
	return err
}

func updateHoldAdmissionError(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return os.ErrNotExist
	}
	return err
}

func updateLockDirectory(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !privateOwnedDir(path, info) {
		return nil, errLocalDirectoryPrivate
	}
	return info, nil
}

func updateLockNamedFile(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !privateUpdateLockFile(info) {
		return nil, errUpdateLockUnsafe
	}
	return info, nil
}

func privateUpdateLockFile(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.Mode() == 0o600 && stat.Uid == uint32(os.Geteuid()) && stat.Nlink == 1
}

func (h *UpdateHold) check(ctx context.Context) error {
	if h.lock == nil {
		return errUpdateHoldClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, directory := range h.directories {
		info, err := updateLockDirectory(directory.name)
		if err != nil {
			return err
		}
		if !os.SameFile(directory.info, info) {
			return errUpdateHoldChanged
		}
	}
	for i, file := range h.files {
		held, err := h.lock.files[i].Stat()
		if err != nil {
			return err
		}
		current, err := updateLockNamedFile(file.name)
		if err != nil {
			return err
		}
		if !privateUpdateLockFile(held) || !os.SameFile(held, current) || !os.SameFile(file.info, held) {
			return errUpdateHoldChanged
		}
	}
	return ctx.Err()
}

// Revalidate checks that the files and their directories are still the ones
// admitted by the hold. A failed check permanently invalidates the hold.
func (h *UpdateHold) Revalidate(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failure == nil {
		h.failure = h.check(ctx)
	}
	return h.failure
}

// Close releases both locks in reverse acquisition order. It is idempotent.
func (h *UpdateHold) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	err := h.lock.Close()
	h.lock = nil
	return err
}
