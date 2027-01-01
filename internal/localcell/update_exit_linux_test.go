package localcell

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const updateExitOldBoot = "linux:bc15c073-59f5-4a81-b628-f5ef978af903"

func TestUpdateExitDecision(t *testing.T) {
	for _, row := range []struct {
		name    string
		permit  updatePermitState
		process updateExitState
		census  censusAnswer
		want    updateExitState
	}{
		{"before_intent", updatePermitNone, updateExitUnknown, censusEmpty, updateExitNeverAuthorized},
		{"unbound", updatePermitIntentOnly, updateExitDeparted, censusEmpty, updateExitNeverAuthorized},
		{"parent_alive", updatePermitIntentOnly, updateExitStillThere, censusEmpty, updateExitStillThere},
		{"parent_unknown", updatePermitIntentOnly, updateExitUnknown, censusEmpty, updateExitUnknown},
		{"orphan_found", updatePermitIntentOnly, updateExitDeparted, censusFound, updateExitUnknown},
		{"census_unknown", updatePermitIntentOnly, updateExitDeparted, censusUnknown, updateExitUnknown},
		{"bound_departed", updatePermitBound, updateExitDeparted, censusEmpty, updateExitNeverAuthorized},
		{"permitted_departed", updatePermitPermitted, updateExitDeparted, censusEmpty, updateExitDeparted},
		{"permitted_alive", updatePermitPermitted, updateExitStillThere, censusEmpty, updateExitStillThere},
		{"damaged", updatePermitInvalid, updateExitDeparted, censusEmpty, updateExitUnknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := classifyUpdateExit(row.permit, row.process, row.census); got != row.want {
				t.Fatalf("departure decision = %d, want %d", got, row.want)
			}
		})
	}
}

func TestUpdateExitChild(_ *testing.T) {
	if len(os.Args) != 4 || os.Args[2] != "--" {
		return
	}
	if os.Args[3] == "ignore" {
		signal.Ignore(unix.SIGTERM, unix.SIGINT)
	}
	_, _ = fmt.Fprintln(os.Stdout, "ready")
	_, _ = io.Copy(io.Discard, os.Stdin)
}

type updateExitChild struct {
	pid, fd int
	birth   string
	done    <-chan struct{}
}

