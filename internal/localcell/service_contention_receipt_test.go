package localcell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var errServiceContentionOther = errors.New("synthetic independent failure")

// serviceContentionSites is the complete text of consecutive site receipts.
func serviceContentionSites(sites ...string) string {
	var text strings.Builder
	for _, site := range sites {
		text.WriteString("native service host site=" + site + "\n")
	}
	return text.String()
}

// One planned answer of a hook. The zero value succeeds.
type serviceContentionOutcome struct {
	label string
	run   func(*serviceContentionHost, context.Context, string) error
}

var (
	serviceContentionPass   = serviceContentionOutcome{}
	serviceContentionLocked = serviceContentionOutcome{"contended", (*serviceContentionHost).contend}
	serviceContentionFailed = serviceContentionOutcome{"failed", func(*serviceContentionHost, context.Context, string) error {
		return errServiceContentionOther
	}}
)

// serviceContentionHost answers the supervisor's hooks from a plan and records
// every call. A contended answer comes from the production owner of that
// operation while another holder has the real operation lock.
//
// A hosted fixture runs Run itself, which needs a control socket. The other
// calls what Run's worker calls, in its order: the startup retry loop, ticks
// and served commands. It has no shutdown, and so neither its hooks nor line.
type serviceContentionHost struct {
	hosted   bool
	latched  bool // A refused stop forbids the automatic shutdown stop.
	s        *supervisor
	cell     *Cell
	initial  ServiceDescriptor
	hooks    supervisorHooks
	ticks    chan time.Time
	commands chan serviceCommand
	ended    chan struct{}
	mu       sync.Mutex
	plan     map[string][]serviceContentionOutcome
	events   []string
}

// A sandbox may refuse every Unix socket; Run cannot start there. Any other
// failure is a failure. Windows uses a named pipe and never asks.
func requireServiceContentionSocket(t *testing.T, root string) {
	t.Helper()
	probe, err := net.Listen("unix", filepath.Join(root, "probe.sock"))
	if errors.Is(err, os.ErrPermission) {
		_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: this sandbox refuses local sockets\n", t.Name())
		t.Skip("NOT RUN: this sandbox refuses local sockets")
	}
	if err != nil || probe.Close() != nil {
		t.Fatal("cannot probe the contention fixture's socket")
	}
}

func newServiceContentionHost(t *testing.T, hosted bool, plan map[string][]serviceContentionOutcome) *serviceContentionHost {
	t.Helper()
	cell, manifest := unitCell(t) // Both home variables are pinned to TempDir.
	if runtime.GOOS != "windows" {
		// The control socket must fit below the root; t.TempDir adds the test
		// name. Keep to the short shared parent when TMPDIR itself is long.
		parent := os.TempDir()
		if len(filepath.Join(parent, "lc-quiet-0123456789", "service", "control.sock")) > 100 {
			parent = "/tmp"
		}
		root, err := os.MkdirTemp(parent, "lc-quiet-")
		if err != nil {
			t.Fatal("cannot create short private contention fixture")
		}
		t.Cleanup(func() { _ = os.RemoveAll(root) })
		if hosted {
			requireServiceContentionSocket(t, root)
		}
		cell, err = New(Config{Root: root, Timeout: 5 * time.Second})
		if err != nil || cell.layout() != nil || writeAtomic(cell.path("manifest.json"), manifest, nil) != nil {
			t.Fatal("cannot prepare short private contention fixture")
		}
	}
	cell.cfg.Timeout = 5 * time.Second
	h := &serviceContentionHost{hosted: hosted, cell: cell, initial: prepareSupervisorTest(t, cell), plan: plan, ticks: make(chan time.Time), commands: make(chan serviceCommand), ended: make(chan struct{})}
	h.hooks, _, _, _, _ = supervisorTestHooks()
	h.hooks.ticks, h.hooks.commands = h.ticks, h.commands
	h.hooks.reconcile, h.hooks.repair = h.hook("reconcile"), h.hook("repair")
	h.hooks.stop, h.hooks.start, h.hooks.health = h.hook("stop"), h.hook("start"), h.hook("health")
	return h
}

