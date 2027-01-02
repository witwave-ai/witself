package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const (
	errUpdateRecoveryReplayFence     fixedCause = "update_recovery_replay_fence"
	errUpdateRecoverySelection       fixedCause = "update_recovery_selection_unproved"
	errUpdateRecoveryUnsettledTicket fixedCause = "update_recovery_ticket_unsettled"
)

// The coordinator supplies the authenticated preparation, settled log head
// and checked selection of the same operation under this command scope.
type updateRecoveryOperation struct {
	settled   updateSettled
	prep      updatePreparation
	intent    updateTxnIntent
	head      updateTxnLink
	selection updateTxnSelectionResult
	closed    bool
	removal   *updateTerminalRemoval
}

type updateRecoveryLocation uint8

const (
	updateRecoveryAtRoot updateRecoveryLocation = iota + 1
	updateRecoveryAtSource
	updateRecoveryAtCopy
)

type updateRecoverySource struct {
	location, candidate updateRecoveryLocation
	differs             bool
	digest              string
}

func (s *updateCommandScope) readUpdateRecoverySource(ctx context.Context, op updateRecoveryOperation, witnessDigest, ticketDigest string, forTicket bool) (result updateRecoverySource, err error) {
	err = s.withCommandRead(ctx, func() error {
		if op.closed {
			return nil
		}
		if op.settled.operationID != op.intent.key.operation || !updateTxnIDs(op.head.id) {
			return errUpdateStoreRecord
		}
		return s.store.withUpdateOperation(ctx, op.intent.key, func(parent *os.File, prep updatePreparation) error {
			d := updateDisposalSession{ctx: ctx, store: *s.store, parent: parent, prep: prep}
			result, err = d.observeUpdateRecoverySource(op, witnessDigest, ticketDigest, forTicket)
			return err
		})
	})
	if err != nil {
		return updateRecoverySource{}, err
	}
	return result, nil
}

func (d *updateDisposalSession) observeUpdateRecoverySource(op updateRecoveryOperation, witnessDigest, ticketDigest string, forTicket bool) (updateRecoverySource, error) {
	ctx, s, p := d.ctx, d.store, d.prep
	dir := s.cell.path("journal", "updates", p.OperationID)
	prep, plan, err := s.readUpdatePreparationSet(ctx, dir)
	if err != nil || !reflect.DeepEqual(p, prep) || !reflect.DeepEqual(p, op.prep) || plan.updatePlanIntent(prep) != op.intent || !d.disposalHeld() {
		return updateRecoverySource{}, errUpdateStoreRecord
	}
	fence, err := s.cell.readMaintenanceFence(ctx)
	if err == nil && fence == nil {
		if receipt := op.removal; receipt != nil && receipt.hold == s.hold && receipt.cold == s.cold {
			record, raw, err := readUpdateTerminal(ctx, dir+"/terminal.json", p, op.head, "")
			if err != nil || raw == nil || record != receipt.record || !d.disposalHeld() {
				return updateRecoverySource{}, errUpdateStoreRecord
			}
			return updateRecoverySource{}, nil
		}
		return updateRecoverySource{}, errUpdateRecoveryReplayFence
	}
	if err != nil || *fence != p.Fence {
		return updateRecoverySource{}, errUpdateColdMaintenance
	}
	switch op.selection {
	case updateTxnSourceSelected:
		return d.observeUpdateRecoveryBeforeCommit()
	case updateTxnCommitSelected:
		if _, err := s.cell.observeUpdateStoppedProcesses(ctx, s.scope.InstallationID, updateColdProcessIdentity, &[3]ProcessRecord{}); err != nil {
			return updateRecoverySource{}, err
		}
		return d.observeUpdateRecoveryCommitted(plan.Custody, witnessDigest, ticketDigest, forTicket)
	default:
		return updateRecoverySource{}, errUpdateRecoverySelection
	}
}

