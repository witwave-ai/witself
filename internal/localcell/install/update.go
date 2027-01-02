package install

import (
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

// UpdateRequest supplies all authority for one run of the update command.
type UpdateRequest struct {
	Command update.ResultCommand // ResultApply or ResultDiscard.
	Root    string
	// An empty SetDir continues the pending update. Only ResultApply reads it.
	SetDir string
	// Only ResultDiscard reads these two words of the person.
	Operation, Confirmation string
	Roots                   []trust.PublicKey
	Clock                   trust.Clock
	ReleaseTag              string // The running program's own release; empty for a development build.
}

// UpdateResult says how one run of the update command ended. It names no path.
// An empty member means that nobody has read it; the sentence then speaks
// without it.
type UpdateResult struct {
	Token   update.ResultToken
	Reason  update.ResultReason
	Success bool // The second answer of update.FinalUpdateResult.

	InstallationID string
	Operation      string // The ID of the update that the answer is about.
	Installed      string // The release tag that the update starts from.
	Target         string // The release tag that it goes to.
	Object         string // A name inside the installation, for leftover_unexplained, or, for cell_differs, the ID of the checkpoint that stands in the way.

	Stopped   bool // The person or the system ended the run.
	SetUnused bool // An update was open, so the given component set was not used.
	NoSpace   bool // The last step lacked room, also with the whole reserve.

	HostRunning bool // The service host answered after busy.

	Registration       RepairRegistration
	Unit, DesiredState string
}
