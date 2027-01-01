package localcell

import (
	"cmp"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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
	updateExitMissingPermit
	updateExitNeedsFinalEvidence
)

type updateExitReason uint8

const (
	updateExitAbort  updateExitReason = iota + 1 // durable abort decision
	updateExitCommit                             // verified commit and event 17
)

func validUpdateExitReason(reason updateExitReason) bool {
	return reason == updateExitAbort || reason == updateExitCommit
}

type updateExitMode uint8

const (
	updateExitRestricted updateExitMode = iota
	updateExitFast
	updateExitHardAbort
)

func validUpdateExitMode(reason updateExitReason, mode updateExitMode) bool {
	return validUpdateExitReason(reason) && (mode <= updateExitFast || mode == updateExitHardAbort && reason == updateExitAbort)
}

type updateAllGone struct {
	scope    updatePermitScope
	attempts []string
	hold     *UpdateHold
	reason   updateExitReason
	postgres []updatePermitObservation
	permits  map[string]updatePermitObservation
	lastPG   updatePermitObservation
}

// Kernel start ticks order attempts within a boot. Recovery follows the
// original launch, but distinct earlier recovery boots have no recorded order.
func lastUpdatePostgres(postgres []updatePermitObservation, boot string) updatePermitObservation {
	if len(postgres) == 0 {
		return updatePermitObservation{}
	}
	compare := func(a, b updatePermitObservation) int {
		if rank := cmp.Compare(a.Intent.Role, b.Intent.Role); rank != 0 {
			return rank // The recovery role sorts after the original postmaster.
		}
		switch {
		case a.Intent.Boot == b.Intent.Boot:
			x, _ := strconv.ParseUint(strings.TrimPrefix(a.Binding.Identity, a.Intent.Boot+":"), 10, 64)
			y, _ := strconv.ParseUint(strings.TrimPrefix(b.Binding.Identity, b.Intent.Boot+":"), 10, 64)
			return cmp.Compare(x, y)
		case boot == a.Intent.Boot:
			return 1
		case boot == b.Intent.Boot:
			return -1
		default:
			return 0
		}
	}
	last := slices.MaxFunc(postgres, compare)
	if slices.ContainsFunc(postgres, func(p updatePermitObservation) bool { return p != last && compare(last, p) <= 0 }) {
		return updatePermitObservation{}
	}
	return last
}

type updateExitResult struct {
	restrictedGone bool
	allGone        *updateAllGone
	attempt        string
	state          updateExitState
}

type updateExitExpectation struct {
	attempt, role string
	least         updatePermitState
}

type updateExitFinalCheck func(context.Context, updatePermitIntent, updatePermitBinding) bool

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
			return true // A completed wait still requires a fresh observation.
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

func (s updateStore) stopUpdateExitProcess(ctx context.Context, reason updateExitReason, mode updateExitMode, observe func() (updateExitState, int),
	send func(int, unix.Signal, *unix.Siginfo, int) error, bound time.Duration, mayStop func() bool) updateExitState {
	if !validUpdateExitMode(reason, mode) {
		return updateExitUnknown
	}
	signals := []unix.Signal{unix.SIGTERM, unix.SIGKILL}
	switch mode {
	case updateExitFast:
		signals = []unix.Signal{unix.SIGINT}
	case updateExitHardAbort:
		// Replay fast shutdown even if a prior command tried it. The hard
		// signal requires a completed wait and a new observation of the bind.
		signals = []unix.Signal{unix.SIGINT, unix.SIGKILL}
	}
	state, fd := observe()
	if state == updateExitStillThere && mode == updateExitFast && reason == updateExitCommit && (mayStop == nil || !mayStop()) {
		_ = unix.Close(fd)
		return updateExitNeedsFinalEvidence
	}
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
	case updatePGPermitRole(false), updatePGPermitRole(true):
		return 3
	default:
		return 0
	}
}