func startUpdateExitChild(t *testing.T, mode string) updateExitChild {
	t.Helper()
	self, err := os.Executable()
	updateHoldCheck(t, err)
	fd := -1
	cmd := exec.Command(self, "-test.run=^TestUpdateExitChild$", "--", mode)
	cmd.SysProcAttr = &syscall.SysProcAttr{PidFD: &fd}
	stdin, err := cmd.StdinPipe()
	updateHoldCheck(t, err)
	stdout, err := cmd.StdoutPipe()
	updateHoldCheck(t, err)
	updateHoldCheck(t, cmd.Start())
	t.Cleanup(func() { _ = stdin.Close() })
	if fd < 0 {
		_ = stdin.Close()
		_ = cmd.Wait()
		t.Fatal("test process has no pidfd")
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	ready := make(chan string, 1)
	done := make(chan struct{})
	go func() {
		line, _ := bufio.NewReader(stdout).ReadString('\n')
		ready <- line
		_ = cmd.Wait()
		close(done)
	}()
	child := updateExitChild{pid: cmd.Process.Pid, fd: fd, done: done}
	t.Cleanup(func() { child.end(t) })
	select {
	case line := <-ready:
		if line != "ready\n" {
			t.Fatal("test process did not reach its signal barrier")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("test process timed out before its signal barrier")
	}
	identity, alive, err := processIdentity(child.pid)
	updateHoldCheck(t, err)
	if !alive {
		t.Fatal("test process exited before observation")
	}
	child.birth = identity
	return child
}

func (c updateExitChild) end(t *testing.T) {
	t.Helper()
	if err := unix.PidfdSendSignal(c.fd, unix.SIGKILL, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
		t.Fatal("could not end test process through its pidfd")
	}
	select {
	case <-c.done:
	case <-time.After(5 * time.Second):
		t.Fatal("test process did not exit")
	}
}

func checkUpdateExitObservation(t *testing.T, boot, current string, pid int, birth string,
	inspect func(int) (string, bool, error), want updateExitState) {
	t.Helper()
	got, fd := openUpdateExitProcess(boot, current, pid, birth, inspect)
	if fd >= 0 {
		defer func() { _ = unix.Close(fd) }()
	}
	if got != want || (fd >= 0) != (want == updateExitStillThere) {
		t.Fatalf("process observation = %d (fd open: %t), want %d", got, fd >= 0, want)
	}
}

func TestUpdateExitObservation(t *testing.T) {
	boot, err := serviceBootID()
	updateHoldCheck(t, err)
	p := startUpdateExitChild(t, "ordinary")
	t.Run("alive", func(t *testing.T) {
		checkUpdateExitObservation(t, boot, boot, p.pid, p.birth, processIdentity, updateExitStillThere)
	})
	t.Run("reused_pid_injected", func(t *testing.T) {
		replacement := func(int) (string, bool, error) { return p.birth, true, nil }
		old := boot + ":1"
		if p.birth == old {
			old = boot + ":2"
		}
		checkUpdateExitObservation(t, boot, boot, p.pid, old, replacement, updateExitDeparted)
		updateHoldCheck(t, unix.PidfdSendSignal(p.fd, 0, nil, 0))
	})
	t.Run("hidden_live", func(t *testing.T) {
		hidden := func(int) (string, bool, error) { return "", false, nil }
		checkUpdateExitObservation(t, boot, boot, p.pid, p.birth, hidden, updateExitUnknown)
	})
	t.Run("bad_current_birth", func(t *testing.T) {
		malformed := func(int) (string, bool, error) { return "unknown", true, nil }
		checkUpdateExitObservation(t, boot, boot, p.pid, p.birth, malformed, updateExitUnknown)
	})
	noInspect := func(int) (string, bool, error) {
		t.Fatal("observation looked up a PID without a current-boot binding")
		return "", false, nil
	}
	t.Run("earlier_boot", func(t *testing.T) {
		checkUpdateExitObservation(t, updateExitOldBoot, boot, p.pid, updateExitOldBoot+":1", noInspect, updateExitDeparted)
	})
	t.Run("bad_recorded_boot", func(t *testing.T) {
		checkUpdateExitObservation(t, "bad", boot, p.pid, "bad:1", noInspect, updateExitUnknown)
	})
	t.Run("ended", func(t *testing.T) {
		p.end(t)
		checkUpdateExitObservation(t, boot, boot, p.pid, p.birth, processIdentity, updateExitDeparted)
	})
}

func TestUpdateExitNativePIDReuse(t *testing.T) {
	const marker = "private-exit-reuse"
	if len(os.Args) == 4 && os.Args[2] == "--" && os.Args[3] == marker {
		if os.Getpid() != 1 {
			t.Fatal("PID reuse fixture needs its own PID namespace")
		}
		boot, err := serviceBootID()
		updateHoldCheck(t, err)
		const pid = 5000
		startAtPID := func() updateExitChild {
			for range 4 {
				updateHoldCheck(t, os.WriteFile("/proc/sys/kernel/ns_last_pid", []byte("4999"), 0o600))
				child := startUpdateExitChild(t, "ordinary")
				if child.pid == pid {
					return child
				}
				child.end(t)
			}
			t.Fatal("private PID allocator did not assign the requested test PID")
			return updateExitChild{}
		}
		first := startAtPID()
		first.end(t)
		time.Sleep(50 * time.Millisecond) // Distinct creation ticks for the two processes.
		second := startAtPID()
		if first.birth == second.birth {
			t.Fatal("test PID was recycled in the same creation tick")
		}
		checkUpdateExitObservation(t, boot, boot, second.pid, first.birth, processIdentity, updateExitDeparted)
		updateHoldCheck(t, unix.PidfdSendSignal(second.fd, 0, nil, 0))
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	args := []string{"--user", "--map-root-user", "--pid", "--mount-proc", "--fork", "--kill-child"}
	probe := append(slices.Clone(args), "sh", "-c", `test "$$" = 1 && test -w /proc/sys/kernel/ns_last_pid`)
	if err := exec.CommandContext(ctx, "unshare", probe...).Run(); err != nil {
		t.Skip("native PID reuse requires unshare with a writable private PID allocator")
	}
	self, err := os.Executable()
	updateHoldCheck(t, err)
	args = append(args, self, "-test.run=^TestUpdateExitNativePIDReuse$", "--", marker)
	output, err := exec.CommandContext(ctx, "unshare", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("private PID reuse fixture: %v\n%s", err, output)
	}
}

func TestUpdateExitNativeNamespace(t *testing.T) {
	const marker = "private-exit-namespace"
	const attempt = "attempt_aaaaaaaaaaaaaaaa"
	if len(os.Args) == 6 && os.Args[2] == "--" && os.Args[3] == marker {
		if os.Getpid() != 1 {
			t.Fatal("departure fixture did not enter its private PID namespace")
		}
		cell, err := New(Config{Root: os.Args[4]})
		updateHoldCheck(t, err)
		store := openUpdateStoreFixture(t, cell)
		preparation, err := readUpdateStoreBytes(t.Context(), cell.path("journal", "updates", os.Args[5], "preparation.json"))
		updateHoldCheck(t, err)
		prep, err := store.decodeUpdatePreparation(preparation)
		updateHoldCheck(t, err)
		intent := updatePermitFixtureIntent()
		intent.Scope = updatePermitScope{store.scope.InstallationID, prep.OperationID, prep.Initial.Counter, prep.Data}
		intent.Role, intent.Attempt, intent.ParentPID = "server", attempt, os.Getpid()
		intent.Namespace, err = os.Readlink("/proc/self/ns/pid")
		updateHoldCheck(t, err)
		intent.Boot, err = serviceBootID()
		updateHoldCheck(t, err)
		var alive bool
		intent.ParentIdentity, alive, err = processIdentity(intent.ParentPID)
		updateHoldCheck(t, err)
		if !alive {
			t.Fatal("private coordinator did not have a live identity")
		}
		child := startUpdateExitChild(t, "ordinary")
		permitUpdateExitChild(t, store, intent, child)
		expected := []updateExitExpectation{{attempt, "server", updatePermitPermitted}}
		if restricted := store.proveUpdateRestrictedExit(t.Context(), intent.Scope, updateExitAbort, expected); !restricted.restrictedGone || restricted.allGone != nil {
			t.Fatal("restricted departure failed in its recorded PID namespace")
		}
		if got := store.proveUpdateExit(t.Context(), intent.Scope, updateExitAbort, expected, nil); got.allGone == nil {
			t.Fatal("full departure failed in its recorded PID namespace")
		}
		return
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	args := []string{"--user", "--map-current-user", "--pid", "--mount-proc", "--fork", "--kill-child"}
	probe := append(slices.Clone(args), "sh", "-c", `test "$$" = 1 && test -r /proc/1/status`)
	if err := exec.CommandContext(ctx, "unshare", probe...).Run(); err != nil {
		t.Skip("native departure requires user and PID namespace creation and a private procfs mount")
	}
	s, intent, _, _ := newUpdateExitFixture(t)
	updateHoldCheck(t, s.hold.Close())
	self, err := os.Executable()
	updateHoldCheck(t, err)
	args = append(args, self, "-test.run=^TestUpdateExitNativeNamespace$", "--", marker, s.cell.cfg.Root, intent.Scope.Operation)
	cmd := exec.CommandContext(ctx, "unshare", args...)
	cmd.Env = []string{"WITSELF_HOME=" + t.TempDir(), "DSH_HOME=" + t.TempDir()}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("private namespace departure fixture: %v\n%s", err, output)
	}
	store := openUpdateStoreFixture(t, s.cell)
	expected := []updateExitExpectation{{attempt, "server", updatePermitPermitted}}
	got := store.proveUpdateExit(t.Context(), intent.Scope, updateExitAbort, expected, nil)
	if got.allGone != nil || got.restrictedGone || got.attempt != attempt || got.state != updateExitUnknown {
		t.Fatal("full departure inferred the outcome of an attempt in another PID namespace")
	}
}

func newUpdateExitFixture(t *testing.T) (updateStore, updatePermitIntent, *processSurvey, *censusFake) {
	t.Helper()
	store := newUpdateStoreFixture(t)
	prep := updateStorePreparationFixture(t, &store)
	updateHoldCheck(t, store.publishUpdatePreparation(t.Context(), prep))
	intent := updatePermitFixtureIntent()
	intent.Scope = updatePermitScope{store.scope.InstallationID, prep.OperationID, prep.Initial.Counter, prep.Data}
	boot, err := serviceBootID()
	updateHoldCheck(t, err)
	parent, alive, err := processIdentity(os.Getpid())
	updateHoldCheck(t, err)
	if !alive {
		t.Fatal("test coordinator has no live creation identity")
	}
	intent.Namespace, err = os.Readlink("/proc/self/ns/pid")
	updateHoldCheck(t, err)
	intent.Boot, intent.ParentPID, intent.ParentIdentity = boot, os.Getpid(), parent
	root := store.cell.path("journal", "updates", intent.Scope.Operation)
	fake := newCensusFake()
	fake.namespace = intent.Namespace
	survey := &processSurvey{proc: fake, root: root, uid: censusFakeUser, self: censusFakeSelf}
	return store, intent, survey, fake
}

func permitUpdateExitChild(t *testing.T, s updateStore, intent updatePermitIntent, child updateExitChild) string {
	t.Helper()
	if intent.Role == updatePGPermitRole(false) && intent.Number == 0 {
		intent.Number = 1
	}
	ctx := t.Context()
	updateHoldCheck(t, s.beginUpdatePermit(ctx, intent))
	intentBytes := updatePermitTestJSON(t, intent)
	binding, err := s.writeUpdatePermit(ctx, intent, updatePermitBinding{updateProgressDigest(intentBytes), child.pid, child.birth})
	updateHoldCheck(t, err)
	_, err = s.writeUpdatePermit(ctx, intent, updatePermitPermission{binding})
	updateHoldCheck(t, err)
	return s.cell.path("journal", "updates", intent.Scope.Operation, "permits", intent.Attempt)
}

func seedUpdateExitOriginal(t *testing.T, s updateStore, intent updatePermitIntent) {
	t.Helper()
	intent.Attempt, intent.Role, intent.Number = "attempt_zzzzzzzzzzzzzzzz", "postmaster", 1
	intent.Boot, intent.ParentPID, intent.ParentIdentity = updateExitOldBoot, 46, updateExitOldBoot+":10"
	permitUpdateExitChild(t, s, intent, updateExitChild{pid: 47, birth: updateExitOldBoot + ":12"})
}

func (s updateStore) proveUpdateExitWith(ctx context.Context, scope updatePermitScope, reason updateExitReason,
	expected []updateExitExpectation, final updateExitFinalCheck, survey *processSurvey,
	send func(int, unix.Signal, *unix.Siginfo, int) error, bound time.Duration, everything bool) updateExitResult {
	mode := updateExitRestricted
	if everything {
		mode = updateExitFast
	}
	return s.proveUpdateExitWithMode(ctx, scope, reason, expected, final, survey, send, bound, mode)
}

func TestUpdateExitSweep(t *testing.T) {
	type signalEvent struct {
		pid int
		sig unix.Signal
	}
	// A process that obeys is waited for as long as a loaded host needs. The
	// brief bound is waited out by the rows whose process stays.
	const bound, brief = 30 * time.Second, 250 * time.Millisecond
	for _, row := range []struct {
		name        string
		role        string
		reason      updateExitReason
		damage      string
		census      censusAnswer
		loseHold    bool
		mode        string
		evidence    string
		wantProof   bool
		wantAttempt bool
		wantState   updateExitState
		wantSignals []unix.Signal
	}{
		{name: "polite", role: "server", reason: updateExitAbort, wantProof: true, wantSignals: []unix.Signal{unix.SIGTERM}},
		{name: "hard", role: "worker", reason: updateExitAbort, mode: "ignore", wantProof: true, wantSignals: []unix.Signal{unix.SIGTERM, unix.SIGKILL}},
		{name: "postgres_fast", role: "postmaster", reason: updateExitCommit, evidence: "accept", wantProof: true, wantSignals: []unix.Signal{unix.SIGINT}},
		{name: "postgres_no_hard", role: "postmaster", reason: updateExitCommit, evidence: "accept", mode: "ignore", wantAttempt: true, wantState: updateExitStillThere, wantSignals: []unix.Signal{unix.SIGINT}},
		{name: "recovery_no_hard", role: "recovery", reason: updateExitCommit, evidence: "accept", mode: "ignore", wantAttempt: true, wantState: updateExitStillThere, wantSignals: []unix.Signal{unix.SIGINT}},
		{name: "postgres_missing_final", role: "postmaster", reason: updateExitCommit, wantAttempt: true, wantState: updateExitNeedsFinalEvidence},
		{name: "postgres_refused_final", role: "postmaster", reason: updateExitCommit, evidence: "refuse", wantAttempt: true, wantState: updateExitNeedsFinalEvidence},
		{name: "postgres_abort_without_final", role: "postmaster", reason: updateExitAbort, evidence: "refuse", wantProof: true, wantSignals: []unix.Signal{unix.SIGINT}},
		{name: "hold_lost", role: "server", reason: updateExitAbort, mode: "ignore", loseHold: true, wantAttempt: true, wantSignals: []unix.Signal{unix.SIGTERM}},
		{name: "no_reason", role: "server", reason: 255},
		{name: "bad_permission", role: "server", reason: updateExitAbort, damage: "permission", wantAttempt: true},
		{name: "missing_binding", role: "server", reason: updateExitAbort, damage: "binding", wantAttempt: true},
		{name: "census_found", role: "server", reason: updateExitAbort, census: censusFound, wantSignals: []unix.Signal{unix.SIGTERM}},
		{name: "census_unknown", role: "server", reason: updateExitAbort, census: censusUnknown, wantSignals: []unix.Signal{unix.SIGTERM}},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, intent, survey, fake := newUpdateExitFixture(t)
			p := startUpdateExitChild(t, row.mode)
			intent.Role = row.role
			switch row.role {
			case "recovery":
				seedUpdateExitOriginal(t, s, intent)
				intent.Number = 2
			case "postmaster":
				intent.Number = 1
			}
			dir := permitUpdateExitChild(t, s, intent, p)
			switch row.damage {
			case "permission":
				updateHoldCheck(t, os.WriteFile(filepath.Join(dir, "permission.json"), []byte("{}"), 0o600))
			case "binding":
				updateHoldCheck(t, os.Remove(filepath.Join(dir, updatePermitFiles[1])))
			}
			original := readUpdateExitFixtureRecords(t, dir)
			switch row.census {
			case censusFound:
				fake.processesByID[300] = censusFakeOwn(survey.root, "/usr/bin/helper", "helper")
			case censusUnknown:
				fake.listErr = unix.EACCES
			}
			var signals []unix.Signal
			var checks int
			var final updateExitFinalCheck
			if row.evidence != "" {
				final = func(_ context.Context, got updatePermitIntent, binding updatePermitBinding) bool {
					checks++
					if got != intent || binding.PID != p.pid || binding.Identity != p.birth || len(signals) != 0 {
						t.Fatal("final evidence was checked for the wrong launch or after signaling")
					}
					return row.evidence == "accept"
				}
			}
			send := func(fd int, sig unix.Signal, info *unix.Siginfo, flags int) error {
				if updateExitHandlePID(t, fd) != p.pid {
					t.Fatal("signal addressed a process other than the recorded one")
				}
				signals = append(signals, sig)
				err := unix.PidfdSendSignal(fd, sig, info, flags)
				if row.loseHold && len(signals) == 1 {
					updateHoldCheck(t, s.hold.Close())
				}
				return err
			}
			limit := bound
			if row.mode == "ignore" {
				limit = brief
				if row.wantProof {
					limit = 2 * time.Second // The first signal is waited out, the second one ends it.
				}
			}
			result := s.proveUpdateExitWith(t.Context(), intent.Scope, row.reason, nil, final, survey, send, limit, true)
			if (checks == 1) != (row.evidence != "" && row.reason == updateExitCommit) {
				t.Fatal("committed live PostgreSQL must receive exactly one final-evidence check")
			}
			if row.wantState == updateExitNeedsFinalEvidence {
				if !result.restrictedGone {
					t.Fatal("PostgreSQL evidence refusal lost the restricted departure result")
				}
				updateHoldCheck(t, unix.PidfdSendSignal(p.fd, 0, nil, 0))
			}
			if !slices.Equal(signals, row.wantSignals) {
				t.Fatalf("signals = %v, want %v", signals, row.wantSignals)
			}
			if (result.allGone != nil) != row.wantProof || result.state != row.wantState ||
				(result.attempt != "") != row.wantAttempt || row.wantAttempt && result.attempt != intent.Attempt {
				t.Fatalf("wrong sweep result (proof %t, attempt %t, state %d)", result.allGone != nil, result.attempt != "", result.state)
			}
			if result.allGone != nil && (result.allGone.scope != intent.Scope || !slices.Equal(result.allGone.attempts, []string{intent.Attempt})) {
				t.Fatal("proof omitted or substituted its covered attempt")
			}
			if original != readUpdateExitFixtureRecords(t, dir) {
				t.Fatal("departure sweep wrote the durable attempt")
			}
		})
	}
	t.Run("order", func(t *testing.T) {
		s, intent, survey, fake := newUpdateExitFixture(t)
		var pg, helper, server updateExitChild
		var attempts []string
		for i, row := range []struct {
			role string
			p    *updateExitChild
		}{{"postmaster", &pg}, {"helper", &helper}, {"server", &server}} {
			*row.p = startUpdateExitChild(t, "ordinary")
			intent.Attempt = "attempt_" + strings.Repeat(string(rune('a'+i)), 16)
			intent.Role = row.role
			intent.Number = 0
			if row.role == "postmaster" {
				intent.Number = 1
			}
			permitUpdateExitChild(t, s, intent, *row.p)
			attempts = append(attempts, intent.Attempt)
		}
		slices.Reverse(attempts)
		pgView := censusFakeOwn(survey.root, "/usr/bin/postgres", "postgres")
		pgView.start = pg.birth
		fake.processesByID[pg.pid] = pgView
		var signals []signalEvent
		send := func(fd int, sig unix.Signal, info *unix.Siginfo, flags int) error {
			pid := updateExitHandlePID(t, fd)
			signals = append(signals, signalEvent{pid, sig})
			if pid == pg.pid {
				delete(fake.processesByID, pg.pid)
			}
			return unix.PidfdSendSignal(fd, sig, info, flags)
		}
		restricted := s.proveUpdateExitWith(t.Context(), intent.Scope, updateExitCommit, nil, nil, survey, send, bound, false)
		if !restricted.restrictedGone || restricted.allGone != nil || restricted.attempt != "" || restricted.state != updateExitUnknown ||
			!slices.Equal(signals, []signalEvent{{server.pid, unix.SIGTERM}, {helper.pid, unix.SIGTERM}}) {
			t.Fatal("restricted departure did not end both restricted processes while leaving PostgreSQL alone")
		}
		updateHoldCheck(t, unix.PidfdSendSignal(pg.fd, 0, nil, 0))
		final := func(context.Context, updatePermitIntent, updatePermitBinding) bool { return true }
		result := s.proveUpdateExitWith(t.Context(), intent.Scope, updateExitCommit, nil, final, survey, send, bound, true)
		if !slices.Equal(signals, []signalEvent{{server.pid, unix.SIGTERM}, {helper.pid, unix.SIGTERM}, {pg.pid, unix.SIGINT}}) {
			t.Fatalf("signal order = %v, want server, helper, postmaster", signals)
		}
		if result.allGone == nil || !slices.Equal(result.allGone.attempts, attempts) {
			t.Fatal("sweep proof did not contain all attempts in cleanup order")
		}
	})
	t.Run("requires_fresh_restricted", func(t *testing.T) {
		s, intent, survey, fake := newUpdateExitFixture(t)
		pg := startUpdateExitChild(t, "ordinary")
		intent.Role = "postmaster"
		intent.Number = 1
		permitUpdateExitChild(t, s, intent, pg)
		noSignal := func(int, unix.Signal, *unix.Siginfo, int) error {
			t.Fatal("PostgreSQL was signaled before a fresh restricted departure proof")
			return nil
		}
		if got := s.proveUpdateExitWith(t.Context(), intent.Scope, updateExitAbort, nil, nil, survey, noSignal, bound, false); !got.restrictedGone {
			t.Fatal("initial restricted departure was not proved")
		}
		fake.processesByID[300] = censusFakeOwn(survey.root, "/usr/bin/helper", "helper")
		got := s.proveUpdateExitWith(t.Context(), intent.Scope, updateExitAbort, nil, nil, survey, noSignal, bound, true)
		if got.allGone != nil || got.restrictedGone {
			t.Fatal("full departure accepted an earlier restricted result")
		}
		updateHoldCheck(t, unix.PidfdSendSignal(pg.fd, 0, nil, 0))
	})
	t.Run("bound_postgres_helper", func(t *testing.T) {
		f := newUpdateProcessFixture(t)
		seedUpdateExitOriginal(t, f.store, f.intent)
		f.intent.Role = "recovery"
		f.intent.Number = 2
		survey := f.store.cell.processSurvey(processCensusProc{})
		survey.root = f.store.cell.path("journal", "updates", f.intent.Scope.Operation)
		expected := []updateExitExpectation{{f.intent.Attempt, f.intent.Role, updatePermitBound}}
		var got updateExitResult
		var sent []unix.Signal
		send := func(fd int, sig unix.Signal, info *unix.Siginfo, flags int) error {
			sent = append(sent, sig)
			return unix.PidfdSendSignal(fd, sig, info, flags)
		}
		process, err := launchUpdateProcess(t.Context(), f.store, f.intent, f.args(), f.environment(), nil, func(stage string, _ updateLaunchedProcess) {
			if stage == "bound" {
				got = f.store.proveUpdateExitWith(t.Context(), f.intent.Scope, updateExitCommit, expected, nil, survey, send, bound, false)
				updateHoldCheck(t, f.store.hold.Close())
			}
		})
		if process.Handle != nil {
			updateHoldCheck(t, process.Handle.Close())
		}
		if err == nil || !got.restrictedGone || got.allGone != nil || !slices.Equal(sent, []unix.Signal{unix.SIGTERM}) {
			t.Fatal("bound PostgreSQL attempt did not depart as an inert helper")
		}
		f.read(t, updatePermitBound)
	})
	t.Run("bound_postgres_without_helper_identity", func(t *testing.T) {
		s, intent, survey, _ := newUpdateExitFixture(t)
		pg := startUpdateExitChild(t, "ordinary")
		intent.Role = "postmaster"
		intent.Number = 1
		dir := permitUpdateExitChild(t, s, intent, pg)
		updateHoldCheck(t, os.Remove(filepath.Join(dir, updatePermitFiles[2])))
		noSignal := func(int, unix.Signal, *unix.Siginfo, int) error {
			t.Fatal("an unverifiable bound PostgreSQL launch was signaled as an inert helper")
			return nil
		}
		got := s.proveUpdateExitWith(t.Context(), intent.Scope, updateExitCommit, nil, nil, survey, noSignal, bound, true)
		if !got.restrictedGone || got.allGone != nil || got.state != updateExitNeedsFinalEvidence {
			t.Fatal("an unverifiable bound PostgreSQL launch bypassed the final evidence requirement")
		}
	})
	t.Run("final_census_covers_postgres_children", func(t *testing.T) {
		s, intent, survey, fake := newUpdateExitFixture(t)
		pg := startUpdateExitChild(t, "ordinary")
		intent.Role = "postmaster"
		intent.Number = 1
		permitUpdateExitChild(t, s, intent, pg)
		parent := censusFakeOwn(survey.root, "/usr/bin/postgres", "postgres")
		parent.start = pg.birth
		fake.processesByID[pg.pid] = parent
		child := censusFakeOwn(survey.root, parent.exe, "postgres")
		child.parent = pg.pid
		fake.processesByID[pg.pid+1] = child
		got := s.proveUpdateExitWith(t.Context(), intent.Scope, updateExitAbort, nil, nil, survey, unix.PidfdSendSignal, bound, true)
		if !got.restrictedGone || got.allGone != nil {
			t.Fatal("full departure omitted a remaining PostgreSQL child")
		}
	})
}

func TestUpdateExitHardAbortSweep(t *testing.T) {
	for _, row := range []struct {
		name, interruption string
		reason             updateExitReason
		mode               updateExitMode
		wantState          updateExitState
		wantSignals        []unix.Signal
		wantGone           bool
	}{
		{name: "hard_after_fast_wait", reason: updateExitAbort, mode: updateExitHardAbort, wantSignals: []unix.Signal{unix.SIGINT, unix.SIGKILL}, wantGone: true},
		{name: "fast_abort_has_no_hard_signal", reason: updateExitAbort, mode: updateExitFast, wantState: updateExitStillThere, wantSignals: []unix.Signal{unix.SIGINT}},
		{name: "hard_abort_only", reason: updateExitCommit, mode: updateExitHardAbort},
		{name: "fast_refused", interruption: "send_error", reason: updateExitAbort, mode: updateExitHardAbort, wantSignals: []unix.Signal{unix.SIGINT}},
		{name: "cut_after_fast", interruption: "cancel", reason: updateExitAbort, mode: updateExitHardAbort, wantSignals: []unix.Signal{unix.SIGINT}},
		{name: "hold_lost_after_fast", interruption: "hold", reason: updateExitAbort, mode: updateExitHardAbort, wantSignals: []unix.Signal{unix.SIGINT}},
		{name: "foreign_restricted_process", interruption: "foreign", reason: updateExitAbort, mode: updateExitHardAbort},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, intent, survey, fake := newUpdateExitFixture(t)
			p := startUpdateExitChild(t, "ignore")
			intent.Role = "postmaster"
			intent.Number = 1
			permitUpdateExitChild(t, s, intent, p)
			if row.interruption == "foreign" {
				fake.processesByID[300] = censusFakeOwn(survey.root, "/usr/bin/helper", "helper")
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var signals []unix.Signal
			var sentFast time.Time
			bound := 30 * time.Millisecond
			if row.wantGone {
				bound = 500 * time.Millisecond
			}
			send := func(fd int, sig unix.Signal, info *unix.Siginfo, flags int) error {
				if updateExitHandlePID(t, fd) != p.pid {
					t.Fatal("signal did not use the launch binding")
				}
				signals = append(signals, sig)
				if sig == unix.SIGKILL && time.Since(sentFast) < bound {
					t.Fatal("hard shutdown did not wait out fast shutdown")
				}
				if sig == unix.SIGINT {
					sentFast = time.Now()
					switch row.interruption {
					case "send_error":
						return unix.EPERM
					case "cancel":
						cancel()
					case "hold":
						updateHoldCheck(t, s.hold.Close())
					}
				}
				return unix.PidfdSendSignal(fd, sig, info, flags)
			}
			got := s.proveUpdateExitWithMode(ctx, intent.Scope, row.reason, nil, nil, survey, send, bound, row.mode)
			if !slices.Equal(signals, row.wantSignals) {
				t.Fatalf("shutdown signals = %v, want %v", signals, row.wantSignals)
			}
			if got.state != row.wantState || (got.allGone != nil) != row.wantGone {
				t.Fatalf("shutdown state = %d, all gone = %t", got.state, got.allGone != nil)
			}
			if got.allGone != nil && (len(got.allGone.postgres) != 1 || got.allGone.postgres[0].Intent != intent ||
				got.allGone.postgres[0].Binding.PID != p.pid || got.allGone.postgres[0].Binding.Identity != p.birth) {
				t.Fatal("departure proof lost the authoritative PostgreSQL binding")
			}
		})
	}
}

