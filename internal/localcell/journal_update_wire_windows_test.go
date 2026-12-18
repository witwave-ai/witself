package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/runtimeconfig"
	"golang.org/x/sys/windows"
)

func init() {
	journalUpdateWindowsDirectorySync = assertJournalUpdateWindowsDirectorySync
	journalUpdateWindowsChildEntry = runJournalUpdateWindowsChild
	journalUpdateOwnWindowsChild = startJournalUpdateWindowsChild
	journalUpdateWindowsHostedRemove = checkJournalUpdateWindowsHostedRemove
	journalUpdateWindowsAuthenticatedExit = checkJournalUpdateWindowsAuthenticatedExit
}

func assertJournalUpdateWindowsDirectorySync(t *testing.T, trace *barrierTrace, err error) {
	t.Helper()
	if err != nil || !reflect.DeepEqual(trace.events, []string{"file"}) {
		t.Fatal("Windows settlement did not complete with only the journal file barrier")
	}
}

const (
	journalUpdateComponentMode = "journal-update-windows-component"
	journalUpdateHostMode      = "journal-update-windows-host"
	journalUpdateProcessBudget = 20 * time.Second
)

// The existing supervisor test owns both executable entry points. Neither is
// visible as an extra test parent, and the parent treats process exit separately
// from the authenticated control messages.
func runJournalUpdateWindowsChild(t *testing.T) bool {
	t.Helper()
	for i, arg := range os.Args {
		if arg != "--" || len(os.Args) != i+5 {
			continue
		}
		args := os.Args[i+1:]
		switch args[0] {
		case journalUpdateComponentMode:
			runJournalUpdateWindowsComponent(t, args[1], args[2], args[3] == "migration")
			return true
		case journalUpdateHostMode:
			runJournalUpdateWindowsHost(t, args[1], args[2], args[3])
			return true
		}
	}
	return false
}

func runJournalUpdateWindowsComponent(t *testing.T, component, address string, migration bool) {
	t.Helper()
	dialer := net.Dialer{Timeout: journalUpdateProcessBudget}
	conn, err := dialer.DialContext(t.Context(), "tcp4", address)
	if err != nil {
		t.Fatal("cannot connect to the component fixture owner")
	}
	defer func() { _ = conn.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		_, _ = io.Copy(io.Discard, conn)
		cancel()
	}()
	requestCancel := func() {
		if !migration {
			cancel()
		}
	}
	config := runtimeconfig.LocalShutdown{
		Transport:      runtimeconfig.LocalShutdownNamedPipe,
		DescriptorPath: os.Getenv("WITSELF_LOCAL_SHUTDOWN_DESCRIPTOR"),
	}
	channel, err := InstallLocalShutdown(ctx, requestCancel, config, component)
	if err != nil {
		t.Fatal("cannot install fixture shutdown channel")
	}
	defer func() {
		if channel.Close() != nil {
			t.Error("cannot close fixture shutdown channel")
		}
	}()
	release, cancelRelease := context.WithTimeout(ctx, journalUpdateProcessBudget)
	err = channel.WaitRelease(release)
	cancelRelease()
	if err != nil || (!migration && channel.RuntimeReady() != nil) {
		t.Fatal("component fixture did not reach its selected readiness phase")
	}
	if _, err := conn.Write([]byte{1}); err != nil {
		t.Fatal("component fixture did not report readiness")
	}
	<-ctx.Done()
}

