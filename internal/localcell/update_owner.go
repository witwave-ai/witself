//go:build linux

package localcell

import (
	"context"
	"io"
	"os"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

const errUpdateOwnerUnreadable fixedCause = "localcell: update owner member unreadable"

func (c *Cell) readUpdateStableOwner(ctx context.Context, hold *UpdateHold) (update.StableOwner, updateTxnReason) {
	if hold == nil || hold.directories[0].name != c.cfg.Root || hold.Revalidate(ctx) != nil {
		return update.StableOwner{}, updateTxnMissingExclusion
	}
	for range 2 {
		owner, err := c.loadUpdateStableOwner(ctx)
		if hold.Revalidate(ctx) != nil {
			return update.StableOwner{}, updateTxnMissingExclusion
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
		return decodeLocalRecord(f, dst)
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
