package install

// StatusResult describes the recorded installation, even during removal.
type StatusResult struct {
	InstallationID, AccountID, State, Endpoint string
	Ready                                      bool
}

// UpdateStatusResult says what a passive reading shows of the last update.
// The zero value means that there is nothing to say.
type UpdateStatusResult struct {
	UpdateResult        // Token, Reason, InstallationID, Operation, Installed and Target.
	Record       string // The record that gave no answer, relative to the folder.
	Server       bool   // A private database server of this update still runs.
}

// RegisteredCell is a cell that has a unit in this login's systemd folder.
type RegisteredCell struct {
	Root string
	Open bool // An update of it runs now, or is held until a person decides.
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