func startJournalUpdateWindowsChild(t *testing.T, c *Cell, component string, migration bool) journalUpdateChild {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal("cannot create component fixture loopback listener")
	}
	defer func() { _ = listener.Close() }()
	environment, err := c.baseEnvironment()
	if err != nil {
		t.Fatal("component fixture environment unavailable")
	}
	environment = appendEnvironment(environment, "WITSELF_RUNTIME=local", "WITSELF_HOME="+c.path("home"), "DSH_HOME="+c.path("home"))
	log, err := openPrivateFile(c.path("logs", "journal-fixture-"+component+".log"), os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal("cannot open component fixture log")
	}
	defer func() { _ = log.Close() }()
	mode := "ready"
	if migration {
		mode = "migration"
	}
	var handle windows.Handle
	original := windowsLaunchCheckpoint
	defer func() { windowsLaunchCheckpoint = original }()
	windowsLaunchCheckpoint = func(stage string, pi windows.ProcessInformation) error {
		if stage == "created" {
			handle = retainedLaunchHandle(t, pi.Process)
		}
		return nil
	}
	args := []string{"-test.run=^TestJournalUpdateSupervisor$", "--", journalUpdateComponentMode, component, listener.Addr().String(), mode}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal("component fixture executable unavailable")
	}
	timeout := c.cfg.Timeout
	c.cfg.Timeout = max(timeout, journalUpdateProcessBudget)
	err = c.launchWindows(executable, args, component, environment, log, nil)
	c.cfg.Timeout = timeout
	if err != nil {
		t.Fatal("cannot launch private Windows component fixture")
	}
	var record ProcessRecord
	identity, alive, err := windowsProcessIdentity(handle)
	pid, pidErr := windows.GetProcessId(handle)
	if err != nil || !alive || pidErr != nil || readJSON(t.Context(), c.path("run", component+".json"), &record) != nil ||
		record.PID != int(pid) || record.StartTime != identity || record.Component != component || record.Root != c.cfg.Root ||
		record.LaunchKind != shutdownLaunchPipe || record.LaunchPending ||
		record.ShutdownEndpoint == "" || record.ShutdownDescriptor == "" {
		t.Fatal("cannot prove ownership of Windows fixture child")
	}
	if listener.SetDeadline(time.Now().Add(journalUpdateProcessBudget)) != nil {
		t.Fatal("cannot set component fixture accept deadline")
	}
	conn, err := listener.AcceptTCP()
	if err != nil {
		t.Fatal("fixture child did not connect before its deadline")
	}
	done := make(chan struct{})
	var waitErr error
	t.Cleanup(func() {
		_ = conn.Close()
		select {
		case <-done:
			if waitErr != nil {
				t.Error("cannot verify Windows fixture child exit")
			}
		case <-time.After(journalUpdateProcessBudget):
			t.Error("Windows fixture child did not exit after releasing its private connection")
		}
	})
	go func() {
		state, err := windows.WaitForSingleObject(handle, windows.INFINITE)
		var code uint32
		if err != nil || state != windows.WAIT_OBJECT_0 || windows.GetExitCodeProcess(handle, &code) != nil || code != 0 {
			waitErr = errors.New("Windows fixture child did not exit successfully")
		}
		close(done)
	}()
	var ready [1]byte
	if conn.SetReadDeadline(time.Now().Add(journalUpdateProcessBudget)) != nil {
		t.Fatal("cannot set component fixture readiness deadline")
	}
	if _, err := io.ReadFull(conn, ready[:]); err != nil || ready[0] != 1 {
		t.Fatal("fixture child did not publish its readiness")
	}
	return journalUpdateChild{pid: record.PID, input: conn, done: done}
}

type journalUpdateHostEvent struct {
	Kind        string
	Error       string
	Interrupted bool
	Descriptor  ServiceDescriptor
}

func runJournalUpdateWindowsHost(t *testing.T, root, evidence, timeout string) {
	t.Helper()
	budget, err := time.ParseDuration(timeout)
	if err != nil {
		t.Fatal("invalid host fixture budget")
	}
	c, err := New(Config{Root: root, Timeout: budget})
	if err != nil {
		t.Fatal("cannot reconstruct host fixture cell")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		cancel()
	}()
	var mu sync.Mutex
	eventCount := 0
	emit := func(e journalUpdateHostEvent) {
		mu.Lock()
		defer mu.Unlock()
		data, err := json.Marshal(e)
		eventCount++
		path := filepath.Join(evidence, fmt.Sprintf("%04d.event", eventCount))
		if err != nil || os.WriteFile(path, data, 0o600) != nil {
			t.Error("cannot publish host fixture event")
		}
	}
	c.observeServiceDescriptor = func(stage string, d ServiceDescriptor) {
		if stage == "descriptor" {
			emit(journalUpdateHostEvent{Kind: "descriptor", Descriptor: d})
		}
	}
	h, _, _, _, _ := supervisorTestHooks()
	h.ticks = make(chan time.Time)
	h.stop = func(ctx context.Context) error {
		err := c.stopServiceChildren(ctx)
		event := journalUpdateHostEvent{Kind: "drain"}
		if err != nil {
			event.Error = err.Error()
			event.Interrupted = errors.Is(err, errJournalInterrupted)
		}
		emit(event)
		return err
	}
	err = c.Run(ctx, SupervisorPolicy{hooks: &h, ShutdownTimeout: c.cfg.Timeout})
	event := journalUpdateHostEvent{Kind: "return"}
	if err != nil {
		event.Error = err.Error()
	}
	emit(event)
	if err != nil {
		t.Error("Windows host fixture Run did not return nil")
	}
}

