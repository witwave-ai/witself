package install

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const launchWaitTick = 100 * time.Millisecond

type launchWaitTrace struct {
	retryCounts
	statuses, managers, prepared, ranges, clocks, pids, peers, ready int
}

// Exercise real status and preparation, intercepting both ways out of launch.
func launchWaitCalls(t *testing.T, r RemoveRequest, n *launchWaitTrace) serviceCalls {
	t.Helper()
	c := n.calls(t, func(int) localcell.ServiceObservation {
		if n.applies != 1 || n.controls != 1 {
			t.Fatal("unexpected manager inspection")
		}
		return localcell.ServiceObservation{Available: true, Registered: true, Owned: true}
	})
	running := func() localcell.ServiceDescriptor {
		t.Helper()
		d := serviceDescriptor(t, r.Root)
		if d.Root != r.Root || d.InstallationID != r.InstallationID || d.Revision != 2 || d.DesiredState != "running" {
			t.Fatal("handoff missed the original running revision")
		}
		return d
	}
	status, prepare := c.status, c.prepare
	c.status = func(ctx context.Context, root string) (StatusResult, error) {
		if root != r.Root {
			t.Fatal("status changed root")
		}
		serviceGuards(t, root, false, false)
		if n.applies == 0 {
			n.statuses++
			return status(ctx, root)
		}
		n.ready++
		return StatusResult{InstallationID: r.InstallationID, State: "running", Ready: true, Endpoint: "ready"}, nil
	}
	c.prepare = func(ctx context.Context, root, id string) error {
		if root != r.Root || id != r.InstallationID {
			t.Fatal("preparation changed target")
		}
		serviceGuards(t, root, false, false)
		if err := prepare(ctx, root, id); err != nil {
			return err
		}
		n.prepared++
		d := serviceDescriptor(t, root)
		if d.Root != root || d.InstallationID != id || d.Revision != 1 || d.DesiredState != "stopped" {
			t.Fatal("unexpected prepared revision")
		}
		return nil
	}
	m := c.manager().(retryManager)
	plan, apply := m.plan, m.apply
	var planned localcell.ServicePlan
	m.plan = func(d localcell.ServiceDescriptor) (localcell.ServicePlan, error) {
		serviceGuards(t, r.Root, true, true)
		if !reflect.DeepEqual(d, running()) {
			t.Fatal("plan changed descriptor")
		}
		var err error
		planned, err = plan(d)
		return planned, err
	}
	m.apply = func(p localcell.ServicePlan) error {
		serviceGuards(t, r.Root, false, true)
		paths, err := readRegistration(r.Root, r.InstallationID)
		if err != nil || paths != plannedPaths(m, p.Spec) || !reflect.DeepEqual(p, planned) || !reflect.DeepEqual(p.Spec, running()) {
			t.Fatal("Apply changed plan or missed registration")
		}
		return apply(p)
	}
	c.manager = func() localcell.ServiceAdapter { n.managers++; return m }
	c.closeRange = func(uint, uint, uint) error { n.ranges++; return nil }
	c.exec = func(host string, args, _ []string) error {
		serviceGuards(t, r.Root, true, true)
		if host != running().Payload.Host || len(args) != 1 || args[0] != host || n.ranges != 1 {
			t.Fatal("incorrect foreground handoff")
		}
		n.execs++
		return ServiceExecFailed
	}
	c.timeout = func(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
		if d != 5*time.Minute || n.applies != 1 {
			t.Fatal("unexpected health clock")
		}
		n.clocks++
		return context.WithTimeout(ctx, d)
	}
	c.mainPID = func(_ context.Context, id string) int {
		serviceGuards(t, r.Root, false, false)
		if id != r.InstallationID {
			t.Fatal("PID lookup changed identity")
		}
		n.pids++
		return 42
	}
	c.peer = func(_ context.Context, root string) int {
		if root != r.Root {
			t.Fatal("peer changed root")
		}
		n.peers++
		return 42
	}
	c.control = func(_ *localcell.Cell, _ context.Context, action string) (localcell.ServiceStatus, error) {
		if n.applies != 1 || action != "health" {
			t.Fatal("unexpected control")
		}
		running()
		n.controls++
		return localcell.ServiceStatus{State: "running", DesiredState: "running", Healthy: true, Generation: serviceActiveRecord(t, r.Root).Generation}, nil
	}
	return c
}

