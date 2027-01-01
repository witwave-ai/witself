package probe

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const errSwitchProof linkError = "switch_live_proof_refused"

// SwitchGate owns one live judge and its coordinator endpoints. The caller
// serializes its calls until surrender. Release calls may overlap afterward.
type SwitchGate struct{ *switchGate }

type switchGate struct {
	ctx                              context.Context
	judge                            *liveJudgement
	lines                            [2]*UpdateLink
	processes                        [3]*os.File
	verifyCandidateProcessIdentities func(context.Context) error
	binding                          string
	released                         atomic.Bool
	moment                           LiveMoment
	fullCalled, fullOK               bool
	finalCalled, finalOK             bool
}

// NewSwitchGate binds the lines that delivered the judge's accepted answers to
// the complete binding for event 16.
// The caller retains the two program pidfds and the postmaster pidfd, and
// supplies one bounded, kernel-only check of the three recorded processes.
func NewSwitchGate(ctx context.Context, judge *LiveJudge, binding update.Binding, server, worker *UpdateLink, processes [3]*os.File,
	checkProcesses func(context.Context) error,
) (*SwitchGate, error) {
	if ctx.Err() != nil || judge == nil || judge.liveJudgement == nil || checkProcesses == nil ||
		judge.switchClaimed || judge.moment != 0 || !judge.bothAnswered() || judge.Status(time.Now()).Reason != LivePending ||
		!server.switchReady(judge.want[0]) || !worker.switchReady(judge.want[1]) {
		return nil, errSwitchProof
	}
	record := judge.record
	if binding.Installation != record.Installation || binding.Operation != record.Operation ||
		binding.Generation != record.Generation || binding.CandidateData != record.Candidate ||
		binding.HealthRevision != 16 || binding.Intent == "" || binding.HealthLink == "" || binding.HealthProof == "" {
		return nil, errSwitchProof
	}
	for _, pidfd := range processes {
		if pidfd == nil {
			return nil, errSwitchProof
		}
	}
	judge.switchClaimed = true
	g := &switchGate{ctx: ctx, judge: judge.liveJudgement, lines: [2]*UpdateLink{server, worker},
		processes: processes, verifyCandidateProcessIdentities: checkProcesses,
		binding: update.BindingCommitment(binding), moment: BeforeIntent}
	return &SwitchGate{g}, nil
}

// SwitchProof returns the full round and the final nonblocking check for moment,
// scoped to the gate's binding.
func (g *switchGate) SwitchProof(moment LiveMoment) update.SwitchProof {
	var publication update.SwitchMoment
	switch moment {
	case BeforeIntent:
		publication = update.SwitchIntent
	case BeforeCommit:
		publication = update.SwitchCommit
	default:
		return update.SwitchProof{}
	}
	return update.NewSwitchProof(g.binding, publication, func() error { return g.full(moment) }, func() error { return g.final(moment) })
}

func (g *switchGate) refuse() error {
	g.judge.Lose(time.Now())
	return errSwitchProof
}

func (g *switchGate) deadline() time.Time {
	deadline := g.judge.hold
	if until := g.judge.until; !until.IsZero() && until.Before(deadline) {
		deadline = until
	}
	if end, ok := g.ctx.Deadline(); ok && end.Before(deadline) {
		deadline = end
	}
	return deadline
}

func (g *switchGate) full(moment LiveMoment) error {
	now := time.Now()
	if g.moment == 0 || g.moment != moment || g.fullCalled {
		return g.refuse()
	}
	g.fullCalled = true
	if g.ctx.Err() != nil || !now.Before(g.deadline()) {
		return g.refuse()
	}
	// A switch round cannot wait on the judge's caller-supplied reader.
	request, reason := g.judge.ask(moment, now, func(dst []byte) (int, error) {
		return unix.Getrandom(dst, unix.GRND_NONBLOCK)
	})
	if reason != LiveOK {
		return errSwitchProof
	}
	ctx, cancel := context.WithDeadline(g.ctx, g.deadline())
	defer cancel()
	if !g.sample(ctx, request) || !g.processesAlive() ||
		g.verifyCandidateProcessIdentities(ctx) != nil ||
		ctx.Err() != nil || !time.Now().Before(g.deadline()) {
		return g.refuse()
	}
	g.fullOK = true
	return nil
}

