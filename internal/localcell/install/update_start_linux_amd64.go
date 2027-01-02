package install

import (
	"context"
	"errors"
	"os/signal"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

// StartAndRecover is Start, but it first finishes an open update or takes it
// back. An empty releaseTag names a development build, which leaves the update
// alone. recovering may be nil. It is called before each try to recover, and
// what it returns is called after that try.
func StartAndRecover(ctx context.Context, root, releaseTag string, recovering func() (done func())) (ServiceResult, error) {
	s := serviceLaunch{serviceCalls: recoveringCalls(releaseTag, recovering)}
	return s.launchResult(ctx, false, s.start(ctx, root))
}

// RegisterAndRecover is Register with the same difference.
func RegisterAndRecover(ctx context.Context, root, releaseTag string, recovering func() (done func())) (ServiceResult, error) {
	return recoveringCalls(releaseTag, recovering).run(ctx, root, true)
}

func recoveringCalls(releaseTag string, recovering func() (done func())) serviceCalls {
	calls := serviceDefaults()
	if releaseTag == "" {
		return calls
	}
	calls.update = func(ctx context.Context, root, installationID string) (updateEnd, error) {
		if recovering != nil {
			defer recovering()()
		}
		entered, _, answer, err := recoverUpdate(ctx, root, installationID)
		return updateEndOf(entered, answer.Token, answer.Reason, answer.Target), err
	}
	return calls
}

// updateEnd is what a launch keeps of its one recovery.
type updateEnd struct {
	entered, held, failed bool
	program               string // The release whose program reads what this one cannot.
}

func updateEndOf(entered bool, token update.ResultToken, reason update.ResultReason, target string) updateEnd {
	end := updateEnd{entered: entered, held: token == update.ResultHeld}
	if reason == update.ReasonRecordsNotReadable {
		end.program = target
	}
	return end
}

// meetUpdate runs the recovery of an open update and says whether the status
// is worth another look. That status decides, not the recovery's answer:
//
//   - not committed: taken back, and the old release starts
//   - committed: finished, and the new release starts
//   - held before the commit, unclear, unreadable, without room, or a process
//     may still live: the line stays open, so the launch says unfinished
//   - closed with a name that lags, or a fence without a line: no recovery here
//   - a lock is busy, as beside a waiting host of an old release: a pause of
//     the launch's one budget, then another look
//   - a host that recovers by itself, or an update command: the status is busy
//   - another installation at this root: refused by the ID, nothing changed
//   - the caller ends ctx: a recovery that was entered still goes on to its end
//
// Nobody can block the other: a command tries each lock once and lets all go.
func (s *serviceLaunch) meetUpdate(ctx context.Context) bool {
	if s.update == nil || s.updateEnd != nil || !s.updateOpen(ctx) {
		return false
	}
	// A caller that gives its own subscription back meanwhile wants the next
	// stop to end the process, so the one of start must not hold it here.
	if s.stops != nil {
		signal.Stop(s.stops)
	}
	end, err := s.update(ctx, s.root, s.result.InstallationID)
	s.keepStops()
	if !end.entered && errors.Is(err, trust.ReasonInstallationBusy) {
		return s.launchWait(ctx)
	}
	// Once only: an update that stays open would otherwise never end the loop.
	end.failed = err != nil
	s.updateEnd = &end
	return true
}

// updateOpen asks for the open line of an update. Every other reason for an
// unfinished installation is no. An ended ctx does not change the answer.
func (s *serviceLaunch) updateOpen(ctx context.Context) bool {
	cell, err := localcell.New(localcell.Config{Root: s.root, Timeout: time.Minute})
	if err != nil {
		return false
	}
	i, err := cell.Inspect(ctx)
	return err == nil && i.Interrupted != nil && i.Interrupted.Operation == "update"
}

// tellUpdate fills what the advice of a failed launch needs, with one look at
// the end, because an update can also be opened behind the status loop.
func (s *serviceLaunch) tellUpdate(ctx context.Context, reason ServiceReason) {
	switch reason {
	case ServiceUnfinished, ServiceBusy, ServiceRegisteredUnhealthy:
	default:
		return
	}
	if s.update == nil || !s.updateOpen(ctx) {
		return
	}
	s.result.UpdateOpen = true
	if s.updateEnd != nil {
		s.result.UpdateHeld, s.result.UpdateProgram = s.updateEnd.held, s.updateEnd.program
	}
}
