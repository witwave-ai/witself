//go:build !linux || !amd64

package install

import "context"

// Install refuses targets without managed installation.
func Install(context.Context, Request) (Result, error) { return Result{}, &Error{Reason: Unsupported} }