func (h *serviceContentionHost) hook(operation string) func(context.Context) error {
	return func(ctx context.Context) error {
		h.mu.Lock()
		var outcome serviceContentionOutcome
		if planned := h.plan[operation]; len(planned) != 0 {
			outcome, h.plan[operation] = planned[0], planned[1:]
		}
		h.mu.Unlock()
		event, err := operation, error(nil)
		if outcome.run != nil {
			event, err = operation+":"+outcome.label, outcome.run(h, ctx, operation)
			if err == nil {
				event = operation + ":unplanned_success"
			}
		}
		h.mu.Lock()
		h.events = append(h.events, event)
		h.mu.Unlock()
		return err
	}
}

func (h *serviceContentionHost) contend(ctx context.Context, operation string) error {
	lock, err := h.cell.own(context.Background(), false)
	if err != nil {
		return errors.New("synthetic holder could not take the operation lock")
	}
	defer func() { _ = lock.Close() }()
	return map[string]func(context.Context) error{
		"reconcile": h.cell.reconcileServiceBoot, "repair": h.cell.Repair, "stop": h.cell.stopServiceChildren,
		"start": h.cell.Start, "health": h.cell.ServiceHealth,
	}[operation](ctx)
}

func (h *serviceContentionHost) recorded() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.events)
}

// run returns the complete stderr of the driven supervisor. A real host is
// joined before the capture ends, also when drive fails the test.
func (h *serviceContentionHost) run(t *testing.T, drive func()) string {
	t.Helper()
	if !h.hosted {
		h.s = h.supervisor(t)
		h.s.pendingStartup = serviceStartupReconcile
		receipts, _ := serviceMaintenanceCaptureReceipt(t, func() error { drive(); return nil })
		return string(receipts)
	}
	bound := serviceControlBudget(h.cell.cfg.Timeout, 4)
	receipts, err := serviceMaintenanceCaptureReceipt(t, func() (result error) {
		ctx, cancel := context.WithCancel(t.Context())
		done := StartJoinedTestRunForTest(t, cancel, bound, func() error {
			defer close(h.ended)
			return h.cell.Run(ctx, SupervisorPolicy{hooks: &h.hooks, ShutdownTimeout: h.cell.cfg.Timeout})
		})
		defer func() {
			cancel()
			select {
			case result = <-done:
			case <-time.After(bound):
				result = errors.New("contention host did not stop")
			}
		}()
		drive()
		return nil
	})
	if err != nil {
		t.Fatal("contention host did not end cleanly")
	}
	return string(receipts)
}

func (h *serviceContentionHost) ask(t *testing.T, action string) serviceReply {
	t.Helper()
	if !h.hosted {
		work := h.s.serveCommand(t.Context(), serviceCommand{ctx: t.Context(), action: action})
		return serviceReply{status: work.status, err: work.err}
	}
	expired := time.After(serviceControlBudget(h.cell.cfg.Timeout, 4))
	command := serviceCommand{ctx: t.Context(), action: action, reply: make(chan serviceReply, 1)}
	select {
	case h.commands <- command:
	case <-h.ended:
		t.Fatal("contention host ended before a command")
	case <-expired:
		t.Fatal("contention host did not take a command")
	}
	select {
	case reply := <-command.reply:
		return reply
	case <-h.ended:
		t.Fatal("contention host ended before its answer")
	case <-expired:
		t.Fatal("contention host did not answer a command")
	}
	return serviceReply{}
}

// settled returns the first publication made after the startup work.
func (h *serviceContentionHost) settled(t *testing.T) ServiceStatus {
	t.Helper()
	if !h.hosted {
		if retryServiceContention(t.Context(), h.s.resumeServiceStartup) != nil {
			t.Fatal("contended startup ended the supervisor")
		}
		return h.tick(t)
	}
	for deadline := time.Now().Add(serviceControlBudget(h.cell.cfg.Timeout, 4)); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		reply := h.ask(t, "observe")
		if reply.err != nil {
			t.Fatal("contention host refused an observation")
		}
		if !reply.status.WorkInFlight {
			return reply.status
		}
	}
	t.Fatal("contention host did not settle")
	return ServiceStatus{}
}

// tick runs exactly one scheduled tick: a host is idle when it is sent.
func (h *serviceContentionHost) tick(t *testing.T) ServiceStatus {
	t.Helper()
	if !h.hosted {
		if h.s.tick(t.Context()) != nil {
			t.Fatal("a contended tick ended the supervisor")
		}
		return h.s.projectedStatus()
	}
	select {
	case h.ticks <- time.Now():
	case <-h.ended:
		t.Fatal("contention host ended before a tick")
	case <-time.After(serviceControlBudget(h.cell.cfg.Timeout, 4)):
		t.Fatal("contention host did not take a tick")
	}
	return h.settled(t)
}

