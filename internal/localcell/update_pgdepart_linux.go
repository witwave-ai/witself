package localcell

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"reflect"
	"slices"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

// The caller supplies a target record already related to event 16.
type updatePGDepartureTarget struct {
	key               updateTxnKey
	candidate, digest string
}

type updatePGDepartureInput struct {
	prep          updatePreparation
	plan          updatePlan
	subject       updateTxnSubject
	progress      updateProgressObservation
	log           updateLog
	readSelection func(context.Context) (updateTxnSelection, error)
	observer      updateTxnObserver
	attempts      updateAttemptFacts
	source        updateRecoverySource
	target        updatePGDepartureTarget
}

type updatePGDepartureView struct {
	reason            updateExitReason
	journal           updateTxnProjection
	abort             updateAbortDecision
	source, candidate updateDisposalIdentity
}

// This direction is usable only under the acquisition that admitted it.
type updatePGDeparture struct {
	store     updateStore
	operation context.Context
	input     updatePGDepartureInput
	scope     updatePermitScope
	reason    updateExitReason
	expected  []updateExitExpectation
	view      updatePGDepartureView
}

func (s updateStore) checkUpdatePGDeparture(ctx context.Context, in updatePGDepartureInput) (updatePGDeparture, error) {
	if err := ctx.Err(); err != nil {
		return updatePGDeparture{}, err
	}
	ctx = updateOperation(ctx)
	scanned, ok := updateTxnScan(in.subject, in.progress.progress)
	if !ok || in.progress.preparation == nil || !reflect.DeepEqual(*in.progress.preparation, in.prep) ||
		in.readSelection == nil || in.source.location != updateRecoveryAtRoot || in.attempts.processes == nil {
		return updatePGDeparture{}, errUpdateProgress
	}
	expected, _, ok := updateAttemptExpectations(in.progress, scanned.head.revision)
	if !ok {
		return updatePGDeparture{}, errUpdateProgress
	}
	for _, attempt := range slices.Sorted(maps.Keys(in.attempts.attempts)) {
		p := in.attempts.attempts[attempt]
		if p.State != updatePermitNone {
			expected = append(expected, updateExitExpectation{attempt, p.Intent.Role, p.State})
		}
	}
	d := updatePGDeparture{store: s, operation: ctx, input: in, expected: expected,
		scope: updatePermitScope{in.subject.key.installation, in.subject.key.operation, in.subject.key.generation, in.prep.Data}}
	err := s.withUpdateOperation(ctx, in.subject.key, func(parent *os.File, prep updatePreparation) error {
		view, err := d.readUpdatePGDeparture(ctx, parent, prep)
		if err != nil {
			return err
		}
		if view.reason == updateExitAbort {
			check := func() bool {
				seen, err := d.readUpdatePGDeparture(ctx, parent, prep)
				return err == nil && seen == view
			}
			if err := s.syncUpdateDisposalRecord(ctx, parent, updateAbortName, view.abort, check); err != nil {
				return err
			}
		}
		d.view, d.reason = view, view.reason
		return nil
	})
	if err != nil {
		return updatePGDeparture{}, err
	}
	return d, nil
}

func (d updatePGDeparture) recheckUpdatePGDeparture(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.operation == nil || !validUpdateExitReason(d.reason) {
		return errUpdateStoreScope
	}
	ctx = d.operation
	return d.store.withUpdateOperation(ctx, d.input.subject.key, func(parent *os.File, prep updatePreparation) error {
		seen, err := d.readUpdatePGDeparture(ctx, parent, prep)
		if err != nil || seen != d.view {
			return errUpdateStoreRecord
		}
		return nil
	})
}

