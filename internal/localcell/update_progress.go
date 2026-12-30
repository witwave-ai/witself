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
const updateAcknowledgmentProofKind = "host-absence"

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

func (r updateProgressRecord) event() updateTxnEvent {
	return updateTxnEvent{
		version: r.Version,
		subject: updateTxnSubject{
			intent: r.Intent, key: updateTxnKey{installation: r.Installation, operation: r.Operation, generation: r.Generation},
			owner: updateTxnOwner{identity: r.Owner, host: r.Host, boot: r.Boot, process: r.Process,
				pid: r.PID, directory: r.Directory, configuration: r.Configuration, fence: r.Fence},
		},
		previous: updateTxnLink{id: r.Previous.ID, revision: r.Previous.Revision},
		link:     updateTxnLink{id: r.Link.ID, revision: r.Link.Revision},
		state:    r.Step, kind: r.Kind, proof: r.Proof,
	}
}

type updateProgressProof struct {
	Version     int
	Event, Kind string
	Body        []byte
}

func updateProgressDigest(raw []byte) string { return fmt.Sprintf("%x", sha256.Sum256(raw)) }

func validUpdateProgressLine(event updateTxnEvent, line string) bool {
	if line == "" || len(line) > 64*1024 || strings.IndexByte(line, '\n') != len(line)-1 {
		return false
	}
	entry, _, wire := decodeJournalUpdate([]byte(line))
	return wire && entry.Operation == "update" && !entry.At.IsZero() && entry.At.Location() == time.UTC &&
		entry.Step == string(event.state) &&
		(event.kind == updateTxnStarted && entry.State == "started" || event.kind == updateTxnCompleted && entry.State == "done")
}

func updateProgressName(kind string, number int) string {
	return fmt.Sprintf("%s-%02d.json", kind, number)
}

func readUpdateProgressRecord[T updateProgressRecord | updateProgressProof | updateTerminalRecord | updateReserveRecord](ctx context.Context, path string, record *T) ([]byte, error) {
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
	progress  updateTxnProgress
	suffix    updateLogSuffix
	proposed  updateTxnEvent
	acked     bool
	cache     string
	completed updateState
}

func validateUpdateAcknowledgment(event updateTxnEvent, ack updateFenceAcknowledgment) bool {
	return ack.InstallationID == event.subject.key.installation && ack.Fence == event.subject.owner.fence &&
		ack.Previous == (updateProgressLink{event.previous.id, event.previous.revision}) &&
		ack.JournalRevision != 0 && update.PreparationWitness(ack.Evaluator).Valid()
}

// The scan sees only complete lines. An admitted torn proposal is returned
// separately so a holder can settle the prefix before relying on it.
func (c *Cell) observeUpdateProgress(ctx context.Context, log updateLog, subject updateTxnSubject) (updateProgressObservation, error) {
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

	seen.progress.tail, seen.progress.head.id = updateTxnCleanTail, subject.intent
	for i := range next {
		var record updateProgressRecord
		_, err := readUpdateProgressRecord(ctx, filepath.Join(dir, updateProgressName("event", i+1)), &record)
		if i == len(log.lines) && errors.Is(err, os.ErrNotExist) {
			break
		}
		event := record.event()
		var proof updateProgressProof
		raw, proofErr := readUpdateProgressRecord(ctx, filepath.Join(dir, updateProgressName("proof", i+1)), &proof)
		if err != nil || proofErr != nil || proof.Version != updateTxnVersion || proof.Event != event.link.id ||
			!validUpdateOperationID(proof.Kind) || updateProgressDigest(raw) != event.proof ||
			event.link.revision != uint64(i+1) || !validUpdateProgressLine(event, record.Line) {
			return updateProgressObservation{}, errUpdateProgress
		}
		if i == 5 {
			var ack updateFenceAcknowledgment
			if proof.Kind != updateAcknowledgmentProofKind || json.Unmarshal(proof.Body, &ack) != nil ||
				!validateUpdateAcknowledgment(event, ack) {
				return updateProgressObservation{}, errUpdateProgress
			}
			body, err := json.Marshal(ack)
			if err != nil || !bytes.Equal(body, proof.Body) {
				return updateProgressObservation{}, errUpdateProgress
			}
		}

		prefix := seen.progress
		seen.progress.entries[i], seen.progress.head = event, event.link
		if i < len(log.lines) {
			if record.Line != log.lines[i] {
				return updateProgressObservation{}, errUpdateProgress
			}
			seen.acked = seen.acked || i == 5
			continue
		}
		if _, ok := updateTxnScan(subject, seen.progress); !ok {
			return updateProgressObservation{}, errUpdateProgress
		}
		seen.progress, seen.proposed = prefix, event
		seen.suffix = updateLogSuffix{operationID: subject.key.operation, line: record.Line}
	}
	scanned, ok := updateTxnScan(subject, seen.progress)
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
	return seen, nil
}

