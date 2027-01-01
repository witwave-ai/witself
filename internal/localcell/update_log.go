//go:build linux

package localcell

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

type updateLog struct {
	journalProgress
	journalUpdateEvidence
	nameFile   os.FileInfo
	directory  os.FileInfo
	length     int64
	digest     [sha256.Size]byte
	cleanup    *Interruption
	competing  bool
	tornOpener bool
}

// readUpdateLog observes the complete prefix and the cleanup mark. A holder
// must settle a visible prefix before relying on its durability after a cut.
func (c *Cell) readUpdateLog(ctx context.Context) (updateLog, error) {
	if err := ctx.Err(); err != nil {
		return updateLog{}, err
	}
	invalid := errors.New("invalid local cell journal")
	path := c.path("journal", "operations.jsonl")
	f, err := openRegular(ctx, path, invalid, invalid, errors.New("cannot read local cell journal"))
	if errors.Is(err, os.ErrNotExist) {
		log := updateLog{journalProgress: journalProgress{absent: true}}
		err := c.observeUpdateLogCleanup(ctx, &log)
		dir, dirErr := os.Lstat(c.path("journal"))
		if err == nil && !errors.Is(dirErr, os.ErrNotExist) && (dirErr != nil || !dir.IsDir()) {
			err = errUpdatePartialState
		}
		if _, statErr := os.Lstat(path); err == nil && !errors.Is(statErr, os.ErrNotExist) {
			err = errUpdatePartialState
		}
		return log, err
	}
	if err != nil {
		return updateLog{}, err
	}
	defer func() { _ = f.Close() }()
	return c.observeUpdateLog(ctx, f)
}

func (c *Cell) observeUpdateLog(ctx context.Context, f *os.File) (updateLog, error) {
	var log updateLog
	info, err := f.Stat()
	if err != nil || !privateUpdateLockFile(info) {
		return log, errUpdatePartialState
	}
	named, err := updateLockNamedFile(f.Name())
	if err != nil || !sameUpdateLogFile(info, named) {
		return log, errUpdatePartialState
	}
	log.directory, err = os.Lstat(c.path("journal"))
	if err != nil || !log.directory.IsDir() {
		return log, errUpdatePartialState
	}
	log.length = info.Size()
	body := io.NewSectionReader(f, 0, log.length)
	log.prefix = sha256.New()
	log.ctx = ctx
	log.journalProgress, err = parseJournalFile(body, &log.journalUpdateEvidence)
	log.ctx = nil
	if ctx.Err() != nil {
		return log, ctx.Err()
	}
	if err != nil {
		return log, err
	}
	log.readFile = info
	copy(log.digest[:], log.prefix.Sum(nil))
	log.tornOpener = log.tornTail && log.pending == nil
	if log.length != log.durableBytes+int64(len(log.tail))+log.padding {
		return log, errUpdatePartialState
	}
	if err := c.observeUpdateLogCleanup(ctx, &log); err != nil {
		return log, err
	}
	log.nameFile, err = updateLockNamedFile(f.Name())
	if err != nil || !sameUpdateLogFile(info, log.nameFile) || !c.sameUpdateLogDirectory(log.directory) {
		return log, errUpdatePartialState
	}
	return log, nil
}

func (c *Cell) observeUpdateLogCleanup(ctx context.Context, log *updateLog) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cleanup, err := c.cleanupInterruption(ctx)
	if err != nil {
		return err
	}
	log.cleanup = cleanup
	log.competing = cleanup != nil || log.pending != nil && log.pending.Operation != "update"
	if cleanup != nil {
		if log.pending == nil {
			log.pending, log.cleanupOnly = cleanup, true
		} else if log.pending.Operation != cleanup.Operation {
			return errors.New("mismatched local cell journal operation")
		}
	}
	return ctx.Err()
}

func sameUpdateLogFile(first, second os.FileInfo) bool {
	return first != nil && second != nil && second.Mode().IsRegular() &&
		os.SameFile(first, second) && first.Size() == second.Size() && first.ModTime().Equal(second.ModTime())
}

func (c *Cell) sameUpdateLogDirectory(expected os.FileInfo) bool {
	info, err := os.Lstat(c.path("journal"))
	return err == nil && info.IsDir() && os.SameFile(expected, info)
}

