//go:build linux

package localcell

import (
	"bytes"
	"context"

	"github.com/witwave-ai/witself/internal/id"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

// keptCommandPreparation returns the input that this scope published. A scope
// without it has opened nothing and cannot say what stands.
func (s *updateCommandScope) keptCommandPreparation() (updatePreparationInput, updateTxnSubject, error) {
	s.mu.Lock()
	input := s.preparation
	s.mu.Unlock()
	if input == nil {
		return updatePreparationInput{}, updateTxnSubject{}, &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonStateUnclear}
	}
	return *input, updateTxnSubject{
		intent: input.plan.IntentID,
		key:    updateTxnKey{s.store.scope.InstallationID, input.OperationID, input.Initial.Counter},
		owner:  input.updateTxnOwner(),
	}, nil
}

// appendCommandEvent writes one of the events 1 to 8. Its identity is always
// new. A proof or event without its line belongs to another holder, and that
// holder only aborts.
func (s *updateCommandScope) appendCommandEvent(ctx context.Context, subject updateTxnSubject, previous updateTxnLink, number uint64, ack updateFenceAcknowledgment) (updateTxnLink, error) {
	identity, err := id.New("event")
	if err != nil {
		return updateTxnLink{}, err
	}
	states := [...]updateState{updatePrepared, updateMaintenanceRequested, updateAcknowledged, updateQuiesced}
	event, line, err := newUpdateEventLine(subject, previous, identity, states[(number-1)/2], number)
	if err != nil {
		return updateTxnLink{}, err
	}
	err = s.store.appendUpdateProgress(ctx, event, line, update.ProgressEvidenceKind(int(number)), nil, ack)
	return event.link, err
}

// beginCommandUpdate writes event 1 and then the fence, never the reverse.
// After any error the caller must read the facts again and abort. Only
// FinalUpdateResult decides the final word.
func (s *updateCommandScope) beginCommandUpdate(ctx context.Context) error {
	if s.store.heldByStartingHost() {
		return &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonLockLost, Cause: errUpdateStartingHost}
	}
	return s.withCommandEffect(ctx, true, func() error {
		input, subject, err := s.keptCommandPreparation()
		if err != nil {
			return err
		}
		link, err := s.appendCommandEvent(ctx, subject, updateTxnLink{id: subject.intent}, 1, updateFenceAcknowledgment{})
		if err != nil {
			return err
		}
		log, err := s.store.cell.readUpdateLog(ctx)
		if err != nil {
			return err
		}
		if err := s.store.publishUpdateMaintenance(ctx, input.updatePreparation, log); err != nil {
			return err
		}
		s.mu.Lock()
		s.eventHead = link
		s.mu.Unlock()
		return nil
	})
}

// quiesceCommandUpdate writes the events 2 to 8 and keeps the profile for the
// candidate's first start. After any error the caller must read the facts
// again and abort. Only FinalUpdateResult decides the final word.
func (s *updateCommandScope) quiesceCommandUpdate(ctx context.Context) error {
	if s.store.heldByStartingHost() {
		return &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonLockLost, Cause: errUpdateStartingHost}
	}
	var input updatePreparationInput
	var subject updateTxnSubject
	var head updateTxnLink
	var admission updateColdAdmission
	if err := s.withCommandEffect(ctx, true, func() error {
		var err error
		if input, subject, err = s.keptCommandPreparation(); err != nil {
			return err
		}
		s.mu.Lock()
		head = s.eventHead
		if s.sourceAdmission != nil && s.sourceAdmission.cold != nil {
			admission = *s.sourceAdmission.cold
		}
		s.mu.Unlock()
		want, err := s.store.updatePreparationRecords(input.updatePreparation, input.plan, input.journal)
		if err != nil {
			return err
		}
		for i, name := range updatePreparationNames {
			got, err := readUpdateStoreBytes(ctx, s.store.cell.path("journal", "updates", input.OperationID, name))
			if err != nil || !bytes.Equal(got, want[i]) {
				return errUpdateStoreRecord
			}
		}
		for number := uint64(2); number <= 5; number++ {
			if head, err = s.appendCommandEvent(ctx, subject, head, number, updateFenceAcknowledgment{}); err != nil {
				return err
			}
		}
		ack, err := s.store.acknowledgeUpdateMaintenance(ctx, input.updatePreparation, input.StopEpoch, subject)
		if err != nil {
			return err
		}
		if head, err = s.appendCommandEvent(ctx, subject, head, 6, ack); err != nil {
			return err
		}
		head, err = s.appendCommandEvent(ctx, subject, head, 7, updateFenceAcknowledgment{})
		return err
	}); err != nil {
		return err
	}
	profile, coldErr := s.recheckCommandCold(ctx, admission, input.updatePreparation)
	if err := s.answerCommandEffect(ctx, true, true, coldErr, coldErr); err != nil {
		return err
	}
	return s.withCommandEffect(ctx, true, func() error {
		if _, err := s.appendCommandEvent(ctx, subject, head, 8, updateFenceAcknowledgment{}); err != nil {
			return err
		}
		s.mu.Lock()
		if !s.closed {
			s.quietProfile = &profile
		}
		s.mu.Unlock()
		return nil
	})
}
