//go:build linux

package localcell

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const (
	errUpdateReserveInvalid      fixedCause = "localcell: update reserve invalid"
	errUpdateReserveUnsupported  fixedCause = "localcell: update reserve allocation proof unavailable"
	errUpdateReserveEffect       fixedCause = "localcell: update reserve effect failed"
	errUpdateReserveInsufficient fixedCause = "localcell: update settlement reserve insufficient"
	updateReserveRecordName                 = "reserve.json"
	updateReserveWorkingName                = "working"
)

type updateReservePhase uint8

const (
	updateReserveAbsent updateReservePhase = iota
	updateReserveStarted
	updateReserveComplete
	updateReserveInvalid
)

type updateReserveReason uint8

const (
	updateReserveAbort updateReserveReason = iota + 1
	updateReserveForward
	updateReserveDisposal
)

var beforeUpdateReserveEffect func(string) error // test-only cut immediately before an effect

type updateReserveRecord struct {
	Operation                                string
	Generation                               int
	BlockSize, WorkingBytes, SettlementBytes uint64
	Pieces                                   uint64
}

func (r updateReserveRecord) valid(key updateTxnKey, block uint64) bool {
	layout, reason := update.ReserveAllocation(r.WorkingBytes, r.SettlementBytes, block)
	return reason == update.BudgetFits && r.Operation == key.operation && r.Generation == key.generation &&
		r.BlockSize == block && r.Pieces == update.ReservePieces &&
		r.WorkingBytes == layout.WorkingBytes && r.SettlementBytes == layout.SettlementBytes
}

func updateReserveNames() [update.ReservePieces + 1]string {
	var names [update.ReservePieces + 1]string
	for i := range update.ReservePieces {
		names[i] = "settlement-" + strconv.Itoa(i+1)
	}
	names[update.ReservePieces] = updateReserveWorkingName
	return names
}

type updateReserveState struct {
	phase  updateReservePhase
	record updateReserveRecord
	ledger string
	files  map[string]uint64
}
type updateReserveSession struct {
	store       updateStore
	err         error
	parent, dir *os.File
	pinned      map[string]*os.File
	path        string
	block       uint64
	approved    updateReserveRecord
	guard       func() error
}

func (s updateStore) withUpdateReserve(ctx context.Context, key updateTxnKey, settle bool, use func(*updateReserveSession, updateReserveState) error) error {
	return s.withUpdateOperation(ctx, key, func(parent *os.File, pinned updatePreparation) error {
		return s.useUpdateReserve(ctx, key, parent, pinned, settle, use)
	})
}

func (s updateStore) useUpdateReserve(ctx context.Context, key updateTxnKey, parent *os.File, pinned updatePreparation, settle bool, use func(*updateReserveSession, updateReserveState) error) error {
	dir := s.cell.path("journal", "updates", key.operation)
	r := updateReserveSession{store: s, parent: parent, path: filepath.Join(dir, "reserve"), pinned: make(map[string]*os.File)}
	defer func() {
		s.hold.failUpdatePublication(r.err)
		for _, file := range r.pinned {
			_ = file.Close()
		}
	}()
	var err error
	r.block, err = updateReserveVolume(parent)
	if err != nil {
		return err
	}
	prep, plan, err := s.readUpdatePreparationSet(ctx, dir)
	if err != nil || !reflect.DeepEqual(prep, pinned) || plan.ReserveBlockSize != r.block ||
		!s.checkUpdateStore(ctx) || !r.reserveNamed(parent, dir) {
		return errUpdateReserveInvalid
	}
	r.approved = updateReserveRecord{prep.OperationID, prep.Initial.Counter, plan.ReserveBlockSize,
		plan.ReservedBytes, plan.SettlementBytes, update.ReservePieces}
	if settle {
		if err := ctx.Err(); err != nil {
			return err
		}
		ctx = updateOperation(ctx)
		r.reserveEffect(ctx, "observe-sync", parent.Sync)
		if r.err != nil {
			return r.err
		}
	}
	r.dir, err = openUpdateCapacityEntry(parent, "reserve", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOATIME)
	if err != nil {
		var st unix.Stat_t
		if unix.Fstatat(int(parent.Fd()), "reserve", &st, unix.AT_SYMLINK_NOFOLLOW) != unix.ENOENT {
			return errUpdateReserveInvalid
		}
		return use(&r, updateReserveState{phase: updateReserveAbsent})
	}
	defer func(dir *os.File) { _ = dir.Close() }(r.dir)
	if !r.reserveNamed(r.dir, r.path) {
		return errUpdateReserveInvalid
	}
	if settle {
		r.reserveEffect(ctx, "observe-sync", r.dir.Sync)
	}
	seen, err := r.observeReserve(ctx, key, settle)
	if err != nil {
		return err
	}
	return use(&r, seen)
}
func (r *updateReserveSession) reserveNamed(f *os.File, name string) bool {
	info, err := os.Lstat(name)
	return drillReserveSame(f, info, err) && info.Mode() == os.ModeDir|0o700 && privateOwnedDir(name, info)
}

