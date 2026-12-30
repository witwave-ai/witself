//go:build linux || darwin

package trust

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

// ReasonInstallationForeign identifies an unexpected top-level entry, a mounted
// tree or an installation inside this one.
const ReasonInstallationForeign Reason = "installation_foreign"

var (
	removalData     = []string{"service", "pg", "spool", "tmp", "logs", "home", "recovery", "run", "journal"}
	removalPrograms = []string{"payload", "trust", "channel"}
	removalLocks    = []string{".owner.lock", ".service-host.lock"}
)

// Removal pins an installation even when a previous removal has already
// deleted some of the files a writer session needs. Use it serially.
type Removal struct {
	view       *installationView
	tree       *os.Root
	guards     []*lockfile.Guard
	record     *lockfile.Guard // Holds the record lock from HoldRecord until Lock takes it over.
	before     func(int) error
	rootDevice uint64
	device     func(*os.File) (uint64, error)
}

// OpenRemoval opens the installed identity without requiring a complete layout.
func OpenRemoval(root string) (*Removal, error) {
	physical, err := lockfile.InstallationPhysicalPath(root)
	if err != nil {
		return nil, ReasonInstallationInvalid
	}
	if _, err := os.Lstat(filepath.Join(physical, installationMarker)); errors.Is(err, os.ErrNotExist) {
		return nil, os.ErrNotExist
	} else if err != nil {
		return nil, ReasonInstallationInvalid
	}
	view, err := openInstallationRecord(physical)
	if err != nil {
		return nil, err
	}
	tree, err := os.OpenRoot(physical)
	if err != nil {
		_ = view.release()
		return nil, ReasonInstallationInvalid
	}
	r := &Removal{view: view, tree: tree, device: removalDevice}
	held, err := view.dir.Stat()
	opened, openErr := tree.Stat(".")
	if err != nil || openErr != nil || !os.SameFile(held, opened) {
		_ = r.Close()
		return nil, ReasonInstallationInvalid
	}
	r.rootDevice = uint64(held.Sys().(*syscall.Stat_t).Dev)
	return r, nil
}

// ID returns the installation ID from the pinned record.
func (r *Removal) ID() string { return r.view.id }

func removalPending(name string) bool {
	suffix, ok := strings.CutPrefix(name, ".pending-")
	return ok && suffix != "" && strings.Trim(suffix, "0123456789") == ""
}

// Check revalidates the pinned root, record, top-level names and surviving
// fences. While the cell is live, publications and temporary directories
// can disappear during either walk. Once locked, require a complete walk.
func (r *Removal) Check() error {
	if r.tree == nil || !r.view.matches() {
		return ReasonInstallationInvalid
	}
	entries, err := fs.ReadDir(r.tree.FS(), ".")
	if err != nil {
		return ReasonInstallationInvalid
	}
	return r.checkEntries(entries)
}

func (r *Removal) checkEntries(entries []fs.DirEntry) error {
	for _, entry := range entries {
		name := entry.Name()
		info, err := r.tree.Lstat(name)
		if r.vanished(err) {
			continue
		}
		if err != nil {
			return ReasonInstallationInvalid
		}
		// The host lock is both a top-level entry and a session fence.
		if name == ".service-host.lock" && !installationFile(info) {
			return ReasonInstallationInvalid
		}
		if !privateOwned(info) {
			return ReasonInstallationForeign
		}
		switch {
		case slices.Contains(removalData, name), slices.Contains(removalPrograms, name):
			if !info.IsDir() {
				return ReasonInstallationForeign
			}
			if err := r.walkDirectory(r.view.dir, name, false); err != nil {
				return err
			}
		case name == installationMarker, name == "manifest.json", slices.Contains(removalLocks, name), removalPending(name):
			if !info.Mode().IsRegular() {
				return ReasonInstallationForeign
			}
		case name == installationEntryName, name == installationEntryTemporary:
			found, err := readInstallationEntry(r.view.dir, name)
			if err != nil {
				return ReasonInstallationInvalid
			}
			switch found.kind {
			case installationEntryValid:
			case installationEntryAbsent:
				if err := r.walkError(os.ErrNotExist); err != nil {
					return err
				}
			default:
				return ReasonInstallationForeign
			}
		default:
			return ReasonInstallationForeign
		}
	}
	return r.checkFences()
}

