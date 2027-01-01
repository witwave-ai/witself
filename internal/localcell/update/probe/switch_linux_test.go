package probe

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

type switchLineFixture struct {
	update  *UpdateLink
	program *ProgramLink
	answer  Answer
}

type switchGateFixture struct {
	ctx     context.Context
	cancel  context.CancelFunc
	judge   *LiveJudge
	binding update.Binding
	lines   [2]switchLineFixture
	pidfds  [3]*os.File
	gate    *SwitchGate

	checkProcesses func(context.Context) error
	checks         []string
}

func switchPIDFD(t *testing.T, pid int) *os.File {
	t.Helper()
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		t.Fatal("open switch process handle:", err)
	}
	handle := os.NewFile(uintptr(fd), "switch test pidfd")
	t.Cleanup(func() { _ = handle.Close() })
	return handle
}

func newSwitchGateFixture(t *testing.T, accepted int) *switchGateFixture {
	t.Helper()
	live := newLiveFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	t.Cleanup(cancel)
	f := &switchGateFixture{ctx: ctx, cancel: cancel, judge: live.judge}
	f.binding = update.Binding{
		Installation: live.plan.Installation, Operation: live.plan.Operation, Generation: live.plan.Generation,
		CandidateData: live.plan.Candidate.Identity, HealthRevision: 16,
		Intent: "intent", HealthLink: "event-16", HealthProof: "health-proof",
	}
	now := time.Now()
	f.judge.delivery, f.judge.hold = now.Add(4*time.Second), now.Add(6*time.Second)
	for i, role := range [2]string{ServerRole, WorkerRole} {
		grant, _ := f.judge.Grant(role)
		update, peer := proofLinkUpdater(t)
		program := proofLinkProgram(t, peer, grant.Binding)
		proofLinkErr(t, update.SendGrant(ctx, grant, proofLinkIdentity(t, peer)), nil)
		if _, err := program.Channel().TakeGrant(ctx); err != nil {
			t.Fatal("take switch grant:", err)
		}
		answer := live.answers[role]
		answer.Proof.Peer.Address = "/private/candidate/.s.PGSQL.5432"
		if i >= accepted {
			answer.Proof.BackendPID = 0
		}
		proofLinkErr(t, program.Channel().SendAnswer(ctx, answer), nil)
		got, err := update.ReceiveAnswer(ctx)
		if err != nil {
			t.Fatal("receive switch answer:", err)
		}
		if i < accepted {
			if reason := f.judge.AcceptAnswer(role, got, time.Now()); reason != LiveOK {
				t.Fatalf("accept %s answer: %v", role, reason)
			}
		}
		f.lines[i] = switchLineFixture{update, program, got}
	}
	for i := range f.pidfds {
		f.pidfds[i] = switchPIDFD(t, os.Getpid())
	}
	f.checkProcesses = func(context.Context) error { return nil }
	return f
}

func (f *switchGateFixture) open(t *testing.T) {
	t.Helper()
	gate, err := NewSwitchGate(f.ctx, f.judge, f.binding, f.lines[0].update, f.lines[1].update, f.pidfds,
		func(ctx context.Context) error {
			f.checks = append(f.checks, "processes")
			return f.checkProcesses(ctx)
		})
	if err != nil {
		t.Fatal("create switch gate:", err)
	}
	f.gate = gate
	t.Cleanup(func() { gate.Abandon() })
}

func switchTestSample(answer Answer, request HoldRequest, moment LiveMoment) Sample {
	proof := answer.Proof
	return Sample{Version: answer.Version, Binding: answer.Binding, Sequence: uint64(moment), Round: request.Round,
		BackendPID: proof.BackendPID, PostmasterStart: proof.PostmasterStart, Marker: proof.Marker,
		Database: proof.Database, Role: proof.Role, SessionRole: proof.SessionRole, ReadOnly: proof.ReadOnly}
}

type switchPeerReply func(Channel, Sample) error

func (f *switchGateFixture) round(moment LiveMoment, replies [2]switchPeerReply) [2]chan error {
	var done [2]chan error
	for i, line := range f.lines {
		done[i] = make(chan error, 1)
		go func() {
			ch := line.program.Channel()
			request, err := ch.NextRequest(f.ctx)
			if err != nil {
				done[i] <- err
				return
			}
			if request.Kind != RequestSample {
				done[i] <- errors.New("expected a sample request")
				return
			}
			sample := switchTestSample(line.answer, request, moment)
			if replies[i] != nil {
				done[i] <- replies[i](ch, sample)
			} else {
				done[i] <- ch.SendSample(f.ctx, sample)
			}
		}()
	}
	return done
}