type journalUpdateWindowsHost struct {
	ctx      context.Context
	input    io.WriteCloser
	evidence string
	observer windowsServiceExitHost
	done     chan struct{}
	waitErr  error
}

func startJournalUpdateWindowsHost(t *testing.T, c *Cell) *journalUpdateWindowsHost {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal("host fixture executable unavailable")
	}
	evidence := t.TempDir()
	environment, err := c.baseEnvironment()
	if err != nil {
		t.Fatal("host fixture environment unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), journalUpdateProcessBudget)
	t.Cleanup(cancel)
	cmd := exec.Command(executable, "-test.run=^TestJournalUpdateSupervisor$", "--", journalUpdateHostMode, c.cfg.Root, evidence, c.cfg.Timeout.String())
	cmd.Env = appendEnvironment(environment, "WITSELF_RUNTIME=local", "WITSELF_HOME="+c.path("home"), "DSH_HOME="+c.path("home"))
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal("cannot open host fixture input")
	}
	if cmd.Start() != nil {
		t.Fatal("cannot start private Windows host fixture")
	}
	host := &journalUpdateWindowsHost{ctx: ctx, input: input, evidence: evidence, done: make(chan struct{})}
	t.Cleanup(func() {
		_ = input.Close()
		select {
		case <-host.done:
			if host.waitErr != nil {
				t.Error("Windows host fixture exited unsuccessfully")
			}
		case <-time.After(journalUpdateProcessBudget):
			t.Error("Windows host did not exit after cancellation")
			_ = cmd.Process.Kill()
			select {
			case <-host.done:
			case <-time.After(journalUpdateProcessBudget):
				t.Error("Windows host could not be joined after termination")
			}
		}
		if host.observer.handle != 0 {
			host.observer.close()
		}
	})
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(cmd.Process.Pid))
	host.observer.handle = handle
	go func() {
		host.waitErr = cmd.Wait()
		close(host.done)
	}()
	if err != nil {
		t.Fatal("cannot retain Windows host fixture process handle")
	}
	return host
}

func (host *journalUpdateWindowsHost) events(t *testing.T) []journalUpdateHostEvent {
	t.Helper()
	entries, err := os.ReadDir(host.evidence)
	if err != nil {
		t.Fatal("cannot read Windows host fixture evidence")
	}
	events := make([]journalUpdateHostEvent, 0, len(entries))
	for i, entry := range entries {
		want := fmt.Sprintf("%04d.event", i+1)
		if entry.Name() != want || !entry.Type().IsRegular() {
			t.Fatal("unexpected Windows host fixture evidence")
		}
		data, err := os.ReadFile(filepath.Join(host.evidence, want))
		var event journalUpdateHostEvent
		if err != nil || json.Unmarshal(data, &event) != nil {
			t.Fatal("cannot decode Windows host fixture evidence")
		}
		events = append(events, event)
	}
	return events
}

func (host *journalUpdateWindowsHost) awaitExit(t *testing.T, c *Cell, timeout <-chan time.Time) {
	t.Helper()
	select {
	case <-host.done:
		if host.waitErr != nil {
			t.Fatal("Windows host fixture did not exit successfully")
		}
	case <-timeout:
		t.Fatal("Windows host fixture did not exit within the observation budget")
	}
	if exited, err := host.observer.exited(); err != nil || !exited {
		t.Fatal("Windows host process handle did not confirm exit")
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 2*time.Second)
	defer cancel()
	if held, err := c.serviceHostLeaseHeld(ctx); err != nil || held {
		t.Fatal("successful exit left host lease held")
	}
}

