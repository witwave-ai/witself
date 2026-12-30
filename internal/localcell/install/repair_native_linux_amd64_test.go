package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"golang.org/x/sys/unix"
)

type repairNativeReceipt struct {
	Outcome, Reason, Record, Message string
	InstallationID                   string `json:"installation_id"`
	DesiredState                     string `json:"desired_state"`
}

func (s *managedService) repair(code int, reason RepairReason, desired, advice string) repairNativeReceipt {
	s.t.Helper()
	raw := s.command(code, "local", "repair", "--root", s.root)
	var r repairNativeReceipt
	if bytes.Count(raw, []byte("\n")) != 1 || json.Unmarshal(raw, &r) != nil || r.InstallationID != s.id || (code == 0) != (r.Outcome == "succeeded") {
		s.t.Fatal("invalid repair receipt")
	}
	if r.Reason != string(reason) || r.DesiredState != desired || !strings.Contains(r.Message, advice) {
		s.t.Fatalf("repair answered %s with %s, want %s with %s and its advice", r.Reason, r.DesiredState, reason, desired)
	}
	return r
}

// faulted seeds the mark, checks what status says and returns the record.
func (s *managedService) faulted(desired string, marked bool) localcell.ServiceDescriptor {
	s.t.Helper()
	d := repairFault(s.t, s.root, desired, marked)
	s.faultStatus()
	return d
}

func (s *managedService) faultStatus() {
	t := s.t
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	serviceWait(ctx, t, "faulted status", func() bool {
		r := s.local(0, "status")
		return r.State == "faulted" && strings.Contains(r.Message, "witself local repair")
	})
}

// observed waits until the live host reports the state and has no work.
func (s *managedService) observed(state string) {
	t := s.t
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	serviceWait(ctx, t, state+" host", func() bool {
		h, err := s.cell.Control(ctx, "observe")
		return err == nil && !h.WorkInFlight && h.State == state
	})
}

// repaired runs the repair with no host and checks its one write and that a
// second run finds nothing.
func (s *managedService) repaired(before localcell.ServiceDescriptor, advice string) {
	t := s.t
	t.Helper()
	s.cleared(before, advice)
	s.idle()
	if state := s.local(0, "status"); state.State != "stopped" || state.Message != "" {
		t.Fatal("the repaired cell is not stopped")
	}
	s.repair(0, RepairNone, before.DesiredState, "No fault was recorded when this command read the records last, and it did not clear one. Nothing was changed.")
}

// cleared runs the repair once and checks its one write from the files alone,
// so that the next command of this installation is its caller's.
func (s *managedService) cleared(before localcell.ServiceDescriptor, advice string) {
	t := s.t
	t.Helper()
	journal := fixtureBytes(t, filepath.Join(s.root, "journal/operations.jsonl"))
	s.repair(0, RepairRepaired, before.DesiredState, advice)
	repairCleared(t, s.root, before)
	if !bytes.HasPrefix(fixtureBytes(t, filepath.Join(s.root, "journal/operations.jsonl")), journal) {
		t.Fatal("the repair changed an acknowledged journal record")
	}
	// host() compares the next record with this one: the request for running
	// is one more revision.
	s.descriptor = serviceDescriptor(t, s.root)
	s.descriptor.DesiredState = "running"
}

// ended signals a host that started no program and joins that one child. A
// host that outlives the bound is killed, joined and a failure. The identities
// of earlier programs are not asked: this host has none of its own.
func (s *managedService) ended(cmd *exec.Cmd, end syscall.Signal) {
	t := s.t
	t.Helper()
	interrupted := syscall.Kill(-cmd.Process.Pid, end)
	if interrupted != nil {
		_ = cmd.Process.Kill()
	}
	timer := time.AfterFunc(45*time.Second, func() { _ = cmd.Process.Kill() })
	err := cmd.Wait()
	inTime := timer.Stop()
	if interrupted != nil {
		t.Fatal("the faulted host could not be interrupted")
	}
	if !inTime {
		t.Fatal("the faulted host did not end within its bound")
	}
	if err != nil {
		t.Fatal("the faulted host did not end cleanly")
	}
	serviceGuards(t, s.root, false, false)
}

