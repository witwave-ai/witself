package run

import (
	"context"
	"errors"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

var errUpdateSwitchUnproved = errors.New("update switch is unproved")

// CommitTargetResult retains the two publication answers and the last gate
// direction, including when the command scope reports an error on return.
type CommitTargetResult struct {
	Intent, Commit  trust.UpdateSwitchResult
	Direction       port.Direction
	Binding         string
	Event17Complete bool
	Shortage        port.Shortage
	ReleaseError    error
}

// CommitTarget publishes the intent and commit through one candidate proof.
// Use the same WithUpdateSession callback as MigrateTarget, with the first
// handoff settlement before the first publication. The caller takes its outer
// holds on work, checks work before each session, and opens WithUpdateSession
// and WithCommandUpdate on operation.
//
//	Direction                    Durable facts and next action
//	GiveUp                       S and at most 16 events. The caller records the abort and proves departure.
//	Hold                         I stands. A person decides what follows.
//	Zero, Intent.Publication.Record set
//	                             Publication is unproved or the gate was already asked. Nobody publishes
//	                             again under this hold. The next holder reads again.
//	Zero, both publications empty
//	                             The round did not run. S and at most 16 events stand. The caller goes on
//	                             with Reconcile in the same session.
//	Forward with 17 complete     C and 17 stand. Release was requested.
//	Forward with 17 unproved     C stands. The lines close without release. The next step rereads, frees
//	                             reserve space if needed, and writes 17 if still incomplete.
//
// After Forward with a nil error, the caller goes on with FinishCommitted. Beside
// an error it goes on with Reconcile(operation, local, session).
// The next holder derives its direction from the records after any cut.
func CommitTarget(work, operation context.Context, session trust.UpdateSession, local port.Local, target string, programs port.Programs) (CommitTargetResult, error) {
	observed, err := session.Observe()
	if err != nil {
		return CommitTargetResult{}, err
	}
	generation, err := trust.LoadGeneration(observed.Root, observed.Activated)
	if err != nil {
		return CommitTargetResult{}, err
	}
	member, err := trust.HandoffSignedHost(generation)
	if err != nil {
		return CommitTargetResult{}, err
	}
	return commitTarget(work, operation, session, local, target, programs, member)
}

func commitTarget(work, operation context.Context, session trust.UpdateSession, local port.Local, target string, programs port.Programs, member trust.HandoffHostMember) (result CommitTargetResult, err error) {
	if err := work.Err(); err != nil {
		return result, err
	}
	var callbackErr error
	err = local.ProveCandidate(work, programs, func(round port.Round) error {
		callbackErr = applySwitchRound(work, operation, session, target, member, round, &result)
		return callbackErr
	})
	if callbackErr != nil {
		return result, callbackErr
	}
	if result.Direction.Forward && errors.Is(err, work.Err()) {
		return result, nil
	}
	return result, err
}

func applySwitchRound(work, operation context.Context, session trust.UpdateSession, target string, member trust.HandoffHostMember, round port.Round, result *CommitTargetResult) error {
	result.Binding = round.Binding
	abandon := func(err error) error {
		result.Direction = round.Abandon()
		return err
	}

	before, err := session.Observe()
	if err != nil {
		return abandon(err)
	}
	source := trust.HandoffPredecessor{Generation: before.Activated, Revision: before.Journal.Generations[before.Activated].Revision}
	if err := round.CheckSource(work); err != nil {
		if ended := work.Err(); ended != nil {
			return abandon(ended)
		}
		return abandon(err)
	}
	if err := session.Revalidate(before.Journal); err != nil {
		return abandon(err)
	}
	if err := work.Err(); err != nil {
		return abandon(err)
	}
	result.Intent = session.PublishActivationIntent(before, source, target, round.Binding, round.Proof(update.SwitchIntent))
	intent := switchPublication(result.Intent)
	result.Direction = round.Resolve(update.SwitchIntent, intent)
	if !intent.Replaced || !result.Direction.Commit {
		if err := result.Intent.Publication.FirstError; err != nil {
			return err
		}
		return errUpdateSwitchUnproved
	}
	result.Commit = session.PublishActivationCommit(result.Intent.After, source, target, round.Binding, round.Proof(update.SwitchCommit))
	commit := switchPublication(result.Commit)
	result.Direction = round.Resolve(update.SwitchCommit, commit)
	if !commit.Replaced || !result.Direction.Forward {
		if err := result.Commit.Publication.FirstError; err != nil {
			return err
		}
		return errUpdateSwitchUnproved
	}

	settled := session.SettleHandoff(result.Commit.After)
	result.Shortage, err = round.AppendCommit(operation, func(seen port.Switch) (update.HandoffSelection, error) {
		return judgeSwitchCommit(result.Commit.After, settled, member, seen)
	})
	if err != nil || result.Shortage != (port.Shortage{}) {
		return err
	}
	result.Event17Complete = true
	result.ReleaseError = round.Release(operation)
	return nil
}

func judgeSwitchCommit(observed trust.UpdateObservation, settled trust.UpdateHandoffSettlement, member trust.HandoffHostMember, seen port.Switch) (update.HandoffSelection, error) {
	journal, ok := observed.SettledHandoff(settled)
	if !ok {
		if settled.FirstError != nil {
			return update.HandoffSelection{}, settled.FirstError
		}
		return update.HandoffSelection{}, errUpdateSwitchUnproved
	}
	compared, predecessor := discardHandoff(seen, journal, observed, member)
	if predecessor.Generation == "" {
		return update.HandoffSelection{}, errUpdateSwitchUnproved
	}
	return compared.Projection(), nil
}

func switchPublication(result trust.UpdateSwitchResult) port.Published {
	switch result.Outcome {
	case trust.UpdateSwitchReplaced:
		return port.Published{Replaced: true}
	case trust.UpdateSwitchNotReplaced:
		return port.Published{NotReplaced: true}
	}
	return port.Published{}
}
