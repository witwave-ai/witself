package localcell

import (
	"context"
	"os"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

func (s *updateCommandScope) readCommandPhysical(ctx context.Context, subject port.Subject, selection update.NextSelection) (port.Physical, error) {
	var physical port.Physical
	err := s.withCommandRead(ctx, func() error {
		var err error
		physical, err = s.observeCommandPhysical(ctx, subject, selection, processCensusProc{})
		return err
	})
	if err != nil {
		return port.Physical{}, err
	}
	return physical, nil
}

func (s *updateCommandScope) observeCommandPhysical(ctx context.Context, subject port.Subject, selection update.NextSelection, census processCensusReader) (port.Physical, error) {
	store := s.store
	cell := store.cell
	opening, err := cell.readUpdateOpening(ctx, store, s.opening)
	if err != nil {
		return port.Physical{}, err
	}
	physical := port.Physical{Facts: update.NextFacts{Mark: opening.Mark}}
	if opening.Mark != update.NextAbsent {
		return physical, nil
	}
	if subject != opening.Subject {
		return port.Physical{}, errUpdatePartialState
	}
	facts := &physical.Facts
	facts.Prefix, facts.Suffix = opening.Prefix, opening.Suffix
	facts.Operation, facts.Fence, facts.Events = opening.Operation, opening.Fence, opening.Events
	if opening.Prefix != update.NextExact {
		return physical, nil
	}
	if opening.Closed {
		facts.Operation, physical.Cause = s.readClosedUpdateDirection(ctx, opening)
	} else {
		if opening.Fence != update.NextFenceExact {
			return physical, nil
		}
		switch selection {
		case update.NextCommit, update.NextUntouched, update.NextPrestaged, update.NextStaged, update.NextDiscarded:
		default:
			return physical, nil
		}
		progress, _, err := cell.settleUpdateProgress(ctx, store.hold, opening.log, opening.subject, s.store)
		if err != nil {
			return port.Physical{}, err
		}
		scan, ok := updateTxnScan(opening.subject, progress.progress)
		if !ok {
			return port.Physical{}, errUpdateProgress
		}
		err = store.withUpdateOperation(ctx, opening.subject.key, func(parent *os.File, prep updatePreparation) error {
			disposal := updateDisposalSession{ctx: ctx, store: *store, parent: parent, prep: prep}
			facts.Abort, facts.Disposal, physical.Cause = disposal.projectUpdateDisposal(nil)
			var err error
			facts.TerminalAbort, facts.TerminalForward, err = disposal.readUpdatePhysicalTerminal(ctx, scan.head)
			if physical.Cause == nil {
				physical.Cause = err
			}
			forward := selection == update.NextCommit
			attempts, err := store.readUpdateAttemptsWith(ctx, opening.subject, progress, forward, census)
			if err != nil {
				if physical.Cause == nil {
					physical.Cause = err
				}
				return nil
			}
			facts.Programs = updatePhysicalPrograms(attempts)
			if forward && facts.Programs == update.NextPrivatePG {
				facts.PGLaunchedHere, _ = store.updatePrivatePGOrigin(ctx, opening.subject, progress, attempts, nil)
			}
			return nil
		})
		if err != nil {
			return port.Physical{}, err
		}
	}
	last, err := cell.readUpdateOpening(ctx, store, s.opening)
	if err != nil {
		return port.Physical{}, err
	}
	if last.Opening != opening.Opening {
		return port.Physical{}, errUpdatePartialState
	}
	return physical, nil
}

func (s *updateCommandScope) readClosedUpdateDirection(ctx context.Context, opening updateOpeningObservation) (update.NextOperation, error) {
	store := s.store
	cell := store.cell
	dir := cell.path("journal", "updates", opening.Subject.ID)
	prep, plan, err := store.readUpdatePreparationSet(ctx, dir)
	if err != nil {
		return "", err
	}
	subject := updateTxnSubject{plan.IntentID, updateTxnKey{store.scope.InstallationID, prep.OperationID, prep.Initial.Counter}, prep.updateTxnOwner()}
	progress, _, err := cell.settleUpdateProgress(ctx, store.hold, opening.log, subject, s.store)
	if err != nil {
		return "", err
	}
	record, _, err := readUpdateTerminal(ctx, cell.path("journal", "updates", prep.OperationID, "terminal.json"), *progress.preparation, progress.progress.head, "")
	if err != nil {
		return "", err
	}
	if record.Direction == updateTerminalCommitted {
		return update.NextClosedForward, nil
	}
	return update.NextClosedAbort, nil
}

func (d *updateDisposalSession) readUpdatePhysicalTerminal(ctx context.Context, head updateTxnLink) (abort, forward update.NextProof, err error) {
	const name = "terminal.json"
	st, err := statUpdateDisposal(d.parent, name)
	if err != nil {
		return 0, 0, err
	}
	if st.Ino == 0 {
		return update.NextAbsent, update.NextAbsent, nil
	}
	path := d.store.cell.path("journal", "updates", d.prep.OperationID, name)
	record, _, err := readUpdateTerminal(ctx, path, d.prep, head, "")
	if err != nil {
		return 0, 0, err
	}
	if record.Direction == updateTerminalCommitted {
		return update.NextAbsent, update.NextExact, nil
	}
	return update.NextExact, update.NextAbsent, nil
}

func updatePhysicalPrograms(facts updateAttemptFacts) update.NextPrograms {
	switch facts.state {
	case updateAttemptNeverLaunched:
		return update.NextNever
	case updateAttemptRestrictedLive:
		if facts.attempts[facts.attempt].Intent.Role == updatePGPermitRole(true) {
			return update.NextRecoveryPending
		}
		return update.NextRestricted
	case updateAttemptPostgresLive:
		return update.NextPrivatePG
	case updateAttemptDeparted:
		return update.NextDeparted
	case updateAttemptUnproved:
		return update.NextDepartureUnproved
	default:
		return ""
	}
}