func (s *managedService) idle() {
	t := s.t
	t.Helper()
	i, err := s.cell.Inspect(t.Context())
	removeMust(t, err)
	for _, name := range []string{"postgres", "server", "worker"} {
		if i.Processes[name].Alive {
			t.Fatalf("%s is still alive", name)
		}
	}
}

// resumed proves the command that the receipt names: the cell is healthy in a
// foreground host again and still holds the row written before the fault.
func (s *managedService) resumed() {
	host := s.foreground()
	s.recordChildren(s.t.Context())
	s.use("before-fault", "after-repair")
	s.reap(host, false)
	s.remove()
}

func (s *managedService) repairForeground(desired string) {
	host := s.foreground()
	s.recordChildren(s.t.Context())
	s.use("", "before-fault")
	var before localcell.ServiceDescriptor
	if desired == "running" {
		// A killed host leaves the cell's programs running.
		s.reap(host, true)
		before = s.faulted(desired, true)
		if r := s.local(1, "start"); r.Reason != string(ServiceStateRefused) {
			s.t.Fatal("start did not refuse the fault")
		}
		s.childrenLive(true)
		if !reflect.DeepEqual(serviceDescriptor(s.t, s.root), before) {
			s.t.Fatal("the refused start changed the service record")
		}
	} else {
		// A live host stops the programs, stays and is refused.
		before = s.faulted(desired, true)
		s.observed("faulted")
		s.repair(1, RepairHostRunning, desired, "press Ctrl-C there")
		s.reap(host, false)
	}
	s.repaired(before, "run witself local start.")
	s.childrenLive(false)
	s.resumed()
}

// registeredFault registers the cell, writes the marker, faults the service
// under its live host, sees the repair refuse that host and stops the unit.
func (s *managedService) registeredFault(desired string) localcell.ServiceDescriptor {
	t := s.t
	t.Helper()
	ctx := t.Context()
	r := s.local(0, "register")
	s.command(0, "account", "route", "set", "--local-endpoint", r.Endpoint, "test")
	s.registered(false)
	s.recordChildren(ctx)
	s.use("", "before-fault")
	before := s.faulted(desired, true)
	s.observed("faulted")
	s.repair(1, RepairHostRunning, desired, "systemctl --user stop "+filepath.Base(s.unit)+".")
	if !reflect.DeepEqual(serviceDescriptor(t, s.root), before) {
		t.Fatal("a refused repair changed the service record")
	}
	s.manager(ctx, "stop")
	return before
}

// reregistered runs the command that the receipt names and reads the row that
// was written before the fault.
func (s *managedService) reregistered() {
	t := s.t
	t.Helper()
	r := s.local(0, "register")
	if r.State != "running" || !r.Ready {
		t.Fatal("register did not start the repaired cell")
	}
	s.registered(false)
	s.recordChildren(t.Context())
	s.command(0, "account", "route", "set", "--local-endpoint", r.Endpoint, "test")
	s.use("before-fault", "after-repair")
	s.remove()
}

func (s *managedService) repairRegistered(desired string) {
	t := s.t
	ctx := t.Context()
	before := s.registeredFault(desired)
	s.repaired(before, "run witself local register.")
	s.childrenLive(false)

	// The next login starts the enabled unit, and the host decides the rest.
	settled := serviceDescriptor(t, s.root)
	s.manager(ctx, "start")
	s.observed(desired)
	if desired == "running" {
		if s.running().State != "running" {
			t.Fatal("the login did not start the cell")
		}
	} else {
		s.idle()
	}
	if !reflect.DeepEqual(serviceDescriptor(t, s.root), settled) {
		t.Fatal("the login changed the service record")
	}
	s.manager(ctx, "stop")
	s.idle()
	s.reregistered()
}