// Keep the first failure and suppress all later effects in the sequence.
func (r *updateReserveSession) reserveEffect(ctx context.Context, stage string, fn func() error) {
	switch {
	case r.err != nil:
	case beforeUpdateReserveEffect != nil && beforeUpdateReserveEffect(stage) != nil:
		r.err = errUpdateReserveEffect
	case ctx.Err() != nil:
		r.err = ctx.Err()
	case !r.store.checkUpdateStore(ctx):
		r.err = errUpdateStoreScope
	case !r.reserveNamed(r.parent, filepath.Dir(r.path)) || r.dir != nil && !r.reserveNamed(r.dir, r.path):
		r.err = errUpdateReserveInvalid
	default:
		if r.guard != nil {
			r.err = r.guard()
		}
		if r.err == nil && fn() != nil {
			r.err = errUpdateReserveEffect
		}
	}
}

func (r *updateReserveSession) observeReserve(ctx context.Context, key updateTxnKey, settle bool) (updateReserveState, error) {
	seen := updateReserveState{phase: updateReserveStarted}
	if r.err != nil {
		return seen, r.err
	}
	const members = update.ReservePieces + 2
	names, err := r.dir.Readdirnames(members + 1)
	if err != nil && !errors.Is(err, io.EOF) || len(names) > members {
		return seen, errUpdateReserveInvalid
	}
	if len(names) == 0 {
		return seen, nil
	}
	seen.ledger = updateReserveRecordName
	temporary := len(names) == 1 && unixPrivateTempName(names[0])
	if temporary {
		seen.ledger = names[0]
	}
	ledger, err := r.pinReserveFile(ctx, seen.ledger, settle)
	if err != nil {
		return seen, err
	}
	raw, err := io.ReadAll(io.LimitReader(ledger, updateStoreMaxBytes+1))
	if err != nil || len(raw) > updateStoreMaxBytes || !updateCopyNamed(r.dir, seen.ledger, ledger, false) {
		return seen, errUpdateReserveInvalid
	}
	if temporary {
		expected, _ := json.Marshal(r.approved)
		if bytes.HasPrefix(expected, bytes.TrimRight(raw, "\x00")) {
			return seen, nil
		}
		return seen, errUpdateReserveInvalid
	}
	if !decodeUpdatePermit(raw, &seen.record) || !seen.record.valid(key, r.block) ||
		seen.record.WorkingBytes != r.approved.WorkingBytes || seen.record.SettlementBytes != r.approved.SettlementBytes {
		return seen, errUpdateReserveInvalid
	}
	planned := updateReserveNames()
	seen.files = make(map[string]uint64, len(planned))
	complete := len(names) == members
	for _, name := range names {
		if name == seen.ledger {
			continue
		}
		i := slices.Index(planned[:], name)
		if i < 0 {
			return seen, errUpdateReserveInvalid
		}
		limit := seen.record.reserveFileLimit(i)
		f, err := r.pinReserveFile(ctx, name, settle)
		if err != nil {
			return seen, err
		}
		allocated, logical, err := r.reserveFileBytes(f, limit)
		if err != nil || allocated%r.block != 0 {
			return seen, errUpdateReserveInvalid
		}
		seen.files[name], complete = allocated, complete && logical == limit
	}
	if complete {
		seen.phase = updateReserveComplete
	}
	return seen, nil
}

func (r updateReserveRecord) reserveFileLimit(index int) uint64 {
	if index == update.ReservePieces {
		return r.WorkingBytes
	}
	return r.SettlementBytes / r.Pieces
}

func (r *updateReserveSession) pinReserveFile(ctx context.Context, name string, settle bool) (*os.File, error) {
	f, err := openUpdateCapacityEntry(r.dir, name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_NOATIME)
	if err != nil {
		return nil, errUpdateReserveInvalid
	}
	r.pinned[name] = f
	if settle {
		r.reserveEffect(ctx, "observe-sync", f.Sync)
	}
	if r.err != nil {
		return nil, r.err
	}
	if !updateCopyNamed(r.dir, name, f, false) {
		return nil, errUpdateReserveInvalid
	}
	return f, nil
}

func (r *updateReserveSession) reserveFileBytes(f *os.File, limit uint64) (uint64, uint64, error) {
	info, err := f.Stat()
	if err != nil || !privateUpdateLockFile(info) || info.Size() < 0 {
		return 0, 0, errUpdateReserveInvalid
	}
	logical := uint64(info.Size())
	allocated, err := updateReserveAllocation(f, logical, limit)
	return allocated, logical, err
}

