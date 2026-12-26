//go:build !linux && !darwin

package trust

import "context"

// Republish refuses targets without installation sessions.
func Republish(context.Context, string, string) (RepublishResult, error) {
	return RepublishResult{}, ReasonWrongPlatform
}
