package localcell

import (
	"context"
	"errors"
	"reflect"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

const (
	hostEndDescriptor = "service/descriptor.json"
	hostEndRecord     = "service/supervisor.json"
)

var errTestHostEndFailure = errors.New("synthetic supervisor failure")

type serviceHostEndRow struct {
	name                 string
	starting, startFails bool
	timeout, stopRefuses bool
	stopWaits            bool
	windowsPolicy        bool
	cutHooks             []string
	startAnswer          error
}

var serviceHostEndRows = []serviceHostEndRow{
	{name: "before_health"},
	{name: "inside_health", timeout: true, cutHooks: []string{"health"}},
	{name: "between_health_and_stop", cutHooks: []string{"health"}},
	{name: "inside_stop", stopRefuses: true, cutHooks: []string{"health", "stop"}},
	{name: "inside_stop_lease", stopRefuses: true, stopWaits: true, cutHooks: []string{"health", "stop"}},
	{name: "inside_start", starting: true, startFails: true, cutHooks: []string{"start"}},
	{name: "between_start_and_health", starting: true, cutHooks: []string{"start"}},
	{name: "inside_first_health", starting: true, timeout: true, cutHooks: []string{"start", "health"}},
	{name: "inside_stop_after_failed_start", starting: true, startFails: true, stopRefuses: true, cutHooks: []string{"start", "stop"}},
}

// After the start hook, cancel at the admission check for the health hook.
type serviceHostEndContext struct {
	context.Context
	cancel context.CancelFunc
	checks atomic.Int32
}

func (c *serviceHostEndContext) Err() error {
	if checks := c.checks.Load(); checks > 0 && c.checks.CompareAndSwap(checks, checks-1) && checks == 1 {
		c.cancel()
	}
	return c.Context.Err()
}

// End the host when step interprets an already completed refusal.
type serviceHostEndCheckError struct {
	onMatch func()
	target  error
}

func (e serviceHostEndCheckError) Error() string { return errTestHostEndFailure.Error() }

func (e serviceHostEndCheckError) Is(target error) bool {
	if target == e.target {
		e.onMatch()
	}
	return false
}

// The receipt defer looks for a failure site after call has sampled the host.
type serviceHostEndReceiptError struct {
	error
	cancel context.CancelFunc
}

func (e serviceHostEndReceiptError) Unwrap() error { return e.error }

func (e serviceHostEndReceiptError) As(target any) bool {
	if _, ok := target.(**serviceFailure); ok {
		e.cancel()
	}
	return false
}

type serviceHostEndShutdownKey struct{}

type serviceHostEndFixture struct {
	cell   *Cell
	d      ServiceDescriptor
	hooks  supervisorHooks
	host   *serviceHostEndContext
	now    time.Time
	seed   supervisorRecord
	active atomic.Bool
	calls  []string
}

func newServiceHostEndFixture(t *testing.T, cell *Cell, row serviceHostEndRow, prior int, cutHook bool) *serviceHostEndFixture {
	t.Helper()
	d := prepareSupervisorTest(t, cell)
	hooks, now, _, _, _ := supervisorTestHooks()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	f := &serviceHostEndFixture{
		cell: cell, d: d, hooks: hooks, now: *now,
		host: &serviceHostEndContext{Context: ctx, cancel: cancel},
		seed: supervisorRecord{Version: 1, RepairRevision: d.RepairRevision, Attempts: 3},
	}
	for i := prior; i > 0; i-- {
		f.seed.Failures = append(f.seed.Failures, now.Add(-time.Duration(i)*time.Millisecond))
	}
	if writeAtomic(cell.path("service", "supervisor.json"), f.seed, nil) != nil {
		t.Fatal("could not seed the supervisor record")
	}
	f.active.Store(!cutHook)
	f.hooks.windowsShutdownPolicy = row.windowsPolicy
	f.hooks.now = func() time.Time {
		if row.name == "before_health" && cutHook && f.active.Load() ||
			row.name == "between_stop_and_failure" && slices.Contains(f.calls, "stop") {
			cancel()
		}
		return f.now
	}
	f.hooks.shutdownContext = func(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.WithValue(ctx, serviceHostEndShutdownKey{}, true), timeout)
	}
	f.hooks.start = f.hook("start", row, cutHook)
	f.hooks.health = f.hook("health", row, cutHook)
	f.hooks.stop = f.hook("stop", row, cutHook)
	f.hooks.repair = f.hook("repair", row, cutHook)
	return f
}

