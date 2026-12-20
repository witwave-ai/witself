//go:build !linux

package install

import "context"

// Remove is supported only on Linux.
func Remove(context.Context, RemoveRequest) (RemoveResult, error) {
	return RemoveResult{}, RemoveUnsupported
}
