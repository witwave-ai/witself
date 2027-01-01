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

// Local provides the local observations and staging records scoped to one command callback.
type Local struct {
	Recovery
	ReadClaims         func(context.Context) (map[string]update.StageMember, error)
	ReadVolume         func(context.Context) (Volume, error)
	ReadSource         func(context.Context, Source) (Layouts, error)
	WriteStageClaim    func(context.Context, update.StageClaim) error
	IssueStageTicket   func(context.Context, []update.StageClaim, update.StageObservation) error
	SettleStageTicket  func(context.Context, string) (update.StageMember, error)
	SweepStageRecord   func(context.Context, string, update.StageObservation) error
	ConsumeStageClaim  func(context.Context, update.StageClaim, update.StageObservation) error
	AdvanceStageTicket func(context.Context, string, update.StageObservation) error
	// UseTarget is called once per scope before the first private start. The same
	// four values may be passed again. The version lines may all be empty until
	// the first issue of the ticket and may be filled together once.
	UseTarget func(context.Context, Target) error
	// AdmitCold checks the stopped source after the caller has admitted its pair.
	// The registration reader reports two empty paths for proved absence.
	AdmitCold func(context.Context, func(context.Context) (string, string, error)) error
}
