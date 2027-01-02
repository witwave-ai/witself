//go:build linux

package localcell

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

const errUpdateProgress fixedCause = "update_progress_invalid"

type updateProgressLink struct {
	ID       string
	Revision uint64
}

type updateProgressRecord struct {
	Version                               int
	Line, Intent, Installation, Operation string
	Generation                            int
	Owner, Host, Boot, Process            string
	PID                                   int
	Directory, Configuration              string
	Fence                                 maintenanceFence
	Previous, Link                        updateProgressLink
	Step                                  updateState
	Kind                                  updateTxnEventKind
	Proof                                 string
}

func newUpdateProgressRecord(event updateTxnEvent, line string) updateProgressRecord {
	key, owner := event.subject.key, event.subject.owner
	return updateProgressRecord{
		Version: event.version, Line: line, Intent: event.subject.intent,
		Installation: key.installation, Operation: key.operation, Generation: key.generation,
		Owner: owner.identity, Host: owner.host, Boot: owner.boot, Process: owner.process, PID: owner.pid,
		Directory: owner.directory, Configuration: owner.configuration, Fence: owner.fence,
		Previous: updateProgressLink{event.previous.id, event.previous.revision},
		Link:     updateProgressLink{event.link.id, event.link.revision},
		Step:     event.state, Kind: event.kind, Proof: event.proof,
	}
}

func (r updateProgressRecord) event(subject updateTxnSubject) updateTxnEvent {
	return updateTxnEvent{
		version:  r.Version,
		subject:  subject,
		previous: updateTxnLink{id: r.Previous.ID, revision: r.Previous.Revision},
		link:     updateTxnLink{id: r.Link.ID, revision: r.Link.Revision},
		state:    r.Step, kind: r.Kind, proof: r.Proof,
	}
}

type updateProgressProof struct {
	Version     int
	Event, Kind string
	Subject     string
	Body        []byte
}

func updateProgressDigest(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }

func updateProgressProofSubject(event updateTxnEvent, number int) string {
	subject, previous := event.subject, event.previous
	return update.Digest(fmt.Appendf(nil, "update-progress-proof-v1 %q %q %d %q %d %q %d",
		subject.key.installation, subject.key.operation, subject.key.generation, subject.intent, number, previous.id, previous.revision))
}

func validUpdateProgressLine(event updateTxnEvent, line string) bool {
	entry, canonical := canonicalUpdateLogLine(line)
	return canonical && event.state.valid() && entry.Step == string(event.state) &&
		(event.kind == updateTxnStarted && entry.State == "started" || event.kind == updateTxnCompleted && entry.State == "done")
}

func updateProgressName(kind string, number int) string {
	return fmt.Sprintf("%s-%02d.json", kind, number)
}

func readUpdateProgressRecord[T updateProgressRecord | updateProgressProof | updateTerminalRecord | updateReserveRecord | update.StageClaim | update.StageTicket](ctx context.Context, path string, record *T) ([]byte, error) {
	raw, err := readUpdateStoreBytes(ctx, path)
	if err != nil {
		return nil, err
	}
	if json.Unmarshal(raw, record) != nil {
		return nil, errUpdateProgress
	}
	canonical, err := json.Marshal(record)
	if err != nil || !bytes.Equal(raw, canonical) {
		return nil, errUpdateProgress
	}
	return raw, nil
}

type updateProgressObservation struct {
	preparation *updatePreparation
	progress    updateTxnProgress
	evidence    *[updateTxnEventLimit]updateProgressEvidence
	suffix      updateLogSuffix
	proposed    updateTxnEvent
	replay      updateProgressReplay
	acked       bool
	cache       string
	completed   updateState
}

type updateProgressEvidence struct {
	update.ProgressEvidence
	acknowledgment *updateFenceAcknowledgment
}

// A proof without its event records only the bytes and identity available for replay.
type updateProgressReplay struct {
	number       int
	event, proof string
}

func validateUpdateAcknowledgment(event updateTxnEvent, ack updateFenceAcknowledgment, stopEpoch uint64) bool {
	return ack.InstallationID == event.subject.key.installation && ack.Fence == event.subject.owner.fence &&
		ack.Previous == (updateProgressLink{event.previous.id, event.previous.revision}) &&
		ack.JournalRevision == stopEpoch && update.PreparationWitness(ack.Evaluator).Valid()
}

