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
	root        string
	lock        *operationLock
	directories [2]*os.File
	files       [2]updateHoldPath
	failure     error
	attempted   bool
	unproved    bool
	withdrawn   bool
	starting    bool

	commandReserved bool

	privatePGPermission string
	migrationTurnTaken  bool
}

func (h *UpdateHold) takeUpdateMigrationTurn() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.migrationTurnTaken || h.unproved || h.failure != nil || h.lock == nil {
		return false
	}
	h.migrationTurnTaken = true
	return true
}

// HoldUpdate makes one attempt to take the complete, existing operation lock
// pair. It returns os.ErrNotExist for a missing name and checks for directory
// replacement if acquisition is incomplete.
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
	if err == nil {
		hold.starting = true
	}
	return hold, err
}

func (c *Cell) holdUpdate(ctx context.Context) (_ *UpdateHold, err error) {
	hold := &UpdateHold{
		root:  c.cfg.Root,
		files: [2]updateHoldPath{{name: c.path(".owner.lock")}, {name: c.path("run", "operation.lock")}},
	}
	defer func() {
		if err != nil {
			_ = hold.Close()
		}
	}()
	var heldDirectories [2]os.FileInfo
	for i, name := range [2]string{hold.root, c.path("run")} {
		directory, err := os.OpenFile(name, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return nil, hold.admissionError(err)
		}
		hold.directories[i] = directory
		info, err := directory.Stat()
		if err != nil || !privateOwnedDir(name, info) {
			return nil, errLocalDirectoryPrivate
		}
		heldDirectories[i] = info
	}
	if err := c.validateRoot(false); err != nil {
		return nil, hold.layoutError(err)
	}
	for i := range hold.files {
		entry := &hold.files[i]
		info, err := updateLockNamedFile(entry.name)
		if err != nil {
			return nil, hold.admissionError(err)
		}
		entry.info = info
	}
	lock, err := acquireLock(ctx, c.cfg.Root, false)
	if err != nil {
		return nil, hold.admissionError(err)
	}
	hold.lock = lock
	if lock == nil || len(lock.files) != len(hold.files) {
		// A lock whose folder was replaced while its lease was waited out looks
		// absent; the folder itself says that it is not the admitted one.
		for i, directory := range hold.directories {
			current, err := updateLockDirectory(directory.Name())
			if err != nil {
				return nil, hold.admissionError(err)
			}
			if !os.SameFile(heldDirectories[i], current) {
				return nil, errUpdateHoldChanged
			}
		}
		return nil, hold.admissionError(os.ErrNotExist)
	}
	if err := c.validateRoot(false); err != nil {
		return nil, hold.layoutError(err)
	}
	if err := hold.check(ctx, c.cfg.Root); err != nil {
		return nil, hold.admissionError(err)
	}
	return hold, nil
}

func (h *UpdateHold) layoutError(err error) error {
	// Layout validation groups a vanished directory with other lookup failures.
	// Recover the missing classification for the two required directories.
	if err == errLocalDirectory {
		for _, directory := range h.directories {
			if _, err := os.Lstat(directory.Name()); errors.Is(err, os.ErrNotExist) {
				return h.admissionError(err)
			}
		}
	}
	return err
}

func (h *UpdateHold) admissionError(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		physical, err := CanonicalRoot(h.root)
		if err != nil {
			return errLocalParentUnavailable
		}
		if physical != h.root {
			return errLocalParentChanged
		}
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

func (h *UpdateHold) check(ctx context.Context, root string) error {
	if h.lock == nil {
		return errUpdateHoldClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if physical, err := CanonicalRoot(root); err != nil || physical != h.root {
		return errUpdateHoldChanged
	}
	for _, directory := range h.directories {
		held, err := directory.Stat()
		if err != nil {
			return err
		}
		info, err := updateLockDirectory(directory.Name())
		if err != nil {
			return err
		}
		if !privateOwnedDir(directory.Name(), held) || !os.SameFile(held, info) {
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

// RevalidatePair checks the caller's root against the held directories and
// lock files. A failed check permanently invalidates the hold.
func (h *UpdateHold) RevalidatePair(ctx context.Context, root string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failure == nil {
		h.failure = h.check(ctx, root)
	}
	return h.failure
}

// MarkPublicationAttempted records authorship for this acquisition.
func (h *UpdateHold) MarkPublicationAttempted() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.attempted = true
}

// PublicationAttempted reports whether this acquisition attempted a publication.
func (h *UpdateHold) PublicationAttempted() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.attempted
}

// MarkPublicationUnproved records that this acquisition lost authorship.
func (h *UpdateHold) MarkPublicationUnproved() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.unproved = true
}

// PublicationUnproved reports whether this acquisition lost authorship.
func (h *UpdateHold) PublicationUnproved() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.unproved
}

// withdrawUpdatePublication ends this acquisition's right to publish a handoff.
// It is never undone. Settlement and disposal stay possible.
func (h *UpdateHold) withdrawUpdatePublication() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.withdrawn = true
}

// PublicationWithdrawn reports whether this acquisition recorded an abort.
func (h *UpdateHold) PublicationWithdrawn() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.withdrawn
}

// Close releases both locks in reverse acquisition order. It is idempotent.
func (h *UpdateHold) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	err := h.lock.Close()
	h.lock = nil
	for i := len(h.directories) - 1; i >= 0; i-- {
		if directory := h.directories[i]; directory != nil {
			err = errors.Join(err, directory.Close())
			h.directories[i] = nil
		}
	}
	return err
}
