//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !windows

package lockfile

import "context"

// AcquireExisting refuses to acquire a lock on platforms without supported advisory locks.
func AcquireExisting(ctx context.Context, dir, name string) (*Guard, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, ErrUnsafe
}

// AcquireFirstUse refuses to create or acquire a lock on platforms without supported advisory locks.
func AcquireFirstUse(ctx context.Context, dir, name string) (*Guard, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, ErrUnsafe
}
