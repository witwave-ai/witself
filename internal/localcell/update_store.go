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
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/witwave-ai/witself/internal/id"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const (
	errUpdateStoreScope      fixedCause = "update_store_scope"
	errUpdateStartingHost    fixedCause = "update_starting_host"
	errUpdateHistoryMissing  fixedCause = "update_history_missing"
	errUpdateCounterBackward fixedCause = "update_counter_regressed"
	errUpdateCounterFull     fixedCause = "update_counter_exhausted"
	errUpdateStoreRecord     fixedCause = "update_store_record"
	updateStoreMaxBytes                 = 1 << 20
	updateOldJournalName                = "journal-before.json"
	updatePlanName                      = "plan.json"
	updatePreparationName               = "preparation.json"
)

var updatePreparationNames = [...]string{updateOldJournalName, updatePlanName, updatePreparationName}

func updateStoreRecordLimit(name string) int {
	if name == updateOldJournalName {
		return updatePlanJournalMaxBytes
	}
	return updateStoreMaxBytes
}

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

	installation        updateInstallationHold
	targetControlDigest string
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
	if !s.checkStartingHold() {
		return updateStore{}, errUpdateStoreScope
	}
	return s, nil
}

func (s updateStore) underUpdateTarget(controlDigest string) (updateStore, error) {
	if s.targetControlDigest != "" || !update.ValidDigest(controlDigest) {
		return updateStore{}, errUpdateStoreScope
	}
	s.targetControlDigest = controlDigest
	return s, nil
}

// Refusing the effect leaves the step to the next command without failing the update.
func (s *updateStore) heldByStartingHost() bool {
	return s != nil && s.hold != nil && s.hold.starting
}

func (s updateStore) checkStartingHold() bool {
	var host updateColdHostSession
	if s.cold != nil {
		host = s.cold.hostSession
	}
	installation, startingInstallation := s.installation.(*startingUpdateHold)
	session, startingSession := host.(*startingUpdateHold)
	if !s.hold.starting {
		return !startingInstallation && !startingSession
	}
	return installation != nil && installation == session && installation.starting && installation.pair == s.hold &&
		s.cold.cell == s.cell && s.cold.hold == s.hold && s.cold.installationID == s.scope.InstallationID
}

func (s updateStore) checkUpdateStore(ctx context.Context) bool {
	return !missingUpdateColdHold(s.installation) && s.checkReadUpdateStore(ctx)
}

func (s updateStore) checkReadUpdateStore(ctx context.Context) bool {
	if s.cell == nil || s.hold == nil || !s.checkStartingHold() {
		return false
	}
	operation := updateOperation(ctx)
	if !missingUpdateColdHold(s.installation) && s.installation.RevalidateInstallation(operation, s.scope.Root) != nil {
		s.hold.failUpdatePublication(errUpdateStoreScope)
		return false
	}
	current, err := newUpdateStore(operation, s.cell, s.hold)
	if err != nil || current.scope != s.scope || current.owner != s.owner || privateDir(s.cell.path("journal"), false) != nil {
		return false
	}
	if s.cold != nil && s.cold.checkUpdateColdHolds(operation) != nil {
		s.hold.failUpdatePublication(errUpdateColdHold)
		return false
	}
	return ctx.Err() == nil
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
	return readUpdateStoreFileLimited(ctx, path, updateStoreRecordLimit(filepath.Base(path)))
}