func (d updatePGDeparture) readUpdatePGDeparture(ctx context.Context, parent *os.File, prep updatePreparation) (view updatePGDepartureView, err error) {
	s, in := d.store, d.input
	seen, err := d.readUpdatePGDepartureProgress(ctx, parent, prep)
	if err != nil {
		return view, err
	}
	scanned, ok := updateTxnScan(in.subject, in.progress.progress)
	if !ok {
		return view, errUpdateProgress
	}
	minima, _, ok := updateAttemptExpectations(seen, scanned.head.revision)
	if !ok || len(minima) > len(d.expected) || !slices.Equal(minima, d.expected[:len(minima)]) {
		return view, errUpdateProgress
	}
	selection, err := in.readSelection(ctx)
	if err != nil {
		return view, err
	}
	selected := updateTxnSelect(in.plan.updatePlanIntent(prep), scanned, selection, in.observer)
	if selected != updateTxnCommitSelected && (seen.replay.number == 17 || seen.proposed.link.revision == 17) {
		return view, errUpdateProgress
	}
	// A later holder proves departure again beside a begun or completed disposal.
	abort, _, _, err := s.readUpdateDisposalRecords(ctx, parent, prep)
	if err != nil {
		return view, errUpdateStoreRecord
	}
	retained, err := statUpdateDisposal(parent, "source/pg")
	source, sourceErr := statUpdateDisposal(s.hold.directories[0], "pg")
	if err != nil || retained.Ino != 0 || sourceErr != nil || source.Mode != unix.S_IFDIR|0o700 || source.Uid != uint32(os.Geteuid()) {
		return view, errUpdateLandIdentity
	}
	view.journal, view.abort, view.source = selection.journal, abort, updateDisposalID(source)
	switch selected {
	case updateTxnSourceSelected:
		want := updateAbortFailedStep
		if selection.journal.rows.target.state == updateTxnRowFaulted {
			want = updateAbortDiscardConsent
		}
		if abort == (updateAbortDecision{}) || abort.Revision != selection.journal.revision || abort.Reason != want {
			return updatePGDepartureView{}, errUpdateRecoverySelection
		}
		view.reason = updateExitAbort
	case updateTxnCommitSelected:
		if scanned.head.revision != 17 {
			return updatePGDepartureView{}, errUpdateRecoverySelection
		}
		if in.source.candidate != updateRecoveryAtCopy || seen.replay.number == 18 || seen.proposed.link.revision == 18 {
			return updatePGDepartureView{}, errUpdateProgress
		}
		evidence := in.progress.evidence
		if evidence == nil || evidence[16].Commit == nil || evidence[15].Health == nil {
			return updatePGDepartureView{}, errUpdateProgress
		}
		if in.target.key != in.subject.key || in.target.candidate != prep.Data || in.target.digest != evidence[15].Health.SQLTarget {
			return updatePGDepartureView{}, errUpdateProgress
		}
		commit := evidence[16].Commit
		if commit.JournalRevision != selection.journal.revision || commit.Binding != selection.journal.rows.target.binding || commit.Receipt != selection.receipt {
			return updatePGDepartureView{}, errUpdateProgress
		}
		if !reflect.DeepEqual(seen.evidence[16].Commit, commit) || seen.evidence[15].Health.SQLTarget != evidence[15].Health.SQLTarget {
			return updatePGDepartureView{}, errUpdateProgress
		}
		move, err := statUpdateDisposal(parent, updateMoveTicketName)
		if err != nil || move.Ino != 0 {
			return updatePGDepartureView{}, errUpdateTicketUnreadable
		}
		candidate, candidateErr := statUpdateDisposal(parent, "copy/pg")
		if candidateErr != nil || candidate.Mode != unix.S_IFDIR|0o700 || candidate.Uid != uint32(os.Geteuid()) ||
			view.source == updateDisposalID(candidate) {
			return updatePGDepartureView{}, errUpdateLandIdentity
		}
		view.reason, view.candidate = updateExitCommit, updateDisposalID(candidate)
	default:
		return updatePGDepartureView{}, errUpdateRecoverySelection
	}
	permits, err := readUpdatePermits(ctx, s.scope.Root, d.scope)
	if err != nil {
		return updatePGDepartureView{}, err
	}
	for _, permit := range permits {
		if permit.State == updatePermitInvalid {
			return updatePGDepartureView{}, errUpdateStoreRecord
		}
	}
	if _, ok := compareUpdateExitExpectations(permits, d.expected); !ok || !d.updatePGDepartureHeld(ctx) {
		return updatePGDepartureView{}, errUpdateStoreRecord
	}
	return view, nil
}