func launchWaitCheck(t *testing.T, r RemoveRequest, n launchWaitTrace, register, exhausted bool, statuses, prepares, pauses int, got ServiceResult, err error) {
	t.Helper()
	serviceGuards(t, r.Root, false, false)
	want := launchWaitTrace{statuses: statuses, prepared: 1, retryCounts: retryCounts{prepares: prepares, pauses: pauses}}
	result := ServiceResult{InstallationID: r.InstallationID, MayHaveChanged: true, DescriptorKind: ServiceDescriptorNone}
	if register {
		want.managers = 1
	}
	var refusal error
	if exhausted {
		refusal = ServiceBusy
	} else if register {
		want.plans, want.applies, want.controls, want.inspects = 1, 1, 1, 1
		want.clocks, want.pids, want.peers, want.ready = 1, 2, 2, 1
		result.Endpoint = "ready"
	} else {
		want.ranges, want.execs = 1, 1
		refusal = ServiceExecFailed
	}
	if n != want || got != result || err != refusal {
		t.Fatalf("launch phases got %+v want %+v, result matches=%t refusal matches=%t", n, want, got == result, err == refusal)
	}
	d := serviceDescriptor(t, r.Root)
	if d.InstallationID != r.InstallationID || d.Root != r.Root || exhausted && (d.Revision != 1 || d.DesiredState != "stopped") || !exhausted && (d.Revision != 2 || d.DesiredState != "running") {
		t.Fatal("final intent or identity changed")
	}
	paths, readErr := readRegistration(r.Root, r.InstallationID)
	if readErr != nil || (paths != (unitPaths{})) != (register && !exhausted) {
		t.Fatal("unexpected registration effect")
	}
}

func TestServiceLockWait(t *testing.T) {
	for _, mode := range []string{"start", "register"} {
		for _, site := range []string{"status", "before", "prepare", "after", "exhausted", "last"} {
			t.Run(mode+"/"+site, func(t *testing.T) {
				r := retryFixture(t)
				synctest.Test(t, func(t *testing.T) { launchWaitRun(t, r, mode == "register", site) })
			})
		}
	}
	for _, site := range []string{"cancel", "changed", "empty", "unfinished", "unreadable", "host", "trust", "handoff", "trust-state", "late", "joined", "wrapped", "other-busy"} {
		t.Run(site, func(t *testing.T) {
			r := retryFixture(t)
			synctest.Test(t, func(t *testing.T) { launchWaitRefusal(t, r, site) })
		})
	}
}

func launchWaitRun(t *testing.T, r RemoveRequest, register bool, site string) {
	ticks := map[string]int{site: 3}
	var work time.Duration
	if site == "exhausted" || site == "last" {
		ticks = map[string]int{"status": 7, "before": 5, "prepare": 4, "after": 4}
		if site == "exhausted" {
			ticks["after"]++
		}
		work = 3 * time.Second
	}
	var n launchWaitTrace
	c := launchWaitCalls(t, r, &n)
	var held *lockfile.Guard
	var phase string
	var since time.Time
	spent := map[string]int{}
	hold := func(at string) {
		if ticks[at] == 0 {
			return
		}
		if held != nil || spent[at] != 0 {
			t.Fatal("contention site replayed")
		}
		phase, since = at, time.Now()
		if at == "status" {
			var err error
			held, err = lockfile.AcquireExisting(t.Context(), r.Root, ".owner.lock")
			removeMust(t, err)
			g := held
			t.Cleanup(func() { removeMust(t, g.Close()) })
		} else {
			held = retryOperation(t, r.Root)
		}
	}
	path := r.Root
	if site == "status" {
		alias := filepath.Join(t.TempDir(), "alias")
		removeMust(t, os.Symlink(filepath.Dir(r.Root), alias))
		path = filepath.Join(alias, filepath.Base(r.Root))
	}
	hold("status")
	status, prepare, pause := c.status, c.prepare, c.pause
	c.status = func(ctx context.Context, root string) (StatusResult, error) {
		s, err := status(ctx, root)
		if n.applies == 0 {
			if err != nil || s.InstallationID != r.InstallationID || (s.State == "busy") != (held != nil) {
				t.Fatal("unexpected real status")
			}
			if held == nil {
				hold("before")
			}
		}
		return s, err
	}
	c.prepare = func(ctx context.Context, root, id string) error {
		if n.prepares == 0 {
			time.Sleep(work)
			hold("prepare")
		}
		err := prepare(ctx, root, id)
		if held != nil {
			if phase != "prepare" || !errors.Is(err, localcell.ErrLocked) {
				t.Fatal("real Prepare did not hit operation contention")
			}
			if _, e := os.Lstat(filepath.Join(root, removeDescriptor)); !errors.Is(e, os.ErrNotExist) {
				t.Fatal("contended Prepare published a descriptor")
			}
			return err
		}
		removeMust(t, err)
		hold("after")
		return nil
	}
	c.pause = func(ctx context.Context, d time.Duration) {
		if held == nil || d != launchWaitTick || n.pauses >= 20 || time.Since(since) != time.Duration(spent[phase])*d {
			t.Fatal("unexpected lock pause or cadence")
		}
		if site == "status" && n.pauses == 0 {
			// A second resolution of the caller's path would now fail.
			removeMust(t, os.Remove(filepath.Dir(path)))
		}
		guarded := phase == "after"
		serviceGuards(t, r.Root, guarded, guarded)
		pause(ctx, d)
		serviceGuards(t, r.Root, guarded, guarded)
		spent[phase]++
		if spent[phase] == ticks[phase] {
			removeMust(t, held.Close())
			held = nil
		}
	}
	start := time.Now()
	got, err := c.run(t.Context(), path, register)
	exhausted := site == "exhausted"
	if exhausted {
		ticks["after"]--
	}
	if !maps.Equal(spent, ticks) || (held != nil) != exhausted {
		t.Fatalf("launch stopped at %s after %d pauses, spent=%v want=%v", phase, n.pauses, spent, ticks)
	}
	total := 3
	if work != 0 {
		total = 20
	}
	if time.Since(start) != work+time.Duration(total)*launchWaitTick {
		t.Fatal("work charged to pause budget")
	}
	launchWaitCheck(t, r, n, register, exhausted, 1+ticks["status"], 1+ticks["prepare"], total, got, err)
}

