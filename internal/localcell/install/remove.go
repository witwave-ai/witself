// Package install manages local cell installations.
package install

// RemoveRequest identifies an installation by both location and identity.
type RemoveRequest struct {
	Root           string
	InstallationID string
}

// RemoveResult includes the account whenever the manifest could be read.
type RemoveResult struct {
	AccountID string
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
	RemoveServiceConflict    RemoveReason = "service_conflict"
	RemoveBusy               RemoveReason = "busy"
	RemoveCancelled          RemoveReason = "cancelled"
	RemoveFailed             RemoveReason = "failed"
)