func validateUpdateProgressProof(proof updateProgressProof, event updateTxnEvent, number int, stopEpoch uint64) (updateProgressEvidence, bool) {
	if proof.Version != updateTxnVersion || !updateTxnIDs(proof.Event, proof.Kind) || proof.Subject != updateProgressProofSubject(event, number) {
		return updateProgressEvidence{}, false
	}
	evidence, ok := update.DecodeProgressEvidence(number, proof.Kind, proof.Body)
	result := updateProgressEvidence{ProgressEvidence: evidence}
	if !ok || !evidence.Acknowledgment {
		return result, ok
	}
	var ack updateFenceAcknowledgment
	if json.Unmarshal(proof.Body, &ack) != nil || !validateUpdateAcknowledgment(event, ack, stopEpoch) {
		return updateProgressEvidence{}, false
	}
	body, err := json.Marshal(ack)
	if err != nil || !bytes.Equal(body, proof.Body) {
		return updateProgressEvidence{}, false
	}
	result.acknowledgment = &ack
	return result, true
}

func (c *Cell) updateProgressFenceAllows(ctx context.Context, number uint64, fence maintenanceFence) bool {
	if number == 1 {
		return c.updateFenceAbsent()
	}
	raw, err := readUpdateStoreBytes(ctx, c.path("journal", "maintenance.json"))
	return err == nil && bytes.Equal(raw, updateMaintenanceBytes(fence))
}

// The scan sees only complete lines. An admitted torn proposal is returned
// separately so a holder can settle the prefix before relying on it.
func (c *Cell) observeUpdateProgress(ctx context.Context, log updateLog, subject updateTxnSubject) (updateProgressObservation, error) {
	return c.observeUpdateProgressPrefix(ctx, log, subject, false)
}

func (c *Cell) observeUpdateProgressPrefix(ctx context.Context, log updateLog, subject updateTxnSubject, completeOnly bool) (updateProgressObservation, error) {
	var seen updateProgressObservation
	if !updateTxnSameSubject(subject, subject) || log.competing || log.pending == nil ||
		log.pending.Operation != "update" || log.updateID != subject.key.operation || len(log.lines) > updateTxnEventLimit {
		return seen, errUpdateProgress
	}
	parent := c.path("journal", "updates")
	dir := filepath.Join(parent, subject.key.operation)
	if privateDir(c.path("journal"), false) != nil || privateDir(parent, false) != nil || privateDir(dir, false) != nil {
		return seen, errUpdateProgress
	}
	prep, matches := c.matchesUpdatePreparation(ctx, dir, subject)
	if !matches {
		return seen, errUpdateProgress
	}
	names, err := os.ReadDir(dir)
	if err != nil {
		return seen, errUpdateProgress
	}
	next := min(len(log.lines)+1, updateTxnEventLimit)
	allowed := make(map[string]bool, 2*next)
	for number := 1; number <= next; number++ {
		allowed[updateProgressName("event", number)] = true
		allowed[updateProgressName("proof", number)] = true
	}
	for _, name := range names {
		if leaf := name.Name(); !allowed[leaf] && (strings.HasPrefix(leaf, "event-") || strings.HasPrefix(leaf, "proof-")) {
			return seen, errUpdateProgress
		}
	}
	if !completeOnly && len(log.lines) == 0 {
		raw, err := readUpdateStoreBytes(ctx, c.path("journal", "maintenance.json"))
		if !errors.Is(err, os.ErrNotExist) {
			if err != nil || log.tornTail || !bytes.Equal(raw, updateMaintenanceBytes(prep.Fence)) {
				return seen, errUpdateProgress
			}
			// After replay, only complete lines contribute progress.
			completeOnly = true
		}
	}

	seen.progress.tail, seen.progress.head.id = updateTxnTailObserved, subject.intent
	for i := range next {
		if completeOnly && i == len(log.lines) {
			break
		}
		var record updateProgressRecord
		_, err := readUpdateProgressRecord(ctx, filepath.Join(dir, updateProgressName("event", i+1)), &record)
		var proof updateProgressProof
		raw, proofErr := readUpdateProgressRecord(ctx, filepath.Join(dir, updateProgressName("proof", i+1)), &proof)
		proofScope := updateTxnEvent{subject: subject, previous: seen.progress.head}
		if i == len(log.lines) && (!errors.Is(err, os.ErrNotExist) || !errors.Is(proofErr, os.ErrNotExist)) &&
			!c.updateProgressFenceAllows(ctx, uint64(i+1), prep.Fence) {
			return updateProgressObservation{}, errUpdateProgress
		}
		if i == len(log.lines) && errors.Is(err, os.ErrNotExist) {
			if errors.Is(proofErr, os.ErrNotExist) {
				break
			}
			if _, ok := validateUpdateProgressProof(proof, proofScope, i+1, prep.StopEpoch); proofErr != nil || !ok {
				return updateProgressObservation{}, errUpdateProgress
			}
			seen.replay = updateProgressReplay{number: i + 1, event: proof.Event, proof: string(raw)}
			break
		}
		event := record.event(subject)
		evidence, proofOK := validateUpdateProgressProof(proof, proofScope, i+1, prep.StopEpoch)
		if err != nil || newUpdateProgressRecord(event, record.Line) != record ||
			proofErr != nil || !proofOK ||
			proof.Event != event.link.id || updateProgressDigest(raw) != event.proof ||
			event.link.revision != uint64(i+1) || !validUpdateProgressLine(event, record.Line) {
			return updateProgressObservation{}, errUpdateProgress
		}

		prefix := seen.progress
		seen.progress.entries[i], seen.progress.head = event, event.link
		if i < len(log.lines) {
			if record.Line != log.lines[i] {
				return updateProgressObservation{}, errUpdateProgress
			}
			if seen.evidence == nil {
				seen.evidence = new([updateTxnEventLimit]updateProgressEvidence)
			}
			seen.evidence[i] = evidence
			seen.acked = seen.acked || evidence.Acknowledgment
			continue
		}
		if _, ok := updateTxnScanPrefix(subject, seen.progress); !ok {
			return updateProgressObservation{}, errUpdateProgress
		}
		seen.progress, seen.proposed = prefix, event
		seen.suffix = updateLogSuffix{operationID: subject.key.operation, line: record.Line}
	}
	scanned, ok := updateTxnScanPrefix(subject, seen.progress)
	if !ok ||
		log.tornTail && (seen.suffix.line == "" || !strings.HasPrefix(seen.suffix.line, log.tail)) {
		return updateProgressObservation{}, errUpdateProgress
	}
	cache, err := c.checkUpdateDerived(ctx, subject.key, scanned.completed, seen.acked)
	if err != nil {
		return updateProgressObservation{}, err
	}
	seen.cache = string(cache)
	seen.completed = scanned.completed
	seen.preparation = &prep
	return seen, nil
}

