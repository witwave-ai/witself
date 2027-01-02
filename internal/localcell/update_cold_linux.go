package localcell

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const (
	errUpdateColdHold        fixedCause = "localcell: update source exclusion is not held"
	errUpdateColdChanged     fixedCause = "localcell: stopped update source changed"
	errUpdateColdMaintenance fixedCause = "localcell: update source maintenance fence differs"
)

type updateColdPairHold interface {
	RevalidatePair(context.Context, string) error
}

type updateColdHostSession interface {
	RevalidateHostSession(context.Context, string) error
}

type updateColdSource struct {
	cell           *Cell
	hold           updateColdPairHold
	installationID string
	hostSession    updateColdHostSession
}

type updateColdObservation struct {
	source   updateColdSource
	host     updateHostLeaseState
	pg       updateColdPG
	launches [3]ProcessRecord
}

// A witness combines the stopped-source reread with the clear launch barrier.
type updateColdWitness struct {
	initial updateColdObservation
	barrier updateBarrierRecord
	plan    *updateCopyPlan
}

func (s updateColdSource) checkUpdateColdHolds(ctx context.Context) error {
	if s.cell == nil || missingUpdateColdHold(s.hold) || missingUpdateColdHold(s.hostSession) || s.installationID == "" {
		return errUpdateColdHold
	}
	operation := updateOperation(ctx)
	pairErr := s.hold.RevalidatePair(operation, s.cell.cfg.Root)
	hostErr := s.hostSession.RevalidateHostSession(operation, s.cell.cfg.Root)
	if err := operation.Err(); err != nil {
		return errors.Join(errUpdateColdHold, err)
	}
	if pairErr != nil || hostErr != nil {
		return errUpdateColdHold
	}
	return ctx.Err()
}

func missingUpdateColdHold(hold any) bool {
	if hold == nil {
		return true
	}
	value := reflect.ValueOf(hold)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Map, reflect.Pointer, reflect.Slice:
		return value.IsNil()
	}
	return false
}

func (s updateColdSource) observeUpdateCold(ctx context.Context, expected *maintenanceFence) (updateColdObservation, error) {
	return s.observeUpdateColdWithPrior(ctx, expected, updateColdPG{}, true)
}

func (s updateColdSource) observeUpdateDisposalSource(ctx context.Context, fence *maintenanceFence, prior updateColdPG) (updateColdPG, error) {
	o, err := s.observeUpdateColdWithPrior(ctx, fence, prior, false)
	return o.pg, err
}

func (s updateColdSource) observeUpdateColdWithPrior(ctx context.Context, expected *maintenanceFence, prior updateColdPG, checkService bool) (updateColdObservation, error) {
	if err := s.checkUpdateColdHolds(ctx); err != nil {
		return updateColdObservation{}, err
	}
	if matches, err := s.updateColdFenceMatches(ctx, expected); err != nil || !matches {
		return updateColdObservation{}, errUpdateColdMaintenance
	}
	return s.observeUpdateColdData(ctx, checkService, prior)
}

func (s updateColdSource) updateColdFenceMatches(ctx context.Context, expected *maintenanceFence) (bool, error) {
	fence, err := s.cell.readMaintenanceFenceWith(func(path string, dst any) error { return readUpdateColdRecord(ctx, path, dst) })
	return err == nil && (fence == nil) == (expected == nil) && (expected == nil ||
		fence.Generation == expected.Generation && fence.OperationID == expected.OperationID && fence.Since.Equal(expected.Since)), err
}

func (s updateColdSource) observeUpdateColdData(ctx context.Context, checkService bool, prior updateColdPG) (updateColdObservation, error) {
	var launches [3]ProcessRecord
	host, err := s.cell.observeUpdateStoppedProcesses(ctx, s.installationID, updateColdProcessIdentity, &launches)
	if err == nil && checkService {
		err = s.cell.observeUpdateService(ctx, s.installationID)
	}
	if err != nil {
		return updateColdObservation{}, err
	}
	var pg updateColdPG
	if prior.control == (updateColdControl{}) {
		pg, err = s.cell.readUpdateColdPG(ctx)
	} else {
		pg, err = s.cell.readUpdateColdPGTree(ctx, syscall.Fstat, false, &prior.control)
	}
	if err != nil {
		return updateColdObservation{}, err
	}
	if prior.directory != 0 && pg.tree != prior.tree {
		return updateColdObservation{}, errUpdateColdChanged
	}
	if err := s.checkUpdateColdHolds(ctx); err != nil {
		return updateColdObservation{}, err
	}
	return updateColdObservation{source: s, host: host, pg: pg, launches: launches}, nil
}

