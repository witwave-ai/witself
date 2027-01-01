// Package port defines values and scoped calls for the local update boundary.
package port

import (
	"context"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

// Installation revalidates the held installation record against a physical root.
type Installation interface {
	RevalidateInstallation(context.Context, string) error
}

// HostSession revalidates the writer session against a physical root.
type HostSession interface {
	RevalidateHostSession(context.Context, string) error
}

// Volume records the available space and inodes at the held root.
type Volume struct {
	BlockSize, AvailableBlocks, FreeInodes uint64
}

// Source identifies the selected row and the signed versions of its release.
type Source struct {
	Generation, Receipt, Commitment string
	PostgreSQL                      string
	Core                            uint64
}

// Layouts holds the cell and principal layouts needed to admit a release pair.
type Layouts struct {
	Cell, Principals int
}

// Target names the accepted pg_controldata digest and the trimmed version lines
// of the target PostgreSQL, server and worker programs.
type Target struct {
	Control, PostgreSQL, Server, Worker string
}

// Subject identifies an authenticated update. A closed update has no generation.
type Subject struct {
	ID         string
	Generation int
}

// Opening contains observations of the operation prefix. Zero fields are unread.
type Opening struct {
	Subject              Subject
	Mark, Prefix, Suffix update.NextProof
	Operation            update.NextOperation
	Fence                update.NextFence
	Events               update.NextCount
	Closed, Changed      bool
}

// Shortage reports the bytes and inodes still needed by a settlement step.
// Zero means no shortage was reported. First return all working space, then
// release settlement pieces for what is still missing. Release nothing unless
// the reserve covers the whole need.
type Shortage struct {
	Bytes, Inodes uint64
}

// Physical is the held reading of the update's local facts.
type Physical struct {
	Facts update.NextFacts
	Cause error // The first error from a single reader, for reporting only.
	Short bool  // The reported shortage exceeds this operation's remaining reserve.
}

// Settlement answers one call of Settle. Step and Reason are the judge's answer
// to the reading of this call. Cause is the one of Physical, for reporting only.
type Settlement struct {
	Step    update.NextStep
	Reason  update.NextReason
	Cause   error
	Changed bool // This call made an effect.
	Closed  bool // This very call wrote and synced the closing line.
}

// Forwarded answers one call of Forward. Step and Reason are the judge's answer
// to this reading. Cause reports a physical finding or the ticket room refusal.
type Forwarded struct {
	Step     update.NextStep
	Reason   update.NextReason
	Cause    error
	Changed  bool     // This call made an effect.
	Shortage Shortage // Room still missing, including after a working-space return.
	Held     bool     // Not even the whole remaining reserve makes room for the step.
}

// Switch holds what one open update recorded about its two journal replacements.
type Switch struct {
	Subject             Subject
	Before              string // The exact saved journal image.
	Source, Target      string
	Document, Installed string // The target anchor.
	Member              update.HostMember
	Limit, Count        uint64 // Count includes only complete events.
	Later               bool   // A later record is not proved absent.
	Binding             update.Binding
}

// Final is the last reading after the last step of a command.
type Final struct {
	Opening   Opening
	Direction update.NextOperation // Only for a closed update.
	Switch    Switch               // Only for a closed update.
	Stopped   error                // Nil if every recorded program is proved gone.
}

// Preparation supplies the admitted selection and the measured space budget.
type Preparation struct {
	Journal                                      string
	Source, Target                               update.Set
	SchemaFrom, SchemaTo                         update.Schemas
	Migration, PostgreSQL                        string
	Channel, ChannelAction                       string
	SourceGeneration, SourceEntry, SourceReceipt string
	TargetGeneration                             string
	TargetDocument, TargetInstalled              string
	Host                                         update.HostMember
	OtherRows                                    string
	TargetStaged                                 bool
	WorkingBytes, SettlementBytes, BlockSize     uint64
}

// StageRoom holds what the trust side measured for staging one target. Object
// names an entry that stands in the way, relative to the installation.
type StageRoom struct {
	Revision, Rows, TrustBytes        uint64
	Folders, FolderBytes, TargetBytes uint64
	BindingBasis, BindingMovements    uint64
	Images                            [4]uint64
	TreeBlocks, TreeNames             uint64
	Staged, Fits                      bool
	Object                            string
}

// Room holds the approved amounts and what the copy and staging still need.
type Room struct {
	WorkingBytes, SettlementBytes, BlockSize uint64
	DueBlocks, DueNames, CopyNames           uint64
}

// Prepared identifies the newly published preparation.
type Prepared struct {
	UpdateID   string
	Generation uint64
}

// Program names one file of the target below the root. Path has slashes and no
// leading one. Digest is the lower-case sha256 of the file.
type Program struct{ Path, Digest string }

// Programs are the target's three programs that the command starts.
type Programs struct{ PostgreSQL, Server, Worker Program }

// Published is the classified outcome of one handoff publication.
// Neither or both marks mean that it is not proved.
type Published struct{ Replaced, NotReplaced bool }

// Direction is what the switch gate allows after a publication. Zero means stop.
type Direction struct{ Commit, Forward, GiveUp, Hold bool }

// Round holds one proved candidate for the duration of its callback. The
// callback may use the trust session. The port allows one reading at a time,
// so the callback must leave its other members alone.
type Round struct {
	Binding      string
	CheckSource  func(context.Context) error
	Proof        func(update.SwitchMoment) update.SwitchProof
	Resolve      func(update.SwitchMoment, Published) Direction
	Abandon      func() Direction
	AppendCommit func(context.Context, func(Switch) (update.HandoffSelection, error)) (Shortage, error)
	Release      func(context.Context) error
}

// Local provides the local observations and effects scoped to one command callback.
type Local struct {
	Recovery
	ReadSwitch func(context.Context, Subject) (Switch, error)
	ReadFinal  func(context.Context) (Final, error)
	// Each abort step asks its judge to compare freshly settled facts with the
	// already durable journal. The judge runs inside the step's scope and
	// cannot call another port member.
	DecideAbort         func(context.Context, Subject, func(Switch) (update.HandoffSelection, error)) error
	BackOut             func(context.Context, Subject, func(Switch) (update.HandoffSelection, error)) error
	DisposeAbortReserve func(context.Context, Subject, func(Switch) (update.HandoffSelection, error)) error
	ReadClaims          func(context.Context) (map[string]update.StageMember, error)
	ReadVolume          func(context.Context) (Volume, error)
	ReadSource          func(context.Context, Source) (Layouts, error)
	WriteStageClaim     func(context.Context, update.StageClaim) error
	IssueStageTicket    func(context.Context, []update.StageClaim, update.StageObservation) error
	SettleStageTicket   func(context.Context, string) (update.StageMember, error)
	SweepStageRecord    func(context.Context, string, update.StageObservation) error
	ConsumeStageClaim   func(context.Context, update.StageClaim, update.StageObservation) error
	AdvanceStageTicket  func(context.Context, string, update.StageObservation) error
	// AdmitCold checks the stopped source after the caller has admitted its pair.
	// The registration reader reports two empty paths for proved absence.
	AdmitCold func(context.Context, func(context.Context) (string, string, error)) error
	// Room asks for a preparation without its three amounts and writes nothing.
	// The callback gets WORK, the block size and the standing claims.
	Room    func(context.Context, Preparation, func(context.Context, uint64, map[string]update.StageMember) (StageRoom, error)) (Room, error)
	Reap    func(context.Context) error
	Prepare func(context.Context, Preparation) (Prepared, error)
	Open    func(context.Context) error
	// Begin writes event 1 and the fence, Quiesce the events 2 to 8. Behind Open
	// every error asks the caller to read the facts again and abort.
	Begin     func(context.Context) error
	Quiesce   func(context.Context) error
	StartCopy func(context.Context) error
	// The room checks ask for outstanding demand, including the stage tree,
	// in blocks and names. The callback gets WORK, the block size and whether
	// the reserve still needs to be allocated.
	CheckCopyRoom  func(context.Context, func(context.Context, uint64, bool) (uint64, uint64, error)) error
	CopyCold       func(context.Context) error
	CheckStageRoom func(context.Context, func(context.Context, uint64, bool) (uint64, uint64, error)) error
	// CheckSweptRoom measures the staging tree after the sweep with WORK and the allocation unit.
	CheckSweptRoom     func(context.Context, func(context.Context, uint64) (uint64, uint64, error)) error
	FinishCopy         func(context.Context, string) error
	CheckMigrationRoom func(context.Context) error
	CheckColdSource    func(context.Context) error
	// MeasureTarget returns the version lines of the three programs. It opens
	// and compares all three files before the first one runs.
	MeasureTarget func(context.Context, Programs) (Versions, error)
	// StartCandidate writes event 11 and starts the private PostgreSQL on the
	// copy. Event 11 is its one turn. Beside an error it can have started a server.
	StartCandidate func(context.Context, Program) error
	// MigrateCandidate carries out the one migration with the target's server
	// program, up to the durable event 12.
	MigrateCandidate func(context.Context, update.Pair, Program) error
	// ProveCandidate runs the restricted programs and lends the switch round.
	// A final scope error replaces the callback's error, even if WORK ended
	// after the intent and the commit stands. The caller keeps its own results.
	ProveCandidate func(context.Context, Programs, func(Round) error) error
}