func TestUpdateExitProofCarriesOnlyPermittedPostgres(t *testing.T) {
	s, intent, survey, _ := newUpdateExitFixture(t)
	intent.Role = "postmaster"
	intent.Number = 1
	pg := startUpdateExitChild(t, "ordinary")
	permitUpdateExitChild(t, s, intent, pg)
	pg.end(t)
	for i, role := range []string{"recovery", "worker"} {
		other := intent
		other.Attempt = "attempt_" + strings.Repeat(string(rune('p'+i)), 16)
		other.Role = role
		other.Number = 0
		if role == "recovery" {
			other.Number = 2
		}
		child := startUpdateExitChild(t, "ordinary")
		dir := permitUpdateExitChild(t, s, other, child)
		if role == "recovery" {
			updateHoldCheck(t, os.Remove(filepath.Join(dir, updatePermitFiles[2])))
		}
		child.end(t)
	}
	got := s.proveUpdateExitWithMode(t.Context(), intent.Scope, updateExitAbort, nil, nil, survey, unix.PidfdSendSignal, time.Second, updateExitFast)
	if got.allGone == nil || len(got.allGone.attempts) != 3 || len(got.allGone.postgres) != 1 || got.allGone.postgres[0].Intent != intent {
		t.Fatal("departure proof must identify exactly the permitted PostgreSQL attempts")
	}
}

