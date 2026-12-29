package install

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func retryFixture(t *testing.T) RemoveRequest {
	t.Helper()
	r, _ := serviceFixture(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	removeStage(t, r.Root)
	return r
}

// Keep even unit path resolution local to the fixture.
type retryManager struct {
	testServiceManager
	dir string
}

func (m retryManager) SystemdUnitPaths(d localcell.ServiceIdentity) (string, string) {
	name := "witself-cell-" + d.InstallationID + ".service"
	return filepath.Join(m.dir, name), filepath.Join(m.dir, "default.target.wants", name)
}

type retryCounts struct {
	inspects, prepares, plans, applies, execs, controls, pauses int
}

func (n *retryCounts) calls(t *testing.T, inspect func(int) localcell.ServiceObservation) serviceCalls {
	t.Helper()
	m := retryManager{dir: filepath.Join(t.TempDir(), "systemd", "user")}
	m.inspect = func(localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
		n.inspects++
		return inspect(n.inspects), nil
	}
	m.plan = func(d localcell.ServiceDescriptor) (localcell.ServicePlan, error) {
		n.plans++
		return localcell.ServicePlan{Spec: d, RequiredPrivilege: "user", Observation: localcell.ServiceObservation{Available: true}}, nil
	}
	m.apply = func(localcell.ServicePlan) error {
		n.applies++
		return nil
	}
	base := serviceDefaults()
	c := base
	c.manager = func() localcell.ServiceAdapter { return m }
	c.closeRange = func(uint, uint, uint) error { return nil }
	c.exec = func(string, []string, []string) error {
		n.execs++
		return ServiceExecFailed
	}
	c.mainPID = func(context.Context, string) int { return unitFailed }
	c.peer = func(context.Context, string) int { return 0 }
	c.control = func(*localcell.Cell, context.Context, string) (localcell.ServiceStatus, error) {
		n.controls++
		return localcell.ServiceStatus{}, nil
	}
	c.prepare = func(ctx context.Context, root, id string) error {
		n.prepares++
		return base.prepare(ctx, root, id)
	}
	c.pause = func(ctx context.Context, d time.Duration) {
		n.pauses++
		base.pause(ctx, d)
	}
	return c
}

func (n *retryCounts) callsWithInspectError(t *testing.T, inspect func(int) (localcell.ServiceObservation, error)) serviceCalls {
	t.Helper()
	c := n.calls(t, nil)
	manager := c.manager
	c.manager = func() localcell.ServiceAdapter {
		m := manager().(retryManager)
		m.inspect = func(localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
			n.inspects++
			return inspect(n.inspects)
		}
		return m
	}
	return c
}

func retryOperation(t *testing.T, root string) *lockfile.Guard {
	t.Helper()
	g, err := lockfile.AcquireExisting(t.Context(), filepath.Join(root, "run"), "operation.lock")
	removeMust(t, err)
	t.Cleanup(func() { removeMust(t, g.Close()) })
	return g
}

func TestServiceRetryTarget(t *testing.T) {
	for _, scenario := range []string{"start", "register", "missing", "start-exhausted", "register-exhausted", "missing-exhausted"} {
		t.Run(scenario, func(t *testing.T) {
			scenario, exhausted := strings.CutSuffix(scenario, "-exhausted")
			a := retryFixture(t)
			leaf := filepath.Base(a.Root)
			alias := filepath.Join(t.TempDir(), "alias")
			removeMust(t, os.Symlink(filepath.Dir(a.Root), alias))
			parent := t.TempDir()
			b := filepath.Join(parent, leaf)
			if scenario != "missing" {
				id := removeID[:len(removeID)-1] + "z"
				removeMust(t, trust.CreateInstallation(t.Context(), b, id))
				removeManifest(t, b, id)
				removeWrite(t, b, ".owner.lock", nil)
				removeWrite(t, b, "run/operation.lock", nil)
				removeMust(t, os.Mkdir(filepath.Join(b, "pg"), 0700))
				removeStage(t, b)
				status, err := Status(t.Context(), b)
				if err != nil || status.State != "stopped" || status.InstallationID != id || id == a.InstallationID {
					t.Fatal("second installation is not a distinct launch target")
				}
			}
			before, contents := serviceTree(t, parent), removeSnapshot(t, parent)
			synctest.Test(t, func(t *testing.T) {
				var n launchWaitTrace
				c := launchWaitCalls(t, a, &n)
				var held *lockfile.Guard
				prepare, pause := c.prepare, c.pause
				c.prepare = func(ctx context.Context, root, id string) error {
					removeMust(t, prepare(ctx, root, id))
					held = retryOperation(t, a.Root)
					return nil
				}
				c.pause = func(ctx context.Context, d time.Duration) {
					if held == nil || d != launchWaitTick || n.pauses >= 20 || n.prepared != 1 {
						t.Fatal("unexpected post-Prepare pause")
					}
					serviceGuards(t, a.Root, true, true)
					if n.pauses == 0 {
						removeMust(t, os.Remove(alias))
						removeMust(t, os.Symlink(parent, alias))
					}
					pause(ctx, d)
					serviceGuards(t, a.Root, true, true)
					if !exhausted {
						removeMust(t, held.Close())
						held = nil
					}
				}
				register := scenario == "register"
				start := time.Now()
				got, err := c.run(t.Context(), filepath.Join(alias, leaf), register)
				pauses := 1
				if exhausted {
					pauses = 20
				}
				if time.Since(start) != time.Duration(pauses)*launchWaitTick || (held != nil) != exhausted {
					t.Fatal("unexpected contention duration")
				}
				launchWaitCheck(t, a, n, register, exhausted, 1, 1, pauses, got, err)
				if !maps.Equal(before, serviceTree(t, parent)) || !maps.Equal(contents, removeSnapshot(t, parent)) {
					t.Fatal("replacement tree changed")
				}
			})
		})
	}
}

func TestServiceRetryWindow(t *testing.T) {
	for _, scenario := range []string{"wait", "inspect", "wait-exhausted", "inspect-exhausted", "caller"} {
		t.Run(scenario, func(t *testing.T) {
			r := retryFixture(t)
			removeMust(t, serviceDefaults().prepare(t.Context(), r.Root, r.InstallationID))
			cell, err := localcell.New(localcell.Config{Root: r.Root})
			removeMust(t, err)
			removeMust(t, cell.SetServiceDesiredState(t.Context(), "running"))
			synctest.Test(t, func(t *testing.T) {
				checkRetryWindow(t, r, scenario)
			})
		})
	}
}

func checkRetryWindow(t *testing.T, r RemoveRequest, scenario string) {
	scenario, exhausted := strings.CutSuffix(scenario, "-exhausted")
	activation := serviceActiveRecord(t, r.Root)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	var n retryCounts
	var observation, health context.Context
	var cancel context.CancelFunc
	var ended bool
	var held *lockfile.Guard
	var clocks, pids, peers, statuses, managers int
	var work time.Duration
	if scenario == "inspect" {
		work = 5*time.Minute - launchWaitTick/2
	}
	c := n.calls(t, func(attempt int) localcell.ServiceObservation {
		if attempt == 1 && (n.applies != 0 || clocks != 0) || attempt == 2 && (n.applies != 1 || n.controls != 2) || attempt > 2 {
			t.Fatal("manager observation repeated or outside health")
		}
		return localcell.ServiceObservation{Available: true, Registered: true, Owned: true}
	})
	manager, status, prepare, pause := c.manager, c.status, c.prepare, c.pause
	c.manager = func() localcell.ServiceAdapter { managers++; return manager() }
	c.status = func(parent context.Context, root string) (StatusResult, error) {
		statuses++
		if root != r.Root {
			t.Fatal("status changed root")
		}
		if statuses == 1 {
			return status(parent, root)
		}
		if parent != health || n.applies != 1 || n.inspects != 2 {
			t.Fatal("status repeated outside health")
		}
		return StatusResult{InstallationID: r.InstallationID, Ready: true, State: "running", Endpoint: "ready"}, nil
	}
	c.timeout = func(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
		clocks++
		if parent != ctx || d != 5*time.Minute {
			t.Fatal("wrong confirmation parent or duration")
		}
		if clocks == 1 {
			if n.applies != 0 || n.inspects != 1 {
				t.Fatal("wrong observation phase")
			}
			observation, cancel = context.WithTimeout(parent, d)
			// Record the end of confirm but delay delivery of the child cut to
			// exercise cancellation and deadline expiry during the next lock wait.
			return observation, func() { ended = true }
		}
		if clocks != 2 || n.applies != 1 || !ended || observation.Err() == nil || ctx.Err() != nil {
			t.Fatal("second observation or premature health clock")
		}
		var done context.CancelFunc
		health, done = context.WithTimeout(parent, d)
		return health, done
	}
	c.mainPID = func(_ context.Context, id string) int {
		if id != r.InstallationID {
			t.Fatal("changed manager target")
		}
		pids++
		return 42
	}
	c.peer = func(_ context.Context, root string) int {
		if root != r.Root {
			t.Fatal("changed peer root")
		}
		peers++
		return 42
	}
	c.control = func(_ *localcell.Cell, observed context.Context, action string) (localcell.ServiceStatus, error) {
		n.controls++
		if n.controls == 1 {
			if action != "observe" || observed != observation || ended || n.inspects != 1 || n.prepares != 0 {
				t.Fatal("unexpected observation")
			}
			time.Sleep(work)
			if observed.Err() != nil {
				t.Fatal("observation expired before inactive result")
			}
			held = retryOperation(t, r.Root)
			return localcell.ServiceStatus{}, nil
		}
		if n.controls != 2 || action != "health" || observed != health || observed.Err() != nil || n.applies != 1 {
			t.Fatal("unexpected health")
		}
		return localcell.ServiceStatus{State: "running", DesiredState: "running", Healthy: true, Generation: activation.Generation}, nil
	}
	c.pause = func(wait context.Context, d time.Duration) {
		if wait != ctx || held == nil || d != launchWaitTick || !ended || clocks != 1 || n.inspects != 1 || n.controls != 1 || n.prepares != 0 || n.pauses >= 20 {
			t.Fatal("unexpected wait after observation")
		}
		serviceGuards(t, r.Root, false, false)
		if n.pauses == 0 {
			if observation.Err() != nil {
				t.Fatal("observation already cut")
			}
			switch scenario {
			case "wait":
				time.AfterFunc(d/2, cancel)
			case "inspect":
				end, ok := observation.Deadline()
				if !ok || time.Until(end) != d/2 {
					t.Fatal("wrong observation time remaining")
				}
			case "caller":
				time.AfterFunc(d/2, stop)
			}
		}
		pause(wait, d)
		if scenario == "inspect" && observation.Err() != context.DeadlineExceeded || scenario != "inspect" && observation.Err() != context.Canceled {
			t.Fatal("observation did not expire during pause")
		}
		if !exhausted {
			removeMust(t, held.Close())
			held = nil
		}
	}
	c.prepare = func(parent context.Context, root, id string) error {
		if parent != ctx || parent.Err() != nil || held != nil || clocks != 1 || n.inspects != 1 || n.controls != 1 || n.applies != 0 || root != r.Root || id != r.InstallationID {
			t.Fatal("preparation outside caller window")
		}
		return prepare(parent, root, id)
	}
	before, contents := serviceTree(t, r.Root), removeSnapshot(t, r.Root)
	start := time.Now()
	got, err := c.run(ctx, r.Root, true)
	elapsed := time.Since(start)
	if (ctx.Err() != nil) != (scenario == "caller") || !ended || managers != 1 {
		t.Fatal("caller lifetime or manager count changed")
	}
	if exhausted || scenario == "caller" {
		refusal, pauses, duration := ServiceBusy, 20, 20*launchWaitTick
		if scenario == "caller" {
			refusal, pauses, duration = ServiceCancelled, 1, launchWaitTick/2
		}
		if err != refusal || got != (ServiceResult{InstallationID: r.InstallationID, DescriptorKind: ServiceDescriptorCut}) || elapsed != work+duration ||
			n != (retryCounts{inspects: 1, controls: 1, pauses: pauses}) || statuses != 1 || clocks != 1 || pids != 2 || peers != 2 || !maps.Equal(before, serviceTree(t, r.Root)) || !maps.Equal(contents, removeSnapshot(t, r.Root)) {
			t.Fatalf("unexpected effects after observation refusal: elapsed=%v counts=%+v", elapsed, n)
		}
		return
	}
	if err != nil || got != (ServiceResult{InstallationID: r.InstallationID, MayHaveChanged: true, Endpoint: "ready", DescriptorKind: ServiceDescriptorCut}) || elapsed != work+launchWaitTick ||
		n != (retryCounts{inspects: 2, prepares: 1, plans: 1, applies: 1, controls: 2, pauses: 1}) || statuses != 2 || clocks != 2 || pids != 4 || peers != 4 || health.Err() == nil {
		t.Fatalf("unexpected observation or launch phases: elapsed=%v counts=%+v", elapsed, n)
	}
	d := serviceDescriptor(t, r.Root)
	if d.Revision != 3 || d.DesiredState != "running" {
		t.Fatal("unexpected running revision")
	}
}

func TestServiceRetryInspection(t *testing.T) {
	for _, tc := range []struct {
		name        string
		observation localcell.ServiceObservation
		issue       ServiceReason
	}{
		{"foreign", localcell.ServiceObservation{Available: true, Registered: true}, ServiceConflict},
		{"unavailable", localcell.ServiceObservation{}, ServiceManagerUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := retryFixture(t)
			removeMust(t, serviceDefaults().prepare(t.Context(), r.Root, r.InstallationID))
			removeHeld(t, r.Root, ".owner.lock")
			status, err := Status(t.Context(), r.Root)
			if err != nil || status.State != "busy" || status.InstallationID != r.InstallationID {
				t.Fatal("owner lock did not produce busy status")
			}
			if checkObservation(tc.observation) != tc.issue {
				t.Fatal("unexpected underlying manager refusal")
			}
			before, contents := serviceTree(t, r.Root), removeSnapshot(t, r.Root)
			var n retryCounts
			var statuses, managers int
			c := n.calls(t, func(int) localcell.ServiceObservation {
				if statuses != 21 || n.pauses != 20 || managers != 1 {
					t.Fatal("manager inspection preceded exhausted status")
				}
				return tc.observation
			})
			statusCall, manager, pause := c.status, c.manager, c.pause
			c.status = func(ctx context.Context, root string) (StatusResult, error) {
				statuses++
				got, err := statusCall(ctx, root)
				if managers != 0 || root != r.Root || err != nil || got.State != "busy" || got.InstallationID != r.InstallationID {
					t.Fatal("missing persistent status contention")
				}
				return got, nil
			}
			c.manager = func() localcell.ServiceAdapter { managers++; return manager() }
			c.pause = func(ctx context.Context, d time.Duration) {
				if d != launchWaitTick || managers != 0 || n.inspects != 0 || n.pauses >= 20 || statuses != 1+n.pauses {
					t.Fatal("unexpected pause before or after manager refusal")
				}
				pause(ctx, d)
			}
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				got, err := c.run(t.Context(), r.Root, true)
				elapsed := time.Since(start)
				// Exhausting the status wait still permits one manager refusal.
				if err != tc.issue || got != (ServiceResult{InstallationID: r.InstallationID, DescriptorKind: ServiceDescriptorCut}) {
					t.Errorf("expected first manager refusal %s without changes", tc.issue)
				}
				if n != (retryCounts{inspects: 1, pauses: 20}) || elapsed != 20*launchWaitTick || managers != 1 || statuses != 21 {
					t.Errorf("expected one inspection after status exhaustion: elapsed=%s counts=%+v", elapsed, n)
				}
				if !maps.Equal(before, serviceTree(t, r.Root)) || !maps.Equal(contents, removeSnapshot(t, r.Root)) {
					t.Error("inspection changed the installation")
				}
			})
		})
	}
}

