package trust

import (
	"context"
	"errors"
	"os"
	"sync"
	"sync/atomic"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

// WithUpdateHost reads the complete trust records of a starting installation.
// The caller retains its existing host lock and operation pair through return.
// validateOperation checks that the pair still belongs to the physical root.
// The callback receives detached evidence and a scoped journal revalidation.
func WithUpdateHost(ctx context.Context, host *lockfile.Guard, validateOperation func(context.Context, string) error, root, expectedID string, work func(UpdateObservation, func(HandoffJournal) error) error) (result error) {
	if host == nil || validateOperation == nil || expectedID == "" || work == nil {
		return ReasonInstallationInvalid
	}
	view, err := openInstallationView(root, os.Lstat)
	if err != nil {
		return err
	}
	defer func() { _ = view.release() }()
	location := InstallationFenceLocations(root)[sessionFenceCount-1]
	check := func(ctx context.Context) error {
		if ctx.Err() != nil {
			return ReasonStateIO
		}
		if err := validateOperation(ctx, root); err != nil {
			// The operation pair can return a filesystem error naming a held file.
			if _, ok := errors.AsType[*os.PathError](err); ok {
				return ReasonInstallationInvalid
			}
			return err
		}
		if view.id != expectedID || !view.matches() || !installationStructureWith(root, view.lstat, installationFile) {
			return ReasonInstallationInvalid
		}
		if host.RevalidateAt(ctx, location.Dir, location.Name) != nil {
			return ReasonInstallationInvalid
		}
		return nil
	}
	observation, err := readUpdateTrust(ctx, view, check)
	if err != nil {
		return err
	}

	var mu sync.Mutex
	var closed atomic.Bool
	var failed error
	revalidate := func(expected HandoffJournal) error {
		mu.Lock()
		defer mu.Unlock()
		if closed.Load() {
			return ReasonInstallationInvalid
		}
		if failed == nil {
			failed = revalidateUpdateJournal(ctx, root, expected, check)
		}
		return failed
	}
	defer func() {
		closed.Store(true)
		mu.Lock()
		defer mu.Unlock()
		if failed == nil {
			failed = check(context.WithoutCancel(ctx))
		}
		if result == nil {
			result = failed
		}
	}()
	return work(observation, revalidate)
}