func readUpdateStoreFileLimited(ctx context.Context, path string, limit int) ([]byte, os.FileInfo, error) {
	file, err := openRegularBy(ctx, openPrivateReader, privateUpdateLockFile, path, errUpdateStoreRecord, errUpdateStoreRecord, errUpdateStoreRecord)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	info, statErr := file.Stat()
	named, nameErr := updateLockNamedFile(path)
	if err != nil || len(data) > limit || statErr != nil || nameErr != nil || !sameUpdateLogFile(info, named) {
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
	if s.heldByStartingHost() {
		return 0, errUpdateStartingHost
	}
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
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		operation := updateOperation(ctx)
		if !s.checkUpdateStore(operation) || privateDir(dir, true) != nil ||
			!s.checkUpdateStore(operation) || syncDirectory(s.cell.path("journal")) != nil {
			s.hold.failUpdatePublication(errUpdateStoreRecord)
			return 0, errUpdateStoreRecord
		}
		prior, _ = json.Marshal(counter)
		if err := s.writeUpdateStoreRecord(operation, path, nil, prior); err != nil {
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

var syncUpdateStoreDirectory = syncDirectory

func (s updateStore) writeUpdateStoreRecord(ctx context.Context, path string, prior, next []byte) (err error) {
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
	effected := false
	defer func() {
		if effected {
			s.hold.failUpdatePublication(err)
		}
	}()
	policy := atomicRecordPolicy{
		invalid: errUpdateStoreRecord, create: errUpdateStoreRecord, persist: errUpdateStoreRecord,
		beforeWrite: func(*os.File) { effected = true }, syncRecordDirectory: syncUpdateStoreDirectory,
	}
	if len(next) > updateStoreMaxBytes || check() != nil || checkPrior() != nil || ctx.Err() != nil {
		return errUpdateStoreRecord
	}
	ctx = updateOperation(ctx)
	if writeAtomicRecord(path, next, checkPrior, check, policy) != nil {
		return errUpdateStoreRecord
	}
	if got, err := readUpdateStoreBytes(ctx, path); check() != nil || err != nil || !bytes.Equal(got, next) {
		return errUpdateStoreRecord
	}
	return nil
}

// A surviving final image was file-synced before rename. Settle its directory
// entry and reread it before using it as a prerequisite for another write.
func (s updateStore) ensureUpdateStoreRecord(ctx context.Context, path string, next []byte) (err error) {
	dir := filepath.Dir(path)
	if !s.checkUpdateStore(ctx) || privateDir(dir, false) != nil {
		return errUpdateStoreRecord
	}
	got, err := readUpdateStoreBytes(ctx, path)
	if errors.Is(err, os.ErrNotExist) {
		return s.writeUpdateStoreRecord(ctx, path, nil, next)
	}
	if err != nil || !bytes.Equal(got, next) || !s.checkUpdateStore(ctx) || ctx.Err() != nil {
		return errUpdateStoreRecord
	}
	ctx = updateOperation(ctx)
	defer func() { s.hold.failUpdatePublication(err) }()
	if syncUpdateJournalDirectory(dir) != nil {
		return errUpdateStoreRecord
	}
	if got, err = readUpdateStoreBytes(ctx, path); !s.checkUpdateStore(ctx) || err != nil || !bytes.Equal(got, next) {
		return errUpdateStoreRecord
	}
	return nil
}

const (
	updateAbortName    = "abort.json"
	updateDisposalName = "dispose.json"
	updateDisposedName = "disposed.json"
)

type updateAbortReason string

const (
	updateAbortFailedStep     updateAbortReason = "failed step"
	updateAbortDiscardConsent updateAbortReason = "consent to discard"
)

type updateAbortDecision struct {
	Operation  string
	Generation int
	Events     uint64
	Selected   string
	Revision   uint64
	Reason     updateAbortReason
}

type updateDisposalIdentity struct{ Device, Inode uint64 }
type updateDisposalTicket struct {
	Operation     string
	Generation    int
	Data, Custody string
	Copy, PG      updateDisposalIdentity
	Control       [5]string
}
type updateDisposalCompletion struct{ Ticket string }
type updateDisposalImage struct {
	Record json.RawMessage
	Digest string
}

func updateDisposalRecordBytes(record any) []byte {
	body, _ := json.Marshal(record)
	raw, _ := json.Marshal(updateDisposalImage{body, update.Digest(body)})
	return raw
}

func readUpdateDisposalRecord(ctx context.Context, path string, record any) (bool, error) {
	raw, err := readUpdateStoreBytes(ctx, path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	var image updateDisposalImage
	if err != nil || !decodeUpdatePermit(raw, &image) || image.Digest != update.Digest(image.Record) || !decodeUpdatePermit(image.Record, record) {
		return false, errUpdateStoreRecord
	}
	return true, nil
}

func (a updateAbortDecision) matchesUpdateAbort(prep updatePreparation, plan updatePlan, events uint64) bool {
	if a.Operation != prep.OperationID || a.Generation != prep.Fence.Generation || a.Events != events ||
		a.Selected != plan.updateReferenceSource().generation || a.Events > updateTxnEventLimit-2 {
		return false
	}
	switch a.Reason {
	case updateAbortFailedStep, updateAbortDiscardConsent:
	default:
		return false
	}
	staged := prep.StopEpoch
	if !plan.TargetStaged {
		staged++
	}
	return a.Revision == prep.StopEpoch && (plan.TargetStaged || events <= 9) ||
		a.Revision == staged && events >= 9 || a.Revision == staged+2 && events == updateTxnEventLimit-2
}

func (s updateStore) readUpdateDisposalProgress(ctx context.Context, parent *os.File, prep updatePreparation, requireOpen bool) (updatePlan, updateTxnScanResult, error) {
	dir := s.cell.path("journal", "updates", prep.OperationID)
	stored, plan, prepErr := s.readUpdatePreparationSet(ctx, dir)
	log, logErr := s.cell.readUpdateLog(ctx)
	if prepErr != nil || !reflect.DeepEqual(stored, prep) || logErr != nil || log.tornTail || requireOpen && log.updateComplete {
		return updatePlan{}, updateTxnScanResult{}, errUpdateStoreRecord
	}
	if log.updateComplete && log.pending == nil {
		log.pending = &Interruption{Operation: "update"}
	}
	intent := plan.updatePlanIntent(prep)
	subject := updateTxnSubject{intent.id, intent.key, prep.updateTxnOwner()}
	seen, err := s.cell.observeUpdateProgressPrefix(ctx, log, subject, true)
	progress, valid := updateTxnScanPrefix(subject, seen.progress)
	if err != nil || !valid || !sameUpdatePGDir(parent, dir) || !s.checkUpdateStore(ctx) {
		return updatePlan{}, updateTxnScanResult{}, errUpdateStoreRecord
	}
	return plan, progress, nil
}

func (s updateStore) readUpdateDisposalRecords(ctx context.Context, parent *os.File, prep updatePreparation) (abort updateAbortDecision, ticket updateDisposalTicket, done bool, err error) {
	pinned := "/proc/self/fd/" + strconv.FormatUint(uint64(parent.Fd()), 10)
	var completion updateDisposalCompletion
	var present [3]bool
	var damaged bool
	for i, record := range [...]any{&abort, &ticket, &completion} {
		present[i], err = readUpdateDisposalRecord(ctx, filepath.Join(pinned, [...]string{updateAbortName, updateDisposalName, updateDisposedName}[i]), record)
		if err != nil || i > 0 && present[i] && !present[i-1] {
			damaged = true
			break
		}
	}
	if !present[0] {
		if damaged {
			err = errUpdateStoreRecord
		}
		return updateAbortDecision{}, ticket, false, err
	}
	plan, progress, err := s.readUpdateDisposalProgress(ctx, parent, prep, false)
	if err != nil || !abort.matchesUpdateAbort(prep, plan, progress.head.revision) {
		return updateAbortDecision{}, ticket, false, errUpdateStoreRecord
	}
	if damaged || present[1] && (ticket.Operation != prep.OperationID || ticket.Generation != prep.Fence.Generation || ticket.Data != prep.Data || ticket.Custody != plan.Custody ||
		ticket.Control[2] != prep.SourceSystem || ticket.Control[3] != "shut down" ||
		ticket.Copy.Inode == 0 && (ticket.Copy.Device != 0 || ticket.PG != (updateDisposalIdentity{})) ||
		ticket.PG.Inode == 0 && ticket.PG.Device != 0 || ticket.PG.Inode != 0 && (ticket.PG.Device != ticket.Copy.Device || ticket.PG == ticket.Copy)) ||
		present[2] && completion.Ticket != update.Digest(updateDisposalRecordBytes(ticket)) {
		return abort, ticket, false, errUpdateStoreRecord
	}
	return abort, ticket, present[2], nil
}

var afterUpdateDisposalRecordEffect func(string, string) error

func (s updateStore) writeUpdateDisposalRecord(ctx context.Context, parent *os.File, name string, record any, check func() bool) error {
	return s.saveUpdatePrivateRecord(ctx, parent, name, updateDisposalRecordBytes(record), check, true)
}

func (s updateStore) syncUpdateDisposalRecord(ctx context.Context, parent *os.File, name string, record any, check func() bool) error {
	return s.saveUpdatePrivateRecord(ctx, parent, name, updateDisposalRecordBytes(record), check, false)
}

func (s updateStore) saveUpdatePrivateRecord(ctx context.Context, parent *os.File, name string, next []byte, check func() bool, publish bool) (err error) {
	if s.cold == nil {
		return errUpdateStoreScope
	}
	if _, busy := activeUpdateLogWriters.LoadOrStore(s.hold, struct{}{}); busy {
		return errUpdateStoreRecord
	}
	defer activeUpdateLogWriters.Delete(s.hold)
	pinned := "/proc/self/fd/" + strconv.FormatUint(uint64(parent.Fd()), 10)
	path := filepath.Join(pinned, name)
	prior, priorInfo, readErr := readUpdateStoreFile(ctx, path)
	touched := false
	defer func() {
		if touched {
			s.hold.failUpdatePublication(err)
		}
	}()
	run := func(site string, effect func() error) {
		if err != nil {
			return
		}
		if !updateProcessHolds(ctx, s) || !check() || !updateProcessHolds(ctx, s) {
			err = errUpdateStoreRecord
			return
		}
		touched = true
		if name == updateMoveTicketName {
			err = updateTicketEffect(site, effect)
		} else if effect() != nil || afterUpdateDisposalRecordEffect != nil && afterUpdateDisposalRecordEffect(name, site) != nil {
			err = errUpdateStoreRecord
		}
	}
	if publish && errors.Is(readErr, os.ErrNotExist) {
		pending := ".pending-" + name
		pendingPath := filepath.Join(pinned, pending)
		var before []byte
		info, inspectErr := updateLockNamedFile(pendingPath)
		// These two tickets record what their holder saw: device numbers and the
		// old folder's state. The next holder may see others, and nothing was
		// published from a leftover, so its bytes do not matter.
		if name != updateDisposalName && name != updateMoveTicketName {
			before, info, inspectErr = readUpdateStoreFile(ctx, pendingPath)
		}
		if !errors.Is(inspectErr, os.ErrNotExist) {
			if inspectErr != nil || len(before) > len(next) || !bytes.HasPrefix(next, bytes.TrimRight(before, "\x00")) {
				return errUpdateStoreRecord
			}
			run("pending-remove", func() error {
				current, statErr := updateLockNamedFile(pendingPath)
				if statErr != nil || !sameUpdateLogFile(info, current) {
					return errUpdateStoreRecord
				}
				return unix.Unlinkat(int(parent.Fd()), pending, 0)
			})
		}
		priorInfo = publishUpdatePrivateRecord(pinned, name, next, parent.Sync, run, pending)
	} else if readErr == nil && bytes.Equal(prior, next) && (!publish || name != updateMoveTicketName) {
		if name == updateMoveTicketName {
			run("record-sync", func() error {
				f, err := openUpdateCapacityEntry(parent, name, unix.O_RDONLY|unix.O_NONBLOCK)
				if err != nil {
					return err
				}
				defer func() { _ = f.Close() }()
				if info, err := f.Stat(); err != nil || !privateUpdateLockFile(info) || !sameUpdateLogFile(priorInfo, info) {
					return errUpdateStoreRecord
				}
				return f.Sync()
			})
		}
		run("directory-sync", parent.Sync)
	} else {
		return errUpdateStoreRecord
	}
	if raw, info, readErr := readUpdateStoreFile(ctx, path); err != nil || readErr != nil || !bytes.Equal(raw, next) ||
		!sameUpdateLogFile(priorInfo, info) || !check() || !updateProcessHolds(ctx, s) {
		return errUpdateStoreRecord
	}
	return nil
}

func (s updateStore) recordUpdateAbort(ctx context.Context, key updateTxnKey, abort updateAbortDecision, read func() (updateTxnSelection, error)) error {
	if read == nil {
		return errUpdateStoreRecord
	}
	return s.withUpdateOperation(ctx, key, func(parent *os.File, prep updatePreparation) error {
		check := func() bool {
			plan, progress, err := s.readUpdateDisposalProgress(ctx, parent, prep, true)
			selection, selectErr := read()
			if err != nil || selectErr != nil {
				return false
			}
			decision, ok := updateAbortFor(plan, prep, progress, selection)
			return ok && decision == abort
		}
		if err := s.writeUpdateDisposalRecord(ctx, parent, updateAbortName, abort, check); err != nil {
			return err
		}
		// Only a record that stands ends the way forward.
		s.hold.withdrawUpdatePublication()
		return nil
	})
}

const updateSQLTargetName = "sql-target.json"

var afterUpdateSQLEffect func(string) error

func (s updateStore) checkUpdateSQLRecord(ctx context.Context, dir string, prep updatePreparation, e update.SQLEvidence) bool {
	raw, err := readUpdateStoreBytes(ctx, filepath.Join(dir, updatePlanName))
	var plan updatePlan
	scope := updatePermitScope{s.scope.InstallationID, prep.OperationID, prep.Fence.Generation, prep.Data}
	if err != nil || update.Digest(raw) != prep.BindingPlan || json.Unmarshal(raw, &plan) != nil ||
		e.Operation != prep.OperationID || e.Generation != uint64(prep.Fence.Generation) || e.Candidate != prep.Data ||
		e.Reading.Directory != filepath.Join(dir, "copy", "pg") ||
		plan.TargetPostgreSQL != "16."+strconv.Itoa(e.Reading.Version%10000) || e.Reading.Account != plan.Account ||
		e.Reading.Marker != updateSQLMarker(scope) || e.Reading.Principals != updateSQLPrincipals() ||
		e.From != plan.SchemaFrom || e.Reading.Schemas != plan.SchemaTo || e.Migration != plan.Migration.Digest {
		return false
	}
	recovery := false
	if e.Final {
		raw, err := readUpdateStoreBytes(ctx, filepath.Join(dir, updateSQLTargetName))
		target, decodeErr := update.ReadSQLEvidence(raw)
		if err != nil || decodeErr != nil || target.Previous != prep.BindingPlan || !e.Follows(target) {
			return false
		}
		recovery = target.Start.Attempt != e.Start.Attempt
	} else if e.Previous != prep.BindingPlan {
		return false
	}
	permit := readUpdatePermit(ctx, s.scope.Root, scope, e.Start.Attempt)
	return permit.State == updatePermitPermitted && permit.Intent.Role == updatePGPermitRole(recovery) &&
		permit.Binding.PID == e.Start.PID && permit.Binding.Identity == e.Start.Birth
}

func (s updateStore) readUpdateSQL(ctx context.Context, key updateTxnKey, start update.SQLStart, final bool) (update.SQLEvidence, error) {
	return s.useUpdateSQL(ctx, key, start, final, nil, nil, "")
}

func (s updateStore) publishUpdateSQL(ctx context.Context, key updateTxnKey, evidence update.SQLEvidence, live func() bool) error {
	if s.cold == nil || live == nil {
		return errUpdateStoreRecord
	}
	_, err := s.useUpdateSQL(ctx, key, evidence.Start, evidence.Final, &evidence, live, "")
	return err
}

func (s updateStore) useUpdateSQL(ctx context.Context, key updateTxnKey, start update.SQLStart, final bool, next *update.SQLEvidence, live func() bool, historicalAttempt string) (evidence update.SQLEvidence, err error) {
	name := updateSQLTargetName
	if final {
		attempt := start.Attempt
		if historicalAttempt != "" {
			attempt = historicalAttempt
		}
		if !update.ValidAttemptIdentifier(attempt) {
			return evidence, errUpdateStoreRecord
		}
		name = "sql-final-" + attempt + ".json"
	}
	err = s.withUpdateOperation(ctx, key, func(parent *os.File, prep updatePreparation) (err error) {
		dir := s.cell.path("journal", "updates", key.operation)
		pinned := "/proc/self/fd/" + strconv.FormatUint(uint64(parent.Fd()), 10)
		path := filepath.Join(pinned, name)
		check := func() bool {
			return (live == nil || live()) && updateProcessHolds(ctx, s) && sameUpdatePGDir(parent, dir)
		}
		syncParent := func() bool {
			if syncFile(parent) == nil {
				return true
			}
			s.hold.failUpdatePublication(errUpdateStoreRecord)
			return false
		}
		prior, readErr := readUpdateStoreBytes(ctx, path)
		raw := prior
		e, err := update.ReadSQLEvidence(prior)
		if next != nil {
			e = *next
			raw, err = e.Bytes()
		} else if readErr != nil {
			if historicalAttempt != "" && errors.Is(readErr, os.ErrNotExist) {
				scope := updatePermitScope{s.scope.InstallationID, prep.OperationID, prep.Fence.Generation, prep.Data}
				permit := readUpdatePermit(ctx, s.scope.Root, scope, historicalAttempt)
				var stat unix.Stat_t
				if permit.State != updatePermitPermitted || !isUpdatePGPermitRole(permit.Intent.Role) || !check() ||
					!syncParent() || !errors.Is(unix.Fstatat(int(parent.Fd()), name, &stat, unix.AT_SYMLINK_NOFOLLOW), os.ErrNotExist) || !check() {
					return errUpdateStoreRecord
				}
			}
			return readErr
		}
		sameStart := e.Start == start || !final && start == (update.SQLStart{})
		if historicalAttempt != "" {
			sameStart = e.Start.Attempt == historicalAttempt
		}
		if err != nil || e.Final != final || !sameStart ||
			!s.checkUpdateSQLRecord(ctx, dir, prep, e) || !check() || ctx.Err() != nil {
			return errUpdateStoreRecord
		}
		ctx = updateOperation(ctx)
		if errors.Is(readErr, os.ErrNotExist) {
			if final {
				if _, err := s.readUpdateSQL(ctx, key, update.SQLStart{}, false); err != nil {
					return errUpdateStoreRecord
				}
			}
			defer func() { s.hold.failUpdatePublication(err) }()
			pending := ".pending-" + name
			pendingPath := filepath.Join(pinned, pending)
			run := func(site string, effect func() error) {
				if err == nil && (!check() || effect() != nil || afterUpdateSQLEffect != nil && afterUpdateSQLEffect(site) != nil) {
					err = errUpdateStoreRecord
				}
			}
			if before, inspectErr := updateLockNamedFile(pendingPath); !errors.Is(inspectErr, os.ErrNotExist) {
				run("pending-remove", func() error {
					if current, err := updateLockNamedFile(pendingPath); inspectErr != nil || err != nil || !sameUpdateLogFile(before, current) {
						return errUpdateStoreRecord
					}
					return unix.Unlinkat(int(parent.Fd()), pending, 0)
				})
			}
			publishUpdatePrivateRecord(pinned, name, raw, parent.Sync, run, pending)
			if err != nil {
				return err
			}
		} else if readErr != nil || !bytes.Equal(prior, raw) || !syncParent() {
			return errUpdateStoreRecord
		}
		if got, err := readUpdateStoreBytes(ctx, path); err != nil || !bytes.Equal(got, raw) || !check() {
			return errUpdateStoreRecord
		}
		evidence = e
		return nil
	})
	return evidence, err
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
	SourceSystem                         string
	Owner                                update.StableOwner
	Witness                              update.PreparationWitness
	Fence                                maintenanceFence
	StopEpoch                            uint64
	Target                               updateComponentSetIdentity
	Generation, Entry, Data, BindingPlan string
	Barrier                              updateBarrierRecord
}

type updatePreparationInput struct {
	updatePreparation
	plan    updatePlan
	journal []byte
}

func (p updatePreparation) updateReferenceImage(observed updateRetainedReference) (successor, valid bool) {
	next := p.Initial
	next.Data = p.Data
	return observed == next && next != p.Initial, next != p.Initial && (observed == p.Initial || observed == next)
}
func (s updateStore) updatePreparationBytes(p updatePreparation) ([]byte, error) {
	if p.Initial.Scope != s.scope || p.Initial.Counter < 2 || p.Fence.Generation != p.Initial.Counter ||
		p.Fence.OperationID != p.OperationID || !p.Fence.valid() || p.Fence.Since.Location() != time.UTC ||
		!p.Witness.Valid() || p.StopEpoch == 0 || p.Data == p.Initial.Data || !checkpointDigits(p.SourceSystem, 20) ||
		!updateTxnIDs(p.Initial.Lineage, p.Initial.Data, p.SourceInventory, p.Generation, p.Entry, p.Data) ||
		!update.ValidDigest(p.BindingPlan) ||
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

func (s updateStore) readUpdatePreparationSet(ctx context.Context, dir string) (updatePreparation, updatePlan, error) {
	directory, err := updateLockDirectory(dir)
	if err != nil {
		return updatePreparation{}, updatePlan{}, errUpdateStoreRecord
	}
	var raw [3][]byte
	for i, name := range updatePreparationNames {
		raw[i], err = readUpdateStoreBytes(ctx, filepath.Join(dir, name))
		if err != nil {
			return updatePreparation{}, updatePlan{}, errUpdateStoreRecord
		}
	}
	prep, err := s.decodeUpdatePreparation(raw[2])
	plan, planErr := decodeUpdatePlan(raw[1], raw[0])
	if err != nil || planErr != nil || dir != filepath.Join(s.scope.Root, "journal", "updates", prep.OperationID) ||
		prep.BindingPlan != update.Digest(raw[1]) || !plan.matchesUpdatePreparation(prep) ||
		!sameUpdateReapDir(dir, directory) {
		return updatePreparation{}, updatePlan{}, errUpdateStoreRecord
	}
	return prep, plan, nil
}

// An existing folder can be an interrupted prefix. An independent holder
// settles and rereads a complete set before treating it as present.
func (s updateStore) observeUpdatePreparation(ctx context.Context, dir string, expected [3][]byte) (updateTxnPresence, updatePreparation, error) {
	if s.heldByStartingHost() {
		return updateTxnUnknown, updatePreparation{}, errUpdateStartingHost
	}
	parent := s.cell.path("journal", "updates")
	if filepath.Dir(dir) != parent || privateDir(parent, false) != nil || !s.checkUpdateStore(ctx) {
		return updateTxnUnknown, updatePreparation{}, errUpdateStoreRecord
	}
	info, err := updateLockDirectory(dir)
	if errors.Is(err, os.ErrNotExist) {
		return updateTxnAbsent, updatePreparation{}, nil
	}
	if err != nil {
		return updateTxnUnknown, updatePreparation{}, errUpdateStoreRecord
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) > len(expected) {
		return updateTxnUnknown, updatePreparation{}, errUpdateStoreRecord
	}
	// ReadDir orders the final names in publication order, after any temp.
	var pending string
	if len(entries) != 0 && updateCounterPendingName(entries[0].Name()) {
		pending, entries = entries[0].Name(), entries[1:]
	}
	for i, entry := range entries {
		name := updatePreparationNames[i]
		if entry.Name() != name {
			return updateTxnUnknown, updatePreparation{}, errUpdateStoreRecord
		}
		raw, err := readUpdateStoreBytes(ctx, filepath.Join(dir, name))
		if err != nil || !bytes.Equal(raw, expected[i]) {
			return updateTxnUnknown, updatePreparation{}, errUpdateStoreRecord
		}
	}
	if pending != "" {
		i := len(entries)
		raw, _, err := readUpdateStoreFileLimited(ctx, filepath.Join(dir, pending), updateStoreRecordLimit(updatePreparationNames[i]))
		if err != nil || !bytes.HasPrefix(expected[i], bytes.TrimRight(raw, "\x00")) {
			return updateTxnUnknown, updatePreparation{}, errUpdateStoreRecord
		}
	}
	if len(entries) != len(expected) {
		return updateTxnUnknown, updatePreparation{}, nil
	}
	if !sameUpdateReapDir(dir, info) || !s.checkUpdateStore(ctx) || ctx.Err() != nil {
		return updateTxnUnknown, updatePreparation{}, errUpdateStoreRecord
	}
	ctx = updateOperation(ctx)
	if syncUpdateJournalDirectory(dir) != nil {
		return updateTxnUnknown, updatePreparation{}, errUpdateStoreRecord
	}
	prep, _, err := s.readUpdatePreparationSet(ctx, dir)
	encoded, encodeErr := s.updatePreparationBytes(prep)
	if err != nil || encodeErr != nil || !bytes.Equal(encoded, expected[2]) ||
		!sameUpdateReapDir(dir, info) || !s.checkUpdateStore(ctx) {
		return updateTxnUnknown, updatePreparation{}, errUpdateStoreRecord
	}
	return updateTxnPresent, prep, nil
}

var afterUpdatePreparationEffect func(string, string) error

func (s *updateStore) publishUpdatePreparation(ctx context.Context, input updatePreparationInput) (err error) {
	if s.heldByStartingHost() {
		return errUpdateStartingHost
	}
	p := input.updatePreparation
	if s.issued != p.Initial.Counter || s.operation != p.OperationID {
		return errUpdateStoreRecord
	}
	data, err := s.updatePreparationRecords(p, input.plan, input.journal)
	if err != nil {
		return err
	}
	parent := s.cell.path("journal", "updates")
	dir := filepath.Join(parent, p.OperationID)
	parentInfo, err := updateLockDirectory(parent)
	if err != nil || !s.checkUpdateStore(ctx) || s.owner != p.Owner.Evidence() {
		return errUpdateStoreScope
	}
	wantCounter, _ := json.Marshal(updateCounter{s.scope, p.Initial.Counter})
	counter, err := readUpdateStoreBytes(ctx, filepath.Join(parent, "high-water.json"))
	if err != nil || !bytes.Equal(counter, wantCounter) {
		return errUpdateStoreRecord
	}
	if !sameUpdateReapDir(parent, parentInfo) || !s.checkUpdateStore(ctx) || ctx.Err() != nil {
		return errUpdateStoreRecord
	}
	ctx = updateOperation(ctx)
	if os.Mkdir(dir, 0o700) != nil {
		return errUpdateStoreRecord
	}
	defer func() { s.hold.failUpdatePublication(err) }()
	hook := func(record, effect string) bool {
		return afterUpdatePreparationEffect == nil || afterUpdatePreparationEffect(record, effect) == nil
	}
	if !hook("", "mkdir") {
		return errUpdateStoreRecord
	}
	info, err := updateLockDirectory(dir)
	if err != nil {
		return errUpdateStoreRecord
	}
	check := func() bool {
		return sameUpdateReapDir(parent, parentInfo) && sameUpdateReapDir(dir, info) && s.checkUpdateStore(ctx)
	}
	if !check() || syncUpdateJournalDirectory(parent) != nil || !hook("", "parent-sync") {
		return errUpdateStoreRecord
	}
	for i, name := range updatePreparationNames {
		publishUpdatePrivateRecord(dir, name, data[i], func() error { return syncUpdateJournalDirectory(dir) },
			func(site string, effect func() error) {
				if err == nil && (!check() || effect() != nil || !hook(name, site)) {
					err = errUpdateStoreRecord
				}
			})
		if err != nil {
			return err
		}
	}
	stored, _, err := s.readUpdatePreparationSet(ctx, dir)
	encoded, encodeErr := s.updatePreparationBytes(stored)
	if err != nil || encodeErr != nil || !bytes.Equal(encoded, data[2]) || !check() {
		return errUpdateStoreRecord
	}
	return nil
}

// Publish the private canonical record through the store's temporary protocol.
// A cut leaves the temporary for the next holder to observe.
func publishUpdateReserveRecord(dir string, data []byte, syncDir func() error, effect func(string, func() error)) {
	publishUpdatePrivateRecord(dir, updateReserveRecordName, data, syncDir, effect)
}

func publishUpdatePrivateRecord(dir, name string, data []byte, syncDir func() error, effect func(string, func() error), pending ...string) (published os.FileInfo) {
	publishUpdateRecordTemp(dir, data, syncDir, effect, func(path string, synced os.FileInfo) error {
		info, err := updateLockNamedFile(path)
		if err != nil || !sameUpdateLogFile(synced, info) {
			return errUpdateStoreRecord
		}
		published = synced
		return unix.Renameat2(unix.AT_FDCWD, path, unix.AT_FDCWD, filepath.Join(dir, name), unix.RENAME_NOREPLACE)
	}, pending...)
	return published
}

func publishUpdateRecordTemp(dir string, data []byte, syncDir func() error, effect func(string, func() error), rename func(string, os.FileInfo) error, pending ...string) {
	var f *os.File
	effect("record-create", func() (err error) {
		if len(pending) == 0 {
			f, err = createPrivateTemp(dir)
		} else {
			f, err = os.OpenFile(filepath.Join(dir, pending[0]), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		}
		return err
	})
	if f == nil {
		return
	}
	defer func() { _ = f.Close() }()
	effect("record-write", func() error { _, err := f.Write(data); return err })
	var synced os.FileInfo
	effect("record-sync", func() error {
		var err error
		synced, err = f.Stat()
		return errors.Join(err, syncFile(f), f.Close())
	})
	effect("record-rename", func() error { return rename(f.Name(), synced) })
	effect("directory-sync", syncDir)
}

func (c *updateCopySession) writeUpdateCopyWitness(data []byte) error {
	f, err := c.createCopyFile(c.dir, updateCopyPendingWitness, "witness-create")
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := c.effect("witness-write", c.dir, f, func() error { _, err := f.Write(data); return err }); err != nil {
		return err
	}
	if err := c.effect("witness-sync", c.dir, f, f.Sync); err != nil {
		return err
	}
	return c.sealCopyRecord(f, updateCopyPendingWitness, checkpointWitnessName, "witness")
}

func (s updateStore) updateLandingScope(ticket update.MoveTicket, writing bool) func(context.Context) error {
	return func(ctx context.Context) error {
		if s.cell == nil || writing && s.cold == nil || ticket.InstallationID != s.scope.InstallationID || ticket.Root != s.scope.Root {
			return errUpdateLandScope
		}
		fence, fenceErr := s.cell.readMaintenanceFence(ctx)
		original, prepErr := readUpdateStoreBytes(ctx, s.cell.path("journal", "updates", ticket.OperationID, updatePreparationName))
		prep, prepDecodeErr := s.decodeUpdatePreparation(original)
		raw, err := readUpdateStoreBytes(ctx, s.cell.path("journal", "updates", ticket.OperationID, updateMoveTicketName))
		observed, decodeErr := update.ReadMoveTicket(raw)
		if fenceErr != nil || fence == nil && writing ||
			prepErr != nil || prepDecodeErr != nil || prep.OperationID != ticket.OperationID || prep.Fence.Generation != ticket.Generation ||
			fence != nil && *fence != prep.Fence ||
			err != nil || decodeErr != nil || observed != ticket || !s.checkUpdateStore(ctx) {
			return errUpdateLandScope
		}
		return nil
	}
}

type updateLandingProof struct {
	hold         *UpdateHold
	ticket       update.MoveTicket
	root, source os.FileInfo
	oldDiffers   bool
}

func (s updateStore) landUpdateData(ctx context.Context, ticket update.MoveTicket, inventory updateLandInventory, hooks updateLandHooks) (*updateLandingProof, error) {
	files, oldDiffers, err := runUpdateLanding(ctx, ticket, inventory, s.updateLandingScope(ticket, true), hooks)
	if errors.Is(err, errUpdateLandSync) || errors.Is(err, errUpdateLandRename) {
		// A second sync by this holder could report a lost write as durable.
		s.hold.failUpdatePublication(err)
	}
	if err != nil {
		return nil, err
	}
	return &updateLandingProof{s.hold, ticket, files[landRoot], files[landSource], oldDiffers}, nil
}
