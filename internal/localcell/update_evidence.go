//go:build linux

package localcell

import (
	"context"
	"crypto/rand"
	"reflect"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

type updateEvidenceReason uint8

const (
	updateEvidenceChanged updateEvidenceReason = iota
	updateEvidenceComplete
	updateEvidenceNothingOpen
	updateEvidenceUnopenedPreparation
	updateEvidenceIncompleteOpener
	updateEvidenceLog
	updateEvidenceFence
	updateEvidencePreparation
	updateEvidenceStableOwner
	updateEvidenceProgress
	updateEvidenceReference
	updateEvidenceReferenceImage
	updateEvidenceHoldLost
	updateEvidenceSelection
)

type updateEvidence struct {
	input    updateTxnInput
	observer updateTxnObserver
	reason   updateEvidenceReason
}

// The caller reads and rechecks the trust journal under its own guard.
type updateEvidenceReader struct {
	selection func(context.Context, int, updatePreparationInput, updateProgressObservation) update.HandoffSelection
	revision  func(context.Context) (uint64, bool)
}

func (c *Cell) readUpdateEvidenceScope(ctx context.Context) (updateStoreScope, error) {
	uid, err := serviceOwner()
	if err != nil {
		return updateStoreScope{}, err
	}
	raw, _, err := readUpdateStoreFileLimited(ctx, c.path(".witself-installation.json"), lockfile.InstallationRecordMaxBytes)
	if err != nil {
		return updateStoreScope{}, err
	}
	id, err := lockfile.DecodeInstallationRecord(raw, c.cfg.Root, uid)
	return updateStoreScope{id, c.cfg.Root, uid}, err
}

func (s updateStore) readUpdateEvidence(ctx context.Context, preparedHold *UpdateHold, reader updateEvidenceReader) updateEvidence {
	c, hold := s.cell, s.hold
	if c == nil || hold == nil || hold.RevalidatePair(updateOperation(ctx), c.cfg.Root) != nil {
		return updateEvidence{reason: updateEvidenceHoldLost}
	}
	if ctx.Err() != nil {
		return updateEvidence{reason: updateEvidenceChanged}
	}
	return c.collectUpdateEvidence(ctx, hold, preparedHold, reader, func(log updateLog, subject updateTxnSubject) (updateProgressObservation, updateLog, error) {
		return c.settleUpdateProgress(ctx, hold, log, subject, &s)
	})
}

func (c *Cell) observeUpdateEvidence(ctx context.Context, reader updateEvidenceReader) updateEvidence {
	return c.collectUpdateEvidence(ctx, nil, nil, reader, func(log updateLog, subject updateTxnSubject) (updateProgressObservation, updateLog, error) {
		seen, err := c.observeUpdateProgress(ctx, log, subject)
		return seen, log, err
	})
}

func (c *Cell) collectUpdateEvidence(ctx context.Context, hold, preparedHold *UpdateHold, reader updateEvidenceReader,
	progress func(updateLog, updateTxnSubject) (updateProgressObservation, updateLog, error),
) updateEvidence {
	log, err := c.readUpdateLog(ctx)
	if err != nil || log.competing {
		return updateEvidence{reason: updateEvidenceLog}
	}
	if log.tornOpener {
		return updateEvidence{reason: updateEvidenceIncompleteOpener}
	}
	fence, err := c.readMaintenanceFence(ctx)
	if err != nil || log.pending != nil && (fence == nil || fence.OperationID != log.updateID) {
		return updateEvidence{reason: updateEvidenceFence}
	}
	if log.pending == nil {
		if fence != nil {
			return updateEvidence{reason: updateEvidenceLog}
		}
		if hold != nil && log.updateComplete {
			_, log, err = progress(log, updateTxnSubject{})
			if err != nil {
				if hold.RevalidatePair(updateOperation(ctx), c.cfg.Root) != nil {
					return updateEvidence{reason: updateEvidenceHoldLost}
				}
				return updateEvidence{reason: updateEvidenceChanged}
			}
		}
		return c.readUpdateIdleEvidence(ctx, hold, log)
	}

	scope, err := c.readUpdateEvidenceScope(ctx)
	if err != nil {
		return updateEvidence{reason: updateEvidenceStableOwner}
	}
	store := updateStore{cell: c, scope: scope, hold: hold}
	if privateDir(c.path("journal", "updates"), false) != nil {
		return updateEvidence{reason: updateEvidencePreparation}
	}
	dir := c.path("journal", "updates", log.updateID)
	prep, plan, err := store.readUpdatePreparationSet(ctx, dir)
	journal, journalErr := readUpdateStoreBytes(ctx, c.path("journal", "updates", log.updateID, updateOldJournalName))
	if err != nil || journalErr != nil || update.Digest(journal) != plan.JournalDigest {
		return updateEvidence{reason: updateEvidencePreparation}
	}
	if *fence != prep.Fence {
		return updateEvidence{reason: updateEvidenceFence}
	}

	var owner update.StableOwner
	var failure updateTxnReason
	if hold == nil {
		owner, err = c.loadUpdateStableOwner(ctx)
	} else {
		owner, failure = c.readUpdateStableOwner(ctx, hold)
		if failure == updateTxnMissingExclusion {
			return updateEvidence{reason: updateEvidenceHoldLost}
		}
		if ctx.Err() != nil {
			return updateEvidence{reason: updateEvidenceChanged}
		}
	}
	evaluator, evalErr := currentUpdateEvaluator()
	if failure != 0 || err != nil || evalErr != nil || owner.Evidence() != prep.Owner.Evidence() {
		return updateEvidence{reason: updateEvidenceStableOwner}
	}
	subject := updateTxnSubject{plan.IntentID, updateTxnKey{scope.InstallationID, prep.OperationID, prep.Initial.Counter}, prep.updateTxnOwner()}
	seen, log, err := progress(log, subject)
	if hold != nil && hold.RevalidatePair(updateOperation(ctx), c.cfg.Root) != nil {
		return updateEvidence{reason: updateEvidenceHoldLost}
	}
	if err == errUpdateProgress && ctx.Err() == nil {
		return updateEvidence{reason: updateEvidenceProgress}
	}
	if err != nil || ctx.Err() != nil {
		return updateEvidence{reason: updateEvidenceChanged}
	}
	if hold != nil {
		now, fenceErr := c.readMaintenanceFence(ctx)
		prepared, _, prepErr := store.readUpdatePreparationSet(ctx, dir)
		if fenceErr != nil || now == nil || *now != *fence || prepErr != nil || !reflect.DeepEqual(prepared, prep) {
			return updateEvidence{reason: updateEvidenceChanged}
		}
	}

	store.owner = owner.Evidence()
	own := prep.updateTxnOwner()
	own.boot, own.process, own.pid = evaluator.BootID, evaluator.StartIdentity, evaluator.PID
	return c.joinUpdateEvidence(ctx, store, preparedHold, log, updatePreparationInput{prep, plan, journal}, plan.updateTxnPreparation(prep, own), subject, seen, reader)
}

func (c *Cell) joinUpdateEvidence(ctx context.Context, store updateStore, preparedHold *UpdateHold, log updateLog, prepared updatePreparationInput, model updateTxnPreparation, subject updateTxnSubject, seen updateProgressObservation, reader updateEvidenceReader) updateEvidence {
	hold, prep, plan := store.hold, prepared.updatePreparation, prepared.plan
	required := seen.progress.head.revision == updateTxnEventLimit
	current, err := store.currentUpdateReference(ctx, plan.updateReferenceSource(), &prep, required)
	if err != nil {
		if hold != nil && hold.RevalidatePair(updateOperation(ctx), c.cfg.Root) != nil {
			return updateEvidence{reason: updateEvidenceHoldLost}
		}
		if ctx.Err() != nil {
			return updateEvidence{reason: updateEvidenceChanged}
		}
		switch err {
		case errUpdateReferenceImage:
			return updateEvidence{reason: updateEvidenceReferenceImage}
		case errUpdateStoreScope:
			return updateEvidence{reason: updateEvidenceChanged}
		default:
			return updateEvidence{reason: updateEvidenceReference}
		}
	}
	if reader.selection == nil || reader.revision == nil {
		return updateEvidence{reason: updateEvidenceSelection}
	}
	selection := reader.selection(ctx, prep.Initial.Counter, prepared, seen)
	if hold != nil && hold.RevalidatePair(updateOperation(ctx), c.cfg.Root) != nil {
		return updateEvidence{reason: updateEvidenceHoldLost}
	}
	if last, err := c.readUpdateLog(ctx); err != nil || !c.sameUpdateEvidenceLog(log, last) {
		return updateEvidence{reason: updateEvidenceChanged}
	}
	revision, confirmed := reader.revision(ctx)
	if hold != nil && hold.RevalidatePair(updateOperation(ctx), c.cfg.Root) != nil {
		return updateEvidence{reason: updateEvidenceHoldLost}
	}
	if selection != (update.HandoffSelection{}) && (!confirmed || selection.Revision != revision) {
		return updateEvidence{reason: updateEvidenceChanged}
	}
	admitted, valid := updateTxnAdmitSelection(model.expected.handoff, selection)
	if !valid || selection.Count != seen.progress.head.revision {
		return updateEvidence{reason: updateEvidenceSelection}
	}

	successor, _ := prep.updateReferenceImage(current.updateRetainedReference)
	if successor && (selection.Meaning != update.HandoffCommitted || selection.Count < updateTxnEventLimit-1) ||
		!successor && selection.Count == updateTxnEventLimit {
		return updateEvidence{reason: updateEvidenceReferenceImage}
	}
	model.currentRetained = updateTxnRetention{model.retained.highWaterScope, current.Lineage, current.Data, current.Counter}
	cache := updateTxnCache{presence: updateTxnAbsent}
	if seen.cache != "" {
		record, err := decodeDerivedUpdateRecord([]byte(seen.cache), prep.OperationID)
		if err != nil {
			return updateEvidence{reason: updateEvidenceProgress}
		}
		cache.presence = updateTxnPresent
		if record.State == updatePrepared {
			cache.base = subject
		} else {
			cache.event = seen.progress.entries[2*updateStateIndex(record.State)+1]
		}
	}
	admitted.bridge.continuous = selection.Continuous && hold != nil && preparedHold == hold && model.owner.updatePrepWitness() == prep.Witness
	observer := updateEvidenceObserver(model.expected.handoff, admitted)
	if ctx.Err() != nil {
		return updateEvidence{reason: updateEvidenceChanged}
	}
	if successor && update.BindingCommitment(current.binding) != selection.Current.Target.Binding {
		return updateEvidence{reason: updateEvidenceReferenceImage}
	}
	input := updateTxnInput{presence: updateTxnPresent, preparation: model, progress: seen.progress, cache: cache, selection: admitted}
	if hold != nil {
		owner := model.owner
		input.exclusionProof = rand.Text()
		input.exclusion = updateTxnExclusion{updateTxnPresent, subject, owner.boot, owner.process, owner.pid, seen.progress.head, revision, input.exclusionProof}
	}
	return updateEvidence{input, observer, updateEvidenceComplete}
}

func updateEvidenceObserver(plan updateTxnHandoffPlan, admitted updateTxnSelection) updateTxnObserver {
	if admitted.bridge != nil && admitted.bridge.continuous {
		_, settlement, _ := updateTxnRebuildPrevious(plan, admitted.journal)
		return updateTxnContinuous{previous: admitted.bridge.previous, settlement: settlement}
	}
	return updateTxnFresh{}
}

func (c *Cell) sameUpdateEvidenceLog(first, last updateLog) bool {
	return first.absent == last.absent && first.competing == last.competing &&
		(first.absent || sameUpdateLogFile(first.nameFile, last.nameFile) && c.sameUpdateLogDirectory(first.directory)) &&
		first.length == last.length && first.digest == last.digest && first.tail == last.tail
}

func (c *Cell) readUpdateIdleEvidence(ctx context.Context, hold *UpdateHold, log updateLog) updateEvidence {
	if hold == nil {
		return updateEvidence{reason: updateEvidenceHoldLost}
	}
	expected, err := c.readUpdateEvidenceScope(ctx)
	store, ownerErr := newUpdateStore(ctx, c, hold)
	if hold.RevalidatePair(updateOperation(ctx), c.cfg.Root) != nil {
		return updateEvidence{reason: updateEvidenceHoldLost}
	}
	if ctx.Err() != nil {
		return updateEvidence{reason: updateEvidenceChanged}
	}
	if err != nil || ownerErr != nil || expected != store.scope {
		return updateEvidence{reason: updateEvidenceStableOwner}
	}
	view, err := store.readUpdateReapInventory(ctx)
	if hold.RevalidatePair(updateOperation(ctx), c.cfg.Root) != nil {
		return updateEvidence{reason: updateEvidenceHoldLost}
	}
	if ctx.Err() != nil {
		return updateEvidence{reason: updateEvidenceChanged}
	}
	if err != nil {
		return updateEvidence{reason: updateEvidencePreparation}
	}
	last, err := c.readUpdateLog(ctx)
	fence, fenceErr := c.readMaintenanceFence(ctx)
	if ctx.Err() != nil || err != nil || fenceErr != nil || fence != nil || !c.sameUpdateEvidenceLog(log, view.log) || !c.sameUpdateEvidenceLog(log, last) {
		return updateEvidence{reason: updateEvidenceChanged}
	}
	for _, folder := range view.folders {
		if !folder.opened {
			return updateEvidence{reason: updateEvidenceUnopenedPreparation}
		}
	}
	if view.pending != "" {
		return updateEvidence{reason: updateEvidenceUnopenedPreparation}
	}
	input := updateTxnInput{
		presence:        updateTxnAbsent,
		expectedAbsence: updateTxnAbsence{expected.InstallationID, update.StableOwner{Root: expected.Root}.Evidence().Directory, updateTxnAbsent},
		observedAbsence: updateTxnAbsence{store.scope.InstallationID, store.owner.Directory, updateTxnAbsent},
	}
	return updateEvidence{input, updateTxnFresh{}, updateEvidenceNothingOpen}
}
