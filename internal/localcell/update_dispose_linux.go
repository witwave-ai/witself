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
	updateDisposalDepth                  = 64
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
	abort, ticket, done, err := d.store.readUpdateDisposalRecords(d.ctx, d.parent, d.prep)
	st, statErr := statUpdateDisposal(d.parent, updateCopyDirectory)
	if !d.disposalHeld() {
		return update.NextOther, update.NextDisposalOther
	}
	if abort.Operation == "" {
		if err != nil || statErr != nil {
			return update.NextOther, update.NextDisposalOther
		}
		return update.NextAbsent, update.NextNoDisposal
	}
	if d.syncDisposalRecord(updateAbortName, abort) != nil {
		return update.NextOther, update.NextDisposalOther
	}
	if err != nil || statErr != nil || st.Ino != 0 && (done || ticket.Operation != "" && ticket.Copy.Inode == 0) {
		return update.NextExact, update.NextDisposalOther
	}
	switch {
	case done:
		if d.store.syncUpdateDisposalRecord(d.ctx, d.parent, updateDisposedName,
			updateDisposalCompletion{Ticket: update.Digest(updateDisposalRecordBytes(ticket))}, d.disposalAbsent) != nil {
			return update.NextExact, update.NextDisposalOther
		}
		for _, name := range []string{updatePGConfigDir, updateProcessLogName} {
			member, err := statUpdateDisposal(d.parent, name)
			if err != nil {
				return update.NextExact, update.NextDisposalOther
			}
			if member.Ino != 0 {
				return update.NextExact, update.NextDisposalRemainder
			}
		}
		return update.NextExact, update.NextDisposalComplete
	case ticket.Operation == "":
		return update.NextExact, update.NextNoDisposal
	case st.Ino != 0:
		return update.NextExact, update.NextDisposalTicket
	case d.absent == ticket:
		return update.NextExact, update.NextDisposalDurable
	default:
		return update.NextExact, update.NextDisposalRemoved
	}
}

func (d *updateDisposalSession) publishUpdateDisposal(gone *updateAllGone) error {
	p, s := d.prep, d.store
	if !d.disposalHeld() || gone == nil || gone.hold != s.hold || gone.reason != updateExitAbort ||
		gone.scope != (updatePermitScope{s.scope.InstallationID, p.OperationID, p.Fence.Generation, p.Data}) {
		return errUpdateDisposalBoundary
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
	o, err := s.cold.observeUpdateCold(d.ctx, &p.Fence)
	if err != nil || o.pg.updateColdDurableDigest() != p.SourceInventory || pg.Ino != 0 && pg.Ino == o.pg.directory {
		return errUpdateDisposalSource
	}
	ticket := updateDisposalTicket{Operation: p.OperationID, Generation: p.Fence.Generation, Data: p.Data, Custody: plan.Custody,
		Copy: updateDisposalID(st), PG: updateDisposalID(pg), Control: [5]string{o.pg.control.version, o.pg.control.catalog, o.pg.control.system, o.pg.control.state, o.pg.control.checkpoint}}
	err = s.writeUpdateDisposalRecord(d.ctx, d.parent, updateDisposalName, ticket, func() bool {
		copyNow, copyErr := statUpdateDisposal(d.parent, updateCopyDirectory)
		pgNow, pgErr := statUpdateDisposal(d.parent, updateCopyDirectory+"/pg")
		source, sourceErr := s.cold.observeUpdateDisposalSource(d.ctx, &p.Fence, o.pg)
		return copyErr == nil && pgErr == nil && sourceErr == nil && source.updateColdDurableDigest() == p.SourceInventory &&
			updateDisposalID(copyNow) == ticket.Copy && updateDisposalID(pgNow) == ticket.PG && d.disposalHeld() &&
			(copyNow.Ino == 0 || walkUpdateDisposal(d.parent, updateCopyDirectory, copyNow, 0, d.disposalHeld, nil) == nil)
	})
	d.issued = d.issued || err == nil
	return err
}

// Entries are read in bounded batches, and held ancestry is checked at unlink.
func walkUpdateDisposal(parent *os.File, name string, st unix.Stat_t, depth int, held func() bool, remove func(*os.File, string, int, func() bool) error) error {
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
		for {
			entries, err := dir.ReadDir(1)
			if err == io.EOF {
				break
			}
			if err != nil {
				return errUpdateDisposalBoundary
			}
			leaf := entries[0].Name()
			member, err := statUpdateDisposal(dir, leaf)
			if err != nil || member.Ino == 0 {
				return errUpdateDisposalBoundary
			}
			if err := walkUpdateDisposal(dir, leaf, member, depth+1, named, remove); err != nil {
				return err
			}
		}
	}
	if remove != nil {
		return remove(parent, name, flags, named)
	}
	return nil
}

// disposalSourceInPlace is the short look before each deletion: the compared
// folder still stands at pg, and no server has put its process file there. The
// full comparison frames a run. One for every deletion would read the whole
// database as often as the copy has members.
func (d *updateDisposalSession) disposalSourceInPlace(directory uint64) bool {
	var st, pid unix.Stat_t
	return unix.Lstat(d.store.cell.path("pg"), &st) == nil && st.Mode&unix.S_IFMT == unix.S_IFDIR && st.Ino == directory &&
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
	prior := updateColdPG{control: updateColdControl{ticket.Control[0], ticket.Control[1], ticket.Control[2], ticket.Control[3], ticket.Control[4]}}
	if pg.Ino != 0 && ticket.PG.Inode == 0 ||
		d.issued && (st.Ino != 0 && updateDisposalID(st) != ticket.Copy || pg.Ino != 0 && updateDisposalID(pg) != ticket.PG) {
		return errUpdateDisposalBoundary
	}
	checkSource := func() error {
		source, err := d.store.cold.observeUpdateDisposalSource(d.ctx, &d.prep.Fence, prior)
		if err != nil || source.updateColdDurableDigest() != d.prep.SourceInventory ||
			(pg.Ino != 0 && source.directory == pg.Ino) {
			return errUpdateDisposalSource
		}
		prior = source
		return nil
	}
	if st.Ino != 0 {
		if err := walkUpdateDisposal(d.parent, updateCopyDirectory, st, 0, d.disposalHeld, nil); err != nil {
			return err
		}
	}
	if err := checkSource(); err != nil {
		return err
	}
	switch step {
	case update.NextRemoveCandidate:
		if st.Ino == 0 {
			return nil
		}
		remove := func(parent *os.File, name string, flags int, named func() bool) error {
			if !d.disposalSourceInPlace(prior.directory) {
				return errUpdateDisposalSource
			}
			return d.disposalEffect("unlink", func() error {
				if !named() {
					return errUpdateDisposalBoundary
				}
				return unix.Unlinkat(int(parent.Fd()), name, flags)
			})
		}
		if err := walkUpdateDisposal(d.parent, updateCopyDirectory, st, 0, d.disposalHeld, remove); err != nil {
			return err
		}
		return checkSource()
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
