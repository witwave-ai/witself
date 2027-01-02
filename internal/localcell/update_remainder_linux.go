package localcell

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

func (s updateStore) backOutUpdate(ctx context.Context, key updateTxnKey,
	read func(updateProgressObservation) (updateTxnSelection, error)) error {
	return s.withUpdateDisposal(ctx, key, func(d *updateDisposalSession) error {
		input, err := d.readUpdateAbortDeparture(read)
		if err != nil {
			return err
		}
		result, err := s.departUpdatePostgres(d.ctx, input, nil, nil)
		if err != nil {
			return err
		}
		gone := result.stopped.allGone
		if gone == nil {
			return errUpdateProcess
		}
		for range 6 {
			proof, state := d.readUpdateDisposal()
			if proof != update.NextExact {
				return errUpdateDisposalBoundary
			}
			switch state {
			case update.NextNoDisposal:
				err = d.publishUpdateDisposal(gone)
			case update.NextDisposalTicket:
				err = d.settleUpdateDisposal(update.NextRemoveCandidate)
			case update.NextDisposalRemoved:
				err = d.settleUpdateDisposal(update.NextSyncDisposal)
			case update.NextDisposalDurable:
				err = d.settleUpdateDisposal(update.NextCompleteDisposal)
			case update.NextDisposalRemainder:
				err = d.settleUpdateRemainder(gone)
			case update.NextDisposalComplete:
				return nil
			default:
				return errUpdateDisposalBoundary
			}
			if err != nil {
				return err
			}
		}
		return errUpdateDisposalBoundary
	})
}

// disposeUpdateAbortReserve is a separate step so the command classifier can
// require the entry and binding to be settled after the disposal is complete.
func (s updateStore) disposeUpdateAbortReserve(ctx context.Context, key updateTxnKey,
	read func(updateProgressObservation) (updateTxnSelection, error)) error {
	return s.withUpdateDisposal(ctx, key, func(d *updateDisposalSession) error {
		input, err := d.readUpdateAbortDeparture(read)
		if err != nil {
			return err
		}
		if _, err := s.checkUpdatePGDeparture(d.ctx, input); err != nil {
			return err
		}
		if proof, state := d.readUpdateDisposal(); proof != update.NextExact || state != update.NextDisposalComplete {
			return errUpdateDisposalBoundary
		}
		return s.disposeUpdateReserve(d.ctx, key)
	})
}

func (d *updateDisposalSession) readUpdateAbortDeparture(read func(updateProgressObservation) (updateTxnSelection, error)) (updatePGDepartureInput, error) {
	facts, err := d.store.settleUpdateAbortFacts(d.ctx, d.parent, d.prep, read)
	if err != nil {
		return updatePGDepartureInput{}, err
	}
	attempts, err := d.store.readUpdateAttempts(d.ctx, facts.subject, facts.observation, false)
	if err != nil {
		return updatePGDepartureInput{}, err
	}
	log, err := d.store.cell.readUpdateLog(d.ctx)
	if err != nil {
		return updatePGDepartureInput{}, err
	}
	return updatePGDepartureInput{
		prep: d.prep, plan: facts.plan, subject: facts.subject, progress: facts.observation, log: log,
		readSelection: func(context.Context) (updateTxnSelection, error) { return read(facts.observation) },
		observer:      updateEvidenceObserver(facts.plan.updatePlanIntent(d.prep).handoff, facts.selection),
		attempts:      attempts,
		source:        updateRecoverySource{location: updateRecoveryAtRoot},
	}, nil
}

