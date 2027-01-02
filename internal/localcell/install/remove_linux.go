package install

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/hostentry"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"golang.org/x/sys/unix"
)

var (
	removeAdapter = localcell.NewServiceAdapter
	removeOpen    = trust.OpenRemoval
	removeSyncDir = (*os.File).Sync
)

const removeTimeout = 60 * time.Second

// Remove stops and unregisters an owned service and deletes its installation.
// Before calling, the caller must disclose that removal deletes every checkpoint
// below recovery/, including checkpoints from other installations.
// Retry with the same identity after an interrupted deletion. A missing record
// means no installation remains, even if an empty directory was left behind.
func Remove(ctx context.Context, r RemoveRequest) (result RemoveResult, err error) {
	if ctx.Err() != nil {
		return result, RemoveCancelled
	}
	root, err := lockfile.InstallationPhysicalPath(r.Root)
	if err != nil || r.InstallationID == "" {
		return result, RemoveRequestInvalid
	}
	removal, err := removeOpen(root)
	if errors.Is(err, os.ErrNotExist) {
		return result, RemoveNotInstalled
	}
	if err != nil {
		return result, RemoveUnreadable
	}
	defer func() { _ = removal.Close() }()
	if removal.ID() != r.InstallationID {
		return result, RemoveOtherInstallation
	}
	if err := removal.Check(); err == trust.ReasonInstallationForeign {
		return result, RemoveForeignContent
	} else if err != nil {
		// The initial walk can fail before we can even read the descriptor.
		if access := unix.Access(filepath.Join(root, "service"), unix.R_OK|unix.X_OK); errors.Is(access, os.ErrPermission) {
			return result, RemoveManagerUnavailable
		}
		return result, RemoveUnreadable
	}
	cell, err := localcell.New(localcell.Config{Root: root, Timeout: removeTimeout})
	if err != nil {
		return result, RemoveUnreadable
	}
	first, err := cell.Inspect(ctx)
	if first.Manifest != nil {
		result.AccountID = first.Manifest.AccountID
	}
	if ctx.Err() != nil {
		return result, RemoveCancelled
	}
	if err != nil {
		return result, RemoveUnreadable
	}
	if first.Manifest != nil && first.Manifest.InstallationID != r.InstallationID {
		return result, RemoveOtherInstallation
	}
	// A record alone may also precede the first install journal entry. No
	// program outlives the installer at that point, and a live installer
	// still holds the session locks.
	service, err := removeInspectService(ctx, root, r.InstallationID, cell, first)
	if err != nil {
		result.DirectoryAdvice = service.advice
		result.HostRunning = service.hostRunning
		result.HostLockMissing = service.hostLockMissing
		result.RecordLockMissing = service.recordLockMissing
		result.ProcessRunning = service.processRunning
		result.ManagerCanStop = service.managerCanStop
		result.ProcessUnverified = service.processUnverified
		return result, err
	}
	// The read of the service record looks at no context, and the reconciliation
	// below can delete the records of an earlier start of the computer.
	if ctx.Err() != nil {
		return result, RemoveCancelled
	}
	// The record lock pins the installation for the activation observation
	// and for the steps that can write below the path.
	if err := removal.HoldRecord(ctx); err != nil {
		return result, removeLockError(ctx, err)
	}
	ctx = localcell.WithGuardedRemoval(ctx)
	if service.repair {
		if err := service.chooseStopGeneration(ctx, root, first.Processes["postgres"].Alive); err != nil {
			result.DirectoryAdvice = service.advice
			result.BindingUnusable = service.bindingUnusable
			return result, err
		}
	}
	// A descriptor-free install keeps its own admission through deletion.
	var pending *localcell.Interruption
	if first.Interrupted != nil && first.Interrupted.Operation == "install" {
		pending = first.Interrupted
		if err := removeStopInstall(ctx, root, cell, first); err != nil {
			return result, removeAfterBoot(ctx, cell, first, err)
		}
	} else if err := cell.ReconcileRemovalBoot(ctx, first); err != nil {
		return result, removeLockError(ctx, err)
	}
	// Both repair and adapter removal take cell locks themselves.
	if err := removeStopService(ctx, cell, &service); err != nil {
		result.DirectoryAdvice = service.advice
		return result, removeAfterBoot(ctx, cell, first, err)
	}
	if ctx.Err() != nil {
		return result, RemoveCancelled
	}
	hold, err := cell.HoldForRemoval(ctx)
	if err != nil {
		return result, removeLockError(ctx, err)
	}
	defer func() { _ = hold.Close() }()
	if err := removal.Lock(ctx); err != nil {
		return result, removeLockError(ctx, err)
	}
	if err := removal.Check(); err != nil {
		return result, removeLockError(ctx, err)
	}
	last, err := cell.Inspect(ctx)
	if last.Manifest != nil {
		result.AccountID = last.Manifest.AccountID
	}
	sameOperation := last.Interrupted == nil && pending == nil ||
		last.Interrupted != nil && pending != nil && *last.Interrupted == *pending
	// HoldForRemoval can succeed without an owner lock for a partial tree.
	// A surviving manifest still needs exclusion from other cell commands.
	same := first.Manifest == nil && last.Manifest == nil && !last.PGDataPresent
	if first.Manifest != nil && last.Manifest != nil {
		same = last.Locked && last.Manifest.InstallationID == r.InstallationID
	}
	if err == nil && (sameOperation || service.resume != nil) && same {
		if err = removeUnregistered(ctx, cell, root, &service); err == nil {
			if blocked := cell.RemovalAllows(ctx); blocked != nil {
				err = removeLockError(ctx, blocked)
			}
		}
	} else if err == nil && same && last.Interrupted != nil && last.Interrupted.Operation == "update" {
		err = RemoveUnfinished
	} else {
		err = RemoveFailed
	}
	if err == nil && service.resume != nil {
		begun, markErr := cell.RemovalBegun(ctx)
		if markErr != nil || !begun || last.Interrupted == nil || *last.Interrupted != *service.resume {
			err = RemoveUnfinished
		}
	}
	if ctx.Err() != nil {
		return result, RemoveCancelled
	}
	if err != nil {
		result.DirectoryAdvice = service.advice
		// Repair, unregister and old-boot reconciliation can already have
		// removed files. Only a read-only recheck can promise a refusal.
		if !service.registered && !service.repair && maps.Equal(first.Processes, last.Processes) &&
			(err != RemoveUnfinished || pending == nil) {
			return result, err
		}
		return result, RemoveFailed
	}
	if syncRemovedUnit(service.record) != nil {
		return result, RemoveFailed
	}
	if ctx.Err() != nil {
		return result, RemoveCancelled
	}
	if removal.Delete() != nil {
		return result, RemoveFailed
	}
	result.Offline = service.offline
	return result, nil
}