func (f *switchGateFixture) await(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-f.ctx.Done():
		t.Fatal("switch peer did not complete before fixture deadline")
		return f.ctx.Err()
	}
}

func (f *switchGateFixture) proofChecks(t *testing.T, moment LiveMoment) (func() error, func() error) {
	t.Helper()
	publication := update.SwitchIntent
	if moment == BeforeCommit {
		publication = update.SwitchCommit
	}
	full, final := f.gate.SwitchProof(moment).SwitchChecks(update.BindingCommitment(f.binding), publication)
	if full == nil || final == nil {
		t.Fatal("gate proof did not carry both checks for its binding and moment")
	}
	return full, final
}

func (f *switchGateFixture) full(t *testing.T, moment LiveMoment) (func() error, func() error) {
	t.Helper()
	full, final := f.proofChecks(t, moment)
	peers := f.round(moment, [2]switchPeerReply{})
	if err := full(); err != nil {
		t.Fatal("complete switch round:", err)
	}
	for _, peer := range peers {
		if err := f.await(t, peer); err != nil {
			t.Fatal("send switch sample:", err)
		}
	}
	return full, final
}

func (f *switchGateFixture) provedIntent(t *testing.T) {
	t.Helper()
	_, final := f.full(t, BeforeIntent)
	if err := final(); err != nil {
		t.Fatal("finish intent check:", err)
	}
	if got := f.gate.Resolve(BeforeIntent, SwitchReplaced); got != SwitchCommit {
		t.Fatalf("proved intent: next = %v, want commit", got)
	}
}

func (f *switchGateFixture) released(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), updateProbeCloseTime)
	defer cancel()
	for i, line := range f.lines {
		got, err := line.program.Channel().NextRequest(ctx)
		if err != nil || got.Kind != RequestRelease {
			t.Fatalf("peer %d terminal request = %v, %v, want release", i, got.Kind, err)
		}
		// Read the transport directly because the protocol state also rejects a
		// second read after release. The coordinator closes each terminal line.
		if err := line.program.conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal("set terminal socket deadline:", err)
		}
		var packet [1]byte
		if n, _, _, _, err := line.program.conn.ReadMsgUnix(packet[:], nil); n != 0 || !errors.Is(err, io.EOF) {
			t.Fatalf("peer %d received extra traffic or stayed open after release: %d %v", i, n, err)
		}
	}
}

func proofLinkPeerIdle(t *testing.T, file *os.File) {
	t.Helper()
	var packet [1]byte
	n, _, _, _, err := unix.Recvmsg(int(file.Fd()), packet[:], nil, unix.MSG_PEEK|unix.MSG_DONTWAIT)
	if err != unix.EAGAIN {
		t.Fatalf("program line was not open and empty: read %d bytes, %v", n, err)
	}
}

func permitSwitchRelease(context.Context) error { return nil }

func TestSwitchGateAdmission(t *testing.T) {
	for _, row := range []struct {
		name     string
		accepted int
		change   func(*switchGateFixture)
	}{
		{"missing_answers", 1, nil},
		{"missing_judge", 2, func(f *switchGateFixture) { f.judge = nil }},
		{"zero_judge", 2, func(f *switchGateFixture) { f.judge = &LiveJudge{} }},
		{"closed_server_line", 2, func(f *switchGateFixture) { _ = f.lines[0].program.Close() }},
		{"closed_worker_line", 2, func(f *switchGateFixture) { _ = f.lines[1].program.Close() }},
		{"same_line", 2, func(f *switchGateFixture) { f.lines[1] = f.lines[0] }},
		{"crossed_lines", 2, func(f *switchGateFixture) { f.lines[0], f.lines[1] = f.lines[1], f.lines[0] }},
		{"different_accepted_answer", 1, func(f *switchGateFixture) {
			answer := f.lines[1].answer
			answer.Proof.BackendPID++
			f.judge.AcceptAnswer(WorkerRole, answer, time.Now())
		}},
		{"judge_already_used", 2, func(f *switchGateFixture) { f.judge.Ask(BeforeIntent, time.Now()) }},
		{"missing_handle", 2, func(f *switchGateFixture) { f.pidfds[2] = nil }},
		{"missing_process_check", 2, func(f *switchGateFixture) { f.checkProcesses = nil }},
		{"cancelled_context", 2, func(f *switchGateFixture) { f.cancel() }},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newSwitchGateFixture(t, row.accepted)
			if row.change != nil {
				row.change(f)
			}
			gate, err := NewSwitchGate(f.ctx, f.judge, f.binding, f.lines[0].update, f.lines[1].update, f.pidfds, f.checkProcesses)
			if gate != nil || err == nil {
				t.Fatal("gate admitted unusable live proof")
			}
		})
	}
	t.Run("judge_cannot_be_reused", func(t *testing.T) {
		f := newSwitchGateFixture(t, 2)
		f.open(t)
		gate, err := NewSwitchGate(f.ctx, f.judge, f.binding, f.lines[0].update, f.lines[1].update, f.pidfds, f.checkProcesses)
		if gate != nil || err == nil {
			t.Fatal("a second gate acquired the same live judgement")
		}
	})
	t.Run("judge_rejects_direct_round_after_claim", func(t *testing.T) {
		f := newSwitchGateFixture(t, 2)
		f.open(t)
		request, reason := f.judge.Ask(BeforeIntent, time.Now())
		if request != (HoldRequest{}) || reason != LiveMomentOrder {
			t.Fatalf("claimed judge issued a direct question: reason %v", reason)
		}
	})
}

