//go:build !linux || !amd64

package install

import "context"

// RepairSupported reports whether this platform has the service host.
const RepairSupported = false

// Repair requires the Linux amd64 service host.
func Repair(context.Context, string) RepairResult {
	return RepairResult{Reason: RepairUnsupported}
}