// Only the held flush and subsequent observation establish a settled prefix.
// Return the log read after the flush so a caller can check that prefix again.
func (c *Cell) settleUpdateProgress(ctx context.Context, hold *UpdateHold, log updateLog, subject updateTxnSubject, store *updateStore) (updateProgressObservation, updateLog, error) {
	if store == nil || store.cell != c || hold == nil || store.hold != hold ||
		hold.PublicationUnproved() || !store.checkUpdateStore(ctx) {
		return updateProgressObservation{}, updateLog{}, errUpdatePartialState
	}
	if log.pending == nil && log.updateComplete && subject == (updateTxnSubject{}) {
		settled, err := c.settleUpdateLog(ctx, hold, log, updateLogSuffix{}, store)
		return updateProgressObservation{}, settled, err
	}
	if !validUpdateOperationID(subject.key.operation) {
		return updateProgressObservation{}, updateLog{}, errUpdateProgress
	}
	var suffix updateLogSuffix
	closed := log.updateComplete && log.pending == nil
	path := c.path("journal", "updates", subject.key.operation, "terminal.json")
	_, terminalErr := os.Lstat(path)
	terminal := !errors.Is(terminalErr, os.ErrNotExist)
	if log.tornTail || closed || terminal {
		prefix := log
		if terminal || closed {
			prefix.tornTail = false
		}
		if closed {
			prefix.pending = &Interruption{Operation: "update"}
		}
		observed, err := c.observeUpdateProgressPrefix(ctx, prefix, subject, terminal || closed)
		if err != nil {
			return updateProgressObservation{}, updateLog{}, err
		}
		suffix = observed.suffix
		if terminal || closed {
			record, _, err := readUpdateTerminal(ctx, path, *observed.preparation, observed.progress.head, "")
			closing := record.logSuffix()
			if err != nil || (closed || log.tornTail) && !c.updateFenceAbsent() ||
				closed && (log.closureID != closing.operationID || log.closureLine != closing.line) {
				return updateProgressObservation{}, updateLog{}, errUpdateProgress
			}
			suffix = closing
		} else if suffix.line == "" {
			return updateProgressObservation{}, updateLog{}, errUpdateProgress
		}
	}
	if err := ctx.Err(); err != nil {
		return updateProgressObservation{}, updateLog{}, err
	}
	ctx = updateOperation(ctx)
	log, err := c.settleUpdateLog(ctx, hold, log, suffix, store)
	if err != nil {
		return updateProgressObservation{}, updateLog{}, err
	}
	prefix := log
	if closed {
		prefix.pending = &Interruption{Operation: "update"}
	}
	seen, err := c.observeUpdateProgressPrefix(ctx, prefix, subject, terminal)
	if !store.checkUpdateStore(ctx) {
		return updateProgressObservation{}, updateLog{}, errUpdatePartialState
	}
	if err != nil {
		return updateProgressObservation{}, updateLog{}, err
	}
	seen.progress.tail = updateTxnCleanTail
	return seen, log, nil
}