func TestSwitchGateBinding(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*update.Binding)
	}{
		{"other_installation", func(b *update.Binding) { b.Installation = "installation-2" }},
		{"other_operation", func(b *update.Binding) { b.Operation = "update-2" }},
		{"other_generation", func(b *update.Binding) { b.Generation++ }},
		{"other_candidate", func(b *update.Binding) { b.CandidateData = "candidate-2" }},
		{"other_event", func(b *update.Binding) { b.HealthRevision-- }},
		{"missing_intent", func(b *update.Binding) { b.Intent = "" }},
		{"missing_health_link", func(b *update.Binding) { b.HealthLink = "" }},
		{"missing_health_proof", func(b *update.Binding) { b.HealthProof = "" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newSwitchGateFixture(t, 2)
			binding := f.binding
			row.change(&binding)
			gate, err := NewSwitchGate(f.ctx, f.judge, binding, f.lines[0].update, f.lines[1].update, f.pidfds, f.checkProcesses)
			if gate != nil || !errors.Is(err, errSwitchProof) {
				t.Fatal("gate accepted a mismatched or incomplete binding")
			}
			f.open(t)
		})
	}
}

func TestSwitchGateProofScope(t *testing.T) {
	f := newSwitchGateFixture(t, 2)
	f.open(t)
	other := f.binding
	other.HealthProof = "other-proof"
	for _, row := range []struct {
		name        string
		round       LiveMoment
		publication update.SwitchMoment
	}{
		{"intent", BeforeIntent, update.SwitchIntent},
		{"commit", BeforeCommit, update.SwitchCommit},
	} {
		t.Run(row.name, func(t *testing.T) {
			f.proofChecks(t, row.round)
			full, final := f.gate.SwitchProof(row.round).SwitchChecks(update.BindingCommitment(other), row.publication)
			if full != nil || final != nil {
				t.Fatal("gate proof returned checks for another health proof")
			}
		})
	}
}

func TestSwitchGateBothQuestionsBeforeEitherAnswer(t *testing.T) {
	f := newSwitchGateFixture(t, 2)
	f.open(t)
	full, final := f.proofChecks(t, BeforeIntent)
	slowAsked, fastSent := make(chan struct{}), make(chan struct{})
	peers := f.round(BeforeIntent, [2]switchPeerReply{
		func(ch Channel, sample Sample) error {
			close(slowAsked)
			select {
			case <-fastSent:
				return ch.SendSample(f.ctx, sample)
			case <-f.ctx.Done():
				return f.ctx.Err()
			}
		},
		func(ch Channel, sample Sample) error {
			select {
			case <-slowAsked:
				err := ch.SendSample(f.ctx, sample)
				close(fastSent)
				return err
			case <-f.ctx.Done():
				return f.ctx.Err()
			}
		},
	})
	if err := full(); err != nil {
		t.Fatal("slow peer did not receive its concurrent question:", err)
	}
	for _, peer := range peers {
		if err := f.await(t, peer); err != nil {
			t.Fatal("concurrent sample:", err)
		}
	}
	if err := final(); err != nil {
		t.Fatal("finish concurrent round:", err)
	}
	if got := f.gate.Resolve(BeforeIntent, SwitchReplaced); got != SwitchCommit {
		t.Fatalf("next = %v, want commit", got)
	}
	_, final = f.full(t, BeforeCommit)
	if err := final(); err != nil {
		t.Fatal("finish commit round:", err)
	}
	if got := f.gate.Resolve(BeforeCommit, SwitchReplaced); got != SwitchForward {
		t.Fatalf("next = %v, want forward", got)
	}
	if want := []string{"processes", "processes"}; !slices.Equal(f.checks, want) {
		t.Fatalf("full round callbacks = %v, want %v", f.checks, want)
	}
	for _, line := range f.lines {
		proofLinkPeerIdle(t, line.program.file)
	}
	proofLinkErr(t, f.gate.Release(f.ctx, permitSwitchRelease), nil)
	f.released(t)
}