func (o updateColdObservation) syncUpdateCold(ctx context.Context, bootStampedSource bool) (updateColdWitness, error) {
	if err := o.source.checkUpdateColdHolds(ctx); err != nil {
		return updateColdWitness{}, err
	}
	return o.syncUpdateColdWith(ctx, o.source.cell.processSurvey(processCensusProc{}), serviceBootID, bootStampedSource)
}

func (o updateColdObservation) syncUpdateColdWith(ctx context.Context, survey *processSurvey, readBoot func() (string, error), bootStampedSource bool) (updateColdWitness, error) {
	if err := o.source.admitUpdateSource(ctx); err != nil {
		return updateColdWitness{}, err
	}
	barrier, err := o.proveUpdateBarrier(ctx, survey, readBoot, bootStampedSource)
	if err != nil {
		return updateColdWitness{}, err
	}
	if barrier.answer != updateBarrierCensus && barrier.answer != updateBarrierEarlierBoot {
		return updateColdWitness{}, barrier.reason
	}
	if err := o.pg.syncUpdateColdPG(ctx); err != nil {
		return updateColdWitness{}, err
	}
	plan, planErr := planUpdateCopy(ctx, o.source.cell, o.source.installationID)
	if err := o.recheckUpdateCold(ctx, nil, true); err != nil {
		return updateColdWitness{}, err
	}
	if planErr != nil {
		return updateColdWitness{}, planErr
	}
	return updateColdWitness{initial: o, barrier: barrier.record, plan: plan}, nil
}

// Admission is for a fresh update, before committing to its publication.
func (s updateColdSource) admitUpdateSource(ctx context.Context) error {
	const refusal = errUpdateManifestMember
	f, err := openRegularBy(ctx, openUpdateColdReader, privateUpdateLockFile, s.cell.path("manifest.json"), refusal, refusal, refusal)
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(io.LimitReader(f, updateStoreMaxBytes+1))
	closeErr := f.Close()
	var m Manifest
	if err != nil || closeErr != nil || len(raw) > updateStoreMaxBytes || json.Unmarshal(raw, &m) != nil {
		return refusal
	}
	// Check whether publication can preserve this source manifest. The
	// actual target tuple is checked when it becomes available.
	current := update.ManifestTuple{
		PostgreSQLVersion: m.PostgreSQLVersion, ServerVersion: m.ServerVersion, WorkerVersion: m.WorkerVersion,
		LastVerifiedSchemaVersion: m.LastVerifiedSchemaVersion,
	}
	if _, err := updateManifestBytes(raw, current); err != nil {
		return err
	}
	if err := s.cell.checkpointCustody(ctx, &m); err != nil {
		return err
	}
	room := s.cell.checkpointRoom(ctx)
	incomplete := errors.Is(room, errCheckpointIncomplete)
	if !incomplete && !errors.Is(room, errCheckpointLimit) {
		return room
	}
	// Name what stands in the way: the first incomplete checkpoint, or the
	// oldest of too many complete ones. Without a name the refusal stays.
	summaries, _, err := s.cell.listCheckpoints(ctx)
	blocking := -1
	for i, summary := range summaries {
		if summary.Complete != incomplete && (blocking < 0 || summary.CreatedAt.Before(summaries[blocking].CreatedAt)) {
			blocking = i
		}
	}
	if err != nil || blocking < 0 {
		return room
	}
	return &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonCellDiffers, Object: summaries[blocking].ID, Cause: room}
}

func (o updateColdObservation) recheckUpdateCold(ctx context.Context, fence *maintenanceFence, checkService bool) error {
	examined, err := o.source.observeUpdateColdWithPrior(ctx, fence, updateColdPG{}, checkService)
	if err == nil && (examined.host != o.host || examined.pg != o.pg || examined.launches != o.launches) {
		return errUpdateColdChanged
	}
	return err
}

func (w updateColdWitness) checkUpdateColdAfterCopy(ctx context.Context, fence maintenanceFence) error {
	return w.initial.recheckUpdateCold(ctx, &fence, true)
}