func TestServiceRegisterCause(t *testing.T) {
	foreign := localcell.ServiceObservation{Available: true, Registered: true}
	owned := localcell.ServiceObservation{Available: true, Registered: true, Owned: true}
	conflict := fmt.Errorf("inspect: unit mismatch: %w", localcell.ErrServiceOwnershipConflict)
	unavailable := fmt.Errorf("inspect: user manager did not answer: %w", localcell.ErrServiceManagerUnavailable)
	advice := localcell.ServiceDirectoryAdvice{Directory: localcell.ServiceSystemd, Owned: true, Custom: true}
	unsafe := fmt.Errorf("inspect: %w", &localcell.ServiceDirectoryError{
		Cause: fmt.Errorf("systemd directory mode: %w", localcell.ErrServiceOwnershipConflict), Advice: advice,
	})
	for _, tc := range []struct {
		name        string
		observation localcell.ServiceObservation
		inspectErr  error
		reason      ServiceReason
		advice      localcell.ServiceDirectoryAdvice
		inspects    int
	}{
		{"inspect-conflict", foreign, conflict, ServiceConflict, localcell.ServiceDirectoryAdvice{}, 1},
		{"inspect-unavailable", localcell.ServiceObservation{}, unavailable, ServiceManagerUnavailable, localcell.ServiceDirectoryAdvice{}, 1},
		{"inspect-unsafe-directory", foreign, unsafe, ServiceConflict, advice, 1},
		{"inspect-unknown", foreign, errors.New("unknown inspection failure"), ServiceBusy, localcell.ServiceDirectoryAdvice{}, 1},
		{"descriptor-invalid", foreign, nil, ServiceBusy, localcell.ServiceDirectoryAdvice{}, 0},
		{"owned-stopped", owned, nil, ServiceBusy, localcell.ServiceDirectoryAdvice{}, 1},
		{"cancel", foreign, unsafe, ServiceCancelled, localcell.ServiceDirectoryAdvice{}, 1},
		{"record-other-login", foreign, nil, ServiceConflict, localcell.ServiceDirectoryAdvice{}, 0},
		{"start", foreign, nil, ServiceBusy, localcell.ServiceDirectoryAdvice{}, 0},
	} {
		// Allocate each fixture at the parent level so the descriptive row
		// name does not consume space in the Unix control socket path.
		r := retryFixture(t)
		t.Run(tc.name, func(t *testing.T) {
			removeMust(t, serviceDefaults().prepare(t.Context(), r.Root, r.InstallationID))
			d := serviceDescriptor(t, r.Root)
			if d.DesiredState != "stopped" {
				t.Fatal("prepared descriptor must have stopped intent")
			}
			switch tc.name {
			case "descriptor-invalid":
				removeWrite(t, r.Root, "service/descriptor.json", []byte("{"))
			case "record-other-login":
				other := retryManager{dir: filepath.Join(t.TempDir(), "systemd", "user")}
				record := plannedPaths(other, d)
				removeWrite(t, r.Root, registrationRecord, []byte(record.encode()))
				read, err := readRegistration(r.Root, r.InstallationID)
				if err != nil || read != record {
					t.Fatal("other login's registration record is invalid")
				}
			}
			removeHeld(t, r.Root, ".owner.lock")
			before, contents := serviceTree(t, r.Root), removeSnapshot(t, r.Root)
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var n retryCounts
				var statuses, managers int
				c := n.callsWithInspectError(t, func(attempt int) (localcell.ServiceObservation, error) {
					if statuses != 21 || n.pauses != 20 || managers != 1 {
						t.Fatal("inspection preceded the exhausted status wait")
					}
					if attempt > tc.inspects {
						t.Fatal("unexpected additional manager inspection")
					}
					if tc.name == "cancel" {
						cancel()
					}
					return tc.observation, tc.inspectErr
				})
				status, manager, pause := c.status, c.manager, c.pause
				c.status = func(ctx context.Context, root string) (StatusResult, error) {
					statuses++
					got, err := status(ctx, root)
					if managers != 0 || root != r.Root || err != nil || got.State != "busy" || got.InstallationID != r.InstallationID {
						t.Fatal("missing persistent status contention")
					}
					return got, nil
				}
				c.pause = func(ctx context.Context, d time.Duration) {
					if d != launchWaitTick || managers != 0 || n.inspects != 0 || n.pauses >= 20 || statuses != 1+n.pauses {
						t.Fatal("unexpected pause in the shared status wait")
					}
					pause(ctx, d)
				}
				c.timeout = func(context.Context, time.Duration) (context.Context, context.CancelFunc) {
					t.Fatal("unexpected confirmation")
					return nil, nil
				}
				c.manager = func() localcell.ServiceAdapter {
					managers++
					if statuses != 21 || n.pauses != 20 {
						t.Fatal("manager construction preceded the exhausted status wait")
					}
					return manager()
				}
				register := tc.name != "start"
				wantManagers := 1
				if !register {
					wantManagers = 0
					c.manager = func() localcell.ServiceAdapter { t.Fatal("foreground queried manager"); return nil }
				}

				start := time.Now()
				got, err := c.run(ctx, r.Root, register)
				if err != tc.reason {
					t.Errorf("expected %s after the shared wait", tc.reason)
				}
				kind := ServiceDescriptorCut
				switch tc.name {
				case "descriptor-invalid", "record-other-login", "start":
					kind = ServiceDescriptorUnknown
				}
				if got != (ServiceResult{InstallationID: r.InstallationID, DirectoryAdvice: tc.advice, DescriptorKind: kind}) {
					t.Error("unexpected result fields or directory advice")
				}
				if elapsed := time.Since(start); elapsed != 20*launchWaitTick || statuses != 21 || managers != wantManagers ||
					n != (retryCounts{inspects: tc.inspects, pauses: 20}) {
					t.Errorf("unexpected wait or calls: elapsed=%s statuses=%d managers=%d counts=%+v", elapsed, statuses, managers, n)
				}
				if !maps.Equal(before, serviceTree(t, r.Root)) || !maps.Equal(contents, removeSnapshot(t, r.Root)) {
					t.Error("launch changed the installation")
				}
			})
		})
	}
}
