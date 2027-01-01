package localcell

import (
	"context"
	"errors"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// readCommandFinal settles what stands after the last step and changes no byte of it.
func (s *updateCommandScope) readCommandFinal(ctx context.Context) (port.Final, error) {
	var final port.Final
	err := s.withCommandRead(ctx, func() error {
		c := s.store.cell
		first, err := c.readUpdateOpening(ctx, s.store, s.opening)
		final.Opening = first.Opening
		if err != nil || first.Mark != update.NextAbsent {
			return err
		}
		_, final.Stopped = c.observeUpdateStoppedProcesses(ctx, s.store.scope.InstallationID, updateColdProcessIdentity, new([3]ProcessRecord))
		if errors.Is(final.Stopped, errUpdateProcessAlive) {
			final.Stopped = &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonProcessAlive, Cause: final.Stopped}
		}
		// The run's own closing line leaves the prefix pending. The direction settles the log itself.
		if first.Closed && first.Fence == update.NextFenceAbsent {
			if direction, subject, progress, err := s.readClosedUpdateDirection(ctx, first); err == nil {
				input, err := s.store.readCommandSwitchPreparation(ctx, c.path("journal", "updates", subject.key.operation))
				if scan, ok := updateTxnScan(subject, progress.progress); err == nil && ok {
					final.Direction = direction
					final.Switch = commandSwitch(port.Subject{ID: subject.key.operation, Generation: subject.key.generation}, input, scan)
				}
			}
		}
		last, err := c.readUpdateOpening(ctx, s.store, s.opening)
		if err == nil && last.Opening != first.Opening {
			err = errUpdatePartialState
		}
		return err
	})
	if err != nil {
		return port.Final{}, updateReadingRefusal(err)
	}
	return final, nil
}

func updateReadingRefusal(err error) *update.Refusal {
	reason := update.ReasonRecordsNotReadable
	if updateAdmissionLockLost(err) {
		reason = update.ReasonLockLost
	}
	return &update.Refusal{Token: update.ResultUnfinished, Reason: reason, Cause: err}
}