// The caller supplies the subject authenticated by preparation and serializes
// use of its operation pair. Event six requires the held acknowledgment.
func (s updateStore) appendUpdateProgress(ctx context.Context, event updateTxnEvent, line, kind string, body []byte, ack updateFenceAcknowledgment) (err error) {
	if event.link.revision != 17 && event.link.revision != 18 && s.heldByStartingHost() {
		return errUpdateStartingHost
	}
	if event.link.revision == 0 || event.link.revision > updateTxnEventLimit || event.link.revision >= 6 && s.cold == nil {
		return errUpdateProgress
	}
	if !s.checkUpdateStore(ctx) {
		return errUpdateStoreScope
	}
	subject := event.subject
	if subject.key.installation != s.scope.InstallationID || subject.owner.fence.Since.Location() != time.UTC ||
		!validUpdateProgressLine(event, line) || event.link.revision != 6 && len(body) > updateStoreMaxBytes {
		return errUpdateProgress
	}
	log, err := s.cell.readUpdateLog(ctx)
	if err != nil {
		return errUpdateProgress
	}
	seen, err := s.cell.observeUpdateProgress(ctx, log, subject)
	if err != nil {
		return err
	}
	revision, head := event.link.revision, seen.progress.head.revision
	dir := s.cell.path("journal", "updates", subject.key.operation)
	// A terminal, abort or disposal record ends the journal, even a damaged one.
	for _, name := range [...]string{"terminal.json", updateAbortName, updateDisposalName, updateDisposedName} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			return errUpdateProgress
		}
	}
	if !s.cell.updateProgressFenceAllows(ctx, revision, seen.preparation.Fence) {
		return errUpdateProgress
	}
	if revision == 6 {
		if ack.source != s.cold || !validateUpdateAcknowledgment(event, ack, seen.preparation.StopEpoch) {
			return errUpdateProgress
		}
		kind = update.ProgressEvidenceKind(int(revision))
		body, err = json.Marshal(ack)
		if err != nil {
			return errUpdateProgress
		}
	}
	envelope := updateProgressProof{Version: updateTxnVersion, Event: event.link.id, Kind: kind,
		Subject: updateProgressProofSubject(event, int(revision)), Body: body}
	if _, ok := validateUpdateProgressProof(envelope, event, int(revision), seen.preparation.StopEpoch); !ok {
		return errUpdateProgress
	}
	proof, err := json.Marshal(envelope)
	if err != nil || len(proof) > updateStoreMaxBytes {
		return errUpdateProgress
	}
	digest := updateProgressDigest(proof)
	if event.proof != "" && event.proof != digest {
		return errUpdateProgress
	}
	event.proof = digest
	record, err := json.Marshal(newUpdateProgressRecord(event, line))
	if err != nil {
		return errUpdateProgress
	}
	switch {
	case revision == head && head > 0 && seen.proposed == (updateTxnEvent{}):
		if seen.progress.entries[head-1] != event || log.lines[head-1] != line {
			return errUpdateProgress
		}
	case revision == head+1 && revision <= updateTxnEventLimit:
		// A successor can reestablish exclusion but cannot replay the original acknowledgment.
		if revision == 6 && (seen.proposed != (updateTxnEvent{}) || seen.replay.number != 0) {
			return errUpdateProgress
		}
		if seen.replay.number != 0 && (seen.replay.event != event.link.id || seen.replay.proof != string(proof)) {
			return errUpdateProgress
		}
		if seen.proposed != (updateTxnEvent{}) && (seen.proposed != event || seen.suffix.line != line) {
			return errUpdateProgress
		}
		seen.progress.entries[head], seen.progress.head = event, event.link
		if _, ok := updateTxnScanPrefix(subject, seen.progress); !ok {
			return errUpdateProgress
		}
	default:
		return errUpdateProgress
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	ctx = updateOperation(ctx)
	// An inconclusive publication can be settled only by an independent hold.
	defer func() { s.hold.failUpdatePublication(err) }()
	log, err = s.cell.settleUpdateLog(ctx, s.hold, log, seen.suffix, &s)
	if err != nil {
		return errUpdatePartialState
	}
	if err := s.ensureUpdateStoreRecord(ctx, filepath.Join(dir, updateProgressName("proof", int(revision))), proof); err != nil {
		return err
	}
	if err := s.ensureUpdateStoreRecord(ctx, filepath.Join(dir, updateProgressName("event", int(revision))), record); err != nil {
		return err
	}
	if revision > head {
		log, err = s.cell.changeUpdateLog(ctx, s.hold, log, updateLogClosure{}, updateLogAppend{event, line}, &s)
		if err != nil {
			return errUpdatePartialState
		}
	}
	final, err := s.cell.observeUpdateProgress(ctx, log, subject)
	if err != nil || final.progress.head != event.link || final.progress.entries[revision-1] != event {
		return errUpdateProgress
	}
	if !s.checkUpdateStore(ctx) {
		return errUpdateStoreScope
	}
	return nil
}

