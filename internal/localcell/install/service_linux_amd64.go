package install

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/hostentry"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"golang.org/x/sys/unix"
)

// Start replaces this process with the admitted service host.
func Start(ctx context.Context, root string) (ServiceResult, error) {
	s := serviceLaunch{serviceCalls: serviceDefaults()}
	return s.launchResult(ctx, false, s.start(ctx, root))
}

// Register enables the installed generation for this login and confirms health.
func Register(ctx context.Context, root string) (ServiceResult, error) {
	return serviceDefaults().run(ctx, root, true)
}

// All external observations and the process handoff are local to one call.
type serviceCalls struct {
	status     func(context.Context, string) (StatusResult, error)
	prepare    func(context.Context, string, string) error
	manager    func() localcell.ServiceAdapter
	activation func(string, string) (trust.RegistrationActivation, error)
	control    func(*localcell.Cell, context.Context, string) (localcell.ServiceStatus, error)
	mainPID    func(context.Context, string) int
	peer       func(context.Context, string) int
	timeout    func(context.Context, time.Duration) (context.Context, context.CancelFunc)
	pause      func(context.Context, time.Duration)
	exec       func(string, []string, []string) error
	closeRange func(uint, uint, uint) error
	// update finishes or aborts one open update. nil leaves an open update alone.
	update func(ctx context.Context, root, installationID string) (updateEnd, error)
}

func serviceDefaults() serviceCalls {
	return serviceCalls{
		// Registration confirms the host through the manager and control socket.
		status: func(ctx context.Context, root string) (StatusResult, error) {
			return installationStatus(ctx, root, false)
		},
		prepare: hostentry.Prepare, manager: localcell.NewServiceAdapter, activation: trust.ReadRegistrationActivation,
		control: (*localcell.Cell).Control, mainPID: unitPID, peer: socketPeer,
		timeout: context.WithTimeout, exec: syscall.Exec, closeRange: unix.CloseRange,
		pause: func(ctx context.Context, d time.Duration) {
			select {
			case <-ctx.Done():
			case <-time.After(d):
			}
		},
	}
}

type serviceLaunch struct {
	serviceCalls
	root       string
	cell       *localcell.Cell
	adapter    localcell.ServiceAdapter
	result     ServiceResult
	stops      chan os.Signal
	applied    bool
	lockPauses int
	updateEnd  *updateEnd // nil until the recovery of an update has given its end.
}

func (calls serviceCalls) run(ctx context.Context, path string, register bool) (ServiceResult, error) {
	s := serviceLaunch{serviceCalls: calls}
	return s.launchResult(ctx, register, s.launch(ctx, path, register))
}

func (s *serviceLaunch) start(ctx context.Context, path string) error {
	// Keep a stop even if the command's NotifyContext receiver has not run.
	s.stops = make(chan os.Signal, 1)
	s.keepStops()
	defer signal.Stop(s.stops)
	return s.launch(ctx, path, false)
}

