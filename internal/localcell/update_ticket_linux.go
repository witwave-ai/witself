package localcell

import (
	"context"
	"errors"
	"maps"
	"os"
	"strconv"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const (
	updateMoveTicketName                 = "move.json"
	errUpdateTicketEvidence   fixedCause = "update_ticket_evidence_missing"
	errUpdateTicketSource     fixedCause = "update_ticket_source_differs"
	errUpdateTicketCandidate  fixedCause = "update_ticket_candidate_not_clean"
	errUpdateTicketHeld       fixedCause = "update_ticket_held"
	errUpdateTicketUnreadable fixedCause = "update_ticket_unreadable"
)

var updateTicketEffect = func(_ string, effect func() error) error { return effect() }

func (s updateStore) prepareUpdateMoveTicket(ctx context.Context, key updateTxnKey, gone *updateAllGone, versions [3]string) (ticket update.MoveTicket, err error) {
	if s.cold == nil || !updateProcessHolds(ctx, s) {
		return ticket, errUpdateTicketHeld
	}
	err = s.withUpdateOperation(ctx, key, func(parent *os.File, prep updatePreparation) error {
		ticket, err = s.prepareUpdateMoveTicketAt(ctx, parent, prep, gone, versions)
		return err
	})
	if err != nil && err != errUpdateTicketUnreadable && !updateProcessHolds(ctx, s) {
		return update.MoveTicket{}, errUpdateTicketHeld
	}
	switch err {
	case nil, errUpdateTicketEvidence, errUpdateTicketSource, errUpdateTicketCandidate, errUpdateTicketHeld, errUpdateTicketUnreadable:
		return ticket, err
	default:
		return update.MoveTicket{}, errUpdateTicketUnreadable
	}
}

func (s updateStore) prepareUpdateMoveTicketAt(ctx context.Context, parent *os.File, prep updatePreparation, gone *updateAllGone, versions [3]string) (update.MoveTicket, error) {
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
		if err != nil || prior != ticket {
			return update.MoveTicket{}, errUpdateTicketUnreadable
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return update.MoveTicket{}, errUpdateTicketUnreadable
	}
	retained, err := openUpdateLandDir(parent, "source/pg")
	if retained != nil {
		_ = retained.Close()
		if repeat && check() {
			return ticket, nil
		}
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
	held := func() bool {
		return check() && updateCopyNamed(root, "pg", source, true) &&
			updateCopyNamed(parent, "copy", copyDir, true) && updateCopyNamed(copyDir, "pg", candidate, true)
	}
	if !repeat {
		target, err := s.proveUpdateTicket(ctx, parent, prep, gone, source, candidate, copyDir)
		if err != nil {
			return update.MoveTicket{}, err
		}
		ticket.Target = update.ManifestTuple{PostgreSQLVersion: versions[0], ServerVersion: versions[1],
			WorkerVersion: versions[2], LastVerifiedSchemaVersion: target}
	}
	oldDigest, err := digestUpdateLandTree(ctx, source)
	if err != nil || repeat && ticket.OldInventory != oldDigest {
		return update.MoveTicket{}, errUpdateTicketSource
	}
	newDigest, err := digestUpdateLandTree(ctx, candidate)
	if err != nil || repeat && ticket.NewInventory != newDigest {
		return update.MoveTicket{}, errUpdateTicketCandidate
	}
	ticket.OldInventory, ticket.NewInventory = oldDigest, newDigest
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

func (s updateStore) proveUpdateTicket(ctx context.Context, parent *os.File, prep updatePreparation, gone *updateAllGone, source, candidate, copyDir *os.File) (int, error) {
	key := updateTxnKey{s.scope.InstallationID, prep.OperationID, prep.Fence.Generation}
	scope := updatePermitScope{key.installation, key.operation, key.generation, prep.Data}
	if gone == nil || gone.scope != scope || gone.hold != s.hold || gone.reason != updateExitCommit || gone.lastPG.State != updatePermitPermitted {
		return 0, errUpdateTicketCandidate
	}
	permits, err := readUpdatePermits(ctx, s.scope.Root, scope)
	if err != nil || !maps.Equal(permits, gone.permits) {
		return 0, errUpdateTicketCandidate
	}
	_, plan, prepErr := s.readUpdatePreparationSet(ctx, s.cell.path("journal", "updates", key.operation))
	log, logErr := s.cell.readUpdateLog(ctx)
	if prepErr != nil || logErr != nil || log.tornTail || len(log.lines) != 17 {
		return 0, errUpdateTicketUnreadable
	}
	intent := plan.updatePlanIntent(prep)
	if _, _, err := s.cell.settleUpdateProgress(ctx, s.hold, log, updateTxnSubject{intent.id, intent.key, prep.updateTxnOwner()}, &s); err != nil {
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
	system, err := s.verifyUpdateTicketTrees(ctx, key, source, candidate)
	if err != nil {
		return 0, err
	}
	last := gone.lastPG
	start := update.SQLStart{Attempt: last.Intent.Attempt, PID: last.Binding.PID, Birth: last.Binding.Identity}
	evidence, err := s.readUpdateSQL(ctx, key, start, true, true)
	if errors.Is(err, os.ErrNotExist) {
		return 0, errUpdateTicketEvidence
	}
	if err != nil || evidence.Reading.System != system || evidence.Reading.Schemas != plan.SchemaTo || evidence.Reading.Marker != updateSQLMarker(scope) {
		return 0, errUpdateTicketUnreadable
	}
	return evidence.Reading.Schemas.Core, nil
}
