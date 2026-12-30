package install

import (
	"context"
	"errors"
	"os"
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

// Repair restores a missing or outdated entry of an installed cell and then the
// record service/binding.json, and after that it clears the cell's fault while no
// service host runs. It starts nothing, asks no service manager and keeps the
// requested state.
//
// The republication and the fault repair hold nothing between them. An entry or
// a record that cannot be checked does not stop the fault repair. Only when one
// of the two was or may have been written does the command end there, if a write
// or a look of the republication then failed or the command was cancelled.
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
	// The maintenance read is advice for the republication alone. The verb takes
	// no operation lock and reads no pending update for it.
	var republish bool
	var cause RepairEntryCause
	switch cell.MaintenanceAdvice() {
	case localcell.MaintenanceClear:
		republish, cause = repairEntryLooks(root)
	case localcell.MaintenanceActive:
		cause = RepairCauseMaintenance
	default:
		cause = RepairCauseUnreadable
	}
	var republished trust.RepublishResult
	var refused error
	var noDescriptor bool
	if republish {
		republished, refused = trust.Republish(ctx, root, id)
		noDescriptor = republished.Written && repairEntryUndescribed(root)
	}
	entry, ended := repairEntryOutcome(republish, cause, republished, refused, ctx.Err() != nil)
	entry.NoDescriptor = noDescriptor
	result := RepairResult{Reason: ended, MayHaveChanged: true, Entry: entry, EndedAtEntry: true}
	if ended == "" {
		repaired := cell.RepairFault(ctx, localcell.FaultRepairOptions{
			InstallationID: id,
			Binaries: func(ctx context.Context, d localcell.ServiceDescriptor) (localcell.Binaries, error) {
				return repairBinaries(ctx, root, id, d)
			},
		})
		result = RepairResult{
			Reason: RepairReason(repaired.Reason), Record: repaired.Record,
			DesiredState: repaired.DesiredState, Marked: repaired.Marked, Failures: repaired.Failures,
			JournalTailDiscarded:    repaired.JournalTailDiscarded,
			StaleBootRecordsRemoved: repaired.StaleBootRecordsRemoved,
			RecordWriteFinished:     repaired.RecordWriteFinished,
			MayHaveChanged:          repaired.MayHaveChanged,
			StepsTaken:              repaired.StepsTaken,
			Unfinished:              repaired.Unfinished,
		}.withEntry(entry)
	}
	result.InstallationID, result.Registration = id, RepairUnregistered
	// The record only selects the advice, so it cannot fail the repair.
	switch paths, err := readRegistration(root, id); {
	case err != nil:
		result.Registration = RepairRegistrationUnreadable
	case paths != (unitPaths{}):
		result.Registration, result.Unit = RepairRegistered, filepath.Base(paths.unit)
	}
	return result
}

// repairEntryLooks says whether the root looks complete enough to restore its
// entry, and if not, why. A root without a manifest is not spoken of. A manifest
// without pg/PG_VERSION is what an installation leaves that is cut off before
// the database is made, and a removal from its second step on.
func repairEntryLooks(root string) (republish bool, cause RepairEntryCause) {
	if there, cause := repairEntryLook(root, "manifest.json", RepairCauseNone); !there {
		return false, cause
	}
	return repairEntryLook(root, "pg/PG_VERSION", RepairCauseIncomplete)
}

// repairEntryLook looks at one name. Only a proven absence has the given cause.
func repairEntryLook(root, name string, absent RepairEntryCause) (there bool, cause RepairEntryCause) {
	_, err := os.Lstat(filepath.Join(root, name))
	switch {
	case err == nil:
		return true, RepairCauseNone
	case errors.Is(err, os.ErrNotExist):
		return false, absent
	}
	return false, RepairCauseUnreadable
}

// repairEntryUndescribed says that the root has no service record. A look that
// fails is no proof of that.
func repairEntryUndescribed(root string) bool {
	exists, err := removeHasDescriptor(root)
	return err == nil && !exists
}

// repairBinaries verifies and maps the stop programs of the generation named
// by the service binding. The caller holds the host lock.
func repairBinaries(ctx context.Context, root, id string, _ localcell.ServiceDescriptor) (localcell.Binaries, error) {
	binding, kind, err := readServiceBinding(root)
	if err != nil {
		return localcell.Binaries{}, err
	}
	if kind != bindingRecord {
		return localcell.Binaries{}, errors.New("install: service binding unavailable")
	}
	generation := binding.Generation
	executable := hostentry.HostExecutable(root, generation)
	observed, err := trust.ObserveHostStart(ctx, root, generation, executable)
	if err != nil {
		return localcell.Binaries{}, err
	}
	if observed.InstallationID != id {
		return localcell.Binaries{}, trust.ReasonInstallationInvalid
	}
	layout, err := hostentry.Map(root, observed.Generation)
	return layout.Config.Binaries, err
}