// The caller authenticates the exact proposed line against the protected
// event or terminal settlement evidence.
type updateLogSuffix struct {
	operationID string
	line        string
}

type updateFenceAcknowledgment struct {
	InstallationID  string
	Fence           maintenanceFence
	Evaluator       update.EvaluatorIdentity
	JournalRevision uint64
	Previous        updateProgressLink
	source          *updateColdSource
}

func (s updateStore) checkUpdateMaintenancePreparation(ctx context.Context, prep updatePreparation) error {
	want, err := s.updatePreparationBytes(prep)
	if err != nil || !s.checkUpdateStore(ctx) || prep.Owner.Evidence() != s.owner ||
		privateDir(s.cell.path("journal", "updates"), false) != nil ||
		privateDir(s.cell.path("journal", "updates", prep.OperationID), false) != nil {
		return errUpdatePartialState
	}
	got, err := readUpdateStoreBytes(ctx, s.cell.path("journal", "updates", prep.OperationID, "preparation.json"))
	if err != nil || !bytes.Equal(got, want) {
		return errUpdatePartialState
	}
	return nil
}

func (s updateStore) settleUpdateStoreRecord(ctx context.Context, path string, want []byte) error {
	if !s.checkUpdateStore(ctx) || ctx.Err() != nil {
		return errUpdatePartialState
	}
	ctx = updateOperation(ctx)
	if syncUpdateJournalDirectory(filepath.Dir(path)) == nil {
		if got, err := readUpdateStoreBytes(ctx, path); err == nil && bytes.Equal(got, want) && s.checkUpdateStore(ctx) {
			return nil
		}
	}
	return errUpdatePartialState
}

func (s updateStore) publishUpdateMaintenance(ctx context.Context, prep updatePreparation, log updateLog) (err error) {
	if log.pending == nil || log.pending.Operation != "update" || log.updateID != prep.OperationID ||
		s.checkUpdateMaintenancePreparation(ctx, prep) != nil || ctx.Err() != nil {
		return errUpdatePartialState
	}
	ctx = updateOperation(ctx)
	settled, err := s.cell.settleUpdateLog(ctx, s.hold, log, updateLogSuffix{}, &s)
	if err != nil || settled.pending == nil || settled.updateID != prep.OperationID {
		return errUpdatePartialState
	}
	data := updateMaintenanceBytes(prep.Fence)
	defer func() { s.hold.failUpdatePublication(err) }()
	path := s.cell.path("journal", "maintenance.json")
	got, err := readUpdateStoreBytes(ctx, path)
	if errors.Is(err, os.ErrNotExist) {
		return s.writeUpdateStoreRecord(ctx, path, nil, data)
	}
	if err != nil || !bytes.Equal(got, data) {
		return errMaintenanceFenceActive
	}
	return s.settleUpdateStoreRecord(ctx, path, data)
}

func currentUpdateEvaluator() (update.EvaluatorIdentity, error) {
	pid := os.Getpid()
	start, alive, err := processIdentity(pid)
	witness, valid := update.PreparationWitnessFromLinuxLease(linuxRecordBoot(start), start, pid)
	if err != nil || !alive || !valid {
		return update.EvaluatorIdentity{}, errUpdatePartialState
	}
	return update.EvaluatorIdentity(witness), nil
}

