//go:build linux

package localcell

import (
	"context"

	"github.com/witwave-ai/witself/internal/id"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

func (s *updateCommandScope) writeCommandStageClaim(ctx context.Context, claim update.StageClaim) error {
	if s.store.heldByStartingHost() {
		return errUpdateStartingHost
	}
	return s.withCommandRead(ctx, func() error {
		return s.store.writeUpdateStageClaim(ctx, claim)
	})
}

func (s *updateCommandScope) issueCommandStageTicket(ctx context.Context, claims []update.StageClaim, observation update.StageObservation) error {
	if s.store.heldByStartingHost() {
		return errUpdateStartingHost
	}
	return s.withCommandRead(ctx, func() error {
		ticketID, err := id.New("update")
		if err != nil {
			return errUpdateStageClaim
		}
		ticket := update.StageTicket{ID: ticketID, Operation: s.store.operation, Digest: observation.Digest, Claims: claims}
		return s.store.writeUpdateStageTicket(ctx, ticket, observation, false)
	})
}

func (s *updateCommandScope) settleCommandStageTicket(ctx context.Context, name string) (update.StageMember, error) {
	if s.store.heldByStartingHost() {
		return update.StageMember{}, errUpdateStartingHost
	}
	var member update.StageMember
	err := s.withCommandRead(ctx, func() error {
		var err error
		member, err = s.store.settleUpdateStageTicket(ctx, name)
		return err
	})
	if err != nil {
		return update.StageMember{}, err
	}
	return member, nil
}

func (s *updateCommandScope) sweepCommandStageRecord(ctx context.Context, name string, observation update.StageObservation) error {
	if s.store.heldByStartingHost() {
		return errUpdateStartingHost
	}
	return s.withCommandRead(ctx, func() error {
		return s.store.sweepUpdateStageTemporary(ctx, name, observation, false)
	})
}

func (s *updateCommandScope) consumeCommandStageClaim(ctx context.Context, claim update.StageClaim, observation update.StageObservation) error {
	if s.store.heldByStartingHost() {
		return errUpdateStartingHost
	}
	return s.withCommandRead(ctx, func() error {
		return s.store.consumeUpdateStageClaim(ctx, claim, observation, false)
	})
}

func (s *updateCommandScope) advanceCommandStageTicket(ctx context.Context, ticketID string, observation update.StageObservation) error {
	if s.store.heldByStartingHost() {
		return errUpdateStartingHost
	}
	return s.withCommandRead(ctx, func() error {
		return s.store.advanceUpdateStageTicket(ctx, ticketID, observation, false)
	})
}
