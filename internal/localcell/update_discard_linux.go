//go:build linux

package localcell

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

func (s *updateCommandScope) decideCommandAbort(ctx context.Context, subject port.Subject, judge func(port.Switch) (update.HandoffSelection, error)) error {
	if s.store.heldByStartingHost() {
		return errUpdateStartingHost
	}
	return s.withCommandAbortStep(ctx, subject, judge, updateStore.decideUpdateAbort)
}

func (s *updateCommandScope) backOutCommandAbort(ctx context.Context, subject port.Subject, judge func(port.Switch) (update.HandoffSelection, error)) error {
	if s.store.heldByStartingHost() {
		return errUpdateStartingHost
	}
	return s.withCommandAbortStep(ctx, subject, judge, updateStore.backOutUpdate)
}

func (s *updateCommandScope) releaseCommandAbort(ctx context.Context, subject port.Subject, judge func(port.Switch) (update.HandoffSelection, error)) error {
	if s.store.heldByStartingHost() {
		return errUpdateStartingHost
	}
	return s.withCommandAbortStep(ctx, subject, judge, updateStore.disposeUpdateAbortReserve)
}

func (s *updateCommandScope) withCommandAbortStep(
	ctx context.Context, subject port.Subject, judge func(port.Switch) (update.HandoffSelection, error),
	step func(updateStore, context.Context, updateTxnKey, func(updateProgressObservation) (updateTxnSelection, error)) error,
) error {
	if judge == nil {
		return errUpdateStoreScope
	}
	return s.withCommandRead(ctx, func() error {
		store := *s.store
		key := updateTxnKey{store.scope.InstallationID, subject.ID, subject.Generation}
		return step(store, ctx, key, func(seen updateProgressObservation) (updateTxnSelection, error) {
			dir := store.cell.path("journal", "updates", key.operation)
			input, err := store.readCommandSwitchPreparation(ctx, dir)
			if err != nil {
				return updateTxnSelection{}, err
			}
			intent := input.plan.updatePlanIntent(input.updatePreparation)
			txn := updateTxnSubject{intent.id, key, input.updateTxnOwner()}
			scan, ok := updateTxnScan(txn, seen.progress)
			if !ok {
				return updateTxnSelection{}, errUpdateProgress
			}
			projected, err := judge(commandSwitch(subject, input, scan))
			if err != nil {
				return updateTxnSelection{}, err
			}
			selection, ok := updateTxnAdmitSelection(intent.handoff, projected)
			if !ok {
				return updateTxnSelection{}, errUpdateRecoverySelection
			}
			return selection, nil
		})
	})
}

func (s *updateCommandScope) readCommandSwitch(ctx context.Context, subject port.Subject) (port.Switch, error) {
	if s.store.heldByStartingHost() {
		return port.Switch{}, errUpdateStartingHost
	}
	var result port.Switch
	err := s.withCommandRead(ctx, func() error {
		c := s.store.cell
		seen, err := c.readUpdateOpening(ctx, s.store, s.opening)
		if err != nil {
			return err
		}
		if seen.subject == (updateTxnSubject{}) || subject != (port.Subject{}) && subject != seen.Subject {
			return errUpdatePartialState
		}
		dir := c.path("journal", "updates", seen.Subject.ID)
		input, err := s.store.readCommandSwitchPreparation(ctx, dir)
		if err != nil {
			return err
		}
		prefix := seen.log
		prefix.tornTail = false
		progress, err := c.observeUpdateProgressPrefix(ctx, prefix, seen.subject, true)
		if err != nil {
			return err
		}
		scan, ok := updateTxnScanPrefix(seen.subject, progress.progress)
		if !ok {
			return errUpdateProgress
		}
		result = commandSwitch(seen.Subject, input, scan)
		result.Later = updateSwitchLater(dir)
		return nil
	})
	if err != nil {
		return port.Switch{}, updateReadingRefusal(err)
	}
	return result, nil
}

func (s updateStore) readCommandSwitchPreparation(ctx context.Context, dir string) (updatePreparationInput, error) {
	prep, plan, err := s.readUpdatePreparationSet(ctx, dir)
	if err != nil {
		return updatePreparationInput{}, err
	}
	journal, err := readUpdateStoreBytes(ctx, filepath.Join(dir, updateOldJournalName))
	if err != nil || update.Digest(journal) != plan.JournalDigest {
		return updatePreparationInput{}, errUpdateStoreRecord
	}
	return updatePreparationInput{prep, plan, journal}, nil
}

func commandSwitch(subject port.Subject, input updatePreparationInput, scan updateTxnScanResult) port.Switch {
	plan := input.plan
	result := port.Switch{
		Subject: subject, Before: string(input.journal), Source: plan.SourceGeneration, Target: input.Generation,
		Document: plan.TargetAnchor.Document, Installed: plan.TargetAnchor.Installed, Member: plan.TargetMember,
		Limit: plan.RevisionLimit, Count: scan.head.revision,
	}
	if result.Count >= updateTxnEventLimit-2 {
		result.Binding = updateTxnSwitchBinding(plan.updatePlanIntent(input.updatePreparation), scan)
	}
	return result
}

func updateSwitchLater(dir string) bool {
	for _, name := range [...]string{
		updateProgressName("event", 17), updateProgressName("proof", 17),
		"terminal.json", updateAbortName, updateDisposalName, updateDisposedName,
	} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			return true
		}
	}
	return false
}
