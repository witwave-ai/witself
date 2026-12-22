//go:build !linux

package hostentry

import (
	"context"
	"errors"
)

// Prepare refuses service preparation on unsupported platforms.
func Prepare(context.Context, string, string) error {
	return errors.New("localcell: managed service host is unsupported")
}