// A previous removal may have stopped after unlinking the unit and before
// syncing its directory. The unit directory is also the wants directory's parent.
// A directory that this login can no longer read cannot be flushed, and no retry
// would change that. It must not keep the installation from being removed.
func syncRemovedUnit(paths unitPaths) error {
	if paths == (unitPaths{}) {
		return nil
	}
	for _, path := range []string{filepath.Dir(paths.link), filepath.Dir(paths.unit)} {
		dir, err := os.OpenFile(path, os.O_RDONLY|unix.O_DIRECTORY, 0)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
			continue
		}
		if err != nil {
			return err
		}
		if err := errors.Join(removeSyncDir(dir), dir.Close()); err != nil {
			return err
		}
	}
	return nil
}

func removeLockError(ctx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return RemoveCancelled
	case errors.Is(err, localcell.ErrRemovalBlocked) && !errors.Is(err, localcell.ErrServiceRemovalFailed):
		return RemoveUnfinished
	case errors.Is(err, localcell.ErrLocked), errors.Is(err, localcell.ErrCellNotStopped), errors.Is(err, trust.ReasonInstallationBusy):
		return RemoveBusy
	default:
		return RemoveFailed
	}
}

// Boot reconciliation can already have removed a process record before a
// later admission refuses. Only a read-only refusal can promise no change.
func removeAfterBoot(ctx context.Context, cell *localcell.Cell, first localcell.Inspection, reason error) error {
	if reason == RemoveUnfinished {
		after, err := cell.Inspect(ctx)
		if ctx.Err() != nil || err != nil || !maps.Equal(first.Processes, after.Processes) {
			return removeLockError(ctx, RemoveFailed)
		}
	}
	return reason
}

