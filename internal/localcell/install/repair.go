package install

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
}
