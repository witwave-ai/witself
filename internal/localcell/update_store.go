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
	"strings"
	"time"

	"github.com/witwave-ai/witself/internal/id"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const (
	errUpdateStoreScope      fixedCause = "update_store_scope"
	errUpdateHistoryMissing  fixedCause = "update_history_missing"
	errUpdateCounterBackward fixedCause = "update_counter_regressed"
	errUpdateCounterFull     fixedCause = "update_counter_exhausted"
	errUpdateStoreRecord     fixedCause = "update_store_record"
	updateStoreMaxBytes                 = 1 << 20
)

type updateStoreScope struct{ InstallationID, Root, UID string }
type updateCounter struct {
	Scope updateStoreScope
	Value int
}
type updateStore struct {
	cell      *Cell
	hold      *UpdateHold
	cold      *updateColdSource
	scope     updateStoreScope
	owner     update.OwnerEvidence
	issued    int
	operation string

	stageInstallation updateStageInstallationHold
}

func newUpdateStore(ctx context.Context, c *Cell, hold *UpdateHold) (updateStore, error) {
	owner, reason := c.readUpdateStableOwner(ctx, hold)
	if reason != 0 {
		return updateStore{}, errUpdateStoreScope
	}
	return updateStore{cell: c, hold: hold, owner: owner.Evidence(),
		scope: updateStoreScope{owner.InstallationID, owner.Root, owner.UID}}, nil
}

func (s updateStore) underUpdateColdSource(source updateColdSource) (updateStore, error) {
	if s.cold != nil || s.cell == nil || s.hold == nil || source.cell != s.cell || source.hold != s.hold ||
		source.installationID != s.scope.InstallationID || missingUpdateColdHold(source.hostSession) {
		return updateStore{}, errUpdateStoreScope
	}
	s.cold = &source
	return s, nil
}

func (s updateStore) checkUpdateStore(ctx context.Context) bool {
	if s.stageInstallation != nil && s.stageInstallation.RevalidateInstallation(ctx, s.scope.Root) != nil {
		s.hold.failUpdatePublication(errUpdateStoreScope)
		return false
	}
	current, err := newUpdateStore(ctx, s.cell, s.hold)
	if err != nil || current.scope != s.scope || current.owner != s.owner || privateDir(s.cell.path("journal"), false) != nil {
		return false
	}
	if s.cold != nil && s.cold.checkUpdateColdHolds(ctx) != nil {
		s.hold.failUpdatePublication(errUpdateColdHold)
		return false
	}
	return true
}