func (f *serviceHostEndFixture) hook(operation string, row serviceHostEndRow, cutHook bool) func(context.Context) error {
	return func(ctx context.Context) error {
		if ctx.Value(serviceHostEndShutdownKey{}) != nil {
			f.calls = append(f.calls, "shutdown_"+operation)
			if operation == "stop" && row.name == "shutdown_refused" {
				return errTestHostEndFailure
			}
			return ctx.Err()
		}
		if operation == "start" && row.starting {
			f.active.Store(true)
		}
		if !f.active.Load() {
			return nil
		}
		f.calls = append(f.calls, operation)
		switch operation {
		case "start":
			if row.startAnswer != nil {
				return serviceHostEndReceiptError{error: row.startAnswer, cancel: f.host.cancel}
			}
			if cutHook {
				switch row.name {
				case "inside_start":
					f.host.cancel()
					return ctx.Err()
				case "between_start_and_health":
					f.host.checks.Store(4) // Three belong to the end of the start call.
				}
			}
			if row.startFails {
				return errTestHostEndFailure
			}
		case "health":
			if row.timeout {
				if cutHook {
					f.host.cancel()
				}
				<-ctx.Done()
				return ctx.Err()
			}
			if cutHook && row.name == "between_health_and_stop" {
				return serviceHostEndCheckError{onMatch: f.host.cancel, target: errMaintenanceFenceActive}
			}
			return errTestHostEndFailure
		case "stop":
			if row.name == "after_stop_refused" {
				return serviceHostEndCheckError{onMatch: f.host.cancel, target: ErrLocked}
			}
			if row.name == "end_after_stop_answered" {
				f.host.checks.Store(2)
			}
			if row.stopRefuses {
				if cutHook {
					f.host.cancel()
					if row.stopWaits {
						return &leaseWaitCut{cause: ctx.Err()}
					}
					return ctx.Err()
				}
				return errTestHostEndFailure
			}
		}
		return nil
	}
}

func TestServiceSupervisorHostEnd(t *testing.T) {
	for _, row := range serviceHostEndRows {
		t.Run(row.name, func(t *testing.T) {
			serviceHostEndRun(t, row)
		})
		if row.stopRefuses && !row.stopWaits {
			t.Run("windows_latch/"+row.name, func(t *testing.T) {
				row.windowsPolicy = true
				serviceHostEndRun(t, row)
			})
		}
	}
	t.Run("start_completed", func(t *testing.T) {
		c, _ := unitCell(t)
		row := serviceHostEndRow{name: "between_start_and_health", starting: true}
		f := newServiceHostEndFixture(t, c, row, 1, true)
		s := f.supervisor()
		if err := s.tick(f.host); err == nil || err != f.host.Err() || s.operation != "none" || !slices.Equal(f.calls, []string{"start"}) {
			t.Fatal("the host did not end between the completed start and the health check")
		}
	})
	for _, name := range []string{"idle", "shutdown_refused"} {
		t.Run(name, func(t *testing.T) { serviceHostEndRun(t, serviceHostEndRow{name: name}) })
	}
	t.Run("between_stop_and_failure", func(t *testing.T) {
		row := serviceHostEndRow{name: "between_stop_and_failure"}
		t.Run("backoff", func(t *testing.T) { serviceHostEndLive(t, row, 1) })
		t.Run("fifth_opens_circuit", func(t *testing.T) { serviceHostEndLive(t, row, 4) })
	})
}

func serviceHostEndRun(t *testing.T, row serviceHostEndRow) {
	t.Helper()
	c := serviceCancellationReceiptCell(t)
	f := newServiceHostEndFixture(t, c, row, 1, true)
	w := serviceWorkerHost{cell: c, ticks: make(chan time.Time)}
	f.hooks.ticks = w.ticks
	done := StartJoinedTestRunForTest(t, f.host.cancel, c.cfg.Timeout, func() error {
		return c.Run(f.host, SupervisorPolicy{hooks: &f.hooks, ShutdownTimeout: c.cfg.Timeout})
	})
	if !row.starting {
		w.ready(t)
		if row.name == "idle" || row.name == "shutdown_refused" {
			f.host.cancel()
		} else {
			f.active.Store(true)
			w.within(t, nil, w.ticks, "host did not admit the interrupted tick")
		}
	}
	var result error
	select {
	case result = <-done:
	case <-time.After(c.cfg.Timeout):
		t.Fatal("host did not return from the interrupted tick")
	}
	f.seed.Attempts++
	wantCalls := slices.Clone(row.cutHooks)
	// A stop that still waited for its turn is known not to have begun.
	if (row.windowsPolicy || runtime.GOOS == "windows") && row.stopRefuses && !row.stopWaits {
		f.d.Faulted, f.d.Revision = true, f.d.Revision+1
		if !errors.Is(result, context.Canceled) {
			t.Error("Windows lost the cut result of an unknown stop")
		}
	} else {
		wantCalls = append(wantCalls, "shutdown_repair", "shutdown_stop")
		if row.name == "shutdown_refused" {
			var cause *serviceFailure
			if !errors.Is(result, errTestHostEndFailure) || !errors.As(result, &cause) || cause.site != "shutdown_stop" {
				t.Fatal("Run did not report the shutdown stop refusal")
			}
		} else if result != nil {
			t.Fatal("host cut did not return the idle shutdown result")
		}
	}
	f.check(t, wantCalls)
}

