package run

import (
	"context"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// StageTargetRequest carries the caller's observation, settlement and accepted stage input.
type StageTargetRequest struct {
	First   trust.UpdateObservation
	Settled trust.UpdateHandoffSettlement
	Stage   trust.UpdateStageRequest
	Anchor  trust.HandoffAnchor
}

// StageTargetResult keeps the publication evidence even if the last check fails.
type StageTargetResult struct {
	Generation    trust.Generation
	Publication   trust.UpdateSwitchResult
	AlreadyStaged bool
}

// StageTarget stages in the caller's one update session, which carries the
// accepted input, restored idle names and settled handoff through the trust
// advance, staged publication, intent and commit.
// The kept handoff image and the built tree belong to that same session.
func StageTarget(ctx context.Context, session trust.UpdateSession, local port.Local, req StageTargetRequest) (StageTargetResult, error) {
	if _, ok := req.First.SettledHandoff(req.Settled); !ok {
		return StageTargetResult{}, trust.ReasonStateInvalid
	}

	stage := req.Stage
	stage.ReadMembers = func() (map[string]update.StageMember, error) {
		return local.ReadClaims(ctx)
	}
	stage.WriteClaim = func(claim update.StageClaim) error {
		return local.WriteStageClaim(ctx, claim)
	}
	stage.StageRecord = func(name string, member update.StageMember, observed update.StageObservation, step update.StageStep) (update.StageMember, error) {
		return recordStageStep(ctx, local, name, member, observed, step)
	}

	generation, err := session.StageUpdate(stage)
	result := StageTargetResult{Generation: generation}
	if err != nil {
		return result, err
	}
	current, err := session.Observe()
	if err != nil {
		return result, err
	}
	if _, result.AlreadyStaged = current.Journal.Generations[generation.Name]; result.AlreadyStaged {
		return result, nil
	}
	result.Publication, err = session.PublishStage(current, req.Anchor, stage.ReadMembers)
	return result, err
}
