package localcell

import (
	"context"
	"errors"
	"os"
	"reflect"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

// FaultRepairReason is one closed, value-free result of RepairFault.
type FaultRepairReason string

// The result and effect fields together say what happened. A refusal can
// follow an earlier step, and running the repair again is safe.
const (
	FaultRepaired            FaultRepairReason = "repaired"
	FaultNone                FaultRepairReason = "none"
	FaultHostRunning         FaultRepairReason = "host_running"
	FaultBusy                FaultRepairReason = "busy"
	FaultStateUnreadable     FaultRepairReason = "state_unreadable"
	FaultMaintenance         FaultRepairReason = "maintenance"
	FaultRecordWritePending  FaultRepairReason = "record_write_pending"
	FaultBinariesUnavailable FaultRepairReason = "binaries_unavailable"
	FaultOperationOpen       FaultRepairReason = "operation_open"
	FaultNotStopped          FaultRepairReason = "not_stopped"
	FaultWriteFailed         FaultRepairReason = "write_failed"
)

// FaultRepairOptions pins the installation and supplies its stop programs.
type FaultRepairOptions struct {
	InstallationID string
	// Binaries returns the verified programs of the recorded generation. It
	// runs under the host lock and an owner lock, takes neither, and is called
	// only while a recorded program is alive.
	Binaries func(context.Context, ServiceDescriptor) (Binaries, error)
	// reached observes the points between two holds. Nil in production.
	reached func(string)
}

// FaultRepair reports the last read and the repair's observed and possible effects.
type FaultRepair struct {
	Reason FaultRepairReason
	// Record names the record that FaultStateUnreadable could not read.
	Record string
	// DesiredState is the value found, running or stopped. It is never written.
	DesiredState string
	// Marked and Failures say which half of the predicate holds in the last read.
	Marked, Failures bool
	// These three fields report effects observed in this command's own holds.
	JournalTailDiscarded    bool
	StaleBootRecordsRemoved bool
	RecordWriteFinished     bool
	// MayHaveChanged says whether the command reached a step that may have written.
	MayHaveChanged bool
	// StepsTaken says boot reconciliation ran. The journal and other records
	// may have changed, and programs may have been stopped.
	StepsTaken bool
	// Unfinished records an incomplete installation or an unfinished operation
	// proved under the owner pair before the step that refused it could write.
	Unfinished bool
}

const (
	// faultRepairContention bounds the pauses between attempts at a held lock,
	// never an attempt: see waitServiceContention.
	faultRepairContention = 2 * time.Second
	faultRepairObserve    = 5 * time.Second
)

// faultRecords is one read of the records the predicate depends on.
type faultRecords struct {
	descriptor, transition *ServiceDescriptor
	faulted, failures      bool
}

// changed says whether another installation or another repair replaced what an
// earlier read saw.
func (r faultRecords) changed(earlier faultRecords) bool {
	if r.descriptor == nil || earlier.descriptor == nil {
		return r.descriptor != earlier.descriptor
	}
	return r.descriptor.InstallationID != earlier.descriptor.InstallationID || r.descriptor.RepairRevision != earlier.descriptor.RepairRevision
}

// repairAdvances says whether both counters of the service record can rise by
// one. A counter at its maximum would wrap to zero, so no repair is computed.
func repairAdvances(d ServiceDescriptor) bool {
	return d.Revision+1 != 0 && d.RepairRevision+1 != 0
}

// repairedDescriptor is the one change a repair makes to the service record.
func repairedDescriptor(d ServiceDescriptor) ServiceDescriptor {
	d.Faulted, d.Revision, d.RepairRevision = false, d.Revision+1, d.RepairRevision+1
	return d
}

// repairPending says whether the cut write is exactly this repair's own write
// of the record that still stands, field by field.
func (r faultRecords) repairPending() bool {
	return r.faulted && r.transition != nil && repairAdvances(*r.descriptor) &&
		reflect.DeepEqual(*r.transition, repairedDescriptor(*r.descriptor))
}

type faultRepair struct {
	FaultRepair
	cell    *Cell
	options FaultRepairOptions
	stop    *Cell // the cell with verified programs, or cell itself
}

type faultRepairRefusal struct {
	reason     FaultRepairReason
	record     string
	unfinished bool
}

// RepairFault clears a service fault while no host runs. It retains the
// existing host lock from admission through the last write, takes the existing
// owner pair per step, starts nothing and preserves the desired state.
func (c *Cell) RepairFault(ctx context.Context, options FaultRepairOptions) FaultRepair {
	r := &faultRepair{cell: c, options: options, stop: c}
	r.Reason, r.Record = r.run(ctx)
	// Cancellation takes precedence over a failed step or an unproved open
	// operation. Proof under ownership and effects already observed still stand.
	switch r.Reason {
	case FaultWriteFailed, FaultOperationOpen, FaultBinariesUnavailable:
		if ctx.Err() != nil && (r.Reason != FaultOperationOpen || !r.Unfinished) {
			r.Reason, r.Unfinished = FaultNotStopped, false
		}
	}
	return r.FaultRepair
}

func (r *faultRepair) reach(point string) {
	if r.options.reached != nil {
		r.options.reached(point)
	}
}

func (r *faultRepair) run(ctx context.Context) (FaultRepairReason, string) {
	c := r.cell
	earlier, unreadable := c.readFaultRecords()
	if unreadable == "" {
		r.found(earlier)
		if !earlier.faulted && earlier.transition == nil {
			return FaultNone, ""
		}
	}
	r.reach("observed")
	// Only the holder of this lock can start, stop or signal the cell's
	// programs unattended. A missing lock proves nothing about a host.
	host, err := lockfile.AcquireExisting(context.WithoutCancel(ctx), c.cfg.Root, ".service-host.lock")
	if errors.Is(err, lockfile.ErrBusy) {
		if c.serviceHostAnswers(ctx) {
			return FaultHostRunning, ""
		}
		return FaultBusy, ""
	}
	if err != nil {
		return FaultStateUnreadable, "host_lock"
	}
	defer func() { _ = host.Close() }()
	r.reach("host_held")
	decided, reason, unreadable := r.decide(ctx, host, earlier, unreadable == "")
	if reason != "" {
		return reason, unreadable
	}
	if ctx.Err() != nil {
		return FaultNotStopped, ""
	}
	r.reach("decided")
	if refusal := r.settle(ctx, host); refusal.reason != "" {
		r.Unfinished = refusal.unfinished
		return refusal.reason, refusal.record
	}
	r.reach("stopped")
	last, result := c.clearServiceFault(host, decided)
	r.found(last)
	r.Unfinished = result.unfinished
	return result.reason, result.record
}

// found reports the last read alone. What an earlier read saw is dropped, also
// when the last one has no usable service record.
func (r *faultRepair) found(records faultRecords) {
	r.Marked, r.Failures, r.DesiredState = false, records.failures, ""
	if d := records.descriptor; d != nil {
		r.Marked = d.Faulted
		if d.DesiredState == "running" || d.DesiredState == "stopped" {
			r.DesiredState = d.DesiredState
		}
	}
}

// serviceHostAnswers asks the holder of the host lock over the authenticated
// control socket. A deferral follows authentication, so it is an answer too.
func (c *Cell) serviceHostAnswers(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, faultRepairObserve)
	defer cancel()
	_, err := c.Control(ctx, "observe")
	return err == nil || errors.Is(err, errServiceControlDeferred)
}