func TestSwitchGateDoesNotUseCallerEntropyReader(t *testing.T) {
	f := newSwitchGateFixture(t, 2)
	f.judge.random = io.LimitReader(f.judge.random, 0)
	f.open(t)
	f.provedIntent(t)
	_, final := f.full(t, BeforeCommit)
	proofLinkErr(t, final(), nil)
}

func TestSwitchGateRoundRefusals(t *testing.T) {
	unavailable := errors.New("fixture unavailable")
	for _, moment := range []LiveMoment{BeforeIntent, BeforeCommit} {
		for _, row := range []struct {
			name   string
			setup  func(*switchGateFixture)
			worker func(*switchGateFixture) switchPeerReply
			checks []string
		}{
			{"processes", func(f *switchGateFixture) {
				f.checkProcesses = func(context.Context) error { return unavailable }
			}, nil, []string{"processes"}},
			{"deadline_during_processes", func(f *switchGateFixture) {
				f.checkProcesses = func(context.Context) error {
					f.judge.until = time.Now().Add(-time.Nanosecond)
					return nil
				}
			}, nil, []string{"processes"}},
			{"line_lost_while_sampling", nil, func(f *switchGateFixture) switchPeerReply {
				return func(Channel, Sample) error { return f.lines[1].program.Close() }
			}, nil},
			{"sample_stalls", func(f *switchGateFixture) { f.judge.limit = 100 * time.Millisecond },
				func(*switchGateFixture) switchPeerReply {
					return func(Channel, Sample) error { return nil }
				}, nil},
			{"wrong_round", nil, func(f *switchGateFixture) switchPeerReply {
				return func(ch Channel, sample Sample) error {
					sample.Round = AddressFingerprint("not this round")
					return ch.SendSample(f.ctx, sample)
				}
			}, nil},
		} {
			t.Run(switchTestMomentName(moment)+"/"+row.name, func(t *testing.T) {
				f := newSwitchGateFixture(t, 2)
				f.open(t)
				if moment == BeforeCommit {
					f.provedIntent(t)
					f.checks = nil
				}
				if row.setup != nil {
					row.setup(f)
				}
				var worker switchPeerReply
				if row.worker != nil {
					worker = row.worker(f)
				}
				full, final := f.proofChecks(t, moment)
				peers := f.round(moment, [2]switchPeerReply{nil, worker})
				if err := full(); err == nil {
					t.Fatal("full switch round accepted a loss")
				}
				if err := final(); err == nil {
					t.Fatal("final check accepted a failed full round")
				}
				if err := full(); err == nil {
					t.Fatal("failed full switch round ran again")
				}
				if !slices.Equal(f.checks, row.checks) {
					t.Fatalf("callback order = %v, want %v", f.checks, row.checks)
				}
				if err := f.await(t, peers[1]); err != nil {
					t.Fatal("worker did not receive its sample request:", err)
				}
				assertSwitchNotReplaced(t, f, moment)
			})
		}
	}
}

func switchTestMomentName(moment LiveMoment) string {
	if moment == BeforeIntent {
		return "intent"
	}
	return "commit"
}

func assertSwitchNotReplaced(t *testing.T, f *switchGateFixture, moment LiveMoment) {
	t.Helper()
	want := SwitchGiveUp
	if moment == BeforeCommit {
		want = SwitchHold
	}
	if got := f.gate.Resolve(moment, SwitchNotReplaced); got != want {
		t.Fatalf("not replaced: next = %v, want %v", got, want)
	}
}

func parkSwitchProcess(t *testing.T, f *switchGateFixture, process int) func() {
	t.Helper()
	_, peer := proofLinkUpdater(t)
	child, ready := startProofLinkProcess(t, "park-switch", peer)
	proofLinkReady(t, ready)
	f.pidfds[process] = switchPIDFD(t, child.Process.Pid)
	return func() {
		t.Helper()
		if err := child.Process.Kill(); err != nil {
			t.Fatal("end held switch process:", err)
		}
		if err := child.Wait(); err == nil || child.ProcessState == nil {
			t.Fatal("did not observe termination of held switch process")
		}
	}
}

