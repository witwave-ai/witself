package localcell

import (
	"context"
	"os"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

func (s *updateCommandScope) forwardCommandUpdate(ctx context.Context, subject port.Subject, given update.NextFacts, shortage port.Shortage,
	judge func(port.Switch) (update.HandoffSelection, error)) (port.Forwarded, error) {
	if judge == nil {
		return port.Forwarded{}, errUpdateStoreScope
	}
	var forwarded port.Forwarded
	err := s.withCommandRead(ctx, func() error {
		var err error
		forwarded, err = s.finishCommandForward(ctx, subject, given, shortage, judge, processCensusProc{})
		return err
	})
	if err != nil {
		return port.Forwarded{}, err
	}
	return forwarded, nil
}

// finishCommandForward takes at most the one step that NextUpdateStep names
// between the definitive commit and complete event 18.
//   - The commit stands and is read again in each call. Nothing here asks the
//     gate, the health evidence or the time limit of the work. There is no second
//     commit, no abort and no way back to the old release.
//   - Any later holder goes on from what stands. Beside complete 16 it writes
//     event 17, and it uses an orphan proof or proposal again.
//   - A commit whose publication was not proved marks the pair, and then every
//     member of the port refuses. A new holder settles the journal first.
//   - Host and command take the same steps. Only the judge tells them apart, at
//     the names behind event 18.
//   - A lost selected database and a fourth arrangement hold, and a departure
//     without its proof is unfinished. Both come back without an effect.
func (s *updateCommandScope) finishCommandForward(ctx context.Context, named port.Subject, given update.NextFacts, shortage port.Shortage,
	judge func(port.Switch) (update.HandoffSelection, error), census processCensusReader) (port.Forwarded, error) {
	if given.Asker == update.NextCommand && s.store.heldByStartingHost() {
		return port.Forwarded{}, errUpdateStartingHost
	}
	physical, err := s.observeCommandPhysical(ctx, named, given.Selection, shortage, census)
	if err != nil {
		return port.Forwarded{}, err
	}
	facts := physical.Facts
	facts.Selection, facts.Admission = given.Selection, given.Admission
	facts.Entry, facts.Binding, facts.Asker = given.Entry, given.Binding, given.Asker
	forwarded := port.Forwarded{Cause: physical.Cause}
	forwarded.Step, forwarded.Reason = update.NextUpdateStep(facts)
	arm := updateForwardArm(forwarded.Step, given.Selection)
	if arm == update.NextUnfinished {
		return forwarded, nil
	}
	if physical.Short {
		forwarded.Shortage, forwarded.Held = shortage, true
		return forwarded, nil
	}
	// The one place that asks for room. LC-L2-FORWARDROOM1 fills it, for the
	// ticket too. Until then each arm takes its step without the question.
	room := func(context.Context) error { return nil }

	opening, err := s.store.cell.readUpdateOpening(ctx, s.store, s.opening)
	if err != nil {
		return port.Forwarded{}, err
	}
	if err := ctx.Err(); err != nil {
		return port.Forwarded{}, err
	}
	ctx = updateOperation(ctx)
	key := opening.subject.key
	read := func(ctx context.Context) (updateTxnSelection, error) {
		return s.readCommandSelection(ctx, named, opening.prep, judge)
	}
	switch arm {
	case update.NextAppendCommit:
		err = s.store.continueUpdateProgress(ctx, key, 17, nil, commandEvidence(named, judge), nil)
	case update.NextEndRestricted, update.NextEndPrivatePG:
		_, err = s.departCommandPostgres(ctx, key, read, arm == update.NextEndRestricted)
	case update.NextRestoreSettings:
		var stopped updatePGStopResult
		if stopped, err = s.departCommandPostgres(ctx, key, read, false); err == nil {
			err = s.store.settleUpdateCustody(ctx, key, stopped)
		}
	case update.NextPublishTicket:
		var stopped updatePGStopResult
		if stopped, err = s.departCommandPostgres(ctx, key, read, false); err == nil {
			postgresql, server, worker := s.keptTargetVersions()
			_, err = s.store.prepareUpdateMoveTicket(ctx, key, stopped.allGone, [3]string{postgresql, server, worker}, room)
		}
	case update.NextMoveSource:
		receipt, landErr := s.store.landUpdateOperation(ctx, key, func() (updateTxnSelection, error) { return read(ctx) }, updateLandHooks{})
		if err = landErr; err == nil {
			s.mu.Lock()
			s.landing = receipt
			s.mu.Unlock()
		}
	case update.NextAppendLanding:
		s.mu.Lock()
		receipt := s.landing
		s.mu.Unlock()
		err = s.store.continueUpdateProgress(ctx, key, 18, nil, commandEvidence(named, judge), receipt)
	}
	if err != nil {
		return port.Forwarded{}, err
	}
	forwarded.Changed = true
	return forwarded, nil
}

// updateForwardArm names the arm that serves an answer, or NextUnfinished for
// none. One arm lands both moves and both publications from any arrangement.
// Three of these answers also come on the way of an abort, which has its own steps.
func updateForwardArm(step update.NextStep, selection update.NextSelection) update.NextStep {
	if selection != update.NextCommit {
		return update.NextUnfinished
	}
	switch step {
	case update.NextAppendCommit, update.NextEndRestricted, update.NextEndPrivatePG,
		update.NextRestoreSettings, update.NextPublishTicket, update.NextAppendLanding:
		return step
	case update.NextMoveSource, update.NextSyncSource, update.NextMoveCandidate, update.NextSyncCandidate,
		update.NextPublishManifest, update.NextAdvanceReference, update.NextSyncReference:
		return update.NextMoveSource
	}
	return update.NextUnfinished
}

// departCommandPostgres proves the departure for this very call. Nobody keeps
// the result, and no holder has a launch of its own to hand in here.
func (s *updateCommandScope) departCommandPostgres(ctx context.Context, key updateTxnKey,
	read func(context.Context) (updateTxnSelection, error), restrictedOnly bool) (updatePGStopResult, error) {
	var stopped updatePGStopResult
	err := s.store.withUpdateForwardPG(ctx, key, read, func(_ *os.File, in updatePGDepartureInput, _ update.SQLEvidence) error {
		in.restrictedOnly = restrictedOnly
		result, err := s.store.departUpdatePostgres(ctx, in, nil, nil)
		stopped = result.stopped
		return err
	})
	return stopped, err
}

func (s *updateCommandScope) readCommandSelection(ctx context.Context, subject port.Subject, prep updatePreparation,
	judge func(port.Switch) (update.HandoffSelection, error)) (updateTxnSelection, error) {
	_, seen, err := s.store.readUpdateTicketProgress(ctx, prep)
	if err != nil {
		return updateTxnSelection{}, err
	}
	return s.store.selectCommandSwitch(ctx, subject, seen, judge)
}

// commandEvidence judges the image twice. The second answer comes from a new
// judgment directly before the writing and never from the first one.
func commandEvidence(subject port.Subject, judge func(port.Switch) (update.HandoffSelection, error)) updateEvidenceReader {
	var image port.Switch
	return updateEvidenceReader{
		selection: func(_ context.Context, _ int, input updatePreparationInput, seen updateProgressObservation) update.HandoffSelection {
			var selection update.HandoffSelection
			image, selection, _ = judgeCommandSwitch(subject, input, seen, judge)
			return selection
		},
		revision: func(context.Context) (uint64, bool) {
			selection, err := judge(image)
			return selection.Revision, err == nil
		},
	}
}
