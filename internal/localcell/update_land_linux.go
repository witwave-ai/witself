package localcell

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"slices"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const (
	errUpdateLandScope     fixedCause = "update_land_scope"
	errUpdateLandDirectory fixedCause = "update_land_directory"
	errUpdateLandRename    fixedCause = "update_land_rename"
	errUpdateLandSync      fixedCause = "update_land_sync"
	errUpdateLandIdentity  fixedCause = "update_land_identity"
)

type updateLandInventory func(*os.File) (string, error)
type updateLandHooks struct {
	before func(string)
	apply  func(string, func() error) error
}
type updateLanding struct {
	ticket    update.MoveTicket
	inventory updateLandInventory
	check     func(context.Context) error
	hooks     updateLandHooks
	parents   [4]*os.File
}

// Reopen only inspected descriptors and visit children before their parent.
func walkUpdateTree(ctx context.Context, parent *os.File, leaf, name string, beforeVisit, afterVisit func(*os.File, unix.Stat_t) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	held, err := openUpdateCapacityEntry(parent, leaf, unix.O_PATH)
	if err != nil {
		return errUpdateLandDirectory
	}
	defer func() { _ = held.Close() }()
	var before, after unix.Stat_t
	if unix.Fstat(int(held.Fd()), &before) != nil || before.Uid != uint32(os.Geteuid()) {
		return errUpdateLandDirectory
	}
	directory := before.Mode&unix.S_IFMT == unix.S_IFDIR
	if !directory && (leaf == "." || before.Mode&unix.S_IFMT != unix.S_IFREG || before.Nlink != 1 || before.Size < 0) {
		return errUpdateLandDirectory
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, fmt.Sprintf("/proc/self/fd/%d", held.Fd()), &unix.OpenHow{
		Flags: unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOATIME | unix.O_NONBLOCK,
	})
	if err != nil {
		return errUpdateLandDirectory
	}
	f := os.NewFile(uintptr(fd), name)
	defer func() { _ = f.Close() }()
	if beforeVisit != nil {
		if err := beforeVisit(f, before); err != nil {
			return err
		}
	}
	if directory {
		names, err := f.Readdirnames(-1)
		if err != nil {
			return errUpdateLandDirectory
		}
		slices.Sort(names)
		for _, child := range names {
			if err := walkUpdateTree(ctx, f, child, path.Join(name, child), beforeVisit, afterVisit); err != nil {
				return err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if afterVisit != nil {
		if err := afterVisit(f, before); err != nil {
			return err
		}
	}
	if unix.Fstat(fd, &after) != nil || !sameUpdateCopySource(before, after) {
		return errUpdateLandIdentity
	}
	return nil
}

func digestUpdateLandTree(ctx context.Context, dir *os.File) (string, error) {
	members := make(map[string]string)
	err := walkUpdateTree(ctx, dir, ".", ".", nil, func(f *os.File, stat unix.Stat_t) error {
		kind, mode := stat.Mode&unix.S_IFMT, stat.Mode&^unix.S_IFMT
		var size int64 // Directories have no logical byte stream.
		contents := sha256.New()
		if kind == unix.S_IFREG {
			size = stat.Size
			if _, err := io.CopyN(contents, f, size); err != nil {
				return errUpdateLandIdentity
			}
		}
		members[f.Name()] = fmt.Sprintf("%q %d %o %d %x\n", f.Name(), kind, mode, size, contents.Sum(nil))
		return nil
	})
	if err != nil {
		return "", err
	}
	digest := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(members)) {
		_, _ = io.WriteString(digest, members[name])
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func openUpdateLandDir(parent *os.File, name string) (*os.File, error) {
	base, resolve := unix.AT_FDCWD, uint64(unix.RESOLVE_NO_SYMLINKS)
	if parent != nil {
		base, resolve = int(parent.Fd()), resolve|unix.RESOLVE_BENEATH|unix.RESOLVE_NO_XDEV
	}
	fd, err := unix.Openat2(base, name, &unix.OpenHow{
		Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC, Resolve: resolve,
	})
	if err != nil {
		return nil, err
	}
	var stat unix.Stat_t
	if unix.Fstat(fd, &stat) != nil || stat.Mode != unix.S_IFDIR|0o700 || stat.Uid != uint32(os.Geteuid()) {
		_ = unix.Close(fd)
		return nil, errUpdateLandDirectory
	}
	return os.NewFile(uintptr(fd), name), nil
}

func sameUpdateLandDir(a, b *os.File) bool {
	if a == nil || b == nil {
		return a == b
	}
	before, err := a.Stat()
	after, afterErr := b.Stat()
	return err == nil && afterErr == nil && os.SameFile(before, after)
}

const (
	landRoot = iota
	landSource
	landCopy
	landOperation
)

func openUpdateLandParents(ticket update.MoveTicket, prior *[4]*os.File) (dirs [4]*os.File, err error) {
	for _, entry := range []struct {
		slot, parent int
		name         string
	}{
		{landRoot, landRoot, ticket.Root},
		{landOperation, landRoot, "journal/updates/" + ticket.OperationID},
		{landSource, landOperation, "source"},
		{landCopy, landOperation, "copy"},
	} {
		dirs[entry.slot], err = openUpdateLandDir(dirs[entry.parent], entry.name)
		if err != nil && (entry.slot != landSource || !errors.Is(err, unix.ENOENT)) {
			return dirs, errUpdateLandDirectory
		}
		if prior != nil && !sameUpdateLandDir(prior[entry.slot], dirs[entry.slot]) {
			return dirs, errUpdateLandIdentity
		}
	}
	return dirs, nil
}

func closeUpdateLandDirs(dirs []*os.File) {
	for _, dir := range dirs {
		if dir != nil {
			_ = dir.Close()
		}
	}
}

func (l updateLanding) recheckUpdateLandParents() bool {
	dirs, err := openUpdateLandParents(l.ticket, &l.parents)
	closeUpdateLandDirs(dirs[:])
	return err == nil
}

func (l updateLanding) recheckUpdateLandTrees(ctx context.Context, view updateLandView) error {
	for i, parent := range l.parents[:3] {
		if parent == nil { // The preceding parent check proved this absence.
			continue
		}
		pg, err := openUpdateLandDir(parent, "pg")
		same := (err == nil || errors.Is(err, unix.ENOENT)) && sameUpdateLandDir(view.trees[i], pg)
		closeUpdateLandDirs([]*os.File{pg})
		if !same {
			return errUpdateLandIdentity
		}
	}
	if _, err := readUpdateLandOldControl(ctx, view.old, l.ticket.OldControl); err != nil {
		return err
	}
	return l.check(ctx)
}

func (l updateLanding) updateLandEffect(ctx context.Context, name string, failure error, work func() error) error {
	if l.hooks.before != nil {
		l.hooks.before(name)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !l.recheckUpdateLandParents() {
		return errUpdateLandIdentity
	}
	if err := l.check(ctx); err != nil {
		return err
	}
	effect := work
	if l.hooks.apply != nil {
		effect = func() error { return l.hooks.apply(name, work) }
	}
	if effect() != nil {
		return failure
	}
	return nil
}

type updateLandView struct {
	places     update.LandingObservation
	trees      [3]*os.File
	old        *os.File
	oldDiffers bool
}

func (l updateLanding) observeUpdateLand(ctx context.Context, proof update.LandingSync) (v updateLandView, _ error) {
	places := [3]*update.LandingPlace{&v.places.Root, &v.places.Source, &v.places.Copy}
	v.places.Synced = proof
	for i, parent := range l.parents[:3] {
		if parent == nil {
			*places[i] = update.LandAbsent
			continue
		}
		tree, err := openUpdateLandDir(parent, "pg")
		v.trees[i] = tree
		if errors.Is(err, unix.ENOENT) {
			*places[i] = update.LandAbsent
		} else if err == nil {
			*places[i] = update.LandOther
		}
	}
	old, candidate := landSource, landCopy
	switch {
	case v.places.Source == update.LandAbsent:
		old = landRoot
	case v.places.Copy == update.LandAbsent:
		candidate = landRoot
	case v.places.Root != update.LandAbsent:
		return v, nil
	}
	v.old = v.trees[old]
	if v.old == nil || v.trees[candidate] == nil || sameUpdateLandDir(v.old, v.trees[candidate]) {
		return v, nil
	}
	if digest, err := l.inventory(v.trees[candidate]); err != nil {
		*places[candidate] = update.LandUnreadable
	} else if digest == l.ticket.NewInventory {
		*places[candidate] = update.LandNew
	}
	if _, err := readUpdateLandOldControl(ctx, v.old, l.ticket.OldControl); err != nil {
		return v, err
	}
	digest, err := l.inventory(v.old)
	if err == nil && digest == l.ticket.NewInventory {
		return v, nil
	}
	*places[old] = update.LandOld
	v.oldDiffers = err != nil || digest != l.ticket.OldInventory || l.ticket.OldState == update.MoveSourceDiffers
	return v, nil
}

func runUpdateLanding(ctx context.Context, ticket update.MoveTicket, inventory updateLandInventory, check func(context.Context) error, hooks updateLandHooks) (identities [2]os.FileInfo, oldDiffers bool, err error) {
	if !ticket.Valid() {
		return identities, false, update.ErrMoveTicket
	}
	if inventory == nil || check == nil {
		return identities, false, errUpdateLandScope
	}
	dirs, err := openUpdateLandParents(ticket, nil)
	defer closeUpdateLandDirs(dirs[:])
	if err != nil {
		return identities, false, err
	}
	err = (updateLanding{ticket, inventory, check, hooks, dirs}).finishUpdateLanding(ctx, &identities, &oldDiffers)
	return identities, oldDiffers, err
}

func (l updateLanding) finishUpdateLanding(ctx context.Context, identities *[2]os.FileInfo, oldDiffers *bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	view, err := l.observeUpdateLand(ctx, 0)
	initial := view.trees
	defer closeUpdateLandDirs(initial[:])
	if err != nil {
		return err
	}
	for {
		*oldDiffers = *oldDiffers || view.oldDiffers
		step, err := update.DecideLanding(l.ticket, view.places)
		if err != nil {
			return err
		}
		if step == update.Landed {
			if err := ctx.Err(); err != nil {
				return err
			}
			for i := range identities {
				identities[i], err = view.trees[i].Stat()
				if err != nil {
					return errUpdateLandIdentity
				}
			}
			if !l.recheckUpdateLandParents() {
				return errUpdateLandIdentity
			}
			return l.recheckUpdateLandTrees(ctx, view)
		}
		if step == update.LandMoveFirst {
			if l.parents[landSource] == nil {
				if err := l.updateLandEffect(ctx, "source-mkdir", errUpdateLandDirectory, func() error {
					err := unix.Mkdirat(int(l.parents[landOperation].Fd()), "source", 0o700)
					if errors.Is(err, unix.EEXIST) {
						return nil
					}
					return err
				}); err != nil {
					return err
				}
				dir, err := openUpdateLandDir(l.parents[landOperation], "source")
				if err != nil {
					return errUpdateLandDirectory
				}
				defer func() { _ = dir.Close() }()
				l.parents[landSource] = dir
			}
			// A surviving source name may be from a cut before its parent sync.
			if err := l.updateLandEffect(ctx, "operation-sync", errUpdateLandSync, l.parents[landOperation].Sync); err != nil {
				return err
			}
		}
		from, to, idle := landRoot, landSource, landCopy
		rename, syncNew, syncOld := "first-rename", "source-sync", "first-root-sync"
		syncStep, proof := update.LandSyncFirst, update.LandRootSynced|update.LandSourceSynced
		if step == update.LandMoveSecond || step == update.LandSyncSecond {
			from, to, idle = landCopy, landRoot, landSource
			rename, syncNew, syncOld = "second-rename", "second-root-sync", "copy-sync"
			syncStep, proof = update.LandSyncSecond, update.LandRootSynced|update.LandCopySynced
		}
		syncCtx := ctx
		if step != syncStep {
			move := l
			move.check = func(ctx context.Context) error { return l.recheckUpdateLandTrees(ctx, view) }
			if err := move.updateLandEffect(ctx, rename, errUpdateLandRename, func() error {
				return unix.Renameat2(int(l.parents[from].Fd()), "pg", int(l.parents[to].Fd()), "pg", unix.RENAME_NOREPLACE)
			}); err != nil {
				return err
			}
			view.trees[to], view.trees[from] = view.trees[from], nil
			// Cancellation waits until both parent syncs have been attempted.
			syncCtx = context.WithoutCancel(ctx)
		}
		if err := l.updateLandEffect(syncCtx, syncNew, errUpdateLandSync, l.parents[to].Sync); err != nil {
			return err
		}
		if err := l.updateLandEffect(syncCtx, syncOld, errUpdateLandSync, l.parents[from].Sync); err != nil {
			return err
		}
		fresh, err := l.observeUpdateLand(syncCtx, proof)
		defer closeUpdateLandDirs(fresh.trees[:])
		if !l.recheckUpdateLandParents() || !sameUpdateLandDir(view.trees[to], fresh.trees[to]) || !sameUpdateLandDir(view.trees[idle], fresh.trees[idle]) {
			return errUpdateLandIdentity
		}
		if err != nil {
			return err
		}
		view = fresh
	}
}
