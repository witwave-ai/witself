package localcell

import (
	"cmp"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

type updateExitState uint8

const (
	updateExitUnknown updateExitState = iota
	updateExitNeverAuthorized
	updateExitDeparted
	updateExitStillThere
)

type updateExitReason uint8

const (
	updateExitAbort  updateExitReason = iota + 1 // durable abort decision
	updateExitCommit                             // verified commit and event 17
)

func validUpdateExitReason(reason updateExitReason) bool {
	return reason == updateExitAbort || reason == updateExitCommit
}

type updateAllGone struct {
	scope    updatePermitScope
	attempts []string
}

type updateExitResult struct {
	allGone *updateAllGone
	attempt string
	state   updateExitState
}

// An intent without a binding needs both the parent's departure and an empty
// census. An empty attempt directory can also be left before intent publication.
func classifyUpdateExit(state updatePermitState, process updateExitState, census censusAnswer) updateExitState {
	switch {
	case state == updatePermitNone && census == censusEmpty:
		return updateExitNeverAuthorized
	case state == updatePermitIntentOnly && process == updateExitDeparted && census == censusEmpty:
		return updateExitNeverAuthorized
	case state == updatePermitBound && process == updateExitDeparted:
		return updateExitNeverAuthorized
	case state == updatePermitPermitted && process == updateExitDeparted:
		return updateExitDeparted
	case (state == updatePermitIntentOnly || state == updatePermitBound || state == updatePermitPermitted) && process == updateExitStillThere:
		return updateExitStillThere
	default:
		return updateExitUnknown
	}
}

// A live answer owns a fresh pidfd. Any other answer has no open handle.
func openUpdateExitProcess(boot, current string, pid int, birth string, inspect func(int) (string, bool, error)) (updateExitState, int) {
	_, valid := update.PreparationWitnessFromLinuxLease(boot, birth, pid)
	if !valid || !validUpdateBarrierBoot(current) {
		return updateExitUnknown, -1
	}
	if boot != current {
		return updateExitDeparted, -1
	}
	fd, err := unix.PidfdOpen(pid, 0)
	if errors.Is(err, unix.ESRCH) {
		return updateExitDeparted, -1
	}
	if err != nil {
		return updateExitUnknown, -1
	}
	seen, alive, err := inspect(pid)
	_, valid = update.PreparationWitnessFromLinuxLease(current, seen, pid)
	state := updateExitUnknown
	if err == nil && (!alive || valid) {
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		n, pollErr := pollUpdateNow(fds)
		switch {
		case alive && seen != birth, pollErr == nil && fds[0].Revents&unix.POLLIN != 0:
			state = updateExitDeparted
		case alive && pollErr == nil && n == 0:
			return updateExitStillThere, fd
		}
	}
	_ = unix.Close(fd)
	return state, -1
}

func waitUpdateExitProcess(ctx context.Context, fd int, bound time.Duration) bool {
	deadline := time.Now().Add(bound)
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	for ctx.Err() == nil {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return true
		}
		interval := unix.NsecToTimespec(min(remaining, 25*time.Millisecond).Nanoseconds())
		n, err := unix.Ppoll(fds, &interval, nil)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil || n != 0 {
			return err == nil && fds[0].Revents&unix.POLLIN != 0
		}
	}
	return false
}

func (s updateStore) stopUpdateExitProcess(ctx context.Context, reason updateExitReason, postgres bool, observe func() (updateExitState, int),
	send func(int, unix.Signal, *unix.Siginfo, int) error, bound time.Duration) updateExitState {
	if !validUpdateExitReason(reason) {
		return updateExitUnknown
	}
	signals := []unix.Signal{unix.SIGTERM, unix.SIGKILL}
	if postgres {
		signals = []unix.Signal{unix.SIGINT} // PostgreSQL fast shutdown
	}
	state, fd := observe()
	for _, signal := range signals {
		if state != updateExitStillThere {
			return state
		}
		if !updateProcessHolds(ctx, s) {
			_ = unix.Close(fd)
			return updateExitUnknown
		}
		err := send(fd, signal, nil, 0)
		if err != nil && !errors.Is(err, unix.ESRCH) {
			_ = unix.Close(fd)
			return updateExitUnknown
		}
		waited := waitUpdateExitProcess(ctx, fd, bound)
		_ = unix.Close(fd)
		state, fd = observe()
		if !waited || ctx.Err() != nil {
			if fd >= 0 {
				_ = unix.Close(fd)
			}
			return updateExitUnknown
		}
	}
	if fd >= 0 {
		_ = unix.Close(fd)
	}
	return state
}

