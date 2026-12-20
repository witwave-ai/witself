//go:build !linux

package install

import "context"

// Status is unavailable on this platform.
func Status(context.Context, string) (StatusResult, error) {
	return StatusResult{}, StatusUnsupported
}