type removeService struct {
	advice                            localcell.ServiceDirectoryAdvice
	id                                string
	record                            unitPaths
	hostRunning, hostLockMissing      bool
	recordLockMissing                 bool
	processRunning, processUnverified bool
	managerCanStop, bindingUnusable   bool
	stopGeneration                    string // Whose programs stop the cell, if any do.
	descriptor                        localcell.ServiceDescriptor
	adapter                           localcell.ServiceAdapter
	registered                        bool
	offline                           bool
	repair                            bool
	resume                            *localcell.Interruption
}

// ServiceDescriptor can return ErrNotExist for a missing manifest too.
func removeHasDescriptor(root string) (bool, error) {
	_, err := os.Lstat(filepath.Join(root, "service", "descriptor.json"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func removeInspectService(ctx context.Context, root, id string, cell *localcell.Cell, first localcell.Inspection) (removeService, error) {
	s := removeService{id: id}
	exists, err := removeHasDescriptor(root)
	if errors.Is(err, os.ErrPermission) {
		return s, RemoveManagerUnavailable
	}
	if err != nil {
		return s, RemoveServiceConflict
	}
	if !exists {
		if err := s.checkUnit(ctx, root, s.descriptor, false); err != nil {
			return s, err
		}
	}
	if !exists && first.Manifest == nil && first.PGDataPresent {
		return s, RemoveUnreadable
	}
	if op := first.Interrupted; op != nil && (op.Operation == "install" || op.Operation == "update" || !exists) {
		if first.Locked {
			return s, RemoveBusy
		}
		if op.Operation == "install" && !exists {
			return s, nil
		}
		if exists {
			return s, RemoveUnfinished
		}
		begun, err := cell.RemovalBegun(ctx)
		if ctx.Err() != nil {
			return s, RemoveCancelled
		}
		if err != nil || !begun {
			return s, RemoveUnfinished
		}
		s.resume = op
	}
	if !exists {
		// A recorded unit may have started a host even after its descriptor
		// was deleted. Nothing can stop or repair it from here.
		if s.record != (unitPaths{}) {
			return s, s.hostGuard(ctx, root, first, false)
		}
		return s, nil
	}
	s.descriptor, err = cell.ServiceDescriptor()
	if err != nil {
		return s, RemoveServiceConflict
	}
	if os.Getenv("WITSELF_RUNTIME") != "local" {
		return s, RemoveRequestInvalid
	}
	if err := s.checkUnit(ctx, root, s.descriptor, false); err != nil {
		return s, err
	}
	err = s.hostGuard(ctx, root, first, true)
	return s, err
}

// chooseStopGeneration runs under the record lock whenever repair is due.
// After an interrupted start, repair can find live PostgreSQL that Inspect
// did not see in its records. An unsettled journal leaves the binding's
// generation selected.
func (s *removeService) chooseStopGeneration(ctx context.Context, root string, postgresAlive bool) error {
	if ctx.Err() != nil {
		return RemoveCancelled
	}
	record, state, err := readServiceBinding(root)
	if ctx.Err() != nil {
		return RemoveCancelled
	}
	switch {
	case err != nil:
		return RemoveBindingUnreadable
	case state == bindingRecord:
		s.stopGeneration = record.Generation
		activation, err := trust.ReadActivationPairs(root, s.id)
		if ctx.Err() != nil {
			return RemoveCancelled
		}
		if err == nil && activation.InstallationID == s.id {
			active := localcell.ServiceBindingPair{Generation: activation.Active.Generation, ActivationRevision: activation.Active.Revision}
			predecessor := localcell.ServiceBindingPair{Generation: activation.Predecessor.Generation, ActivationRevision: activation.Predecessor.Revision}
			if bindingMatches(record, active, predecessor) {
				s.stopGeneration = active.Generation
			}
		}
	case s.descriptor.Adapter != "systemd-user" || s.descriptor.Payload.Host != hostentry.EntryPath(root):
		// This descriptor names the program of one generation, so its own name
		// counts. A record that is damaged says no more than one that is
		// missing: no command writes a new one beside such a descriptor.
		if name := s.descriptor.Payload.Generation; servicebinding.ValidGeneration(name) {
			s.stopGeneration = name
		}
	case postgresAlive:
		// The descriptor names the installation's entry, so only the record
		// could have named the programs that end this PostgreSQL.
		s.bindingUnusable = true
		return RemoveBusy
	}
	return nil
}

// hostGuard refuses while a host of this installation may run. Only a
// reachable manager with a descriptor can stop a unit or repair children.
func (s *removeService) hostGuard(ctx context.Context, root string, first localcell.Inspection, described bool) error {
	host, err := lockfile.AcquireExisting(ctx, root, ".service-host.lock")
	switch {
	case errors.Is(err, lockfile.ErrBusy):
		if !s.registered {
			s.hostRunning = true
			return RemoveBusy
		}
	case err == nil, errors.Is(err, lockfile.ErrAbsent):
		if host.Close() != nil {
			return RemoveUnreadable
		}
		// With no manager, a live child must never enter the repair path.
		guarded := s.offline || !described
		if guarded && err != nil {
			s.hostLockMissing = described
			s.recordLockMissing = !described
			return RemoveBusy
		}
		if guarded && removeAlive(first) {
			// Restart advice needs every live process verified as ours.
			s.processRunning = removeVerified(first)
			s.processUnverified = !s.processRunning
			// Without a descriptor a reachable manager stops nothing either.
			s.managerCanStop = s.processRunning && described
			return RemoveBusy
		}
		s.repair = described && (first.Interrupted != nil || removeAlive(first))
	case ctx.Err() != nil:
		return RemoveCancelled
	default:
		return RemoveUnreadable
	}
	return nil
}

func removeAlive(inspection localcell.Inspection) bool {
	for _, state := range inspection.Processes {
		if state.Alive {
			return true
		}
	}
	return false
}

func removeVerified(inspection localcell.Inspection) bool {
	for _, state := range inspection.Processes {
		if state.Alive && !state.Matches {
			return false
		}
	}
	return true
}

func removeGenerationConfig(root, name string) localcell.Config {
	cfg := localcell.Config{Root: root, Timeout: removeTimeout}
	g, err := trust.LoadGeneration(root, name)
	if err != nil || trust.RecheckGeneration(root, g) != nil {
		return cfg
	}
	if layout, err := hostentry.Map(root, g); err == nil {
		cfg.Binaries = layout.Config.Binaries
	}
	return cfg
}

func removeStopInstall(ctx context.Context, root string, cell *localcell.Cell, first localcell.Inspection) error {
	// The installer holds the session fences even outside the cell lock.
	name, err := trust.ReadActivatedGeneration(ctx, root)
	if ctx.Err() != nil {
		return RemoveCancelled
	}
	if errors.Is(err, trust.ReasonInstallationBusy) {
		return RemoveBusy
	}
	cfg := localcell.Config{Root: root, Timeout: removeTimeout}
	if err == nil {
		cfg = removeGenerationConfig(root, name)
	}
	if err := cell.ReconcileRemovalBoot(ctx, first); err != nil {
		return removeLockError(ctx, err)
	}
	if first.Processes["postgres"].Alive && cfg.Binaries.PostgresDir == "" {
		return RemoveBusy
	}
	stop, err := localcell.New(cfg)
	if err != nil {
		return RemoveFailed
	}
	if err := stop.StopInterruptedInstall(ctx); err != nil {
		return removeServiceError(ctx, cell, root, err)
	}
	return nil
}

func removeStopService(ctx context.Context, cell *localcell.Cell, s *removeService) error {
	if ctx.Err() != nil {
		return RemoveCancelled
	}
	if s.repair {
		repair, err := localcell.New(removeGenerationConfig(s.descriptor.Root, s.stopGeneration))
		if err != nil {
			return RemoveFailed
		}
		if err := repair.RepairService(ctx); err != nil {
			return removeServiceError(ctx, cell, s.descriptor.Root, err)
		}
	}
	if s.registered {
		fresh, err := cell.ServiceDescriptor()
		if err != nil {
			return removeServiceError(ctx, cell, s.descriptor.Root, err)
		}
		if fresh.InstallationID != s.descriptor.InstallationID || fresh.Adapter != s.descriptor.Adapter {
			return RemoveFailed
		}
		if err := s.adapter.Remove(ctx, fresh); err != nil {
			reason := removeServiceError(ctx, cell, s.descriptor.Root, err)
			if reason == RemoveFailed || (reason == RemoveUnfinished && s.repair) {
				s.advice = localcell.ServiceDirectoryFailure(err)
				return RemoveFailed
			}
			return reason
		}
	}
	return nil
}

func removeServiceError(ctx context.Context, cell *localcell.Cell, root string, err error) error {
	if ctx.Err() != nil {
		return RemoveCancelled
	}
	if errors.Is(err, localcell.ErrRemovalBlocked) {
		return removeLockError(ctx, err)
	}
	if errors.Is(err, localcell.ErrLocked) || errors.Is(err, localcell.ErrServiceHostActive) {
		return RemoveBusy
	}
	// The manager can report a failed drain without preserving its cause.
	// Probe both locks again without creating either one.
	after, _ := cell.Inspect(ctx)
	if ctx.Err() != nil {
		return RemoveCancelled
	}
	if after.Locked || removeAlive(after) {
		return RemoveBusy
	}
	host, probe := lockfile.AcquireExisting(ctx, root, ".service-host.lock")
	_ = host.Close()
	if ctx.Err() != nil {
		return RemoveCancelled
	}
	if errors.Is(probe, lockfile.ErrBusy) {
		return RemoveBusy
	}
	return RemoveFailed
}

func removeUnregistered(ctx context.Context, cell *localcell.Cell, root string, s *removeService) error {
	exists, err := removeHasDescriptor(root)
	if err != nil || exists != (s.descriptor.Adapter != "") {
		return RemoveFailed
	}
	d := s.descriptor
	if exists {
		d, err = cell.ServiceDescriptor()
		if err != nil || d.Adapter != s.descriptor.Adapter {
			return RemoveFailed
		}
	}
	return s.checkUnit(ctx, root, d, true)
}

// Ask the manager and independently check the recorded locations, including
// at the last inspection under the removal locks.
func (s *removeService) checkUnit(ctx context.Context, root string, d localcell.ServiceDescriptor, recheck bool) error {
	probeOnly := d.Adapter == "" || d.Adapter == "foreground"
	if probeOnly {
		record, err := readRegistration(root, s.id)
		if err != nil || s.record != (unitPaths{}) && record != s.record {
			return RemoveServiceConflict
		}
		if record == (unitPaths{}) {
			return nil
		}
		// Without managed intent we can only prove absence. Use the pinned
		// ID to query the label and a directory as the non-executable host.
		// Never accept ownership, repair or unregister via this probe.
		d = localcell.ServiceDescriptor{InstallationID: s.id, Root: root, UID: strconv.Itoa(os.Geteuid()),
			Adapter: "systemd-user", Runtime: "local", Scope: "user",
			Payload: localcell.ServicePayload{Host: root, Generation: "unknown"}}
	}
	if s.adapter == nil {
		s.adapter = removeAdapter()
	}
	obs, inspectErr := s.adapter.Inspect(ctx, d)
	if ctx.Err() != nil {
		return RemoveCancelled
	}
	record, err := readRegistration(root, s.id)
	if err != nil || s.record != (unitPaths{}) && record != s.record {
		return RemoveServiceConflict
	}
	s.record = record
	// Only report evidence from the accepted inspection. Cancellation and
	// a changed registration record take precedence over its diagnostics.
	s.advice = localcell.ServiceDirectoryFailure(inspectErr)
	absent := record.absent()
	// Under the removal locks, a unit that may exist is classified before
	// any generic error: by a reachable manager as a conflict, without one as
	// an unavailable manager. Remove still reports failed after a possible change.
	reported := obs.Available && (obs.Registered || errors.Is(inspectErr, localcell.ErrServiceOwnershipConflict))
	if recheck && (reported || !absent) {
		if !reported && errors.Is(inspectErr, localcell.ErrServiceManagerUnavailable) {
			return RemoveManagerUnavailable
		}
		return RemoveServiceConflict
	}
	if errors.Is(inspectErr, localcell.ErrServiceManagerUnavailable) && (!recheck || s.offline) {
		s.offline = true
		if obs.Registered || !absent || !removeUnitAbsent(d) {
			return RemoveManagerUnavailable
		}
		return nil
	}
	if inspectErr != nil {
		// Losing a previously reachable manager must still fail closed.
		if recheck {
			return RemoveFailed
		}
		return RemoveServiceConflict
	}
	if obs.Registered {
		if recheck || probeOnly || !obs.Owned {
			return RemoveServiceConflict
		}
		s.registered = true
	} else if !absent {
		return RemoveServiceConflict
	}
	return nil
}
