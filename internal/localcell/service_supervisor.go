package localcell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"sync/atomic"
	"time"
)

var (
	// ErrServiceHostActive refuses a second lifetime owner for the same root.
	ErrServiceHostActive = errors.New("localcell: service_host_already_active")
	// ErrServiceControlRefused is the fixed authentication and privacy refusal.
	ErrServiceControlRefused = errors.New("localcell: service_control_refused")
	errServiceUnhealthy      = errors.New("localcell: service_unhealthy")
)

// ServiceStatus deliberately contains no process arguments, paths or credentials.
type ServiceStatus struct {
	DesiredState    string                   `json:"desired_state"`
	State           string                   `json:"state"`
	Reason          string                   `json:"reason,omitempty"`
	Healthy         bool                     `json:"healthy"`
	Restarts        int                      `json:"restarts"`
	Generation      string                   `json:"generation"`
	HostExit        string                   `json:"host_exit,omitempty"`
	LastStepOutcome string                   `json:"last_step_outcome"`
	WorkInFlight    bool                     `json:"work_in_flight,omitempty"`
	Processes       []ServiceProcessIdentity `json:"processes,omitempty"`
}

// ServiceProcessIdentity is a known ownership fence, not a fresh liveness probe.
type ServiceProcessIdentity struct {
	Component string `json:"component"`
	PID       int    `json:"pid"`
	StartTime string `json:"start_time"`
}

// SupervisorPolicy bounds graceful host shutdown. The restart policy is fixed:
// one to sixty seconds, and five failures within ten minutes require repair.
type SupervisorPolicy struct {
	ShutdownTimeout time.Duration
	hooks           *supervisorHooks
	held            *heldServiceLease
}

type supervisorHooks struct {
	start, stop, repair, health               func(context.Context) error
	reconcile                                 func(context.Context) error
	boot                                      func() (string, error)
	now                                       func() time.Time
	shutdownContext                           func(context.Context, time.Duration) (context.Context, context.CancelFunc)
	ticks                                     <-chan time.Time
	commands                                  chan serviceCommand
	beforeFaultWrite                          func()
	initialBackoff, maxBackoff, failureWindow time.Duration
	windowsShutdownPolicy                     bool
}

type supervisorRecord struct {
	Version        int         `json:"version"`
	RepairRevision uint64      `json:"repair_revision"`
	Failures       []time.Time `json:"failures"`
	NextStart      time.Time   `json:"next_start"`
	Attempts       int         `json:"attempts"`
}

type serviceCommand struct {
	ctx       context.Context
	action    string
	reply     chan serviceReply
	exit      *serviceHostExitEnvelope
	delivered <-chan struct{}
	completed chan string
	finalized <-chan struct{}
}

type serviceReply struct {
	status ServiceStatus
	err    error
}

type supervisor struct {
	cell                 *Cell
	hooks                supervisorHooks
	record               supervisorRecord
	status               ServiceStatus
	running              bool
	phase, operation     string
	healthProgress       serviceHealthProgress
	exitDrained          bool
	exitDrainResult      error
	publishStopRefusal   func()
	shutdownBlocked      bool
	shutdownFaultPending bool
	shutdownFaultCommit  serviceFaultCommit
	maintenanceHeld      bool
	maintenanceDisplay   bool
	maintenanceBusy      bool
	pendingStartup       serviceStartupPhase
	startupFaulted       bool
	completingStop       bool
	queryStep            bool
	hostCut              bool
	admittedGeneration   string
}

