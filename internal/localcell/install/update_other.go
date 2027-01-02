//go:build !linux || !amd64

package install

import (
	"context"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

// Update requires the Linux amd64 service host. It looks at nothing.
func Update(context.Context, UpdateRequest) UpdateResult {
	return UpdateResult{Token: update.ResultRefused, Reason: update.ReasonPlatformNotSupported}
}