// withUpdateOperation binds a prepared operation to a directory under the held root.
func (s updateStore) withUpdateOperation(ctx context.Context, key updateTxnKey, use func(*os.File, updatePreparation) error) error {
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
	const name = "preparation.json"
	pinned, err := openUpdateCapacityEntry(parent, name, unix.O_PATH)
	if err != nil {
		return errUpdateReserveInvalid
	}
	defer func() { _ = pinned.Close() }()
	info, err := pinned.Stat()
	if err != nil || !privateUpdateLockFile(info) || info.Size() > updateStoreMaxBytes {
		return errUpdateReserveInvalid
	}
	f, err := openUpdateCapacityEntry(parent, name, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_NOATIME)
	if err != nil {
		return errUpdateReserveInvalid
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil || !privateUpdateLockFile(opened) || !sameUpdateLogFile(info, opened) {
		return errUpdateReserveInvalid
	}
	data, err := io.ReadAll(io.LimitReader(f, updateStoreMaxBytes+1))
	after, afterErr := f.Stat()
	prep, decodeErr := s.decodeUpdatePreparation(data)
	if err != nil || afterErr != nil || !privateUpdateLockFile(after) || !sameUpdateLogFile(info, after) ||
		!updateCopyNamed(parent, name, f, false) || len(data) > updateStoreMaxBytes ||
		decodeErr != nil || prep.Fence.OperationID != key.operation ||
		prep.Fence.Generation != key.generation || prep.Owner.Evidence() != s.owner {
		return errUpdateReserveInvalid
	}
	return use(parent, prep)
}

func readUpdateStoreBytes(ctx context.Context, path string) ([]byte, error) {
	data, _, err := readUpdateStoreFile(ctx, path)
	return data, err
}

func readUpdateStoreFile(ctx context.Context, path string) ([]byte, os.FileInfo, error) {
	file, err := openRegularBy(ctx, openPrivateReader, privateUpdateLockFile, path, errUpdateStoreRecord, errUpdateStoreRecord, errUpdateStoreRecord)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, updateStoreMaxBytes+1))
	info, statErr := file.Stat()
	named, nameErr := updateLockNamedFile(path)
	if err != nil || len(data) > updateStoreMaxBytes || statErr != nil || nameErr != nil || !sameUpdateLogFile(info, named) {
		return nil, nil, errUpdateStoreRecord
	}
	return data, named, nil
}
func (s updateStore) canInitializeUpdateCounter(ctx context.Context, minimum int) bool {
	names, err := os.ReadDir(s.cell.path("journal", "updates"))
	if minimum > 0 || len(names) != 0 || err != nil && !errors.Is(err, os.ErrNotExist) {
		return false
	}
	if !s.canInitializeUpdateJournalNames() {
		return false
	}
	progress, err := s.cell.readUpdateJournal()
	return err == nil && ctx.Err() == nil && !progress.tornTail && progress.updateID == ""
}

func (s updateStore) canInitializeUpdateJournalNames() bool {
	names, err := os.ReadDir(s.cell.path("journal"))
	if err != nil {
		return false
	}
	for _, entry := range names {
		if name := entry.Name(); name == "maintenance.json" || strings.HasPrefix(name, "update-") {
			return false
		}
	}
	return true
}

// minimum is the greatest spent value proved by the history and binding readers.
func (s *updateStore) spendUpdateGeneration(ctx context.Context, minimum int) (int, error) {
	s.issued, s.operation = 0, ""
	if !s.checkUpdateStore(ctx) {
		return 0, errUpdateStoreScope
	}
	dir := s.cell.path("journal", "updates")
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) && privateDir(dir, false) != nil {
		return 0, errUpdateStoreRecord
	}
	path := filepath.Join(dir, "high-water.json")
	prior, err := readUpdateStoreBytes(ctx, path)
	counter := updateCounter{s.scope, 1}
	if errors.Is(err, os.ErrNotExist) {
		if !s.canInitializeUpdateCounter(ctx, minimum) {
			return 0, errUpdateHistoryMissing
		}
		if !s.checkUpdateStore(ctx) || privateDir(dir, true) != nil ||
			!s.checkUpdateStore(ctx) || syncDirectory(s.cell.path("journal")) != nil {
			return 0, errUpdateStoreRecord
		}
		prior, _ = json.Marshal(counter)
		if err := s.writeUpdateStoreRecord(ctx, path, nil, prior); err != nil {
			return 0, err
		}
	} else if err != nil {
		return 0, err
	} else if json.Unmarshal(prior, &counter) != nil {
		return 0, errUpdateStoreRecord
	}
	canonical, _ := json.Marshal(counter)
	switch {
	case !bytes.Equal(prior, canonical):
		return 0, errUpdateStoreRecord
	case counter.Scope != s.scope:
		return 0, errUpdateStoreScope
	case counter.Value < max(1, minimum):
		return 0, errUpdateCounterBackward
	case counter.Value == math.MaxInt:
		return 0, errUpdateCounterFull
	}
	counter.Value++
	operation, err := id.New("update")
	if err != nil {
		return 0, errUpdateStoreRecord
	}
	next, _ := json.Marshal(counter)
	if err := s.writeUpdateStoreRecord(ctx, path, prior, next); err != nil {
		return 0, err
	}
	s.issued, s.operation = counter.Value, operation
	return counter.Value, nil
}
func (s updateStore) writeUpdateStoreRecord(ctx context.Context, path string, prior, next []byte) error {
	dir := filepath.Dir(path)
	lost := false
	check := func() error {
		lost = lost || privateDir(dir, false) != nil || !s.checkUpdateStore(ctx)
		if lost {
			return errUpdateStoreRecord
		}
		return nil
	}
	checkPrior := func() error {
		got, err := readUpdateStoreBytes(ctx, path)
		if prior == nil && errors.Is(err, os.ErrNotExist) || prior != nil && err == nil && bytes.Equal(got, prior) {
			return nil
		}
		return errUpdateStoreRecord
	}
	policy := atomicRecordPolicy{invalid: errUpdateStoreRecord, create: errUpdateStoreRecord, persist: errUpdateStoreRecord}
	if len(next) > updateStoreMaxBytes || check() != nil || checkPrior() != nil ||
		writeAtomicRecord(path, next, checkPrior, check, policy) != nil {
		return errUpdateStoreRecord
	}
	if got, err := readUpdateStoreBytes(ctx, path); check() != nil || err != nil || !bytes.Equal(got, next) {
		return errUpdateStoreRecord
	}
	return nil
}

