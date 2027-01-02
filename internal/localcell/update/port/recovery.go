package port

import (
	"context"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

// Fence records the observed maintenance mark.
type Fence struct {
	Generation  int
	OperationID string
	Since       time.Time
}

// Prefix describes the observed operation log and fence. Its digest covers
// the complete prefix without asserting that the prefix has been synced.
type Prefix struct {
	InstallationID                                                       string
	Owner                                                                update.OwnerEvidence
	Absent, Competing, CleanupOnly, TornOpener, TornTail, UpdateComplete bool
	Operation, Step, UpdateID, ClosureID, ClosureLine, Tail              string
	CompleteBytes, Length, Padding                                       int64
	Digest                                                               [32]byte
	Lines                                                                []string
	Fence                                                                *Fence
}

// Versions contains the reported version lines of the target programs.
type Versions struct {
	PostgreSQL, Server, Worker string
}

// Recovery provides the readings, opening settlement, and forward, abort and
// closing steps shared by a command and a starting host. A host may record an
// abort and complete disposal under its starting hold.
type Recovery struct {
	ReadPrefix func(context.Context) (Prefix, error)
	// Normalize reads with a zero subject or performs one due normalization
	// effect for the observed subject. It accepts no caller-supplied step or choice.
	Normalize func(context.Context, Subject) (Opening, error)
	// An error of the call means that the whole reading failed and there are no facts.
	// A single fact that could not be read is no error of the call.
	ReadPhysical func(context.Context, Subject, update.NextSelection, Shortage) (Physical, error)
	// Settle takes at most one step of the last stage. Of the facts it reads only
	// Selection, Admission, Entry, Binding and Asker. The caller took them under
	// the same holds after its last effect: for a command from ObserveNames after
	// SettleHandoff, for a host from the sync and second reading of WithUpdateHost.
	// A step that is not its own comes back with Changed false, and then no byte
	// was written. After an error nothing is known about an effect, and the next
	// reading says what stands.
	Settle func(context.Context, Subject, update.NextFacts) (Settlement, error)
	// Forward takes at most one step after the definitive commit, up to complete
	// event 18. Of the facts it reads only Selection, Admission, Entry, Binding
	// and Asker, and the caller took them under the same holds after its last
	// effect. The shortage is the one that the call before reported, or zero. The
	// function judges one image of the journal against the recorded facts that it
	// gets. It must not call another member of the port, because one reading runs
	// at a time. A step that this call does not own comes back with Changed false,
	// and then no byte was written. After an error nothing is known about an
	// effect, and the next reading says what stands.
	Forward            func(context.Context, Subject, update.NextFacts, Shortage, func(Switch) (update.HandoffSelection, error)) (Forwarded, error)
	ReadTargetVersions func(context.Context) (Versions, error)
	// UseTarget is called once per scope before the first private start. The same
	// four values may be passed again. The version lines may all be empty until
	// the first issue of the ticket and may be filled together once.
	UseTarget func(context.Context, Target) error
	// Each abort step asks its judge to compare freshly settled facts with the
	// already durable journal. The judge runs inside the step's scope and
	// cannot call another port member.
	DecideAbort         func(context.Context, Subject, func(Switch) (update.HandoffSelection, error)) error
	BackOut             func(context.Context, Subject, func(Switch) (update.HandoffSelection, error)) error
	DisposeAbortReserve func(context.Context, Subject, func(Switch) (update.HandoffSelection, error)) error
	// ReadSwitch reads the saved switch image without making effects.
	ReadSwitch func(context.Context, Subject) (Switch, error)
}
