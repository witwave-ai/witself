//go:build !windows

package localcell

import (
	"context"
	"errors"
	"strconv"
	"time"
)

func (*Cell) terminateChild(_ context.Context, _ string, state ProcessState) error {
	if err := signalTerminate(state.PID); err != nil {
		return errors.New("cannot terminate local cell component")
	}
	return nil
}

func (*Cell) terminatePendingPostgres(context.Context, ProcessState) (bool, error) {
	return false, nil
}

func (c *Cell) stopPostgres(ctx context.Context, state ProcessState) error {
	ctx, cancel := c.deadline(ctx)
	defer cancel()

	// pg_ctl waits for postmaster.pid to disappear. Remember the process
	// before the command so a reused PID cannot extend the wait.
	var start string
	if state.PID > 1 {
		var err error
		start, _, err = processIdentity(state.PID)
		if err != nil {
			return err
		}
	}
	if err := c.pgCommand(ctx, "pg_ctl", "stop", "-D", c.path("pg"), "-m", "fast", "-w", "-t", strconv.Itoa(max(1, int(c.cfg.Timeout.Seconds())))); err != nil {
		return err
	}
	if start == "" {
		// Rollback may have no process record, or it already exited.
		return nil
	}
	return waitPostgresExit(ctx, state.PID, start)
}

// waitPostgresExit stops observing the original postmaster as soon as its
// process exits or the PID belongs to a different process.
func waitPostgresExit(ctx context.Context, pid int, start string) error {
	expired := false
	for {
		current, alive, err := processIdentity(pid)
		if err != nil || !alive || current != start {
			return err
		}
		if expired {
			return fixedCause("PostgreSQL did not exit after stop")
		}
		select {
		case <-ctx.Done():
			expired = true
		case <-time.After(25 * time.Millisecond):
		}
	}
}