func launchWaitRefusal(t *testing.T, r RemoveRequest, site string) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var n launchWaitTrace
	c := launchWaitCalls(t, r, &n)
	want := launchWaitTrace{statuses: 1}
	result := ServiceResult{InstallationID: r.InstallationID}
	refusal := ServiceBusy
	register := false
	var elapsed time.Duration
	switch site {
	case "cancel", "changed", "empty", "unfinished", "unreadable":
		held := retryOperation(t, r.Root)
		status, pause := c.status, c.pause
		c.status = func(ctx context.Context, root string) (StatusResult, error) {
			s, err := status(ctx, root)
			if n.statuses == 1 {
				if err != nil || s.State != "busy" {
					t.Fatal("missing initial contention")
				}
				return s, nil
			}
			switch site {
			case "changed":
				s.InstallationID = "changed"
			case "empty":
				s.InstallationID = ""
			case "unfinished":
				s.State = "unfinished"
			case "unreadable":
				return StatusResult{}, StatusUnreadable
			}
			return s, err
		}
		c.pause = func(wait context.Context, d time.Duration) {
			if wait != ctx || d != launchWaitTick || n.pauses != 0 {
				t.Fatal("unexpected refusal wait")
			}
			if site == "cancel" {
				time.AfterFunc(d/2, cancel)
			}
			pause(wait, d)
			removeMust(t, held.Close())
		}
		want.pauses, want.statuses, elapsed = 1, 2, launchWaitTick
		switch site {
		case "cancel":
			want.statuses, elapsed, refusal = 1, launchWaitTick/2, ServiceCancelled
		case "changed":
			refusal = ServiceConflict
		case "empty", "unfinished":
			refusal = ServiceUnfinished
		case "unreadable":
			refusal = ServiceUnreadable
		}
	case "host", "trust":
		result.DescriptorKind = ServiceDescriptorNone
		want.prepares = 1
		c.prepare = func(ctx context.Context, root, id string) error {
			if site == "host" {
				removeHeld(t, root, ".service-host.lock")
			} else {
				removeHeld(t, filepath.Join(root, "payload"), ".handoff.lock")
			}
			// Contend after the launch's first inspection.
			n.prepares++
			err := serviceDefaults().prepare(ctx, root, id)
			if !errors.Is(err, trust.ReasonInstallationBusy) {
				t.Fatal("missing real trust refusal")
			}
			return err
		}
	case "handoff", "trust-state", "late":
		result.MayHaveChanged = true
		result.DescriptorKind = ServiceDescriptorNone
		want.prepares, want.prepared = 1, 1
		prepare := c.prepare
		c.prepare = func(ctx context.Context, root, id string) error {
			removeMust(t, prepare(ctx, root, id))
			switch site {
			case "late":
				return errors.New("uncertain publication")
			case "trust-state":
				// Only the question for the activated generation takes this lock.
				removeHeld(t, filepath.Join(root, "trust"), ".trust-state.lock")
			default:
				removeHeld(t, filepath.Join(root, "payload"), ".handoff.lock")
			}
			return nil
		}
		if site == "late" {
			refusal = ServiceFailed
		}
	case "joined", "wrapped", "other-busy":
		register, result.MayHaveChanged = true, true
		result.DescriptorKind = ServiceDescriptorNone
		want.managers, want.prepares, want.prepared, want.plans, want.applies = 1, 1, 1, 1, 1
		manager := c.manager
		c.manager = func() localcell.ServiceAdapter {
			m := manager().(retryManager)
			apply := m.apply
			m.apply = func(p localcell.ServicePlan) error {
				removeMust(t, apply(p))
				switch site {
				case "joined":
					return errors.Join(localcell.ErrLocked, localcell.ErrServiceRegistrationFailed)
				case "wrapped":
					return fmt.Errorf("late: %w", localcell.ErrLocked)
				default:
					return lockfile.ErrBusy
				}
			}
			return m
		}
	}
	start := time.Now()
	got, err := c.run(ctx, r.Root, register)
	if n != want || err != refusal || got != result || time.Since(start) != elapsed {
		t.Fatalf("refusal phases got %+v want %+v, result matches=%t refusal matches=%t elapsed=%v", n, want, got == result, err == refusal, time.Since(start))
	}
	if site == "trust-state" {
		if d := serviceDescriptor(t, r.Root); d.DesiredState != "stopped" || d.Revision != 1 {
			t.Fatal("the refusal changed the prepared descriptor")
		}
	}
}

