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

// Recovery provides the shared readers for local update state.
type Recovery struct {
	ReadPrefix         func(context.Context) (Prefix, error)
	ReadTargetVersions func(context.Context) (Versions, error)
}
