package localcell

import (
	"bytes"
	"context"
	"errors"
	"os"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

func (s *updateCommandScope) readCommandPhysical(ctx context.Context, subject port.Subject, selection update.NextSelection, shortage port.Shortage) (port.Physical, error) {
	var physical port.Physical
	err := s.withCommandRead(ctx, func() error {
		var err error
		physical, err = s.observeCommandPhysical(ctx, subject, selection, shortage, processCensusProc{})
		return err
	})
	if err != nil {
		return port.Physical{}, err
	}
	return physical, nil
}

func (s *updateCommandScope) observeCommandPhysical(ctx context.Context, subject port.Subject, selection update.NextSelection, shortage port.Shortage, census processCensusReader) (port.Physical, error) {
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
		facts.Operation, _, _, physical.Cause = s.readClosedUpdateDirection(ctx, opening)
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
			if err == nil {
				facts.Programs = updatePhysicalPrograms(attempts)
				if forward && facts.Programs == update.NextPrivatePG {
					var retained *updateLaunchedProcess
					if s.candidate.process.Handle != nil {
						retained = &s.candidate.process
					}
					facts.PGLaunchedHere, _ = store.updatePrivatePGOrigin(ctx, opening.subject, progress, attempts, retained)
				}
			} else if physical.Cause == nil {
				physical.Cause = err
			}
			disposal.readUpdatePhysicalData(ctx, progress, scan, forward, attempts.lastPG.Intent, s.landedUpdateTicket(), &physical)
			facts.Reserve, physical.Short, err = store.readUpdatePhysicalReserve(ctx, opening.subject.key, parent, prep, shortage)
			if physical.Cause == nil {
				physical.Cause = err
			}
			if !disposal.disposalHeld() {
				return errUpdateStoreScope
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

func (d *updateDisposalSession) readUpdatePhysicalData(ctx context.Context, seen updateProgressObservation, scan updateTxnScanResult, forward bool, lastPG updatePermitIntent, landed string, physical *port.Physical) {
	f := &physical.Facts
	cause := func(err error) {
		if physical.Cause == nil {
			physical.Cause = err
		}
	}
	var ticket updatePhysicalTicket
	var plan updatePlan
	var err error
	if forward {
		ticket, err = d.store.readPhysicalUpdateMoveTicket(ctx, d.parent, seen, scan.head)
		switch {
		case err == nil:
			f.Ticket = update.NextExact
		case errors.Is(err, os.ErrNotExist):
			f.Ticket = update.NextAbsent
		default:
			cause(err)
			if !d.disposalHeld() || ctx.Err() != nil {
				return
			}
			f.Ticket, f.Layout = update.NextOther, update.NextOtherLayout
		}
	}
	if f.Layout == "" {
		_, plan, err = d.store.readUpdatePreparationSet(ctx, d.store.cell.path("journal", "updates", d.prep.OperationID))
		if err == nil {
			f.Layout, err = d.readUpdatePhysicalLayout(ctx, plan.updatePlanIntent(d.prep), scan.head, forward, ticket.digest)
			if f.Layout == update.NextOtherLayout && err == errUpdateTicketUnreadable && f.Ticket == update.NextExact {
				f.Ticket = update.NextOther
			}
		}
		cause(err)
	}
	if f.Layout == "" {
		return
	}
	exact := f.Ticket == update.NextExact
	f.Candidate, err = d.readUpdatePhysicalCandidate(ctx, f.Layout, forward, exact, lastPG)
	cause(err)
	switch {
	case !forward:
		// This update publishes no manifest before landing. Held store
		// checks read the manifest as the current image of the same owner.
		f.Manifest = update.NextOriginal
		f.Reference, f.ReferenceDurable, err = d.readUpdatePhysicalReference(ctx, plan, scan.head.revision == 18)
		cause(err)
	case f.Layout != update.NextOtherLayout:
		f.SQL, err = d.readUpdatePhysicalSQL(ctx, seen, lastPG, exact)
		cause(err)
		f.Settings, err = d.readUpdatePhysicalSettings(ctx)
		cause(err)
		if exact {
			f.Manifest, f.Reference, f.ReferenceDurable, f.LayoutDurable, err = d.readUpdatePhysicalNames(ctx, plan, scan, seen, ticket, f.Layout, landed)
			cause(err)
		}
	}
}

func (d *updateDisposalSession) readUpdatePhysicalLayout(ctx context.Context, intent updateTxnIntent, head updateTxnLink, forward bool, digest string) (update.NextLayout, error) {
	selection := updateTxnSourceSelected
	if forward {
		selection = updateTxnCommitSelected
	}
	op := updateRecoveryOperation{prep: d.prep, intent: intent, head: head, selection: selection}
	seen, err := d.observeUpdateRecoverySource(op, "", digest, false)
	switch err {
	case errUpdateLandIdentity, errUpdateDisposalSource, errUpdateLandOldControlDiffers, errUpdateTicketUnreadable:
		if d.disposalHeld() && ctx.Err() == nil {
			return update.NextOtherLayout, err
		}
	}
	if err != nil {
		return "", err
	}
	switch {
	case !forward && seen.location == updateRecoveryAtRoot, seen.location == updateRecoveryAtRoot && seen.candidate == updateRecoveryAtCopy:
		return update.NextSourceLayout, nil
	case seen.location == updateRecoveryAtSource && seen.candidate == updateRecoveryAtCopy:
		return update.NextFirstMove, nil
	case seen.location == updateRecoveryAtSource && seen.candidate == updateRecoveryAtRoot:
		return update.NextSecondMove, nil
	}
	return "", errUpdateLandIdentity
}

func (d *updateDisposalSession) readUpdatePhysicalCandidate(ctx context.Context, layout update.NextLayout, forward, exact bool, lastPG updatePermitIntent) (update.NextCandidate, error) {
	switch {
	case !forward || layout == update.NextOtherLayout:
		name := "copy/pg"
		if !forward {
			name = "copy"
		}
		st, err := statUpdateDisposal(d.parent, name)
		if err != nil {
			return "", err
		}
		if st.Ino == 0 {
			return update.NextNoCandidate, nil
		}
		return update.NextPartial, nil
	case layout == update.NextSecondMove:
		return update.NextNoCandidate, nil
	case exact:
		return update.NextClean, nil
	case lastPG.Attempt == "":
		return "", nil
	}
	data, err := openUpdatePGDir(int(d.parent.Fd()), "copy/pg")
	if err != nil {
		return "", err
	}
	defer func() { _ = data.Close() }()
	path := d.store.cell.path("journal", "updates", d.prep.OperationID, "copy", "pg")
	switch d.store.readUpdatePostgresStopState(ctx, lastPG, data, path) {
	case updatePGStopClean:
		return update.NextClean, nil
	case updatePGStopDirty:
		return update.NextDirty, nil
	}
	return "", errUpdatePGControl
}

func (d *updateDisposalSession) readUpdatePhysicalSQL(ctx context.Context, seen updateProgressObservation, lastPG updatePermitIntent, exact bool) (update.NextProof, error) {
	switch {
	case exact:
		return update.NextExact, nil
	case lastPG.Attempt == "":
		return 0, nil
	}
	key := updateTxnKey{d.store.scope.InstallationID, d.prep.OperationID, d.prep.Initial.Counter}
	record, err := d.store.readUpdateFinalSQL(ctx, key, lastPG.Attempt)
	switch {
	case err == nil && updateTicketSQLTargetMatches(seen, record.Previous):
		return update.NextExact, nil
	case errors.Is(err, os.ErrNotExist):
		return update.NextAbsent, nil
	case !d.disposalHeld() || ctx.Err() != nil:
		return 0, err
	case err == nil:
		err = errUpdateTicketEvidence
	}
	return update.NextOther, err
}

func (d *updateDisposalSession) readUpdatePhysicalSettings(ctx context.Context) (update.NextProof, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	copyDir, err := openUpdateLandDir(d.parent, "copy")
	if err != nil {
		return 0, err
	}
	defer func() { _ = copyDir.Close() }()
	if absent, err := readUpdateCustody(d.parent, copyDir); err != nil {
		return 0, err
	} else if absent {
		return update.NextExact, nil
	}
	return update.NextPending, nil
}

func (d *updateDisposalSession) readUpdatePhysicalReference(ctx context.Context, plan updatePlan, required bool) (update.NextVersion, update.NextProof, error) {
	ref, err := d.store.currentUpdateReference(ctx, plan.updateReferenceSource(), &d.prep, required)
	switch err {
	case nil:
		if ref.Data == d.prep.Data {
			return update.NextResult, update.NextPending, nil
		}
		return update.NextOriginal, update.NextExact, nil
	case errUpdateHistoryMissing:
		return update.NextMissingVersion, update.NextPending, err
	case errUpdateReferenceImage, errUpdateStoreRecord:
		if d.disposalHeld() && ctx.Err() == nil {
			return update.NextOtherVersion, update.NextPending, err
		}
	}
	return "", 0, err
}

// readUpdatePhysicalNames says where the manifest and the reference stand beside
// an exact ticket, and what of the landing is durable. landed is the digest of
// the ticket for which this very hold has landed, or empty.
func (d *updateDisposalSession) readUpdatePhysicalNames(ctx context.Context, plan updatePlan, scan updateTxnScanResult, seen updateProgressObservation, ticket updatePhysicalTicket, layout update.NextLayout, landed string) (manifest, reference update.NextVersion, referenceDurable, layoutDurable update.NextProof, err error) {
	complete := scan.head.revision == 18
	// A name that stands is not proved to be synced. That takes this hold's own
	// landing or complete event 18, whose digest the exact ticket has matched.
	// Both speak for the whole landing and for nothing before the second move.
	durable := update.NextPending
	if layout == update.NextSecondMove && (complete || landed == ticket.digest) {
		durable = update.NextExact
	}
	if layout != update.NextSourceLayout {
		layoutDurable = durable
	}
	var original, result []byte
	copyDir, err := openUpdateLandDir(d.parent, "copy")
	if err == nil {
		defer func() { _ = copyDir.Close() }()
		original, err = (&updateCopySession{ctx: ctx, dir: copyDir}).readCopyMember("manifest.json", updateStoreMaxBytes, nil)
	}
	if err == nil {
		result, err = updateManifestBytes(original, ticket.ticket.Target)
	}
	if layout != update.NextSecondMove {
		var installed []byte
		if err == nil {
			installed, err = readUpdateStoreBytes(ctx, d.store.cell.path("manifest.json"))
		}
		switch {
		case err != nil:
		case !d.disposalHeld() || ctx.Err() != nil:
			err = errUpdateStoreScope
		case bytes.Equal(installed, original) && bytes.Equal(installed, result):
			manifest = update.NextEqual
		case bytes.Equal(installed, original):
			manifest = update.NextOriginal
		case bytes.Equal(installed, result):
			manifest = update.NextResult
		default:
			manifest, err = update.NextOtherVersion, errUpdateStoreRecord
		}
		var referenceErr error
		reference, referenceDurable, referenceErr = d.readUpdatePhysicalReference(ctx, plan, complete)
		if err == nil {
			err = referenceErr
		}
		return manifest, reference, referenceDurable, layoutDurable, err
	}
	if err != nil {
		return "", "", 0, layoutDurable, err
	}
	// The target comes from event 17. Taken from the binding built here, it
	// would be compared with itself.
	commit := seen.evidence[16].Commit
	if commit == nil {
		return "", "", 0, layoutDurable, errUpdateProgress
	}
	landing := updateLandingBinding{binding: updateTxnSwitchBinding(plan.updatePlanIntent(d.prep), scan), target: commit.Binding}
	names, err := d.store.readUpdateLandingNames(ctx, ticket.ticket, original, plan.updateReferenceSource(), d.prep, landing)
	if err != nil {
		if err == errUpdateStoreRecord && d.disposalHeld() && ctx.Err() == nil {
			return update.NextOtherVersion, update.NextOtherVersion, update.NextPending, layoutDurable, err
		}
		return "", "", 0, layoutDurable, err
	}
	// Nothing of this operation has written the original reference.
	manifest, reference, referenceDurable = update.NextOriginal, update.NextOriginal, update.NextExact
	if names != updateNamesNeither {
		manifest = update.NextResult
	}
	if names == updateNamesComplete {
		reference, referenceDurable = update.NextResult, durable
	}
	// Equal images always count as advanced, so they never stand beside
	// updateNamesNeither.
	if bytes.Equal(original, result) {
		manifest = update.NextEqual
	}
	return manifest, reference, referenceDurable, layoutDurable, nil
}

func (s updateStore) readUpdatePhysicalReserve(ctx context.Context, key updateTxnKey, parent *os.File, prep updatePreparation, shortage port.Shortage) (update.NextProof, bool, error) {
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	var seen updateReserveState
	err := s.useUpdateReserve(ctx, key, parent, prep, false, func(_ *updateReserveSession, observed updateReserveState) error {
		seen = observed
		return nil
	})
	if err != nil {
		if err == errUpdateReserveInvalid && s.checkUpdateStore(ctx) {
			return update.NextOther, false, err
		}
		return 0, false, err
	}
	reported := shortage != (port.Shortage{})
	if seen.phase == updateReserveAbsent {
		return update.NextAbsent, reported, nil
	}
	for name, bytes := range seen.files {
		shortage.Bytes -= min(shortage.Bytes, bytes)
		if name != updateReserveWorkingName {
			shortage.Inodes -= min(shortage.Inodes, 1)
		}
	}
	short := shortage != (port.Shortage{})
	if reported && !short {
		return update.NextPending, false, nil
	}
	return update.NextExact, short, nil
}

func (s *updateCommandScope) readClosedUpdateDirection(ctx context.Context, opening updateOpeningObservation) (update.NextOperation, updateTxnSubject, updateProgressObservation, error) {
	store := s.store
	cell := store.cell
	dir := cell.path("journal", "updates", opening.Subject.ID)
	prep, plan, err := store.readUpdatePreparationSet(ctx, dir)
	if err != nil {
		return "", updateTxnSubject{}, updateProgressObservation{}, err
	}
	subject := updateTxnSubject{plan.IntentID, updateTxnKey{store.scope.InstallationID, prep.OperationID, prep.Initial.Counter}, prep.updateTxnOwner()}
	progress, _, err := cell.settleUpdateProgress(ctx, store.hold, opening.log, subject, s.store)
	if err != nil {
		return "", updateTxnSubject{}, updateProgressObservation{}, err
	}
	record, _, err := readUpdateTerminal(ctx, cell.path("journal", "updates", prep.OperationID, "terminal.json"), *progress.preparation, progress.progress.head, "")
	if err != nil {
		return "", updateTxnSubject{}, updateProgressObservation{}, err
	}
	if record.Direction == updateTerminalCommitted {
		return update.NextClosedForward, subject, progress, nil
	}
	return update.NextClosedAbort, subject, progress, nil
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