// holdExistingLocks takes the owner lock pair and creates neither file. A
// status read holds the pair for a moment, so a held lock is tried again for a
// short time. An attempt opens both files, and each open can wait out a foreign
// lease for leaseWait.ceiling, so the call as a whole can take far longer.
func (c *Cell) holdExistingLocks() (*operationLock, error) {
	if err := c.validateRoot(false); err != nil {
		return nil, err
	}
	var lock *operationLock
	if err := waitServiceContention(func() (err error) {
		lock, err = acquireLock(context.Background(), c.cfg.Root, false)
		return err
	}); err != nil {
		return nil, err
	}
	if lock == nil || len(lock.files) != 2 {
		_ = lock.Close()
		return nil, os.ErrNotExist
	}
	if err := c.validateRoot(false); err != nil {
		_ = lock.Close()
		return nil, err
	}
	return lock, nil
}

// waitServiceContention is retryServiceContention with faultRepairContention as
// the bound on the pauses between attempts: no attempt begins after it. An
// attempt that runs is never cut, and only its own waits bound it.
func waitServiceContention(operation func() error) error {
	ctx, cancel := context.WithTimeout(context.Background(), faultRepairContention)
	defer cancel()
	var last error
	err := retryServiceContention(ctx, func(context.Context) error {
		last = operation()
		return last
	})
	if errors.Is(last, ErrLocked) {
		return ErrLocked
	}
	return err
}