func TestUpdateExitPostgresLaunchOrder(t *testing.T) {
	const anotherBoot = "linux:1eb5cd35-512c-4b69-8699-29829ab7b8be"
	for _, row := range []struct{ name, boot, tick string }{
		{"equal_ticks", updateExitOldBoot, ":21"},
		{"reversed_ticks", updateExitOldBoot, ":19"},
		{"different_earlier_boots", anotherBoot, ":5"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, intent, survey, _ := newUpdateExitFixture(t)
			intent.Boot, intent.ParentPID, intent.ParentIdentity = updateExitOldBoot, 46, updateExitOldBoot+":2"
			want := []string{"attempt_zzzzzzzzzzzzzzzz", "attempt_yyyyyyyyyyyyyyyy", "attempt_xxxxxxxxxxxxxxxx"}
			for i, attempt := range want {
				intent.Attempt, intent.Role, intent.Number = attempt, updatePGPermitRole(i > 0), i+1
				birth := updateExitOldBoot + ":21"
				if i == 2 {
					intent.Boot, intent.ParentIdentity = row.boot, row.boot+":2"
					birth = row.boot + row.tick
				}
				permitUpdateExitChild(t, s, intent, updateExitChild{pid: 51 + i, birth: birth})
			}
			intent.Attempt, intent.Number = "attempt_wwwwwwwwwwwwwwww", 4
			updateHoldCheck(t, s.beginUpdatePermit(t.Context(), intent))
			intent.Attempt, intent.Number = "attempt_vvvvvvvvvvvvvvvv", 5
			updateHoldCheck(t, s.beginUpdatePermit(t.Context(), intent))
			_, err := s.writeUpdatePermit(t.Context(), intent, updatePermitBinding{updateProgressDigest(updatePermitTestJSON(t, intent)), 55, row.boot + ":33"})
			updateHoldCheck(t, err)
			got := s.proveUpdateExitWith(t.Context(), intent.Scope, updateExitCommit, nil, nil, survey, nil, 0, true).allGone
			if got == nil || len(got.attempts) != 5 || len(got.permits) != 5 {
				t.Fatal("departure omitted launch records from the complete census")
			}
			for i, attempt := range append(want, "attempt_wwwwwwwwwwwwwwww", "attempt_vvvvvvvvvvvvvvvv") {
				if got.permits[attempt].Intent.Number != i+1 {
					t.Fatalf("launch %d lost its durable number", i+1)
				}
			}
			if len(got.postgres) != len(want) {
				t.Fatal("unpermitted launch entered the permitted PostgreSQL list")
			}
			for i, attempt := range want {
				if got.postgres[i] != got.permits[attempt] {
					t.Fatalf("permitted launch at position %d does not follow launch number", i+1)
				}
			}
			if got.lastPG != got.permits[want[2]] {
				t.Fatal("last permitted PostgreSQL was not launch number 3")
			}
		})
	}
}