// An interrupted removal may already have deleted a lock or its directory.
// Reject malformed survivors before asking the manager to change anything.
func (r *Removal) checkFences() error {
	for _, lock := range InstallationFenceLocations(".") {
		dir, err := r.tree.Lstat(lock.Dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !installationDirectoryInfo(dir) {
			return ReasonInstallationInvalid
		}
		file, err := r.tree.Lstat(filepath.Join(lock.Dir, lock.Name))
		if !errors.Is(err, os.ErrNotExist) && (err != nil || !installationFile(file)) {
			return ReasonInstallationInvalid
		}
	}
	return nil
}

func (r *Removal) vanished(err error) bool {
	return len(r.guards) == 0 && errors.Is(err, os.ErrNotExist)
}

func (r *Removal) walkError(err error) error {
	if r.vanished(err) {
		return nil
	}
	return ReasonInstallationInvalid
}

func removalDevice(dir *os.File) (uint64, error) {
	info, err := dir.Stat()
	if err != nil {
		return 0, err
	}
	return uint64(info.Sys().(*syscall.Stat_t).Dev), nil
}

// Open one component at a time without following links. Check, chmod and
// enumerate the same handle. A mount added after the last check and before
// RemoveAll descends is still outside the protection of the cell locks.
func (r *Removal) walkDirectory(parent *os.File, name string, writable bool) error {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return r.walkError(err)
	}
	dir := os.NewFile(uintptr(fd), filepath.Join(parent.Name(), name))
	defer func() { _ = dir.Close() }()
	device, err := r.device(dir)
	if err != nil {
		return r.walkError(err)
	}
	if device != r.rootDevice {
		return ReasonInstallationForeign
	}
	mounted, err := removalMountRoot(fd)
	if err != nil {
		return r.walkError(err)
	}
	if mounted {
		return ReasonInstallationForeign
	}
	if writable && dir.Chmod(0700) != nil {
		return ReasonInstallationInvalid
	}
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return r.walkError(err)
	}
	for _, entry := range entries {
		// An installation inside this one is removed first, by its own command.
		if entry.Name() == installationMarker {
			return ReasonInstallationForeign
		}
		if entry.IsDir() {
			if err := r.walkDirectory(dir, entry.Name(), writable); err != nil {
				return err
			}
		}
	}
	return nil
}

// HoldRecord pins the installation until this removal deletes its record or
// ends. Only a removal deletes the record, under this lock. The removal of an
// outer installation refuses when it sees this record; one that is published
// after the last walk of its folder can still go with that folder. A replaced
// record never returns, so the earlier path reads were of this installation but
// may be stale.
func (r *Removal) HoldRecord(ctx context.Context) error {
	if r.tree == nil || r.record != nil || len(r.guards) != 0 || !r.view.matches() {
		return ReasonInstallationInvalid
	}
	if err := r.acquire(ctx, r.view.root, installationMarker, false); err != nil {
		return err
	}
	r.record = r.guards[0]
	r.guards = nil
	if !r.view.matches() {
		_ = r.unlock()
		return ReasonInstallationInvalid
	}
	return nil
}

// Lock takes the record first unless HoldRecord already holds it. It outlives
// every session lock, so even removers opened before a cut cannot enter a
// replacement installation.
func (r *Removal) Lock(ctx context.Context) (err error) {
	if r.tree == nil || len(r.guards) != 0 || !r.view.matches() {
		return ReasonInstallationInvalid
	}
	defer func() {
		if err != nil {
			_ = r.unlock()
		}
	}()
	if r.record != nil {
		r.guards = append(r.guards, r.record)
		r.record = nil
	} else if err := r.acquire(ctx, r.view.root, installationMarker, false); err != nil {
		return err
	}
	for _, lock := range InstallationFenceLocations(r.view.root) {
		if _, err := os.Lstat(lock.Dir); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return ReasonInstallationInvalid
		}
		if err := r.acquire(ctx, lock.Dir, lock.Name, true); err != nil {
			return err
		}
	}
	if !r.view.matches() {
		return ReasonInstallationInvalid
	}
	return nil
}

func (r *Removal) acquire(ctx context.Context, dir, name string, optional bool) error {
	guard, err := lockfile.AcquireExisting(ctx, dir, name)
	switch {
	case err == nil:
		r.guards = append(r.guards, guard)
		return nil
	case optional && errors.Is(err, lockfile.ErrAbsent):
		return nil
	case errors.Is(err, lockfile.ErrBusy):
		return ReasonInstallationBusy
	default:
		return ReasonInstallationInvalid
	}
}

func (r *Removal) unlock() error {
	var err error
	for i := len(r.guards) - 1; i >= 0; i-- {
		err = errors.Join(err, r.guards[i].Close())
	}
	r.guards = nil
	err = errors.Join(err, r.record.Close())
	r.record = nil
	return err
}

