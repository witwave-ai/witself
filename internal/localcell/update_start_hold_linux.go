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
// It scopes recovery to use, while the caller retains ownership of both holds.
func (c *Cell) WithStartingUpdate(ctx context.Context, hold *UpdateHold, guard *lockfile.Guard, expectedID string, use func(port.Recovery) error) error {
	if c == nil || hold == nil || !hold.starting || guard == nil || expectedID == "" || use == nil {
		return errUpdateStoreScope
	}
	authority := &startingUpdateHold{root: c.cfg.Root, guard: guard, pair: hold, starting: true}
	return c.withUpdateStore(ctx, hold, authority, authority, expectedID, func(scope *updateCommandScope) error {
		// Normalize settles the authenticated prefix (even beside a foreign fence),
		// trims only a proved torn suffix and replays or syncs the exact fence. It
		// appends no line and chooses no direction. ReadPhysical only syncs the
		// already settled log and its directory. Both stay within A2.1 and A2.2.
		// Settle removes the reserve, writes the terminal record, removes the fence
		// and closes the line (A2.4 and A2.11). Forward takes the steps between the
		// commit and event 18, including any permitted recovery start. Both refuse
		// the asker of a command. The abort members record the decision and take
		// back only the effects it covers, including the disposal remainder.
		// Staging, activation and names stay separate.
		return use(port.Recovery{
			ReadPrefix:         scope.readCommandPrefix,
			Normalize:          scope.normalizeCommandOpening,
			ReadPhysical:       scope.readCommandPhysical,
			Settle:             scope.settleCommandUpdate,
			Forward:            scope.forwardCommandUpdate,
			ReadTargetVersions: scope.readCommandTargetVersions,
			UseTarget:          scope.useCommandTarget,

			DecideAbort:         scope.decideCommandAbort,
			BackOut:             scope.backOutCommandAbort,
			DisposeAbortReserve: scope.releaseCommandAbort,
			// ReadSwitch makes no effect and gives the host the image that distinguishes C from X.
			ReadSwitch: scope.readCommandSwitch,
		})
	})
}
