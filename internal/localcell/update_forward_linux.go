package localcell

import (
	"context"
	"os"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

type updateForwardRoomReader func(context.Context, updateTxnKey, updateForwardRoomWork) (updateBudgetShortage, error)

type updateForwardRoomWork struct {
	step                update.NextStep
	layout              update.NextLayout
	manifest, reference update.NextVersion
}

type updateForwardReadings struct {
	census   processCensusReader
	ticket   updateForwardRoomReader
	shortage updateForwardRoomReader
}

func (s *updateCommandScope) forwardCommandUpdate(ctx context.Context, subject port.Subject, given update.NextFacts, shortage port.Shortage,
	judge func(port.Switch) (update.HandoffSelection, error)) (port.Forwarded, error) {
	if judge == nil {
		return port.Forwarded{}, errUpdateStoreScope
	}
	var forwarded port.Forwarded
	err := s.withCommandRead(ctx, func() error {
		var err error
		read := updateForwardReadings{census: processCensusProc{}, ticket: s.store.readUpdateForwardBudgetRoom, shortage: s.store.readUpdateForwardBudgetRoom}
		forwarded, err = s.finishCommandForward(ctx, subject, given, shortage, judge, read)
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
	judge func(port.Switch) (update.HandoffSelection, error), readings updateForwardReadings) (port.Forwarded, error) {
	if given.Asker == update.NextCommand && s.store.heldByStartingHost() {
		return port.Forwarded{}, errUpdateStartingHost
	}
	physical, err := s.observeCommandPhysical(ctx, named, given.Selection, shortage, readings.census)
	if err != nil {
		return port.Forwarded{}, err
	}
	facts := physical.Facts
	facts.Selection, facts.Admission = given.Selection, given.Admission
	facts.Entry, facts.Binding, facts.Asker = given.Entry, given.Binding, given.Asker
	forwarded := port.Forwarded{Cause: physical.Cause}
	forwarded.Step, forwarded.Reason = update.NextUpdateStep(facts)
	arm := updateForwardArm(forwarded.Step, given.Selection)
	if arm == update.NextUnfinished || arm == update.NextRecoverCandidate && s.recoveryStarted {
		return forwarded, nil
	}
	if physical.Short {
		forwarded.Shortage, forwarded.Held = shortage, true
		return forwarded, nil
	}
	work := updateForwardRoomWork{forwarded.Step, facts.Layout, facts.Manifest, facts.Reference}
	if arm == update.NextAppendCommit {
		forwarded.Shortage, err = s.appendCommandSwitchCommit(ctx, named, judge, readings.shortage)
		if err != nil {
			return port.Forwarded{}, err
		}
		forwarded.Changed = forwarded.Shortage == (port.Shortage{})
		return forwarded, nil
	}
	switch arm {
	case update.NextPersistSQL, update.NextRecoverCandidate, update.NextMoveSource, update.NextAppendLanding:
		key := updateTxnKey{s.store.scope.InstallationID, named.ID, named.Generation}
		forwarded.Shortage, err = s.readCommandForwardRoom(ctx, key, work, readings.shortage)
		if err != nil {
			return port.Forwarded{}, err
		}
		if forwarded.Shortage != (port.Shortage{}) {
			return forwarded, nil
		}
	}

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
	case update.NextEndRestricted, update.NextEndPrivatePG:
		_, err = s.departCommandPostgres(ctx, key, read, arm == update.NextEndRestricted)
	case update.NextPersistSQL:
		candidate := s.candidate
		err = s.store.persistUpdateForwardSQL(ctx, key, read, candidate.start, candidate.process, candidate.incarnation)
	case update.NextRecoverCandidate:
		var stopped updatePGStopResult
		if stopped, err = s.departCommandPostgres(ctx, key, read, false); err == nil {
			s.recoveryStarted = true
			start, process, incarnation, recoverErr := s.store.recoverUpdateForwardPG(ctx, key, read, stopped)
			s.closeCommandCandidate()
			s.candidate = updateCommandCandidate{start: start, process: process, incarnation: incarnation}
			if recoverErr == errUpdateForwardStarts {
				forwarded.Cause, forwarded.Held = recoverErr, true
				return forwarded, nil
			}
			err = recoverErr
		}
	case update.NextRestoreSettings:
		var stopped updatePGStopResult
		if stopped, err = s.departCommandPostgres(ctx, key, read, false); err == nil {
			err = s.store.settleUpdateCustody(ctx, key, stopped)
		}
	case update.NextPublishTicket:
		var stopped updatePGStopResult
		if stopped, err = s.departCommandPostgres(ctx, key, read, false); err == nil {
			postgresql, server, worker := s.keptTargetVersions()
			room := func(ctx context.Context) error {
				missing, err := s.readCommandForwardRoom(ctx, key, work, readings.ticket)
				if err == nil && missing != (port.Shortage{}) {
					return errUpdateTicketRoom
				}
				return err
			}
			_, err = s.store.prepareUpdateMoveTicket(ctx, key, stopped.allGone, [3]string{postgresql, server, worker}, room)
		}
		if err == errUpdateTicketRoom {
			forwarded.Cause = err
			forwarded.Shortage, err = s.readCommandForwardRoom(ctx, key, work, readings.shortage)
			if err != nil {
				return port.Forwarded{}, err
			}
			return forwarded, nil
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
	case update.NextReleaseReserve:
		// The reserve rule masks the pending step. Use the same facts to
		// recover its demand without using that answer to perform an effect.
		facts.Reserve = update.NextExact
		work.step, _ = update.NextUpdateStep(facts)
		return s.releaseCommandForwardRoom(ctx, key, work, readings.shortage, forwarded)
	}
	if err != nil {
		return port.Forwarded{}, err
	}
	forwarded.Changed = true
	return forwarded, nil
}

// appendCommandSwitchCommit shares the event 17 path between the original
// switch callback and a later holder. Both callers hold the command reading.
func (s *updateCommandScope) appendCommandSwitchCommit(ctx context.Context, named port.Subject,
	judge func(port.Switch) (update.HandoffSelection, error), read updateForwardRoomReader) (port.Shortage, error) {
	key := updateTxnKey{s.store.scope.InstallationID, named.ID, named.Generation}
	shortage, err := s.readCommandForwardRoom(ctx, key, updateForwardRoomWork{step: update.NextAppendCommit}, read)
	if err != nil || shortage != (port.Shortage{}) {
		return shortage, err
	}
	opening, err := s.store.cell.readUpdateOpening(ctx, s.store, s.opening)
	if err != nil {
		return port.Shortage{}, err
	}
	if err := ctx.Err(); err != nil {
		return port.Shortage{}, err
	}
	return port.Shortage{}, s.store.continueUpdateProgress(updateOperation(ctx), opening.subject.key, 17, nil, commandEvidence(named, judge), nil)
}

// readCommandForwardRoom runs inside the existing held reading. A nonempty
// working file calls for a full return before measuring the remaining demand.
func (s *updateCommandScope) readCommandForwardRoom(ctx context.Context, key updateTxnKey, work updateForwardRoomWork, read updateForwardRoomReader) (port.Shortage, error) {
	ctx = updateOperation(ctx)
	seen, err := s.store.inspectUpdateReserve(ctx, key)
	if err != nil {
		return port.Shortage{}, err
	}
	if size := seen.files[updateReserveWorkingName]; size != 0 {
		return port.Shortage{Bytes: size}, nil
	}
	missing, err := read(ctx, key, work)
	return port.Shortage(missing), err
}

func (s *updateCommandScope) releaseCommandForwardRoom(ctx context.Context, key updateTxnKey, work updateForwardRoomWork,
	read updateForwardRoomReader, forwarded port.Forwarded) (port.Forwarded, error) {
	seen, err := s.store.readUpdateReserve(ctx, key)
	if err != nil {
		return port.Forwarded{}, err
	}
	if seen.files[updateReserveWorkingName] != 0 {
		if err := s.store.shrinkUpdateReserve(ctx, key, seen.record.WorkingBytes); err != nil {
			return port.Forwarded{}, err
		}
		forwarded.Changed = true
	}
	missing, err := s.readCommandForwardRoom(ctx, key, work, read)
	if err != nil {
		return port.Forwarded{}, err
	}
	if missing == (port.Shortage{}) {
		return forwarded, nil
	}
	if err := s.store.releaseUpdateReserve(ctx, key, updateReserveForward, missing.Bytes, missing.Inodes); err != nil {
		if err == errUpdateReserveInsufficient {
			forwarded.Shortage, forwarded.Held = missing, true
			return forwarded, nil
		}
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
	case update.NextAppendCommit, update.NextEndRestricted, update.NextPersistSQL, update.NextEndPrivatePG, update.NextRecoverCandidate,
		update.NextRestoreSettings, update.NextPublishTicket, update.NextAppendLanding, update.NextReleaseReserve:
		return step
	case update.NextMoveSource, update.NextSyncSource, update.NextMoveCandidate, update.NextSyncCandidate,
		update.NextPublishManifest, update.NextAdvanceReference, update.NextSyncReference:
		return update.NextMoveSource
	}
	return update.NextUnfinished
}

// departCommandPostgres proves the departure for this very call, with the
// retained process and incarnation when this holder launched the server.
func (s *updateCommandScope) departCommandPostgres(ctx context.Context, key updateTxnKey,
	read func(context.Context) (updateTxnSelection, error), restrictedOnly bool) (updatePGStopResult, error) {
	candidate := s.candidate
	var stopped updatePGStopResult
	err := s.store.withUpdateForwardPG(ctx, key, read, func(_ *os.File, in updatePGDepartureInput, _ update.SQLEvidence) error {
		in.restrictedOnly = restrictedOnly
		result, err := s.store.departUpdatePostgres(ctx, in, &candidate.process, &candidate.incarnation)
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
