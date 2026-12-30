package install

import (
	"errors"

	"github.com/witwave-ai/witself/internal/localcell"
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
	// These two say what the entry or the record service/binding.json needs. They
	// stand in place of RepairNone when the repair changed nothing, so they never
	// hide a fault.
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
// link directly below the root that names the activated generation's host. It is
// RepairEntryWritten also when the repair wrote the record service/binding.json,
// with or without the entry; RepairEntry's Binding and Alone tell them apart.
type RepairEntryState string

// The zero value is RepairEntryNotChecked.
const (
	RepairEntryNotChecked RepairEntryState = ""
	RepairEntryRight      RepairEntryState = "right"
	RepairEntryWritten    RepairEntryState = "written"
)

// RepairEntryCause says why the entry was not checked, or beside RepairEntryRight
// why the record service/binding.json was not. It is no reason of the repair: the
// fault repair runs after every one of them.
type RepairEntryCause string

// RepairCauseNone is the zero value. It also stands for a root without a
// manifest, which has no entry to speak of. RepairCauseNothing means that no
// generation is activated, or that an activation is pending. RepairCauseIncomplete
// means that the manifest stands without pg/PG_VERSION. It says nothing about
// RepairResult.Unfinished, which is proved under ownership.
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

// RepairBindingLeaf is RepairEntry's Leaf when RepairCauseBlocked is about the
// record in the installation's service folder and not about a name directly below
// the root.
const RepairBindingLeaf = trust.ServiceBindingLeaf

// RepairBindingState says what a repair knows about the record
// service/binding.json, when there is something to say about it.
type RepairBindingState string

// RepairBindingUnsaid is the zero value: the result is about the entry alone.
// RepairBindingUnsure means that the record's writing began, so it may have been
// changed. RepairBindingRefused means that the record could not be checked or
// written and was not touched. A cancelled command never has it.
const (
	RepairBindingUnsaid  RepairBindingState = ""
	RepairBindingWritten RepairBindingState = "written"
	RepairBindingUnsure  RepairBindingState = "unsure"
	RepairBindingRefused RepairBindingState = "refused"
)

// RepairEntry is the part of a RepairResult about the installation's entry and
// about the record service/binding.json.
type RepairEntry struct {
	State RepairEntryState
	Cause RepairEntryCause
	// Leaf is the name that RepairCauseBlocked is about, never a path: one
	// directly below the root, or RepairBindingLeaf.
	Leaf    string
	Binding RepairBindingState
	// Alone says that this repair did not touch the entry, so what it wrote or
	// may have changed is the record only.
	Alone bool
	// Cancelled says that the command was cancelled before the entry was
	// checked, or beside RepairEntryRight before the record was written. It is
	// set beside RepairNone only.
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
	// Entry says what happened to the installation's entry and to the record
	// service/binding.json before the fault repair.
	Entry RepairEntry
	// EndedAtEntry says that the repair ended before the fault repair, so it
	// says nothing about a fault.
	EndedAtEntry bool
}

// repairEntryOutcome is what the step before the fault repair knows about the
// entry and the record. The cause is the one found before the republication was
// tried; without one, a republication that was not tried has nothing to say. A
// reason that is not empty ends the repair: the entry or the record was written
// or may have been, and the command failed or was cancelled.
func repairEntryOutcome(tried bool, cause RepairEntryCause, got trust.RepublishResult, err error, cancelled bool) (RepairEntry, RepairReason) {
	var entry RepairEntry
	switch {
	case got.BindingWritten:
		entry.Binding = RepairBindingWritten
	case got.BindingMayHaveWritten:
		entry.Binding = RepairBindingUnsure
	case got.BindingRefused && !cancelled:
		entry.Binding = RepairBindingRefused
	}
	switch {
	case !tried && cause == RepairCauseNone:
		return RepairEntry{}, ""
	case got.Written, got.BindingWritten, err != nil && (got.MayHaveWritten || got.BindingMayHaveWritten):
		if got.Written || got.BindingWritten {
			entry.State = RepairEntryWritten
		}
		entry.Alone = !got.Written && !got.MayHaveWritten
		switch {
		case cancelled:
			return entry, RepairNotStopped
		case err != nil:
			return entry, RepairWriteFailed
		}
		return entry, ""
	case got.Leaf != "":
		entry.Cause, entry.Leaf = RepairCauseBlocked, got.Leaf
		return entry, ""
	case got.Right:
		entry.State = RepairEntryRight
		switch {
		case err != nil && cancelled:
			entry.Cancelled = got.BindingDue
		case errors.Is(err, localcell.ErrUpdateOpen):
			entry.Cause = RepairCauseMaintenance
		case err != nil:
			entry.Cause = RepairCauseUnreadable
		}
		return entry, ""
	case cancelled:
		return RepairEntry{Cancelled: true}, ""
	case !tried:
		return RepairEntry{Cause: cause}, ""
	}
	switch {
	case errors.Is(err, trust.ReasonInstallationBusy):
		cause = RepairCauseBusy
	case errors.Is(err, localcell.ErrUpdateOpen):
		cause = RepairCauseMaintenance
	case errors.Is(err, trust.ReasonHandoffTransition):
		cause = RepairCauseNothing
	case errors.Is(err, trust.ReasonInstallationOutdated), errors.Is(err, trust.ReasonInstallationRegressed):
		cause = RepairCauseReinstall
	default:
		cause = RepairCauseUnreadable
	}
	entry.Cause = cause
	return entry, ""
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