func (s updateStore) acknowledgeUpdateMaintenance(ctx context.Context, prep updatePreparation, revision uint64, subject updateTxnSubject) (updateFenceAcknowledgment, error) {
	if s.heldByStartingHost() {
		return updateFenceAcknowledgment{}, errUpdateStartingHost
	}
	var ack updateFenceAcknowledgment
	if s.cold == nil ||
		subject.key != (updateTxnKey{s.scope.InstallationID, prep.OperationID, prep.Fence.Generation}) || subject.owner.fence != prep.Fence ||
		revision != prep.StopEpoch || s.checkUpdateMaintenancePreparation(ctx, prep) != nil {
		return ack, errUpdatePartialState
	}
	log, err := s.cell.readUpdateLog(ctx)
	if err != nil {
		return ack, errUpdatePartialState
	}
	seen, err := s.cell.observeUpdateProgress(ctx, log, subject)
	head := seen.progress.head
	if err != nil || head.revision != 5 {
		return ack, errUpdatePartialState
	}
	if _, err := s.cell.settleUpdateLog(ctx, s.hold, log, seen.suffix, &s); err != nil {
		return ack, errUpdatePartialState
	}
	want := updateMaintenanceBytes(prep.Fence)
	path := s.cell.path("journal", "maintenance.json")
	if s.settleUpdateStoreRecord(ctx, path, want) != nil {
		return ack, errMaintenanceFenceActive
	}
	if _, err := s.cell.observeUpdateStopped(ctx, s.scope.InstallationID, updateColdProcessIdentity, new([3]ProcessRecord)); err != nil {
		return ack, err
	}
	evaluator, err := currentUpdateEvaluator()
	if err != nil {
		return ack, errUpdatePartialState
	}
	if got, err := readUpdateStoreBytes(ctx, path); err != nil || !bytes.Equal(got, want) {
		return ack, errMaintenanceFenceActive
	}
	if !s.checkUpdateStore(ctx) {
		return ack, errUpdatePartialState
	}
	return updateFenceAcknowledgment{s.scope.InstallationID, prep.Fence, evaluator, revision, updateProgressLink{head.id, head.revision}, s.cold}, nil
}

// updateSettled attests the terminal settlement of one operation. The step
// that settles will be its only maker.
type updateSettled struct{ operationID string }

// The caller supplies this after terminal settlement and durable fence
// removal under the same uninterrupted hold.
type updateLogClosure struct {
	hold    *UpdateHold
	settled updateSettled
	line    string
}

type updateLogAppend struct {
	event updateTxnEvent
	line  string
}

const errUpdateLogTornOpener fixedCause = "torn local cell journal opener requires whole-cell repair"

func (c *Cell) settleUpdateLog(ctx context.Context, hold *UpdateHold, seen updateLog, suffix updateLogSuffix, store *updateStore) (updateLog, error) {
	if seen.tornOpener {
		return updateLog{}, errUpdateLogTornOpener
	}
	if seen.competing || seen.absent {
		return updateLog{}, errUpdatePartialState
	}
	if seen.tornTail {
		entry, canonical := canonicalUpdateLogLine(suffix.line)
		if seen.pending == nil || seen.pending.Operation != "update" || seen.updateID != suffix.operationID ||
			!canonical || !strings.HasPrefix(suffix.line, seen.tail) || !validUpdateJournalStep("update", entry.Step) ||
			entry.State != "started" && entry.State != "done" && entry.State != "failed" {
			return updateLog{}, errUpdatePartialState
		}
	}
	return c.changeUpdateLog(ctx, hold, seen, updateLogClosure{}, updateLogAppend{}, store)
}

func (c *Cell) closeUpdateLog(ctx context.Context, hold *UpdateHold, seen updateLog, proof updateLogClosure, store *updateStore) (updateLog, error) {
	if proof == (updateLogClosure{}) {
		return updateLog{}, errUpdatePartialState
	}
	return c.changeUpdateLog(ctx, hold, seen, proof, updateLogAppend{}, store)
}

func canonicalUpdateLogLine(line string) (journalEntry, bool) {
	if line == "" || len(line) > 64*1024 || strings.IndexByte(line, '\n') != len(line)-1 {
		return journalEntry{}, false
	}
	entry, id, wire := decodeJournalUpdate([]byte(line))
	if !wire || id != "" || entry.Operation != "update" || entry.At.IsZero() || entry.At.Location() != time.UTC {
		return journalEntry{}, false
	}
	raw, err := json.Marshal(updateJournalEntry{Operation: entry.Operation, Step: entry.Step, State: entry.State, At: entry.At})
	return entry, err == nil && line == string(raw)+"\n"
}

func (h *UpdateHold) failUpdatePublication(err error) {
	if err != nil {
		h.mu.Lock()
		if h.failure == nil {
			h.failure = err
		}
		h.mu.Unlock()
	}
}

// Store checks revalidate the pair themselves. Serialize journal effects per
// hold without keeping the pair's mutex across those checks.
var activeUpdateLogWriters sync.Map

var writeUpdateOpenBytes = (*os.File).Write

