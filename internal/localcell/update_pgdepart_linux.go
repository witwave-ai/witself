package localcell

import (
	"bytes"
	"context"
	"maps"
	"os"
	"reflect"
	"slices"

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
		in.readSelection == nil || in.source.location != updateRecoveryAtRoot || in.attempts.attempts == nil {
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