// repairRegisteredDirect follows the receipt at once: register is the next
// command after the repair, with no status, second repair, login or stop.
func (s *managedService) repairRegisteredDirect(desired string) {
	s.cleared(s.registeredFault(desired), "run witself local register.")
	s.childrenLive(false)
	s.reregistered()
}

func (s *managedService) stopDuringHealth() {
	t := s.t
	ctx := t.Context()
	const cycles, extraCycles = 20, 10
	s.local(0, "register")
	pid, _, _ := s.registered(false)
	witnessed := 0
	for attempt := 1; attempt <= cycles+extraCycles && witnessed < cycles; attempt++ {
		t.Logf("manager stop during health check %d/%d (attempt %d)", witnessed+1, cycles, attempt)
		state, err := s.cell.Inspect(ctx)
		removeMust(t, err)
		if state.Manifest == nil {
			t.Fatal("running fixture manifest is absent")
		}
		// recordChildren orders the tracked handles as postgres, server, worker.
		if s.stopHealthProbe(pid, s.currentChildren[1], state.Manifest.Ports) {
			witnessed++
		} else {
			t.Log("no shutdown receipt within the health probe deadline; repeating the cycle")
		}
		after := serviceDescriptor(t, s.root)
		if after.Faulted || !reflect.DeepEqual(after, s.descriptor) {
			t.Fatal("stopping during health changed the service record")
		}
		s.idle()
		s.childrenLive(false)
		_, err = s.managerCommand(ctx, "reset-failed", filepath.Base(s.unit))
		removeMust(t, err)
		s.manager(ctx, "start")
		s.waitHealthy(ctx, "authenticated health after the manager restart", time.Minute)
		pid, _, _ = s.registered(true)
		s.recordChildren(ctx)
	}
	if witnessed != cycles {
		t.Fatalf("witnessed %d of %d health probe stops after %d attempts", witnessed, cycles, cycles+extraCycles)
	}
	s.remove()
}

// Pausing the fixture server holds its real HTTP health probe in progress.
// The pidfd refers to the tracked executable, even if its PID is reused.
func (s *managedService) stopHealthProbe(hostPID, serverFD int, ports localcell.Ports) bool {
	t := s.t
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	raw, err := s.managerShow(ctx, "InvocationID")
	removeMust(t, err)
	invocation, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), "InvocationID=")
	if !ok || len(invocation) != 32 {
		t.Fatal("systemd did not identify the running invocation")
	}
	show := unitShow(ctx, s.id, "LoadState")
	if show == nil {
		t.Fatal("no manager tool")
	}
	var idle time.Time
	observeIdle := func() bool {
		// Start timing before the request so the idle sample can only shorten the proof window.
		before := time.Now()
		h, err := s.cell.Control(ctx, "observe")
		if err != nil || h.WorkInFlight || h.State != "running" {
			return false
		}
		idle = before
		return true
	}
	serviceWait(ctx, t, "an idle running host before pausing the server", observeIdle)

	removeMust(t, unix.PidfdSendSignal(serverFD, unix.SIGSTOP, nil, 0))
	resumed := false
	defer func() {
		if !resumed {
			_ = unix.PidfdSendSignal(serverFD, unix.SIGCONT, nil, 0)
		}
	}()
	var probe string
	serviceWait(ctx, t, "a pending health connection to the paused server", func() bool {
		current := managedHealthProbeSocket(hostPID, ports)
		if current == "" {
			observeIdle()
		}
		pending := current != "" && current == probe
		probe = current
		return pending
	})
	_, err = s.managerCommand(ctx, "--no-block", "stop", filepath.Base(s.unit))
	removeMust(t, err)
	// Match the HTTP timeout in localHTTPClient. Reading the receipt inside
	// this window proves the probe could not have timed out on its own.
	const probeTimeout = time.Second
	window, endWindow := context.WithDeadline(ctx, idle.Add(probeTimeout))
	defer endWindow()
	witnessed := false
	serviceWait(ctx, t, "a timely health shutdown receipt or the probe deadline", func() bool {
		if window.Err() != nil {
			return true
		}
		log := exec.CommandContext(window, "journalctl", "--no-pager", "-o", "cat", "_SYSTEMD_INVOCATION_ID="+invocation)
		log.Env = show.Env
		raw, err := log.Output()
		if err != nil {
			return false
		}
		for line := range strings.SplitSeq(string(raw), "\n") {
			if strings.HasPrefix(line, "service_shutdown phase=tick operation=health site=health_probe ") ||
				strings.HasPrefix(line, "service_shutdown phase=tick operation=health site=health_ready ") {
				witnessed = time.Since(idle) < probeTimeout
				return true
			}
		}
		return false
	})
	removeMust(t, unix.PidfdSendSignal(serverFD, unix.SIGCONT, nil, 0))
	resumed = true

	serviceWait(ctx, t, "a normal exit of the stopped unit", func() bool {
		raw, err := s.managerShow(ctx, "ActiveState,MainPID,ExecMainCode,ExecMainStatus")
		lines := strings.Split(string(raw), "\n")
		return err == nil && slices.Contains(lines, "ActiveState=inactive") && slices.Contains(lines, "MainPID=0") &&
			slices.Contains(lines, "ExecMainCode=1") && slices.Contains(lines, "ExecMainStatus=0")
	})
	return witnessed
}

