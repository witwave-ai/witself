//go:build linux

package localcell

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

const errUpdateOwnerUnreadable fixedCause = "localcell: update owner member unreadable"

func (c *Cell) readUpdateStableOwner(ctx context.Context, hold *UpdateHold) (update.StableOwner, updateTxnReason) {
	if hold == nil || hold.RevalidatePair(updateOperation(ctx), c.cfg.Root) != nil {
		return update.StableOwner{}, updateTxnMissingExclusion
	}
	for range 2 {
		owner, err := c.loadUpdateStableOwner(ctx)
		if hold.RevalidatePair(updateOperation(ctx), c.cfg.Root) != nil {
			return update.StableOwner{}, updateTxnMissingExclusion
		}
		if ctx.Err() != nil {
			break
		}
		if err == nil {
			return owner, 0
		}
	}
	return update.StableOwner{}, updateTxnStableMemberUnreadable
}

func (c *Cell) loadUpdateStableOwner(ctx context.Context) (update.StableOwner, error) {
	uid, err := serviceOwner()
	if err != nil || c.validateRoot(false) != nil {
		return update.StableOwner{}, errUpdateOwnerUnreadable
	}
	marker, err := openUpdateOwnerRecord(ctx, c.path(".witself-installation.json"))
	if err != nil {
		return update.StableOwner{}, err
	}
	defer func() { _ = marker.Close() }()
	raw, err := io.ReadAll(io.LimitReader(marker, lockfile.InstallationRecordMaxBytes+1))
	if err != nil {
		return update.StableOwner{}, errUpdateOwnerUnreadable
	}
	id, err := lockfile.DecodeInstallationRecord(raw, c.cfg.Root, uid)
	if err != nil {
		return update.StableOwner{}, errUpdateOwnerUnreadable
	}
	m, err := readManifestBy(ctx, c.cfg.Root, func(ctx context.Context, path string, dst any) error {
		f, err := openUpdateOwnerRecord(ctx, path)
		if err != nil {
			return err
		}
		return decodeUpdateLocalRecord(f, dst, errUpdateOwnerUnreadable)
	})
	if err != nil || m.InstallationID != id || m.CreatedAt.IsZero() {
		return update.StableOwner{}, errUpdateOwnerUnreadable
	}
	return update.StableOwner{InstallationID: id, UID: uid, Root: c.cfg.Root,
		Host: serviceUnitLabel(ServiceDescriptor{InstallationID: id}), CreatedAt: m.CreatedAt.UTC().Format(time.RFC3339Nano),
		LayoutVersion: m.LayoutVersion, PrincipalLayoutVersion: m.PrincipalLayoutVersion, PrincipalRoles: m.PrincipalRoles,
		Database: m.Database, Role: m.Role}, nil
}

func openUpdateOwnerRecord(ctx context.Context, path string) (*os.File, error) {
	return openRegularBy(ctx, openPrivateReader, privateUpdateLockFile, path,
		errUpdateOwnerUnreadable, errUpdateOwnerUnreadable, errUpdateOwnerUnreadable)
}

func decodeUpdateLocalRecord(f *os.File, dst any, refusal error) error {
	defer func() { _ = f.Close() }()
	limit := &io.LimitedReader{R: f, N: updateStoreMaxBytes + 1}
	decoder := json.NewDecoder(limit)
	decoder.DisallowUnknownFields()
	if decoder.Decode(dst) != nil || decoder.Decode(new(any)) != io.EOF || limit.N == 0 {
		return refusal
	}
	return nil
}

func (p updatePreparation) updateTxnOwner() updateTxnOwner {
	evidence := p.Owner.Evidence()
	return updateTxnOwner{identity: evidence.Identity, directory: evidence.Directory, host: evidence.Host,
		configuration: evidence.Configuration, boot: p.Witness.BootID, process: p.Witness.StartIdentity,
		pid: p.Witness.PID, fence: p.Fence}
}

func (c *Cell) matchesUpdatePreparation(ctx context.Context, dir string, subject updateTxnSubject) (updatePreparation, bool) {
	uid, err := serviceOwner()
	if err != nil {
		return updatePreparation{}, false
	}
	store := updateStore{scope: updateStoreScope{subject.key.installation, c.cfg.Root, uid}}
	prep, plan, err := store.readUpdatePreparationSet(ctx, dir)
	prepared := updateTxnSubject{intent: plan.IntentID,
		key: updateTxnKey{prep.Initial.Scope.InstallationID, prep.OperationID, prep.Initial.Counter}, owner: prep.updateTxnOwner()}
	if err != nil || !updateTxnSameSubject(prepared, subject) {
		return updatePreparation{}, false
	}
	return prep, true
}