func TestSwitchGateFinalLoss(t *testing.T) {
	for _, moment := range []LiveMoment{BeforeIntent, BeforeCommit} {
		for _, row := range []struct {
			name string
			loss func(*testing.T, *switchGateFixture) func()
		}{
			{"server_exits", func(t *testing.T, f *switchGateFixture) func() { return parkSwitchProcess(t, f, 0) }},
			{"worker_exits", func(t *testing.T, f *switchGateFixture) func() { return parkSwitchProcess(t, f, 1) }},
			{"postmaster_exits", func(t *testing.T, f *switchGateFixture) func() { return parkSwitchProcess(t, f, 2) }},
			{"server_line_closes", func(t *testing.T, f *switchGateFixture) func() {
				return func() { proofLinkErr(t, f.lines[0].program.Close(), nil) }
			}},
			{"worker_line_closes", func(t *testing.T, f *switchGateFixture) func() {
				return func() { proofLinkErr(t, f.lines[1].program.Close(), nil) }
			}},
			{"server_sends_unasked", func(t *testing.T, f *switchGateFixture) func() {
				return func() { proofLinkWrite(t, f.lines[0].program.file, []byte("unasked"), nil) }
			}},
			{"worker_sends_unasked", func(t *testing.T, f *switchGateFixture) func() {
				return func() { proofLinkWrite(t, f.lines[1].program.file, []byte("unasked"), nil) }
			}},
			{"round_expired", func(_ *testing.T, f *switchGateFixture) func() {
				return func() { f.judge.until = time.Now().Add(-time.Nanosecond) }
			}},
			{"hold_expired", func(_ *testing.T, f *switchGateFixture) func() {
				return func() { f.judge.hold = time.Now().Add(-time.Nanosecond) }
			}},
			{"cancelled", func(_ *testing.T, f *switchGateFixture) func() { return f.cancel }},
		} {
			t.Run(switchTestMomentName(moment)+"/"+row.name, func(t *testing.T) {
				f := newSwitchGateFixture(t, 2)
				lose := row.loss(t, f)
				f.open(t)
				if moment == BeforeCommit {
					f.provedIntent(t)
				}
				_, final := f.full(t, moment)
				lose()
				if err := final(); err == nil {
					t.Fatal("final switch check accepted a loss")
				}
				if err := final(); err == nil {
					t.Fatal("refused final check regained authority")
				}
				assertSwitchNotReplaced(t, f, moment)
			})
		}
	}
}

func TestSwitchGateLossBetweenMoments(t *testing.T) {
	for _, row := range []struct {
		name string
		loss func(*testing.T, *switchGateFixture) func()
	}{
		{"server_line_closes", func(t *testing.T, f *switchGateFixture) func() {
			return func() { proofLinkErr(t, f.lines[0].program.Close(), nil) }
		}},
		{"worker_line_closes", func(t *testing.T, f *switchGateFixture) func() {
			return func() { proofLinkErr(t, f.lines[1].program.Close(), nil) }
		}},
		{"server_exits", func(t *testing.T, f *switchGateFixture) func() { return parkSwitchProcess(t, f, 0) }},
		{"worker_exits", func(t *testing.T, f *switchGateFixture) func() { return parkSwitchProcess(t, f, 1) }},
		{"postmaster_exits", func(t *testing.T, f *switchGateFixture) func() { return parkSwitchProcess(t, f, 2) }},
		{"previous_round_deadline", func(_ *testing.T, f *switchGateFixture) func() {
			return func() { f.judge.until = time.Now().Add(-time.Nanosecond) }
		}},
		{"hold_deadline", func(_ *testing.T, f *switchGateFixture) func() {
			return func() { f.judge.hold = time.Now().Add(-time.Nanosecond) }
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newSwitchGateFixture(t, 2)
			lose := row.loss(t, f)
			f.open(t)
			f.provedIntent(t)
			for _, line := range f.lines {
				proofLinkPeerIdle(t, line.program.file)
			}
			lose()
			full, final := f.proofChecks(t, BeforeCommit)
			f.round(BeforeCommit, [2]switchPeerReply{})
			if err := full(); err == nil {
				t.Fatal("commit round regained lost authority")
			}
			if err := final(); err == nil {
				t.Fatal("final commit check accepted the loss between rounds")
			}
			assertSwitchNotReplaced(t, f, BeforeCommit)
		})
	}
}

