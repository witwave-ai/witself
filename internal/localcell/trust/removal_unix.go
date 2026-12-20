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

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

// ReasonInstallationForeign identifies an unexpected top-level entry.
const ReasonInstallationForeign Reason = "installation_foreign"

var (
	removalData     = []string{"service", "pg", "spool", "tmp", "logs", "home", "recovery", "run", "journal"}
	removalPrograms = []string{"payload", "trust", "channel"}
	removalLocks    = []string{".owner.lock", ".service-host.lock"}
)

// Removal pins an installation even when a previous removal has already
// deleted some of the files a writer session needs. Use it serially.
type Removal struct {
	view   *installationView
	tree   *os.Root
	guards []*lockfile.Guard
	before func(int) error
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
	r := &Removal{view: view, tree: tree}
	held, err := view.dir.Stat()
	opened, openErr := tree.Stat(".")
	if err != nil || openErr != nil || !os.SameFile(held, opened) {
		_ = r.Close()
		return nil, ReasonInstallationInvalid
	}
	return r, nil
}

// ID returns the installation ID from the pinned record.
func (r *Removal) ID() string { return r.view.id }

func removalPending(name string) bool {
	suffix, ok := strings.CutPrefix(name, ".pending-")
	return ok && suffix != "" && strings.Trim(suffix, "0123456789") == ""
}

// Check revalidates the root, record and every remaining top-level name.
func (r *Removal) Check() error {
	if r.tree == nil || !r.view.matches() {
		return ReasonInstallationInvalid
	}
	entries, err := fs.ReadDir(r.tree.FS(), ".")
	if err != nil {
		return ReasonInstallationInvalid
	}
	for _, entry := range entries {
		name := entry.Name()
		// Lstat keeps a link from qualifying as either accepted kind.
		info, err := r.tree.Lstat(name)
		if err != nil || !privateOwned(info) {
			return ReasonInstallationForeign
		}
		switch {
		case slices.Contains(removalData, name), slices.Contains(removalPrograms, name):
			if !info.IsDir() {
				return ReasonInstallationForeign
			}
		case name == installationMarker, name == "manifest.json", slices.Contains(removalLocks, name), removalPending(name):
			if !info.Mode().IsRegular() {
				return ReasonInstallationForeign
			}
		default:
			return ReasonInstallationForeign
		}
	}
	return nil
}

// Lock takes the record first. It outlives every session lock, so even
// removers opened before a cut cannot enter a replacement installation.
func (r *Removal) Lock(ctx context.Context) (err error) {
	if r.tree == nil || len(r.guards) != 0 || !r.view.matches() {
		return ReasonInstallationInvalid
	}
	defer func() {
		if err != nil {
			_ = r.unlock()
		}
	}()
	if err := r.acquire(ctx, r.view.root, installationMarker, false); err != nil {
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
		r.deleteDescriptor,
		func() error { return r.deleteDirectories(removalData) },
		r.deleteManifest,
		r.deletePrograms,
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

func (r *Removal) deleteDescriptor() error {
	if err := r.removeFile("service/descriptor.json"); err != nil {
		return err
	}
	dir, err := r.tree.Open("service")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func (r *Removal) deleteDirectories(names []string) error {
	for _, name := range names {
		if err := r.tree.RemoveAll(name); err != nil {
			return err
		}
	}
	return nil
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

func (r *Removal) deletePrograms() error {
	entries, err := fs.ReadDir(r.tree.FS(), "payload")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, entry := range entries {
		// Only real generation directories are sealed. Leave links for RemoveAll.
		if entry.IsDir() {
			if err := r.tree.Chmod(filepath.Join("payload", entry.Name()), 0700); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return r.deleteDirectories(removalPrograms)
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
func (r *Removal) deleteRoot() error {
	if !installationRootMatches(r.view.dir) {
		return ReasonInstallationInvalid
	}
	if err := os.Remove(r.view.root); err != nil {
		return err
	}
	return syncInstallationDirectory(filepath.Dir(r.view.root), nil)
}