// The caller serializes reap, spend, preparation and opening under the
// command scope. This reservation covers the journal effects.
func (s *updateStore) openUpdateLog(ctx context.Context, input updatePreparationInput, seen updateLog) (_ updateLog, err error) {
	if s.heldByStartingHost() {
		return updateLog{}, errUpdateStartingHost
	}
	if s == nil || s.cell == nil || s.hold == nil || s.cold == nil || missingUpdateColdHold(ctx) {
		return updateLog{}, errUpdateStoreScope
	}
	if err := ctx.Err(); err != nil {
		return updateLog{}, err
	}
	c, hold, cold := s.cell, s.hold, s.cold
	p := input.updatePreparation
	if cold.cell != c || cold.hold != hold || cold.installationID != s.scope.InstallationID ||
		!validUpdateOperationID(p.OperationID) {
		return updateLog{}, errUpdateStoreScope
	}
	if _, busy := activeUpdateLogWriters.LoadOrStore(hold, struct{}{}); busy {
		return updateLog{}, errUpdatePartialState
	}
	defer activeUpdateLogWriters.Delete(hold)
	checkStore := func() bool {
		return s.cell == c && s.hold == hold && s.cold == cold && s.issued == p.Initial.Counter &&
			s.operation == p.OperationID && s.owner == p.Owner.Evidence() &&
			!hold.PublicationUnproved() && s.checkUpdateStore(ctx)
	}
	if !checkStore() {
		return updateLog{}, errUpdateStoreScope
	}
	// Exact matches for these canonical images authenticate the plan and
	// preparation as well as the saved journal they bind.
	expected, err := s.updatePreparationRecords(p, input.plan, input.journal)
	if err != nil {
		return updateLog{}, err
	}
	parent := c.path("journal", "updates")
	dir := filepath.Join(parent, p.OperationID)
	parentInfo, err := updateLockDirectory(parent)
	if err != nil {
		return updateLog{}, errUpdateStoreRecord
	}
	dirInfo, err := updateLockDirectory(dir)
	if err != nil {
		return updateLog{}, errUpdateStoreRecord
	}
	wantCounter, _ := json.Marshal(updateCounter{s.scope, p.Initial.Counter})
	counterPath := filepath.Join(parent, "high-water.json")
	var counterInfo os.FileInfo
	var members [len(updatePreparationNames)]os.FileInfo
	intactPreparation := func() bool {
		counter, info, err := readUpdateStoreFile(ctx, counterPath)
		if err != nil || !bytes.Equal(counter, wantCounter) {
			return false
		}
		counterInfo = info
		for i, name := range updatePreparationNames {
			raw, info, err := readUpdateStoreFile(ctx, filepath.Join(dir, name))
			if err != nil || !bytes.Equal(raw, expected[i]) ||
				members[i] != nil && !sameUpdateLogFile(members[i], info) {
				return false
			}
			members[i] = info
		}
		return true
	}
	checkPreparationNames := func() bool {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != len(members) {
			return false
		}
		for i, entry := range entries {
			name := updatePreparationNames[i]
			named, err := updateLockNamedFile(filepath.Join(dir, name))
			if entry.Name() != name || err != nil || !sameUpdateLogFile(members[i], named) {
				return false
			}
		}
		named, err := updateLockNamedFile(counterPath)
		return err == nil && sameUpdateLogFile(counterInfo, named) &&
			sameUpdateReapDir(dir, dirInfo) && sameUpdateReapDir(parent, parentInfo)
	}
	idle := func(log updateLog) bool {
		_, opened := log.history[p.OperationID]
		return !log.absent && log.pending == nil && !log.competing && log.cleanup == nil && !log.cleanupOnly &&
			!log.tornTail && !log.tornOpener && log.tail == "" && log.padding == 0 && !opened
	}
	if !idle(seen) {
		return updateLog{}, errUpdatePartialState
	}
	f, err := openRegularWriter(ctx, c.path("journal", "operations.jsonl"), os.O_RDWR|os.O_APPEND, 0, errUpdatePartialState, errUpdatePartialState)
	if err != nil {
		return updateLog{}, err
	}
	defer func() { _ = f.Close() }()
	current, err := c.observeUpdateLog(ctx, f)
	if err != nil {
		return updateLog{}, err
	}
	matchesIdle := func(log updateLog) bool {
		return idle(log) && sameUpdateLogFile(seen.nameFile, log.readFile) && seen.length == log.length &&
			seen.digest == log.digest && seen.tail == log.tail && seen.padding == log.padding
	}
	if !matchesIdle(current) || !os.SameFile(seen.directory, current.directory) {
		return updateLog{}, errUpdatePartialState
	}
	checkJournalName := func(expected os.FileInfo) bool {
		opened, statErr := f.Stat()
		named, nameErr := updateLockNamedFile(f.Name())
		return statErr == nil && privateUpdateLockFile(opened) && nameErr == nil &&
			sameUpdateLogFile(opened, named) && sameUpdateLogFile(expected, named) && c.sameUpdateLogDirectory(current.directory)
	}
	manifestPath := c.path("manifest.json")
	var manifestInfo os.FileInfo
	unobstructed := func() bool {
		info, err := updateLockNamedFile(manifestPath)
		if err != nil {
			return false
		}
		cleanup, cleanupErr := c.cleanupInterruption(ctx)
		fence, fenceErr := c.readMaintenanceFence(ctx)
		manifestInfo = info
		return cleanupErr == nil && cleanup == nil && fenceErr == nil && fence == nil
	}
	obstructionsStillAbsent := func() bool {
		named, nameErr := updateLockNamedFile(manifestPath)
		_, fenceErr := os.Lstat(c.path("journal", "maintenance.json"))
		return nameErr == nil && sameUpdateLogFile(manifestInfo, named) && errors.Is(fenceErr, os.ErrNotExist)
	}
	line, err := json.Marshal(updateJournalEntry{
		Operation: "update", Step: "operation", State: "started", At: time.Now().UTC(), UpdateID: p.OperationID,
	})
	line = append(line, '\n')
	if err != nil || len(line) > 64*1024 {
		return updateLog{}, errUpdatePartialState
	}
	ready := intactPreparation() && unobstructed() && checkStore() &&
		checkPreparationNames() && obstructionsStillAbsent() && checkJournalName(current.nameFile)
	if err := ctx.Err(); err != nil {
		return updateLog{}, err
	}
	if !ready {
		return updateLog{}, errUpdatePartialState
	}
	ctx = updateOperation(ctx)
	defer func() { hold.failUpdatePublication(err) }()
	if ctx.Err() != nil || syncFile(f) != nil || !checkStore() || !checkJournalName(current.nameFile) ||
		syncUpdateJournalDirectory(c.path("journal")) != nil {
		return updateLog{}, errUpdatePartialState
	}
	settled, err := c.observeUpdateLog(ctx, f)
	if err != nil {
		return updateLog{}, err
	}
	if !matchesIdle(settled) || !intactPreparation() || !unobstructed() ||
		!checkStore() || !checkPreparationNames() || !obstructionsStillAbsent() ||
		!checkJournalName(settled.nameFile) || ctx.Err() != nil {
		return updateLog{}, errUpdatePartialState
	}
	if n, err := writeUpdateOpenBytes(f, line); err != nil || n != len(line) {
		return updateLog{}, errUpdatePartialState
	}
	_, _ = settled.prefix.Write(line)
	wantLength := settled.length + int64(len(line))
	written, err := f.Stat()
	if err != nil || written.Size() != wantLength || !checkStore() || !checkJournalName(written) ||
		syncFile(f) != nil || !checkStore() || !checkJournalName(written) ||
		syncUpdateJournalDirectory(c.path("journal")) != nil {
		return updateLog{}, errUpdatePartialState
	}
	after, err := c.observeUpdateLog(ctx, f)
	if err != nil {
		return updateLog{}, err
	}
	closed, opened := after.history[p.OperationID]
	if after.length != wantLength || !bytes.Equal(after.digest[:], settled.prefix.Sum(nil)) ||
		after.tornTail || after.tail != "" || after.padding != 0 || after.competing || after.cleanup != nil ||
		after.cleanupOnly || after.pending == nil || after.pending.Operation != "update" || after.pending.Step != "operation" ||
		after.updateID != p.OperationID || !opened || closed || len(after.lines) != 0 ||
		!unobstructed() || !checkStore() || !obstructionsStillAbsent() || !checkJournalName(after.nameFile) {
		return updateLog{}, errUpdatePartialState
	}
	return after, nil
}