func (d updatePGDeparture) readUpdatePGDepartureProgress(ctx context.Context, parent *os.File, prep updatePreparation) (updateProgressObservation, error) {
	s, in := d.store, d.input
	if !d.updatePGDepartureHeld(ctx) || !reflect.DeepEqual(prep, in.prep) {
		return updateProgressObservation{}, errUpdateStoreScope
	}
	dir := s.cell.path("journal", "updates", prep.OperationID)
	stored, plan, err := s.readUpdatePreparationSet(ctx, dir)
	intent := plan.updatePlanIntent(prep)
	if err != nil || !reflect.DeepEqual(stored, prep) || !reflect.DeepEqual(plan, in.plan) ||
		!updateTxnSameSubject(in.subject, updateTxnSubject{intent.id, intent.key, prep.updateTxnOwner()}) || !sameUpdatePGDir(parent, dir) {
		return updateProgressObservation{}, errUpdateStoreRecord
	}
	fence, err := readUpdateStoreBytes(ctx, s.cell.path("journal", "maintenance.json"))
	if err != nil || !bytes.Equal(fence, updateMaintenanceBytes(prep.Fence)) {
		return updateProgressObservation{}, errUpdateColdMaintenance
	}
	log, err := s.cell.readUpdateLog(ctx)
	if log.updateComplete {
		return updateProgressObservation{}, errUpdatePartialState
	}
	if err != nil || log.tornTail || !s.cell.sameUpdateEvidenceLog(in.log, log) {
		return updateProgressObservation{}, errUpdateProgress
	}
	terminal, err := statUpdateDisposal(parent, "terminal.json")
	if err != nil || terminal.Ino != 0 {
		return updateProgressObservation{}, errUpdatePartialState
	}
	seen, err := s.cell.observeUpdateProgress(ctx, log, in.subject)
	if err != nil || seen.progress.head != in.progress.progress.head || seen.progress.entries != in.progress.progress.entries {
		return updateProgressObservation{}, errUpdateProgress
	}
	return seen, nil
}

func (d updatePGDeparture) updatePGDepartureHeld(ctx context.Context) bool {
	s := d.store
	return s.cold != nil && updateProcessHolds(ctx, s) && !s.hold.PublicationUnproved()
}

type updatePGDepartureResult struct {
	restricted    updateExitResult
	stopped       updatePGStopResult
	last          updatePermitObservation
	final         update.SQLEvidence
	needsRecovery bool
}

// departUpdatePostgres ends only the processes authorized by this open update.
// A successful commit-side result carries the evidence for the next step.
func (s updateStore) departUpdatePostgres(ctx context.Context, in updatePGDepartureInput,
	retained *updateLaunchedProcess, incarnation *updatePGIncarnation) (result updatePGDepartureResult, err error) {
	if err := ctx.Err(); err != nil {
		return result, err
	}
	ctx = updateOperation(ctx)
	d, err := s.checkUpdatePGDeparture(ctx, in)
	if err != nil {
		return result, err
	}
	result.restricted = s.proveUpdateRestrictedExit(ctx, d.scope, d.reason, d.expected)
	if !result.restricted.restrictedGone {
		return result, errUpdateProcess
	}
	facts, err := d.readUpdatePGDepartureAttempts(ctx)
	if err != nil {
		return result, err
	}
	var final updateExitFinalCheck
	if d.reason == updateExitCommit {
		final = func(ctx context.Context, intent updatePermitIntent, binding updatePermitBinding) bool {
			return d.checkUpdatePGDepartureFinal(ctx, facts, retained, incarnation, intent, binding)
		}
	}
	result.stopped = s.stopUpdatePostgres(ctx, d.scope, d.reason, d.expected, final)
	if result.stopped.restrictedGone {
		// A declined live callback is neither a stopped result nor permission
		// to retry a live process. Prove departure afresh if it has since died.
		switch {
		case d.reason == updateExitCommit && result.stopped.state == updateExitNeedsFinalEvidence:
			seen, err := d.readUpdatePGDepartureAttempts(ctx)
			if err != nil {
				return result, err
			}
			if seen.state != updateAttemptDeparted || seen.processes[result.stopped.attempt] != updateExitDeparted || !maps.Equal(seen.attempts, facts.attempts) {
				return result, errUpdateSQL
			}
			result.stopped = s.stopUpdatePostgres(ctx, d.scope, d.reason, d.expected, final)
		case d.reason == updateExitAbort && result.stopped.state == updateExitStillThere:
			seen, err := d.readUpdatePGDepartureAttempts(ctx)
			if err != nil {
				return result, err
			}
			if seen.state != updateAttemptPostgresLive || seen.attempt != result.stopped.attempt || !maps.Equal(seen.attempts, facts.attempts) {
				return result, errUpdateProcess
			}
			result.stopped = s.hardAbortUpdatePostgres(ctx, d.scope, d.expected)
		}
	}
	return d.finishUpdatePGDeparture(ctx, result, facts)
}