func TestUpdateExitRefusesBrokenLaunchHistory(t *testing.T) {
	for _, row := range []string{"middle_removed", "original_removed", "duplicate", "intent", "binding", "permission", "expected_tail_removed"} {
		t.Run(row, func(t *testing.T) {
			s, intent, survey, _ := newUpdateExitFixture(t)
			intent.Boot, intent.ParentPID, intent.ParentIdentity = updateExitOldBoot, 46, updateExitOldBoot+":2"
			var dirs [3]string
			for i := range dirs {
				intent.Attempt = "attempt_" + strings.Repeat(string(rune('a'+i)), 16)
				intent.Role, intent.Number = updatePGPermitRole(i > 0), i+1
				dirs[i] = permitUpdateExitChild(t, s, intent, updateExitChild{pid: 51 + i, birth: updateExitOldBoot + ":21"})
			}
			var expected []updateExitExpectation
			switch row {
			case "middle_removed":
				updateHoldCheck(t, os.RemoveAll(dirs[1]))
			case "original_removed":
				updateHoldCheck(t, os.RemoveAll(dirs[0]))
			case "duplicate":
				intent.Number = 2
				for i, raw := range updatePermitFixtureRecords(t, intent) {
					updateHoldCheck(t, os.WriteFile(filepath.Join(dirs[2], updatePermitFiles[i]), raw, 0o600))
				}
			case "expected_tail_removed":
				expected = []updateExitExpectation{{intent.Attempt, intent.Role, updatePermitPermitted}}
				updateHoldCheck(t, os.RemoveAll(dirs[2]))
			case "binding":
				updateHoldCheck(t, os.WriteFile(filepath.Join(dirs[2], updatePermitFiles[1]), []byte("{}"), 0o600))
			default:
				updateHoldCheck(t, os.WriteFile(filepath.Join(dirs[2], row+".json"), []byte("{}"), 0o600))
			}
			got := s.proveUpdateExitWith(t.Context(), intent.Scope, updateExitAbort, expected, nil, survey, nil, 0, true)
			if got.allGone != nil || got.restrictedGone {
				t.Fatal("departure accepted broken private PostgreSQL launch history")
			}
			if row == "expected_tail_removed" && (got.state != updateExitMissingPermit || got.attempt != intent.Attempt) {
				t.Fatal("surviving prefix did not report the independently required permit missing")
			}
		})
	}
}

func TestUpdateExitWaitCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	fd, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
	updateHoldCheck(t, err)
	t.Cleanup(func() { _ = unix.Close(fd) })
	if waitUpdateExitProcess(ctx, fd, time.Millisecond) {
		t.Fatal("cancelled wait reported a completed observation window")
	}
}

func TestUpdateExitHardAbortReobserves(t *testing.T) {
	s, _, _, _ := newUpdateExitFixture(t)
	fd, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
	updateHoldCheck(t, err)
	var observations int
	var signals []unix.Signal
	observe := func() (updateExitState, int) {
		observations++
		if observations == 1 {
			return updateExitStillThere, fd
		}
		return updateExitDeparted, -1
	}
	send := func(_ int, sig unix.Signal, _ *unix.Siginfo, _ int) error {
		signals = append(signals, sig)
		return nil
	}
	got := s.stopUpdateExitProcess(t.Context(), updateExitAbort, updateExitHardAbort, observe, send, 10*time.Millisecond, nil)
	if got != updateExitDeparted || observations != 2 || !slices.Equal(signals, []unix.Signal{unix.SIGINT}) {
		t.Fatal("hard abort must freshly observe the binding before escalation")
	}
}

func updateExitHandlePID(t *testing.T, fd int) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("/proc/self/fdinfo", strconv.Itoa(fd)))
	updateHoldCheck(t, err)
	for line := range strings.SplitSeq(string(raw), "\n") {
		if pid, ok := strings.CutPrefix(line, "Pid:\t"); ok {
			number, err := strconv.Atoi(pid)
			updateHoldCheck(t, err)
			return number
		}
	}
	t.Fatal("signal target was not a pidfd")
	return 0
}

