// Package install manages local cell installations.
package install

import "github.com/witwave-ai/witself/internal/localcell"

// RemoveRequest identifies an installation by both location and identity.
type RemoveRequest struct {
	Root           string
	InstallationID string
}

// RemoveResult includes the account whenever the manifest could be read.
type RemoveResult struct {
	DirectoryAdvice   localcell.ServiceDirectoryAdvice `json:"-"`
	AccountID         string
	HostRunning       bool // The host holds the service lock.
	HostLockMissing   bool // Offline inspection could not take a missing lock.
	RecordLockMissing bool // A unit is recorded without a descriptor, and the host lock is missing.
	ProcessRunning    bool // The host lock was free and every live child matched.
	ManagerCanStop    bool // Beside ProcessRunning: the cell has a descriptor, so a removal that reaches the user manager may be able to stop the process.
	ProcessUnverified bool // A live recorded process could not be identified as this installation's.
	BindingUnusable   bool // PostgreSQL may run, and the only record that could name its programs is missing or damaged.
	Offline           bool // Removal finished without the systemd user manager.
}

// RemoveReason is a fixed refusal without paths, identifiers or program output.
type RemoveReason string

func (r RemoveReason) Error() string { return "remove: " + string(r) }

// Reasons through RemoveServiceConflict leave the installation unchanged.
// RemoveBusy and RemoveCancelled may follow PostgreSQL record recovery,
// a child or service stop, or service unregistration.
// RemoveFailed can mean partial deletion.
const (
	RemoveUnsupported        RemoveReason = "unsupported"
	RemoveRequestInvalid     RemoveReason = "request_invalid"
	RemoveNotInstalled       RemoveReason = "not_installed"
	RemoveOtherInstallation  RemoveReason = "other_installation"
	RemoveForeignContent     RemoveReason = "foreign_content"
	RemoveUnreadable         RemoveReason = "unreadable"
	RemoveUnfinished         RemoveReason = "unfinished"
	RemoveManagerUnavailable RemoveReason = "manager_unavailable"
	RemoveBindingUnreadable  RemoveReason = "service_binding_unreadable"
	RemoveServiceConflict    RemoveReason = "service_conflict"
	RemoveBusy               RemoveReason = "busy"
	RemoveCancelled          RemoveReason = "cancelled"
	RemoveFailed             RemoveReason = "failed"
)