func TestSwitchGateRejectsIntentSampleReplay(t *testing.T) {
	for _, updateSequence := range []bool{false, true} {
		name := "exact"
		want := LiveWrongSequence
		if updateSequence {
			name = "fresh_sequence_old_round"
			want = LiveWrongSession
		}
		t.Run(name, func(t *testing.T) {
			f := newSwitchGateFixture(t, 2)
			f.open(t)
			full, final := f.proofChecks(t, BeforeIntent)
			var first Sample
			peers := f.round(BeforeIntent, [2]switchPeerReply{
				nil,
				func(ch Channel, sample Sample) error {
					first = sample
					return ch.SendSample(f.ctx, sample)
				},
			})
			proofLinkErr(t, full(), nil)
			proofLinkErr(t, final(), nil)
			proofLinkErr(t, f.await(t, peers[1]), nil)
			if got := f.gate.Resolve(BeforeIntent, SwitchReplaced); got != SwitchCommit {
				t.Fatalf("next = %v, want commit", got)
			}
			full, final = f.proofChecks(t, BeforeCommit)
			peers = f.round(BeforeCommit, [2]switchPeerReply{
				nil,
				func(ch Channel, sample Sample) error {
					if updateSequence {
						first.Sequence = sample.Sequence
					}
					return ch.SendSample(f.ctx, first)
				},
			})
			if err := full(); err == nil {
				t.Fatal("previous intent sample passed the commit round")
			}
			if got := f.judge.reason; got != want {
				t.Fatalf("replayed sample refusal = %v, want %v", got, want)
			}
			if err := final(); err == nil {
				t.Fatal("final check restored authority after replay")
			}
			proofLinkErr(t, f.await(t, peers[1]), nil)
			assertSwitchNotReplaced(t, f, BeforeCommit)
		})
	}
}

func TestSwitchGateChecksAreSingleUse(t *testing.T) {
	t.Run("final_before_full", func(t *testing.T) {
		f := newSwitchGateFixture(t, 2)
		f.open(t)
		full, final := f.proofChecks(t, BeforeIntent)
		if err := final(); err == nil {
			t.Fatal("final check passed before full round")
		}
		f.round(BeforeIntent, [2]switchPeerReply{})
		if err := full(); err == nil {
			t.Fatal("full check regained prematurely spent authority")
		}
		assertSwitchNotReplaced(t, f, BeforeIntent)
	})
	t.Run("full_twice", func(t *testing.T) {
		f := newSwitchGateFixture(t, 2)
		f.open(t)
		full, final := f.full(t, BeforeIntent)
		if err := full(); err == nil {
			t.Fatal("second full check passed")
		}
		if reason := f.judge.reason; reason != LiveLostSample {
			t.Fatalf("duplicate full check reached the judge's round order: reason %v", reason)
		}
		if err := final(); err == nil {
			t.Fatal("final check passed after a repeated full round")
		}
		if want := []string{"processes"}; !slices.Equal(f.checks, want) {
			t.Fatalf("repeated full check invoked callbacks: %v", f.checks)
		}
		assertSwitchNotReplaced(t, f, BeforeIntent)
	})
	t.Run("final_twice", func(t *testing.T) {
		f := newSwitchGateFixture(t, 2)
		f.open(t)
		_, final := f.full(t, BeforeIntent)
		proofLinkErr(t, final(), nil)
		if err := final(); err == nil {
			t.Fatal("second final check passed")
		}
		assertSwitchNotReplaced(t, f, BeforeIntent)
	})
	t.Run("commit_before_intent_answer", func(t *testing.T) {
		f := newSwitchGateFixture(t, 2)
		f.open(t)
		_, final := f.full(t, BeforeIntent)
		proofLinkErr(t, final(), nil)
		full, _ := f.proofChecks(t, BeforeCommit)
		if err := full(); err == nil {
			t.Fatal("commit sampled before definitive intent readback")
		}
		if got := f.gate.Abandon(); got != SwitchStopHere {
			t.Fatalf("unknown intent: next = %v, want new holder", got)
		}
	})
	t.Run("replaced_without_final", func(t *testing.T) {
		f := newSwitchGateFixture(t, 2)
		f.open(t)
		f.provedIntent(t)
		f.full(t, BeforeCommit)
		if got := f.gate.Resolve(BeforeCommit, SwitchReplaced); got != SwitchStopHere {
			t.Fatalf("commit without final check: next = %v, want new holder", got)
		}
	})
}

