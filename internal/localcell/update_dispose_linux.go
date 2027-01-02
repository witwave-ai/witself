package localcell

import (
	"context"
	"io"
	"os"
	"reflect"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const (
	errUpdateDisposalBoundary fixedCause = "update_disposal_boundary"
	errUpdateDisposalOwner    fixedCause = "update_disposal_owner"
	errUpdateDisposalKind     fixedCause = "update_disposal_member_kind"
	errUpdateDisposalSymlink  fixedCause = "update_disposal_symlink"
	errUpdateDisposalSocket   fixedCause = "update_disposal_socket"
	errUpdateDisposalDevice   fixedCause = "update_disposal_device"
	errUpdateDisposalLinks    fixedCause = "update_disposal_hard_link"
	errUpdateDisposalEffect   fixedCause = "update_disposal_effect"
	errUpdateDisposalSource   fixedCause = "localcell: update disposal source differs"
	// planUpdateCopy admits no deeper tree. The number may grow and never shrink,
	// because another release may have to remove a copy that this one made.
	updateDisposalDepth = 64
)

type updateDisposalSession struct {
	ctx    context.Context
	store  updateStore
	parent *os.File
	prep   updatePreparation
	absent updateDisposalTicket
	issued bool
}

func (s updateStore) withUpdateDisposal(ctx context.Context, key updateTxnKey, use func(*updateDisposalSession) error) error {
	return s.withUpdateOperation(ctx, key, func(parent *os.File, prep updatePreparation) error {
		return use(&updateDisposalSession{ctx: ctx, store: s, parent: parent, prep: prep})
	})
}

func (d *updateDisposalSession) disposalHeld() bool {
	return d.store.cold != nil && updateProcessHolds(d.ctx, d.store) &&
		sameUpdatePGDir(d.parent, d.store.cell.path("journal", "updates", d.prep.OperationID))
}

func statUpdateDisposal(parent *os.File, name string) (st unix.Stat_t, err error) {
	fd, err := unix.Openat2(int(parent.Fd()), name, &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	if err == unix.ENOENT {
		return st, nil
	}
	if err != nil {
		return st, errUpdateDisposalBoundary
	}
	defer func() { _ = unix.Close(fd) }()
	err = unix.Fstat(fd, &st)
	return st, err
}

func updateDisposalID(st unix.Stat_t) updateDisposalIdentity {
	return updateDisposalIdentity{Device: uint64(st.Dev), Inode: st.Ino}
}

func (d *updateDisposalSession) syncDisposalRecord(name string, value any) error {
	return d.store.syncUpdateDisposalRecord(d.ctx, d.parent, name, value, d.disposalHeld)
}

func (d *updateDisposalSession) disposalAbsent() bool {
	st, err := statUpdateDisposal(d.parent, updateCopyDirectory)
	return err == nil && st.Ino == 0 && d.disposalHeld()
}

func (d *updateDisposalSession) readUpdateDisposal() (update.NextProof, update.NextDisposal) {
	abort, disposal, err := d.projectUpdateDisposal(func(name string, value any, check func() bool) error {
		return d.store.syncUpdateDisposalRecord(d.ctx, d.parent, name, value, check)
	})
	if err != nil {
		return update.NextOther, update.NextDisposalOther
	}
	return abort, disposal
}

func (d *updateDisposalSession) projectUpdateDisposal(settle func(name string, value any, check func() bool) error) (update.NextProof, update.NextDisposal, error) {
	abort, ticket, done, err := d.store.readUpdateDisposalRecords(d.ctx, d.parent, d.prep)
	st, statErr := statUpdateDisposal(d.parent, updateCopyDirectory)
	if !d.disposalHeld() {
		return 0, "", errUpdateDisposalBoundary
	}
	if abort.Operation == "" {
		if err != nil || statErr != nil {
			return update.NextOther, update.NextDisposalOther, nil
		}
		return update.NextAbsent, update.NextNoDisposal, nil
	}
	if settle != nil && settle(updateAbortName, abort, d.disposalHeld) != nil {
		return update.NextOther, update.NextDisposalOther, nil
	}
	if err != nil || statErr != nil || st.Ino != 0 && (done || ticket.Operation != "" && ticket.Copy.Inode == 0) {
		return update.NextExact, update.NextDisposalOther, nil
	}
	switch {
	case done:
		if settle != nil && settle(updateDisposedName,
			updateDisposalCompletion{Ticket: update.Digest(updateDisposalRecordBytes(ticket))}, d.disposalAbsent) != nil {
			return update.NextExact, update.NextDisposalOther, nil
		}
		for _, name := range []string{updatePGConfigDir, updateProcessLogName} {
			member, err := statUpdateDisposal(d.parent, name)
			if err != nil {
				return update.NextExact, update.NextDisposalOther, nil
			}
			if member.Ino != 0 {
				return update.NextExact, update.NextDisposalRemainder, nil
			}
		}
		return update.NextExact, update.NextDisposalComplete, nil
	case ticket.Operation == "":
		return update.NextExact, update.NextNoDisposal, nil
	case st.Ino != 0:
		return update.NextExact, update.NextDisposalTicket, nil
	case d.absent == ticket:
		return update.NextExact, update.NextDisposalDurable, nil
	default:
		return update.NextExact, update.NextDisposalRemoved, nil
	}
}

func (d *updateDisposalSession) checkDisposalDeparture(gone *updateAllGone) error {
	p := d.prep
	if !d.disposalHeld() || gone == nil || gone.hold != d.store.hold || gone.reason != updateExitAbort ||
		gone.scope != (updatePermitScope{d.store.scope.InstallationID, p.OperationID, p.Fence.Generation, p.Data}) {
		return errUpdateDisposalBoundary
	}
	return nil
}

func (d *updateDisposalSession) publishUpdateDisposal(gone *updateAllGone) error {
	p, s := d.prep, d.store
	if err := d.checkDisposalDeparture(gone); err != nil {
		return err
	}
	abort, _, _, err := s.readUpdateDisposalRecords(d.ctx, d.parent, p)
	if err != nil || abort.Operation == "" {
		return errUpdateStoreRecord
	}
	if err := d.syncDisposalRecord(updateAbortName, abort); err != nil {
		return err
	}
	prep, plan, err := s.readUpdatePreparationSet(d.ctx, s.cell.path("journal", "updates", p.OperationID))
	if err != nil || !reflect.DeepEqual(prep, p) {
		return errUpdateStoreRecord
	}
	st, err := statUpdateDisposal(d.parent, updateCopyDirectory)
	if err != nil {
		return err
	}
	if st.Ino != 0 {
		if err := walkUpdateDisposal(d.parent, updateCopyDirectory, st, 0, d.disposalHeld, nil); err != nil {
			return err
		}
	}
	pg, err := statUpdateDisposal(d.parent, updateCopyDirectory+"/pg")
	if err != nil || pg.Ino != 0 && pg.Mode&unix.S_IFMT != unix.S_IFDIR {
		return errUpdateDisposalKind
	}
	source, err := d.proveDisposalSource(st, pg)
	if err != nil {
		return err
	}
	ticket := updateDisposalTicket{Operation: p.OperationID, Generation: p.Fence.Generation, Data: p.Data, Custody: plan.Custody,
		Copy: updateDisposalID(st), PG: updateDisposalID(pg), Control: [5]string{source.control.version, source.control.catalog, source.control.system, source.control.state, source.control.checkpoint}}
	err = s.writeUpdateDisposalRecord(d.ctx, d.parent, updateDisposalName, ticket, func() bool {
		copyNow, copyErr := statUpdateDisposal(d.parent, updateCopyDirectory)
		pgNow, pgErr := statUpdateDisposal(d.parent, updateCopyDirectory+"/pg")
		return copyErr == nil && pgErr == nil && d.recheckDisposalSource(source) &&
			updateDisposalID(copyNow) == ticket.Copy && updateDisposalID(pgNow) == ticket.PG && d.disposalHeld() &&
			(copyNow.Ino == 0 || walkUpdateDisposal(d.parent, updateCopyDirectory, copyNow, 0, d.disposalHeld, nil) == nil)
	})
	d.issued = d.issued || err == nil
	return err
}

func (d *updateDisposalSession) proveDisposalSource(copyStat, pg unix.Stat_t) (updateColdPG, error) {
	source, err := d.store.cold.observeUpdateDisposalSource(d.ctx, &d.prep.Fence, updateColdPG{})
	if err != nil || source.control.system != d.prep.SourceSystem || source.directory == pg.Ino {
		return updateColdPG{}, errUpdateDisposalSource
	}
	member, err := statUpdateDisposal(d.parent, updateCopyDirectory+"/"+checkpointInventoryName)
	if err != nil {
		return updateColdPG{}, errUpdateDisposalSource
	}
	if member.Ino == 0 {
		return source, nil
	}
	c := updateCopySession{ctx: d.ctx, store: d.store, key: updateTxnKey{operation: d.prep.OperationID}}
	c.dir, err = c.openDirectory(d.parent, updateCopyDirectory)
	if err != nil {
		return updateColdPG{}, errUpdateDisposalSource
	}
	defer func() { _ = c.dir.Close() }()
	var opened unix.Stat_t
	inv, _, _, err := c.readCopyInventory()
	if err != nil || unix.Fstat(int(c.dir.Fd()), &opened) != nil || updateDisposalID(opened) != updateDisposalID(copyStat) ||
		c.compareCopyTree(inv, true) != nil || !updateCopyNamed(d.parent, updateCopyDirectory, c.dir, true) ||
		!d.disposalSourceInPlace(source.directory) || !d.disposalHeld() {
		return updateColdPG{}, errUpdateDisposalSource
	}
	return source, nil
}

func (d *updateDisposalSession) recheckDisposalSource(source updateColdPG) bool {
	current, err := d.store.cold.observeUpdateDisposalSource(d.ctx, &d.prep.Fence, updateColdPG{control: source.control})
	return err == nil && current.directory == source.directory && current.controlDigest == source.controlDigest
}

type updateDisposalRemoval struct {
	unlink   func(*os.File, string, int, func() bool) error
	syncCopy func(*os.File) error
}

// Entries are read in bounded batches, and held ancestry is checked at unlink.
func walkUpdateDisposal(parent *os.File, name string, st unix.Stat_t, depth int, held func() bool, remove *updateDisposalRemoval) error {
	if depth > updateDisposalDepth {
		return errUpdateDisposalBoundary
	}
	kind := st.Mode & unix.S_IFMT
	switch {
	case depth == 0 && st.Mode != unix.S_IFDIR|0o700:
		return errUpdateDisposalBoundary
	case st.Uid != uint32(os.Geteuid()):
		return errUpdateDisposalOwner
	case kind == unix.S_IFLNK:
		return errUpdateDisposalSymlink
	case kind == unix.S_IFSOCK:
		return errUpdateDisposalSocket
	case kind == unix.S_IFBLK || kind == unix.S_IFCHR:
		return errUpdateDisposalDevice
	case kind != unix.S_IFDIR && kind != unix.S_IFREG:
		return errUpdateDisposalKind
	case kind == unix.S_IFREG && st.Nlink != 1:
		return errUpdateDisposalLinks
	}
	named := func() bool {
		now, err := statUpdateDisposal(parent, name)
		return err == nil && updateDisposalID(now) == updateDisposalID(st) && now.Mode == st.Mode &&
			now.Uid == st.Uid && (kind == unix.S_IFDIR || now.Nlink == 1) && held()
	}
	if !named() {
		return errUpdateDisposalBoundary
	}
	flags := 0
	if kind == unix.S_IFDIR {
		flags = unix.AT_REMOVEDIR
		dir, err := openUpdateCapacityEntry(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOATIME)
		if err != nil {
			return errUpdateDisposalBoundary
		}
		defer func() { _ = dir.Close() }()
		var opened unix.Stat_t
		if unix.Fstat(int(dir.Fd()), &opened) != nil || updateDisposalID(opened) != updateDisposalID(st) {
			return errUpdateDisposalBoundary
		}
		if err := walkUpdateDisposalChildren(dir, depth, named, remove); err != nil {
			return err
		}
	}
	if remove != nil {
		return remove.unlink(parent, name, flags, named)
	}
	return nil
}

func walkUpdateDisposalChildren(dir *os.File, depth int, named func() bool, remove *updateDisposalRemoval) error {
	visit := func(leaf string, mayBeAbsent bool) error {
		member, err := statUpdateDisposal(dir, leaf)
		if err != nil {
			return err
		}
		if member.Ino == 0 {
			if mayBeAbsent {
				return nil
			}
			return errUpdateDisposalBoundary
		}
		return walkUpdateDisposal(dir, leaf, member, depth+1, named, remove)
	}
	ordered := depth == 0 && remove != nil
	if ordered {
		if err := visit("pg", true); err != nil {
			return err
		}
		// A previous run may have unlinked pg without syncing this name.
		if err := remove.syncCopy(dir); err != nil {
			return err
		}
	}
	for {
		entries, err := dir.ReadDir(1)
		if err == io.EOF {
			break
		}
		if err != nil {
			return errUpdateDisposalBoundary
		}
		leaf := entries[0].Name()
		if ordered && (leaf == "pg" || leaf == checkpointInventoryName) {
			continue
		}
		if err := visit(leaf, false); err != nil {
			return err
		}
	}
	if ordered {
		pg, err := statUpdateDisposal(dir, "pg")
		if err != nil || pg.Ino != 0 {
			return errUpdateDisposalBoundary
		}
		return visit(checkpointInventoryName, true)
	}
	return nil
}

// disposalSourceInPlace is the short look before each deletion: the compared
// folder still stands at pg, and no server has put its process file there. The
// full comparison starts a run. One for every deletion would read the whole
// database as often as the copy has members.
func (d *updateDisposalSession) disposalSourceInPlace(directory uint64) bool {
	var st, pid unix.Stat_t
	matches, err := d.store.cold.updateColdFenceMatches(d.ctx, &d.prep.Fence)
	return err == nil && matches && unix.Lstat(d.store.cell.path("pg"), &st) == nil && st.Mode&unix.S_IFMT == unix.S_IFDIR && st.Ino == directory &&
		unix.Lstat(d.store.cell.path("pg", "postmaster.pid"), &pid) == unix.ENOENT
}

var afterUpdateDisposalEffect func(string) error

func (d *updateDisposalSession) disposalEffect(site string, apply func() error) error {
	if !d.disposalHeld() {
		return errUpdateDisposalBoundary
	}
	if apply() != nil || afterUpdateDisposalEffect != nil && afterUpdateDisposalEffect(site) != nil {
		d.store.hold.failUpdatePublication(errUpdateDisposalEffect)
		return errUpdateDisposalEffect
	}
	if !d.disposalHeld() {
		d.store.hold.failUpdatePublication(errUpdateDisposalEffect)
		return errUpdateDisposalEffect
	}
	return nil
}

func (d *updateDisposalSession) settleUpdateDisposal(step update.NextStep) error {
	_, ticket, done, err := d.store.readUpdateDisposalRecords(d.ctx, d.parent, d.prep)
	if err != nil || ticket.Operation == "" || !d.disposalHeld() {
		return errUpdateStoreRecord
	}
	if err := d.syncDisposalRecord(updateDisposalName, ticket); err != nil {
		return err
	}
	st, err := statUpdateDisposal(d.parent, updateCopyDirectory)
	if err != nil || st.Ino != 0 && (done || ticket.Copy.Inode == 0 || step != update.NextRemoveCandidate) {
		return errUpdateDisposalBoundary
	}
	pg, err := statUpdateDisposal(d.parent, updateCopyDirectory+"/pg")
	if err != nil || pg.Ino != 0 && pg.Mode&unix.S_IFMT != unix.S_IFDIR {
		return errUpdateDisposalKind
	}
	if pg.Ino != 0 && ticket.PG.Inode == 0 ||
		d.issued && (st.Ino != 0 && updateDisposalID(st) != ticket.Copy || pg.Ino != 0 && updateDisposalID(pg) != ticket.PG) {
		return errUpdateDisposalBoundary
	}
	if st.Ino != 0 {
		if err := walkUpdateDisposal(d.parent, updateCopyDirectory, st, 0, d.disposalHeld, nil); err != nil {
			return err
		}
	}
	source, err := d.proveDisposalSource(st, pg)
	if err != nil {
		return err
	}
	switch step {
	case update.NextRemoveCandidate:
		if st.Ino == 0 {
			return nil
		}
		remove := func(parent *os.File, name string, flags int, named func() bool) error {
			if !d.disposalSourceInPlace(source.directory) {
				return errUpdateDisposalSource
			}
			if err := d.disposalEffect("unlink", func() error {
				if !named() {
					return errUpdateDisposalBoundary
				}
				return unix.Unlinkat(int(parent.Fd()), name, flags)
			}); err != nil {
				return err
			}
			return d.disposalEffect("unlink-sync", parent.Sync)
		}
		removal := updateDisposalRemoval{unlink: remove, syncCopy: func(dir *os.File) error {
			return d.disposalEffect("copy-sync", dir.Sync)
		}}
		if err := walkUpdateDisposal(d.parent, updateCopyDirectory, st, 0, d.disposalHeld, &removal); err != nil {
			return err
		}
		if !d.recheckDisposalSource(source) {
			return errUpdateDisposalSource
		}
		return nil
	case update.NextSyncDisposal:
		if err := d.disposalEffect("absence-sync", d.parent.Sync); err != nil {
			return err
		}
		if !d.disposalAbsent() {
			return errUpdateDisposalBoundary
		}
		d.absent = ticket
		return nil
	case update.NextCompleteDisposal:
		if d.absent != ticket && !done {
			return errUpdateDisposalBoundary
		}
		return d.store.writeUpdateDisposalRecord(d.ctx, d.parent, updateDisposedName,
			updateDisposalCompletion{Ticket: update.Digest(updateDisposalRecordBytes(ticket))}, d.disposalAbsent)
	default:
		return errUpdateDisposalBoundary
	}
}