// Run hosts exactly one owned tree. The lifetime lease is distinct from the
// operation lock, so independent Stop and maintenance transitions remain usable.
// Cancellation stops children while retaining desired state for the next login.
func (c *Cell) Run(ctx context.Context, policy SupervisorPolicy) (result error) {
	if os.Getenv("WITSELF_RUNTIME") != "local" {
		return errors.New("localcell: service_requires_local_runtime")
	}
	if err := serviceControlCapability(); err != nil {
		return err
	}
	d, err := c.serviceDescriptor(ctx)
	if err != nil {
		if serviceContextLeaseCut(ctx, err) {
			return nil
		}
		return serviceFailureAt(err, "initial_descriptor")
	}
	if policy.held == nil {
		if err := validateServiceHost(d); err != nil {
			return err
		}
	}
	s := newSupervisor(c, policy)
	acquireLease := c.acquireServiceLease
	if policy.hooks != nil {
		acquireLease = func(ctx context.Context, d ServiceDescriptor) (*operationLock, error) {
			return c.acquireServiceLeaseWithBoot(ctx, d, s.hooks.boot)
		}
	}
	if policy.held != nil {
		acquireLease = policy.held.admit
	}
	lease, err := acquireLease(ctx, d)
	if err != nil {
		if serviceContextLeaseCut(ctx, err) {
			return nil
		}
		return err
	}
	defer func() { _ = lease.Close() }()
	defer s.retireShutdownFault()
	commands := s.hooks.commands
	if commands == nil {
		commands = make(chan serviceCommand)
	}
	closeControl, err := c.serveServiceControlForPlatform(ctx, commands, runtime.GOOS, d)
	if err != nil {
		if serviceContextLeaseCut(ctx, err) {
			return nil
		}
		return serviceFailureFallback(err, "control_transport")
	}
	defer closeControl()
	// A stop that cuts the record reads is a clean stop: nothing has started.
	if err := s.load(ctx, d); err != nil {
		if serviceContextLeaseCut(ctx, err) {
			return nil
		}
		return err
	}
	shutdown := policy.ShutdownTimeout
	maximumShutdown := 30 * time.Second
	if runtime.GOOS == "windows" {
		maximumShutdown = ServiceShutdownTimeout
	}
	if shutdown <= 0 || shutdown > maximumShutdown {
		shutdown = maximumShutdown
	}
	defer func() {
		if s.exitDrained || s.shutdownBlocked {
			return
		}
		if ctx.Err() != nil {
			progress, journalErr := c.readJournal(context.Background())
			// Only fixed supervisor labels and journal shape cross stderr.
			if s.operation == "health" {
				fmt.Fprintf(os.Stderr, "service_shutdown phase=%s operation=health site=%s journal_pending=%t journal_read_ok=%t\n",
					s.phase, serviceHealthSite(s.healthProgress.site), progress.pending != nil || progress.tornTail, journalErr == nil)
			} else {
				fmt.Fprintf(os.Stderr, "service_shutdown phase=%s operation=%s journal_pending=%t journal_read_ok=%t\n",
					s.phase, s.operation, progress.pending != nil || progress.tornTail, journalErr == nil)
			}
			if errors.Is(result, ctx.Err()) {
				result = nil
			}
		}
		stopCtx, cancel := s.hooks.shutdownContext(context.Background(), shutdown)
		defer cancel()
		// A canceled lifecycle operation may have left a pending journal entry.
		// Settle it before Stop attempts to begin another operation, retaining
		// the lifetime lease and the same bounded, signal-independent context.
		repairErr := retryServiceContention(stopCtx, s.hooks.repair)
		stopErr := retryServiceContention(stopCtx, s.hooks.stop)
		if serviceMaintenanceOnly(repairErr) {
			repairErr = nil
		}
		result = errors.Join(result, serviceFailureAt(repairErr, "shutdown_repair"), serviceFailureAt(stopErr, "shutdown_stop"))
	}()
	s.phase = "startup"
	s.pendingStartup = serviceStartupReconcile
	var ticker *time.Ticker
	ticks := s.hooks.ticks
	if ticks == nil {
		ticker = time.NewTicker(time.Second)
		defer ticker.Stop()
		ticks = ticker.C
	}
	// One worker runs startup, ticks and commands other than observe. The loop
	// touches s only while none is in flight and answers requests meanwhile.
	work := make(chan supervisorWork, 1)
	held := s.projectedStatus()
	held.State, held.Reason, held.Healthy = "busy", "service_operation_in_progress", false
	if s.startupFaulted {
		held.State, held.Reason = "faulted", "service_circuit_open"
	}
	var refusedWhileLive atomic.Bool
	s.publishStopRefusal = func() {
		if ctx.Err() == nil {
			refusedWhileLive.Store(true)
		}
	}
	inFlight, pendingExit := false, (*serviceCommand)(nil)
	var wasBlocked bool
	launch := func(run func() supervisorWork) {
		wasBlocked = s.shutdownBlocked
		refusedWhileLive.Store(false)
		inFlight = true
		go func() { work <- run() }()
	}
	launch(func() supervisorWork {
		if err := retryServiceContention(ctx, s.resumeServiceStartup); err != nil {
			return supervisorWork{err: err}
		}
		return supervisorWork{err: s.tick(ctx)}
	})
	for {
		// Cancellation is watched only while idle: Run waits for the worker,
		// whose result then ends it, as an in-flight step's would at HEAD.
		var runDone <-chan struct{}
		if !inFlight {
			runDone = ctx.Done()
		}
		select {
		case <-runDone:
			return nil
		case <-ticks:
			if !inFlight && ctx.Err() == nil {
				launch(func() supervisorWork { return supervisorWork{err: s.tick(ctx)} })
			}
		case command := <-commands:
			if ctx.Err() != nil {
				continue
			}
			// One exit-host waits for the work, within its handler's admission budget.
			if inFlight && command.action == "exit-host" && (pendingExit == nil || pendingExit.ctx.Err() != nil) {
				pendingExit = &command
				continue
			}
			if inFlight {
				snapshot := held
				if refusedWhileLive.Load() {
					snapshot.State, snapshot.Reason, snapshot.Healthy = "faulted", "service_stop_refused", false
				}
				command.reply <- deferServiceCommand(command.action, snapshot)
				continue
			}
			s.phase = "control"
			if command.action == "observe" {
				observed := s.serveCommand(ctx, command)
				if ctx.Err() == nil {
					s.phase, s.operation = "idle", "none"
				}
				command.reply <- serviceReply{status: observed.status, err: observed.err}
				continue
			}
			launch(func() supervisorWork { return s.serveCommand(ctx, command) })
		case done := <-work:
			inFlight = false
			if done.reply == nil && done.err != nil {
				return s.workerExitError(done.err, ctx.Err(), wasBlocked || refusedWhileLive.Load())
			}
			if done.exited {
				return s.exitDrainResult
			}
			held = s.projectedStatus()
			if done.reply != nil {
				// A completed ordinary command is idle before its caller can react
				// to the reply. Keep interrupted commands and exit-host in control.
				if done.action != "exit-host" && ctx.Err() == nil {
					s.phase, s.operation = "idle", "none"
				}
				done.reply <- serviceReply{status: done.status, err: done.err}
			}
			if done.action == "exit-host" && ctx.Err() == nil {
				s.phase, s.operation = "idle", "none"
			}
			if pendingExit != nil && ctx.Err() == nil {
				command := *pendingExit
				pendingExit = nil
				if command.ctx.Err() != nil {
					continue
				}
				s.phase = "control"
				launch(func() supervisorWork { return s.serveCommand(ctx, command) })
			}
		}
	}
}

