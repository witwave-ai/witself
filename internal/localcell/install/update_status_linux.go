package install

import (
	"context"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/run"
)

// UpdateStatus says what the records show of the last update, after Status has returned.
// For an open update beside a lock that was free before, it tries the operation lock once
// without waiting or creating it. Beside a taken lock an open update is busy. A closed
// one is still named, and a running host alone makes no status busy.
func UpdateStatus(ctx context.Context, root, installation string, busy bool) UpdateStatusResult {
	root, err := lockfile.InstallationPhysicalPath(root)
	if err != nil {
		return UpdateStatusResult{}
	}
	record, err := trust.OpenRemoval(root)
	if err != nil {
		return UpdateStatusResult{}
	}
	id := record.ID()
	cell, err := localcell.New(localcell.Config{Root: root})
	if record.Close() != nil || err != nil || installation != "" && installation != id {
		return UpdateStatusResult{}
	}
	got, err := run.ReadStatus(ctx, id, busy, cell.ReadUpdateStatus, func(ctx context.Context) (trust.UpdateObservation, error) {
		return trust.ObserveUpdateStatus(ctx, root, id)
	})
	if err != nil || got.Token == "" {
		return UpdateStatusResult{}
	}
	if !busy && !got.Reading.Closed {
		if inspection, err := cell.Inspect(ctx); err == nil && inspection.Locked {
			got.Token, got.Reason = update.JudgeUpdateStatus(got.Reading, "", "", true)
		}
	}
	if ctx.Err() != nil {
		return UpdateStatusResult{}
	}
	return UpdateStatusResult{UpdateResult{Token: got.Token, Reason: got.Reason, InstallationID: id, Operation: got.Reading.Operation.ID,
		Installed: got.Reading.Installed, Target: got.Reading.Release}, got.Reading.Record, got.Reading.Server}
}