func (h *serviceContentionHost) requireStatus(t *testing.T, status ServiceStatus, state, reason string, healthy bool) {
	t.Helper()
	if status.State != state || status.Reason != reason || status.Healthy != healthy || status.LastStepOutcome != "ok" {
		t.Fatal("contention changed the published state")
	}
}

func (h *serviceContentionHost) requireBusy(t *testing.T, status ServiceStatus) {
	t.Helper()
	h.requireStatus(t, status, "busy", "service_operation_in_progress", false)
}

func (h *serviceContentionHost) requireRecord(t *testing.T, attempts, failures int) {
	t.Helper()
	var record supervisorRecord
	if err := readJSON(t.Context(), h.cell.path("service", "supervisor.json"), &record); err != nil {
		t.Fatal("cannot read the contention attempt record")
	}
	if record.Attempts != attempts || len(record.Failures) != failures || record.NextStart.IsZero() != (failures == 0) {
		t.Fatal("contention changed the attempt or failure record")
	}
}

func (h *serviceContentionHost) requireDescriptor(t *testing.T, desired string, faulted bool) {
	t.Helper()
	d, err := h.cell.ServiceDescriptor()
	if err != nil || d.DesiredState != desired || d.Faulted != faulted {
		t.Fatal("contention changed the durable service intent")
	}
}

// shutdown is what a real host does and prints once more on a clean shutdown.
func (h *serviceContentionHost) shutdown() ([]string, string) {
	if h.hosted && !h.latched {
		return []string{"repair", "stop"}, "service_shutdown phase=idle operation=none journal_pending=false journal_read_ok=true\n"
	}
	return nil, ""
}

// reported compares the complete stderr with these site receipts, in order.
func (h *serviceContentionHost) reported(receipts string, sites ...string) bool {
	_, line := h.shutdown()
	return receipts == serviceContentionSites(sites...)+line
}

func (h *serviceContentionHost) requireEvents(t *testing.T, want ...string) {
	t.Helper()
	shutdown, _ := h.shutdown()
	if !reflect.DeepEqual(h.recorded(), append(want, shutdown...)) {
		t.Fatal("contention changed the hook order, or an operation did not contend")
	}
}

// supervisor builds a loaded supervisor for paths driven below Run.
func (h *serviceContentionHost) supervisor(t *testing.T) *supervisor {
	t.Helper()
	s := newSupervisor(h.cell, SupervisorPolicy{hooks: &h.hooks})
	if s.load(t.Context(), h.initial) != nil {
		t.Fatal("cannot load the contention supervisor")
	}
	return s
}

type serviceContentionRow struct {
	name string
	// The planned operation, its calls before the contention, and its site.
	operation string
	passes    int
	sites     []string
	drive     func(*testing.T, *serviceContentionHost)
	events    []string
}

// Each row holds one operation's lock once on a path that retries it. LOCK
// stands for that attempt.
func serviceContentionRows() []serviceContentionRow {
	running := func(t *testing.T, h *serviceContentionHost, status ServiceStatus) {
		h.requireStatus(t, status, "running", "", true)
		h.requireRecord(t, 1, 0)
		h.requireDescriptor(t, "running", false)
	}
	startup := func(t *testing.T, h *serviceContentionHost) { running(t, h, h.settled(t)) }
	return []serviceContentionRow{
		{"reconcile", "reconcile", 0, []string{"supervisor_reconcile"}, startup,
			[]string{"LOCK", "reconcile", "repair", "stop", "start", "health"}},
		{"repair", "repair", 0, []string{"supervisor_repair"}, startup,
			[]string{"reconcile", "LOCK", "repair", "stop", "start", "health"}},
		{"stop", "stop", 0, []string{"supervisor_stop"}, startup,
			[]string{"reconcile", "repair", "LOCK", "stop", "start", "health"}},
		{"start", "start", 0, []string{"supervisor_start"}, func(t *testing.T, h *serviceContentionHost) {
			h.requireBusy(t, h.settled(t))
			h.requireRecord(t, 0, 0)
			running(t, h, h.tick(t))
		}, []string{"reconcile", "repair", "stop", "LOCK", "start", "health"}},
		{"first_health", "health", 0, []string{"health_lock", "health_tree"}, func(t *testing.T, h *serviceContentionHost) {
			h.requireBusy(t, h.settled(t))
			h.requireRecord(t, 1, 0)
			running(t, h, h.tick(t))
		}, []string{"reconcile", "repair", "stop", "start", "LOCK", "health"}},
		{"steady_health", "health", 1, []string{"health_lock", "health_tree"}, func(t *testing.T, h *serviceContentionHost) {
			running(t, h, h.settled(t))
			h.requireBusy(t, h.tick(t))
			h.requireRecord(t, 1, 0)
			running(t, h, h.tick(t))
		}, []string{"reconcile", "repair", "stop", "start", "health", "LOCK", "health"}},
		{"scheduled_stop", "stop", 1, []string{"supervisor_stop"}, func(t *testing.T, h *serviceContentionHost) {
			running(t, h, h.settled(t))
			if h.cell.SetServiceDesiredState(t.Context(), "stopped") != nil {
				t.Fatal("cannot request the scheduled stop")
			}
			h.requireBusy(t, h.tick(t))
			h.requireStatus(t, h.tick(t), "stopped", "", false)
			h.requireRecord(t, 1, 0)
			h.requireDescriptor(t, "stopped", false)
		}, []string{"reconcile", "repair", "stop", "start", "health", "LOCK", "stop"}},
	}
}