// Keep the socket path short even for deeply nested cases. No manager is installed.
func waitFixture(t *testing.T, parent string) RemoveRequest {
	t.Helper()
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_RUNTIME_DIR", "WITSELF_HOME", "DSH_HOME"} {
		t.Setenv(name, t.TempDir())
	}
	t.Setenv("WITSELF_RUNTIME", "local")
	dir, err := os.MkdirTemp(parent, "fixture-")
	removeMust(t, err)
	root := filepath.Join(dir, "cell")
	removeMust(t, trust.CreateInstallation(t.Context(), root, removeID))
	removeManifest(t, root, removeID)
	removeWrite(t, root, ".owner.lock", nil)
	removeWrite(t, root, "run/operation.lock", nil)
	removeMust(t, os.Mkdir(filepath.Join(root, "pg"), 0700))
	return RemoveRequest{Root: root, InstallationID: removeID}
}

func checkWaitTree(t *testing.T, root string) func() {
	t.Helper()
	before, contents := serviceTree(t, root), removeSnapshot(t, root)
	return func() {
		t.Helper()
		if !maps.Equal(before, serviceTree(t, root)) || !maps.Equal(contents, removeSnapshot(t, root)) {
			t.Fatal("unexpected installation mutation")
		}
	}
}

func TestServiceWaitIdentity(t *testing.T) {
	parent := shortTempDir(t)
	for _, mode := range []string{"start", "register"} {
		for _, tc := range []struct {
			name, state string
			swap        bool
			want        ServiceReason
		}{
			{"replacement-unfinished", "unfinished", true, ServiceConflict},
			{"replacement-stopped", "stopped", true, ServiceConflict},
			{"replacement-busy", "busy", true, ServiceConflict},
			{"same-unfinished", "unfinished", false, ServiceUnfinished},
			{"synthetic-empty", "stopped", false, ServiceUnfinished},
			{"synthetic-error", "unfinished", true, ServiceUnreadable},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				r := waitFixture(t, parent)
				synctest.Test(t, func(t *testing.T) {
					owner, err := lockfile.AcquireExisting(t.Context(), r.Root, ".owner.lock")
					removeMust(t, err)
					defer func() { removeMust(t, owner.Close()) }()
					var n launchWaitTrace
					c := launchWaitCalls(t, r, &n)
					status, pause := c.status, c.pause
					id := r.InstallationID
					var unchanged func()
					c.pause = func(ctx context.Context, d time.Duration) {
						if n.statuses != 1 || n.pauses != 0 || d != launchWaitTick {
							t.Fatal("expected just one pause after reading A")
						}
						removeMust(t, owner.Close())
						if tc.swap {
							removeMust(t, os.Rename(r.Root, r.Root+"-old"))
							id = removeID[:len(removeID)-1] + "z"
							removeMust(t, trust.CreateInstallation(ctx, r.Root, id))
							switch tc.state {
							case "stopped":
								removeManifest(t, r.Root, id)
								removeMust(t, os.Mkdir(filepath.Join(r.Root, "pg"), 0700))
							case "busy":
								removeWrite(t, r.Root, ".owner.lock", nil)
								removeHeld(t, r.Root, ".owner.lock")
							}
						} else if tc.state == "unfinished" {
							removeMust(t, os.Remove(filepath.Join(r.Root, "manifest.json")))
						}
						unchanged = checkWaitTree(t, filepath.Dir(r.Root))
						pause(ctx, d)
					}
					c.status = func(ctx context.Context, root string) (StatusResult, error) {
						s, err := status(ctx, root)
						if err != nil || s.InstallationID != id || (id != r.InstallationID) != (n.statuses == 2 && tc.swap) {
							t.Fatal("unexpected real status identity")
						}
						if n.statuses == 1 {
							if s.State != "busy" {
								t.Fatal("owner contention did not report busy")
							}
							return s, nil
						}
						if s.State != tc.state {
							t.Fatal("unexpected real follow-up state")
						}
						switch tc.name {
						case "synthetic-empty":
							s.InstallationID = ""
						case "synthetic-error":
							return s, StatusUnreadable
						}
						return s, nil
					}
					start := time.Now()
					got, err := c.run(t.Context(), r.Root, mode == "register")
					want := launchWaitTrace{statuses: 2, retryCounts: retryCounts{pauses: 1}}
					if n != want || time.Since(start) != launchWaitTick || got != (ServiceResult{InstallationID: r.InstallationID}) {
						t.Fatalf("unexpected identity result or launch phases %+v", n)
					}
					unchanged()
					if err != tc.want {
						t.Fatalf("follow-up status returned %v, want %v", err, tc.want)
					}
				})
			})
		}
	}
}

