package install

import (
	"context"
	"path/filepath"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/hostentry"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

// RepairSupported reports whether this platform has the service host.
const RepairSupported = true

// repairTimeout is the stop budget the service host itself uses.
const repairTimeout = 60 * time.Second

// Repair clears the fault of an installed cell while no service host runs. It
// starts nothing, asks no service manager and keeps the requested state.
func Repair(ctx context.Context, root string) RepairResult {
	unreadable := RepairResult{Reason: RepairStateUnreadable, Record: "installation"}
	root, err := lockfile.InstallationPhysicalPath(root)
	if err != nil {
		return unreadable
	}
	record, err := trust.OpenRemoval(root)
	if err != nil {
		return unreadable
	}
	id := record.ID()
	if record.Close() != nil {
		return unreadable
	}
	cell, err := localcell.New(localcell.Config{Root: root, Timeout: repairTimeout})
	if err != nil {
		return unreadable
	}
	repaired := cell.RepairFault(ctx, localcell.FaultRepairOptions{
		InstallationID: id,
		Binaries: func(ctx context.Context, d localcell.ServiceDescriptor) (localcell.Binaries, error) {
			return repairBinaries(ctx, root, id, d)
		},
	})
	result := RepairResult{
		Reason: RepairReason(repaired.Reason), InstallationID: id, Record: repaired.Record,
		DesiredState: repaired.DesiredState, Marked: repaired.Marked, Failures: repaired.Failures,
		JournalTailDiscarded:    repaired.JournalTailDiscarded,
		StaleBootRecordsRemoved: repaired.StaleBootRecordsRemoved,
		RecordWriteFinished:     repaired.RecordWriteFinished,
		MayHaveChanged:          repaired.MayHaveChanged,
		StepsTaken:              repaired.StepsTaken,
		Unfinished:              repaired.Unfinished,
		Registration:            RepairUnregistered,
	}
	// The record only selects the advice, so it cannot fail the repair.
	switch paths, err := readRegistration(root, id); {
	case err != nil:
		result.Registration = RepairRegistrationUnreadable
	case paths != (unitPaths{}):
		result.Registration, result.Unit = RepairRegistered, filepath.Base(paths.unit)
	}
	return result
}

// repairBinaries maps the stop programs of the recorded generation. The caller
// holds the host lock, which a lookup of the activated generation would take
// again, so this observes the record's own generation as a starting host does:
// the activation, every payload byte and the host's identity.
func repairBinaries(ctx context.Context, root, id string, d localcell.ServiceDescriptor) (localcell.Binaries, error) {
	observed, err := trust.ObserveHostStart(ctx, root, d.Payload.Generation, d.Payload.Host)
	if err != nil {
		return localcell.Binaries{}, err
	}
	if observed.InstallationID != id {
		return localcell.Binaries{}, trust.ReasonInstallationInvalid
	}
	layout, err := hostentry.Map(root, observed.Generation)
	return layout.Config.Binaries, err
}