func updateExitOrder(role string) int {
	switch role {
	case "server", "worker":
		return 1
	case "helper", "migrator":
		return 2
	case "postmaster", "recovery":
		return 3
	default:
		return 0
	}
}

func (s updateStore) proveUpdateExit(ctx context.Context, scope updatePermitScope, reason updateExitReason) updateExitResult {
	if s.cell == nil {
		return updateExitResult{}
	}
	survey := s.cell.processSurvey(processCensusProc{})
	survey.root = s.cell.path("journal", "updates", scope.Operation)
	return s.proveUpdateExitWith(ctx, scope, reason, survey, unix.PidfdSendSignal, s.cell.cfg.Timeout)
}

func (s updateStore) proveUpdateExitWith(ctx context.Context, scope updatePermitScope, reason updateExitReason, survey *processSurvey,
	send func(int, unix.Signal, *unix.Siginfo, int) error, bound time.Duration) updateExitResult {
	if !validUpdateExitReason(reason) || s.cell == nil || s.hold == nil || !updateProcessHolds(ctx, s) {
		return updateExitResult{}
	}
	root := s.cell.cfg.Root
	dir := updatePermitDir(root, scope.Operation)
	if dir == "" || survey == nil || survey.root != filepath.Dir(dir) || survey.blind() != "" || !s.checkUpdatePermitScope(ctx, survey.root, scope) {
		return updateExitResult{}
	}
	permits, err := readUpdatePermits(ctx, root, scope)
	boot, bootErr := serviceBootID()
	if err != nil || bootErr != nil || !validUpdateBarrierBoot(boot) {
		return updateExitResult{}
	}
	attempts := make([]string, 0, len(permits))
	for attempt := range permits {
		if !validUpdatePermitAttempt(attempt) {
			return updateExitResult{}
		}
		attempts = append(attempts, attempt)
	}
	slices.SortFunc(attempts, func(a, b string) int {
		if order := cmp.Compare(updateExitOrder(permits[a].Intent.Role), updateExitOrder(permits[b].Intent.Role)); order != 0 {
			return order
		}
		return cmp.Compare(a, b)
	})
	// The census comes after the recorded observations. A live parent can
	// still start a helper after an empty pass.
	states := make([]updateExitState, len(attempts))
	for i, attempt := range attempts {
		p := permits[attempt]
		states[i] = s.observeUpdateExitAttempt(ctx, p, boot, reason, send, bound)
		if p.State != updatePermitNone && states[i] != updateExitDeparted {
			return updateExitResult{attempt: attempt, state: states[i]}
		}
	}
	census, err := survey.runUpdatePass(ctx)
	if err != nil || !updateProcessHolds(ctx, s) {
		return updateExitResult{}
	}
	for i, attempt := range attempts {
		state := classifyUpdateExit(permits[attempt].State, states[i], census.Answer)
		if state != updateExitDeparted && state != updateExitNeverAuthorized {
			return updateExitResult{attempt: attempt, state: state}
		}
	}
	if census.Answer != censusEmpty {
		return updateExitResult{}
	}
	return updateExitResult{allGone: &updateAllGone{scope: scope, attempts: attempts}}
}

func (s updateStore) observeUpdateExitAttempt(ctx context.Context, p updatePermitObservation, boot string, reason updateExitReason,
	send func(int, unix.Signal, *unix.Siginfo, int) error, bound time.Duration) updateExitState {
	if p.State == updatePermitIntentOnly {
		if p.Intent.Boot != boot && validUpdateBarrierBoot(p.Intent.Boot) && validUpdateBarrierBoot(boot) {
			return updateExitDeparted
		}
		state, fd := openUpdateExitProcess(p.Intent.Boot, boot, p.Intent.ParentPID, p.Intent.ParentIdentity, processIdentity)
		if fd >= 0 {
			_ = unix.Close(fd)
		}
		return state
	}
	if p.State != updatePermitBound && p.State != updatePermitPermitted {
		return updateExitUnknown
	}
	return s.stopUpdateExitProcess(ctx, reason, updateExitOrder(p.Intent.Role) == 3, func() (updateExitState, int) {
		return openUpdateExitProcess(p.Intent.Boot, boot, p.Binding.PID, p.Binding.Identity, processIdentity)
	}, send, bound)
}