func (s updateStore) updateExitInertHelper(p updatePermitObservation, boot string) bool {
	state, fd := openUpdateExitProcess(p.Intent.Boot, boot, p.Binding.PID, p.Binding.Identity, processIdentity)
	if state != updateExitStillThere {
		return false
	}
	defer func() { _ = unix.Close(fd) }()
	dir := "/proc/" + strconv.Itoa(p.Binding.PID)
	args, err := (processCensusProc{}).read(dir + "/cmdline")
	want := strings.Join([]string{"/proc/self/exe", updateProcessHelperArgument, s.cell.cfg.Root, p.Intent.Scope.Operation, p.Intent.Attempt, ""}, "\x00")
	var helper, self unix.Stat_t
	if err != nil || string(args) != want || unix.Stat(dir+"/exe", &helper) != nil ||
		unix.Stat("/proc/self/exe", &self) != nil || helper.Dev != self.Dev || helper.Ino != self.Ino {
		return false
	}
	n, pollErr := pollUpdateNow([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}})
	return pollErr == nil && n == 0
}

func (s updateStore) proveUpdateRestrictedExit(ctx context.Context, scope updatePermitScope, reason updateExitReason, expected []updateExitExpectation) updateExitResult {
	return s.proveUpdateDeparture(ctx, scope, reason, expected, nil, updateExitRestricted)
}

func (s updateStore) proveUpdateExit(ctx context.Context, scope updatePermitScope, reason updateExitReason, expected []updateExitExpectation, final updateExitFinalCheck) updateExitResult {
	return s.proveUpdateDeparture(ctx, scope, reason, expected, final, updateExitFast)
}

func (s updateStore) proveUpdateDeparture(ctx context.Context, scope updatePermitScope, reason updateExitReason, expected []updateExitExpectation,
	final updateExitFinalCheck, mode updateExitMode) updateExitResult {
	if s.cell == nil {
		return updateExitResult{}
	}
	survey := s.cell.processSurvey(processCensusProc{})
	survey.root = s.cell.path("journal", "updates", scope.Operation)
	return s.proveUpdateExitWithMode(ctx, scope, reason, expected, final, survey, unix.PidfdSendSignal, s.cell.cfg.Timeout, mode)
}

