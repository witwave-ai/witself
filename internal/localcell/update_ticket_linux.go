package localcell

import (
	"context"
	"encoding/hex"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const (
	updateMoveTicketName                         = "move.json"
	errUpdateTicketEvidence           fixedCause = "update_ticket_evidence_missing"
	errUpdateTicketSource             fixedCause = "update_ticket_source_differs"
	errUpdateTicketCandidate          fixedCause = "update_ticket_candidate_not_clean"
	errUpdateTicketHeld               fixedCause = "update_ticket_held"
	errUpdateTicketUnreadable         fixedCause = "update_ticket_unreadable"
	errUpdateTicketCustody            fixedCause = "update_ticket_custody"
	errUpdateTicketRoom               fixedCause = "update_ticket_room"
	errUpdateLandOldControlUnreadable fixedCause = "update_land_old_control_unreadable"
	errUpdateLandOldControlDiffers    fixedCause = "update_land_old_control_differs"
)

var updateTicketEffect = func(_ string, effect func() error) error { return effect() }

func (s updateStore) prepareUpdateMoveTicket(ctx context.Context, key updateTxnKey, gone *updateAllGone, versions [3]string, room func(context.Context) error) (ticket update.MoveTicket, err error) {
	if s.cold == nil || !updateProcessHolds(ctx, s) {
		return ticket, errUpdateTicketHeld
	}
	err = s.withUpdateOperation(ctx, key, func(parent *os.File, prep updatePreparation) error {
		ticket, err = s.prepareUpdateMoveTicketAt(ctx, parent, prep, gone, versions, room)
		return err
	})
	if err != nil && err != errUpdateTicketUnreadable && !updateProcessHolds(ctx, s) {
		return update.MoveTicket{}, errUpdateTicketHeld
	}
	switch err {
	case nil, errUpdateTicketEvidence, errUpdateTicketSource, errUpdateTicketCandidate, errUpdateTicketHeld, errUpdateTicketUnreadable,
		errUpdateTicketCustody, errUpdateTicketRoom, errUpdateLandOldControlUnreadable, errUpdateLandOldControlDiffers:
		return ticket, err
	default:
		return update.MoveTicket{}, errUpdateTicketUnreadable
	}
}

func (s updateStore) prepareUpdateMoveTicketAt(ctx context.Context, parent *os.File, prep updatePreparation, gone *updateAllGone, versions [3]string, room func(context.Context) error) (update.MoveTicket, error) {
	ticket := update.MoveTicket{
		Version: 1, InstallationID: s.scope.InstallationID, OperationID: prep.OperationID, Generation: prep.Fence.Generation, Root: s.scope.Root,
		Lineage: prep.Initial.Lineage, OldData: prep.Initial.Data, NewData: prep.Data,
		OldMove: update.DataMove{From: "pg", To: "source/pg"}, NewMove: update.DataMove{From: "copy/pg", To: "pg"},
	}
	check := func() bool {
		return updateProcessHolds(ctx, s) && updateCopyNamed(s.hold.directories[0], "journal/updates/"+prep.OperationID, parent, true) &&
			s.cell.updateProgressFenceAllows(ctx, 17, prep.Fence)
	}
	if !check() {
		return update.MoveTicket{}, errUpdateTicketHeld
	}
	path := "/proc/self/fd/" + strconv.FormatUint(uint64(parent.Fd()), 10) + "/" + updateMoveTicketName
	raw, readErr := readUpdateStoreBytes(ctx, path)
	repeat := readErr == nil
	if repeat {
		prior, err := update.ReadMoveTicket(raw)
		ticket.OldInventory, ticket.NewInventory, ticket.Target = prior.OldInventory, prior.NewInventory, prior.Target
		ticket.OldControl, ticket.OldState = prior.OldControl, prior.OldState
		ticket.Witness, ticket.Final = prior.Witness, prior.Final
		if err != nil || prior != ticket {
			return update.MoveTicket{}, errUpdateTicketUnreadable
		}
		if err := s.checkExistingUpdateMoveTicket(ctx, prep, ticket, raw); err != nil {
			return update.MoveTicket{}, err
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return update.MoveTicket{}, errUpdateTicketUnreadable
	}
	retained, err := openUpdateLandDir(parent, "source/pg")
	closeUpdateLandDirs([]*os.File{retained})
	if err == nil && repeat {
		dirs, err := openUpdateLandParents(ticket, nil)
		defer closeUpdateLandDirs(dirs[:])
		if err != nil {
			return update.MoveTicket{}, errUpdateTicketUnreadable
		}
		l := updateLanding{ticket: ticket, parents: dirs, inventory: func(f *os.File) (string, error) { return digestUpdateLandTree(ctx, f) }}
		view, err := l.observeUpdateLand(ctx, 0)
		defer closeUpdateLandDirs(view.trees[:])
		if err != nil {
			return update.MoveTicket{}, err
		}
		if step, err := update.DecideLanding(ticket, view.places); err == nil && step != update.LandMoveFirst && check() {
			return ticket, nil
		}
		return update.MoveTicket{}, errUpdateTicketCandidate
	}
	if !errors.Is(err, os.ErrNotExist) {
		return update.MoveTicket{}, errUpdateTicketUnreadable
	}
	root := s.hold.directories[0]
	var trees [3]*os.File
	defer closeUpdateLandDirs(trees[:])
	for i, name := range [...]string{"pg", "copy", "pg"} {
		base := [...]*os.File{root, parent, trees[1]}[i]
		trees[i], err = openUpdateLandDir(base, name)
		if err != nil {
			return update.MoveTicket{}, [...]fixedCause{errUpdateTicketSource, errUpdateTicketCandidate, errUpdateTicketCandidate}[i]
		}
	}
	source, copyDir, candidate := trees[0], trees[1], trees[2]
	if sameUpdateLandDir(source, candidate) {
		return update.MoveTicket{}, errUpdateTicketSource
	}
	held := func() bool {
		return check() && updateCopyNamed(root, "pg", source, true) &&
			updateCopyNamed(parent, "copy", copyDir, true) && updateCopyNamed(copyDir, "pg", candidate, true)
	}
	if !repeat {
		if room == nil {
			return update.MoveTicket{}, errUpdateTicketUnreadable
		}
		if err := room(ctx); err != nil || ctx.Err() != nil {
			if err == errUpdateTicketRoom && ctx.Err() == nil {
				return update.MoveTicket{}, err
			}
			return update.MoveTicket{}, errUpdateTicketUnreadable
		}
		target, err := s.proveUpdateTicket(ctx, parent, prep, gone, source, candidate, copyDir, &ticket)
		if err != nil {
			return update.MoveTicket{}, err
		}
		ticket.Target = update.ManifestTuple{PostgreSQLVersion: versions[0], ServerVersion: versions[1],
			WorkerVersion: versions[2], LastVerifiedSchemaVersion: target}
	}
	newDigest, err := digestUpdateLandTree(ctx, candidate)
	if err != nil || repeat && ticket.NewInventory != newDigest {
		return update.MoveTicket{}, errUpdateTicketCandidate
	}
	if _, err := readUpdateLandOldControl(ctx, source, ticket.OldControl); err != nil {
		return update.MoveTicket{}, err
	}
	ticket.NewInventory = newDigest
	raw, err = ticket.Canonical()
	if err != nil {
		return update.MoveTicket{}, errUpdateTicketUnreadable
	}
	if !held() {
		return update.MoveTicket{}, errUpdateTicketHeld
	}
	if err := s.saveUpdatePrivateRecord(ctx, parent, updateMoveTicketName, raw, held, !repeat); err != nil {
		return update.MoveTicket{}, errUpdateTicketUnreadable
	}
	return ticket, nil
}

func (s updateStore) proveUpdateTicket(ctx context.Context, parent *os.File, prep updatePreparation, gone *updateAllGone, source, candidate, copyDir *os.File, ticket *update.MoveTicket) (int, error) {
	key := updateTxnKey{s.scope.InstallationID, prep.OperationID, prep.Fence.Generation}
	scope := updatePermitScope{key.installation, key.operation, key.generation, prep.Data}
	if gone == nil || gone.scope != scope || gone.hold != s.hold || gone.reason != updateExitCommit || gone.lastPG.State != updatePermitPermitted {
		return 0, errUpdateTicketCandidate
	}
	permits, err := readUpdatePermits(ctx, s.scope.Root, scope)
	if err != nil || !maps.Equal(permits, gone.permits) {
		return 0, errUpdateTicketCandidate
	}
	plan, seen, err := s.readUpdateTicketProgress(ctx, prep)
	if err != nil || seen.progress.head.revision != 17 {
		return 0, errUpdateTicketUnreadable
	}
	flush := func(site string, f *os.File) error {
		if updateTicketEffect(site, f.Sync) != nil {
			s.hold.failUpdatePublication(errUpdateTicketUnreadable)
			return errUpdateTicketUnreadable
		}
		return nil
	}
	if walkUpdateTree(ctx, candidate, ".", ".", nil, func(f *os.File, _ unix.Stat_t) error { return flush("candidate-sync", f) }) != nil ||
		flush("copy-sync", copyDir) != nil || flush("operation-sync", parent) != nil {
		return 0, errUpdateTicketUnreadable
	}
	if !updateProcessHolds(ctx, s) {
		return 0, errUpdateTicketHeld
	}
	if absent, err := readUpdateCustody(parent, copyDir); err != nil || !absent {
		return 0, errUpdateTicketCustody
	}
	system, err := s.proveUpdateTicketData(ctx, prep, key, seen, gone.lastPG.Intent, source, candidate, copyDir, ticket)
	if err != nil {
		return 0, err
	}
	evidence, err := s.readUpdateFinalSQL(ctx, key, gone.lastPG.Intent.Attempt)
	if errors.Is(err, os.ErrNotExist) {
		target, err := s.readUpdateSQL(ctx, key, update.SQLStart{}, false)
		raw, bytesErr := target.Bytes()
		if err != nil || bytesErr != nil || !updateTicketSQLTargetMatches(seen, update.Digest(raw)) {
			return 0, errUpdateTicketUnreadable
		}
		return 0, errUpdateTicketEvidence
	}
	// The final reader has already proved Previous against the exact target bytes.
	if err != nil || !updateTicketSQLTargetMatches(seen, evidence.Previous) ||
		evidence.Reading.System != system || evidence.Reading.Schemas != plan.SchemaTo || evidence.Reading.Marker != updateSQLMarker(scope) {
		return 0, errUpdateTicketUnreadable
	}
	raw, err := evidence.Bytes()
	if err != nil {
		return 0, errUpdateTicketUnreadable
	}
	ticket.Final.Attempt = evidence.Start.Attempt
	ticket.Final.Digest = update.Digest(raw)
	return evidence.Reading.Schemas.Core, nil
}

func (s updateStore) checkExistingUpdateMoveTicket(ctx context.Context, prep updatePreparation, ticket update.MoveTicket, raw []byte) error {
	_, seen, err := s.readUpdateTicketProgress(ctx, prep)
	if err != nil {
		return errUpdateTicketUnreadable
	}
	return checkUpdateMoveTicketEvidence(seen, seen.progress.head, ticket, update.Digest(raw))
}

type updatePhysicalTicket struct {
	ticket update.MoveTicket
	digest string
}

func (s updateStore) readPhysicalUpdateMoveTicket(ctx context.Context, parent *os.File, seen updateProgressObservation, head updateTxnLink) (updatePhysicalTicket, error) {
	raw, err := (&updateCopySession{ctx: ctx, dir: parent}).readCopyMember(updateMoveTicketName, updateStoreMaxBytes, nil)
	if err != nil {
		return updatePhysicalTicket{}, err
	}
	ticket, err := update.ReadMoveTicket(raw)
	digest := update.Digest(raw)
	if err != nil || checkUpdateMoveTicketEvidence(seen, head, ticket, digest) != nil {
		return updatePhysicalTicket{}, errUpdateTicketUnreadable
	}
	return updatePhysicalTicket{ticket: ticket, digest: digest}, nil
}

func checkUpdateMoveTicketEvidence(seen updateProgressObservation, head updateTxnLink, ticket update.MoveTicket, digest string) error {
	if head.revision < 17 || !updateTicketWitnessMatches(seen, ticket.Witness) ||
		head.revision == 18 && (seen.evidence[17].Landing == nil || seen.evidence[17].Landing.Ticket != digest) {
		return errUpdateTicketUnreadable
	}
	return nil
}

func (s updateStore) readUpdateTicketProgress(ctx context.Context, prep updatePreparation) (updatePlan, updateProgressObservation, error) {
	opened, plan, err := s.readUpdatePreparationSet(ctx, s.cell.path("journal", "updates", prep.OperationID))
	if err != nil || !reflect.DeepEqual(opened, prep) {
		return updatePlan{}, updateProgressObservation{}, errUpdateTicketUnreadable
	}
	log, err := s.cell.readUpdateLog(ctx)
	// Ticket admission can settle a clean prefix, but must leave a torn proposal alone.
	if err != nil || log.pending == nil || log.tornTail {
		return updatePlan{}, updateProgressObservation{}, errUpdateTicketUnreadable
	}
	intent := plan.updatePlanIntent(prep)
	subject := updateTxnSubject{intent.id, intent.key, prep.updateTxnOwner()}
	seen, _, err := s.cell.settleUpdateProgress(ctx, s.hold, log, subject, &s)
	if err != nil || !checkUpdateTicketProgress(subject, prep, seen) {
		return updatePlan{}, updateProgressObservation{}, errUpdateTicketUnreadable
	}
	return plan, seen, nil
}

func checkUpdateTicketProgress(subject updateTxnSubject, prep updatePreparation, seen updateProgressObservation) bool {
	_, ok := updateTxnScan(subject, seen.progress)
	return ok && seen.preparation != nil && reflect.DeepEqual(*seen.preparation, prep)
}

func updateTicketWitnessMatches(seen updateProgressObservation, digest string) bool {
	return seen.evidence != nil && seen.evidence[9].Copy != nil && seen.evidence[9].Copy.Witness == digest
}

func updateTicketSQLTargetMatches(seen updateProgressObservation, digest string) bool {
	return seen.evidence != nil && seen.evidence[15].Health != nil && seen.evidence[15].Health.SQLTarget == digest
}

func readUpdateLandOldControl(ctx context.Context, dir *os.File, want string) ([]byte, error) {
	data, err := (&updateCopySession{ctx: ctx, dir: dir}).readCopyMember("global/pg_control", 8192, nil)
	if err != nil {
		return nil, errUpdateLandOldControlUnreadable
	}
	if update.Digest(data) != want {
		return nil, errUpdateLandOldControlDiffers
	}
	return data, nil
}

func (c *updateCopySession) readUpdateTicketInventory(seen updateProgressObservation) (checkpointInventory, string, string, error) {
	inventory, raw, total, err := c.readCopyInventory()
	i := slices.IndexFunc(inventory.Entries, func(e checkpointInventoryEntry) bool { return e.Path == "pg/global/pg_control" })
	if err != nil || i < 0 {
		return inventory, "", "", errUpdateTicketUnreadable
	}
	oldControl := inventory.Entries[i].SHA256
	controlDigest, err := hex.DecodeString(oldControl)
	if err != nil || len(controlDigest) != len(c.witness.initial.pg.controlDigest) {
		return inventory, "", "", errUpdateTicketUnreadable
	}
	copy(c.witness.initial.pg.controlDigest[:], controlDigest)
	state, witness, err := c.readCopyWitness(raw, total)
	if err != nil || state != updateTxnPresent || !updateTicketWitnessMatches(seen, witness) {
		return inventory, "", "", errUpdateTicketUnreadable
	}
	return inventory, oldControl, witness, nil
}

func (s updateStore) proveUpdateTicketData(ctx context.Context, prep updatePreparation, key updateTxnKey, seen updateProgressObservation, intent updatePermitIntent, source, candidate, copyDir *os.File, ticket *update.MoveTicket) (string, error) {
	c := updateCopySession{ctx: ctx, store: s, key: key, prep: prep, dir: copyDir}
	inventory, oldControl, witness, err := c.readUpdateTicketInventory(seen)
	if err != nil {
		return "", err
	}
	ticket.Witness = witness
	ticket.OldControl = oldControl
	control, err := readUpdateLandOldControl(ctx, source, ticket.OldControl)
	if err != nil {
		return "", err
	}
	if len(control) != 8192 {
		return "", errUpdateTicketUnreadable
	}
	// Read the witnessed control's system identifier without touching the old database.
	dir, err := os.MkdirTemp("", "uc-")
	if err != nil {
		return "", errUpdateTicketUnreadable
	}
	defer func() {
		for _, name := range [...]string{"pg/global/pg_control", "pg/global", "pg", "."} {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}()
	if os.MkdirAll(filepath.Join(dir, "pg", "global"), 0o700) != nil || os.WriteFile(filepath.Join(dir, "pg", "global", "pg_control"), control, 0o600) != nil {
		return "", errUpdateTicketUnreadable
	}
	cfg := s.cell.cfg
	cfg.Root = dir
	pg, err := (&Cell{cfg: cfg}).checkpointControl(ctx)
	if err != nil || pg.State != "shut down" {
		return "", errUpdateLandOldControlUnreadable
	}
	if err := s.withUpdateTargetPostgres(ctx, intent, true, func(target *Cell) error {
		return target.verifyUpdateTicketCold(ctx, copyDir, candidate, inventory, pg.SystemIdentifier)
	}); err != nil {
		return "", errUpdateTicketCandidate
	}
	ticket.OldState = update.MoveSourceDiffers
	if digest, err := digestUpdateLandTree(ctx, source); err == nil && c.compareCopyTree(inventory, true) == nil {
		ticket.OldState, ticket.OldInventory = update.MoveSourceExact, digest
	}
	return pg.SystemIdentifier, nil
}
