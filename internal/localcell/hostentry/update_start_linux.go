package hostentry

import (
	"context"
	"errors"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
	"github.com/witwave-ai/witself/internal/localcell/update/run"
)

// RecoverUpdate carries an open update to its end before the host is admitted.
// After nil the caller goes on to RunAdmitted with the values of this Start.
// The host keeps its lifetime lock throughout, and OpenRunning has refused a
// second host, or one beside an update's session, after its one try.
//
// Without a fence and an open line nothing waits, also while an ordinary command
// holds the operation pair. The service manager's start command admits its own
// effect only in that state. In every other state, also when a record cannot be
// read, the host tries for the pair each 100 ms until it is free or the start is
// stopped. An update command that holds the pair tries the lifetime lock once and
// then lets go of everything, so neither blocks the other.
//
// Without a proved end the answer is ErrUpdateOpen alone. After the end the host
// observes its start once more, and a difference refuses with a word of its own.
// Nothing is remembered, and the next start begins from the records again.
func (s *Start) RecoverUpdate(ctx context.Context, cell *localcell.Cell) error {
	return s.recoverUpdate(ctx, cell, newUpdateSteps())
}

// updateSteps are the two entrances of update/run that a starting host uses.
type updateSteps struct {
	replacedRelease func(context.Context, port.Local) (string, bool, error)
	recoverStart    func(work, operation context.Context, recovery port.Recovery, observation trust.UpdateObservation, revalidate func(trust.HandoffJournal) error, generation trust.Generation) (bool, error)
}

func newUpdateSteps() updateSteps {
	return updateSteps{replacedRelease: run.ReplacedRelease, recoverStart: run.RecoverStart}
}

func (s *Start) recoverUpdate(ctx context.Context, cell *localcell.Cell, steps updateSteps) error {
	held := func(ctx context.Context, _ string) error { return s.Revalidate(ctx) }
	switch cell.OrdinaryWriterAdvice(ctx, held) {
	case localcell.MaintenanceClear:
		return nil
	case localcell.MaintenanceCancelled:
		return ctx.Err()
	}
	operation, endOperation := startOperation(ctx)
	defer endOperation()
	done, err := s.finishUpdate(ctx, operation, cell, steps)
	// A stop during the last step is seen only here.
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || !done {
		return localcell.ErrUpdateOpen
	}
	return s.observeAgain(ctx)
}

// startOperation lets a step that has begun outlive a stopped start. The clock
// starts with the stop. Call the returned function once, after the pair is free.
func startOperation(ctx context.Context) (context.Context, func()) {
	operation, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		settlement, finish := context.WithTimeout(operation, localcell.ServiceShutdownTimeout)
		defer finish()
		<-settlement.Done()
		cancel()
	})
	return localcell.WithUpdateOperation(operation, operation), func() {
		cancel()
		if !stop() {
			<-done
		}
	}
}

// finishUpdate holds the operation pair for the recovery and frees it on return.
func (s *Start) finishUpdate(ctx, operation context.Context, cell *localcell.Cell, steps updateSteps) (done bool, err error) {
	pair, err := cell.HoldUpdateForStart(ctx)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, pair.Close()) }()
	err = trust.WithUpdateHost(operation, s.Guard, pair, s.Config.Root, s.Admission.InstallationID, func(observation trust.UpdateObservation, revalidate func(trust.HandoffJournal) error, _ func(trust.UpdatePublicationRecord) trust.UpdatePublicationEvidence) error {
		var source string
		var open bool
		if err := cell.WithStartingUpdate(operation, pair, s.Guard, observation.InstallationID, func(recovery port.Recovery) (err error) {
			source, open, err = steps.replacedRelease(operation, port.Local{Recovery: recovery})
			return err
		}); err != nil {
			return err
		}
		config, err := s.updateConfig(source, open)
		if err != nil {
			return err
		}
		working, err := localcell.New(config)
		if err != nil {
			return err
		}
		return working.WithStartingUpdate(operation, pair, s.Guard, observation.InstallationID, func(recovery port.Recovery) (err error) {
			done, err = steps.recoverStart(ctx, operation, recovery, observation, revalidate, s.generation)
			return err
		})
	})
	return done, err
}

// updateConfig chooses the release whose programs read the old database. An
// abort keeps this host's own release, which its start has verified.
func (s *Start) updateConfig(source string, open bool) (localcell.Config, error) {
	config := s.Config
	if !open || source == s.Admission.Generation {
		return config, nil
	}
	generation, err := trust.LoadGeneration(config.Root, source)
	if err != nil {
		return localcell.Config{}, err
	}
	if err := trust.RecheckGeneration(config.Root, generation); err != nil {
		return localcell.Config{}, err
	}
	layout, err := Map(config.Root, generation)
	if err != nil {
		return localcell.Config{}, err
	}
	config.Binaries = layout.Config.Binaries
	return config, nil
}

// observeAgain repeats the observation that opened this start. The recovery
// writes no image, so a difference is a change that somebody else made.
func (s *Start) observeAgain(ctx context.Context) error {
	observed, err := s.observe(ctx)
	if err != nil {
		return err
	}
	if observed.Handover != "" {
		return trust.ReasonStateInvalid
	}
	again, err := newStart(s.Config.Root, observed)
	if err != nil {
		return err
	}
	if again.Admission != s.Admission || again.Entry != s.Entry ||
		again.Pair != s.Pair || again.Predecessor != s.Predecessor {
		return trust.ReasonStateInvalid
	}
	return nil
}