func (d *updateDisposalSession) observeUpdateRecoveryBeforeCommit() (updateRecoverySource, error) {
	retained, err := statUpdateDisposal(d.parent, "source/pg")
	copyDir, copyErr := statUpdateDisposal(d.parent, updateCopyDirectory)
	copyPG, pgErr := statUpdateDisposal(d.parent, "copy/pg")
	if err != nil || retained.Ino != 0 || copyErr != nil || pgErr != nil ||
		copyDir.Ino != 0 && copyDir.Mode&unix.S_IFMT != unix.S_IFDIR ||
		copyPG.Ino != 0 && copyPG.Mode&unix.S_IFMT != unix.S_IFDIR {
		return updateRecoverySource{}, errUpdateLandIdentity
	}
	source, err := d.proveDisposalSource(copyDir, copyPG)
	if err != nil {
		return updateRecoverySource{}, err
	}
	copyNow, copyErr := statUpdateDisposal(d.parent, updateCopyDirectory)
	pgNow, pgErr := statUpdateDisposal(d.parent, "copy/pg")
	retained, err = statUpdateDisposal(d.parent, "source/pg")
	if err != nil || retained.Ino != 0 || copyErr != nil || pgErr != nil ||
		updateDisposalID(copyDir) != updateDisposalID(copyNow) || updateDisposalID(copyPG) != updateDisposalID(pgNow) ||
		!d.recheckDisposalSource(source) || !d.disposalHeld() {
		return updateRecoverySource{}, errUpdateLandIdentity
	}
	return updateRecoverySource{location: updateRecoveryAtRoot}, nil
}

func (d *updateDisposalSession) observeUpdateRecoveryCommitted(custody, witnessDigest, ticketDigest string, forTicket bool) (updateRecoverySource, error) {
	c := updateCopySession{ctx: d.ctx, dir: d.parent}
	raw, err := c.readCopyMember(updateMoveTicketName, updateStoreMaxBytes, nil)
	switch {
	case err == nil:
		return d.observeUpdateRecoveryTicket(raw, ticketDigest)
	case !errors.Is(err, os.ErrNotExist) || ticketDigest != "":
		return updateRecoverySource{}, errUpdateTicketUnreadable
	}
	if retained, err := statUpdateDisposal(d.parent, "source/pg"); err != nil || retained.Ino != 0 {
		return updateRecoverySource{}, errUpdateLandIdentity
	}
	ctx, s := d.ctx, d.store
	root := s.hold.directories[0]
	var dirs [3]*os.File
	defer closeUpdateLandDirs(dirs[:])
	dirs[0], err = openUpdateLandDir(root, "pg")
	if err != nil {
		return updateRecoverySource{}, errUpdateLandIdentity
	}
	dirs[1], err = openUpdateLandDir(d.parent, updateCopyDirectory)
	if err != nil {
		return updateRecoverySource{}, errUpdateLandIdentity
	}
	dirs[2], err = openUpdateLandDir(dirs[1], "pg")
	if err != nil || sameUpdateLandDir(dirs[0], dirs[2]) {
		return updateRecoverySource{}, errUpdateLandIdentity
	}
	result := updateRecoverySource{location: updateRecoveryAtRoot, candidate: updateRecoveryAtCopy}
	if forTicket {
		if err := d.compareUpdateRecoveryWitness(dirs[0], dirs[1], custody, witnessDigest, &result); err != nil {
			return updateRecoverySource{}, err
		}
	}
	retained, err := statUpdateDisposal(d.parent, "source/pg")
	move, moveErr := statUpdateDisposal(d.parent, updateMoveTicketName)
	fenced, fenceErr := s.cold.updateColdFenceMatches(ctx, &d.prep.Fence)
	if err != nil || retained.Ino != 0 || moveErr != nil || move.Ino != 0 || fenceErr != nil || !fenced ||
		!updateCopyNamed(root, "pg", dirs[0], true) || !updateCopyNamed(d.parent, updateCopyDirectory, dirs[1], true) ||
		!updateCopyNamed(dirs[1], "pg", dirs[2], true) || !d.disposalHeld() {
		return updateRecoverySource{}, errUpdateLandIdentity
	}
	return result, nil
}