// A surviving final image was file-synced before rename. Settle its directory
// entry and reread it before using it as a prerequisite for another write.
func (s updateStore) ensureUpdateStoreRecord(ctx context.Context, path string, next []byte) error {
	dir := filepath.Dir(path)
	if !s.checkUpdateStore(ctx) || privateDir(dir, false) != nil {
		return errUpdateStoreRecord
	}
	got, err := readUpdateStoreBytes(ctx, path)
	if errors.Is(err, os.ErrNotExist) {
		return s.writeUpdateStoreRecord(ctx, path, nil, next)
	}
	if err != nil || !bytes.Equal(got, next) || !s.checkUpdateStore(ctx) || syncUpdateJournalDirectory(dir) != nil {
		return errUpdateStoreRecord
	}
	if got, err = readUpdateStoreBytes(ctx, path); !s.checkUpdateStore(ctx) || err != nil || !bytes.Equal(got, next) {
		return errUpdateStoreRecord
	}
	return nil
}

// The reference carries the independently observed high-water value.
type updateRetainedReference struct {
	Scope         updateStoreScope
	Counter       int
	Lineage, Data string
}
type updatePreparation struct {
	Initial                              updateRetainedReference
	OperationID, SourceInventory         string
	Owner                                update.StableOwner
	Witness                              update.PreparationWitness
	Fence                                maintenanceFence
	StopEpoch                            uint64
	Target                               updateComponentSetIdentity
	Generation, Entry, Data, BindingPlan string
	Barrier                              updateBarrierRecord
}

func (p updatePreparation) updateReferenceImage(observed updateRetainedReference) (successor, valid bool) {
	next := p.Initial
	next.Data = p.Data
	return observed == next && next != p.Initial, next != p.Initial && (observed == p.Initial || observed == next)
}
func (s updateStore) updatePreparationBytes(p updatePreparation) ([]byte, error) {
	if p.Initial.Scope != s.scope || p.Initial.Counter < 2 || p.Fence.Generation != p.Initial.Counter ||
		p.Fence.OperationID != p.OperationID || !p.Fence.valid() || p.Fence.Since.Location() != time.UTC ||
		!p.Witness.Valid() || p.StopEpoch == 0 || p.Data == p.Initial.Data ||
		!updateTxnIDs(p.Initial.Lineage, p.Initial.Data, p.SourceInventory, p.Generation, p.Entry, p.Data, p.BindingPlan) ||
		!validUpdateSetIdentity(p.Target, false) || !p.Barrier.validUpdateBarrier() ||
		p.Barrier.InstallationID != s.scope.InstallationID || p.Barrier.SourceDigest != p.SourceInventory ||
		p.Witness.BootID != "linux-"+strings.TrimPrefix(p.Barrier.BootID, "linux:") ||
		(p.Barrier.Method == updateBarrierCensus && p.Barrier.Observer != p.Witness) {
		return nil, errUpdateStoreRecord
	}
	return json.Marshal(p)
}

