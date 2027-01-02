package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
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
	return repair(ctx, root, nil)
}

func repair(ctx context.Context, root string, beforeEntrySession func()) RepairResult {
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
	// The first looks are advice for republication alone.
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
	tried := republish
	if republish {
		republished, tried, cause, refused = republishRepairEntry(ctx, cell, root, id, beforeEntrySession)
		noDescriptor = republished.Written && repairEntryUndescribed(root)
	}
	entry, ended := repairEntryOutcome(tried, cause, republished, refused, ctx.Err() != nil)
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

func republishRepairEntry(ctx context.Context, cell *localcell.Cell, root, id string, beforeSession func()) (result trust.RepublishResult, tried bool, cause RepairEntryCause, err error) {
	var none trust.RepublishResult
	record, err := trust.HoldInstallation(ctx, root)
	if err != nil {
		return none, true, RepairCauseNone, err
	}
	defer func() { _ = record.Close() }()
	if record.ID() != id {
		return none, true, RepairCauseNone, trust.ReasonInstallationInvalid
	}
	revalidate, release, err := holdRepairEntryPair(ctx, cell, root)
	if errors.Is(err, localcell.ErrLocked) || errors.Is(err, lockfile.ErrBusy) {
		return none, true, RepairCauseNone, trust.ReasonInstallationBusy
	}
	if err != nil {
		return none, true, RepairCauseNone, err
	}
	defer release()
	check := func(ctx context.Context) error {
		if err := record.RevalidateInstallation(ctx, root); err != nil {
			return err
		}
		switch cell.OrdinaryWriterAdvice(ctx, revalidate) {
		case localcell.MaintenanceClear:
			return nil
		case localcell.MaintenanceActive:
			return localcell.ErrUpdateOpen
		case localcell.MaintenanceCancelled:
			return ctx.Err()
		default:
			return trust.ReasonStateIO
		}
	}
	if err := check(ctx); err != nil {
		return none, true, RepairCauseNone, err
	}
	if beforeSession != nil {
		beforeSession()
	}
	if whole, cause := repairEntryLooks(root); !whole {
		return none, false, cause, nil
	}
	result, err = trust.Republish(ctx, root, id, check)
	return result, true, RepairCauseNone, err
}

// holdRepairEntryPair takes the strict existing pair unless a lock name is
// already missing. On a partial installation it holds any surviving lock and
// checks that the missing names stay absent. Neither path creates a lock.
func holdRepairEntryPair(ctx context.Context, cell *localcell.Cell, root string) (func(context.Context, string) error, func(), error) {
	names := [2]string{filepath.Join(root, ".owner.lock"), filepath.Join(root, "run", "operation.lock")}
	var missing [2]bool
	for i, name := range names {
		info, err := os.Lstat(name)
		missing[i] = errors.Is(err, os.ErrNotExist)
		if err != nil && !missing[i] {
			return nil, nil, err
		}
		if info != nil && info.Mode() != 0o600 {
			return nil, nil, lockfile.ErrUnsafe
		}
	}
	if !missing[0] && !missing[1] {
		hold, err := cell.HoldUpdate(ctx)
		if err != nil {
			return nil, nil, err
		}
		return hold.RevalidatePair, func() { _ = hold.Close() }, nil
	}
	run := filepath.Dir(names[1])
	runInfo, err := os.Lstat(run)
	if err != nil && (!missing[1] || !errors.Is(err, os.ErrNotExist)) {
		return nil, nil, err
	}
	if runInfo != nil && !privateRepairRun(runInfo) {
		return nil, nil, lockfile.ErrUnsafe
	}
	runPresent := runInfo != nil
	var held [2]*lockfile.Guard
	release := func() {
		for i := len(held) - 1; i >= 0; i-- {
			_ = held[i].Close()
		}
	}
	for i, name := range names {
		if missing[i] {
			continue
		}
		guard, err := lockfile.AcquireExisting(ctx, filepath.Dir(name), filepath.Base(name))
		if err != nil {
			release()
			return nil, nil, err
		}
		held[i] = guard
	}
	return func(ctx context.Context, path string) error {
		if path != root {
			return lockfile.ErrUnsafe
		}
		// A held operation lock checks its directory identity through the
		// guard below. An absent lock needs a fresh absence in a private run
		// directory, or continued absence of the whole run directory.
		currentRun, err := os.Lstat(run)
		if !runPresent {
			if !errors.Is(err, os.ErrNotExist) {
				return lockfile.ErrUnsafe
			}
		} else if err != nil || !privateRepairRun(currentRun) {
			return lockfile.ErrUnsafe
		}
		for i, name := range names {
			info, err := os.Lstat(name)
			if held[i] != nil {
				if err != nil || info.Mode() != 0o600 {
					return lockfile.ErrUnsafe
				}
				if err := held[i].Revalidate(ctx); err != nil {
					return err
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return lockfile.ErrUnsafe
			}
		}
		return nil
	}, release, nil
}

func privateRepairRun(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.Mode() == os.ModeDir|0o700 && stat.Uid == uint32(os.Geteuid())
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