// After a live refusal is durable, cancellation has the same result as it
// would at idle. Neither harness entry point should report a host failure
// merely because a tick had not returned when the host was stopped.
func (s *supervisor) workerExitError(err, hostErr error, published bool) error {
	if s.shutdownBlocked && (!s.shutdownFaultPending || s.shutdownFaultCommit.revision != 0) && published && serviceWorkCanceledOnly(err, hostErr) {
		return nil
	}
	return err
}

// Only site labels may wrap a clean cancellation. A joined failure must survive.
func serviceWorkCanceledOnly(err, hostErr error) bool {
	for {
		located, ok := err.(*serviceFailure)
		if !ok {
			break
		}
		err = located.cause
	}
	return hostErr != nil && err == hostErr
}

// supervisorWork hands the loop a command's reply to publish, an accepted
// exit-host's drain, or the startup or tick error that ends Run.
type supervisorWork struct {
	action string
	reply  chan serviceReply
	status ServiceStatus
	err    error
	exited bool
}

// deferServiceCommand marks a copy of the last publication for an overlapping request.
func deferServiceCommand(action string, held ServiceStatus) serviceReply {
	held.Processes = slices.Clone(held.Processes)
	held.WorkInFlight = true
	switch action {
	case "observe", "status":
		return serviceReply{status: held}
	case "exit-host":
		return serviceReply{status: held, err: hostExitRefused("drain")}
	}
	return serviceReply{status: held, err: errServiceControlDeferred}
}

// serveCommand executes an admitted command. The loop publishes its reply,
// except an accepted exit-host's, sent here before the drain as at HEAD.
func (s *supervisor) serveCommand(ctx context.Context, command serviceCommand) supervisorWork {
	runDone := ctx.Done()
	commandCtx, cancel := context.WithCancel(command.ctx)
	commandCtx = context.WithValue(commandCtx, serviceControlHostContextKey{}, ctx)
	if command.exit != nil {
		commandCtx = context.WithValue(commandCtx, serviceHostExitKey{}, *command.exit)
	}
	go func() {
		select {
		case <-runDone:
			cancel()
		case <-commandCtx.Done():
		}
	}()
	status, err := s.command(commandCtx, command.action)
	cancel()
	WriteServiceHostFailure(os.Stderr, err, "supervisor_command")
	if command.action != "exit-host" || err != nil {
		return supervisorWork{action: command.action, reply: command.reply, status: status, err: err}
	}
	command.reply <- serviceReply{status: status, err: err}
	exited := s.finishHostExitCommand(ctx, command)
	if command.completed != nil {
		disposition := "refused"
		if exited {
			disposition = "drained"
			if s.exitDrainResult != nil {
				disposition = "forced"
			}
		}
		command.completed <- disposition
		select {
		case <-command.finalized:
		case <-command.ctx.Done():
		}
	}
	return supervisorWork{action: command.action, exited: exited}
}