// run drives the row and reports whether its stderr held exactly these sites.
func (r serviceContentionRow) run(t *testing.T, hosted bool, outcome serviceContentionOutcome, sites ...string) bool {
	t.Helper()
	planned := append(slices.Repeat([]serviceContentionOutcome{serviceContentionPass}, r.passes), outcome)
	h := newServiceContentionHost(t, hosted, map[string][]serviceContentionOutcome{r.operation: planned})
	receipts := h.run(t, func() { r.drive(t, h) })
	want := slices.Clone(r.events)
	want[slices.Index(want, "LOCK")] = r.operation + ":" + outcome.label
	h.requireEvents(t, want...)
	return h.reported(receipts, sites...)
}

// Every scheduled path runs twice: below Run, and through Run itself.
func serviceContentionModes(t *testing.T, name string, run func(t *testing.T, hosted bool)) {
	t.Run("worker/"+name, func(t *testing.T) { run(t, false) })
	t.Run("host/"+name, func(t *testing.T) { run(t, true) })
}

func TestServiceRetriedLockQuiet(t *testing.T) {
	for _, row := range serviceContentionRows() {
		serviceContentionModes(t, row.name, func(t *testing.T, hosted bool) {
			if !row.run(t, hosted, serviceContentionLocked) {
				t.Fatalf("a retried %s lock left a host failure receipt", row.name)
			}
		})
	}
	// A pending startup phase is retried by the next tick, not by the loop.
	t.Run("pending_startup_ticks", func(t *testing.T) {
		once := func() []serviceContentionOutcome { return []serviceContentionOutcome{serviceContentionLocked} }
		h := newServiceContentionHost(t, false, map[string][]serviceContentionOutcome{"reconcile": once(), "repair": once(), "stop": once()})
		s := h.supervisor(t)
		s.pendingStartup = serviceStartupReconcile
		receipts, err := serviceMaintenanceCaptureReceipt(t, func() error {
			for _, phase := range []serviceStartupPhase{serviceStartupReconcile, serviceStartupRepair, serviceStartupStop} {
				if err := s.tick(t.Context()); err != nil || s.pendingStartup != phase || s.projectedStatus().State != "busy" {
					return errors.New("contended startup phase was not kept for the next tick")
				}
			}
			return s.tick(t.Context())
		})
		if err != nil || s.pendingStartup != serviceStartupNone || !s.status.Healthy {
			t.Fatal("scheduled startup retries did not reach a healthy tree")
		}
		h.requireEvents(t, "reconcile:contended", "reconcile", "repair:contended", "repair", "stop:contended", "stop", "start", "health")
		h.requireRecord(t, 1, 0)
		if len(receipts) != 0 {
			t.Fatal("a startup lock retried by a tick left a host failure receipt")
		}
	})
	t.Run("exit_drain", func(t *testing.T) {
		h := newServiceContentionHost(t, false, map[string][]serviceContentionOutcome{"stop": {serviceContentionLocked, serviceContentionLocked}})
		exited, s, receipts := h.drain(t)
		if !exited || !s.exitDrained || s.exitDrainResult != nil {
			t.Fatal("a contended drain was not retried to completion")
		}
		h.requireEvents(t, "stop:contended", "stop:contended", "stop")
		h.requireDescriptor(t, "running", false)
		if receipts != "service_shutdown phase=control operation=none journal_pending=false journal_read_ok=true\n" {
			t.Fatal("a retried drain lock left a host failure receipt")
		}
	})
	// The host was asked to stop while it waited to retry. That is a clean end;
	// the shutdown repair and stop that follow own their receipts.
	t.Run("cancelled_wait", func(t *testing.T) {
		h := newServiceContentionHost(t, false, nil)
		s := h.supervisor(t)
		s.pendingStartup = serviceStartupReconcile
		parent, cancel := context.WithCancel(t.Context())
		defer cancel()
		ctx := &serviceMaintenanceIdleContext{Context: parent, cancel: cancel}
		h.plan = map[string][]serviceContentionOutcome{"reconcile": {{"contended", func(h *serviceContentionHost, opCtx context.Context, operation string) error {
			err := h.contend(opCtx, operation)
			ctx.ready.Store(true) // The retry wait is the next reader of Done.
			return err
		}}}}
		receipts, err := serviceMaintenanceCaptureReceipt(t, func() error { return retryServiceContention(ctx, s.resumeServiceStartup) })
		if err != context.Canceled || s.pendingStartup != serviceStartupReconcile {
			t.Fatal("cancellation during the retry wait changed its result")
		}
		h.requireEvents(t, "reconcile:contended")
		if len(receipts) != 0 {
			t.Fatal("cancellation during the retry wait left a host failure receipt")
		}
	})
	// Silence must not consume the receipt or change the error: a boundary that
	// does end on this error still reports its precise site, exactly once.
	for _, operation := range []string{"reconcile", "repair", "stop", "start", "health"} {
		for _, shape := range []struct {
			name string
			wrap func(error) error
		}{
			{"direct", func(err error) error { return err }},
			{"wrapped", func(err error) error { return fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", err)) }},
			{"joined_alone", func(err error) error { return fmt.Errorf("outer: %w", errors.Join(nil, err)) }},
			{"joined_twice", func(err error) error { return errors.Join(err, err) }},
		} {
			t.Run("unreported/"+operation+"/"+shape.name, func(t *testing.T) {
				h := newServiceContentionHost(t, false, nil)
				s := h.supervisor(t)
				var cause error
				receipts, err := serviceMaintenanceCaptureReceipt(t, func() error {
					return s.call(t.Context(), operation, func(ctx context.Context) error {
						cause = shape.wrap(h.contend(ctx, operation))
						return cause
					})
				})
				site := "supervisor_" + operation
				if operation == "health" {
					site = "health_lock"
				}
				var located *serviceFailure
				if !errors.Is(err, ErrLocked) || !errors.Is(err, cause) || err.Error() != cause.Error() || !errors.As(err, &located) || located.site != site {
					t.Fatal("quiet contention lost its typed cause or precise site")
				}
				if len(receipts) != 0 {
					t.Fatal("wrapped contention left a host failure receipt")
				}
				var outer bytes.Buffer
				WriteServiceHostFailure(&outer, err, "supervisor_command")
				WriteServiceHostFailure(&outer, err, "supervisor_command")
				if outer.String() != serviceContentionSites(site) {
					t.Fatal("quiet contention consumed the receipt of a later boundary")
				}
			})
		}
	}
}

// drain runs the accepted exit drain below its transport, the way of a command
// whose host is still running.
func (h *serviceContentionHost) drain(t *testing.T) (bool, *supervisor, string) {
	t.Helper()
	s := h.supervisor(t)
	s.running = true
	delivered := make(chan struct{})
	close(delivered)
	var exited bool
	receipts, _ := serviceMaintenanceCaptureReceipt(t, func() error {
		exited = s.finishHostExitCommand(t.Context(), serviceCommand{ctx: t.Context(), delivered: delivered})
		return nil
	})
	return exited, s, string(receipts)
}

// Joined errors match ErrLocked, so the host still retries them. Their receipts
// are the ones the same errors produced before contention became quiet.
func serviceContentionJoined(lockFirst bool) serviceContentionOutcome {
	return serviceContentionOutcome{"joined", func(h *serviceContentionHost, ctx context.Context, operation string) error {
		lock, other := h.contend(ctx, operation), errServiceContentionOther
		if !errors.Is(lock, ErrLocked) {
			return nil
		}
		if operation == "health" {
			other = serviceFailureAt(other, "health_tree")
		}
		if lockFirst {
			return errors.Join(lock, other)
		}
		return errors.Join(other, lock)
	}}
}

func TestServiceRetriedLockOtherFailure(t *testing.T) {
	for _, order := range []struct {
		name      string
		lockFirst bool
	}{{"joined_lock_first", true}, {"joined_failure_first", false}} {
		for _, row := range serviceContentionRows() {
			serviceContentionModes(t, order.name+"/"+row.name, func(t *testing.T, hosted bool) {
				sites := slices.Clone(row.sites)
				if !order.lockFirst {
					slices.Reverse(sites)
				}
				if !row.run(t, hosted, serviceContentionJoined(order.lockFirst), sites...) {
					t.Fatalf("%s: contention changed the receipts of a joined independent failure", order.name)
				}
			})
		}
	}
	for _, windowsPolicy := range []bool{false, true} {
		name := "late_stop_refusal"
		if windowsPolicy {
			name = "late_stop_refusal_windows_policy"
		}
		// A stop first contends and then really fails. Only the second one, and
		// each health failure that led to a stop, has a receipt.
		serviceContentionModes(t, name, func(t *testing.T, hosted bool) {
			h := newServiceContentionHost(t, hosted, map[string][]serviceContentionOutcome{
				"health": {serviceContentionPass, serviceContentionFailed, serviceContentionFailed},
				"stop":   {serviceContentionPass, serviceContentionLocked, serviceContentionFailed},
			})
			h.hooks.windowsShutdownPolicy, h.latched = windowsPolicy, windowsPolicy || runtime.GOOS == "windows"
			receipts := h.run(t, func() {
				h.requireStatus(t, h.settled(t), "running", "", true)
				h.requireBusy(t, h.tick(t))
				h.requireDescriptor(t, "running", false)
				h.requireStatus(t, h.tick(t), "faulted", "service_stop_refused", false)
				h.requireRecord(t, 1, 0)
				h.requireDescriptor(t, "running", true)
			})
			h.requireEvents(t, "reconcile", "repair", "stop", "start", "health", "health:failed", "stop:contended", "health:failed", "stop:failed")
			if !h.reported(receipts, "supervisor_health", "supervisor_health", "supervisor_stop") {
				t.Fatal("a real stop refusal after contention lost or gained a receipt")
			}
		})
	}
	serviceContentionModes(t, "late_start_failure", func(t *testing.T, hosted bool) {
		h := newServiceContentionHost(t, hosted, map[string][]serviceContentionOutcome{"start": {serviceContentionLocked, serviceContentionFailed}})
		receipts := h.run(t, func() {
			h.requireBusy(t, h.settled(t))
			h.requireRecord(t, 0, 0)
			h.requireStatus(t, h.tick(t), "backoff", "service_child_unhealthy", false)
			h.requireRecord(t, 1, 1)
		})
		h.requireEvents(t, "reconcile", "repair", "stop", "start:contended", "start:failed", "stop")
		if !h.reported(receipts, "supervisor_start") {
			t.Fatal("a real start failure after contention lost or gained a receipt")
		}
	})
	t.Run("late_drain_refusal", func(t *testing.T) {
		h := newServiceContentionHost(t, false, map[string][]serviceContentionOutcome{"stop": {serviceContentionLocked, serviceContentionFailed}})
		exited, s, receipts := h.drain(t)
		if exited || s.exitDrained || s.status.HostExit != "refused" {
			t.Fatal("a refused drain was accepted after contention")
		}
		h.requireEvents(t, "stop:contended", "stop:failed")
		h.requireDescriptor(t, "running", true)
		if !h.reported(receipts, "supervisor_stop") {
			t.Fatal("a real drain refusal after contention lost or gained a receipt")
		}
	})
	// The boundary itself, for shapes no hook above returns.
	abandoned := func() error {
		return &serviceControlClientCancellation{cause: serviceFailureAt(context.Canceled, "control_cancelled")}
	}
	lock := func() error { return serviceFailureAt(ErrLocked, "health_lock") }
	other := func() error { return serviceFailureAt(errServiceContentionOther, "health_tree") }
	for _, operation := range []string{"reconcile", "repair", "stop", "start", "health"} {
		own := "supervisor_" + operation
		for _, shape := range []struct {
			name  string
			err   error
			sites []string
		}{
			{"failure_alone", errServiceContentionOther, []string{own}},
			{"nested_lock_first", fmt.Errorf("outer: %w", errors.Join(ErrLocked, fmt.Errorf("inner: %w", errServiceContentionOther))), []string{own}},
			{"nested_failure_first", fmt.Errorf("outer: %w", errors.Join(fmt.Errorf("inner: %w", errServiceContentionOther), ErrLocked)), []string{own}},
			{"two_wrapped_causes", fmt.Errorf("%w beside %w", ErrLocked, errServiceContentionOther), []string{own}},
			{"abandoned_with_failure", errors.Join(abandoned(), other()), []string{"health_tree"}},
			{"failure_with_abandoned", errors.Join(other(), abandoned()), []string{"health_tree"}},
			{"abandoned_with_both", errors.Join(abandoned(), lock(), other()), []string{"health_lock", "health_tree"}},
			{"abandoned_alone", abandoned(), nil},
		} {
			t.Run("boundary/"+operation+"/"+shape.name, func(t *testing.T) {
				s := newServiceContentionHost(t, false, nil).supervisor(t)
				receipts, err := serviceMaintenanceCaptureReceipt(t, func() error {
					return s.call(t.Context(), operation, func(context.Context) error { return shape.err })
				})
				if !errors.Is(err, shape.err) || err.Error() != shape.err.Error() {
					t.Fatal("the operation boundary changed an independent error")
				}
				if string(receipts) != serviceContentionSites(shape.sites...) {
					t.Fatal("the operation boundary lost or gained an independent receipt")
				}
			})
		}
		// Cancellation inside a contended attempt replaces the lock error and
		// keeps its own receipt; nothing retries it.
		t.Run("boundary/"+operation+"/cancelled_attempt", func(t *testing.T) {
			h := newServiceContentionHost(t, false, nil)
			s := h.supervisor(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var contended error
			receipts, err := serviceMaintenanceCaptureReceipt(t, func() error {
				return s.call(ctx, operation, func(opCtx context.Context) error {
					contended = h.contend(opCtx, operation)
					cancel()
					return contended
				})
			})
			site := own
			if operation == "health" {
				site = "health_lock"
			}
			if !errors.Is(contended, ErrLocked) || !errors.Is(err, context.Canceled) || errors.Is(err, ErrLocked) {
				t.Fatal("cancellation of a contended attempt changed its result")
			}
			if string(receipts) != serviceContentionSites(site) {
				t.Fatal("cancellation of a contended attempt lost or gained a receipt")
			}
		})
	}
}

func TestServiceRetriedLockTerminal(t *testing.T) {
	refusedStop := func(t *testing.T, h *serviceContentionHost) {
		h.requireStatus(t, h.settled(t), "running", "", true)
		reply := h.ask(t, "stop")
		var located *serviceFailure
		if !errors.Is(reply.err, ErrLocked) || reply.err.Error() != ErrLocked.Error() || !errors.As(reply.err, &located) || located.site != "supervisor_stop" {
			t.Fatal("a contended direct stop lost its typed error")
		}
		h.requireDescriptor(t, "stopped", false)
	}
	startup := []string{"reconcile", "repair", "stop", "start", "health"}
	serviceContentionModes(t, "direct_stop", func(t *testing.T, hosted bool) {
		h := newServiceContentionHost(t, hosted, map[string][]serviceContentionOutcome{"stop": {serviceContentionPass, serviceContentionLocked}})
		receipts := h.run(t, func() {
			refusedStop(t, h)
			h.requireStatus(t, h.tick(t), "stopped", "", false)
			h.requireRecord(t, 1, 0)
		})
		h.requireEvents(t, append(startup, "stop:contended", "stop")...)
		if !h.reported(receipts, "supervisor_stop") {
			t.Fatal("a contended direct stop did not leave exactly one terminal receipt")
		}
	})
	// The command's failure is reported; the ticks that finish its stop are not.
	serviceContentionModes(t, "direct_stop_follow_up", func(t *testing.T, hosted bool) {
		h := newServiceContentionHost(t, hosted, map[string][]serviceContentionOutcome{"stop": {serviceContentionPass, serviceContentionLocked, serviceContentionLocked}})
		receipts := h.run(t, func() {
			refusedStop(t, h)
			h.requireBusy(t, h.tick(t))
			h.requireStatus(t, h.tick(t), "stopped", "", false)
		})
		h.requireEvents(t, append(startup, "stop:contended", "stop:contended", "stop")...)
		if !h.reported(receipts, "supervisor_stop") {
			t.Fatal("the follow-up of a contended direct stop changed its one receipt")
		}
	})
	t.Run("host/direct_stop_response", func(t *testing.T) {
		h := newServiceContentionHost(t, true, map[string][]serviceContentionOutcome{"stop": {serviceContentionPass, serviceContentionLocked}})
		receipts := h.run(t, func() {
			h.requireStatus(t, h.settled(t), "running", "", true)
			if _, err := h.cell.Control(t.Context(), "stop"); err == nil || err.Error() != "localcell: service_control_action_failed" {
				t.Fatal("a contended direct stop changed its control response")
			}
			h.requireDescriptor(t, "stopped", false)
			h.requireStatus(t, h.tick(t), "stopped", "", false)
		})
		h.requireEvents(t, append(startup, "stop:contended", "stop")...)
		if !h.reported(receipts, "supervisor_stop") {
			t.Fatal("a contended stop request did not leave exactly one terminal receipt")
		}
	})
	// The health command has no verdict and says so once, at its own boundary.
	serviceContentionModes(t, "health_deferred", func(t *testing.T, hosted bool) {
		h := newServiceContentionHost(t, hosted, map[string][]serviceContentionOutcome{"health": {serviceContentionPass, serviceContentionLocked}})
		receipts := h.run(t, func() {
			h.requireStatus(t, h.settled(t), "running", "", true)
			reply := h.ask(t, "health")
			if !errors.Is(reply.err, errServiceControlDeferred) || errors.Is(reply.err, ErrLocked) {
				t.Fatal("a contended health command was not deferred")
			}
			h.requireBusy(t, reply.status)
			h.requireStatus(t, h.tick(t), "running", "", true)
		})
		h.requireEvents(t, append(startup, "health:contended", "health")...)
		if !h.reported(receipts, "supervisor_command") {
			t.Fatal("a deferred health command changed its one terminal receipt")
		}
	})
	// No hook runs here: the command itself cannot take the lock.
	serviceContentionModes(t, "start_admission", func(t *testing.T, hosted bool) {
		h := newServiceContentionHost(t, hosted, nil)
		receipts := h.run(t, func() {
			h.requireStatus(t, h.settled(t), "running", "", true)
			holder, err := h.cell.own(t.Context(), false)
			if err != nil {
				t.Fatal("cannot hold the operation lock")
			}
			t.Cleanup(func() { _ = holder.Close() })
			reply := h.ask(t, "start")
			if holder.Close() != nil || !errors.Is(reply.err, ErrLocked) {
				t.Fatal("a contended start command lost its typed error")
			}
		})
		h.requireEvents(t, startup...)
		if !h.reported(receipts, "supervisor_command") {
			t.Fatal("a contended start command did not leave exactly one terminal receipt")
		}
	})
	// The drain bound ends while the lock is still held. No retry follows and
	// no later boundary reports the refusal, so the last attempt does.
	t.Run("exit_drain_bound", func(t *testing.T) {
		var bound *serviceMaintenanceIdleContext
		h := newServiceContentionHost(t, false, map[string][]serviceContentionOutcome{"stop": {serviceContentionLocked, {"contended", func(h *serviceContentionHost, ctx context.Context, operation string) error {
			err := h.contend(ctx, operation)
			bound.ready.Store(true) // The retry wait is the next reader of Done.
			return err
		}}}})
		h.hooks.shutdownContext = func(ctx context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(ctx)
			bound = &serviceMaintenanceIdleContext{Context: ctx, cancel: cancel}
			return bound, cancel
		}
		exited, s, receipts := h.drain(t)
		if exited || s.exitDrained || !s.running || s.status.HostExit != "refused" {
			t.Fatal("an exhausted contended drain was accepted")
		}
		h.requireEvents(t, "stop:contended", "stop:contended")
		h.requireDescriptor(t, "running", true)
		if !h.reported(receipts, "supervisor_stop") {
			t.Fatal("an exhausted contended drain did not leave exactly one terminal receipt")
		}
	})
}
