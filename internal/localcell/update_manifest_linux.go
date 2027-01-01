//go:build linux

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"maps"
	"os"
	"path/filepath"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const errUpdateManifestMember fixedCause = "update_manifest_member"

// updateManifestBytes uses the ordinary reader's validation and the writer's
// encoding. The original's unrelated members are carried through as-is.
func updateManifestBytes(original []byte, target update.ManifestTuple) ([]byte, error) {
	m, err := readManifestBy(context.Background(), "", func(_ context.Context, _ string, dst any) error {
		if jsonv2.Unmarshal(original, dst, jsonv2.RejectUnknownMembers(true), json.FormatDurationAsNano(true)) != nil {
			return errUpdateManifestMember
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	switch {
	case !m.Installed:
		return nil, fixedCause("update_manifest_installed")
	case m.Cleanup != nil:
		return nil, fixedCause("update_manifest_cleanup")
	case m.RemovalRetained:
		return nil, fixedCause("update_manifest_removal_retained")
	case m.PrincipalLayoutVersion == 0:
		return nil, fixedCause("update_manifest_principal_layout_version")
	case !accountPattern.MatchString(m.AccountID):
		return nil, fixedCause("update_manifest_account_id")
	case m.LastVerifiedSchemaVersion < 1 || m.LastVerifiedSchemaVersion > target.LastVerifiedSchemaVersion:
		return nil, fixedCause("update_manifest_last_verified_schema_version")
	}
	m.PostgreSQLVersion, m.ServerVersion, m.WorkerVersion = target.PostgreSQLVersion, target.ServerVersion, target.WorkerVersion
	m.LastVerifiedSchemaVersion = target.LastVerifiedSchemaVersion
	data, err := json.MarshalIndent(m, "", "  ")
	var before, after map[string]json.RawMessage
	if err != nil || json.Unmarshal(original, &before) != nil || json.Unmarshal(data, &after) != nil ||
		!maps.EqualFunc(before, after, func(raw, _ json.RawMessage) bool { return string(raw) != "null" }) {
		return nil, errUpdateManifestMember
	}
	return append(data, '\n'), nil
}

type updateLandingNames uint8

const (
	updateNamesUnknown updateLandingNames = iota
	updateNamesNeither
	updateNamesManifest
	updateNamesComplete
)

func (s updateStore) withUpdateLandingNames(ctx context.Context, ticket update.MoveTicket, proof *updateLandingProof, original []byte, writing bool, hooks updateLandHooks, use func(updateLanding, []byte, bool) error) error {
	if !ticket.Valid() {
		return update.ErrMoveTicket
	}
	if writing && (proof == nil || proof.hold != s.hold || proof.ticket != ticket) {
		return errUpdateLandScope
	}
	next, err := updateManifestBytes(original, ticket.Target)
	if err != nil {
		return err
	}
	scope := s.updateLandingScope(ticket, writing)
	if err := scope(ctx); err != nil {
		return err
	}
	dirs, err := openUpdateLandParents(ticket, nil)
	defer closeUpdateLandDirs(dirs[:])
	if err != nil {
		return err
	}
	l := updateLanding{ticket: ticket, hooks: hooks, parents: dirs, check: func(ctx context.Context) error {
		var trees [3]*os.File
		defer closeUpdateLandDirs(trees[:])
		for i, parent := range dirs[:3] {
			if parent == nil {
				return errUpdateLandDirectory
			}
			pg, err := openUpdateLandDir(parent, "pg")
			trees[i] = pg
			if i == landCopy && !errors.Is(err, unix.ENOENT) || i != landCopy && err != nil {
				return errUpdateLandDirectory
			}
		}
		if writing {
			root, rootErr := trees[landRoot].Stat()
			source, sourceErr := trees[landSource].Stat()
			if rootErr != nil || sourceErr != nil || !os.SameFile(proof.root, root) || !os.SameFile(proof.source, source) {
				return errUpdateLandIdentity
			}
			if _, err := readUpdateLandOldControl(ctx, trees[landSource], ticket.OldControl); err != nil {
				return err
			}
		}
		return scope(ctx)
	}}
	if err := l.check(ctx); err != nil {
		return err
	}
	got, err := readUpdateStoreBytes(ctx, s.cell.path("manifest.json"))
	advanced := bytes.Equal(got, next)
	if err != nil || !advanced && !bytes.Equal(got, original) {
		return errUpdateStoreRecord
	}
	return use(l, next, advanced)
}

func (s updateStore) publishUpdateManifest(ctx context.Context, ticket update.MoveTicket, proof *updateLandingProof, original []byte, hooks updateLandHooks) error {
	return s.withUpdateLandingNames(ctx, ticket, proof, original, true, hooks, func(l updateLanding, next []byte, advanced bool) error {
		path := s.cell.path("manifest.json")
		match := func(want []byte) bool {
			got, err := readUpdateStoreBytes(ctx, path)
			return err == nil && bytes.Equal(got, want)
		}
		if err := s.publishUpdateLandingRecord(ctx, l, l.parents[landRoot], s.scope.Root, "manifest.json", next, advanced, func() bool { return match(original) }); err != nil {
			return err
		}
		m, err := readManifest(ctx, s.scope.Root)
		encoded, encodeErr := json.MarshalIndent(m, "", "  ")
		if err != nil || encodeErr != nil || !bytes.Equal(append(encoded, '\n'), next) || !match(next) {
			err = errUpdateStoreRecord
		} else {
			err = l.check(ctx)
		}
		s.hold.failUpdatePublication(err)
		return err
	})
}

func (s updateStore) publishUpdateLandingRecord(ctx context.Context, l updateLanding, dir *os.File, path, name string, next []byte, advanced bool, prior func() bool) (err error) {
	effect := func(site string, work func() error) {
		if err == nil {
			err = l.updateLandEffect(ctx, site, errUpdateStoreRecord, work)
			s.hold.failUpdatePublication(err)
		}
	}
	target := filepath.Join(path, name)
	var identity os.FileInfo
	matches := func(path string) bool {
		info, _ := updateLockNamedFile(path)
		return sameUpdateLogFile(identity, info)
	}
	syncDir := func() error {
		if !matches(target) {
			return errUpdateStoreRecord
		}
		return dir.Sync()
	}
	if !advanced {
		publishUpdateRecordTemp(path, next, syncDir, effect, func(pending string, synced os.FileInfo) error {
			identity = synced
			if !prior() || !matches(pending) {
				return errUpdateStoreRecord
			}
			fd := int(dir.Fd())
			return unix.Renameat(fd, filepath.Base(pending), fd, name)
		})
	} else {
		f, err := openUpdateOwnerRecord(ctx, target)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		identity, _ = f.Stat()
		effect("record-sync", func() error { return syncFile(f) })
		effect("directory-sync", syncDir)
	}
	return err
}