func readUpdateExitFixtureRecords(t *testing.T, dir string) (result [3]string) {
	t.Helper()
	for i, name := range updatePermitFiles {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			updateHoldCheck(t, err)
		}
		result[i] = string(data)
	}
	return result
}

func TestUpdateExitWaitReobserves(t *testing.T) {
	s, _, _, _ := newUpdateExitFixture(t)
	p := startUpdateExitChild(t, "ignore")
	var observations, signals int
	const bound = 20 * time.Millisecond
	var delivered []time.Time
	observe := func() (updateExitState, int) {
		observations++
		fd, err := unix.Dup(p.fd)
		updateHoldCheck(t, err)
		return updateExitStillThere, fd
	}
	send := func(_ int, _ unix.Signal, _ *unix.Siginfo, _ int) error {
		signals++
		delivered = append(delivered, time.Now())
		return nil // Delivery alone never makes the process exit.
	}
	got := s.stopUpdateExitProcess(t.Context(), updateExitAbort, updateExitRestricted, observe, send, bound, nil)
	if observations != 3 || signals != 2 || got != updateExitStillThere {
		t.Fatalf("after both waits: observations=%d, signals=%d, state=%d", observations, signals, got)
	}
	if delivered[1].Sub(delivered[0]) < bound || time.Since(delivered[1]) < bound {
		t.Fatal("polite or hard wait returned early while its handle remained live")
	}
}

