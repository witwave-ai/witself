package install

import "github.com/witwave-ai/witself/internal/localcell/update"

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

	Registration       RepairRegistration
	Unit, DesiredState string
}
