package localcell

import (
	"bytes"
	"context"
	"os"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

// landUpdateOperation settles the selected data and both publications under one hold.
func (s updateStore) landUpdateOperation(ctx context.Context, key updateTxnKey, read func() (updateTxnSelection, error), hooks updateLandHooks) (*updateLandingPublicationReceipt, error) {
	if read == nil {
		return nil, errUpdateStoreRecord
	}
	var receipt *updateLandingPublicationReceipt
	err := s.withUpdateOperation(ctx, key, func(parent *os.File, prep updatePreparation) error {
		mark, err := s.cell.readUpdateMark(ctx)
		if err != nil {
			return err
		}
		if mark != update.NextAbsent {
			return errUpdateLandScope
		}
		plan, seen, err := s.readUpdateTicketProgress(ctx, prep)
		if err != nil {
			return err
		}
		intent := plan.updatePlanIntent(prep)
		subject := updateTxnSubject{intent.id, intent.key, prep.updateTxnOwner()}
		scan, ok := updateTxnScan(subject, seen.progress)
		if !ok || scan.head.revision != 17 {
			return errUpdateProgress
		}
		selection, err := read()
		if err != nil {
			return err
		}
		if updateTxnSelect(intent, scan, selection, updateTxnFresh{}) != updateTxnCommitSelected {
			return errUpdateProgress
		}
		binding := updateTxnSwitchBinding(intent, scan)
		landing := updateLandingBinding{binding: binding, target: selection.journal.rows.target.binding}
		ticket, err := s.prepareUpdateMoveTicketAt(ctx, parent, prep, nil, [3]string{}, nil)
		if err != nil {
			return err
		}
		// A found ticket was decoded from its exact canonical image.
		raw, err := ticket.Canonical()
		if err != nil {
			return err
		}
		copyDir, err := openUpdateLandDir(parent, "copy")
		if err != nil {
			return err
		}
		defer func() { _ = copyDir.Close() }()
		original, err := (&updateCopySession{ctx: ctx, dir: copyDir}).readCopyMember("manifest.json", updateStoreMaxBytes, nil)
		if err != nil {
			return err
		}
		next, err := updateManifestBytes(original, ticket.Target)
		if err != nil {
			return err
		}
		installed, err := readUpdateStoreBytes(ctx, s.cell.path("manifest.json"))
		if err != nil {
			return err
		}
		if !bytes.Equal(installed, original) && !bytes.Equal(installed, next) {
			return errUpdateStoreRecord
		}
		source := plan.updateReferenceSource()
		if _, err := s.updateLandingReference(ctx, ticket, source, prep, landing); err != nil {
			return err
		}
		proof, err := s.landUpdateData(ctx, ticket, func(dir *os.File) (string, error) {
			return digestUpdateLandTree(ctx, dir)
		}, hooks)
		if err != nil {
			return err
		}
		if err := s.publishUpdateManifest(ctx, ticket, proof, original, hooks); err != nil {
			return err
		}
		if err := s.publishUpdateReference(ctx, ticket, proof, original, source, prep, landing, hooks); err != nil {
			return err
		}
		receipt = &updateLandingPublicationReceipt{hold: s.hold, proof: proof, ticket: updateProgressDigest(raw)}
		return nil
	})
	return receipt, err
}
