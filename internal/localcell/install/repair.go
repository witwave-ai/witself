package install

import (
	"errors"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

// RepairReason is one closed, value-free result of a fault repair. The names
// that localcell also uses have the same values there.
type RepairReason string

// RepairRepaired and RepairNone are successes. MayHaveChanged records that a
// step reached possible effects. Cancellation remaps write failed, binaries
// unavailable and an unproved open operation to not stopped. Incomplete work
// proved under ownership keeps the open-operation result.
const (
	RepairRepaired            RepairReason = "repaired"
	RepairNone                RepairReason = "none"
	RepairRecordWritePending  RepairReason = "record_write_pending"
	RepairBusy                RepairReason = "busy"
	RepairHostRunning         RepairReason = "host_running"
	RepairUnsupported         RepairReason = "unsupported"
	RepairMaintenance         RepairReason = "maintenance"
	RepairOperationOpen       RepairReason = "operation_open"
	RepairStateUnreadable     RepairReason = "state_unreadable"
	RepairBinariesUnavailable RepairReason = "binaries_unavailable"
	RepairNotStopped          RepairReason = "not_stopped"
	RepairWriteFailed         RepairReason = "write_failed"
	// These two say what the entry needs. They stand in place of RepairNone when
	// the repair changed nothing, so they never hide a fault.
	RepairEntryBlocked      RepairReason = "entry_blocked"
	RepairReinstallRequired RepairReason = "reinstall_required"
)

// RepairRegistration says what the cell's registration record holds. It says
// nothing about the service manager, which a repair never asks.
type RepairRegistration string

// The record is written before the manager is changed and outlives a disabled
// unit, so a recorded unit can be missing or disabled.
const (
	RepairUnregistered           RepairRegistration = "none"
	RepairRegistered             RepairRegistration = "recorded"
	RepairRegistrationUnreadable RepairRegistration = "unreadable"
)

// RepairEntryState says what a repair knows about the installation's entry, the
// link directly below the root that names the activated generation's host.
type RepairEntryState string

// The zero value is RepairEntryNotChecked.
const (
	RepairEntryNotChecked RepairEntryState = ""
	RepairEntryRight      RepairEntryState = "right"
	RepairEntryWritten    RepairEntryState = "written"
)

// RepairEntryCause says why the entry was not checked. It is no reason of the
// repair: the fault repair runs after every one of them.
type RepairEntryCause string

// RepairCauseNone is the zero value. It also stands for a root without a
// manifest, which has no entry to speak of. RepairCauseNothing means that no
// generation is activated, or that an activation is pending. RepairCauseIncomplete
// means that the manifest stands without the database's directory. It says
// nothing about RepairResult.Unfinished, which is proved under ownership.
const (
	RepairCauseNone        RepairEntryCause = ""
	RepairCauseBusy        RepairEntryCause = "busy"
	RepairCauseMaintenance RepairEntryCause = "maintenance"
	RepairCauseNothing     RepairEntryCause = "nothing_to_republish"
	RepairCauseBlocked     RepairEntryCause = "blocked"
	RepairCauseReinstall   RepairEntryCause = "reinstall_required"
	RepairCauseUnreadable  RepairEntryCause = "unreadable"
	RepairCauseIncomplete  RepairEntryCause = "incomplete"
)

// RepairEntry is the entry's part of a RepairResult.
type RepairEntry struct {
	State RepairEntryState
	Cause RepairEntryCause
	// Leaf is the name directly below the root that RepairCauseBlocked is about,
	// never a path.
	Leaf string
	// Cancelled says that the command was cancelled before the entry was
	// checked. It is set beside RepairNone only.
	Cancelled bool
	// NoDescriptor says that the entry was written below a root without a
	// service record, as a removal that was cut off leaves it.
	NoDescriptor bool
}

// RepairResult reports the reason, the last read and the observed and possible effects.
type RepairResult struct {
	Reason         RepairReason
	InstallationID string
	// Record names the record behind RepairStateUnreadable, never its content.
	Record string
	// DesiredState is the value found, running or stopped. A repair keeps it.
	DesiredState string
	// Marked and Failures are the two halves of the fault, as found.
	Marked, Failures        bool
	JournalTailDiscarded    bool
	StaleBootRecordsRemoved bool
	RecordWriteFinished     bool
	// MayHaveChanged is false when the repair wrote nothing at all.
	MayHaveChanged bool
	// StepsTaken says that the steps after the decision began: records may have
	// changed and programs may have been stopped.
	StepsTaken bool
	// Unfinished records an incomplete installation or unfinished operation
	// proved under ownership. Earlier steps may already have changed the cell.
	Unfinished   bool
	Registration RepairRegistration
	// Unit is the recorded unit's name, validated against the installation ID.
	Unit string
	// Entry says what happened to the installation's entry before the fault
	// repair.
	Entry RepairEntry
	// EndedAtEntry says that the repair ended before the fault repair, so it
	// says nothing about a fault.
	EndedAtEntry bool
}

// repairEntryOutcome is what the step before the fault repair knows about the
// entry. The cause is the one found before the republication was tried; without
// one, a republication that was not tried has nothing to say. A reason that is
// not empty ends the repair: the entry was written or may have been, and the
// command failed or was cancelled.
func repairEntryOutcome(tried bool, cause RepairEntryCause, got trust.RepublishResult, err error, cancelled bool) (RepairEntry, RepairReason) {
	switch {
	case !tried && cause == RepairCauseNone:
		return RepairEntry{}, ""
	case err != nil && got.MayHaveWritten && cancelled:
		return RepairEntry{}, RepairNotStopped
	case err != nil && got.MayHaveWritten:
		return RepairEntry{}, RepairWriteFailed
	case got.Written && cancelled:
		return RepairEntry{State: RepairEntryWritten}, RepairNotStopped
	case got.Written:
		return RepairEntry{State: RepairEntryWritten}, ""
	case got.Right:
		return RepairEntry{State: RepairEntryRight}, ""
	case got.Leaf != "":
		return RepairEntry{Cause: RepairCauseBlocked, Leaf: got.Leaf}, ""
	case cancelled:
		return RepairEntry{Cancelled: true}, ""
	case !tried:
		return RepairEntry{Cause: cause}, ""
	}
	switch {
	case errors.Is(err, trust.ReasonInstallationBusy):
		cause = RepairCauseBusy
	case errors.Is(err, trust.ReasonHandoffTransition):
		cause = RepairCauseNothing
	case errors.Is(err, trust.ReasonInstallationOutdated), errors.Is(err, trust.ReasonInstallationRegressed):
		cause = RepairCauseReinstall
	default:
		cause = RepairCauseUnreadable
	}
	return RepairEntry{Cause: cause}, ""
}

// withEntry adds the entry to the fault repair's result. Only a RepairNone that
// changed nothing gives way to what the entry needs.
func (r RepairResult) withEntry(entry RepairEntry) RepairResult {
	r.MayHaveChanged = r.MayHaveChanged || entry.State == RepairEntryWritten
	switch {
	case r.Reason != RepairNone:
		entry.Cancelled = false
	case r.MayHaveChanged:
	case entry.Cause == RepairCauseBlocked:
		r.Reason = RepairEntryBlocked
	case entry.Cause == RepairCauseReinstall:
		r.Reason = RepairReinstallRequired
	}
	r.Entry = entry
	return r
}
