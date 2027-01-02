// Package lockfile guards a transaction using a stable private lock file.
package lockfile

import (
	"context"
	"errors"
	"sync"
)

var (
	// ErrBusy indicates another handle holds the validated lock.
	ErrBusy = errors.New("lockfile: lock is busy")
	// ErrUnsafe indicates the lock could not be safely acquired, checked, or released.
	ErrUnsafe = errors.New("lockfile: lock refused")
	// ErrAbsent means the final lock name was missing under the validated private directory.
	ErrAbsent = errors.New("lockfile: lock is absent")
)

type heldLock interface {
	revalidate() error
	release() error
}

type guardState struct {
	// The acquisition location is immutable and shared by all guard copies.
	dir  string
	name string
	mu   sync.Mutex
	lock heldLock
}

// Guard holds an acquired lock until Close. Copies share the same lifetime.
// A caller should defer Close as soon as an acquisition succeeds.
type Guard struct {
	state *guardState
}

// Revalidate checks the held lock and its current private path before admission.
// The caller still owns the guard if the check fails.
func (g *Guard) Revalidate(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if g == nil || g.state == nil {
		return ErrUnsafe
	}
	state := g.state
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.lock == nil {
		return ErrUnsafe
	}
	if err := state.lock.revalidate(); err != nil {
		return err
	}
	return ctx.Err()
}

// RevalidateAt checks that the guard holds the exact named location and revalidates it.
func (g *Guard) RevalidateAt(ctx context.Context, dir, name string) error {
	if g == nil || g.state == nil || g.state.dir != dir || g.state.name != name {
		return ErrUnsafe
	}
	return g.Revalidate(ctx)
}

// Close unlocks and closes the held handle once. It leaves the file in place.
func (g *Guard) Close() error {
	if g == nil || g.state == nil {
		return nil
	}
	state := g.state
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.lock == nil {
		return nil
	}
	lock := state.lock
	state.lock = nil
	return lock.release()
}