func checkJournalUpdateWindowsAuthenticatedExit(t, rootOwner *testing.T, history journalUpdateHistory) {
	t.Helper()
	c, d := journalUpdateServiceCell(t, rootOwner)
	host := startJournalUpdateWindowsHost(t, c)
	if _, err := journalUpdateObserve(host.ctx, c, "running"); err != nil {
		t.Fatal("host did not become ready for authenticated exit")
	}
	startup := []journalUpdateHostEvent{{Kind: "drain"}}
	if !reflect.DeepEqual(host.events(t), startup) {
		t.Fatal("startup stop did not return before the host deadline")
	}
	history.plant(t, c)
	worker := journalUpdateOwnChild(t, c, "worker", false)
	server := journalUpdateOwnChild(t, c, "server", false)
	journalUpdateAssertOwnedChild(t, c, "worker", worker)
	journalUpdateAssertOwnedChild(t, c, "server", server)
	before := journalUpdateSnapshotFields(t, c)
	if history.pending == "stop" {
		exitCtx, cancelExit := context.WithTimeout(host.ctx, 2*time.Second)
		_, err := c.ExitServiceHost(exitCtx)
		cancelExit()
		if err == nil {
			t.Fatal("authenticated exit accepted ordinary interrupted drain")
		}
		refused, err := journalUpdateObserve(host.ctx, c, "faulted")
		if err != nil || refused.HostExit != "refused" || refused.Reason != "service_stop_refused" || refused.Healthy {
			t.Fatal("live host did not report its authenticated exit refusal")
		}
		if exited, err := host.observer.exited(); err != nil || exited {
			t.Fatal("refused authenticated exit did not preserve the live host")
		}
		if held, err := c.serviceHostLeaseHeld(host.ctx); err != nil || !held {
			t.Fatal("refused authenticated exit did not retain the host lease")
		}
		d.Faulted = true
		d.Revision++
		journalUpdateAssertDescriptor(t, c, d)
		journalUpdateAssertSnapshot(t, c, before, "service/descriptor.json")
		journalUpdateAssertOwnedChild(t, c, "worker", worker)
		journalUpdateAssertOwnedChild(t, c, "server", server)
		want := append(startup, journalUpdateHostEvent{Kind: "drain", Error: errJournalInterrupted.Error(), Interrupted: true},
			journalUpdateHostEvent{Kind: "descriptor", Descriptor: d})
		if !reflect.DeepEqual(host.events(t), want) {
			t.Fatal("refused authenticated exit published an extra fault or stop result")
		}
		if host.input.Close() != nil {
			t.Fatal("cannot cancel the refused Windows host")
		}
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		host.awaitExit(t, c, timer.C)
		if !reflect.DeepEqual(host.events(t), append(want, journalUpdateHostEvent{Kind: "return"})) {
			t.Fatal("Windows latched refusal did not return nil without a deferred drain")
		}
		journalUpdateAssertDescriptor(t, c, d)
		journalUpdateAssertSnapshot(t, c, before, "service/descriptor.json")
		journalUpdateAssertOwnedChild(t, c, "worker", worker)
		journalUpdateAssertOwnedChild(t, c, "server", server)
		return
	}
	exit, err := c.ExitServiceHost(host.ctx)
	if err != nil {
		t.Fatal("protective hook failed authenticated exit")
	}
	if exit.HostExit != "exited" {
		t.Fatal("authenticated exit did not report an observed host exit")
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	host.awaitExit(t, c, timer.C)
	if !reflect.DeepEqual(host.events(t), append(startup, journalUpdateHostEvent{Kind: "drain"}, journalUpdateHostEvent{Kind: "return"})) {
		t.Fatal("authenticated exit did not report exactly one stop result before returning")
	}
	journalUpdateAwaitChild(t, worker)
	journalUpdateAwaitChild(t, server)
	journalUpdateAssertDescriptor(t, c, d)
	inspection, err := c.Inspect(t.Context())
	if err != nil {
		t.Fatal("inspection refused the exited fixture")
	}
	drained := []string{"worker", "server"}
	if history.pending == "update" {
		journalUpdateAssertWindowsDrainSnapshot(t, c, before, drained)
		if inspection.Interrupted == nil || *inspection.Interrupted != (Interruption{Operation: "update", Step: "prepared"}) {
			t.Fatal("inspection lost the interrupted prefix after exit")
		}
	} else {
		journalUpdateAssertOrdinaryStop(t, c, history)
		journalUpdateAssertWindowsDrainSnapshot(t, c, before, drained, repairLog, "manifest.json")
		if inspection.Interrupted != nil {
			t.Fatal("ordinary authenticated exit left an interrupted operation")
		}
	}
	if _, err := c.Status(t.Context()); err != nil {
		t.Fatal("status refused the exited fixture")
	}
}

func checkJournalUpdateWindowsHostedRemove(t, rootOwner *testing.T, history journalUpdateHistory, purge bool) {
	t.Helper()
	c, d := journalUpdateServiceCell(t, rootOwner)
	writes := journalUpdateDescriptorWrites(c)
	host := startJournalUpdateWindowsHost(t, c)
	status, err := journalUpdateObserve(host.ctx, c, "running")
	if err != nil || !status.Healthy {
		t.Fatal("host fixture did not reach running")
	}
	history.plant(t, c)
	var worker journalUpdateChild
	if history.pending == "stop" {
		worker = journalUpdateOwnChild(t, c, "worker", false)
	}
	before := journalUpdateSnapshotFields(t, c)
	startedWrites := writes.Load()
	err = c.Remove(host.ctx, RemoveOptions{Purge: purge})
	d.DesiredState = "stopped"
	d.Revision++
	stopped := d
	want := []journalUpdateHostEvent{{Kind: "drain"}, {Kind: "descriptor", Descriptor: stopped}}
	if history.pending == "stop" {
		if !errors.Is(err, ErrServiceControlRefused) {
			t.Fatal("host accepted ordinary interrupted drain")
		}
		status, err := journalUpdateObserve(host.ctx, c, "faulted")
		if err != nil || status.Reason != "service_stop_refused" || status.Healthy {
			t.Fatal("host failed to report the faulted stopped intent")
		}
		d.Revision++
		d.Faulted = true
		want = append(want, journalUpdateHostEvent{Kind: "drain", Error: errJournalInterrupted.Error(), Interrupted: true},
			journalUpdateHostEvent{Kind: "descriptor", Descriptor: d})
		if writes.Load() != startedWrites || !reflect.DeepEqual(host.events(t), want) {
			t.Fatal("Windows Remove did not publish stopped intent before its fault")
		}
		journalUpdateAssertOwnedChild(t, c, "worker", worker)
		if host.input.Close() != nil {
			t.Fatal("cannot cancel the refused Windows host")
		}
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		host.awaitExit(t, c, timer.C)
		if !reflect.DeepEqual(host.events(t), append(want, journalUpdateHostEvent{Kind: "return"})) {
			t.Fatal("refused Windows Remove ran an additional drain")
		}
		journalUpdateAssertDescriptor(t, c, d)
		journalUpdateAssertOwnedChild(t, c, "worker", worker)
		journalUpdateAssertSnapshot(t, c, before, "service/descriptor.json")
		return
	}
	if history.fence != "" || history.pending == "update" {
		journalUpdateAssertError(t, err, errMaintenanceFenceActive)
	} else {
		journalUpdateAssertError(t, err, nil)
	}
	if history.fence == "" {
		d.Revision++
	}
	if err == nil && purge {
		var retained ServiceDescriptor
		if readJSON(t.Context(), c.path("service", "descriptor.json"), &retained) != nil || !reflect.DeepEqual(retained, d) {
			t.Fatal("purge changed the prior service metadata")
		}
	} else {
		journalUpdateAssertDescriptor(t, c, d)
	}
	if int64(writes.Load()-startedWrites) != int64(d.Revision-stopped.Revision) {
		t.Fatal("Remove published an extra descriptor write")
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	host.awaitExit(t, c, timer.C)
	want = append(want, journalUpdateHostEvent{Kind: "drain"}, journalUpdateHostEvent{Kind: "drain"}, journalUpdateHostEvent{Kind: "return"})
	if !reflect.DeepEqual(host.events(t), want) {
		t.Fatal("hosted Remove did not stop before delivering and draining exit")
	}
	if err != nil {
		allowed := []string{"service/descriptor.json"}
		if history.fence != "" && history.pending == "" {
			allowed = append(allowed, repairLog, "manifest.json")
			if !strings.Contains(string(retainedRead(t, c, repairLog)), `"operation":"stop"`) {
				t.Fatal("ordinary fenced host drain did not write stop metadata")
			}
		}
		journalUpdateAssertSnapshot(t, c, before, allowed...)
	}
}