func (s *serviceLaunch) keepStops() {
	if s.stops != nil {
		signal.Notify(s.stops, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	}
}

func (s *serviceLaunch) launchResult(ctx context.Context, register bool, err error) (ServiceResult, error) {
	if s.applied && ctx.Err() != nil {
		s.result.Faulted, err = false, ServiceRegisteredUnhealthy
	} else if !s.applied && ctx.Err() != nil {
		s.result.Faulted, err = false, ServiceCancelled
	}
	// Here, because a preparation or a healthy repeat sets the member anew.
	s.result.MayHaveChanged = s.result.MayHaveChanged || s.updateEnd != nil && s.updateEnd.entered
	if err != nil {
		s.result.Endpoint, s.result.AlreadyHealthy = "", false
		reason := serviceFailure(err)
		if register && reason == ServiceConflict {
			s.result.DirectoryAdvice = localcell.ServiceDirectoryFailure(err)
		}
		s.tellUpdate(ctx, reason)
		return s.result, reason
	}
	return s.result, nil
}

func serviceFailure(err error) ServiceReason {
	var reason ServiceReason
	var status StatusReason
	var verification trust.Reason
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return ServiceCancelled
	case errors.Is(err, localcell.ErrUpdateOpen):
		return ServiceUnfinished
	case errors.Is(err, localcell.ErrLocked), errors.Is(err, lockfile.ErrBusy), errors.Is(err, trust.ReasonInstallationBusy):
		return ServiceBusy
	case errors.Is(err, localcell.ErrServiceDesiredState),
		// The maintenance fence sentinel is private. Its public classifier
		// matches wrapped causes without exposing or parsing diagnostics.
		localcell.ClassifyCheckpointFailure(err).Class == "local_maintenance_fence_active":
		return ServiceStateRefused
	case errors.Is(err, localcell.ErrServiceOwnershipConflict), errors.As(err, &verification),
		errors.Is(err, lockfile.ErrUnsafe), errors.Is(err, lockfile.ErrAbsent):
		return ServiceConflict
	// A manager lost during registration can leave a running unit behind.
	case errors.Is(err, localcell.ErrServiceRegistrationFailed):
		return ServiceRegistrationFailed
	case errors.Is(err, localcell.ErrServiceManagerUnavailable):
		return ServiceManagerUnavailable
	case errors.As(err, &status):
		switch status {
		case StatusUnsupported, StatusRequestInvalid, StatusNotInstalled, StatusUnreadable, StatusCancelled:
			return ServiceReason(status)
		}
	case errors.As(err, &reason):
		return reason
	}
	return ServiceFailed
}

// All launch admission sites share one budget. Only pauses count, and the
// last one still permits a final attempt. run owns cancellation precedence.
func (s *serviceLaunch) launchWait(ctx context.Context) bool {
	if s.lockPauses >= 20 || ctx.Err() != nil {
		return false
	}
	s.lockPauses++
	s.pause(ctx, 100*time.Millisecond)
	return ctx.Err() == nil
}

