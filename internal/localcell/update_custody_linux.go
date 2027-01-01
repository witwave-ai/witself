package localcell

import (
	"context"
	"errors"
	"maps"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const errUpdateCustody fixedCause = "update_custody"

var updateCustodyEffect = func(_ string, effect func() error) error { return effect() }

// After the definitive commit and settled event 17, the restricted programs
// depart, the proof login is removed, final SQL is recorded and PostgreSQL
// stops. Settle custody before checking room and proving and sealing the move
// ticket. A durable ticket proceeds to the moves, publication and event 18.
func (s updateStore) settleUpdateCustody(ctx context.Context, key updateTxnKey, stop updatePGStopResult) error {
	if s.cold == nil || !updateProcessHolds(ctx, s) {
		return errUpdateTicketHeld
	}
	gone := stop.allGone
	if gone == nil {
		return errUpdateCustody
	}
	started := false
	err := s.withUpdateOperation(ctx, key, func(parent *os.File, prep updatePreparation) error {
		scope := updatePermitScope{key.installation, key.operation, key.generation, prep.Data}
		permits, err := readUpdatePermits(ctx, s.scope.Root, scope)
		if err != nil || !maps.Equal(permits, gone.permits) {
			return errUpdateCustody
		}
		_, seen, err := s.readUpdateTicketProgress(ctx, prep)
		if err != nil || seen.progress.head.revision != 17 {
			return errUpdateCustody
		}
		c := updateCopySession{ctx: ctx, store: s, key: key, prep: prep, parent: parent}
		c.dir, err = c.openDirectory(parent, updateCopyDirectory)
		if err != nil {
			return err
		}
		defer func() { _ = c.dir.Close() }()
		inventory, _, _, err := c.readUpdateTicketInventory(seen)
		if err != nil {
			return err
		}
		final, err := s.readUpdateFinalSQL(ctx, key, gone.lastPG.Intent.Attempt)
		if errors.Is(err, os.ErrNotExist) {
			target, err := s.readUpdateSQL(ctx, key, update.SQLStart{}, false)
			raw, bytesErr := target.Bytes()
			if err != nil || bytesErr != nil || !updateTicketSQLTargetMatches(seen, update.Digest(raw)) {
				return errUpdateCustody
			}
			return errUpdateTicketEvidence
		}
		if err != nil || !updateTicketSQLTargetMatches(seen, final.Previous) {
			return errUpdateCustody
		}
		return c.settleUpdateCopyCustody(ctx, inventory, func() error {
			return s.removeUpdatePGSettings(ctx, scope, stop, inventory)
		}, &started)
	})
	if err == nil {
		return nil
	}
	held := updateProcessHolds(ctx, s)
	if started {
		s.hold.failUpdatePublication(errUpdateCustody)
	}
	if !held {
		return errUpdateTicketHeld
	}
	if err == errUpdateTicketEvidence {
		return err
	}
	return errUpdateCustody
}

func (c *updateCopySession) settleUpdateCopyCustody(ctx context.Context, inventory checkpointInventory, settings func() error, started *bool) error {
	seen := make(map[string]unix.Stat_t)
	var run, credentials *os.File
	absent, err := updateCustodyAbsent(c.dir, "run")
	if err != nil {
		return err
	}
	if !absent {
		allowed := make(map[string]checkpointInventoryEntry)
		for _, entry := range inventory.Entries {
			if entry.Path == "run" || strings.HasPrefix(entry.Path, "run/") {
				allowed[entry.Path] = entry
			}
		}
		run, err = c.openDirectory(c.dir, "run")
		if err != nil {
			return err
		}
		defer func(f *os.File) { _ = f.Close() }(run)
		var st unix.Stat_t
		if allowed["run"].Type != "dir" || unix.Fstat(int(run.Fd()), &st) != nil ||
			c.scan(run, "run", uint64(st.Dev), allowed, seen, true) != nil {
			return errUpdateCustody
		}
		if before, ok := seen["run/credentials"]; ok {
			credentials, err = c.openDirectory(run, "credentials")
			if err != nil {
				return err
			}
			defer func(f *os.File) { _ = f.Close() }(credentials)
			if unix.Fstat(int(credentials.Fd()), &st) != nil || !sameUpdateCustodyEntry(before, st) {
				return errUpdateCustody
			}
		}
	}
	logAbsent, err := updateCustodyAbsent(c.parent, "postgres.log")
	var log unix.Stat_t
	if err == nil && !logAbsent {
		log, err = updateCopyStat(c.parent, "postgres.log")
	}
	if err != nil || !logAbsent && !updateCopyMember(log, uint64(log.Dev), false, updateProcessLogLimit) {
		return errUpdateCustody
	}
	held := func() bool {
		return updateProcessHolds(ctx, c.store) &&
			updateCopyNamed(c.store.hold.directories[0], "journal/updates/"+c.key.operation, c.parent, true) &&
			updateCopyNamed(c.parent, updateCopyDirectory, c.dir, true) &&
			(run == nil || updateCopyNamed(c.dir, "run", run, true)) &&
			(credentials == nil || updateCopyNamed(run, "credentials", credentials, true))
	}
	effect := func(site string, apply func() error) error {
		return updateCustodyEffect(site, func() error {
			if !held() {
				return errUpdateCustody
			}
			return apply()
		})
	}
	settleRun := func(opened **os.File, prefix string, parent *os.File, site string) error {
		dir := *opened
		if dir == nil {
			return nil
		}
		for _, rel := range slices.Sorted(maps.Keys(seen)) {
			if path.Dir(rel) != prefix || rel == "run/credentials" {
				continue
			}
			name := path.Base(rel)
			if effect("credential-unlink", func() error {
				current, err := updateCopyStat(dir, name)
				if err != nil || !sameUpdateCopySource(seen[rel], current) {
					return errUpdateCustody
				}
				return unix.Unlinkat(int(dir.Fd()), name, 0)
			}) != nil {
				return errUpdateCustody
			}
		}
		err := effect(site, func() error { return unix.Unlinkat(int(parent.Fd()), path.Base(prefix), unix.AT_REMOVEDIR) })
		*opened = nil
		return err
	}

	*started = true
	if effect("settings", settings) != nil ||
		settleRun(&credentials, "run/credentials", run, "credentials-rmdir") != nil ||
		settleRun(&run, "run", c.dir, "run-rmdir") != nil || effect("copy-sync", c.dir.Sync) != nil {
		return errUpdateCustody
	}
	if !logAbsent && effect("log-unlink", func() error {
		current, err := updateCopyStat(c.parent, "postgres.log")
		if err != nil || !sameUpdateCustodyEntry(log, current) || current.Nlink != 1 {
			return errUpdateCustody
		}
		return unix.Unlinkat(int(c.parent.Fd()), "postgres.log", 0)
	}) != nil {
		return errUpdateCustody
	}
	if effect("operation-sync", c.parent.Sync) != nil {
		return errUpdateCustody
	}
	if absent, err := readUpdateCustody(c.parent, c.dir); err != nil || !absent || !held() {
		return errUpdateCustody
	}
	return nil
}

func sameUpdateCustodyEntry(a, b unix.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Mode == b.Mode && a.Uid == b.Uid
}

func updateCustodyAbsent(dir *os.File, name string) (bool, error) {
	var st unix.Stat_t
	err := unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if err == unix.ENOENT {
		return true, nil
	}
	return false, err
}

func readUpdateCustody(parent, copyDir *os.File) (bool, error) {
	settings, settingsErr := updateCustodyAbsent(parent, updatePGConfigDir)
	log, logErr := updateCustodyAbsent(parent, "postgres.log")
	run, runErr := updateCustodyAbsent(copyDir, "run")
	return settings && log && run, errors.Join(settingsErr, logErr, runErr)
}