func (c *Cell) checkUpdateDerived(ctx context.Context, key updateTxnKey, completed updateState, acked bool) ([]byte, error) {
	raw, err := readUpdateStoreBytes(ctx, c.updateRecordPath(key.operation))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errUpdateProgress
	}
	record, err := decodeDerivedUpdateRecord(raw, key.operation)
	intent, intentErr := c.readUpdateDerivedIntent(ctx, key)
	if err != nil || intentErr != nil || !sameUpdateMetadata(record, intent) ||
		(record.AckedGeneration != 0) != (acked && updateStateIndex(record.State) >= updateStateIndex(updateAcknowledged)) ||
		record.State != updatePrepared && updateStateIndex(record.State) > updateStateIndex(completed) {
		return nil, errUpdateProgress
	}
	return raw, nil
}

func (c *Cell) readUpdateDerivedIntent(ctx context.Context, key updateTxnKey) (*updateRecord, error) {
	raw, err := readUpdateStoreBytes(ctx, c.updateIntentPath(key.operation))
	if err != nil {
		return nil, err
	}
	intent, err := decodeDerivedUpdateRecord(raw, key.operation)
	if err != nil || intent.InstallationID != key.installation || intent.MaintenanceGeneration != key.generation ||
		intent.State != updatePrepared || intent.AckedGeneration != 0 {
		return nil, errUpdateProgress
	}
	return intent, nil
}

func (s updateStore) writeUpdateDerived(ctx context.Context, subject updateTxnSubject) error {
	if s.heldByStartingHost() {
		return errUpdateStartingHost
	}
	key := subject.key
	if !s.checkUpdateStore(ctx) || key.installation != s.scope.InstallationID {
		return errUpdateStoreScope
	}
	log, err := s.cell.readUpdateLog(ctx)
	if err != nil || log.pending == nil || log.pending.Operation != "update" || log.updateID != key.operation {
		return errUpdateProgress
	}
	if log.tornTail {
		return errUpdatePartialState
	}
	seen, _, err := s.cell.settleUpdateProgress(ctx, s.hold, log, subject, &s)
	if err != nil || seen.completed == "" {
		return err
	}
	intent, err := s.cell.readUpdateDerivedIntent(ctx, key)
	if err != nil {
		return err
	}
	intent.State = seen.completed
	if seen.acked {
		intent.AckedGeneration = key.generation
	}
	next, err := json.Marshal(intent)
	if err != nil {
		return errUpdateProgress
	}
	if seen.cache == string(next) {
		return nil
	}
	err = s.writeUpdateStoreRecord(ctx, s.cell.updateRecordPath(key.operation), append([]byte(nil), seen.cache...), next)
	s.hold.failUpdatePublication(err)
	return err
}