func (w updateColdWitness) checkUpdateColdBeforeActivation(ctx context.Context, fence maintenanceFence) error {
	return w.initial.recheckUpdateCold(ctx, &fence, true)
}

// A new holder reads the durable barrier and rebuilds the original plan from
// the still-cold source. It never re-admits its own authorized candidate.
func (s updateStore) rebuildUpdateCopyPlan(ctx context.Context, key updateTxnKey) (updateColdWitness, error) {
	var witness updateColdWitness
	if s.cold == nil {
		return witness, errUpdateColdChanged
	}
	if s.withUpdateOperation(ctx, key, func(parent *os.File, prep updatePreparation) error {
		cold, err := s.cold.observeUpdateColdWithPrior(ctx, &prep.Fence, updateColdPG{}, false)
		boot, bootErr := serviceBootID()
		if err != nil || bootErr != nil || recoverUpdateBarrier(prep.Barrier, updateBarrierObservation{
			installationID: key.installation, bootID: boot, pg: cold.pg, excluded: true,
		}) == updateBarrierUnknown {
			return errUpdateColdChanged
		}
		plan, err := planUpdateCopy(ctx, s.cell, key.installation)
		if err != nil || cold.recheckUpdateCold(ctx, &prep.Fence, false) != nil || !s.checkUpdateStore(ctx) ||
			!updateCopyNamed(s.hold.directories[0], "journal/updates/"+key.operation, parent, true) {
			return errUpdateColdChanged
		}
		witness = updateColdWitness{initial: cold, barrier: prep.Barrier, plan: plan}
		return nil
	}) != nil {
		return witness, errUpdateColdChanged
	}
	return witness, nil
}

type updateColdSwitchState uint8

const (
	updateColdSwitchLost updateColdSwitchState = iota
	updateColdSwitchChanged
	updateColdSwitchUnchanged
)

// A restarted holder can pass nil for prior. The durable source evidence is
// required either way, and the started candidate's PGDATA is never consulted.
func (s updateStore) checkUpdateColdBeforeSwitch(ctx context.Context, key updateTxnKey, prior *updateColdWitness, priorDescriptor string) (state updateColdSwitchState) {
	if s.cold == nil {
		return updateColdSwitchLost
	}
	_ = s.withUpdateOperation(ctx, key, func(parent *os.File, prep updatePreparation) error {
		cold, err := s.cold.observeUpdateColdData(ctx, false, updateColdPG{})
		if err != nil || cold.pg.updateColdDurableDigest() != prep.SourceInventory ||
			prior != nil && (prior.barrier != prep.Barrier || cold.pg != prior.initial.pg ||
				cold.host != prior.initial.host || cold.launches != prior.initial.launches) {
			return errUpdateColdChanged
		}
		stored, plan, err := s.readUpdatePreparationSet(ctx, s.cell.path("journal", "updates", key.operation))
		if err != nil || !reflect.DeepEqual(stored, prep) || priorDescriptor != plan.PriorDescriptor {
			return errUpdateColdChanged
		}
		live := updateCopySession{ctx: ctx, dir: s.hold.directories[0]}
		copied := updateCopySession{ctx: ctx, key: key, prep: prep, witness: updateColdWitness{initial: cold, barrier: prep.Barrier}}
		copied.dir, err = copied.openDirectory(parent, updateCopyDirectory)
		if err != nil {
			return errUpdateColdChanged
		}
		defer func() { _ = copied.dir.Close() }()
		inventory, err := copied.readWitnessedCopy()
		if err != nil {
			return errUpdateColdChanged
		}
		manifest, manifestErr := live.readCopyMember("manifest.json", updateStoreMaxBytes, nil)
		copyManifest, copyErr := copied.readCopyManifest(inventory)
		descriptor, descriptorErr := live.readCopyMember("service/descriptor.json", updateStoreMaxBytes, nil)
		fenceMatches, fenceErr := s.cold.updateColdFenceMatches(ctx, &prep.Fence)
		serviceErr := s.cell.observeUpdateService(ctx, key.installation)
		sameDescriptor := descriptorErr == nil && update.Digest(descriptor) == plan.PriorDescriptor ||
			descriptorErr == os.ErrNotExist && plan.PriorDescriptor == updatePlanNoPriorDescriptor
		if manifestErr != nil || copyErr != nil || fenceErr != nil || descriptorErr != nil && descriptorErr != os.ErrNotExist ||
			sameDescriptor && serviceErr == errUpdateServiceUnverified ||
			!updateCopyNamed(parent, updateCopyDirectory, copied.dir, true) ||
			!updateCopyNamed(s.hold.directories[0], "journal/updates/"+key.operation, parent, true) || !s.checkUpdateStore(ctx) {
			return errUpdateColdChanged
		}
		state = updateColdSwitchChanged
		if fenceMatches && serviceErr == nil && sameDescriptor && bytes.Equal(manifest, copyManifest) {
			state = updateColdSwitchUnchanged
		}
		return nil
	})
	return state
}

