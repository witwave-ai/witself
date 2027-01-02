package localcell

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

// These names repeat trust's entry names because trust and hostentry cannot
// be imported here.
const (
	updateMarkEntry     = "witself-service-host"
	updateMarkEntryNext = ".witself-service-host.next"
)

// readUpdateMark only observes names and records. The caller holds the
// operation lock, or the installation record lock when a begun removal has
// deleted the operation lock. Without a hold the answer is advice.
func (c *Cell) readUpdateMark(ctx context.Context) (update.NextProof, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	other := func(err error) (update.NextProof, error) {
		if err != nil {
			return 0, err
		}
		return update.NextOther, nil
	}
	look := func(path string, directory bool) (update.NextProof, error) {
		info, err := os.Lstat(path)
		switch {
		case errors.Is(err, os.ErrNotExist):
			return update.NextAbsent, nil
		case err != nil:
			return 0, errors.Unwrap(err) // Lstat returns a PathError.
		case directory && privateDir(path, false) == nil, !directory && info.Mode().IsRegular():
			return update.NextExact, nil
		default:
			return update.NextOther, nil
		}
	}
	folders := func(root string, names ...string) (update.NextProof, error) {
		for _, name := range names {
			root = filepath.Join(root, name)
			if found, err := look(root, true); found != update.NextExact {
				return found, err
			}
		}
		return update.NextExact, nil
	}
	pg, err := look(c.path("pg"), true)
	if err != nil || pg == update.NextOther {
		return pg, err
	}
	if pg == update.NextExact {
		mark, err := look(c.path("pg", "PG_VERSION"), false)
		if mark == update.NextExact {
			return update.NextAbsent, nil
		}
		if mark != update.NextAbsent {
			return mark, err
		}
	}
	m, err := readManifest(ctx, c.cfg.Root)
	if errors.Is(err, os.ErrNotExist) {
		return update.NextOther, nil
	}
	if err != nil {
		return 0, err
	}
	if !m.Installed || m.RemovalRetained {
		return update.NextOther, nil
	}
	if found, err := look(c.path("journal"), true); err != nil || found == update.NextOther {
		return found, err
	}
	progress, err := c.readJournal(ctx, &journalUpdateEvidence{ctx: ctx})
	if err != nil {
		return 0, err
	}
	if progress.pending != nil && progress.pending.Operation == "install" {
		return update.NextOther, nil
	}
	fence, err := c.readMaintenanceFence(ctx)
	if err != nil {
		return 0, err
	}
	var operation string
	if progress.pending != nil && progress.pending.Operation == "update" {
		operation = progress.updateID
	}
	if fence != nil {
		if operation != "" && operation != fence.OperationID {
			return update.NextOther, nil
		}
		operation = fence.OperationID
	}
	if operation != "" {
		copyPG, err := folders(c.path("journal"), "updates", operation, "copy", "pg")
		if err != nil || copyPG == update.NextOther {
			return copyPG, err
		}
		if copyPG == update.NextExact {
			if pg != update.NextAbsent {
				return update.NextOther, nil
			}
			root := c.path("journal", "updates", operation)
			path := filepath.Join(root, "move.json")
			if found, err := look(path, false); found != update.NextExact {
				return other(err)
			}
			unreadable := errors.New("cannot read local cell move ticket")
			data, err := readRegular(ctx, openPrivateReader, func(info os.FileInfo) bool {
				return info.Size() <= 1<<20 && privatePassword(path, info)
			}, path, unreadable, unreadable, unreadable)
			if errors.Is(err, os.ErrNotExist) {
				return update.NextOther, nil
			}
			if err != nil {
				return 0, err
			}
			ticket, err := update.ReadMoveTicket(data)
			if err != nil || ticket.InstallationID != m.InstallationID || ticket.Root != c.cfg.Root ||
				ticket.OperationID != operation || fence != nil && ticket.Generation != fence.Generation {
				return update.NextOther, nil
			}
			if found, err := folders(root, "source", "pg"); found != update.NextExact {
				return other(err)
			}
			for _, dir := range []string{"source", "copy"} {
				if found, err := look(filepath.Join(root, dir, "pg", "PG_VERSION"), false); found != update.NextExact {
					return other(err)
				}
			}
			return update.NextAbsent, nil
		}
	}
	for _, entry := range []string{updateMarkEntry, updateMarkEntryNext} {
		if found, err := look(c.path(entry), false); found != update.NextAbsent {
			return other(err)
		}
	}
	service, err := look(c.path("service"), true)
	if service == update.NextExact {
		service, err = look(c.path("service", "descriptor.json"), false)
	}
	if service != update.NextAbsent {
		return other(err)
	}
	return update.NextExact, nil
}
