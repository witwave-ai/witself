//go:build !linux

package install

import "context"

// Status is unavailable on this platform.
func Status(context.Context, string) (StatusResult, error) {
	return StatusResult{}, StatusUnsupported
}

// UpdateStatus has nothing to say on this platform.
func UpdateStatus(context.Context, string, string, bool) UpdateStatusResult {
	return UpdateStatusResult{}
}

// RegisteredCells finds nothing: only Linux keeps a cell as a systemd unit.
func RegisteredCells(context.Context) []RegisteredCell { return nil }