type updateHostLeaseState uint8

const (
	updateHostLeaseUnproven updateHostLeaseState = iota
	updateHostLeaseAbsent
	updateHostLeaseStale
)

const (
	errUpdateHostUnproven      fixedCause = "localcell: update host is unverified"
	errUpdateProcessUnproven   fixedCause = "localcell: update component identity is unverified"
	errUpdateProcessAlive      fixedCause = "localcell: update component is still live"
	errUpdateProcessPending    fixedCause = "localcell: update component launch is pending"
	errUpdateServiceUnverified fixedCause = "localcell: update service state is unverified"
	errUpdateServiceFault      fixedCause = "localcell: update service has a fault"
	errUpdateServiceCircuit    fixedCause = "localcell: update service circuit is open"
	errUpdateServiceMaint      fixedCause = "localcell: update service is in maintenance"
	errUpdateServiceTransition fixedCause = "localcell: update service transition is present or unreadable"
)

func openUpdateColdReader(ctx context.Context, path string) (*os.File, error) {
	return waitOutLease(ctx, path, os.Lstat, func() (*os.File, error) {
		return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOATIME, 0)
	})
}

func readUpdateColdRecord(ctx context.Context, path string, dst any) error {
	const refusal = errUpdateServiceUnverified
	f, err := openRegularBy(ctx, openUpdateColdReader, privateUpdateLockFile, path, refusal, refusal, refusal)
	if err != nil {
		return err
	}
	if _, fence := dst.(*maintenanceFence); fence {
		defer func() { _ = f.Close() }()
		return decodeMaintenanceFence(f, dst)
	}
	return decodeUpdateLocalRecord(f, dst, refusal)
}

func (c *Cell) observeUpdateStopped(ctx context.Context, installationID string, inspect func(int) (string, bool, error), launches *[3]ProcessRecord) (updateHostLeaseState, error) {
	host, err := c.observeUpdateStoppedProcesses(ctx, installationID, inspect, launches)
	if err == nil {
		err = c.observeUpdateService(ctx, installationID)
	}
	return host, err
}

func (c *Cell) observeUpdateStoppedProcesses(ctx context.Context, installationID string, inspect func(int) (string, bool, error), launches *[3]ProcessRecord) (updateHostLeaseState, error) {
	if _, err := updateLockDirectory(c.path("service")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return updateHostLeaseUnproven, errUpdateHostUnproven
	}
	host := updateHostLeaseStale
	var lease serviceLeaseIdentity
	switch err := readUpdateColdRecord(ctx, c.path("service", "lease.json"), &lease); {
	case errors.Is(err, os.ErrNotExist):
		host = updateHostLeaseAbsent
	case err != nil || lease.Version != 1 || lease.InstallationID != installationID || lease.Owner != strconv.Itoa(os.Geteuid()) || lease.BootID == "":
		return updateHostLeaseUnproven, errUpdateHostUnproven
	default: // Only this installation's own lease says whether its host lives.
		if err := updateProcessDeparture(lease.PID, lease.StartIdentity, lease.BootID, inspect); errors.Is(err, errUpdateProcessAlive) {
			return updateHostLeaseUnproven, err
		} else if err != nil {
			return updateHostLeaseUnproven, errUpdateHostUnproven
		}
	}
	run, err := updateLockDirectory(c.path("run"))
	if err != nil {
		return host, errUpdateProcessUnproven
	}
	for i, component := range [...]string{"postgres", "server", "worker"} {
		var record ProcessRecord
		switch err := readUpdateColdRecord(ctx, c.path("run", component+".json"), &record); {
		case errors.Is(err, os.ErrNotExist):
			continue
		case err != nil || record.Root != c.cfg.Root || record.Component != component ||
			record.InstallationID != "" && record.InstallationID != installationID:
			return host, errUpdateProcessUnproven
		case record.LaunchPending:
			return host, errUpdateProcessPending
		}
		if err := updateProcessDeparture(record.PID, record.StartTime, record.BootID, inspect); err != nil {
			return host, err
		}
		launches[i] = record
	}
	if current, err := updateLockDirectory(c.path("run")); err != nil || !os.SameFile(run, current) {
		return host, errUpdateProcessUnproven
	}
	return host, nil
}

