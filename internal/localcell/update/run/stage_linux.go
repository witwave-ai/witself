package run

import (
	"context"
	"errors"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

var (
	errStageAnchor   = errors.New("update target anchor unavailable")
	errStageUnproved = errors.New("update staging unproved")
)

// StageCandidate stages the target, records the completed copy and stage, then
// checks migration room and the cold source. Any error prevents candidate
// startup and migration, even when the result shows a proved S.
//
// The caller takes the outer holds on WORK, checks WORK before entering each
// session, and opens both sessions on OPERATION. Idle names, the trust advance,
// S, I and C of one update use one WithUpdateSession callback. SettleHandoff
// precedes the first publication, which advances trust. A second callback under
// a pair that has published can observe the handoff journal but cannot write it.
// This function checks WORK between its steps so an interrupt stops the next one.
func StageCandidate(work context.Context, session trust.UpdateSession, local port.Local, req StageTargetRequest) (StageTargetResult, error) {
	if err := work.Err(); err != nil {
		return StageTargetResult{}, err
	}
	selection, err := session.ReadUpdateSelection(req.First)
	if err != nil {
		return StageTargetResult{}, err
	}
	if selection.TargetAnchor == nil {
		return StageTargetResult{}, errStageAnchor
	}
	req.Anchor = *selection.TargetAnchor
	req.Stage.CheckRoom = func() error {
		if err := work.Err(); err != nil {
			return err
		}
		claims, err := local.ReadClaims(work)
		if err != nil {
			return err
		}
		return local.CheckSweptRoom(work, func(ctx context.Context, unit uint64) (uint64, uint64, error) {
			manifest, err := trust.ParseComponentSet(req.Stage.Set.Document)
			if err != nil {
				return 0, 0, err
			}
			bundle := trust.SetBundle{Manifest: manifest, Set: req.Stage.Set, Platform: trust.Platform{
				OS: selection.Generation.OS, Arch: selection.Generation.Arch, Components: req.Stage.Components,
			}}
			generation, err := bundle.GenerationMetadata()
			if err != nil {
				return 0, 0, err
			}
			host, err := trust.HandoffSignedHost(generation)
			if err != nil {
				return 0, 0, err
			}
			// The prospective images need a full-width binding to size the records.
			measured, err := session.MeasureUpdateStage(ctx, req.First, trust.UpdateStageMeasurementRequest{
				Operation: req.Stage.Operation, Unit: unit, Set: req.Stage.Set, Components: req.Stage.Components,
				Verifier: req.Stage.Verifier, Host: host, Anchor: req.Anchor, Binding: req.Anchor.Document,
				Budget: req.Stage.Budget, Members: claims,
			})
			return measured.TreeBlocks, measured.TreeInodes, err
		})
	}
	if err := work.Err(); err != nil {
		return StageTargetResult{}, err
	}
	result, err := StageTarget(work, session, local, req)
	return finishStage(work, local, result, err)
}

func finishStage(work context.Context, local port.Local, result StageTargetResult, stageErr error) (StageTargetResult, error) {
	if stageErr != nil {
		return result, stageErr
	}
	if !result.AlreadyStaged && result.Publication.Outcome != trust.UpdateSwitchReplaced {
		return result, errStageUnproved
	}
	if err := work.Err(); err != nil {
		return result, err
	}
	if err := local.FinishCopy(work, result.Generation.Name); err != nil {
		return result, err
	}
	if err := work.Err(); err != nil {
		return result, err
	}
	if err := local.CheckMigrationRoom(work); err != nil {
		return result, err
	}
	if err := work.Err(); err != nil {
		return result, err
	}
	return result, local.CheckColdSource(work)
}