func (s *serviceLaunch) launch(ctx context.Context, path string, register bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	root, err := lockfile.InstallationPhysicalPath(path)
	if err != nil || len(filepath.Join(root, "service", "control.sock")) > 107 {
		return ServiceRequestInvalid
	}
	s.root = root
	// An open update is recovered here and nowhere else in a launch. Another
	// installation is refused first. An empty ID never leads to a recovery,
	// because it would admit every installation, and busy never does. The
	// recorded unit is checked in existing, behind this loop.
	current, err := s.status(ctx, root)
	s.result.InstallationID = current.InstallationID
	for {
		if err != nil {
			return err
		}
		if current.InstallationID != "" && current.InstallationID != s.result.InstallationID {
			return ServiceConflict
		}
		if current.InstallationID == "" || s.updateEnd != nil && s.updateEnd.failed {
			return ServiceUnfinished
		}
		if current.State == "unfinished" {
			if !s.meetUpdate(ctx) {
				return ServiceUnfinished
			}
		} else if current.State != "busy" || !s.launchWait(ctx) {
			break
		}
		current, err = s.status(ctx, root)
	}
	if current.State == "busy" && !register {
		return ServiceBusy
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.cell, err = localcell.New(localcell.Config{Root: root, Timeout: time.Minute})
	if err != nil {
		return ServiceUnreadable
	}
	done, err := s.existing(ctx, register)
	if done {
		return err
	}
	if current.State == "busy" {
		return ServiceBusy
	}
	if err != nil {
		return err
	}
	return s.prepareLaunch(ctx, register)
}

func (s *serviceLaunch) existing(ctx context.Context, register bool) (bool, error) {
	if register {
		// A different login must not even prepare new intent for a unit
		// registered elsewhere. Keep this adapter through Plan and Apply.
		record, err := readRegistration(s.root, s.result.InstallationID)
		if err != nil {
			return true, ServiceConflict
		}
		s.adapter = s.manager()
		if record != (unitPaths{}) && record != plannedPaths(s.adapter, localcell.ServiceDescriptor{InstallationID: s.result.InstallationID}) {
			return true, ServiceConflict
		}
	}
	_, err := os.Lstat(filepath.Join(s.root, "service", "descriptor.json"))
	if errors.Is(err, os.ErrNotExist) {
		s.result.DescriptorKind = ServiceDescriptorNone
		return false, nil
	}
	if err != nil {
		return false, ServiceConflict
	}
	d, err := s.descriptor()
	if err != nil {
		return false, ServiceConflict
	}
	s.result.DescriptorKind = ServiceDescriptorCut
	if !register {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	o, err := s.adapter.Inspect(ctx, d)
	if err == nil {
		err = checkObservation(o)
	}
	if err != nil {
		// Keep the first manager refusal, including any directory evidence,
		// even when the status wait ended with the installation still busy.
		switch serviceFailure(err) {
		case ServiceConflict, ServiceManagerUnavailable:
			return true, err
		default:
			return false, err
		}
	}
	healthy, err := s.repeat(ctx, d, o)
	if errors.Is(err, errServiceSelectionConflict) {
		return true, ServiceConflict
	}
	if healthy {
		return true, err
	}
	// A matched fault is final. An earlier busy status must not replace it.
	return s.result.Faulted, err
}

// unchanged runs under the owner lock: the installation and its descriptor
// must still be the ones the caller confirmed.
func (s *serviceLaunch) unchanged(confirmed localcell.ServiceDescriptor) error {
	record, err := trust.OpenRemoval(s.root)
	if err != nil {
		return ServiceConflict
	}
	id := record.ID()
	if record.Close() != nil || id != s.result.InstallationID {
		return ServiceConflict
	}
	fresh, err := s.descriptor()
	if err != nil || !reflect.DeepEqual(fresh, confirmed) {
		return ServiceConflict
	}
	return nil
}

// Prepare owns its own writer session. Once that session ends, acquire the
// handoff fence before the host fence and verify the selected bytes again.
func (s *serviceLaunch) prepareLaunch(ctx context.Context, register bool) error {
	root := s.root
	if err := s.finished(ctx); err != nil {
		return err
	}
	s.result.MayHaveChanged = true
	retried := false
	for {
		err := s.prepare(ctx, root, s.result.InstallationID)
		if err == nil {
			break
		}
		if errors.Is(err, localcell.ErrLocked) && s.launchWait(ctx) {
			retried = true
			continue
		}
		// These refusals precede writes in this attempt. After a retry we
		// cannot rule out changes by an earlier Prepare.
		if !retried && (errors.Is(err, trust.ReasonInstallationBusy) || errors.Is(err, trust.ReasonInstallationInvalid)) {
			s.result.MayHaveChanged = false
		}
		return err
	}
	// The journal alone names the activated generation. Ask it here, after the
	// preparation and before the handoff fence: behind that fence this call
	// would find this process itself in its way and answer busy. A busy answer
	// is not waited out.
	name, err := trust.ReadActivatedGeneration(ctx, root)
	if err != nil {
		return err
	}
	handoff, err := lockfile.AcquireExisting(ctx, filepath.Join(root, "payload"), ".handoff.lock")
	if err != nil {
		return err
	}
	defer func() { _ = handoff.Close() }()
	d, err := s.descriptor()
	if err != nil {
		return ServiceConflict
	}
	executable := hostentry.HostExecutable(root, name)
	host, err := hostentry.Open(ctx, root, name, executable)
	if err != nil {
		return err
	}
	defer func() { _ = host.Close() }()
	want := localcell.ServiceHostAdmission{InstallationID: s.result.InstallationID, Generation: name, Host: executable}
	if host.Admission != want {
		return ServiceConflict
	}
	if err := s.finished(ctx); err != nil {
		return err
	}
	if d.Faulted || d.DesiredState == "maintenance" {
		// No repair ends maintenance, so only a fault alone is reported.
		s.result.Faulted = d.DesiredState != "maintenance"
		return ServiceStateRefused
	}
	binding, kind, err := readServiceBinding(root)
	if err != nil || kind != bindingRecord || !bindingMatches(binding, host.Pair, host.Predecessor) {
		return ServiceConflict
	}
	if register {
		// Another login may have recorded its paths since the first look.
		// Compare again before the desired state or the revision changes.
		record, err := readRegistration(root, s.result.InstallationID)
		if err != nil || record != (unitPaths{}) && record != plannedPaths(s.adapter, d) {
			return ServiceConflict
		}
	}
	for {
		err := s.cell.SetServiceDesiredState(ctx, "running")
		if err == nil {
			break
		}
		if errors.Is(err, localcell.ErrLocked) && s.launchWait(ctx) {
			continue
		}
		return err
	}
	d.DesiredState = "running"
	d.Revision++
	fresh, err := s.descriptor()
	if err != nil || fresh.Faulted || !reflect.DeepEqual(fresh, d) {
		return ServiceConflict
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.launchFresh(ctx, fresh, host, handoff, register)
}

func (s *serviceLaunch) launchFresh(ctx context.Context, fresh localcell.ServiceDescriptor, host *hostentry.Start, handoff *lockfile.Guard, register bool) error {
	var plan localcell.ServicePlan
	var err error
	if register {
		plan, err = s.adapter.Plan(ctx, fresh)
		if err != nil {
			return err
		}
		if plan.RequiredPrivilege != "user" || !reflect.DeepEqual(plan.Spec, fresh) {
			return ServiceConflict
		}
		if err := checkObservation(plan.Observation); err != nil {
			return err
		}
	}
	if err := handoff.Revalidate(ctx); err != nil {
		return err
	}
	if err := host.Revalidate(ctx); err != nil {
		return err
	}
	if !register {
		if err := s.cell.AdmitServicePreparation(ctx); err != nil {
			return err
		}
		return s.replace(ctx, fresh.Payload.Host, fresh.InstallationID)
	}
	// The handoff lock has held since the descriptor was confirmed.
	if _, err := recordRegistration(ctx, plan.Spec, s.adapter, s.launchWait, func() error { return nil }); err != nil {
		return err
	}
	selection := host.Pair
	// Release the host lock for the manager's new host.
	// Keep the handoff fence until Apply has returned, never during health.
	if err := host.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	for {
		err := s.adapter.Apply(ctx, plan)
		if err == nil {
			break
		}
		// Only the native systemd adapter's bare admission refusal proves
		// that no unit was published. Never replay a wrapped or joined failure.
		if err == localcell.ErrLocked && s.launchWait(ctx) {
			continue
		}
		if serviceFailure(err) == ServiceFailed {
			return ServiceRegistrationFailed
		}
		return err
	}
	s.applied = true
	if err := handoff.Close(); err != nil {
		return err
	}
	_, err = s.confirm(ctx, fresh, &selection)
	return err
}

func (s *serviceLaunch) finished(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	i, err := s.cell.Inspect(ctx)
	for err == nil && i.Locked && s.launchWait(ctx) {
		i, err = s.cell.Inspect(ctx)
	}
	switch {
	case err != nil:
		return ServiceUnreadable
	case i.Locked:
		return ServiceBusy
	case i.Manifest == nil || !i.Manifest.Installed || i.Manifest.RemovalRetained,
		i.Interrupted != nil && (i.Interrupted.Operation == "install" || i.Interrupted.Operation == "update"):
		return ServiceUnfinished
	case i.Manifest.InstallationID != s.result.InstallationID:
		return ServiceConflict
	}
	return ctx.Err()
}

func (s *serviceLaunch) descriptor() (localcell.ServiceDescriptor, error) {
	d, err := s.cell.ServiceDescriptor()
	if err != nil {
		return d, err
	}
	if d.Payload.Host != hostentry.EntryPath(s.root) || d.Root != s.root || d.InstallationID != s.result.InstallationID ||
		d.Adapter != "systemd-user" || d.Payload.Args == nil || len(d.Payload.Args) != 0 {
		return d, ServiceConflict
	}
	return d, nil
}

func checkObservation(o localcell.ServiceObservation) error {
	if o.Registered && !o.Owned {
		return ServiceConflict
	}
	if !o.Available {
		return ServiceManagerUnavailable
	}
	return nil
}

type systemdEnablementRepairer interface {
	RepairEnablement(context.Context, localcell.ServiceDescriptor) (bool, error)
}

func (s *serviceLaunch) repeat(ctx context.Context, d localcell.ServiceDescriptor, o localcell.ServiceObservation) (bool, error) {
	if !o.Registered || d.DesiredState != "running" || d.Faulted {
		return false, nil
	}
	_, kind, err := readServiceBinding(s.root)
	if err != nil || kind != bindingRecord {
		return false, ServiceConflict
	}
	healthy, err := s.confirm(ctx, d, nil)
	if err != nil || !healthy {
		return healthy, err
	}
	s.result.MayHaveChanged, err = recordRegistration(ctx, d, s.adapter, s.launchWait, func() error { return s.unchanged(d) })
	if err != nil {
		return true, err
	}
	if repairer, ok := s.adapter.(systemdEnablementRepairer); ok {
		for {
			changed, err := repairer.RepairEnablement(ctx, d)
			s.result.MayHaveChanged = s.result.MayHaveChanged || changed
			if changed || err != localcell.ErrLocked || !s.launchWait(ctx) {
				return true, err
			}
		}
	}
	return true, nil
}

// This refusal is final even if the earlier status was busy. The initial
// binding check and other repeat refusals keep their existing precedence.
var errServiceSelectionConflict = errors.New("install: service selection conflict")

// confirm brackets the authenticated observation with live manager and socket
// evidence. An inactive owned file alone must never identify a foreground host.
// A fresh registration pins the pair it launched. A repeat reads the selection
// with the live observation, so its expected pair is nil.
func (s *serviceLaunch) confirm(parent context.Context, d localcell.ServiceDescriptor, expected *localcell.ServiceBindingPair) (bool, error) {
	ctx, cancel := s.timeout(parent, 5*time.Minute)
	defer cancel()
	for ctx.Err() == nil {
		retry, err := s.observe(ctx, d, expected)
		// A decided fault stands even if this limit ends right after it. run
		// clears the evidence when the caller has cancelled.
		if err != nil && s.result.Faulted {
			return false, err
		}
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			return false, err
		}
		if s.result.Endpoint != "" {
			s.result.AlreadyHealthy = !s.applied
			return true, nil
		}
		if !s.applied && !retry {
			return false, nil
		}
		s.pause(ctx, 250*time.Millisecond)
	}
	if s.applied {
		return false, ServiceRegisteredUnhealthy
	}
	return false, ServiceBusy
}

func (s *serviceLaunch) livePID(ctx context.Context) int {
	pid := s.mainPID(ctx, s.result.InstallationID)
	if pid == unitFailed && ctx.Err() == nil {
		return pid
	}
	if pid <= 1 || ctx.Err() != nil || s.peer(ctx, s.root) != pid {
		return 0
	}
	return pid
}

func (s *serviceLaunch) observe(ctx context.Context, d localcell.ServiceDescriptor, expected *localcell.ServiceBindingPair) (retry bool, err error) {
	pid := s.livePID(ctx)
	if s.applied && pid == unitFailed {
		return false, ServiceRegisteredUnhealthy
	}
	if pid <= 0 || ctx.Err() != nil {
		return false, nil
	}
	action := "observe"
	if s.applied {
		action = "health"
	}
	before := readServiceSelection(s.root, d.InstallationID, s.activation)
	h, err := s.control(s.cell, ctx, action)
	if s.applied && err != nil && ctx.Err() == nil {
		// A host that is not healthy refuses this command without its state.
		// Ask for the state only once the service records show a fault. Only a
		// faulted answer counts; any other leaves the refusal, which waits. The
		// process check below brackets both answers.
		if recorded, readErr := s.cell.ServiceFaulted(); readErr == nil && recorded {
			if seen, seenErr := s.control(s.cell, ctx, "observe"); seenErr == nil && seen.State == "faulted" {
				h, err = seen, nil
			}
		}
	}
	if ctx.Err() != nil {
		return false, nil
	}
	after := readServiceSelection(s.root, d.InstallationID, s.activation)
	if ctx.Err() != nil || s.livePID(ctx) != pid {
		return false, nil
	}
	if before != after {
		return true, nil
	}
	if !after.matches(d.InstallationID, expected) {
		if s.applied {
			return false, ServiceRegisteredUnhealthy
		}
		return false, errServiceSelectionConflict
	}
	if err != nil {
		return s.applied || serviceFailure(err) == ServiceBusy, nil
	}
	if ctx.Err() != nil || h.WorkInFlight || h.State == "busy" {
		return true, nil
	}
	// The host's own fault still has to pass every guard below.
	faulted := h.State == "faulted"
	if !faulted && (!h.Healthy || h.State != "running") || h.DesiredState != "running" || h.Generation != after.journal.Active.Generation {
		return false, nil
	}
	o, err := s.adapter.Inspect(ctx, d)
	if err == nil {
		err = checkObservation(o)
	}
	if err != nil {
		if s.applied {
			switch serviceFailure(err) {
			case ServiceManagerUnavailable, ServiceBusy:
				return true, nil
			}
		}
		return false, err
	}
	if !o.Registered {
		return false, nil
	}
	// A host that records its fault changes only the mark and one revision.
	marked := d
	marked.Faulted, marked.Revision = true, d.Revision+1
	fresh, err := s.descriptor()
	if err != nil || !reflect.DeepEqual(fresh, d) && !reflect.DeepEqual(fresh, marked) {
		return false, ServiceConflict
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	current, err := s.status(ctx, s.root)
	if errors.Is(err, StatusCancelled) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		if s.applied {
			return false, ServiceRegisteredUnhealthy
		}
		return false, ServiceCancelled
	}
	if err != nil {
		return false, ServiceStatusUnavailable
	}
	if current.InstallationID != d.InstallationID {
		return false, ServiceConflict
	}
	if faulted || current.State == "faulted" {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		s.result.Faulted = true
		if s.applied {
			return false, ServiceRegisteredUnhealthy
		}
		return false, ServiceStateRefused
	}
	// A mark that status no longer reports is settled by the next observation.
	if fresh.Faulted || current.State != "running" || !current.Ready {
		return true, nil
	}
	if current.Endpoint == "" {
		return false, ServiceStatusUnavailable
	}
	s.result.Endpoint = current.Endpoint
	return false, nil
}

func unitPID(ctx context.Context, id string) int {
	bounded, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	command := unitShow(bounded, id, "ActiveState,MainPID")
	if command == nil {
		return 0
	}
	raw, err := command.Output()
	if err != nil {
		return 0
	}
	return parseUnitPID(string(raw))
}

// Mirror the user adapter's absolute tool search and session environment.
func unitShow(ctx context.Context, id, properties string) *exec.Cmd {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		current, err := user.LookupId(strconv.Itoa(os.Getuid()))
		if err != nil || !filepath.IsAbs(current.HomeDir) {
			return nil
		}
		home = current.HomeDir
	}
	home = filepath.Clean(home)
	config := os.Getenv("XDG_CONFIG_HOME")
	if config == "" {
		config = filepath.Join(home, ".config")
	}
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if !filepath.IsAbs(config) || !filepath.IsAbs(dir) || os.Getuid() != os.Geteuid() {
		return nil
	}
	for _, path := range []string{"/usr/bin/systemctl", "/bin/systemctl"} {
		info, err := os.Stat(path)
		if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
			cmd := exec.CommandContext(ctx, path, "--user", "show", "witself-cell-"+id+".service", "--property="+properties, "--no-pager")
			cmd.Env = []string{"XDG_RUNTIME_DIR=" + dir, "DBUS_SESSION_BUS_ADDRESS=unix:path=" + dir + "/bus",
				"HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Clean(config)}
			return cmd
		}
	}
	return nil
}

// The unit never restarts by itself, so its failure is final.
const unitFailed = -1

func parseUnitPID(raw string) int {
	lines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	if len(lines) != 2 {
		return 0
	}
	if lines[1] == "ActiveState=active" {
		lines[0], lines[1] = lines[1], lines[0]
	}
	if slices.Contains(lines, "ActiveState=failed") && slices.Contains(lines, "MainPID=0") {
		return unitFailed
	}
	value, ok := strings.CutPrefix(lines[1], "MainPID=")
	pid, err := strconv.ParseInt(value, 10, 32)
	if lines[0] != "ActiveState=active" || !ok || err != nil || pid <= 1 || strconv.FormatInt(pid, 10) != value {
		return 0
	}
	return int(pid)
}

func socketPeer(ctx context.Context, root string) int {
	dialer := net.Dialer{Timeout: time.Second}
	conn, err := dialer.DialContext(ctx, "unix", filepath.Join(root, "service", "control.sock"))
	if err != nil {
		return 0
	}
	defer func() { _ = conn.Close() }()
	raw, err := conn.(*net.UnixConn).SyscallConn()
	if err != nil {
		return 0
	}
	var pid int
	err = raw.Control(func(fd uintptr) {
		cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if err == nil && cred.Uid == uint32(os.Geteuid()) && cred.Pid > 1 {
			pid = int(cred.Pid)
		}
	})
	if err != nil {
		return 0
	}
	return pid
}

func (s *serviceLaunch) replace(ctx context.Context, host, installationID string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var saved unix.Sigset_t
	if unix.PthreadSigmask(unix.SIG_SETMASK, &unix.Sigset_t{}, &saved) != nil {
		return ServiceExecFailed
	}
	defer func() { _ = unix.PthreadSigmask(unix.SIG_SETMASK, &saved, nil) }()
	if protectDescriptors(s.closeRange) != nil {
		return ServiceExecFailed
	}
	environment := []string{
		"WITSELF_RUNTIME=local",
		localcell.ServiceInstallationEnvironment + "=" + installationID,
		"HOME=" + os.Getenv("HOME"),
		"USER=" + os.Getenv("USER"),
	}
	if s.stops != nil {
		if hostentry.RestoreStopDefaults() != nil {
			return ServiceExecFailed
		}
		// The command's subscription remains active. Our channel receives any
		// final Go notifications during Stop, and the kernel handles later stops.
		signal.Stop(s.stops)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-s.stops:
		return context.Canceled
	default:
	}
	if err := s.cell.AdmitServicePreparation(ctx); err != nil {
		return err
	}
	_ = s.exec(host, []string{host}, environment)
	return ServiceExecFailed
}

func protectDescriptors(closeRange func(uint, uint, uint) error) error {
	err := closeRange(3, ^uint(0), unix.CLOSE_RANGE_CLOEXEC)
	if !errors.Is(err, unix.ENOSYS) && !errors.Is(err, unix.EINVAL) {
		return err
	}
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		fd, err := strconv.ParseUint(entry.Name(), 10, 32)
		if err != nil {
			return err
		}
		if fd > 2 {
			if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, unix.FD_CLOEXEC); err != nil && !errors.Is(err, unix.EBADF) {
				return err
			}
		}
	}
	return nil
}