// The caller supplies the subject authenticated by preparation and serializes
// use of its operation pair. Event six requires the held acknowledgment.
func (s updateStore) appendUpdateProgress(ctx context.Context, event updateTxnEvent, line, kind string, body []byte, ack updateFenceAcknowledgment) (err error) {
	if s.hold == nil || s.hold.RevalidatePair(ctx, s.cell.cfg.Root) != nil || !s.checkUpdateStore(ctx) {
		return errUpdateStoreScope
	}
	subject := event.subject
	if subject.key.installation != s.scope.InstallationID || subject.owner.fence.Since.Location() != time.UTC ||
		!validUpdateProgressLine(event, line) || event.link.revision != 6 && (!validUpdateOperationID(kind) || len(body) > updateStoreMaxBytes) {
		return errUpdateProgress
	}
	if event.link.revision == 6 {
		if ack.source == nil || ack.source.hold != s.hold || ack.source.checkUpdateColdHolds(ctx) != nil || !validateUpdateAcknowledgment(event, ack) {
			return errUpdateProgress
		}
		kind = updateAcknowledgmentProofKind
		body, err = json.Marshal(ack)
		if err != nil {
			return errUpdateProgress
		}
	}
	proof, err := json.Marshal(updateProgressProof{Version: updateTxnVersion, Event: event.link.id, Kind: kind, Body: body})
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
	log, err := s.cell.readUpdateLog(ctx)
	if err != nil {
		return errUpdateProgress
	}
	seen, err := s.cell.observeUpdateProgress(ctx, log, subject)
	if err != nil {
		return err
	}
	revision, head := event.link.revision, seen.progress.head.revision
	switch {
	case revision == head && head > 0 && seen.proposed == (updateTxnEvent{}):
		if seen.progress.entries[head-1] != event || log.lines[head-1] != line {
			return errUpdateProgress
		}
	case revision == head+1 && revision <= updateTxnEventLimit:
		if seen.proposed != (updateTxnEvent{}) && (seen.proposed != event || seen.suffix.line != line) {
			return errUpdateProgress
		}
		seen.progress.entries[head], seen.progress.head = event, event.link
		if _, ok := updateTxnScan(subject, seen.progress); !ok {
			return errUpdateProgress
		}
	default:
		return errUpdateProgress
	}

	// An inconclusive publication can be settled only by an independent hold.
	defer func() { s.hold.failUpdatePublication(err) }()
	log, err = s.cell.settleUpdateLog(ctx, s.hold, log, seen.suffix)
	if err != nil {
		return errUpdatePartialState
	}
	dir := s.cell.path("journal", "updates", subject.key.operation)
	if err := s.ensureUpdateStoreRecord(ctx, filepath.Join(dir, updateProgressName("proof", int(revision))), proof); err != nil {
		return err
	}
	if err := s.ensureUpdateStoreRecord(ctx, filepath.Join(dir, updateProgressName("event", int(revision))), record); err != nil {
		return err
	}
	if revision > head {
		if revision == 6 && ack.source.checkUpdateColdHolds(ctx) != nil {
			return errUpdateProgress
		}
		log, err = s.cell.changeUpdateLog(ctx, s.hold, log, "", line)
		if err != nil {
			return errUpdatePartialState
		}
	}
	final, err := s.cell.observeUpdateProgress(ctx, log, subject)
	if err != nil || final.progress.head != event.link || final.progress.entries[revision-1] != event {
		return errUpdateProgress
	}
	if s.hold.RevalidatePair(ctx, s.cell.cfg.Root) != nil {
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
	key := subject.key
	if !s.checkUpdateStore(ctx) || key.installation != s.scope.InstallationID {
		return errUpdateStoreScope
	}
	log, err := s.cell.readUpdateLog(ctx)
	if err != nil || log.pending == nil || log.pending.Operation != "update" || log.updateID != key.operation {
		return errUpdateProgress
	}
	log, err = s.cell.settleUpdateLog(ctx, s.hold, log, updateLogSuffix{})
	if err != nil {
		return err
	}
	seen, err := s.cell.observeUpdateProgress(ctx, log, subject)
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