func (d *updateDisposalSession) compareUpdateRecoveryWitness(old, copyDir *os.File, custody, expected string, result *updateRecoverySource) error {
	ctx, p := d.ctx, d.prep
	c := updateCopySession{ctx: ctx, store: d.store, dir: copyDir, key: updateTxnKey{operation: p.OperationID}}
	raw, err := c.readCopyMember(checkpointWitnessName, updateCopyWitnessLimit, nil)
	_, pending := c.readCopyMember(updateCopyPendingWitness, updateCopyWitnessLimit, nil)
	var w updateCopyWitness
	if err != nil || !errors.Is(pending, os.ErrNotExist) || update.Digest(raw) != expected || json.Unmarshal(raw, &w) != nil {
		return errUpdateCopyInvalid
	}
	canonical, _ := json.Marshal(w)
	if !bytes.Equal(raw, canonical) || w.Operation != p.OperationID || w.Generation != p.Fence.Generation ||
		w.CandidateData != p.Data || w.SourceData != p.Initial.Data || w.Custody != custody || w.SourceInventory != p.SourceInventory ||
		!update.ValidDigest(w.Control) || !update.ValidDigest(w.Inventory) || w.Bytes < 0 {
		return errUpdateCopyInvalid
	}
	if _, err := readUpdateLandOldControl(ctx, old, w.Control); err != nil {
		return err
	}
	result.differs = true
	inventory, raw, total, err := c.readCopyInventory()
	if err == nil && update.Digest(raw) == w.Inventory && total == w.Bytes && c.compareCopyTree(inventory, true) == nil {
		if digest, err := digestUpdateLandTree(ctx, old); err == nil {
			result.differs, result.digest = false, digest
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err = readUpdateLandOldControl(ctx, old, w.Control)
	return err
}

func (d *updateDisposalSession) observeUpdateRecoveryTicket(raw []byte, settledDigest string) (updateRecoverySource, error) {
	ctx, s, p := d.ctx, d.store, d.prep
	ticket, err := update.ReadMoveTicket(raw)
	if err != nil || ticket.InstallationID != s.scope.InstallationID || ticket.Root != s.scope.Root ||
		ticket.OperationID != p.OperationID || ticket.Generation != p.Fence.Generation ||
		ticket.Lineage != p.Initial.Lineage || ticket.OldData != p.Initial.Data || ticket.NewData != p.Data {
		return updateRecoverySource{}, errUpdateTicketUnreadable
	}
	if update.Digest(raw) != settledDigest {
		return updateRecoverySource{}, errUpdateRecoveryUnsettledTicket
	}
	dirs, err := openUpdateLandParents(ticket, nil)
	defer closeUpdateLandDirs(dirs[:])
	if err != nil || !sameUpdateLandDir(dirs[landRoot], s.hold.directories[0]) || !sameUpdateLandDir(dirs[landOperation], d.parent) {
		return updateRecoverySource{}, errUpdateLandIdentity
	}
	l := updateLanding{ticket: ticket, parents: dirs, check: s.updateLandingScope(ticket, true),
		inventory: func(f *os.File) (string, error) { return digestUpdateLandTree(ctx, f) }}
	view, err := l.observeUpdateLand(ctx, 0)
	defer closeUpdateLandDirs(view.trees[:])
	if err := ctx.Err(); err != nil {
		return updateRecoverySource{}, err
	}
	if err != nil {
		return updateRecoverySource{}, err
	}
	step, err := update.DecideLanding(ticket, view.places)
	if err != nil || !l.recheckUpdateLandParents() {
		return updateRecoverySource{}, errUpdateLandIdentity
	}
	if err := l.recheckUpdateLandTrees(ctx, view); err != nil {
		return updateRecoverySource{}, err
	}
	result := updateRecoverySource{differs: view.oldDiffers}
	if !result.differs {
		result.digest = ticket.OldInventory
	}
	switch step {
	case update.LandMoveFirst:
		result.location, result.candidate = updateRecoveryAtRoot, updateRecoveryAtCopy
	case update.LandSyncFirst:
		result.location, result.candidate = updateRecoveryAtSource, updateRecoveryAtCopy
	case update.LandSyncSecond:
		result.location, result.candidate = updateRecoveryAtSource, updateRecoveryAtRoot
	default:
		return updateRecoverySource{}, errUpdateLandIdentity
	}
	return result, nil
}