func TestUpdateExitUnboundAndInventory(t *testing.T) {
	for _, row := range []string{"live_parent", "legacy_parent_unknown", "legacy_earlier_boot", "before_intent", "wrong_scope", "private_attempt_name", "blind_proc"} {
		t.Run(row, func(t *testing.T) {
			s, intent, survey, fake := newUpdateExitFixture(t)
			permits := filepath.Join(survey.root, "permits")
			switch row {
			case "live_parent":
				updateHoldCheck(t, s.beginUpdatePermit(t.Context(), intent))
			case "legacy_parent_unknown", "legacy_earlier_boot":
				intent.ParentPID, intent.ParentIdentity = 0, ""
				if row == "legacy_earlier_boot" {
					intent.Boot = updateExitOldBoot
				}
				dir := filepath.Join(permits, intent.Attempt)
				updateHoldCheck(t, os.MkdirAll(dir, 0o700))
				updateHoldCheck(t, os.WriteFile(filepath.Join(dir, "intent.json"), updatePermitTestJSON(t, intent), 0o600))
			case "before_intent":
				updateHoldCheck(t, os.MkdirAll(filepath.Join(permits, intent.Attempt), 0o700))
			case "wrong_scope":
				intent.Scope.Generation++
			case "private_attempt_name":
				updateHoldCheck(t, os.MkdirAll(filepath.Join(permits, "untrusted name"), 0o700))
			case "blind_proc":
				p := startUpdateExitChild(t, "ordinary")
				permitUpdateExitChild(t, s, intent, p)
				fake.namespace = "pid:[11]"
			}
			noSignal := func(int, unix.Signal, *unix.Siginfo, int) error {
				t.Fatal("departure check tried to signal without a usable binding or census")
				return nil
			}
			got := s.proveUpdateExitWith(t.Context(), intent.Scope, updateExitAbort, nil, nil, survey, noSignal, time.Second, true)
			switch row {
			case "live_parent":
				if got.allGone != nil || got.attempt != intent.Attempt || got.state != updateExitStillThere {
					t.Fatal("live barrier owner did not block departure")
				}
			case "legacy_parent_unknown":
				if got.allGone != nil || got.attempt != intent.Attempt || got.state != updateExitUnknown {
					t.Fatal("missing barrier owner was treated as an exited process")
				}
			case "legacy_earlier_boot":
				if got.allGone == nil || !slices.Equal(got.allGone.attempts, []string{intent.Attempt}) {
					t.Fatal("earlier boot did not establish that the legacy barrier owner departed")
				}
			case "before_intent":
				if got.allGone == nil || !slices.Equal(got.allGone.attempts, []string{intent.Attempt}) {
					t.Fatal("empty attempt prefix was not covered by an empty census")
				}
			case "blind_proc":
				if got.allGone != nil || got.attempt != intent.Attempt || got.state != updateExitUnknown {
					t.Fatal("a same-boot attempt from another PID namespace was treated as gone")
				}
			default:
				if got.allGone != nil || got.attempt != "" || got.state != updateExitUnknown {
					t.Fatal("unverified inventory produced a proof or exposed an untrusted name")
				}
			}
		})
	}
}

func TestUpdateExitExpectedPermits(t *testing.T) {
	for _, row := range []string{"permits_folder", "attempt_folder", "attempt_empty", "permission", "malformed_permission", "role", "empty"} {
		t.Run(row, func(t *testing.T) {
			s, intent, survey, _ := newUpdateExitFixture(t)
			permits := filepath.Join(survey.root, "permits")
			var expected []updateExitExpectation
			if row == "empty" {
				updateHoldCheck(t, os.Mkdir(permits, 0o700))
			} else {
				guard := startUpdateExitChild(t, "ordinary")
				intent.Role = "server"
				permitUpdateExitChild(t, s, intent, guard)
				p := startUpdateExitChild(t, "ordinary")
				intent.Attempt = "attempt_bbbbbbbbbbbbbbbb"
				intent.Role = "postmaster"
				intent.Number = 1
				dir := permitUpdateExitChild(t, s, intent, p)
				expected = []updateExitExpectation{{intent.Attempt, intent.Role, updatePermitPermitted}}
				switch row {
				case "permits_folder":
					updateHoldCheck(t, os.RemoveAll(permits))
				case "attempt_folder":
					updateHoldCheck(t, os.RemoveAll(dir))
				case "attempt_empty":
					for _, name := range updatePermitFiles {
						updateHoldCheck(t, os.Remove(filepath.Join(dir, name)))
					}
				case "permission":
					updateHoldCheck(t, os.Remove(filepath.Join(dir, updatePermitFiles[2])))
				case "malformed_permission":
					updateHoldCheck(t, os.WriteFile(filepath.Join(dir, updatePermitFiles[2]), []byte("{}"), 0o600))
				case "role":
					expected[0].role = "recovery"
				}
			}
			noSignal := func(int, unix.Signal, *unix.Siginfo, int) error {
				t.Fatal("departure signaled despite missing required launch evidence")
				return nil
			}
			got := s.proveUpdateExitWith(t.Context(), intent.Scope, updateExitAbort, expected, nil, survey, noSignal, time.Second, true)
			if row == "empty" {
				if got.allGone == nil || len(got.allGone.attempts) != 0 {
					t.Fatal("empty inventory and expectations did not prove prelaunch absence")
				}
			} else {
				wantState := updateExitMissingPermit
				if row == "malformed_permission" {
					wantState = updateExitUnknown
				}
				if got.allGone != nil || got.restrictedGone || got.state != wantState || got.attempt != intent.Attempt {
					t.Fatal("missing or damaged required launch evidence did not refuse before departure")
				}
			}
		})
	}
}

func TestUpdateExitRejectsUnheldStore(t *testing.T) {
	s, intent, _, _ := newUpdateExitFixture(t)
	updateHoldCheck(t, s.hold.Close())
	if got := s.proveUpdateExit(t.Context(), intent.Scope, updateExitAbort, nil, nil); got.allGone != nil || got.state != updateExitUnknown {
		t.Fatal("production departure entry admitted an operation without its hold")
	}
}
