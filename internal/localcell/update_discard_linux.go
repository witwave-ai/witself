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
			return store.selectCommandSwitch(ctx, subject, seen, judge)
		})
	})
}

func (s updateStore) selectCommandSwitch(ctx context.Context, subject port.Subject, seen updateProgressObservation,
	judge func(port.Switch) (update.HandoffSelection, error)) (updateTxnSelection, error) {
	input, err := s.readCommandSwitchPreparation(ctx, s.cell.path("journal", "updates", subject.ID))
	if err != nil {
		return updateTxnSelection{}, err
	}
	_, projected, err := judgeCommandSwitch(subject, input, seen, judge)
	if err != nil {
		return updateTxnSelection{}, err
	}
	selection, ok := updateTxnAdmitSelection(input.plan.updatePlanIntent(input.updatePreparation).handoff, projected)
	if !ok {
		return updateTxnSelection{}, errUpdateRecoverySelection
	}
	return selection, nil
}

// judgeCommandSwitch asks what the durable journal selects beside settled
// facts. An error comes with the zero selection.
func judgeCommandSwitch(subject port.Subject, input updatePreparationInput, seen updateProgressObservation,
	judge func(port.Switch) (update.HandoffSelection, error)) (port.Switch, update.HandoffSelection, error) {
	intent := input.plan.updatePlanIntent(input.updatePreparation)
	scan, ok := updateTxnScan(updateTxnSubject{intent.id, intent.key, input.updateTxnOwner()}, seen.progress)
	if !ok {
		return port.Switch{}, update.HandoffSelection{}, errUpdateProgress
	}
	image := commandSwitch(subject, input, scan)
	selection, err := judge(image)
	if err != nil {
		return image, update.HandoffSelection{}, err
	}
	return image, selection, nil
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
		if (seen.subject == (updateTxnSubject{}) && (!seen.Closed || subject == (port.Subject{}))) ||
			subject != (port.Subject{}) && subject != seen.Subject {
			return errUpdatePartialState
		}
		dir := c.path("journal", "updates", seen.Subject.ID)
		input, err := s.store.readCommandSwitchPreparation(ctx, dir)
		if err != nil {
			return err
		}
		prefix := seen.log
		prefix.tornTail = false
		if seen.Closed {
			seen.subject = updateTxnSubject{input.plan.IntentID,
				updateTxnKey{s.store.scope.InstallationID, input.OperationID, input.Initial.Counter}, input.updateTxnOwner()}
			prefix.pending = &Interruption{Operation: "update"}
		}
		progress, err := c.observeUpdateProgressPrefix(ctx, prefix, seen.subject, true)
		if err != nil {
			return err
		}
		scan, ok := updateTxnScanPrefix(seen.subject, progress.progress)
		if !ok {
			return errUpdateProgress
		}
		result = commandSwitch(seen.Subject, input, scan)
		result.Later = seen.Closed || updateSwitchLater(dir)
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