func TestSwitchGateTerminalRelease(t *testing.T) {
	t.Run("abandon_before_intent", func(t *testing.T) {
		f := newSwitchGateFixture(t, 2)
		f.open(t)
		if got := f.gate.Abandon(); got != SwitchGiveUp {
			t.Fatalf("next = %v, want give up", got)
		}
		f.gate.Abandon()
		for _, line := range f.lines {
			proofLinkPeerIdle(t, line.program.file)
		}
		proofLinkErr(t, f.gate.Release(f.ctx, permitSwitchRelease), nil)
		f.released(t)
	})
	t.Run("abandon_after_intent", func(t *testing.T) {
		f := newSwitchGateFixture(t, 2)
		f.open(t)
		f.provedIntent(t)
		f.cancel()
		if got := f.gate.Abandon(); got != SwitchHold {
			t.Fatalf("next = %v, want hold", got)
		}
		for _, line := range f.lines {
			proofLinkPeerIdle(t, line.program.file)
		}
	})
	t.Run("unproved_intent", func(t *testing.T) {
		f := newSwitchGateFixture(t, 2)
		f.open(t)
		_, final := f.full(t, BeforeIntent)
		proofLinkErr(t, final(), nil)
		if got := f.gate.Resolve(BeforeIntent, SwitchUnproved); got != SwitchStopHere {
			t.Fatalf("next = %v, want new holder", got)
		}
		for _, line := range f.lines {
			proofLinkPeerIdle(t, line.program.file)
		}
	})
	t.Run("proved_commit_after_context_ends", func(t *testing.T) {
		f := newSwitchGateFixture(t, 2)
		f.open(t)
		f.provedIntent(t)
		_, final := f.full(t, BeforeCommit)
		proofLinkErr(t, final(), nil)
		f.cancel()
		if got := f.gate.Resolve(BeforeCommit, SwitchReplaced); got != SwitchForward {
			t.Fatalf("proved commit after cancellation: next = %v, want forward", got)
		}
		for _, line := range f.lines {
			proofLinkPeerIdle(t, line.program.file)
		}
	})
	t.Run("proved_commit_after_program_exit", func(t *testing.T) {
		f := newSwitchGateFixture(t, 2)
		exit := parkSwitchProcess(t, f, 1)
		f.open(t)
		f.provedIntent(t)
		_, final := f.full(t, BeforeCommit)
		proofLinkErr(t, final(), nil)
		exit()
		proofLinkErr(t, f.lines[1].program.Close(), nil)
		if got := f.gate.Resolve(BeforeCommit, SwitchReplaced); got != SwitchForward {
			t.Fatalf("proved commit followed by program exit: next = %v, want forward", got)
		}
		if got := f.gate.Resolve(BeforeCommit, SwitchReplaced); got != SwitchStopHere {
			t.Fatalf("repeated commit readback: next = %v, want new holder", got)
		}
		proofLinkPeerIdle(t, f.lines[0].program.file)
		proofLinkErr(t, f.gate.Release(f.ctx, permitSwitchRelease), nil)
		request, err := f.lines[0].program.Channel().NextRequest(f.ctx)
		if err != nil || request.Kind != RequestRelease {
			t.Fatalf("surviving program request = %v, %v, want release", request.Kind, err)
		}
	})
	t.Run("context_ends_idle_gate", func(t *testing.T) {
		f := newSwitchGateFixture(t, 2)
		f.open(t)
		f.cancel()
		for _, line := range f.lines {
			poll := []unix.PollFd{{Fd: int32(line.program.file.Fd()), Events: unix.POLLIN | unix.POLLRDHUP}}
			for {
				_, err := unix.Poll(poll, int((updateProbeCloseTime/10)/time.Millisecond))
				if err != unix.EINTR {
					proofLinkErr(t, err, nil)
					break
				}
			}
			proofLinkPeerIdle(t, line.program.file)
		}
		full, _ := f.proofChecks(t, BeforeIntent)
		proofLinkErr(t, full(), errSwitchProof)
	})
	t.Run("context_interrupts_sampling", func(t *testing.T) {
		f := newSwitchGateFixture(t, 2)
		f.open(t)
		full, _ := f.proofChecks(t, BeforeIntent)
		peers := f.round(BeforeIntent, [2]switchPeerReply{nil, func(Channel, Sample) error {
			f.cancel()
			return nil
		}})
		if err := full(); err == nil || len(f.checks) != 0 {
			t.Fatalf("cancelled round returned %v and performed checks %v", err, f.checks)
		}
		joined, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		for _, peer := range peers {
			select {
			case <-peer:
			case <-joined.Done():
				t.Fatal("peer did not leave the cancelled round")
			}
		}
		proofLinkPeerClosed(t, f.lines[1].program.file)
	})
}