// Match the fixture's loopback endpoint and the service host's socket inode.
func managedHealthProbeSocket(pid int, ports localcell.Ports) string {
	proc := filepath.Join("/proc", strconv.Itoa(pid))
	table, err := os.ReadFile(filepath.Join(proc, "net", "tcp"))
	if err != nil {
		return ""
	}
	entries, err := os.ReadDir(filepath.Join(proc, "fd"))
	if err != nil {
		return ""
	}
	sockets := make(map[string]bool)
	for _, entry := range entries {
		if link, err := os.Readlink(filepath.Join(proc, "fd", entry.Name())); err == nil {
			sockets[link] = true
		}
	}
	api := fmt.Sprintf("0100007F:%04X", ports.ServerAPI)
	ready := fmt.Sprintf("0100007F:%04X", ports.ServerHealth)
	for line := range strings.SplitSeq(string(table), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 10 && fields[3] == "01" && (fields[2] == api || fields[2] == ready) &&
			sockets["socket:["+fields[9]+"]"] {
			return fields[9]
		}
	}
	return ""
}

// repairInterrupted cuts a start after the postmaster is up and before its
// process record is written.
func (s *managedService) repairInterrupted() {
	t := s.t
	ctx := t.Context()
	host := s.foreground()
	s.recordChildren(ctx)
	s.use("", "before-fault")
	s.reap(host, false)

	g, err := trust.LoadGeneration(s.root, s.activation.Generation)
	removeMust(t, err)
	cfg, err := configuration(s.root, g)
	removeMust(t, err)
	cleanupPostmaster(t, Request{Root: s.root}, cfg)
	cfg.Failpoint = func(operation, step string) error {
		if operation == "start" && step == "postgres" {
			return errors.New("synthetic cut")
		}
		return nil
	}
	cut, err := localcell.New(cfg)
	removeMust(t, err)
	if cut.Start(ctx) == nil {
		t.Fatal("the start was not cut")
	}
	state, err := s.cell.Inspect(ctx)
	if err != nil || state.Interrupted == nil || state.Interrupted.Operation != "start" || state.Interrupted.Step != "postgres" || !state.Processes["postgres"].Alive {
		t.Fatal("no live postmaster behind an open start")
	}
	postmaster, err := unix.PidfdOpen(state.Processes["postgres"].PID, 0)
	removeMust(t, err)
	defer func() { _ = unix.Close(postmaster) }()
	removeMust(t, os.Remove(filepath.Join(s.root, "run/postgres.json")))

	before := s.faulted("running", true)
	s.repaired(before, "run witself local start.")
	if managedAlive(t, postmaster) {
		t.Fatal("the postmaster survived the repair")
	}
	s.cleanDatabase(cfg)
	s.resumed()
}