// readFaultRecord decodes one copy of the service record with the strict
// decoder. An absent file is nil without an error.
func (c *Cell) readFaultRecord(name string) (*ServiceDescriptor, error) {
	path := c.path("service", name)
	err := servicePrivateRecord(path)
	var d ServiceDescriptor
	if err == nil {
		err = readJSON(context.Background(), path, &d)
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// readFaultRecords returns the name of the first record it cannot use, with
// what the records before that one say. The transition decides no fault.
func (c *Cell) readFaultRecords() (records faultRecords, unreadable string) {
	if _, err := os.Lstat(c.path("service")); errors.Is(err, os.ErrNotExist) {
		return records, ""
	}
	if privateDir(c.path("service"), false) != nil {
		return records, "service"
	}
	d, err := c.readFaultRecord("descriptor.json")
	if err != nil || d != nil && (validateServiceDescriptor(*d) != nil || d.Root != c.cfg.Root) {
		return records, "service"
	}
	records.descriptor, records.faulted = d, d != nil && d.Faulted
	supervisor, err := c.readSupervisorRecord()
	if err != nil {
		return records, "supervisor"
	}
	if d != nil {
		records.faulted = serviceFaulted(*d, supervisor)
		unmarked := *d
		unmarked.Faulted = false
		records.failures = serviceFaulted(unmarked, supervisor)
	}
	if records.transition, err = c.readFaultRecord("transition.json"); err != nil {
		return records, "transition"
	}
	return records, ""
}

// readRepairState reads every other record that a later step depends on, so
// that a record it cannot read is refused before the first write.
func (c *Cell) readRepairState(d *ServiceDescriptor) (*Manifest, journalProgress, string) {
	var progress journalProgress
	for _, name := range []string{"spool", "run", "journal", "logs", "tmp", "home"} {
		if privateDir(c.path(name), false) != nil {
			return nil, progress, "installation"
		}
	}
	m, err := readManifest(context.Background(), c.cfg.Root)
	if err != nil {
		return nil, progress, "manifest"
	}
	if d != nil && d.InstallationID != m.InstallationID {
		return nil, progress, "service"
	}
	progress, err = c.readJournal(context.Background())
	if err != nil || progress.absent {
		return nil, progress, "journal"
	}
	for _, component := range []string{"postgres", "server", "worker"} {
		var record ProcessRecord
		err := readJSON(context.Background(), c.path("run", component+".json"), &record)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || record.Root != c.cfg.Root || record.Component != component || record.PID <= 1 || record.StartTime == "" || record.LaunchPending {
			return nil, progress, "run"
		}
	}
	// A torn file passes: after a change of boot the reconciliation deletes it.
	if _, err := c.postmaster(context.Background()); err != nil && !errors.Is(err, postmasterTorn{}) {
		return nil, progress, "run"
	}
	var boot serviceBootRecord
	err = readJSON(context.Background(), c.path("service", "boot.json"), &boot)
	if err != nil && !errors.Is(err, os.ErrNotExist) || err == nil && (boot.InstallationID != m.InstallationID || boot.BootID == "") {
		return nil, progress, "boot"
	}
	return m, progress, ""
}

// repairMaintenanceAdmission is the fault repair's ordinary maintenance
// admission. The fault repair's own calls hold the operation lock. The one of
// MaintenanceAdvice holds nothing, so its answer is advice only.
func (c *Cell) repairMaintenanceAdmission() error {
	if err := c.maintenanceFenceAllows(context.Background(), 0); err != nil {
		return err
	}
	return nil
}

// MaintenanceAdvice is one closed answer of Cell.MaintenanceAdvice.
type MaintenanceAdvice string

// Only MaintenanceClear lets the entry be republished.
const (
	MaintenanceClear      MaintenanceAdvice = "clear"
	MaintenanceActive     MaintenanceAdvice = "maintenance"
	MaintenanceUnreadable MaintenanceAdvice = "unreadable"
)

// MaintenanceAdvice reads, in the order of the fault repair's decision, the
// records and the fence that say that the cell is under maintenance. A fence
// that is damaged or cannot be read counts as one that stands. A record that is
// absent says nothing.
//
// It holds no lock and writes nothing, so its answer is advice, and only for the
// republication of the installation's entry before a fault repair. A fence that
// appears after the read is not seen. That cannot happen while no production
// code writes the fence.
func (c *Cell) MaintenanceAdvice() MaintenanceAdvice {
	records, unreadable := c.readFaultRecords()
	if unreadable != "" {
		return MaintenanceUnreadable
	}
	for _, d := range []*ServiceDescriptor{records.descriptor, records.transition} {
		if d != nil && d.DesiredState == "maintenance" {
			return MaintenanceActive
		}
	}
	err := c.repairMaintenanceAdmission()
	switch {
	case err == nil:
		return MaintenanceClear
	case errors.Is(err, errMaintenanceFenceActive):
		return MaintenanceActive
	}
	// The journal is no private directory. No fence was seen in it.
	return MaintenanceUnreadable
}

// repairOperationOpen says whether an operation other than an unattended start
// or stop is open. Nothing here may finish such an operation.
func repairOperationOpen(m *Manifest, progress journalProgress) bool {
	if !m.Installed || m.RemovalRetained || m.Cleanup != nil {
		return true
	}
	return faultRepairPendingOperation(progress)
}

func faultRepairPendingOperation(progress journalProgress) bool {
	pending := progress.pending
	return pending != nil && pending.Operation != "start" && pending.Operation != "stop"
}

// decide makes every refusal under one owner hold, before the first write. An
// empty reason admits the process work.
func (r *faultRepair) decide(ctx context.Context, host *lockfile.Guard, earlier faultRecords, known bool) (records faultRecords, reason FaultRepairReason, unreadable string) {
	c := r.cell
	lock, err := c.holdExistingLocks()
	if errors.Is(err, ErrLocked) {
		return records, FaultBusy, ""
	}
	if errors.Is(err, os.ErrNotExist) {
		return records, FaultStateUnreadable, "owner_lock"
	}
	if err != nil {
		return records, FaultStateUnreadable, "installation"
	}
	defer func() { _ = lock.Close() }()
	records, unreadable = c.readFaultRecords()
	r.found(records)
	if unreadable != "" {
		return records, FaultStateUnreadable, unreadable
	}
	m, progress, unreadable := c.readRepairState(records.descriptor)
	if unreadable != "" {
		return records, FaultStateUnreadable, unreadable
	}
	// A record of another installation or repair revision is not the one this
	// command was asked to clear, and a fault in it is never cleared here.
	superseded := known && records.changed(earlier)
	if !records.faulted && (superseded || records.transition == nil) {
		return records, FaultNone, ""
	}
	if superseded {
		return records, FaultOperationOpen, ""
	}
	if m.InstallationID != r.options.InstallationID {
		return records, FaultStateUnreadable, "manifest"
	}
	for _, d := range []*ServiceDescriptor{records.descriptor, records.transition} {
		if d != nil && d.DesiredState == "maintenance" {
			return records, FaultMaintenance, ""
		}
	}
	if c.repairMaintenanceAdmission() != nil {
		return records, FaultMaintenance, ""
	}
	if repairOperationOpen(m, progress) {
		r.Unfinished = true
		return records, FaultOperationOpen, ""
	}
	if records.descriptor != nil && !repairAdvances(*records.descriptor) {
		return records, FaultStateUnreadable, "service"
	}
	published := records.descriptor != nil && reflect.DeepEqual(records.transition, records.descriptor)
	if records.transition != nil && !published && !records.repairPending() {
		return records, FaultRecordWritePending, ""
	}
	var programs error
	if records.faulted {
		programs = r.stopPrograms(ctx, *records.descriptor)
	}
	// Nothing is written yet, so a cancelled command leaves the cell as it was.
	if ctx.Err() != nil {
		return records, FaultNotStopped, ""
	}
	if programs != nil {
		return records, FaultBinariesUnavailable, ""
	}
	if published {
		if host.Revalidate(context.Background()) != nil {
			return records, FaultOperationOpen, ""
		}
		r.MayHaveChanged = true
		err := c.retireServiceTransition()
		_, absent := os.Lstat(c.path("service", "transition.json"))
		r.RecordWriteFinished = errors.Is(absent, os.ErrNotExist)
		if err != nil {
			return records, FaultWriteFailed, ""
		}
		records.transition = nil
		r.reach("retired")
	}
	if !records.faulted {
		return records, FaultNone, ""
	}
	return records, "", ""
}

// stopPrograms obtains the installation's own programs while one it recorded
// is alive. A PID that belongs to another process needs none: nothing signals
// it. A read that ctx cuts counts as a live program, but ctx then ends the step
// before the programs are verified, and its caller before the first write.
func (r *faultRepair) stopPrograms(ctx context.Context, d ServiceDescriptor) error {
	c := r.cell
	alive := false
	for _, component := range []string{"postgres", "server", "worker"} {
		state, err := c.processState(ctx, component)
		alive = alive || err != nil || state.Matches
	}
	if pid, err := c.postmaster(ctx); err != nil || pid != 0 && !alive {
		alive = err != nil || c.checkOldPostmaster(ctx, pid) != nil
	}
	if err := ctx.Err(); err != nil || !alive {
		return err
	}
	if r.options.Binaries == nil {
		return ErrServiceOwnershipConflict
	}
	binaries, err := r.options.Binaries(ctx, d)
	if err != nil {
		return err
	}
	if binaries.PostgresDir == "" {
		return ErrServiceOwnershipConflict
	}
	r.stop, err = New(Config{Root: c.cfg.Root, Binaries: binaries, Timeout: c.cfg.Timeout})
	return err
}

// retireServiceTransition finishes a service record write that was cut after
// the record itself was published. Its one caller holds the host lock and an
// owner lock and has compared both files field by field.
func (c *Cell) retireServiceTransition() error {
	if err := removePrivateFile(c.path("service", "transition.json")); err != nil {
		return err
	}
	return syncDirectory(c.path("service"))
}

// holdStep runs a fault repair step under the strict owner pair. A readable
// journal can prove that the step must refuse. The body owns its read-error
// handling and runs only under the same hold.
func (r *faultRepair) holdStep(host *lockfile.Guard, body func(journalProgress, error) error) (faultRepairRefusal, error) {
	lock, err := r.cell.holdExistingLocks()
	if errors.Is(err, os.ErrNotExist) {
		return faultRepairRefusal{reason: FaultStateUnreadable, record: "owner_lock"}, nil
	}
	if err != nil {
		return r.unsettledAcquisition(err), nil
	}
	defer func() { _ = lock.Close() }()
	if host.Revalidate(context.Background()) != nil {
		return faultRepairRefusal{reason: FaultOperationOpen}, nil
	}
	progress, err := r.cell.readJournal(context.Background())
	if err == nil && faultRepairPendingOperation(progress) {
		return faultRepairRefusal{reason: FaultOperationOpen, unfinished: true}, nil
	}
	return faultRepairRefusal{}, body(progress, err)
}

func (r *faultRepair) settle(ctx context.Context, host *lockfile.Guard) faultRepairRefusal {
	c := r.cell
	refusal, err := r.holdStep(host, func(journalProgress, error) error {
		recorded := c.bootRecords()
		err := c.reconcileServiceBootLocked(context.Background())
		r.StaleBootRecordsRemoved = recorded != c.bootRecords()
		r.StepsTaken, r.MayHaveChanged = true, true
		return err
	})
	if refusal.reason != "" {
		return refusal
	}
	if err != nil {
		return r.unsettled(err)
	}
	r.reach("boot_settled")
	refusal, err = r.recover(ctx, host)
	if refusal.reason != "" {
		return refusal
	}
	if err != nil {
		return r.unsettled(err)
	}
	r.reach("repaired")
	ctx, cancel := r.stop.serviceShutdownDeadline(ctx)
	defer cancel()
	refusal, err = r.holdStep(host, func(journalProgress, error) error {
		// The ordinary stop body includes layout creation for its other callers.
		// Fault repair requires that layout to exist under this owner hold.
		for _, name := range []string{"spool", "run", "journal", "logs", "tmp", "home"} {
			if err := privateDir(r.stop.path(name), false); err != nil {
				return err
			}
		}
		return r.stop.stopWithServiceFenceLocked(ctx, false)
	})
	if err != nil {
		return r.unsettled(err)
	}
	return refusal
}

// recover settles only a bare tear or an interrupted start or stop. Its
// journal and all required writes belong to the same strict owner hold.
func (r *faultRepair) recover(parent context.Context, host *lockfile.Guard) (faultRepairRefusal, error) {
	c := r.stop
	ctx, cancel := c.deadline(parent)
	defer cancel()
	return r.holdStep(host, func(progress journalProgress, journalErr error) error {
		m, manifestErr := readManifest(context.Background(), c.cfg.Root)
		if manifestErr != nil && !errors.Is(manifestErr, os.ErrNotExist) {
			return manifestErr
		}
		if m != nil && m.PrincipalLayoutVersion != 0 {
			selected, selectedCancel := context.WithTimeout(parent, c.readinessTimeout("server", m))
			defer selectedCancel()
			ctx = selected
		}
		if err := c.repairMaintenanceAdmission(); err != nil {
			return err
		}
		if journalErr != nil {
			return journalErr
		}
		if m != nil && m.Cleanup != nil && progress.pending != nil {
			return errors.New("mismatched local cell journal operation")
		}
		if err := c.discardJournalTail(context.Background(), progress, &r.JournalTailDiscarded); err != nil {
			return err
		}
		pending := progress.pending
		if pending == nil {
			return nil
		}
		// Recovery can act on a process before its first journal append.
		if err := c.syncLifecycleJournalPrefix(context.Background(), progress); err != nil {
			return err
		}
		if pending.Operation == "start" && pending.Step == "postgres" {
			if err := c.recoverPostgresRecord(context.Background()); err != nil {
				return err
			}
		}
		if err := c.verifyAll(context.Background()); err != nil {
			return err
		}
		if err := c.step(context.Background(), pending.Operation, "revert_stop", func() error { return c.stopAll(ctx) }); err != nil {
			return err
		}
		if m != nil {
			if progress.installComplete(m) {
				m.Installed = true
			}
			m.LastOperation = "repair"
			if err := writeAtomic(c.path("manifest.json"), m, nil); err != nil {
				return err
			}
		}
		return c.journal(context.Background(), pending.Operation, "operation", "done")
	})
}

func (c *Cell) bootRecords() (present [4]bool) {
	for i, path := range []string{c.path("run", "postgres.json"), c.path("run", "server.json"), c.path("run", "worker.json"), c.path("pg", "postmaster.pid")} {
		_, err := os.Lstat(path)
		present[i] = err == nil
	}
	return present
}

func (r *faultRepair) unsettledAcquisition(err error) faultRepairRefusal {
	if errors.Is(err, ErrLocked) {
		if r.MayHaveChanged {
			return faultRepairRefusal{reason: FaultOperationOpen}
		}
		return faultRepairRefusal{reason: FaultBusy}
	}
	return faultRepairRefusal{reason: FaultNotStopped}
}

// unsettled names a failed body by what is provable under a new owner hold.
func (r *faultRepair) unsettled(err error) faultRepairRefusal {
	if errors.Is(err, ErrLocked) {
		return r.unsettledAcquisition(err)
	}
	c := r.cell
	lock, holdErr := c.holdExistingLocks()
	if errors.Is(holdErr, ErrLocked) {
		return faultRepairRefusal{reason: FaultOperationOpen}
	}
	if errors.Is(holdErr, os.ErrNotExist) {
		return faultRepairRefusal{reason: FaultStateUnreadable, record: "owner_lock"}
	}
	if holdErr != nil {
		return faultRepairRefusal{reason: FaultNotStopped}
	}
	defer func() { _ = lock.Close() }()
	m, progress, unreadable := c.readRepairState(nil)
	if errors.Is(err, errMaintenanceFenceActive) || unreadable == "" && repairOperationOpen(m, progress) {
		return faultRepairRefusal{reason: FaultOperationOpen}
	}
	if errors.Is(err, ErrServiceOwnershipConflict) || c.proveStopped(context.Background()) != nil {
		return faultRepairRefusal{reason: FaultNotStopped}
	}
	return faultRepairRefusal{reason: FaultWriteFailed}
}

// clearServiceFault is the repair's one write of the service record. Under one
// owner hold it reads every fence again, proves the three programs stopped and
// clears the fault of the record it has just read. It returns the last read. A
// fault of another installation or repair is answered first: it stays, whatever
// the records after it hold.
func (c *Cell) clearServiceFault(host *lockfile.Guard, decided faultRecords) (faultRecords, faultRepairRefusal) {
	lock, err := c.holdExistingLocks()
	if errors.Is(err, os.ErrNotExist) {
		return decided, faultRepairRefusal{reason: FaultStateUnreadable, record: "owner_lock"}
	}
	if err != nil {
		return decided, faultRepairRefusal{reason: FaultOperationOpen}
	}
	defer func() { _ = lock.Close() }()
	records, unreadable := c.readFaultRecords()
	if records.faulted && records.changed(decided) {
		return records, faultRepairRefusal{reason: FaultOperationOpen}
	}
	if records.changed(decided) && !records.faulted && unreadable == "transition" {
		return records, faultRepairRefusal{reason: FaultNone}
	}
	if unreadable != "" {
		return records, faultRepairRefusal{reason: FaultWriteFailed}
	}
	if !records.faulted {
		return records, faultRepairRefusal{reason: FaultNone}
	}
	if host.Revalidate(context.Background()) != nil {
		return records, faultRepairRefusal{reason: FaultOperationOpen}
	}
	m, progress, unreadable := c.readRepairState(records.descriptor)
	if unreadable != "" {
		return records, faultRepairRefusal{reason: FaultWriteFailed}
	}
	if faultRepairPendingOperation(progress) {
		return records, faultRepairRefusal{reason: FaultOperationOpen, unfinished: true}
	}
	if records.descriptor.DesiredState == "maintenance" || c.repairMaintenanceAdmission() != nil ||
		repairOperationOpen(m, progress) || progress.pending != nil || progress.tornTail {
		return records, faultRepairRefusal{reason: FaultOperationOpen}
	}
	if !repairAdvances(*records.descriptor) {
		return records, faultRepairRefusal{reason: FaultWriteFailed}
	}
	if records.transition != nil && (!decided.repairPending() || !records.repairPending()) {
		return records, faultRepairRefusal{reason: FaultOperationOpen}
	}
	if c.proveStopped(context.Background()) != nil {
		return records, faultRepairRefusal{reason: FaultNotStopped}
	}
	d := repairedDescriptor(*records.descriptor)
	if c.writeServiceDescriptor(d) != nil {
		records, _ = c.readFaultRecords() // it can fail on either side of the published record
		return records, faultRepairRefusal{reason: FaultWriteFailed}
	}
	return records, faultRepairRefusal{reason: FaultRepaired}
}