func TestSwitchGateRelease(t *testing.T) {
	t.Run("requires_surrender", func(t *testing.T) {
		f := newSwitchGateFixture(t, 2)
		f.open(t)
		asked := 0
		permitted := func(context.Context) error {
			asked++
			return nil
		}
		assertRefused := func() {
			t.Helper()
			proofLinkErr(t, f.gate.Release(f.ctx, permitted), errSwitchProof)
			if asked != 0 {
				t.Fatal("active gate asked for release permission")
			}
			for _, line := range f.lines {
				proofLinkPeerIdle(t, line.program.file)
			}
		}
		assertRefused()
		f.provedIntent(t)
		assertRefused()
		f.gate.Abandon()
		proofLinkErr(t, f.gate.Release(f.ctx, permitted), nil)
		if asked != 1 {
			t.Fatalf("release asked for permission %d times, want 1", asked)
		}
		f.released(t)
	})
	t.Run("requires_callback", func(t *testing.T) {
		f := newSwitchGateFixture(t, 2)
		f.open(t)
		f.gate.Abandon()
		defer func() {
			if recovered := recover(); recovered != nil {
				t.Fatalf("nil release callback panicked: %v", recovered)
			}
		}()
		proofLinkErr(t, f.gate.Release(f.ctx, nil), errSwitchProof)
		for _, line := range f.lines {
			proofLinkPeerIdle(t, line.program.file)
		}
		proofLinkErr(t, f.gate.Release(f.ctx, permitSwitchRelease), nil)
		f.released(t)
	})
	t.Run("permission_refused", func(t *testing.T) {
		f := newSwitchGateFixture(t, 2)
		f.open(t)
		f.gate.Abandon()
		unsettled := errors.New("fixture settlement unproved")
		proofLinkErr(t, f.gate.Release(f.ctx, func(ctx context.Context) error {
			if ctx != f.ctx {
				t.Fatal("permission check did not receive the settlement context")
			}
			return unsettled
		}), unsettled)
		for _, line := range f.lines {
			proofLinkPeerIdle(t, line.program.file)
		}
		proofLinkErr(t, f.gate.Release(f.ctx, permitSwitchRelease), nil)
		f.released(t)
	})
	t.Run("settlement_context", func(t *testing.T) {
		f := newSwitchGateFixture(t, 2)
		f.open(t)
		f.cancel()
		f.gate.Abandon()
		proofLinkErr(t, f.gate.Release(proofLinkContext(t), permitSwitchRelease), nil)
		f.released(t)
	})
	t.Run("blocked_line", func(t *testing.T) {
		f := newSwitchGateFixture(t, 2)
		f.open(t)
		f.gate.Abandon()
		fd := int(f.lines[1].update.file.Fd())
		for {
			_, err := unix.SendmsgN(fd, []byte{0}, nil, nil, unix.MSG_DONTWAIT|unix.MSG_NOSIGNAL)
			if err == unix.EAGAIN {
				break
			}
			proofLinkErr(t, err, nil)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 4*updateProbeCloseTime)
		defer cancel()
		start := time.Now()
		proofLinkErr(t, f.gate.Release(ctx, permitSwitchRelease), nil)
		if elapsed := time.Since(start); elapsed > 2*updateProbeCloseTime {
			t.Fatalf("release took %v, want near its %v bound", elapsed, updateProbeCloseTime)
		}
		request, err := f.lines[0].program.Channel().NextRequest(ctx)
		if err != nil || request.Kind != RequestRelease {
			t.Fatalf("ready program request = %v, %v, want release", request.Kind, err)
		}
		for _, line := range f.lines {
			proofLinkPeerClosed(t, line.program.file)
		}
	})
	t.Run("close_without_release", func(t *testing.T) {
		f := newSwitchGateFixture(t, 2)
		f.open(t)
		f.gate.Abandon()
		for _, line := range f.lines {
			proofLinkErr(t, line.update.Close(), nil)
			got, err := line.program.Channel().NextRequest(f.ctx)
			if err == nil || got.Kind == RequestRelease {
				t.Fatalf("closed program line request = %v, %v, want failure", got.Kind, err)
			}
		}
	})
}

type switchReleaseContext struct {
	context.Context
	entered chan struct{}
	unblock chan struct{}
}

func (ctx switchReleaseContext) Deadline() (time.Time, bool) {
	select {
	case ctx.entered <- struct{}{}:
	case <-ctx.unblock:
	case <-ctx.Done():
	}
	select {
	case <-ctx.unblock:
	case <-ctx.Done():
	}
	return ctx.Context.Deadline()
}

func TestSwitchGateConcurrentReleaseIsSingleUse(t *testing.T) {
	f := newSwitchGateFixture(t, 2)
	f.open(t)
	f.gate.Abandon()
	ctx := switchReleaseContext{Context: f.ctx, entered: make(chan struct{}), unblock: make(chan struct{})}
	finished := make(chan error, 2)
	release := func() {
		finished <- f.gate.Release(ctx, permitSwitchRelease)
	}
	go release()
	select {
	case <-ctx.entered:
	case <-ctx.Done():
		t.Fatal("first release did not reach its bounded request")
	}
	go release()
	select {
	case err := <-finished:
		if err != nil {
			t.Error("duplicate release failed:", err)
		}
	case <-ctx.entered:
		t.Error("duplicate release reached a second bounded request")
	case <-ctx.Done():
		t.Error("duplicate release did not return")
	}
	close(ctx.unblock)
	select {
	case err := <-finished:
		proofLinkErr(t, err, nil)
	case <-ctx.Done():
		t.Fatal("first release did not finish")
	}
	f.released(t)
}
