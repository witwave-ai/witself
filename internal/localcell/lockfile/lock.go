// Package lockfile guards a transaction using a stable private lock file.
package lockfile

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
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

func validLocation(dir, name string) bool {
	return filepath.IsAbs(dir) && filepath.Clean(dir) == dir && !strings.ContainsRune(dir, 0) &&
		name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\:\x00")
}
