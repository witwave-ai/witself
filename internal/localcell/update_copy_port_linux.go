//go:build linux

package localcell

import (
	"context"
	"os"

	"github.com/witwave-ai/witself/internal/id"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

// The caller holds the command reading through the subsequent effect.
func (s *updateCommandScope) readCommandCopyEvent(ctx context.Context, number uint64) (updatePlan, updatePreparation, updateTxnSubject, updateProgressObservation, error) {
	store := s.store
	key := updateTxnKey{store.scope.InstallationID, store.operation, store.issued}
	var plan updatePlan
	var preparation updatePreparation
	var subject updateTxnSubject
	var seen updateProgressObservation
	err := store.withUpdateOperation(ctx, key, func(parent *os.File, prep updatePreparation) error {
		var log updateLog
		var err error
		plan, log, err = store.readUpdateEventStart(ctx, parent, store.cell.path("journal", "updates", key.operation), prep, number)
		if err != nil {
			return err
		}
		preparation = prep
		subject = updateTxnSubject{plan.IntentID, key, prep.updateTxnOwner()}
		seen, err = store.cell.observeUpdateProgress(ctx, log, subject)
		return err
	})
	return plan, preparation, subject, seen, err
}

func (s *updateCommandScope) startCommandCopy(ctx context.Context) error {
	if s.store.heldByStartingHost() {
		return errUpdateStartingHost
	}
	return s.withCommandRead(ctx, func() error {
		const number = 9
		_, _, subject, seen, err := s.readCommandCopyEvent(ctx, number)
		if err != nil {
			return err
		}
		if seen.progress.head.revision != number-1 {
			return errUpdateProgress
		}
		identity, err := id.New("event")
		if err != nil {
			return errUpdateProgress
		}
		event, line, err := newUpdateEventLine(subject, seen.progress.head, identity, updateRecoveryVerified, number)
		if err != nil {
			return err
		}
		return s.store.appendUpdateProgress(ctx, event, line, update.ProgressEvidenceKind(number), nil, updateFenceAcknowledgment{})
	})
}

func (s *updateCommandScope) copyCommandCold(ctx context.Context) error {
	if s.store.heldByStartingHost() {
		return errUpdateStartingHost
	}
	return s.withCommandRead(ctx, func() error {
		s.mu.Lock()
		var cold *updateColdAdmission
		if s.sourceAdmission != nil {
			cold = s.sourceAdmission.cold
		}
		s.mu.Unlock()
		store := s.store
		if cold == nil || cold.source != store.cold || cold.witness.plan == nil {
			return errUpdateColdChanged
		}
		plan, _, subject, seen, err := s.readCommandCopyEvent(ctx, 9)
		if err != nil {
			return err
		}
		if seen.progress.head.revision != 9 {
			return errUpdateProgress
		}
		key := subject.key
		if err := store.createUpdateReserve(ctx, key, plan.ReserveBlockSize, plan.ReservedBytes, plan.SettlementBytes); err != nil {
			return err
		}
		if err := store.copyUpdateCold(ctx, key, cold.witness); err != nil {
			return err
		}
		digest, err := store.publishUpdateCopyWitness(ctx, key, cold.witness)
		if err != nil {
			return err
		}
		if err := store.shrinkUpdateReserve(ctx, key, plan.ReservedBytes); err != nil {
			return err
		}
		s.mu.Lock()
		s.copyWitnessDigest = digest
		s.mu.Unlock()
		return nil
	})
}

func (s *updateCommandScope) finishCommandCopy(ctx context.Context, generation string) error {
	if s.store.heldByStartingHost() {
		return errUpdateStartingHost
	}
	return s.withCommandRead(ctx, func() error {
		const number = 10
		_, prep, subject, seen, err := s.readCommandCopyEvent(ctx, number)
		if err != nil {
			return err
		}
		if generation != prep.Generation {
			return errUpdateProgress
		}
		s.mu.Lock()
		digest := s.copyWitnessDigest
		s.mu.Unlock()
		kind, body, err := update.CopyProgress(digest)
		if err != nil {
			return err
		}
		identity, err := id.New("event")
		if err != nil {
			return errUpdateProgress
		}
		event, line, err := newUpdateEventLine(subject, seen.progress.head, identity, updateRecoveryVerified, number)
		if err != nil {
			return err
		}
		return s.store.appendUpdateProgress(ctx, event, line, kind, body, updateFenceAcknowledgment{})
	})
}

func (s *updateCommandScope) recheckCommandSource(ctx context.Context) error {
	return s.withCommandRead(ctx, func() error {
		s.mu.Lock()
		var cold *updateColdAdmission
		if s.sourceAdmission != nil {
			cold = s.sourceAdmission.cold
		}
		s.mu.Unlock()
		if cold == nil || cold.source != s.store.cold || cold.witness.plan == nil {
			return errUpdateColdChanged
		}
		_, prep, _, _, err := s.readCommandCopyEvent(ctx, 11)
		if err != nil {
			return err
		}
		return cold.witness.checkUpdateColdBeforeActivation(ctx, prep.Fence)
	})
}

func (s *updateCommandScope) checkCommandCopyRoom(ctx context.Context, measure func(context.Context, uint64, bool) (uint64, uint64, error)) error {
	return s.checkCommandRoom(ctx, true, measure)
}

func (s *updateCommandScope) checkCommandStageRoom(ctx context.Context, measure func(context.Context, uint64, bool) (uint64, uint64, error)) error {
	return s.checkCommandRoom(ctx, false, measure)
}

func (s *updateCommandScope) checkCommandSweptRoom(ctx context.Context, measure func(context.Context, uint64) (uint64, uint64, error)) error {
	return s.withCommandRead(ctx, func() error {
		_, _, subject, _, err := s.readCommandCopyEvent(ctx, 9)
		if err != nil {
			return err
		}
		if measure == nil {
			return errUpdateCapacityUnknown
		}
		short, err := s.store.readUpdateBudgetRoom(ctx, subject.key, updateRecordBudgetUse{}, false, false,
			func(unit uint64) (updateRecordBudgetUse, error) {
				blocks, names, err := measure(ctx, unit)
				return updateRecordBudgetUse{blocks, names}, err
			})
		if err == nil && short != (updateBudgetShortage{}) {
			return errUpdateReserveInsufficient
		}
		return err
	})
}

func (s *updateCommandScope) checkCommandMigrationRoom(ctx context.Context) error {
	return s.withCommandRead(ctx, func() error {
		plan, _, subject, seen, err := s.readCommandCopyEvent(ctx, 11)
		if err != nil {
			return err
		}
		if seen.progress.head.revision != 10 {
			return errUpdateProgress
		}
		// Charge the working allocation that remains after the copy. The
		// protected plan and reserve reader agree on the allocation unit.
		block := plan.ReserveBlockSize
		hold := s.store.hold
		hold.mu.Lock()
		root := hold.directories[0]
		hold.mu.Unlock()
		copyPath := "journal/updates/" + subject.key.operation + "/" + updateCopyDirectory
		copied, err := measureUpdateCapacityTree(ctx, root, copyPath, block, updateCapacityPrivate)
		if err != nil {
			return err
		}
		working := plan.ReservedBytes / block
		// Events 11 and 12 each create a record and a proof. The two
		// launches each create a permit directory and three records. The
		// PostgreSQL profile and socket directories need four file names.
		const migrationNames = 4 + 1 + 2*4 + 2 + 4
		due := updateRecordBudgetUse{working - min(working, copied.occupiedBytes/block), migrationNames}
		short, err := s.store.readUpdateBudgetRoom(ctx, subject.key, due, false, false, nil)
		if err == nil && short != (updateBudgetShortage{}) {
			return errUpdateReserveInsufficient
		}
		return err
	})
}

func (s *updateCommandScope) checkCommandRoom(ctx context.Context, beforeAllocation bool, measure func(context.Context, uint64, bool) (uint64, uint64, error)) error {
	return s.withCommandRead(ctx, func() error {
		plan, _, subject, _, err := s.readCommandCopyEvent(ctx, 9)
		if err != nil {
			return err
		}
		if measure == nil {
			return errUpdateCapacityUnknown
		}
		blocks, names, err := measure(ctx, plan.ReserveBlockSize, beforeAllocation)
		if err != nil {
			return err
		}
		// The reader's in-reserve measurement hook is for a named reserve.
		// Charge the measured demand up front, including before allocation.
		short, err := s.store.readUpdateBudgetRoom(ctx, subject.key, updateRecordBudgetUse{blocks, names}, beforeAllocation, false, nil)
		if err == nil && short != (updateBudgetShortage{}) {
			return errUpdateReserveInsufficient
		}
		return err
	})
}