func (s updateStore) readUpdateReserve(ctx context.Context, key updateTxnKey) (updateReserveState, error) {
	seen := updateReserveState{phase: updateReserveInvalid}
	err := s.withUpdateReserve(ctx, key, true, func(_ *updateReserveSession, observed updateReserveState) error { seen = observed; return nil })
	return seen, err
}

func (s updateStore) inspectUpdateReserve(ctx context.Context, key updateTxnKey) (updateReserveState, error) {
	seen := updateReserveState{phase: updateReserveInvalid}
	err := s.withUpdateReserve(ctx, key, false, func(_ *updateReserveSession, observed updateReserveState) error { seen = observed; return nil })
	return seen, err
}

func (s updateStore) createUpdateReserve(ctx context.Context, key updateTxnKey, blockSize, workingBytes, settlementBytes uint64) error {
	if s.heldByStartingHost() {
		return errUpdateStartingHost
	}
	return s.withUpdateReserve(ctx, key, false, func(r *updateReserveSession, seen updateReserveState) error {
		layout, reason := update.ReserveAllocation(workingBytes, settlementBytes, blockSize)
		record := updateReserveRecord{key.operation, key.generation, blockSize, layout.WorkingBytes, layout.SettlementBytes, update.ReservePieces}
		// A later holder disposes of an interrupted allocation before starting anew.
		if reason != update.BudgetFits || blockSize != r.block || record.WorkingBytes != r.approved.WorkingBytes ||
			record.SettlementBytes != r.approved.SettlementBytes || seen.ledger != "" {
			return errUpdateReserveInvalid
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		recordCtx := updateOperation(ctx)
		effect := func(stage string, fn func() error) { r.reserveEffect(recordCtx, stage, fn) }
		if r.dir == nil {
			effect("mkdir", func() error { return unix.Mkdirat(int(r.parent.Fd()), "reserve", 0o700) })
			if r.err != nil {
				return r.err
			}
			dir, err := openUpdateCapacityEntry(r.parent, "reserve", unix.O_RDONLY|unix.O_DIRECTORY)
			if err != nil {
				r.err = errUpdateReserveInvalid
				return r.err
			}
			defer func() { _ = dir.Close() }()
			r.dir = dir
		}
		effect("parent-sync", r.parent.Sync)
		data, _ := json.Marshal(record)
		publishUpdateReserveRecord(r.path, data, r.dir.Sync, effect)
		if r.err == nil {
			got, err := readUpdateStoreBytes(recordCtx, filepath.Join(r.path, updateReserveRecordName))
			if err != nil || !bytes.Equal(got, data) {
				r.err = errUpdateReserveInvalid
				return r.err
			}
		}
		for i, name := range updateReserveNames() {
			if r.err != nil {
				return r.err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			r.allocateReserveFile(name, record.reserveFileLimit(i), effect)
		}
		return r.err
	})
}
func (r *updateReserveSession) allocateReserveFile(name string, size uint64, effect func(string, func() error)) {
	var f *os.File
	effect("create", func() error {
		fd, err := unix.Openat(int(r.dir.Fd()), name, unix.O_CREAT|unix.O_EXCL|unix.O_CLOEXEC|unix.O_RDWR, 0o600)
		if err == nil {
			f = os.NewFile(uintptr(fd), name)
		}
		return err
	})
	if f == nil {
		return
	}
	defer func() { _ = f.Close() }()
	effect("allocate", func() error { return drillPlatformAllocate(f, 0, size) })
	effect("file-sync", f.Sync)
	effect("directory-sync", r.dir.Sync)
	if r.err == nil {
		allocated, logical, err := r.reserveFileBytes(f, size)
		if err != nil || allocated != size || logical != size || !updateCopyNamed(r.dir, name, f, false) {
			r.err = errUpdateReserveInvalid
		}
	}
}

// returned is cumulative from the original working reservation.
func (s updateStore) shrinkUpdateReserve(ctx context.Context, key updateTxnKey, returned uint64, guard ...func() error) error {
	return s.withUpdateReserve(ctx, key, false, func(r *updateReserveSession, seen updateReserveState) error {
		total := seen.record.WorkingBytes
		size, present := seen.files[updateReserveWorkingName]
		want := total - returned
		if !present || returned > total || returned%r.block != 0 || want > size {
			return errUpdateReserveInvalid
		}
		if returned != total && s.heldByStartingHost() {
			return errUpdateStartingHost
		}
		if len(guard) != 0 {
			r.guard = guard[0]
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return r.syncReserveWorking(updateOperation(ctx), size, want)
	})
}
func (r *updateReserveSession) syncReserveWorking(ctx context.Context, size, want uint64) error {
	f := r.pinned[updateReserveWorkingName]
	if want != size {
		r.reserveEffect(ctx, "truncate", func() error {
			writable, err := openUpdateCapacityEntry(r.dir, updateReserveWorkingName, unix.O_RDWR|unix.O_NONBLOCK|unix.O_NOCTTY)
			if err != nil {
				return err
			}
			defer func() { _ = writable.Close() }()
			if info, err := writable.Stat(); !drillReserveSame(f, info, err) || !updateCopyNamed(r.dir, updateReserveWorkingName, writable, false) {
				return errUpdateReserveInvalid
			}
			return writable.Truncate(int64(want))
		})
	}
	r.reserveEffect(ctx, "file-sync", f.Sync)
	if r.err == nil {
		r.err = updateReserveExtent(f, want)
		if !updateCopyNamed(r.dir, updateReserveWorkingName, f, false) {
			r.err = errUpdateReserveInvalid
		}
	}
	return r.err
}
func (r *updateReserveSession) removeReserveFile(ctx context.Context, stage, name string, bytes uint64) {
	f := r.pinned[name]
	r.reserveEffect(ctx, stage, func() error {
		if stage == "unlink" {
			allocated, _, err := r.reserveFileBytes(f, bytes)
			if err != nil || allocated != bytes {
				return errUpdateReserveInvalid
			}
		}
		if !updateCopyNamed(r.dir, name, f, false) {
			return errUpdateReserveInvalid
		}
		if beforeUpdateReserveEffect != nil && beforeUpdateReserveEffect("unlink-checked") != nil {
			return errUpdateReserveEffect
		}
		return unix.Unlinkat(int(r.dir.Fd()), name, 0)
	})
	r.reserveEffect(ctx, "directory-sync", r.dir.Sync)
	if r.err == nil {
		var named, held unix.Stat_t
		if unix.Fstatat(int(r.dir.Fd()), name, &named, unix.AT_SYMLINK_NOFOLLOW) != unix.ENOENT ||
			unix.Fstat(int(f.Fd()), &held) != nil || held.Nlink != 0 {
			r.err = errUpdateReserveInvalid
		}
		delete(r.pinned, name)
		if f.Close() != nil && r.err == nil {
			r.err = errUpdateReserveEffect
		}
	}
}
func (s updateStore) releaseUpdateReserve(ctx context.Context, key updateTxnKey, reason updateReserveReason, needBytes, needInodes uint64) error {
	if reason < updateReserveAbort || reason > updateReserveDisposal {
		return errUpdateReserveInvalid
	}
	return s.clearUpdateReserve(ctx, key, needBytes, needInodes, false)
}
func (s updateStore) disposeUpdateReserve(ctx context.Context, key updateTxnKey) error {
	return s.clearUpdateReserve(ctx, key, 0, 0, true)
}
func (s updateStore) clearUpdateReserve(ctx context.Context, key updateTxnKey, needBytes, needInodes uint64, dispose bool) error {
	return s.withUpdateReserve(ctx, key, false, func(r *updateReserveSession, seen updateReserveState) error {
		working := updateReserveWorkingName
		size, present := seen.files[working]
		if !dispose && (size != 0 || seen.ledger != updateReserveRecordName) {
			return errUpdateReserveInvalid
		}
		planned := updateReserveNames()
		pieces := planned[:update.ReservePieces]
		if !dispose {
			slices.SortStableFunc(pieces, func(a, b string) int { return cmp.Compare(seen.files[b], seen.files[a]) })
			end := 0
			for ; end < len(pieces) && (needBytes != 0 || needInodes != 0); end++ {
				if n, ok := seen.files[pieces[end]]; ok {
					needBytes, needInodes = needBytes-min(needBytes, n), needInodes-min(needInodes, 1)
				}
			}
			if needBytes != 0 || needInodes != 0 {
				return errUpdateReserveInsufficient
			}
			pieces = pieces[:end]
		}
		if r.dir != nil {
			r.reserveEffect(ctx, "directory-sync", r.dir.Sync)
			if present && dispose {
				r.removeReserveFile(ctx, "unlink", working, size)
			} else if present && r.err == nil {
				r.err = r.syncReserveWorking(ctx, 0, 0)
			}
			for _, name := range pieces {
				if r.err != nil {
					break
				}
				if n, ok := seen.files[name]; ok {
					r.removeReserveFile(ctx, "unlink", name, n)
				}
			}
			if !dispose {
				return r.err
			}
			if seen.ledger != "" {
				r.removeReserveFile(ctx, "record-unlink", seen.ledger, 0)
			}
			r.reserveEffect(ctx, "rmdir", func() error { return unix.Unlinkat(int(r.parent.Fd()), "reserve", unix.AT_REMOVEDIR) })
			r.dir = nil
		}
		r.reserveEffect(ctx, "parent-sync", r.parent.Sync)
		return r.err
	})
}
