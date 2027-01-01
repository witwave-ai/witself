//go:build !linux

package localcell

import "context"

// DispatchUpdateProcessHelper leaves command dispatch to the caller on this platform.
func DispatchUpdateProcessHelper(context.Context) {}