// Only the direct cancellation check in the nested setter should take the
// operation lock. Taking it in PrepareService would miss the transition path.
type stopContention struct {
	context.Context
	hold func()
}

func (c *stopContention) Err() error {
	if c.hold != nil {
		var pc [1]uintptr
		n := runtime.Callers(2, pc[:])
		frame, _ := runtime.CallersFrames(pc[:n]).Next()
		if strings.HasSuffix(frame.Function, "/localcell.(*Cell).SetServiceDesiredState") {
			c.hold()
			c.hold = nil
		}
	}
	return c.Context.Err()
}

func TestServicePrepareRetryFlag(t *testing.T) {
	parent := shortTempDir(t)
	for _, mode := range []string{"start", "register"} {
		for _, site := range []string{"first", "after-status", "after-inspect", "locked", "nested-stop", "injected-after-publication"} {
			for _, reason := range []trust.Reason{trust.ReasonInstallationBusy, trust.ReasonInstallationInvalid} {
				t.Run(mode+"/"+site+"/"+string(reason), func(t *testing.T) {
					r := waitFixture(t, parent)
					removeStage(t, r.Root)
					synctest.Test(t, func(t *testing.T) {
						checkPrepareRetry(t, r, mode == "register", site, reason)
					})
				})
			}
		}
	}
}