func (f *serviceHostEndFixture) supervisor() *supervisor {
	s := newSupervisor(f.cell, SupervisorPolicy{hooks: &f.hooks})
	s.record = f.seed
	s.record.Failures = slices.Clone(f.seed.Failures)
	return s
}

func (f *serviceHostEndFixture) check(t *testing.T, wantCalls []string) {
	t.Helper()
	if !slices.Equal(f.calls, wantCalls) {
		t.Errorf("got hooks %v, want %v", f.calls, wantCalls)
	}
	serviceMaintenanceParityFile(t, f.cell, hostEndRecord, serviceMaintenanceParityJSON(t, f.seed))
	serviceMaintenanceParityFile(t, f.cell, hostEndDescriptor, serviceMaintenanceParityJSON(t, f.d))
}

func TestServiceSupervisorHostEndLive(t *testing.T) {
	for _, row := range append(slices.Clone(serviceHostEndRows),
		serviceHostEndRow{name: "after_stop_refused", stopRefuses: true},
		serviceHostEndRow{name: "end_after_stop_answered", stopRefuses: true},
		serviceHostEndRow{name: "after_start_busy", starting: true, startAnswer: ErrLocked},
	) {
		t.Run(row.name, func(t *testing.T) { serviceHostEndLive(t, row, 1) })
	}
	t.Run("fifth_failure_opens_circuit", func(t *testing.T) { serviceHostEndLive(t, serviceHostEndRows[0], 4) })
}

func serviceHostEndLive(t *testing.T, row serviceHostEndRow, prior int) {
	t.Helper()
	c, _ := unitCell(t)
	c.cfg.Timeout = 20 * time.Millisecond
	f := newServiceHostEndFixture(t, c, row, prior, false)
	s := f.supervisor()
	s.running = !row.starting
	cutAtClock := row.name == "between_stop_and_failure"
	cutOnRefusal := row.name == "after_stop_refused" || row.name == "end_after_stop_answered"
	if cutOnRefusal {
		s.hooks.windowsShutdownPolicy = false // Exercise the ordinary refusal writer.
	}
	if s.tick(f.host) != nil {
		t.Error("live hook failure did not settle")
	}
	if (cutAtClock || cutOnRefusal || row.startAnswer != nil) && f.host.Err() == nil {
		t.Fatal("fixture did not end the host after the completed hook")
	}
	if cutOnRefusal && s.operation != "none" {
		t.Error("the shutdown would name an answered stop as the interrupted operation")
	}
	var wantCalls []string
	if row.starting {
		wantCalls = append(wantCalls, "start")
	}
	wantState, wantReason := "backoff", "service_child_unhealthy"
	switch row.startAnswer {
	case ErrLocked:
		wantState, wantReason = "busy", "service_operation_in_progress"
	default:
		if row.starting {
			f.seed.Attempts++
		}
		if !row.startFails {
			wantCalls = append(wantCalls, "health")
		}
		wantCalls = append(wantCalls, "stop")
		if row.stopRefuses {
			wantState, wantReason = "faulted", "service_stop_refused"
		} else {
			f.seed.Failures = append(f.seed.Failures, f.now)
			f.seed.NextStart = f.now.Add(time.Millisecond << prior)
			if prior == 4 {
				wantState, wantReason = "faulted", "service_circuit_open"
			}
		}
	}
	if wantState == "faulted" {
		f.d.Faulted, f.d.Revision = true, f.d.Revision+1
	}
	f.check(t, wantCalls)
	if status := s.projectedStatus(); status.State != wantState || status.Reason != wantReason || status.Healthy {
		t.Fatal("completed live failure did not publish its original classification")
	}
	if cutAtClock && prior == 4 {
		fresh := newSupervisor(c, SupervisorPolicy{hooks: &f.hooks})
		f.calls = nil
		d, err := c.ServiceDescriptor()
		if err != nil || fresh.load(t.Context(), d) != nil || fresh.tick(t.Context()) != nil ||
			fresh.status.Reason != "service_circuit_open" || len(f.calls) != 0 {
			t.Fatal("fresh supervisor did not honor the completed fifth failure")
		}
	}
}

