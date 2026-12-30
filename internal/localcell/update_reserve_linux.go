//go:build linux

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/sys/unix"
)

const (
	errUpdateReserveInvalid      fixedCause = "localcell: update reserve invalid"
	errUpdateReserveUnsupported  fixedCause = "localcell: update reserve allocation proof unavailable"
	errUpdateReserveEffect       fixedCause = "localcell: update reserve effect failed"
	errUpdateReserveInsufficient fixedCause = "localcell: update settlement reserve insufficient"
	updateReserveRecordName                 = "reserve.json"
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

var updateReserveNames = [5]string{"settlement-1", "settlement-2", "settlement-3", "settlement-4", "working"}
var beforeUpdateReserveEffect func(string) error // test-only cut immediately before an effect

type updateReserveRecord struct {
	Operation                                string
	Generation                               int
	BlockSize, WorkingBytes, SettlementBytes uint64
	Names                                    [5]string
}

func (r updateReserveRecord) valid(key updateTxnKey, block uint64) bool {
	return r.Operation == key.operation && r.Generation == key.generation && r.Names == updateReserveNames &&
		block != 0 && block <= math.MaxInt64/4 && r.BlockSize == block && r.WorkingBytes != 0 && r.WorkingBytes <= math.MaxInt64 &&
		r.WorkingBytes%block == 0 && r.SettlementBytes != 0 && r.SettlementBytes <= math.MaxInt64 && r.SettlementBytes%(4*block) == 0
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
	path        string
	block       uint64
}

func (s updateStore) withUpdateReserve(ctx context.Context, key updateTxnKey, use func(*updateReserveSession, updateReserveState) error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !updateTxnValidKey(key) || !validUpdateOperationID(key.operation) || key.installation != s.scope.InstallationID || !s.checkUpdateStore(ctx) {
		return errUpdateStoreScope
	}
	rel := filepath.Join("journal", "updates", key.operation)
	if privateDir(s.cell.path(filepath.Dir(rel)), false) != nil || privateDir(s.cell.path(rel), false) != nil {
		return errUpdateReserveInvalid
	}
	parent, err := openUpdateCapacityEntry(s.hold.directories[0], rel, unix.O_RDONLY|unix.O_DIRECTORY)
	if err != nil {
		return errUpdateReserveInvalid
	}
	defer func() { _ = parent.Close() }()
	data, err := readUpdateStoreBytes(ctx, s.cell.path(rel, "preparation.json"))
	prep, decodeErr := s.decodeUpdatePreparation(data)
	if err != nil || decodeErr != nil || prep.Fence.OperationID != key.operation ||
		prep.Fence.Generation != key.generation || prep.Owner.Evidence() != s.owner {
		return errUpdateReserveInvalid
	}
	r := updateReserveSession{store: s, parent: parent, path: s.cell.path(rel, "reserve")}
	r.block, err = updateReserveVolume(parent)
	if err != nil {
		return err
	}
	r.dir, err = openUpdateCapacityEntry(parent, "reserve", unix.O_RDONLY|unix.O_DIRECTORY)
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
	seen, err := r.observeReserve(ctx, key)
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
	case fn() != nil:
		r.err = errUpdateReserveEffect
	}
}