func (c *Cell) changeUpdateLog(ctx context.Context, hold *UpdateHold, seen updateLog, closure updateLogClosure, progress updateLogAppend, store *updateStore) (_ updateLog, err error) {
	if hold == nil || hold.root != c.cfg.Root || store != nil && (store.cell != c || store.hold != hold) {
		return updateLog{}, errUpdatePartialState
	}
	var appendLine string
	if closure != (updateLogClosure{}) {
		entry, canonical := canonicalUpdateLogLine(closure.line)
		if progress != (updateLogAppend{}) || closure.hold != hold || closure.settled.operationID == "" ||
			!canonical || entry.Step != "operation" || entry.State != "done" {
			return updateLog{}, errUpdatePartialState
		}
		appendLine = closure.line
	} else if progress != (updateLogAppend{}) {
		event := progress.event
		if !updateTxnValidEvent(event.subject, event) || !validUpdateProgressLine(event, progress.line) {
			return updateLog{}, errUpdatePartialState
		}
		appendLine = progress.line
	}
	if _, busy := activeUpdateLogWriters.LoadOrStore(hold, struct{}{}); busy {
		return updateLog{}, errUpdatePartialState
	}
	defer activeUpdateLogWriters.Delete(hold)
	check := func() bool {
		if store != nil {
			return store.checkUpdateStore(ctx)
		}
		return hold.RevalidatePair(updateOperation(ctx), c.cfg.Root) == nil && ctx.Err() == nil
	}
	if !check() {
		return updateLog{}, errUpdatePartialState
	}
	f, err := openRegularWriter(ctx, c.path("journal", "operations.jsonl"), os.O_RDWR|os.O_APPEND, 0, errUpdatePartialState, errUpdatePartialState)
	if err != nil {
		return updateLog{}, err
	}
	defer func() { _ = f.Close() }()
	current, err := c.observeUpdateLog(ctx, f)
	if err != nil {
		return updateLog{}, err
	}
	if current.competing || !os.SameFile(seen.nameFile, current.readFile) || !os.SameFile(seen.directory, current.directory) ||
		seen.length != current.length || seen.digest != current.digest || seen.tail != current.tail {
		return updateLog{}, errUpdatePartialState
	}
	opened, statErr := f.Stat()
	named, nameErr := updateLockNamedFile(f.Name())
	if statErr != nil || !privateUpdateLockFile(opened) || nameErr != nil ||
		!sameUpdateLogFile(opened, named) || !sameUpdateLogFile(current.nameFile, named) || !c.sameUpdateLogDirectory(current.directory) {
		return updateLog{}, errUpdatePartialState
	}
	if closure != (updateLogClosure{}) && (current.updateID != closure.settled.operationID || !c.updateFenceAbsent()) {
		return updateLog{}, errUpdatePartialState
	}
	if appendLine != "" {
		if current.tornTail || current.pending == nil || current.pending.Operation != "update" {
			return updateLog{}, errUpdatePartialState
		}
		if progress != (updateLogAppend{}) {
			event, index := progress.event, len(current.lines)
			if event.subject.key.operation != current.updateID || event.link.revision != uint64(index+1) ||
				updateStateIndex(event.state) != index/2 || (event.kind == updateTxnStarted) != (index%2 == 0) {
				return updateLog{}, errUpdatePartialState
			}
		}
	}
	if (appendLine != "" || current.tornTail) && !check() || ctx.Err() != nil {
		return updateLog{}, errUpdatePartialState
	}
	ctx = updateOperation(ctx)
	defer func() { hold.failUpdatePublication(err) }()
	if appendLine != "" {
		if err := writeUpdateJournalBytes(f, []byte(appendLine)); err != nil {
			return updateLog{}, err
		}
		_, _ = current.prefix.Write([]byte(appendLine))
	} else if current.tornTail {
		if f.Truncate(current.durableBytes) != nil {
			return updateLog{}, errUpdatePartialState
		}
	}
	if !check() || syncFile(f) != nil || !check() || syncUpdateJournalDirectory(c.path("journal")) != nil {
		return updateLog{}, errUpdatePartialState
	}
	after, err := c.observeUpdateLog(ctx, f)
	if err != nil {
		return updateLog{}, err
	}
	if !os.SameFile(current.directory, after.directory) || after.competing || after.tornTail ||
		!bytes.Equal(after.digest[:], current.prefix.Sum(nil)) {
		return updateLog{}, errUpdatePartialState
	}
	if !check() {
		return updateLog{}, errUpdatePartialState
	}
	return after, nil
}
