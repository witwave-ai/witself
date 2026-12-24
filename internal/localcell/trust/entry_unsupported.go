//go:build !linux && !darwin

package trust

import "context"

// Republish refuses targets without installation sessions.
func Republish(context.Context, string) error { return ReasonWrongPlatform }