// cleanDatabase checks the state a clean shutdown records, and prints nothing.
func (s *managedService) cleanDatabase(cfg localcell.Config) {
	t := s.t
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, filepath.Join(cfg.Binaries.PostgresDir, "pg_controldata"), "-D", filepath.Join(s.root, "pg"))
	cmd.Env = []string{"LC_ALL=C"}
	raw, err := cmd.Output()
	if err != nil || !regexp.MustCompile(`(?m)^Database cluster state: +shut down$`).Match(raw) {
		t.Fatal("the database was not shut down cleanly")
	}
}

// repairPending proves the advice for a cut write that is not the repair's own.
func (s *managedService) repairPending(marked, faulted bool) {
	t := s.t
	host := s.foreground()
	s.recordChildren(t.Context())
	s.use("", "before-fault")
	s.reap(host, false)

	d := repairFault(t, s.root, "running", marked)
	if !faulted {
		repairFailures(t, s.root, d.RepairRevision+1)
	}
	pending, advice := d, "It then refuses because of the fault."
	pending.DesiredState, pending.Revision = "stopped", d.Revision+1
	if !marked && faulted {
		pending.DesiredState, pending.Faulted = "running", true
		advice = "starts a service host, which only reports the fault."
	} else if !faulted {
		advice = "There is no fault."
	}
	repairReplace(t, s.root, "service/transition.json", pending)
	s.repair(1, RepairRecordWritePending, "running", advice)
	switch {
	case marked:
		if r := s.local(1, "start"); r.Reason != string(ServiceStateRefused) {
			t.Fatal("start did not refuse the fault")
		}
	case faulted:
		cmd := s.launched()
		s.observed("faulted")
		// This host has no terminal, so the row ends it as the advice then says.
		s.repair(1, RepairHostRunning, "running", "press Ctrl-C there. "+
			"If witself local start runs it without a terminal, have the program that started it end that host with a normal SIGTERM.")
		s.ended(cmd, syscall.SIGTERM)
	default:
		s.descriptor = d
		s.descriptor.Revision++ // the drop of the cut write
		s.resumed()
		return
	}
	managedAbsent(t, filepath.Join(s.root, "service/transition.json"))
	settled := serviceDescriptor(t, s.root)
	if !settled.Faulted || (settled.DesiredState == "stopped") != marked {
		t.Fatal("the requested state after the advised command differs")
	}
	s.repaired(settled, "run witself local start.")
	s.resumed()
}

// The rows that need a real database, a real host and the login's manager.
func TestRepairNative(t *testing.T) {
	pg := managedPreflight(t)
	cli, rows := buildServiceBinary(t, "witself"), buildServiceRows(t)
	config, err := os.UserConfigDir()
	removeMust(t, err)
	req, _ := fixture(t, pg)
	for _, tc := range []struct {
		name string
		run  func(*managedService)
	}{
		{"interrupted_postgres", (*managedService).repairInterrupted},
		{"registered_running", func(s *managedService) { s.repairRegistered("running") }},
		{"registered_stop_inside_health", (*managedService).stopDuringHealth},
		{"registered_stopped", func(s *managedService) { s.repairRegistered("stopped") }},
		{"registered_direct_running", func(s *managedService) { s.repairRegisteredDirect("running") }},
		{"registered_direct_stopped", func(s *managedService) { s.repairRegisteredDirect("stopped") }},
		{"foreground_running", func(s *managedService) { s.repairForeground("running") }},
		{"foreground_stopped", func(s *managedService) { s.repairForeground("stopped") }},
		{"pending_marked", func(s *managedService) { s.repairPending(true, true) }},
		{"pending_failures", func(s *managedService) { s.repairPending(false, true) }},
		{"pending_clear", func(s *managedService) { s.repairPending(false, false) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := managedInstallation(t, req, cli, rows, config)
			tc.run(s)
		})
	}
}