// Close releases all locks and pinned handles, including unlinked files.
func (r *Removal) Close() error {
	if r.tree == nil {
		return nil
	}
	err := errors.Join(r.unlock(), r.tree.Close(), r.view.release())
	r.tree = nil
	if err != nil {
		return ReasonStateIO
	}
	return nil
}

// Delete requires the caller to hold the cell stopped and Lock to have
// succeeded. Once started, deletion runs independently of cancellation.
func (r *Removal) Delete() error {
	if len(r.guards) == 0 || r.Check() != nil {
		return ReasonInstallationInvalid
	}
	for _, guard := range r.guards {
		if guard.Revalidate(context.Background()) != nil {
			return ReasonInstallationInvalid
		}
	}
	steps := []func() error{
		r.deleteEntry,
		r.deleteDescriptor,
		func() error { return r.deleteDirectories(removalData) },
		r.deleteManifest,
		func() error { return r.deleteDirectories(removalPrograms) },
		r.deleteLocks,
		r.onlyRecord,
		r.deleteRecord,
		r.deleteRoot,
	}
	for i, step := range steps {
		if r.before != nil && r.before(i+1) != nil {
			return ReasonStateIO
		}
		if step() != nil {
			return ReasonStateIO
		}
	}
	return nil
}

func (r *Removal) removeFile(name string) error {
	err := r.tree.Remove(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// The entry goes first and durably, so removal never leaves its own entry in
// place below a root that it has begun to delete. A local repair can restore
// the entry until pg/PG_VERSION is gone.
func (r *Removal) deleteEntry() error {
	if err := r.removeFile(installationEntryName); err != nil {
		return err
	}
	if err := r.removeFile(installationEntryTemporary); err != nil {
		return err
	}
	return r.view.dir.Sync()
}

// The service record goes first and then pg/PG_VERSION, each durably and before
// any other data. The missing file is the mark of a begun removal: status calls
// such a cell unfinished, and a local repair writes no entry.
func (r *Removal) deleteDescriptor() error {
	for _, file := range []struct{ dir, name string }{{"service", "descriptor.json"}, {"pg", "PG_VERSION"}} {
		if err := r.removeFile(file.dir + "/" + file.name); err != nil {
			return err
		}
		dir, err := r.tree.Open(file.dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := errors.Join(dir.Sync(), dir.Close()); err != nil {
			return err
		}
	}
	return nil
}

// The folders are gone durably before a later step deletes the file that
// explains them: without the manifest a folder that came back would refuse for good.
func (r *Removal) deleteDirectories(names []string) error {
	for _, name := range names {
		if _, err := r.tree.Lstat(name); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if err := r.walkDirectory(r.view.dir, name, true); err != nil {
			return err
		}
		if err := r.tree.RemoveAll(name); err != nil {
			return err
		}
	}
	return r.view.dir.Sync()
}

func (r *Removal) deleteManifest() error {
	entries, err := fs.ReadDir(r.tree.FS(), ".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if removalPending(entry.Name()) {
			if err := r.removeFile(entry.Name()); err != nil {
				return err
			}
		}
	}
	if err := r.removeFile("manifest.json"); err != nil {
		return err
	}
	return r.view.dir.Sync()
}

func (r *Removal) deleteLocks() error {
	for _, name := range removalLocks {
		if err := r.removeFile(name); err != nil {
			return err
		}
	}
	return nil
}

func (r *Removal) onlyRecord() error {
	entries, err := fs.ReadDir(r.tree.FS(), ".")
	if err != nil || len(entries) != 1 || entries[0].Name() != installationMarker || !r.view.matches() {
		return ReasonInstallationInvalid
	}
	return nil
}

func (r *Removal) deleteRecord() error {
	if err := r.view.dir.Sync(); err != nil {
		return err
	}
	if err := r.tree.Remove(installationMarker); err != nil {
		return err
	}
	return r.view.dir.Sync()
}

// A cut here leaves a reusable empty directory and no installation. A cell
// command that recreates lock files in this window requires manual cleanup.
// The directory also stays when it is a mount point, or when its owner may not
// change the parent. The removal is complete in that case.
func (r *Removal) deleteRoot() error {
	if !installationRootMatches(r.view.dir) {
		return ReasonInstallationInvalid
	}
	entries, err := fs.ReadDir(r.tree.FS(), ".")
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return ReasonInstallationInvalid
	}
	if err := os.Remove(r.view.root); err != nil {
		if errors.Is(err, fs.ErrPermission) || errors.Is(err, unix.EBUSY) || errors.Is(err, unix.EROFS) {
			return nil
		}
		return err
	}
	return syncInstallationDirectory(filepath.Dir(r.view.root), nil)
}