func updateProcessDeparture(pid int, start, boot string, inspect func(int) (string, bool, error)) error {
	validBirth := regexp.MustCompile(`^linux:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}:[1-9][0-9]*$`)
	recorded := linuxRecordBoot(start)
	if pid <= 1 || recorded == "" || !validBirth.MatchString(start) || (boot != "" && boot != recorded) {
		return errUpdateProcessUnproven
	}
	found, live, err := inspect(pid)
	switch {
	case err != nil || (live && !validBirth.MatchString(found)):
		return errUpdateProcessUnproven
	case live && found == start:
		return errUpdateProcessAlive
	}
	return nil
}

func updateColdProcessIdentity(pid int) (string, bool, error) {
	id, alive, err := processIdentity(pid)
	if err == nil && !alive && !confirmUpdateDeparture(pid) {
		err = errUpdateProcessUnproven
	}
	return id, alive, err
}

// A hidden procfs entry can also look absent. A pidfd confirms departure
// through the kernel without sending a signal, including for a zombie.
func confirmUpdateDeparture(pid int) bool {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return errors.Is(err, unix.ESRCH)
	}
	defer func() { _ = unix.Close(fd) }()
	events := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	_, err = pollUpdateNow(events)
	return err == nil && events[0].Revents&unix.POLLIN != 0
}

// pollUpdateNow never waits. The kernel may answer EINTR even then, when a
// signal is pending for this thread, and that says nothing about the handle.
func pollUpdateNow(fds []unix.PollFd) (int, error) {
	for {
		if n, err := unix.Poll(fds, 0); err != unix.EINTR {
			return n, err
		}
	}
}

func (c *Cell) observeUpdateService(ctx context.Context, installationID string) error {
	if _, err := os.Lstat(c.path("service", "transition.json")); !errors.Is(err, os.ErrNotExist) {
		return errUpdateServiceTransition
	}
	var d ServiceDescriptor
	switch err := readUpdateColdRecord(ctx, c.path("service", "descriptor.json"), &d); {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil || validateServiceDescriptor(d) != nil || d.Root != c.cfg.Root || d.InstallationID != installationID:
		return errUpdateServiceUnverified
	case d.Faulted:
		return errUpdateServiceFault
	case d.DesiredState == "maintenance":
		return errUpdateServiceMaint
	}
	var record supervisorRecord
	switch err := readUpdateColdRecord(ctx, c.path("service", "supervisor.json"), &record); {
	case (err != nil && !errors.Is(err, os.ErrNotExist)) || !validSupervisorRecord(record):
		return errUpdateServiceUnverified
	case serviceFaulted(d, record):
		return errUpdateServiceCircuit
	}
	return nil
}

const (
	errUpdatePGLayout   fixedCause = "localcell: update PGDATA layout is unsupported"
	errUpdatePGPID      fixedCause = "localcell: update postmaster.pid is present or unreadable"
	errUpdatePGVersion  fixedCause = "localcell: update PGDATA version is not 16"
	errUpdatePGPrepared fixedCause = "localcell: update pg_twophase is not empty"
	errUpdatePGConfig   fixedCause = "localcell: update PostgreSQL configuration is unsupported"
	errUpdatePGSync     fixedCause = "localcell: update PGDATA sync failed"
)

type updateColdPG struct {
	root                           string
	directory                      uint64
	tree, inventory, controlDigest [sha256.Size]byte
	control                        updateColdControl
	startup                        updatePGInventory
}

// This inventory reads metadata for relations. The copy hashes their contents,
// and its inventory verifies the retained source after the switch.
func (p updateColdPG) updateColdDurableDigest() string {
	c := p.control
	evidence := fmt.Appendf(nil, "witself-localcell-update-cold-v2\n%x\n%q %q %q %q %q\n",
		p.inventory, c.version, c.catalog, c.system, c.state, c.checkpoint)
	return fmt.Sprintf("%x", sha256.Sum256(evidence))
}