func (d *updateDisposalSession) settleUpdateRemainder(gone *updateAllGone) error {
	if err := d.checkDisposalDeparture(gone); err != nil {
		return err
	}
	if proof, state := d.readUpdateDisposal(); proof != update.NextExact || state != update.NextDisposalRemainder {
		return errUpdateDisposalBoundary
	}
	source, err := d.proveDisposalSource(unix.Stat_t{}, unix.Stat_t{})
	if err != nil {
		return err
	}
	log, err := statUpdateDisposal(d.parent, updateProcessLogName)
	if err != nil || log.Ino != 0 && (log.Mode != unix.S_IFREG|0o600 || log.Uid != uint32(os.Geteuid()) ||
		log.Nlink != 1 || log.Size > updateProcessLogLimit) {
		return errUpdateDisposalBoundary
	}
	profile, err := openUpdatePGDir(int(d.parent.Fd()), updatePGConfigDir)
	if err != nil && !errors.Is(err, unix.ENOENT) {
		return errUpdateDisposalBoundary
	}
	var profileStat unix.Stat_t
	var socket *os.File
	var node, lock *updatePGStopNode
	op := d.store.cell.path("journal", "updates", d.prep.OperationID)
	socketPath := filepath.Join(op, updatePGConfigDir, updatePGSocketDir)
	if profile != nil {
		defer func() { _ = profile.Close() }()
		if unix.Fstat(int(profile.Fd()), &profileStat) != nil {
			return errUpdateDisposalBoundary
		}
		const profileLimit = 64
		names, err := profile.Readdirnames(profileLimit + 1)
		if err != nil && err != io.EOF || len(names) > profileLimit {
			return errUpdateDisposalBoundary
		}
		for _, name := range names {
			if name != updatePGSocketDir {
				if !updateRemainderProfileMember(profile, name) {
					return errUpdateDisposalBoundary
				}
				continue
			}
			socket, err = openUpdatePGDir(int(profile.Fd()), name)
			if err != nil {
				return errUpdateDisposalBoundary
			}
			defer func() { _ = socket.Close() }()
			node, lock, err = readUpdateRemainderSocket(socket, gone.postgres, filepath.Join(op, updateCopyDirectory, "pg"), socketPath, d.store.cell.cfg.Root)
			if err != nil {
				return err
			}
		}
	}
	sourceInPlace := func() bool { return d.disposalSourceInPlace(source.directory) }
	if log.Ino != 0 {
		if !sourceInPlace() {
			return errUpdateDisposalSource
		}
		if err := d.disposalEffect("log-unlink", func() error {
			now, err := statUpdateDisposal(d.parent, updateProcessLogName)
			if err != nil || now != log {
				return errUpdateDisposalBoundary
			}
			return unix.Unlinkat(int(d.parent.Fd()), updateProcessLogName, 0)
		}); err != nil {
			return err
		}
		if err := d.disposalEffect("log-sync", d.parent.Sync); err != nil {
			return err
		}
	}
	if socket != nil {
		if node == nil {
			node, lock = lock, nil
		}
		entries := []*updatePGStopNode{node}
		if lock != nil {
			entries = append(entries, lock)
		}
		if !sourceInPlace() {
			return errUpdateDisposalSource
		}
		if err := d.disposalEffect("socket-entries", func() error {
			for i, entry := range entries {
				if i != 0 && !sourceInPlace() {
					return errUpdateDisposalSource
				}
				if !d.store.reapUpdatePGStopEntries(d.ctx, socket, socketPath, entry) {
					return errUpdateDisposalBoundary
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	if profile == nil {
		return nil
	}
	return walkUpdateDisposal(d.parent, updatePGConfigDir, profileStat, 0, d.disposalHeld, &updateDisposalRemoval{
		syncCopy: func(dir *os.File) error { return d.disposalEffect("profile-sync", dir.Sync) },
		unlink: func(parent *os.File, name string, flags int, named func() bool) error {
			if parent == d.parent {
				if name != updatePGConfigDir || flags != unix.AT_REMOVEDIR {
					return errUpdateDisposalBoundary
				}
			} else {
				var st unix.Stat_t
				if unix.Fstat(int(parent.Fd()), &st) != nil || updateDisposalID(st) != updateDisposalID(profileStat) ||
					!updateRemainderProfileMember(parent, name) {
					return errUpdateDisposalBoundary
				}
			}
			if !sourceInPlace() {
				return errUpdateDisposalSource
			}
			if err := d.disposalEffect("profile-unlink", func() error {
				if !named() {
					return errUpdateDisposalBoundary
				}
				return unix.Unlinkat(int(parent.Fd()), name, flags)
			}); err != nil {
				return err
			}
			return d.disposalEffect("profile-unlink-sync", parent.Sync)
		},
	})
}

func updateRemainderProfileMember(parent *os.File, name string) bool {
	mode := uint32(unix.S_IFREG | 0o600)
	switch name {
	case updatePGSocketDir:
		mode = unix.S_IFDIR | 0o700
	case updatePGMain, updatePGHBA, updatePGIdent, updatePGRecoveryHBA:
	default:
		if !unixPrivateTempName(name) {
			return false
		}
	}
	st, err := statUpdateDisposal(parent, name)
	return err == nil && st.Ino != 0 && st.Mode == mode && st.Uid == uint32(os.Geteuid()) &&
		(name == updatePGSocketDir || st.Nlink == 1)
}

func readUpdateRemainderSocket(socket *os.File, permits []updatePermitObservation, data, path, root string) (*updatePGStopNode, *updatePGStopNode, error) {
	names, err := socket.Readdirnames(3)
	if err != nil && err != io.EOF || len(names) > 2 {
		return nil, nil, errUpdateDisposalBoundary
	}
	for _, name := range names {
		if name != updatePGSocketName && name != updatePGSocketName+".lock" {
			return nil, nil, errUpdateDisposalBoundary
		}
	}
	node, err := readUpdatePGLeftover(socket, updatePGSocketName, unix.S_IFSOCK|0o700)
	if err != nil {
		return nil, nil, err
	}
	lock, err := readUpdatePGLeftover(socket, updatePGSocketName+".lock", unix.S_IFREG|0o600)
	endpoint, relErr := filepath.Rel(root, path)
	if err != nil || relErr != nil || lock != nil && len(lock.lines) != 0 && !updatePGStopOwns(lock, permits, data, endpoint, true) {
		return nil, nil, errUpdateDisposalBoundary
	}
	return node, lock, nil
}

// readUpdatePGLeftover answers a private regular file with fewer than two
// complete lines as a node without lines: it names no data directory. Only a
// caller with a complete departure proof may take such a file as its own.
func readUpdatePGLeftover(dir *os.File, name string, mode uint32) (*updatePGStopNode, error) {
	st, err := statUpdateDisposal(dir, name)
	if err != nil || st.Ino != 0 && (st.Mode != mode || st.Uid != uint32(os.Geteuid()) || st.Nlink != 1) {
		return nil, errUpdateDisposalBoundary
	}
	if st.Ino == 0 {
		return nil, nil
	}
	node, err := updatePGStopEntry(dir, name, mode&unix.S_IFMT)
	if err == nil && node != nil && node.stat == st {
		return node, nil
	}
	if mode&unix.S_IFMT != unix.S_IFREG || err == nil {
		return nil, errUpdateDisposalBoundary
	}

	// updatePGStopEntry refuses a short file as well as a foreign one. Only the
	// short one passes here.
	file, err := openUpdateCapacityEntry(dir, name, unix.O_RDONLY|unix.O_NOATIME|unix.O_NONBLOCK)
	if err != nil {
		return nil, errUpdateDisposalBoundary
	}
	defer func() { _ = file.Close() }()
	fd := int(file.Fd())
	var body [4097]byte
	n, err := unix.Pread(fd, body[:], 0)
	var opened unix.Stat_t
	if err != nil || n == len(body) || int64(n) != st.Size || unix.Fstat(fd, &opened) != nil || opened != st ||
		bytes.Count(body[:n], []byte{'\n'}) >= 2 {
		return nil, errUpdateDisposalBoundary
	}
	return &updatePGStopNode{name: name, stat: st}, nil
}
