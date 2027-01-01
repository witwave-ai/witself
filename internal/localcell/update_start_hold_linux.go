package localcell

import (
	"context"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

type startingUpdateHold struct {
	root     string
	guard    *lockfile.Guard
	pair     *UpdateHold
	starting bool
}

func (h *startingUpdateHold) RevalidateInstallation(ctx context.Context, root string) error {
	if h == nil || root != h.root {
		return lockfile.ErrUnsafe
	}
	return h.guard.RevalidateAt(ctx, root, ".service-host.lock")
}

func (h *startingUpdateHold) RevalidateHostSession(ctx context.Context, root string) error {
	if h == nil || root != h.root {
		return lockfile.ErrUnsafe
	}
	return h.guard.RevalidateAt(ctx, root, ".service-host.lock")
}

// WithStartingUpdate borrows a starting host's lifetime guard and operation pair.
// It scopes prefix and target version reads to use, while the caller retains ownership of both holds.
func (c *Cell) WithStartingUpdate(ctx context.Context, hold *UpdateHold, guard *lockfile.Guard, expectedID string, use func(port.Recovery) error) error {
	if c == nil || hold == nil || !hold.starting || guard == nil || expectedID == "" || use == nil {
		return errUpdateStoreScope
	}
	authority := &startingUpdateHold{root: c.cfg.Root, guard: guard, pair: hold, starting: true}
	return c.withUpdateStore(ctx, hold, authority, authority, expectedID, func(scope *updateCommandScope) error {
		return use(port.Recovery{ReadPrefix: scope.readCommandPrefix, ReadTargetVersions: scope.readCommandTargetVersions})
	})
}