// Visit the root first and flush children before their parent. Openat2 also
// excludes bind mounts, symlink ancestors and escaping the opened cell root.
func walkUpdateColdPG(ctx context.Context, root string, statFile func(int, *syscall.Stat_t) error, visit func(*os.File, *syscall.Stat_t) error, flush func(*os.File) error) error {
	held, err := openUpdateColdReader(ctx, root)
	if err != nil {
		return errUpdatePGLayout
	}
	defer func() { _ = held.Close() }()
	err = walkUpdateTree(ctx, held, "pg", "pg", func(f *os.File, _ unix.Stat_t) error {
		var stat syscall.Stat_t
		if statFile(int(f.Fd()), &stat) != nil || stat.Uid != uint32(os.Geteuid()) ||
			(stat.Mode != syscall.S_IFDIR|0o700 && (stat.Mode != syscall.S_IFREG|0o600 || stat.Nlink != 1)) {
			return errUpdatePGLayout
		}
		if stat.Mode&syscall.S_IFMT == syscall.S_IFDIR && (f.Name() == "pg/pg_twophase" || f.Name() == "pg/pg_tblspc") {
			if names, err := f.Readdirnames(1); len(names) != 0 || err != io.EOF {
				if f.Name() == "pg/pg_twophase" && len(names) != 0 {
					return errUpdatePGPrepared
				}
				return errUpdatePGLayout
			}
		}
		return visit(f, &stat)
	}, func(f *os.File, _ unix.Stat_t) error {
		if flush != nil && flush(f) != nil {
			return errUpdatePGSync
		}
		return nil
	})
	if err == errUpdateLandDirectory || err == errUpdateLandIdentity {
		return errUpdatePGLayout
	}
	return err
}

func (p updateColdPG) syncUpdateColdPG(ctx context.Context) error {
	return walkUpdateColdPG(ctx, p.root, syscall.Fstat, func(f *os.File, stat *syscall.Stat_t) error {
		if f.Name() == "pg" && stat.Ino != p.directory {
			return errUpdateColdChanged
		}
		return nil
	}, syncFile)
}

func (c *Cell) readUpdateColdPG(ctx context.Context) (updateColdPG, error) {
	return c.readUpdateColdPGWithStat(ctx, syscall.Fstat)
}

func (c *Cell) verifyUpdateTicketCold(ctx context.Context, copyDir, candidate *os.File, inventory checkpointInventory, system string) error {
	cfg := c.cfg
	cfg.Root = "/proc/self/fd/" + strconv.FormatUint(uint64(copyDir.Fd()), 10) + "/."
	pg, err := (&Cell{cfg: cfg}).readUpdateColdPG(ctx)
	var stat syscall.Stat_t
	if err != nil || pg.control.system != system || syscall.Fstat(int(candidate.Fd()), &stat) != nil ||
		pg.directory != stat.Ino || !updateCopyNamed(copyDir, "pg", candidate, true) {
		return errUpdateTicketCandidate
	}
	reader := updateCopySession{ctx: ctx, dir: candidate}
	for _, name := range [...]string{updatePGMain, "postgresql.auto.conf", updatePGHBA, updatePGIdent} {
		data, err := reader.readCopyMember(name, drillConfigMax, nil)
		if err != nil && err != os.ErrNotExist || !updatePGInventoryMatches(inventory, name, data) {
			return errUpdateTicketCandidate
		}
	}
	return nil
}

func (c *Cell) readUpdateColdPGWithStat(ctx context.Context, statFile func(int, *syscall.Stat_t) error) (updateColdPG, error) {
	return c.readUpdateColdPGTree(ctx, statFile, false, nil)
}

// The private launch consumes settings from exactly the already witnessed source.
func (w updateColdWitness) measureUpdatePGSource(ctx context.Context) (updatePGInventory, error) {
	source := w.initial.source
	if err := source.checkUpdateColdHolds(ctx); err != nil {
		return updatePGInventory{}, err
	}
	pg, err := source.cell.readUpdateColdPGTree(ctx, syscall.Fstat, true, nil)
	if err != nil {
		return updatePGInventory{}, err
	}
	startup := pg.startup
	pg.startup = updatePGInventory{}
	if pg != w.initial.pg {
		return updatePGInventory{}, errUpdateColdChanged
	}
	if startup.walSegmentBytes == 0 {
		return updatePGInventory{}, errUpdatePGControl
	}
	if err := source.checkUpdateColdHolds(ctx); err != nil {
		return updatePGInventory{}, err
	}
	return startup, nil
}