func TestServiceSupervisorHostEndOtherFences(t *testing.T) {
	t.Run("caller_after_contended_stop", func(t *testing.T) {
		c, _ := unitCell(t)
		d := prepareSupervisorTest(t, c)
		h, _, _, _, _ := supervisorTestHooks()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		caller := &serviceHostEndContext{Context: ctx, cancel: cancel}
		h.start = func(context.Context) error { return errTestHostEndFailure }
		h.stop = func(context.Context) error { caller.checks.Store(2); return ErrLocked }
		s := newSupervisor(c, SupervisorPolicy{hooks: &h})
		if s.load(t.Context(), d) != nil {
			t.Fatal("could not load the supervisor")
		}
		_, err := s.command(caller, "health")
		var abandoned *serviceControlClientCancellation
		if !errors.As(err, &abandoned) || s.running {
			t.Error("a caller that left after a contended stop did not end the command")
		}
	})
	for _, name := range []string{"caller", "busy", "maintenance"} {
		t.Run(name, func(t *testing.T) {
			c, _ := unitCell(t)
			d := prepareSupervisorTest(t, c)
			h, _, _, stops, _ := supervisorTestHooks()
			s := newSupervisor(c, SupervisorPolicy{hooks: &h})
			if s.load(t.Context(), d) != nil || s.tick(t.Context()) != nil || !s.status.Healthy {
				t.Fatal("could not establish the previous healthy snapshot")
			}
			before := s.projectedStatus()
			descriptor, record := retainedRead(t, c, hostEndDescriptor), retainedRead(t, c, hostEndRecord)
			switch name {
			case "caller":
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				s.hooks.health = func(ctx context.Context) error { cancel(); return ctx.Err() }
				after, err := s.command(ctx, "health")
				var abandoned *serviceControlClientCancellation
				if !errors.As(err, &abandoned) || !errors.Is(err, context.Canceled) || !reflect.DeepEqual(before, after) {
					t.Error("caller cut changed the previous completed status")
				}
			case "busy", "maintenance":
				want := "busy"
				s.hooks.health = func(context.Context) error { return ErrLocked }
				if name == "maintenance" {
					want = "maintenance"
					serviceMaintenanceHostPlant(t, c, "Valid")
					s.hooks.health = func(context.Context) error { return errTestHostEndFailure }
				}
				if s.tick(t.Context()) != nil || s.projectedStatus().State != want {
					t.Error("live fence did not retain its original status")
				}
			}
			if *stops != 0 {
				t.Error("a caller cut or live fence stopped the tree")
			}
			serviceMaintenanceParityFile(t, c, hostEndDescriptor, descriptor)
			serviceMaintenanceParityFile(t, c, hostEndRecord, record)
		})
	}
}