func (s updateStore) decodeUpdatePreparation(data []byte) (updatePreparation, error) {
	var p updatePreparation
	if json.Unmarshal(data, &p) != nil {
		return updatePreparation{}, errUpdateStoreRecord
	}
	canonical, err := s.updatePreparationBytes(p)
	if err != nil || !bytes.Equal(canonical, data) {
		return updatePreparation{}, errUpdateStoreRecord
	}
	return p, nil
}

// A private prefix is a possible cut, never proof of durable preparation.
func (s updateStore) observeUpdatePreparation(ctx context.Context, dir string, expected []byte) (updateTxnPresence, updatePreparation, error) {
	if err := privateDir(dir, false); err != nil {
		return updateTxnUnknown, updatePreparation{}, err
	}
	final, err := readUpdateStoreBytes(ctx, filepath.Join(dir, "preparation.json"))
	if err == nil && bytes.Equal(final, expected) {
		preparation, err := s.decodeUpdatePreparation(final)
		if err != nil {
			return updateTxnUnknown, updatePreparation{}, err
		}
		return updateTxnPresent, preparation, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return updateTxnUnknown, updatePreparation{}, errUpdateStoreRecord
	}
	names, err := os.ReadDir(dir)
	switch {
	case err == nil && len(names) == 0:
		return updateTxnAbsent, updatePreparation{}, nil
	case err == nil && len(names) == 1 && privateTempName(names[0].Name()):
		pending, err := readUpdateStoreBytes(ctx, filepath.Join(dir, names[0].Name()))
		if err == nil && bytes.HasPrefix(expected, pending) {
			return updateTxnUnknown, updatePreparation{}, nil
		}
	}
	return updateTxnUnknown, updatePreparation{}, errUpdateStoreRecord
}
func (s *updateStore) publishUpdatePreparation(ctx context.Context, p updatePreparation) error {
	if s.issued != p.Initial.Counter || s.operation != p.OperationID {
		return errUpdateStoreRecord
	}
	data, err := s.updatePreparationBytes(p)
	if err != nil {
		return err
	}
	parent := s.cell.path("journal", "updates")
	dir := filepath.Join(parent, p.OperationID)
	if !s.checkUpdateStore(ctx) || s.owner != p.Owner.Evidence() || privateDir(parent, false) != nil {
		return errUpdateStoreScope
	}
	wantCounter, _ := json.Marshal(updateCounter{s.scope, p.Initial.Counter})
	counter, err := readUpdateStoreBytes(ctx, filepath.Join(parent, "high-water.json"))
	if err != nil || !bytes.Equal(counter, wantCounter) {
		return errUpdateStoreRecord
	}
	if !s.checkUpdateStore(ctx) || os.Mkdir(dir, 0o700) != nil || !s.checkUpdateStore(ctx) || syncDirectory(parent) != nil {
		return errUpdateStoreRecord
	}
	return s.writeUpdateStoreRecord(ctx, filepath.Join(dir, "preparation.json"), nil, data)
}

// Publish the private canonical record through the store's temporary protocol.
// A cut leaves the temporary for the next holder to observe.
func publishUpdateReserveRecord(dir string, data []byte, syncDir func() error, effect func(string, func() error)) {
	var f *os.File
	effect("record-create", func() (err error) { f, err = createPrivateTemp(dir); return err })
	if f == nil {
		return
	}
	defer func() { _ = f.Close() }()
	effect("record-write", func() error { _, err := f.Write(data); return err })
	effect("record-sync", func() error { return errors.Join(syncFile(f), f.Close()) })
	effect("record-rename", func() error {
		return unix.Renameat2(unix.AT_FDCWD, f.Name(), unix.AT_FDCWD, filepath.Join(dir, updateReserveRecordName), unix.RENAME_NOREPLACE)
	})
	effect("directory-sync", syncDir)
}