func (c *Cell) readUpdateColdPGTree(ctx context.Context, statFile func(int, *syscall.Stat_t) error, measureSettings bool, witnessed *updateColdControl) (updateColdPG, error) {
	p := updateColdPG{root: c.cfg.Root}
	if _, err := os.Lstat(c.path("pg", "postmaster.pid")); !errors.Is(err, os.ErrNotExist) {
		return p, errUpdatePGPID
	}
	if !filepath.IsAbs(c.cfg.Binaries.PostgresDir) {
		return p, errUpdatePGLayout
	}
	if witnessed != nil && witnessed.state != "shut down" {
		return p, errUpdatePGControl
	}
	// Exact bytes of the tools' inputs, read without access-time updates.
	inputs := map[string][]byte{"postgresql.auto.conf": nil}
	// Values give the required object type (directory or file).
	needed := map[string]bool{
		"pg": true, "pg/pg_twophase": true, "pg/pg_tblspc": true,
		"pg/PG_VERSION": false, "pg/global/pg_control": false,
		"pg/postgresql.conf": false, "pg/pg_hba.conf": false, "pg/pg_ident.conf": false,
	}
	tree, inventory := sha256.New(), sha256.New()
	err := walkUpdateColdPG(ctx, p.root, statFile, func(f *os.File, stat *syscall.Stat_t) error {
		name := f.Name()
		if !utf8.ValidString(name) || strings.HasPrefix(filepath.Base(name), ".pending-") || strings.Count(name, "/") == 1 && drillStartupLeaf(filepath.Base(name)) != "" {
			return errUpdatePGLayout
		}
		_, _ = fmt.Fprintf(tree, "%q %d %d %d %d %v %v\n", name, stat.Dev, stat.Ino, stat.Mode, stat.Size, stat.Mtim, stat.Ctim)
		_, _ = fmt.Fprintf(inventory, "%q %d %d %d %d\n", name, stat.Mode, stat.Size, stat.Mtim.Sec, stat.Mtim.Nsec)
		directory, required := needed[name]
		delete(needed, name)
		if name == "pg" {
			p.directory = stat.Ino
		}
		automatic := name == "pg/postgresql.auto.conf"
		if (required || automatic) && directory != (stat.Mode&syscall.S_IFMT == syscall.S_IFDIR) {
			return errUpdatePGLayout
		}
		if directory || !required && !automatic {
			return nil
		}
		data, err := io.ReadAll(io.LimitReader(f, drillConfigMax+1))
		if err != nil || len(data) > drillConfigMax {
			return errUpdatePGConfig
		}
		digest := sha256.Sum256(data)
		switch {
		case name == "pg/PG_VERSION" && strings.TrimSuffix(string(data), "\n") != "16":
			return errUpdatePGVersion
		case name == "pg/global/pg_control" && len(data) != 8192:
			return errUpdatePGControl
		case name == "pg/global/pg_control":
			p.controlDigest = digest
		case (name == "pg/postgresql.conf" || automatic) && !updateColdConfigAllowed(data, automatic):
			return errUpdatePGConfig
		}
		_, _ = tree.Write(digest[:])
		_, _ = inventory.Write(digest[:])
		if witnessed == nil {
			inputs[strings.TrimPrefix(name, "pg/")] = data
		}
		return nil
	}, nil)
	if err != nil {
		return p, err
	}
	if len(needed) != 0 {
		return p, errUpdatePGLayout
	}
	copy(p.tree[:], tree.Sum(nil))
	copy(p.inventory[:], inventory.Sum(nil))
	if witnessed != nil {
		// The caller compares the digest containing this tuple and the raw
		// control-file hash to its durable, admitted value.
		p.control = *witnessed
		return p, nil
	}
	// The packaged tools can touch atime, so they read a private projection of
	// the location-independent inputs. A kill can leave it behind, so it is made
	// only now. It stands in /tmp itself, because TMPDIR can be relative, missing
	// or inside the cell.
	dir, err := os.MkdirTemp("/tmp", "witself-cold-")
	if err != nil {
		return p, errUpdatePGLayout
	}
	defer func() {
		for _, name := range []string{"global/pg_control", "global", "PG_VERSION", "postgresql.conf",
			"postgresql.auto.conf", "pg_hba.conf", "pg_ident.conf", "."} {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}()
	if os.Mkdir(filepath.Join(dir, "global"), 0o700) != nil {
		return p, errUpdatePGLayout
	}
	for name, data := range inputs {
		if os.WriteFile(filepath.Join(dir, name), data, 0o600) != nil {
			return p, errUpdatePGLayout
		}
	}
	p.control, err = (updateColdProbe{c}).measureUpdateColdPostgres(ctx, dir)
	if err == nil && measureSettings {
		var control pgControlData
		control, p.startup, err = c.readUpdatePGControl(ctx, dir)
		if err == nil && control != (pgControlData{p.control.version, p.control.catalog, p.control.system, p.control.state, p.control.checkpoint}) {
			return p, errUpdatePGControl
		}
	}
	return p, err
}

// pg_controldata reports the lower bounds recorded in WAL as well as the
// cluster identity and state. It does not load PostgreSQL configuration.
func (c *Cell) readUpdatePGControl(ctx context.Context, dir string) (pgControlData, updatePGInventory, error) {
	bin := c.cfg.Binaries.PostgresDir
	if !filepath.IsAbs(bin) {
		return pgControlData{}, updatePGInventory{}, errUpdatePGControl
	}
	controlCtx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	cmd := exec.CommandContext(controlCtx, filepath.Join(bin, "pg_controldata"), "-D", dir)
	cmd.Dir, cmd.Env = dir, []string{"LC_ALL=C", "LANG=C"}
	var output checkpointControlOutput
	cmd.Stdout, cmd.Stderr = &output, &output
	if cmd.Run() != nil {
		return pgControlData{}, updatePGInventory{}, errUpdatePGControl
	}
	control, err := parseCheckpointControl(output.data)
	if err != nil {
		return pgControlData{}, updatePGInventory{}, errUpdatePGControl
	}
	raw := string(output.data)
	settings, err := parseUpdatePGSettings(raw)
	return control, updatePGInventory{control.SystemIdentifier, settings, parseUpdateWALSegmentBytes(raw)}, err
}

// Zero means the PostgreSQL 16 segment size is unproved.
func parseUpdateWALSegmentBytes(control string) uint64 {
	const field = "\nBytes per WAL segment:"
	_, remaining, _ := strings.Cut("\n"+control, field)
	value, _, _ := strings.Cut(remaining, "\n")
	value = strings.TrimSpace(value)
	size, err := strconv.ParseUint(value, 10, 32)
	if err != nil || size < 1<<20 || size > 1<<30 || size&(size-1) != 0 || strconv.FormatUint(size, 10) != value || strings.Contains(remaining, field) {
		return 0
	}
	return size
}

func parseUpdatePGSettings(control string) (updatePGSettings, error) {
	keys := [...]string{"max_connections setting", "max_worker_processes setting", "max_wal_senders setting",
		"max_prepared_xacts setting", "max_locks_per_xact setting"}
	var values [len(keys)]int
	var seen [len(keys)]bool
	for line := range strings.SplitSeq(control, "\n") {
		key, value, _ := strings.Cut(line, ":")
		i := slices.Index(keys[:], key)
		if i < 0 {
			continue
		}
		value = strings.TrimSpace(value)
		number, err := strconv.ParseInt(value, 10, 32)
		if seen[i] || err != nil || number < 0 || strconv.FormatInt(number, 10) != value {
			return updatePGSettings{}, errUpdatePGSetting
		}
		seen[i], values[i] = true, int(number)
	}
	if slices.Contains(seen[:], false) || values[0] == 0 || values[4] == 0 {
		return updatePGSettings{}, errUpdatePGSetting
	}
	return updatePGSettings{connections: values[0], workers: values[1], walSenders: values[2], prepared: values[3], locks: values[4]}, nil
}

func updateColdConfigAllowed(data []byte, automatic bool) bool {
	if automatic {
		return updatePGAutomaticAllowed(data)
	}
	prepared := regexp.MustCompile(`(?im)^[ \t]*max_prepared_transactions[ \t]*=[ \t]*([0-9]+|'[0-9]+')[ \t]*(#[^\r\n]*)?\r?$`)
	return drillOldConfig(prepared.ReplaceAll(data, nil), false) == ""
}
