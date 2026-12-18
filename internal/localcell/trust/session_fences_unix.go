//go:build linux || darwin

package trust

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

const sessionFenceCount = 4

type sessionFenceGuard interface {
	Revalidate(context.Context) error
	Close() error
}

// sessionFences retains the leaf guards for one owner. The owner serializes
// revalidation and release.
type sessionFences struct {
	guards []sessionFenceGuard
}

// acquireSessionFences expects a canonical private root already validated by
// its caller. These guards only coordinate access to the four existing locks.
func acquireSessionFences(ctx context.Context, root string) (*sessionFences, error) {
	return acquireSessionFencesWith(ctx, root, func(ctx context.Context, dir, name string) (sessionFenceGuard, error) {
		guard, err := lockfile.AcquireExisting(ctx, dir, name)
		if err != nil {
			return nil, err
		}
		return guard, nil
	})
}

// InstallationFenceLocations returns the session fence locations in acquisition
// order. The root must be a validated canonical absolute path. The function
// describes the locations without accessing the filesystem.
func InstallationFenceLocations(root string) [4]struct{ Dir, Name string } {
	return [sessionFenceCount]struct{ Dir, Name string }{
		{Dir: filepath.Join(root, "payload"), Name: ".handoff.lock"},
		{Dir: filepath.Join(root, "trust"), Name: ".trust-state.lock"},
		{Dir: filepath.Join(root, "channel"), Name: ".channel-receipt.lock"},
		{Dir: root, Name: ".service-host.lock"},
	}
}

func acquireSessionFencesWith(ctx context.Context, root string, acquire func(context.Context, string, string) (sessionFenceGuard, error)) (_ *sessionFences, err error) {
	locks := InstallationFenceLocations(root)
	held := &sessionFences{guards: make([]sessionFenceGuard, 0, len(locks))}
	defer func() {
		if err != nil {
			err = errors.Join(err, held.close())
		}
	}()
	for _, lock := range locks {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		guard, err := acquire(ctx, lock.Dir, lock.Name)
		if err != nil {
			return nil, err
		}
		held.guards = append(held.guards, guard)
	}
	if err := held.revalidate(ctx); err != nil {
		return nil, err
	}
	return held, nil
}

func (held *sessionFences) revalidate(ctx context.Context) error {
	if held == nil || len(held.guards) != sessionFenceCount {
		return errors.Join(lockfile.ErrUnsafe, ctx.Err())
	}
	return revalidateSessionFenceGuards(ctx, held.guards)
}

func (held *sessionFences) close() error {
	if held == nil {
		return nil
	}
	guards := held.guards
	held.guards = nil
	err := revalidateSessionFenceGuards(context.Background(), guards)
	for i := len(guards) - 1; i >= 0; i-- {
		err = errors.Join(err, guards[i].Close())
	}
	return err
}

func revalidateSessionFenceGuards(ctx context.Context, guards []sessionFenceGuard) error {
	var err error
	for _, guard := range guards {
		err = errors.Join(err, guard.Revalidate(ctx))
	}
	return err
}