// The end of the host refuses nothing. A caller that left first, a bound that ran
// out first, and an answer that the stop gave while the host lived keep the
// recorded refusal.
func TestServiceSupervisorHostEndExitDrain(t *testing.T) {
	inside := func(answer error) func(*serviceHostEndDrain) error {
		return func(f *serviceHostEndDrain) error {
			f.end()
			if answer == nil {
				return f.Err()
			}
			return answer
		}
	}
	// After a completed stop call asks three times, and then the drain. After a
	// refused one it asks once for the answer and once for the caller.
	afterStop := func(checks int32, answer error) func(*serviceHostEndDrain) error {
		return func(f *serviceHostEndDrain) error { f.checks.Store(checks); return answer }
	}
	bothInside := func(f *serviceHostEndDrain) error { f.end(); f.other(); return f.Err() }
	bothAfterStop := func(f *serviceHostEndDrain) error {
		f.cancel = func() { f.end(); f.other() }
		f.checks.Store(4)
		return nil
	}
	whileWaiting := func(f *serviceHostEndDrain) error { time.AfterFunc(time.Millisecond, f.end); return ErrLocked }
	for _, row := range []struct {
		name              string
		caller, wantFault bool
		windows, contend  bool
		wantExited        bool
		interrupted       string // the operation that the host would report, where it tells two answers apart
		stop              func(*serviceHostEndDrain) error
	}{
		{name: "live", wantExited: true, stop: func(*serviceHostEndDrain) error { return nil }},
		{name: "inside_stop", stop: inside(nil)},
		{name: "inside_stop_refused", stop: inside(errTestHostEndFailure)},
		{name: "after_stop_in_call", stop: afterStop(3, nil)},
		{name: "after_stop", stop: afterStop(4, nil)},
		{name: "after_stop_refused_in_call", wantFault: true, stop: afterStop(2, errTestHostEndFailure)},
		{name: "host_then_caller_inside_stop", stop: bothInside},
		{name: "host_then_caller_after_stop", stop: bothAfterStop},
		{name: "waiting_for_the_lock", stop: whileWaiting},
		{name: "after_refusal", wantFault: true, stop: func(f *serviceHostEndDrain) error {
			return serviceHostEndReceiptError{error: errTestHostEndFailure, cancel: f.end}
		}},
		{name: "caller_inside_stop", caller: true, wantFault: true, stop: inside(nil)},
		{name: "caller_after_stop", caller: true, wantFault: true, stop: afterStop(4, nil)},
		{name: "caller_after_stop_refused_in_call", caller: true, wantFault: true, interrupted: "stop", stop: afterStop(2, errTestHostEndFailure)},
		{name: "caller_then_host_inside_stop", caller: true, wantFault: true, stop: bothInside},
		{name: "caller_then_host_after_stop", caller: true, wantFault: true, stop: bothAfterStop},
		{name: "bound_then_host_inside_stop", wantFault: true, stop: func(f *serviceHostEndDrain) error {
			f.expire()
			f.end()
			return f.Err()
		}},
		{name: "bound_then_host_after_stop", wantFault: true, stop: func(f *serviceHostEndDrain) error {
			f.cancel = func() { f.expire(); f.end() }
			f.checks.Store(4)
			return nil
		}},
		{name: "caller_waiting_for_the_lock", caller: true, wantFault: true, stop: whileWaiting},
		{name: "windows_latch", windows: true, wantFault: true, stop: inside(nil)},
		{name: "windows_latch_contended", windows: true, contend: true, wantFault: true, stop: inside(nil)},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, _ := unitCell(t)
			d := prepareSupervisorTest(t, c)
			ending, end := context.WithCancel(t.Context())
			defer end()
			other, endOther := context.WithCancel(t.Context())
			defer endOther()
			host, caller := ending, other
			if row.caller {
				host, caller = caller, host
			}
			h, _, _, _, _ := supervisorTestHooks()
			f := &serviceHostEndDrain{other: endOther}
			h.shutdownContext = func(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
				drain, cancel := context.WithTimeout(ctx, timeout)
				f.end = func() { end(); <-ctx.Done(); <-drain.Done() }
				f.expire = func() {
					expired, cancel := context.WithDeadline(drain, time.Now())
					f.Context = expired
					cancel()
				}
				f.Context, f.cancel = drain, f.end
				return f, cancel
			}
			h.stop = func(context.Context) error { return row.stop(f) }
			s := newSupervisor(c, SupervisorPolicy{hooks: &h})
			s.hooks.windowsShutdownPolicy = row.windows
			if row.contend {
				lock, err := c.own(t.Context(), false)
				if err != nil {
					t.Fatal("cannot contend the first latch write")
				}
				defer func() { _ = lock.Close() }()
				f.cause = &serviceHostEndCheckError{target: ErrLocked, onMatch: func() {
					if s.shutdownFaultPending {
						_ = lock.Close()
					}
				}}
			}
			delivered := make(chan struct{})
			close(delivered)
			if s.finishHostExitCommand(host, serviceCommand{ctx: caller, delivered: delivered}) != row.wantExited || s.exitDrained != row.wantExited {
				t.Fatal("the drain did not report whether the tree stopped")
			}
			if !row.wantExited && (s.status.HostExit != "refused" || ending.Err() == nil) {
				t.Fatal("the cut drain did not refuse the exit")
			}
			if row.interrupted != "" && s.operation != row.interrupted {
				t.Error("the drain did not keep the operation that its caller interrupted")
			}
			if row.wantFault {
				d.Faulted, d.Revision = true, d.Revision+1
			}
			serviceMaintenanceParityFile(t, c, hostEndDescriptor, serviceMaintenanceParityJSON(t, d))
		})
	}
}

// serviceHostEndDrain is the context of an accepted drain. Its error can settle
// a contended latch when the drain asks whether it was a held lock.
type serviceHostEndDrain struct {
	serviceHostEndContext
	end    func() // the row's own end, and whatever it cuts
	other  func() // the end of the host after the caller's, or the reverse
	expire func() // the drain's own bound runs out now
	cause  error
}

func (f *serviceHostEndDrain) Err() error {
	err := f.serviceHostEndContext.Err()
	if err != nil && f.cause != nil {
		return f.cause
	}
	return err
}
