package install

// StatusResult describes the recorded installation, even during removal.
type StatusResult struct {
	InstallationID, AccountID, State, Endpoint string
	Ready                                      bool
}

// StatusReason is a value-free refusal to inspect the installation.
type StatusReason string

func (r StatusReason) Error() string { return "status: " + string(r) }

// Status refusals distinguish a missing record from an unreadable cell.
const (
	StatusUnsupported    StatusReason = "unsupported"
	StatusRequestInvalid StatusReason = "request_invalid"
	StatusNotInstalled   StatusReason = "not_installed"
	StatusUnreadable     StatusReason = "unreadable"
	StatusCancelled      StatusReason = "cancelled"
)