func (s updateStore) proveUpdateExitWithMode(ctx context.Context, scope updatePermitScope, reason updateExitReason, expected []updateExitExpectation,
	final updateExitFinalCheck, survey *processSurvey, send func(int, unix.Signal, *unix.Siginfo, int) error, bound time.Duration, mode updateExitMode) updateExitResult {
	if !validUpdateExitMode(reason, mode) || s.cell == nil || s.hold == nil || !updateProcessHolds(ctx, s) {
		return updateExitResult{}
	}
	root := s.cell.cfg.Root
	dir := updatePermitDir(root, scope.Operation)
	if dir == "" || survey == nil || survey.root != filepath.Dir(dir) || !s.checkUpdatePermitScope(ctx, survey.root, scope) {
		return updateExitResult{}
	}
	namespace, blind := survey.updateNamespace()
	if blind != "" {
		return updateExitResult{}
	}
	permits, err := readUpdatePermits(ctx, root, scope)
	boot, bootErr := serviceBootID()
	if err != nil || bootErr != nil || !validUpdateBarrierBoot(boot) {
		return updateExitResult{}
	}
	for _, want := range expected {
		if !validUpdatePermitAttempt(want.attempt) || updateExitOrder(want.role) == 0 || want.least < updatePermitIntentOnly || want.least > updatePermitPermitted {
			return updateExitResult{}
		}
		p, found := permits[want.attempt]
		if !found || p.State != updatePermitInvalid && (p.Intent.Role != want.role || p.State < want.least) {
			return updateExitResult{attempt: want.attempt, state: updateExitMissingPermit}
		}
	}
	attempts := make([]string, 0, len(permits))
	order := make(map[string]int, len(permits))
	full := *survey
	full.updatePostgres = nil
	restricted := full
	restricted.updatePostgres = make(map[int]updatePermitObservation)
	for attempt, p := range permits {
		if !validUpdatePermitAttempt(attempt) {
			return updateExitResult{}
		}
		if p.State == updatePermitInvalid || p.Intent.Boot == boot && p.Intent.Namespace != namespace {
			return updateExitResult{attempt: attempt}
		}
		attempts = append(attempts, attempt)
		order[attempt] = updateExitOrder(p.Intent.Role)
		if order[attempt] == 3 && (p.State == updatePermitIntentOnly || p.State == updatePermitBound && s.updateExitInertHelper(p, boot)) {
			order[attempt] = 2
		}
		if order[attempt] == 3 {
			state, fd := openUpdateExitProcess(p.Intent.Boot, boot, p.Binding.PID, p.Binding.Identity, processIdentity)
			if state == updateExitStillThere {
				_ = unix.Close(fd)
				restricted.updatePostgres[p.Binding.PID] = p
			}
		}
	}
	slices.SortFunc(attempts, func(a, b string) int {
		if position := cmp.Compare(order[a], order[b]); position != 0 {
			return position
		}
		return cmp.Compare(a, b)
	})
	firstPG, _ := slices.BinarySearchFunc(attempts, 3, func(attempt string, stage int) int { return cmp.Compare(order[attempt], stage) })
	proof, ok := s.proveUpdateExitStage(ctx, attempts[:firstPG], permits, boot, reason, nil, &restricted, send, bound, updateExitRestricted)
	if !ok {
		return proof
	}
	if mode == updateExitRestricted {
		return updateExitResult{restrictedGone: true}
	}
	proof, ok = s.proveUpdateExitStage(ctx, attempts[firstPG:], permits, boot, reason, final, &full, send, bound, mode)
	proof.restrictedGone = true
	if ok {
		proof.allGone = &updateAllGone{scope: scope, attempts: attempts, hold: s.hold, reason: reason, permits: permits}
		for _, attempt := range attempts[firstPG:] {
			if p := permits[attempt]; p.State == updatePermitPermitted {
				proof.allGone.postgres = append(proof.allGone.postgres, p)
			}
		}
		proof.allGone.lastPG = lastUpdatePostgres(proof.allGone.postgres, boot)
	}
	return proof
}

func (s updateStore) proveUpdateExitStage(ctx context.Context, attempts []string, permits map[string]updatePermitObservation, boot string,
	reason updateExitReason, final updateExitFinalCheck, survey *processSurvey, send func(int, unix.Signal, *unix.Siginfo, int) error,
	bound time.Duration, mode updateExitMode) (updateExitResult, bool) {
	// The census comes after the recorded observations. A live parent can
	// still start a helper after an empty pass.
	states := make([]updateExitState, len(attempts))
	for i, attempt := range attempts {
		p := permits[attempt]
		states[i] = s.observeUpdateExitAttempt(ctx, p, boot, reason, send, bound, final, mode)
		if p.State != updatePermitNone && states[i] != updateExitDeparted {
			return updateExitResult{attempt: attempt, state: states[i]}, false
		}
	}
	census, err := survey.runUpdatePass(ctx)
	if err != nil || !updateProcessHolds(ctx, s) {
		return updateExitResult{}, false
	}
	for i, attempt := range attempts {
		state := classifyUpdateExit(permits[attempt].State, states[i], census.Answer)
		if state != updateExitDeparted && state != updateExitNeverAuthorized {
			return updateExitResult{attempt: attempt, state: state}, false
		}
	}
	return updateExitResult{}, census.Answer == censusEmpty
}

func (s updateStore) observeUpdateExitAttempt(ctx context.Context, p updatePermitObservation, boot string, reason updateExitReason,
	send func(int, unix.Signal, *unix.Siginfo, int) error, bound time.Duration, final updateExitFinalCheck, mode updateExitMode) updateExitState {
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
	return s.stopUpdateExitProcess(ctx, reason, mode, func() (updateExitState, int) {
		return openUpdateExitProcess(p.Intent.Boot, boot, p.Binding.PID, p.Binding.Identity, processIdentity)
	}, send, bound, func() bool {
		return final != nil && final(ctx, p.Intent, p.Binding)
	})
}
