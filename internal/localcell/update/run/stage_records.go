// Package run drives the local update workflow.
package run

import (
	"context"
	"errors"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

var errStageRecordStep = errors.New("update staging record step refused")

// recordStageStep performs the record effect selected by the staging sweep.
//
//nolint:unused // The staging caller is Linux-only.
func recordStageStep(ctx context.Context, local port.Local, name string, member update.StageMember, observation update.StageObservation, step update.StageStep) (update.StageMember, error) {
	switch step {
	case update.StageSettle:
		return local.SettleStageTicket(ctx, name)
	case update.StageIssue:
		return update.StageMember{}, local.IssueStageTicket(ctx, member.Claims, observation)
	case update.StageSweep:
		return update.StageMember{}, local.SweepStageRecord(ctx, name, observation)
	case update.StageConsume, update.StageRetire:
		if member.Ticket != nil {
			return update.StageMember{}, local.AdvanceStageTicket(ctx, member.Ticket.ID, observation)
		}
		if step == update.StageConsume && len(member.Claims) == 1 {
			return update.StageMember{}, local.ConsumeStageClaim(ctx, member.Claims[0], observation)
		}
	}
	return update.StageMember{}, errStageRecordStep
}