func (r *updateReserveSession) observeReserve(ctx context.Context, key updateTxnKey) (updateReserveState, error) {
	seen := updateReserveState{phase: updateReserveStarted}
	names, err := r.dir.Readdirnames(7)
	if err != nil && !errors.Is(err, io.EOF) || len(names) > 6 {
		return seen, errUpdateReserveInvalid
	}
	_, err = readUpdateProgressRecord(ctx, filepath.Join(r.path, updateReserveRecordName), &seen.record)
	if errors.Is(err, os.ErrNotExist) {
		if len(names) == 0 {
			return seen, nil
		}
		if len(names) == 1 && unixPrivateTempName(names[0]) {
			prefix, _ := json.Marshal(updateReserveRecord{Operation: key.operation, Generation: key.generation, BlockSize: r.block})
			raw, err := readUpdateStoreBytes(ctx, filepath.Join(r.path, names[0]))
			prefix, _, _ = bytes.Cut(prefix, []byte(`"WorkingBytes"`))
			if err == nil && (bytes.HasPrefix(prefix, raw) || bytes.HasPrefix(raw, prefix)) {
				seen.ledger = names[0]
				return seen, nil
			}
		}
	}
	if err != nil || !seen.record.valid(key, r.block) {
		return seen, errUpdateReserveInvalid
	}
	seen.ledger, seen.files = updateReserveRecordName, make(map[string]uint64, 5)
	complete := len(names) == 6
	for _, name := range names {
		if name == seen.ledger {
			continue
		}
		i := slices.Index(updateReserveNames[:], name)
		if i < 0 {
			return seen, errUpdateReserveInvalid
		}
		limit := seen.record.reserveFileLimit(i)
		allocated, logical, err := r.reserveFileBytes(name, limit)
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
	if index == 4 {
		return r.WorkingBytes
	}
	return r.SettlementBytes / 4
}
func (r *updateReserveSession) reserveFileBytes(name string, limit uint64) (uint64, uint64, error) {
	f, err := openUpdateCapacityEntry(r.dir, name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY)
	if err != nil {
		return 0, 0, errUpdateReserveInvalid
	}
	defer func() { _ = f.Close() }()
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
	err := s.withUpdateReserve(ctx, key, func(_ *updateReserveSession, observed updateReserveState) error { seen = observed; return nil })
	return seen, err
}

func (s updateStore) createUpdateReserve(ctx context.Context, key updateTxnKey, blockSize, workingBytes, settlementBytes uint64) error {
	return s.withUpdateReserve(ctx, key, func(r *updateReserveSession, seen updateReserveState) error {
		record := updateReserveRecord{key.operation, key.generation, blockSize, workingBytes, settlementBytes, updateReserveNames}
		// A later holder disposes of an interrupted allocation before starting anew.
		if !record.valid(key, r.block) || seen.ledger != "" {
			return errUpdateReserveInvalid
		}
		effect := func(stage string, fn func() error) { r.reserveEffect(ctx, stage, fn) }
		if r.dir == nil {
			effect("mkdir", func() error { return unix.Mkdirat(int(r.parent.Fd()), "reserve", 0o700) })
			if r.err != nil {
				return r.err
			}
			dir, err := openUpdateCapacityEntry(r.parent, "reserve", unix.O_RDONLY|unix.O_DIRECTORY)
			if err != nil {
				return errUpdateReserveInvalid
			}
			defer func() { _ = dir.Close() }()
			r.dir = dir
		}
		effect("parent-sync", r.parent.Sync)
		data, _ := json.Marshal(record)
		publishUpdateReserveRecord(r.path, data, r.dir.Sync, effect)
		if r.err == nil {
			got, err := readUpdateStoreBytes(ctx, filepath.Join(r.path, updateReserveRecordName))
			if err != nil || !bytes.Equal(got, data) {
				return errUpdateReserveInvalid
			}
		}
		for i, name := range record.Names {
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
	if r.err == nil {
		allocated, logical, err := r.reserveFileBytes(name, size)
		if err != nil || allocated != size || logical != size {
			r.err = errUpdateReserveInvalid
		}
	}
	effect("directory-sync", r.dir.Sync)
}

// returned is cumulative from the original working reservation.
func (s updateStore) shrinkUpdateReserve(ctx context.Context, key updateTxnKey, returned uint64) error {
	return s.withUpdateReserve(ctx, key, func(r *updateReserveSession, seen updateReserveState) error {
		total := seen.record.WorkingBytes
		size, present := seen.files[updateReserveNames[4]]
		want := total - returned
		if !present || returned > total || returned%r.block != 0 || want > size {
			return errUpdateReserveInvalid
		}
		return r.syncReserveWorking(ctx, size, want)
	})
}
func (r *updateReserveSession) syncReserveWorking(ctx context.Context, size, want uint64) error {
	f, err := openUpdateCapacityEntry(r.dir, updateReserveNames[4], unix.O_RDWR|unix.O_NONBLOCK|unix.O_NOCTTY)
	if err != nil {
		return errUpdateReserveInvalid
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !privateUpdateLockFile(info) || info.Size() < 0 || uint64(info.Size()) < want {
		return errUpdateReserveInvalid
	}
	if want != size {
		r.reserveEffect(ctx, "truncate", func() error { return f.Truncate(int64(want)) })
	}
	r.reserveEffect(ctx, "file-sync", f.Sync)
	if r.err == nil {
		r.err = updateReserveExtent(f, want)
	}
	return r.err
}
func (r *updateReserveSession) removeReserveFile(ctx context.Context, stage, name string) {
	r.reserveEffect(ctx, stage, func() error { return unix.Unlinkat(int(r.dir.Fd()), name, 0) })
	r.reserveEffect(ctx, "directory-sync", r.dir.Sync)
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
	return s.withUpdateReserve(ctx, key, func(r *updateReserveSession, seen updateReserveState) error {
		working := updateReserveNames[4]
		size, present := seen.files[working]
		if !dispose && (size != 0 || seen.ledger != updateReserveRecordName) {
			return errUpdateReserveInvalid
		}
		if r.dir != nil {
			r.reserveEffect(ctx, "directory-sync", r.dir.Sync)
			if present && dispose {
				r.removeReserveFile(ctx, "unlink", working)
			} else if present && r.err == nil {
				r.err = r.syncReserveWorking(ctx, 0, 0)
			}
			for _, name := range updateReserveNames[:4] {
				if r.err != nil || !dispose && needBytes == 0 && needInodes == 0 {
					break
				}
				if n, ok := seen.files[name]; ok {
					r.removeReserveFile(ctx, "unlink", name)
					needBytes, needInodes = needBytes-min(needBytes, n), needInodes-min(needInodes, 1)
				}
			}
			if !dispose {
				if r.err == nil && (needBytes != 0 || needInodes != 0) {
					return errUpdateReserveInsufficient
				}
				return r.err
			}
			if seen.ledger != "" {
				r.removeReserveFile(ctx, "record-unlink", seen.ledger)
			}
			r.reserveEffect(ctx, "rmdir", func() error { return unix.Unlinkat(int(r.parent.Fd()), "reserve", unix.AT_REMOVEDIR) })
			r.dir = nil
		}
		r.reserveEffect(ctx, "parent-sync", r.parent.Sync)
		return r.err
	})
}
