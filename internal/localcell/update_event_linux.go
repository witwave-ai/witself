//go:build linux

package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"time"

	"github.com/witwave-ai/witself/internal/id"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

const errUpdateEventNeedsFence fixedCause = "update_event_needs_fence"

// Issued only after the manifest and reference have both been settled and reread.
type updateLandingPublicationReceipt struct {
	hold   *UpdateHold
	proof  *updateLandingProof
	ticket string // Digest of the exact durable move ticket.
}

// The caller serializes use of the operation pair.
func (s updateStore) continueUpdateProgress(ctx context.Context, key updateTxnKey, number uint64, preparedHold *UpdateHold, reader updateEvidenceReader, landing *updateLandingPublicationReceipt) error {
	if number != 17 && number != 18 {
		return errUpdateProgress
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx = updateOperation(ctx)
	if !s.updateEventHeld(ctx) {
		return errUpdateStoreScope
	}
	return s.withUpdateOperation(ctx, key, func(parent *os.File, prep updatePreparation) error {
		dir := s.cell.path("journal", "updates", key.operation)
		plan, log, err := s.readUpdateEventStart(ctx, parent, dir, prep, number)
		if err != nil {
			return err
		}
		subject := updateTxnSubject{plan.IntentID, key, prep.updateTxnOwner()}
		seen, log, err := s.cell.settleUpdateProgress(ctx, s.hold, log, subject, &s)
		if err != nil {
			return err
		}
		scan, ok := updateTxnScan(subject, seen.progress)
		if !ok || !reflect.DeepEqual(seen.preparation, &prep) || !s.updateEventHeld(ctx) {
			return errUpdateProgress
		}
		if scan.head.revision >= number {
			return nil
		}
		if scan.head.revision != number-1 {
			return errUpdateProgress
		}
		intent, selection, err := s.readUpdateEventSelection(ctx, preparedHold, reader, dir, prep, plan, subject, seen, log, scan)
		if err != nil {
			return err
		}
		projection := selection.journal
		var kind string
		var body []byte
		if number == 17 {
			kind, body, err = update.CommitProgress(projection.revision, projection.rows.target.binding, selection.receipt)
		} else {
			commit := seen.evidence[16].Commit
			if commit == nil || commit.JournalRevision != projection.revision || commit.Binding != projection.rows.target.binding || commit.Receipt != selection.receipt {
				return errUpdateProgress
			}
			kind, body, err = s.readUpdateEventLanding(ctx, dir, prep, plan, landing, updateLandingBinding{
				binding: updateTxnSwitchBinding(intent, scan), target: projection.rows.target.binding,
			})
		}
		if err != nil {
			return err
		}
		revision, confirmed := reader.revision(ctx)
		if !confirmed || revision != projection.revision {
			return errUpdateProgress
		}
		currentPlan, currentLog, err := s.readUpdateEventStart(ctx, parent, dir, prep, number)
		if err != nil || !reflect.DeepEqual(currentPlan, plan) || !s.cell.sameUpdateEvidenceLog(log, currentLog) {
			return errUpdateProgress
		}
		current, err := s.cell.observeUpdateProgress(ctx, currentLog, subject)
		// A passive reread has the same facts without the held settlement marker.
		seen.progress.tail = updateTxnTailObserved
		if err != nil || !reflect.DeepEqual(current, seen) || !s.updateEventHeld(ctx) || !s.cell.updateProgressFenceAllows(ctx, number, prep.Fence) {
			return errUpdateProgress
		}
		event, line, err := updateEventLine(subject, seen, number)
		if err != nil {
			return err
		}
		return s.appendUpdateProgress(ctx, event, line, kind, body, updateFenceAcknowledgment{})
	})
}

func (s updateStore) updateEventHeld(ctx context.Context) bool {
	return s.cold != nil && s.hold != nil && s.cold.cell == s.cell && s.cold.hold == s.hold &&
		s.cold.installationID == s.scope.InstallationID && !s.hold.PublicationUnproved() && s.checkUpdateStore(ctx)
}

func (s updateStore) readUpdateEventStart(ctx context.Context, parent *os.File, dir string, prep updatePreparation, number uint64) (updatePlan, updateLog, error) {
	stored, plan, prepErr := s.readUpdatePreparationSet(ctx, dir)
	log, logErr := s.cell.readUpdateLog(ctx)
	if prepErr != nil || !reflect.DeepEqual(stored, prep) || !sameUpdatePGDir(parent, dir) || logErr != nil ||
		log.competing || log.tornOpener || log.updateComplete || log.pending == nil || log.pending.Operation != "update" || log.updateID != prep.OperationID {
		return updatePlan{}, updateLog{}, errUpdateProgress
	}
	for _, name := range [...]string{"terminal.json", updateAbortName, updateDisposalName, updateDisposedName} {
		if _, err := os.Lstat(dir + "/" + name); !errors.Is(err, os.ErrNotExist) {
			return updatePlan{}, updateLog{}, errUpdateProgress
		}
	}
	if !s.cell.updateProgressFenceAllows(ctx, number, prep.Fence) {
		if s.cell.updateFenceAbsent() {
			return updatePlan{}, updateLog{}, errUpdateEventNeedsFence
		}
		return updatePlan{}, updateLog{}, errUpdateProgress
	}
	if !s.updateEventHeld(ctx) {
		return updatePlan{}, updateLog{}, errUpdateStoreScope
	}
	return plan, log, nil
}

func (s updateStore) readUpdateEventSelection(ctx context.Context, preparedHold *UpdateHold, reader updateEvidenceReader, dir string, prep updatePreparation, plan updatePlan, subject updateTxnSubject, seen updateProgressObservation, log updateLog, scan updateTxnScanResult) (updateTxnIntent, updateTxnSelection, error) {
	journal, err := readUpdateStoreBytes(ctx, dir+"/"+updateOldJournalName)
	evaluator, evalErr := currentUpdateEvaluator()
	if err != nil || evalErr != nil || update.Digest(journal) != plan.JournalDigest {
		return updateTxnIntent{}, updateTxnSelection{}, errUpdateProgress
	}
	owner := subject.owner
	owner.boot, owner.process, owner.pid = evaluator.BootID, evaluator.StartIdentity, evaluator.PID
	model := plan.updateTxnPreparation(prep, owner)
	evidence := s.cell.joinUpdateEvidence(ctx, s, preparedHold, log, updatePreparationInput{prep, plan, journal}, model, subject, seen, reader)
	selection := evidence.input.selection
	if evidence.reason != updateEvidenceComplete || updateTxnSelect(model.expected, scan, selection, evidence.observer) != updateTxnCommitSelected {
		return updateTxnIntent{}, updateTxnSelection{}, errUpdateProgress
	}
	return model.expected, selection, nil
}

func (s updateStore) readUpdateEventLanding(ctx context.Context, dir string, prep updatePreparation, plan updatePlan, receipt *updateLandingPublicationReceipt, landing updateLandingBinding) (string, []byte, error) {
	if receipt == nil || receipt.hold != s.hold || receipt.proof == nil || receipt.proof.hold != s.hold {
		return "", nil, errUpdateProgress
	}
	raw, err := readUpdateStoreBytes(ctx, dir+"/"+updateMoveTicketName)
	ticket, ticketErr := update.ReadMoveTicket(raw)
	digest := updateProgressDigest(raw)
	if err != nil || ticketErr != nil || ticket != receipt.proof.ticket || digest != receipt.ticket {
		return "", nil, errUpdateProgress
	}
	original, err := readUpdateStoreBytes(ctx, dir+"/"+updateCopyDirectory+"/manifest.json")
	if err != nil {
		return "", nil, errUpdateProgress
	}
	if err := s.withUpdateLandingNames(ctx, ticket, receipt.proof, original, true, updateLandHooks{}, func(l updateLanding, _ []byte, manifest bool) error {
		if !manifest {
			return errUpdateProgress
		}
		names, err := s.readUpdateLandingNames(ctx, ticket, original, plan.updateReferenceSource(), prep, landing)
		if err != nil || names != updateNamesComplete || !l.recheckUpdateLandParents() {
			return errUpdateProgress
		}
		return l.check(ctx)
	}); err != nil {
		return "", nil, err
	}
	return update.LandedProgress(digest)
}

func updateEventLine(subject updateTxnSubject, seen updateProgressObservation, number uint64) (updateTxnEvent, string, error) {
	if seen.proposed != (updateTxnEvent{}) {
		return seen.proposed, seen.suffix.line, nil
	}
	identity := seen.replay.event
	if seen.replay.number != 0 {
		if uint64(seen.replay.number) != number {
			return updateTxnEvent{}, "", errUpdateProgress
		}
	} else {
		var err error
		identity, err = id.New("event")
		if err != nil {
			return updateTxnEvent{}, "", errUpdateProgress
		}
	}
	return newUpdateEventLine(subject, seen.progress.head, identity, updateCommitted, number)
}

func newUpdateEventLine(subject updateTxnSubject, previous updateTxnLink, identity string, step updateState, number uint64) (updateTxnEvent, string, error) {
	kind, state := updateTxnStarted, "started"
	if number%2 == 0 {
		kind, state = updateTxnCompleted, "done"
	}
	event := updateTxnEvent{version: updateTxnVersion, subject: subject, previous: previous,
		link: updateTxnLink{id: identity, revision: number}, state: step, kind: kind}
	data, err := json.Marshal(updateJournalEntry{Operation: "update", Step: string(step), State: state, At: time.Now().UTC()})
	if err != nil {
		return updateTxnEvent{}, "", errUpdateProgress
	}
	return event, string(data) + "\n", nil
}
