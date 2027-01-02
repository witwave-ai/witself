//go:build linux

package localcell

import (
	"context"
	"sync/atomic"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

func (s *updateCommandScope) proveCommandCandidate(ctx context.Context, programs port.Programs, use func(port.Round) error) error {
	if s.store.heldByStartingHost() {
		return errUpdateStartingHost
	}
	return s.withCommandRead(ctx, func() error {
		plan, prep, subject, _, err := s.readCommandCopyEvent(ctx, 13)
		if err != nil {
			return err
		}
		// The reading above only observes. The proof asks for a settled log.
		log, err := s.store.cell.readUpdateLog(ctx)
		if err != nil {
			return err
		}
		seen, _, err := s.store.cell.settleUpdateProgress(ctx, s.store.hold, log, subject, s.store)
		if err != nil {
			return err
		}
		s.mu.Lock()
		candidate := s.candidate
		s.mu.Unlock()
		permitted := func(ctx context.Context) error {
			return s.permitCommandSwitchRelease(ctx, subject)
		}
		withRound := useUpdateSwitchRound(permitted, func(round port.Round, binding update.Binding) error {
			return s.completeCommandSwitchRound(round, binding, subject, use)
		})
		return s.store.withUpdateHealth(ctx, updateHealthRunInput{
			prep: prep, plan: plan, subject: subject, progress: seen,
			start: candidate.start, postmaster: candidate.process, incarnation: candidate.incarnation, login: candidate.login,
			server: updateHealthProgram{path: programs.Server.Path, digest: programs.Server.Digest},
			worker: updateHealthProgram{path: programs.Worker.Path, digest: programs.Worker.Digest},
		}, updateHealthLimits{delivery: updateHealthDelivery, hold: updateHealthHold, exchange: updateHealthExchange}, withRound, nil)
	})
}

func (s *updateCommandScope) completeCommandSwitchRound(round port.Round, binding update.Binding, subject updateTxnSubject, use func(port.Round) error) error {
	var ended atomic.Bool
	defer ended.Store(true)
	named := port.Subject{ID: subject.key.operation, Generation: subject.key.generation}
	round.Binding = update.BindingCommitment(binding)
	round.CheckSource = func(ctx context.Context) error {
		if ended.Load() {
			return errUpdateCommandUnavailable
		}
		return s.checkCommandSwitchSource(ctx, subject.key)
	}
	round.AppendCommit = func(ctx context.Context, judge func(port.Switch) (update.HandoffSelection, error)) (port.Shortage, error) {
		if ended.Load() {
			return port.Shortage{}, errUpdateCommandUnavailable
		}
		return s.appendCommandSwitchCommit(ctx, named, judge, s.store.readUpdateForwardBudgetRoom)
	}
	release := round.Release
	round.Release = func(ctx context.Context) error {
		if ended.Load() {
			return errUpdateCommandUnavailable
		}
		return release(ctx)
	}
	return use(round)
}

func (s *updateCommandScope) checkCommandSwitchSource(ctx context.Context, key updateTxnKey) error {
	cold, err := s.keptCommandCold()
	if err != nil {
		return err
	}
	if s.store.checkUpdateColdBeforeSwitch(ctx, key, &cold.witness, cold.priorDescriptor) != updateColdSwitchUnchanged {
		return errUpdateColdChanged
	}
	return nil
}

func (s *updateCommandScope) permitCommandSwitchRelease(ctx context.Context, subject updateTxnSubject) error {
	_, err := s.store.readUpdateHealthProgress(ctx, subject, 17)
	return err
}
