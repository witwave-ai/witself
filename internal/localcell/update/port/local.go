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

// Local provides the local observations scoped to one command callback.
type Local struct {
	Recovery
	ReadClaims func(context.Context) (map[string]update.StageMember, error)
	ReadVolume func(context.Context) (Volume, error)
}