// Operation contention is not a child failure. The lifetime lease remains
// held while the bounded operation lock belongs to a separate lifecycle call.
func retryServiceContention(ctx context.Context, operation func(context.Context) error) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := operation(ctx); !errors.Is(err, ErrLocked) {
			return err
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func newSupervisor(c *Cell, policy SupervisorPolicy) *supervisor {
	h := supervisorHooks{start: c.Start, stop: c.stopServiceChildren, repair: c.Repair, health: c.ServiceHealth,
		reconcile: c.reconcileServiceBoot, boot: serviceBootID, now: time.Now, initialBackoff: time.Second, maxBackoff: time.Minute, failureWindow: 10 * time.Minute}
	if policy.hooks != nil {
		h = *policy.hooks
		if h.boot == nil {
			h.boot = serviceBootID
		}
	}
	if h.shutdownContext == nil {
		h.shutdownContext = context.WithTimeout
	}
	h.windowsShutdownPolicy = h.windowsShutdownPolicy || runtime.GOOS == "windows"
	s := &supervisor{cell: c, hooks: h, phase: "startup", operation: "none"}
	if policy.held != nil {
		s.admittedGeneration = policy.held.admission.Generation
	}
	return s
}

// generation is the one the status names: the generation this host was admitted
// with, or the descriptor's when it runs without an admission.
func (s *supervisor) generation(d ServiceDescriptor) string {
	if s.admittedGeneration != "" {
		return s.admittedGeneration
	}
	return d.Payload.Generation
}

// load reads and validates a copy of the held record (an absent file keeps it,
// as before), then the process snapshot; the record, the status and the
// snapshot are installed only after every read, so a cut or a refusal leaves
// the supervisor as it was.
func (s *supervisor) load(ctx context.Context, d ServiceDescriptor) (result error) {
	defer func() { result = serviceFailureFallback(result, "supervisor_load") }()
	if err := servicePrivateRecord(s.cell.path("service", "supervisor.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	record := s.record
	record.Failures = slices.Clone(record.Failures)
	if err := readJSON(ctx, s.cell.path("service", "supervisor.json"), &record); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if record.Version != 0 && record.Version != 1 {
		return errors.New("localcell: invalid_supervisor_record")
	}
	if record.Attempts < 0 || len(record.Failures) > 5 {
		return errors.New("localcell: invalid_supervisor_record")
	}
	if record.RepairRevision != d.RepairRevision {
		record = supervisorRecord{RepairRevision: d.RepairRevision}
	}
	if err := s.rememberProcesses(ctx, d); err != nil {
		return err
	}
	record.Version = 1
	s.record = record
	s.status = ServiceStatus{DesiredState: d.DesiredState, State: d.DesiredState, Generation: s.generation(d), LastStepOutcome: "not_run", Processes: s.status.Processes}
	s.startupFaulted = d.Faulted || len(record.Failures) >= 5
	return nil
}

func (s *supervisor) save() error {
	return serviceFailureAt(writeAtomic(s.cell.path("service", "supervisor.json"), s.record, nil), "supervisor_save")
}

// tick checks cancellation before any descriptor reads, bookkeeping or hooks.
// A ready ticker must not win a select against cancellation and begin new work.
func (s *supervisor) tick(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.phase = "tick"
	if s.pendingStartup != serviceStartupNone {
		held, err := s.observeServiceMaintenance(ctx)
		if errors.Is(err, ErrLocked) {
			s.maintenanceDisplay = false
			return s.busy()
		}
		if err != nil {
			return err
		}
		if !held || s.pendingStartup == serviceStartupStop {
			if err := s.resumeServiceStartup(ctx); err != nil {
				if errors.Is(err, ErrLocked) {
					s.maintenanceDisplay = false
					return s.busy()
				}
				return err
			}
		}
	}
	err := s.step(ctx)
	if ctx.Err() == nil {
		s.phase, s.operation = "idle", "none"
	}
	return err
}

// call also fences transitions between hooks within a tick. Retaining the
// active label on cancellation identifies the interrupted phase at shutdown.
func (s *supervisor) call(ctx context.Context, operation string, hook func(context.Context) error) (result error) {
	defer func() { s.hostCut = serviceHostEnded(ctx) && errors.Is(result, ctx.Err()) }()
	// No operation receipt may claim a hook which never ran.
	if err := ctx.Err(); err != nil {
		if cancellation := serviceControlCancellation(ctx); cancellation != nil {
			return cancellation
		}
		return err
	}
	defer func() {
		result = serviceFailureOperation(result, operation)
		// Some failed operations enter backoff instead of exiting the host.
		// Preserve their fixed site before that error is reduced to status.
		// Every caller retries bare contention or returns it to a boundary that
		// still owns its unreported receipt, so a held lock is not a failure yet.
		if !serviceContentionOnly(result) {
			WriteServiceHostFailure(os.Stderr, result, "unknown")
		}
	}()
	s.operation = operation
	hookCtx := ctx
	if operation == "health" {
		s.healthProgress.site = "health_lock"
		var cancel context.CancelFunc
		hookCtx, cancel = context.WithTimeout(ctx, s.cell.cfg.Timeout)
		defer cancel()
		hookCtx = withServiceHealthProgress(hookCtx, &s.healthProgress)
	}
	err := hook(hookCtx)
	answered := operation == "stop" && err != nil && ctx.Err() == nil
	if serviceLeaseCut(err) {
		return serviceControlLeaseResult(ctx, err)
	}
	s.latchServiceShutdownRefusal(ctx, operation, err)
	if answered {
		// What the stop answered while the host lived stands, even if the host
		// ends now. Only a caller that left takes its own cancellation instead.
		if _, left := serviceControlCancellation(ctx).(*serviceControlClientCancellation); !left {
			s.operation = "none"
			return err
		}
	}
	if cancellation := serviceControlCancellation(ctx); cancellation != nil {
		return cancellation
	}
	if ctx.Err() != nil {
		if operation == "health" {
			return serviceFailureFallback(ctx.Err(), serviceHealthSite(s.healthProgress.site))
		}
		return ctx.Err()
	}
	if hookCtx.Err() != nil {
		err = serviceFailureFallback(hookCtx.Err(), serviceHealthSite(s.healthProgress.site))
	}
	s.operation = "none"
	return err
}

func (s *supervisor) step(ctx context.Context) (result error) {
	previousStatus := s.status
	previousHeld, previousDisplay := s.maintenanceHeld, s.maintenanceDisplay
	previousBusy := s.maintenanceBusy
	previouslyBlocked := s.shutdownBlocked
	s.maintenanceDisplay = false
	s.maintenanceBusy = false
	defer func() {
		if cancellation := serviceControlCancellation(ctx); cancellation != nil || serviceLeaseCut(result) {
			s.status = previousStatus
			s.maintenanceHeld, s.maintenanceDisplay = previousHeld, previousDisplay
			s.maintenanceBusy = previousBusy
			if !previouslyBlocked && s.shutdownBlocked {
				s.status.State, s.status.Reason, s.status.Healthy = "faulted", "service_stop_refused", false
				s.maintenanceDisplay, s.maintenanceBusy = false, false
			}
			var located *serviceFailure
			if !serviceLeaseCut(result) && (!errors.As(result, &located) || located.site != "control_cancelled" || !errors.Is(result, ctx.Err())) {
				result = cancellation
			}
			return
		}
		s.status.LastStepOutcome = "ok"
		if result != nil {
			s.status.LastStepOutcome, s.status.Healthy = "failed", false
			s.maintenanceDisplay = false
		}
		if s.maintenanceDisplay {
			s.status.HostExit = previousStatus.HostExit
		}
	}()
	var d ServiceDescriptor
	var err error
	held := false
	if s.completingStop {
		d, err = s.cell.serviceDescriptor(ctx)
		if cancellation := serviceControlCancellation(ctx); cancellation != nil && !serviceLeaseCut(err) {
			return cancellation
		}
		if err != nil {
			return serviceFailureAt(err, "supervisor_traversal")
		}
	} else {
		held, err = s.observeServiceMaintenanceInto(ctx, &d)
		if cancellation := serviceControlCancellation(ctx); cancellation != nil && !serviceLeaseCut(err) {
			return cancellation
		}
		if errors.Is(err, ErrLocked) {
			d, err = s.cell.serviceDescriptor(ctx)
			if cancellation := serviceControlCancellation(ctx); cancellation != nil && !serviceLeaseCut(err) {
				return cancellation
			}
			if err != nil {
				return serviceFailureAt(err, "supervisor_traversal")
			}
			defer func() { _ = s.rememberProcesses(ctx, d) }()
			return s.busy()
		}
		if err != nil {
			return serviceFailureAt(err, "supervisor_traversal")
		}
	}
	// The snapshot refresh is bookkeeping: the step returns its own result,
	// and a refresh that was cut keeps the last coherent snapshot.
	defer func() { _ = s.rememberProcesses(ctx, d) }()
	frozen := held || s.pendingStartup != serviceStartupNone
	if !frozen && s.record.RepairRevision != d.RepairRevision {
		s.record = supervisorRecord{Version: 1, RepairRevision: d.RepairRevision}
		if err := s.save(); err != nil {
			return err
		}
	}
	// Wall time may move backward across a host restart. Retain the retry
	// fence, while limiting any single wait to the configured sixty-second cap.
	latest := s.hooks.now().Add(s.hooks.maxBackoff)
	if cancellation := serviceControlCancellation(ctx); cancellation != nil {
		return cancellation
	}
	if !frozen && s.record.NextStart.After(latest) {
		s.record.NextStart = latest
		if err := s.save(); err != nil {
			return err
		}
	}
	s.status = ServiceStatus{DesiredState: d.DesiredState, State: d.DesiredState, Restarts: max(0, s.record.Attempts-1), Generation: s.generation(d), Processes: s.status.Processes}
	if held {
		defer func() {
			if result == nil && s.status.State != "busy" && !s.maintenanceBusy {
				_ = s.holdMaintenance()
			}
		}()
	}
	if held && s.queryStep {
		if s.shutdownBlocked {
			s.status.State, s.status.Reason, s.status.Healthy = "faulted", "service_stop_refused", false
		} else if len(s.record.Failures) >= 5 || d.Faulted {
			s.status.State, s.status.Reason = "faulted", "service_circuit_open"
		}
		return nil
	}
	if s.blockedServiceShutdown(ctx) {
		return nil
	}
	// A crash can occur after the fifth failure is synced but before the
	// descriptor is marked faulted. Preserve that circuit decision on restart.
	if len(s.record.Failures) >= 5 && !d.Faulted {
		if err := s.fault(ctx, "service_circuit_open"); err != nil {
			return err
		}
		d.Faulted = true
	}
	if d.Faulted {
		s.status.State, s.status.Reason = "faulted", "service_circuit_open"
	}
	if d.DesiredState != "running" || d.Faulted {
		if s.running {
			if err := s.call(ctx, "stop", s.hooks.stop); err != nil {
				if errors.Is(err, ErrLocked) {
					return s.busy()
				}
				return err
			}
			s.running = false
		}
		if !held && !s.completingStop && s.pendingStartup != serviceStartupNone {
			return s.busy()
		}
		return nil
	}
	if held {
		return s.holdMaintenance()
	}
	if s.pendingStartup != serviceStartupNone {
		return s.busy()
	}
	if s.running {
		if err := s.call(ctx, "health", s.hooks.health); err == nil {
			s.status.Healthy = true
			return nil
		} else if serviceContextLeaseCut(ctx, err) {
			return err
		} else if errors.Is(err, ErrLocked) {
			return s.busy()
		} else if serviceControlCancellation(ctx) != nil {
			return err
		} else if errors.Is(err, errMaintenanceFenceActive) {
			return s.holdMaintenance()
		}
		if err := s.call(ctx, "stop", s.hooks.stop); err != nil {
			if serviceControlCancellation(ctx) != nil {
				return err
			}
			if errors.Is(err, ErrLocked) {
				return s.busy()
			}
			return s.refuseStop(ctx)
		}
		s.running = false
		return s.failAfterMaintenanceObservation(ctx)
	}
	now := s.hooks.now()
	if cancellation := serviceControlCancellation(ctx); cancellation != nil {
		return cancellation
	}
	if now.Before(s.record.NextStart) {
		s.status.State = "backoff"
		return nil
	}
	previousRecord := s.record
	previousRecord.Failures = slices.Clone(s.record.Failures)
	s.record.Attempts++
	if err := s.save(); err != nil {
		return err
	}
	if err := s.call(ctx, "start", s.hooks.start); err != nil {
		if ctx.Err() != nil && serviceLeaseCut(err) && errors.Is(err, ctx.Err()) {
			return err
		}
		if serviceControlCancellation(ctx) != nil {
			return err
		}
		if errors.Is(err, ErrLocked) {
			s.record.Attempts--
			if err := s.save(); err != nil {
				return err
			}
			return s.busy()
		}
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, errMaintenanceFenceActive) {
			// Completed-call compensation only. A crash before this save can
			// retain the provisional attempt, but never adds a failure.
			s.record = previousRecord
			if err := s.save(); err != nil {
				return err
			}
			return s.holdMaintenance()
		}
		if err := s.call(ctx, "stop", s.hooks.stop); err != nil {
			if errors.Is(err, ErrLocked) {
				s.running = true
				return s.busy()
			}
			return s.refuseStop(ctx)
		}
		return s.failAfterMaintenanceObservation(ctx)
	}
	if err := s.call(ctx, "health", s.hooks.health); err != nil {
		if serviceContextLeaseCut(ctx, err) {
			s.running = true
			return err
		}
		if serviceControlCancellation(ctx) != nil {
			return err
		}
		if errors.Is(err, errMaintenanceFenceActive) {
			s.running = true
			return s.holdMaintenance()
		}
		if errors.Is(err, ErrLocked) {
			s.running = true
			return s.busy()
		}
		if err := s.call(ctx, "stop", s.hooks.stop); err != nil {
			if errors.Is(err, ErrLocked) {
				s.running = true
				return s.busy()
			}
			return s.refuseStop(ctx)
		}
		return s.failAfterMaintenanceObservation(ctx)
	}
	s.running, s.status.Healthy = true, true
	s.status.State, s.status.Restarts = "running", max(0, s.record.Attempts-1)
	return nil
}

// Cache only identities already recorded by the owned lifecycle. In particular,
// observe never reads files, probes a process, or invokes a lifecycle hook.
// The list is built apart and published only once every read has finished: a
// cut is never an absent component and publishes nothing.
func (s *supervisor) rememberProcesses(ctx context.Context, d ServiceDescriptor) error {
	var processes []ServiceProcessIdentity
	for _, component := range []string{"postgres", "server", "worker"} {
		var record ProcessRecord
		err := readJSON(ctx, s.cell.path("run", component+".json"), &record)
		if serviceContextLeaseCut(ctx, err) {
			return err
		}
		if err == nil && record.PID > 1 && record.StartTime != "" && record.Root == d.Root && record.Component == component {
			processes = append(processes, ServiceProcessIdentity{Component: component, PID: record.PID, StartTime: record.StartTime})
		}
	}
	var lease serviceLeaseRecord
	err := readJSON(ctx, s.cell.path("service", "lease.json"), lease.hostFields())
	if serviceContextLeaseCut(ctx, err) {
		return err
	}
	if err == nil && lease.PID > 1 && lease.StartIdentity != "" && lease.InstallationID == d.InstallationID && lease.Owner == d.UID {
		processes = append(processes, ServiceProcessIdentity{Component: "service-host", PID: lease.PID, StartTime: lease.StartIdentity})
	}
	s.status.Processes = processes
	return nil
}

func (s *supervisor) failed(ctx context.Context) error {
	if err := serviceControlCancellation(ctx); err != nil {
		return err
	}
	now := s.hooks.now()
	if err := serviceControlCancellation(ctx); err != nil {
		return err
	}
	recent := s.record.Failures[:0]
	for _, failure := range s.record.Failures {
		if now.Sub(failure) < s.hooks.failureWindow {
			recent = append(recent, failure)
		}
	}
	s.record.Failures = append(recent, now)
	s.record.NextStart = now.Add(supervisorBackoff(len(s.record.Failures), s.hooks.initialBackoff, s.hooks.maxBackoff))
	if err := s.save(); err != nil {
		return err
	}
	if len(s.record.Failures) >= 5 {
		return s.fault(ctx, "service_circuit_open")
	}
	s.status.State, s.status.Reason, s.status.Healthy = "backoff", "service_child_unhealthy", false
	return nil
}

func supervisorBackoff(failures int, initial, ceiling time.Duration) time.Duration {
	delay := initial
	for i := 1; i < failures && delay < ceiling; i++ {
		if delay > ceiling/2 {
			return ceiling
		}
		delay *= 2
	}
	return min(delay, ceiling)
}

func (s *supervisor) busy() error {
	if s.status.State == "faulted" && (s.maintenanceHeld || s.pendingStartup != serviceStartupNone) {
		s.maintenanceBusy = true
		return nil
	}
	s.status.State, s.status.Reason, s.status.Healthy = "busy", "service_operation_in_progress", false
	return nil
}

func (s *supervisor) fault(ctx context.Context, reason string) error {
	if err := serviceControlCancellation(ctx); err != nil {
		return err
	}
	s.status.State, s.status.Reason, s.status.Healthy = "faulted", reason, false
	commitCtx := context.WithoutCancel(ctx)
	var err error
	if reason == "service_stop_refused" && s.shutdownBlocked {
		// The latch already attempted this write. Preserve its result if the
		// follow-up was canceled before admission; finish any admitted write.
		if err := ctx.Err(); err != nil {
			return err
		}
		err = s.commitShutdownFault(commitCtx)
	} else {
		err = s.cell.setServiceFaulted(commitCtx, true)
	}
	if errors.Is(err, ErrLocked) {
		return s.busy()
	}
	return err
}

// refuseStop records a refused stop. The end of the host is no evidence about
// the cell: a stop that it cut was not refused, and the shutdown that follows
// stops the cell under its own bound. On Windows such a stop is unknown, and
// call has already latched it.
func (s *supervisor) refuseStop(ctx context.Context) error {
	if s.hostCut {
		return ctx.Err()
	}
	return s.fault(ctx, "service_stop_refused")
}

// serviceHostEnded tells the end of the host from a caller that left and from
// a bound that ran out. The first of them counts, whatever ends later. Only an
// accepted drain names that cause: any other cut command records nothing.
func serviceHostEnded(ctx context.Context) bool {
	if control, _ := ctx.Value(serviceControlCommandKey{}).(bool); control {
		return context.Cause(ctx) == errServiceHostEnded
	}
	return ctx.Err() != nil
}

// A disconnected command keeps its typed cut for the Go caller while the
// receipt writer recognizes the entire branch as an abandoned client.
func serviceControlLeaseResult(ctx context.Context, err error) error {
	if abandoned, ok := serviceControlCancellation(ctx).(*serviceControlClientCancellation); ok && serviceLeaseCut(err) {
		abandoned.cause = err
		return abandoned
	}
	return err
}

func (s *supervisor) command(ctx context.Context, action string) (_ ServiceStatus, commandErr error) {
	// Only the host's health bound can produce an unhealthy verdict. A caller
	// asking to wait less cancels the command instead, preserving the previous
	// completed status and leaving subsequent decisions to the periodic tick.
	if bound := serviceControlHealthBound(ctx, s.cell.cfg.Timeout); bound < s.cell.cfg.Timeout {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, bound)
		defer cancel()
	}
	ctx = context.WithValue(ctx, serviceControlCommandKey{}, true)
	defer func() { commandErr = serviceControlLeaseResult(ctx, commandErr) }()
	if err := serviceControlCancellation(ctx); err != nil {
		return s.projectedStatus(), err
	}
	if s.shutdownBlocked && (action == "stop" || action == "start" || action == "exit-host") {
		return s.status, hostExitRefused("drain")
	}
	var err error
	switch action {
	case "exit-host":
		return s.acceptHostExit(ctx)
	case "observe":
		// Return the last completed supervisor snapshot, including its health
		// result. Periodic supervision alone refreshes this observational view.
		return s.projectedStatus(), nil
	case "status", "health":
		s.queryStep = true
		err = s.step(ctx)
		s.queryStep = false
	case "stop":
		err = s.cell.SetServiceDesiredState(ctx, "stopped")
		if err == nil {
			err = s.call(ctx, "stop", s.hooks.stop)
			if err == nil {
				s.running = false
			}
		}
		if err == nil {
			s.completingStop = true
			err = s.step(ctx)
			s.completingStop = false
		}
	case "start":
		d, readErr := s.cell.serviceDescriptor(ctx)
		if readErr != nil {
			err = readErr
		} else if d.Faulted || d.DesiredState == "maintenance" {
			err = ErrServiceControlRefused
		} else {
			err = s.cell.SetServiceDesiredState(ctx, "running")
			if err == nil {
				if s.pendingStartup != serviceStartupNone {
					err = errServiceControlDeferred
				} else {
					err = s.step(ctx)
				}
			}
		}
	case "repair":
		if s.pendingStartup != serviceStartupNone {
			err = s.cell.SetServiceDesiredState(ctx, "stopped")
			if err == nil {
				var held bool
				held, err = s.observeServiceMaintenance(ctx)
				if err == nil {
					err = errServiceControlDeferred
					if held {
						err = errMaintenanceFenceActive
					}
				}
			}
			break
		}
		err = s.cell.RepairService(ctx)
		if err == nil {
			s.shutdownBlocked, s.shutdownFaultPending = false, false
			s.retireShutdownFault()
			s.running = false
			err = s.step(ctx)
		}
	default:
		err = ErrServiceControlRefused
	}
	status := s.projectedStatus()
	if action == "health" && err == nil && !status.Healthy {
		if status.State == "busy" {
			// Contention prevented a decision; it is not a child failure.
			err = errServiceControlDeferred
		} else {
			err = errServiceUnhealthy
		}
	}
	return status, serviceFailureFallback(err, "supervisor_command")
}