func (g *switchGate) sample(ctx context.Context, request HoldRequest) bool {
	var samples [2]Sample
	var exchanged [2]bool
	var wg sync.WaitGroup
	for i, line := range g.lines {
		wg.Go(func() {
			if line.SendRequest(ctx, request) == nil {
				sample, err := line.ReceiveSample(ctx)
				samples[i], exchanged[i] = sample, err == nil
			}
		})
	}
	wg.Wait()
	for i, role := range [...]string{ServerRole, WorkerRole} {
		if !exchanged[i] || g.judge.AcceptSample(role, samples[i], time.Now()) != LiveOK {
			return false
		}
	}
	return true
}

func (g *switchGate) final(moment LiveMoment) error {
	if g.moment == 0 || g.moment != moment || !g.fullOK || g.finalCalled || g.judge.reason != LiveOK {
		return g.refuse()
	}
	g.finalCalled = true
	if !g.processesAlive() || !g.lines[0].switchReady(g.judge.want[0]) || !g.lines[1].switchReady(g.judge.want[1]) ||
		g.ctx.Err() != nil || !time.Now().Before(g.deadline()) {
		return g.refuse()
	}
	g.finalOK = true
	return nil
}

func (g *switchGate) processesAlive() bool {
	for _, pidfd := range g.processes {
		raw, err := pidfd.SyscallConn()
		if err != nil {
			return false
		}
		var alive bool
		if raw.Control(func(fd uintptr) {
			fds := [1]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
			n, err := unix.Poll(fds[:], 0)
			for err == unix.EINTR { // A signal to this thread says nothing about the process.
				n, err = unix.Poll(fds[:], 0)
			}
			alive = err == nil && n == 0
		}) != nil || !alive {
			return false
		}
	}
	return true
}

// Resolve consumes the publication's answer. A proved commit remains decisive
// after a successful final check even if liveness is lost during readback.
func (g *switchGate) Resolve(moment LiveMoment, publication SwitchPublication) SwitchNext {
	if g.moment == 0 || g.moment != moment || publication == SwitchReplaced && !g.finalOK {
		g.end()
		return SwitchStopHere
	}
	next := nextSwitch(moment, publication)
	if next == SwitchCommit {
		g.moment = BeforeCommit
		g.fullCalled, g.fullOK, g.finalCalled, g.finalOK = false, false, false, false
	} else {
		g.end()
	}
	return next
}

// Abandon ends the run when the caller cannot continue.
func (g *switchGate) Abandon() SwitchNext {
	next := SwitchStopHere
	if !g.fullCalled {
		next = nextSwitch(g.moment, SwitchNotReplaced)
	}
	g.end()
	return next
}

func (g *switchGate) end() {
	g.moment = 0
}

// Release asks for durable settlement after surrender, then sends the terminal
// requests and closes both endpoints. Delivery is best effort.
func (g *switchGate) Release(ctx context.Context, permitted func(context.Context) error) error {
	if g.moment != 0 || permitted == nil {
		return errSwitchProof
	}
	if err := permitted(ctx); err != nil {
		return err
	}
	if !g.released.CompareAndSwap(false, true) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, updateProbeCloseTime)
	defer cancel()
	var wg sync.WaitGroup
	for _, line := range g.lines {
		wg.Go(func() {
			_ = line.SendRequest(ctx, HoldRequest{Kind: RequestRelease})
			_ = line.Close()
		})
	}
	wg.Wait()
	return nil
}