func checkPrepareRetry(t *testing.T, r RemoveRequest, register bool, site string, reason trust.Reason) {
	const pending = "service/transition.json"
	nested, injected := site == "nested-stop", site == "injected-after-publication"
	retry := site == "locked" || nested || injected
	var n launchWaitTrace
	c := launchWaitCalls(t, r, &n)
	want := launchWaitTrace{statuses: 1, retryCounts: retryCounts{prepares: 1}}
	if register {
		want.managers = 1
	}
	var original localcell.ServiceDescriptor
	if nested || injected {
		removeMust(t, serviceDefaults().prepare(t.Context(), r.Root, r.InstallationID))
		original = serviceDescriptor(t, r.Root)
		removeJSON(t, r.Root, pending, original)
		if injected {
			removeMust(t, os.Remove(filepath.Join(r.Root, removeDescriptor)))
			want.prepared = 1
		} else if register {
			want.inspects = 1
			manager := c.manager
			c.manager = func() localcell.ServiceAdapter {
				m := manager().(retryManager)
				m.inspect = func(d localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
					n.inspects++
					if !reflect.DeepEqual(original, d) {
						t.Fatal("inspection changed the interrupted descriptor")
					}
					return localcell.ServiceObservation{Available: true}, nil
				}
				return m
			}
		}
	}
	unchanged := checkWaitTree(t, r.Root)
	beforeFirst := serviceTree(t, r.Root)
	var held *lockfile.Guard
	status, pause, prepare := c.status, c.pause, c.prepare
	if retry {
		want.prepares++
		want.pauses++
	} else if site == "after-status" || site == "after-inspect" {
		want.pauses++
		if site == "after-status" {
			want.statuses++
			held = retryOperation(t, r.Root)
		} else {
			c.status = func(ctx context.Context, root string) (StatusResult, error) {
				s, err := status(ctx, root)
				held = retryOperation(t, root)
				return s, err
			}
		}
	}
	c.pause = func(ctx context.Context, d time.Duration) {
		if d != launchWaitTick || n.pauses != 0 || want.pauses != 1 || n.prepares != want.prepares-1 {
			t.Fatal("unexpected Prepare retry cadence")
		}
		serviceGuards(t, r.Root, false, false)
		unchanged()
		pause(ctx, d)
		if !injected {
			removeMust(t, held.Close())
		}
	}
	c.prepare = func(ctx context.Context, root, id string) error {
		if root != r.Root || id != r.InstallationID || n.prepares >= want.prepares {
			t.Fatal("unexpected Prepare call")
		}
		if retry && n.prepares == 0 {
			switch {
			case nested:
				ctx = &stopContention{Context: ctx, hold: func() {
					serviceGuards(t, root, true, false)
					unchanged()
					held = retryOperation(t, root)
				}}
			case injected:
				// A real first publication retires the pending file. Only the
				// lock result returned to the caller is simulated.
				removeMust(t, prepare(ctx, root, id))
				_, err := os.Lstat(filepath.Join(root, pending))
				if !errors.Is(err, os.ErrNotExist) || !reflect.DeepEqual(original, serviceDescriptor(t, root)) {
					t.Fatal("first publication did not retire the transition at revision one")
				}
				unchanged = checkWaitTree(t, root)
				return localcell.ErrLocked
			default:
				held = retryOperation(t, root)
			}
			err := prepare(ctx, root, id)
			if held == nil || !errors.Is(err, localcell.ErrLocked) {
				t.Fatal("Prepare missed the intended operation contention")
			}
			serviceGuard(t, filepath.Join(root, "run"), "operation.lock", true)
			if site == "locked" {
				afterFirst := serviceTree(t, root)
				for path, entry := range beforeFirst {
					if current, ok := afterFirst[path]; !ok || current != entry {
						t.Fatal("first preparation changed an existing entry before meeting the owner lock")
					}
					delete(afterFirst, path)
				}
				if len(afterFirst) != 2 || afterFirst[filepath.Join(root, "service")].mode != os.ModeDir|0700 ||
					afterFirst[filepath.Join(root, "service", "binding.json")].mode != 0600 {
					t.Fatal("first preparation did not publish only the service directory and binding")
				}
				unchanged = checkWaitTree(t, root)
			}
			return err
		}
		n.prepares++
		serviceGuards(t, root, false, false)
		if reason == trust.ReasonInstallationBusy {
			removeHeld(t, root, ".service-host.lock")
		} else {
			marker := filepath.Join(root, removeMarker)
			removeMust(t, os.Rename(marker, marker+".aside"))
			defer func() { removeMust(t, os.Rename(marker+".aside", marker)) }()
		}
		err := serviceDefaults().prepare(ctx, root, id)
		if !errors.Is(err, reason) {
			t.Fatal("missing real installation refusal")
		}
		return err
	}
	start := time.Now()
	got, err := c.run(t.Context(), r.Root, register)
	refusal := ServiceBusy
	if reason == trust.ReasonInstallationInvalid {
		refusal = ServiceConflict
	}
	serviceGuards(t, r.Root, reason == trust.ReasonInstallationBusy, false)
	unchanged()
	if n != want || time.Since(start) != time.Duration(want.pauses)*launchWaitTick || err != refusal {
		t.Fatalf("Prepare phases got %+v want %+v, refusal matches=%t", n, want, err == refusal)
	}
	kind := ServiceDescriptorNone
	if nested {
		kind = ServiceDescriptorCut
	}
	if got != (ServiceResult{InstallationID: r.InstallationID, MayHaveChanged: retry, DescriptorKind: kind}) {
		t.Fatalf("refused Prepare retained identity=%t, MayHaveChanged=%t want %t", got.InstallationID == r.InstallationID, got.MayHaveChanged, retry)
	}
}