func (d updatePGDeparture) readUpdatePGDepartureAttempts(ctx context.Context) (updateAttemptFacts, error) {
	if err := d.recheckUpdatePGDeparture(ctx); err != nil {
		return updateAttemptFacts{}, err
	}
	facts, err := d.store.readUpdateAttempts(ctx, d.input.subject, d.input.progress, d.reason == updateExitCommit)
	if err != nil {
		return updateAttemptFacts{}, err
	}
	if _, ok := compareUpdateExitExpectations(facts.attempts, d.expected); !ok || !d.updatePGDepartureHeld(ctx) {
		return updateAttemptFacts{}, errUpdateStoreRecord
	}
	return facts, nil
}

func (d updatePGDeparture) checkUpdatePGDepartureFinal(ctx context.Context, facts updateAttemptFacts,
	retained *updateLaunchedProcess, incarnation *updatePGIncarnation, intent updatePermitIntent, binding updatePermitBinding) bool {
	last := facts.lastPG
	if d.reason != updateExitCommit || last.State != updatePermitPermitted || last.Intent.Scope != d.scope ||
		last.Intent != intent || last.Binding != binding || d.recheckUpdatePGDeparture(ctx) != nil {
		return false
	}
	s, in := d.store, d.input
	origin, permitted := s.updatePrivatePGOrigin(ctx, in.subject, in.progress, facts, retained)
	if permitted != last || origin != update.NextExact && origin != update.NextAbsent {
		return false
	}
	final, err := d.readUpdatePGDepartureFinal(ctx, last)
	if err != nil {
		return false
	}
	if origin == update.NextAbsent {
		return true
	}
	return retained != nil && incarnation != nil && retained.Attempt == last.Intent.Attempt && final.Final &&
		s.checkUpdateSQLShutdown(ctx, d.scope, *retained, *incarnation) == nil && d.updatePGDepartureHeld(ctx)
}

func (d updatePGDeparture) readUpdatePGDepartureFinal(ctx context.Context, last updatePermitObservation) (update.SQLEvidence, error) {
	final, err := d.store.readUpdateFinalSQL(ctx, d.input.subject.key, last.Intent.Attempt)
	if !d.updatePGDepartureHeld(ctx) {
		return update.SQLEvidence{}, errUpdateStoreScope
	}
	if errors.Is(err, os.ErrNotExist) {
		return update.SQLEvidence{}, nil
	}
	if err != nil || final.Previous != d.input.target.digest || final.Candidate != d.scope.Candidate ||
		final.Start.PID != last.Binding.PID || final.Start.Birth != last.Binding.Identity {
		return update.SQLEvidence{}, errUpdateSQL
	}
	return final, nil
}

func (d updatePGDeparture) finishUpdatePGDeparture(ctx context.Context, result updatePGDepartureResult,
	facts updateAttemptFacts) (updatePGDepartureResult, error) {
	gone := result.stopped.allGone
	if gone == nil || gone.hold != d.store.hold || gone.scope != d.scope || gone.reason != d.reason ||
		!maps.Equal(gone.permits, facts.attempts) || !d.updatePGDepartureHeld(ctx) {
		return result, errUpdateProcess
	}
	if d.reason == updateExitAbort {
		return result, nil
	}
	last := gone.lastPG
	if last.State != updatePermitPermitted || last != facts.lastPG || last.Intent.Scope != d.scope ||
		(result.stopped.state != updatePGStopDirty && result.stopped.state != updatePGStopClean) {
		return result, errUpdatePGForeign
	}
	if err := d.recheckUpdatePGDeparture(ctx); err != nil {
		return result, err
	}
	final, err := d.readUpdatePGDepartureFinal(ctx, last)
	if err != nil {
		return result, err
	}
	permits, err := readUpdatePermits(ctx, d.store.scope.Root, d.scope)
	if err != nil || !maps.Equal(permits, gone.permits) || !d.updatePGDepartureHeld(ctx) {
		return result, errUpdateStoreRecord
	}
	result.last, result.final = last, final
	result.needsRecovery = result.stopped.state == updatePGStopDirty || !final.Final
	return result, nil
}
