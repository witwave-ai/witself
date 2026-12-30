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
	intent.Boot, intent.ParentPID, intent.ParentIdentity = boot, os.Getpid(), parent
	root := store.cell.path("journal", "updates", intent.Scope.Operation)
	fake := newCensusFake()
	survey := &processSurvey{proc: fake, root: root, uid: censusFakeUser, self: censusFakeSelf}
	return store, intent, survey, fake
}

func permitUpdateExitChild(t *testing.T, s updateStore, intent updatePermitIntent, child updateExitChild) string {
	t.Helper()
	ctx := t.Context()
	updateHoldCheck(t, s.beginUpdatePermit(ctx, intent))
	intentBytes := updatePermitTestJSON(t, intent)
	binding, err := s.writeUpdatePermit(ctx, intent, updatePermitBinding{updateProgressDigest(intentBytes), child.pid, child.birth})
	updateHoldCheck(t, err)
	_, err = s.writeUpdatePermit(ctx, intent, updatePermitPermission{binding})
	updateHoldCheck(t, err)
	return s.cell.path("journal", "updates", intent.Scope.Operation, "permits", intent.Attempt)
}

func TestUpdateExitSweep(t *testing.T) {
	type signalEvent struct {
		pid int
		sig unix.Signal
	}
	const bound = 250 * time.Millisecond
	for _, row := range []struct {
		name        string
		role        string
		reason      updateExitReason
		damage      string
		census      censusAnswer
		loseHold    bool
		mode        string
		wantProof   bool
		wantAttempt bool
		wantState   updateExitState
		wantSignals []unix.Signal
	}{
		{name: "polite", role: "server", reason: updateExitAbort, wantProof: true, wantSignals: []unix.Signal{unix.SIGTERM}},
		{name: "hard", role: "worker", reason: updateExitAbort, mode: "ignore", wantProof: true, wantSignals: []unix.Signal{unix.SIGTERM, unix.SIGKILL}},
		{name: "postgres_fast", role: "postmaster", reason: updateExitCommit, wantProof: true, wantSignals: []unix.Signal{unix.SIGINT}},
		{name: "postgres_no_hard", role: "postmaster", reason: updateExitCommit, mode: "ignore", wantAttempt: true, wantState: updateExitStillThere, wantSignals: []unix.Signal{unix.SIGINT}},
		{name: "recovery_no_hard", role: "recovery", reason: updateExitCommit, mode: "ignore", wantAttempt: true, wantState: updateExitStillThere, wantSignals: []unix.Signal{unix.SIGINT}},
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
			result := s.proveUpdateExitWith(t.Context(), intent.Scope, row.reason, survey, send, bound)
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
		s, intent, survey, _ := newUpdateExitFixture(t)
		var pg, helper, server updateExitChild
		var attempts []string
		for i, row := range []struct {
			role string
			p    *updateExitChild
		}{{"postmaster", &pg}, {"helper", &helper}, {"server", &server}} {
			*row.p = startUpdateExitChild(t, "ordinary")
			intent.Attempt = "attempt_" + strings.Repeat(string(rune('a'+i)), 16)
			intent.Role = row.role
			permitUpdateExitChild(t, s, intent, *row.p)
			attempts = append(attempts, intent.Attempt)
		}
		slices.Reverse(attempts)
		var signals []signalEvent
		send := func(fd int, sig unix.Signal, info *unix.Siginfo, flags int) error {
			signals = append(signals, signalEvent{updateExitHandlePID(t, fd), sig})
			return unix.PidfdSendSignal(fd, sig, info, flags)
		}
		result := s.proveUpdateExitWith(t.Context(), intent.Scope, updateExitCommit, survey, send, bound)
		if !slices.Equal(signals, []signalEvent{{server.pid, unix.SIGTERM}, {helper.pid, unix.SIGTERM}, {pg.pid, unix.SIGINT}}) {
			t.Fatalf("signal order = %v, want server, helper, postmaster", signals)
		}
		if result.allGone == nil || !slices.Equal(result.allGone.attempts, attempts) {
			t.Fatal("sweep proof did not contain all attempts in cleanup order")
		}
	})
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
	got := s.stopUpdateExitProcess(t.Context(), updateExitAbort, false, observe, send, bound)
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
			got := s.proveUpdateExitWith(t.Context(), intent.Scope, updateExitAbort, survey, noSignal, time.Second)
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
			default:
				if got.allGone != nil || got.attempt != "" || got.state != updateExitUnknown {
					t.Fatal("unverified inventory produced a proof or exposed an untrusted name")
				}
			}
		})
	}
}

func TestUpdateExitRejectsUnheldStore(t *testing.T) {
	s, intent, _, _ := newUpdateExitFixture(t)
	updateHoldCheck(t, s.hold.Close())
	if got := s.proveUpdateExit(t.Context(), intent.Scope, updateExitAbort); got.allGone != nil || got.state != updateExitUnknown {
		t.Fatal("production departure entry admitted an operation without its hold")
	}
}
