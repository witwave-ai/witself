//go:build !linux || !amd64

package install

import "context"

// Start requires the Linux amd64 service host.
func Start(context.Context, string) (ServiceResult, error) {
	return ServiceResult{}, ServiceUnsupported
}

// Register requires the Linux amd64 service host.
func Register(context.Context, string) (ServiceResult, error) {
	return ServiceResult{}, ServiceUnsupported
}
