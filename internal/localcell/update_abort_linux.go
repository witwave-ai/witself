package localcell

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
)

func updateAbortFor(plan updatePlan, prep updatePreparation, progress updateTxnScanResult, selection updateTxnSelection) (updateAbortDecision, bool) {
	intent := plan.updatePlanIntent(prep)
	if updateTxnSelect(intent, progress, selection, updateEvidenceObserver(intent.handoff, selection)) != updateTxnSourceSelected {
		return updateAbortDecision{}, false
	}
	reason := updateAbortFailedStep
	if selection.journal.rows.target.state == updateTxnRowFaulted {
		reason = updateAbortDiscardConsent
	}
	return updateAbortDecision{
		Operation: prep.OperationID, Generation: prep.Fence.Generation,
		Events: progress.head.revision, Selected: plan.updateReferenceSource().generation,
		Revision: selection.journal.revision, Reason: reason,
	}, true
}

type updateAbortFacts struct {
	plan        updatePlan
	subject     updateTxnSubject
	observation updateProgressObservation
	progress    updateTxnScanResult
	selection   updateTxnSelection
	decision    updateAbortDecision
}

// settleUpdateAbortFacts settles the progress before reading the selection.
// Before the first read, the caller must make the handoff image durable with
// UpdateSession.SettleHandoff or UpdateObservation.SettleHandoff. Each read only
// observes the durable handoff image.
func (s updateStore) settleUpdateAbortFacts(ctx context.Context, parent *os.File, prep updatePreparation,
	read func(updateProgressObservation) (updateTxnSelection, error)) (updateAbortFacts, error) {
	if read == nil || s.cold == nil {
		return updateAbortFacts{}, errUpdateStoreScope
	}
	matches, err := s.cold.updateColdFenceMatches(ctx, &prep.Fence)
	if err != nil {
		return updateAbortFacts{}, err
	}
	if !matches {
		return updateAbortFacts{}, errUpdateColdMaintenance
	}
	dir := s.cell.path("journal", "updates", prep.OperationID)
	if _, err := os.Lstat(filepath.Join(dir, "terminal.json")); !errors.Is(err, os.ErrNotExist) {
		return updateAbortFacts{}, errUpdatePartialState
	}
	stored, plan, err := s.readUpdatePreparationSet(ctx, dir)
	if err != nil {
		return updateAbortFacts{}, err
	}
	if !reflect.DeepEqual(stored, prep) || !sameUpdatePGDir(parent, dir) {
		return updateAbortFacts{}, errUpdateStoreRecord
	}
	log, err := s.cell.readUpdateLog(ctx)
	if err != nil {
		return updateAbortFacts{}, err
	}
	intent := plan.updatePlanIntent(prep)
	subject := updateTxnSubject{intent.id, intent.key, prep.updateTxnOwner()}
	seen, _, err := s.cell.settleUpdateProgress(ctx, s.hold, log, subject, &s)
	if err != nil {
		return updateAbortFacts{}, err
	}
	progress, ok := updateTxnScan(subject, seen.progress)
	if !ok || seen.replay.number == 17 || seen.proposed.link.revision == 17 {
		return updateAbortFacts{}, errUpdateProgress
	}
	selection, err := read(seen)
	if err != nil {
		return updateAbortFacts{}, err
	}
	decision, ok := updateAbortFor(plan, prep, progress, selection)
	if !ok {
		return updateAbortFacts{}, errUpdateRecoverySelection
	}
	return updateAbortFacts{plan, subject, seen, progress, selection, decision}, nil
}

func (s updateStore) decideUpdateAbort(ctx context.Context, key updateTxnKey, read func(updateProgressObservation) (updateTxnSelection, error)) error {
	return s.withUpdateOperation(ctx, key, func(parent *os.File, prep updatePreparation) error {
		if _, _, _, err := s.readUpdateDisposalRecords(ctx, parent, prep); err != nil {
			return err
		}
		facts, err := s.settleUpdateAbortFacts(ctx, parent, prep, read)
		if err != nil {
			return err
		}
		return s.recordUpdateAbort(ctx, key, facts.decision, func() (updateTxnSelection, error) {
			return read(facts.observation)
		})
	})
}
