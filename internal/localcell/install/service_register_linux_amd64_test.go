package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"golang.org/x/sys/unix"
)

func TestServiceRegisterStatus(t *testing.T) {
	for _, tc := range []struct {
		name, action, admission string
		applies                 int
	}{
		{"repeat", "observe", "running", 0},
		{"applied", "health", "stopped", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			repeat := tc.applies == 0
			r, _ := serviceFixture(t)
			root := r.Root
			t.Setenv("HOME", t.TempDir())
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
			t.Setenv("WITSELF_HOME", t.TempDir())
			t.Setenv("DSH_HOME", t.TempDir())
			payload := removeStage(t, root)

			var manifest localcell.Manifest
			removeMust(t, json.Unmarshal(fixtureBytes(t, filepath.Join(root, "manifest.json")), &manifest))
			endpoint := "http://127.0.0.1:" + strconv.Itoa(manifest.Ports.ServerAPI)
			var serverAnswers, workerAnswers atomic.Int32
			answers := func() [2]int32 { return [2]int32{serverAnswers.Load(), workerAnswers.Load()} }
			health := func(count *atomic.Int32) int {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					count.Add(1)
					w.WriteHeader(http.StatusOK)
				}))
				t.Cleanup(server.Close)
				return server.Listener.Addr().(*net.TCPAddr).Port
			}
			startChildren := func() {
				manifest.Ports.ServerHealth = health(&serverAnswers)
				manifest.Ports.WorkerHealth = health(&workerAnswers)
				removeJSON(t, root, "manifest.json", manifest)
				pid := os.Getpid()
				start, alive := removeChildIdentity(t, pid)
				if !alive {
					t.Fatal("fixture process identity unavailable")
				}
				for _, component := range []string{"server", "worker", "postgres", "postmaster"} {
					removeProcess(t, root, component, pid, start)
				}
			}

			c := serviceDefaults()
			prepare := c.prepare
			if repeat {
				removeMust(t, prepare(ctx, root, r.InstallationID))
				cell, err := localcell.New(localcell.Config{Root: root})
				removeMust(t, err)
				removeMust(t, cell.SetServiceDesiredState(ctx, "running"))
				startChildren()
			}

			var prepares, plans, applies, ownedChecks int
			c.prepare = func(ctx context.Context, path, id string) error {
				prepares++
				return prepare(ctx, path, id)
			}
			bound := func(d localcell.ServiceDescriptor) bool {
				return d.Root == root && d.InstallationID == r.InstallationID && d.DesiredState == "running" &&
					d.Payload.Host == payload.Host && d.Payload.Generation == payload.Generation
			}
			m := retryManager{dir: filepath.Join(t.TempDir(), "systemd", "user")}
			m.inspect = func(d localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
				registered := repeat || applies == 1
				if registered {
					if !bound(d) || !reflect.DeepEqual(d, serviceDescriptor(t, root)) {
						t.Fatal("owned manager observation used the wrong descriptor")
					}
					ownedChecks++
				}
				return localcell.ServiceObservation{Available: true, Registered: registered, Owned: registered}, nil
			}
			var planned localcell.ServicePlan
			m.plan = func(d localcell.ServiceDescriptor) (localcell.ServicePlan, error) {
				plans++
				if !bound(d) || !reflect.DeepEqual(d, serviceDescriptor(t, root)) {
					t.Fatal("manager plan used the wrong descriptor")
				}
				planned = localcell.ServicePlan{Spec: d, RequiredPrivilege: "user", Observation: localcell.ServiceObservation{Available: true}}
				return planned, nil
			}
			m.apply = func(p localcell.ServicePlan) error {
				applies++
				if repeat || applies != 1 || !reflect.DeepEqual(p, planned) {
					t.Fatal("unexpected manager apply")
				}
				serviceGuards(t, root, false, true)
				startChildren()
				return nil
			}
			c.manager = func() localcell.ServiceAdapter { return m }

			var confirmCtx context.Context
			var expire context.CancelFunc
			var deadlines, pauses, pids, peers int
			c.timeout = func(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
				deadlines++
				if parent != ctx || d != 5*time.Minute || applies != tc.applies || deadlines != 1 {
					t.Fatal("incorrect confirmation deadline")
				}
				confirmCtx, expire = context.WithCancel(parent)
				return confirmCtx, expire
			}
			c.pause = func(callCtx context.Context, d time.Duration) {
				if callCtx != confirmCtx || d != 250*time.Millisecond || callCtx.Err() != nil || ctx.Err() != nil {
					t.Fatal("unexpected wait outside the live confirmation child")
				}
				pauses++
				expire()
			}
			const fixturePID = 42
			c.mainPID = func(callCtx context.Context, id string) int {
				pids++
				if callCtx != confirmCtx || id != r.InstallationID {
					t.Fatal("incorrect manager PID target")
				}
				return fixturePID
			}
			c.peer = func(callCtx context.Context, path string) int {
				peers++
				if callCtx != confirmCtx || path != root {
					t.Fatal("incorrect control peer target")
				}
				return fixturePID
			}
			var actions []string
			c.control = func(cell *localcell.Cell, callCtx context.Context, action string) (localcell.ServiceStatus, error) {
				actions = append(actions, action)
				d, err := cell.ServiceDescriptor()
				if callCtx != confirmCtx || err != nil || !bound(d) {
					t.Fatal("incorrect control binding")
				}
				return localcell.ServiceStatus{State: "running", DesiredState: d.DesiredState, Healthy: true, Generation: d.Payload.Generation}, nil
			}
			defaultStatus := c.status
			var admission, confirmation StatusResult
			var statusCalls, confirmationCalls int
			var confirmationAnswers [2]int32
			c.status = func(callCtx context.Context, path string) (StatusResult, error) {
				before := answers()
				result, err := defaultStatus(callCtx, path)
				statusCalls++
				switch callCtx {
				case ctx:
					admission = result
				case confirmCtx:
					confirmationCalls++
					confirmation = result
					after := answers()
					confirmationAnswers[0] += after[0] - before[0]
					confirmationAnswers[1] += after[1] - before[1]
				}
				return result, err
			}

			result, err := c.run(ctx, root, true)
			if prepares != tc.applies || plans != tc.applies || applies != tc.applies ||
				ownedChecks == 0 || deadlines != 1 || pids != 2 || peers != 2 || ctx.Err() != nil {
				t.Fatal("incorrect registration and manager evidence")
			}
			if !slices.Equal(actions, []string{tc.action}) {
				t.Fatal("incorrect confirmation control action")
			}
			if statusCalls != 2 || admission.State != tc.admission || admission.InstallationID != r.InstallationID ||
				confirmationCalls != 1 || confirmationAnswers != [2]int32{1, 1} {
				t.Fatal("confirmation did not receive both healthy child answers")
			}
			if confirmation.State != "running" || confirmation.InstallationID != r.InstallationID || confirmation.Endpoint != endpoint {
				t.Fatal("confirmation status did not match the running installation")
			}
			if _, err := os.Lstat(filepath.Join(root, "service", "lease.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("fixture host lease should be absent")
			}
			before := answers()
			public, publicErr := Status(ctx, root)
			if publicErr != nil || public.Ready || public.State != "running" || public.InstallationID != r.InstallationID ||
				public.Endpoint != endpoint || answers() != [2]int32{before[0] + 1, before[1] + 1} {
				t.Fatal("public status did not report running and unready after both healthy child answers")
			}
			if err != nil {
				t.Fatalf("registration confirmation failed: %v", err)
			}
			if result.InstallationID != r.InstallationID || result.Endpoint != endpoint || result.AlreadyHealthy != repeat || !confirmation.Ready {
				t.Fatal("registration confirmation returned the wrong result")
			}
			if pauses != 0 {
				t.Fatalf("confirmation pauses = %d, want 0", pauses)
			}
		})
	}
}

type testServiceManager struct {
	inspect func(localcell.ServiceDescriptor) (localcell.ServiceObservation, error)
	plan    func(localcell.ServiceDescriptor) (localcell.ServicePlan, error)
	apply   func(localcell.ServicePlan) error
}

func (testServiceManager) SystemdUnitPaths(d localcell.ServiceIdentity) (string, string) {
	return localcell.NewServiceAdapter().(systemdPaths).SystemdUnitPaths(d)
}

func (m testServiceManager) Inspect(_ context.Context, d localcell.ServiceIdentity) (localcell.ServiceObservation, error) {
	return m.inspect(d)
}
func (m testServiceManager) Plan(_ context.Context, d localcell.ServiceSpec) (localcell.ServicePlan, error) {
	return m.plan(d)
}
func (m testServiceManager) Apply(_ context.Context, p localcell.ServicePlan) error {
	return m.apply(p)
}
func (testServiceManager) Remove(context.Context, localcell.ServiceIdentity) error {
	panic("unexpected removal")
}

func TestServiceRegister(t *testing.T) {
	t.Run("unavailable-session", func(t *testing.T) {
		r, _ := serviceFixture(t)
		removeStage(t, r.Root)
		removeMust(t, serviceDefaults().prepare(t.Context(), r.Root, r.InstallationID))
		t.Setenv("HOME", t.TempDir())
		t.Setenv("XDG_CONFIG_HOME", t.TempDir())
		// The adapter uses absolute tool paths and rejects a missing session
		// before its first command. Also catch a switch to searching PATH.
		t.Setenv("XDG_RUNTIME_DIR", "")
		bin := t.TempDir()
		removeWrite(t, bin, "systemctl.calls", nil)
		tool := filepath.Join(bin, "systemctl")
		removeMust(t, os.WriteFile(tool, []byte("#!/bin/sh\necho called >> \"$0.calls\"\nexit 1\n"), 0700))
		t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
		_, err := Register(t.Context(), r.Root)
		if len(fixtureBytes(t, tool+".calls")) != 0 {
			t.Fatal("invoked systemctl without a user session")
		}
		if err != ServiceManagerUnavailable {
			t.Fatalf("Register without a user session returned %v", err)
		}
	})
	t.Run("pause", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			pause := serviceDefaults().pause
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			const delay = 10 * time.Millisecond
			start := time.Now()
			pause(ctx, delay)
			if elapsed := time.Since(start); elapsed != delay {
				t.Fatalf("pause took %s, want %s", elapsed, delay)
			}
			cancel()
			start = time.Now()
			pause(ctx, delay)
			if elapsed := time.Since(start); elapsed != 0 {
				t.Fatalf("cancelled pause took %s", elapsed)
			}
		})
	})
	t.Run("show", func(t *testing.T) {
		for _, raw := range []string{"", "ActiveState=active", "MainPID=42", "MainPID=2\nActiveState=inactive", "ActiveState=active\nMainPID=1", "ActiveState=active\nMainPID=0", "ActiveState=active\nMainPID=-2", "ActiveState=active\nMainPID=+3", "ActiveState=active\nMainPID=042", "MainPID=42\nActiveState=active\nMainPID=42", "MainPID=42\nActiveState=active\nActiveState=active", "MainPID=42\nActiveState=active\n\n"} {
			if parseUnitPID(raw) != 0 {
				t.Fatal("accepted ambiguous manager reply")
			}
		}
		if parseUnitPID("ActiveState=active\nMainPID=42\n") != 42 || parseUnitPID("MainPID=42\nActiveState=active") != 42 {
			t.Fatal("manager reply refused")
		}
		for raw, want := range map[string]int{"ActiveState=failed\nMainPID=0\n": unitFailed, "MainPID=0\nActiveState=failed": unitFailed,
			"ActiveState=deactivating\nMainPID=42": 0,
			"ActiveState=failed\nMainPID=42":       0, "ActiveState=failed\nMainPID=0\nMainPID=0": 0, "ActiveState=inactive\nMainPID=0": 0, "ActiveState=active\nMainPID=-1": 0} {
			if got := parseUnitPID(raw); got != want {
				t.Fatalf("manager reply %q gave %d", raw, got)
			}
		}
		home, dir := t.TempDir(), t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", "")
		t.Setenv("XDG_RUNTIME_DIR", dir)
		cmd := unitShow(t.Context(), removeID, "ActiveState,MainPID")
		if cmd == nil {
			for _, path := range []string{"/usr/bin/systemctl", "/bin/systemctl"} {
				if _, err := os.Stat(path); err == nil {
					t.Fatal("unexpected manager lookup failure")
				}
			}
			return
		}
		if (cmd.Path != "/usr/bin/systemctl" && cmd.Path != "/bin/systemctl") || !slices.Equal(cmd.Args[1:], []string{"--user", "show", "witself-cell-" + removeID + ".service", "--property=ActiveState,MainPID", "--no-pager"}) || !slices.Equal(cmd.Env, []string{"XDG_RUNTIME_DIR=" + dir, "DBUS_SESSION_BUS_ADDRESS=unix:path=" + dir + "/bus", "HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config")}) {
			t.Fatal("unexpected manager arguments or environment")
		}
	})
	r, _ := serviceFixture(t)
	root := r.Root
	payload := removeStage(t, root)
	base := serviceDefaults()
	const endpoint = "http://127.0.0.1:29991"
	for _, tc := range []struct {
		name    string
		want    ServiceReason
		applies int
		repeat  bool
	}{
		{"first", "", 1, false}, {"absent", "", 1, false}, {"foreign", ServiceConflict, 0, false},
		{"unavailable", ServiceManagerUnavailable, 0, false}, {"inspect-error", ServiceFailed, 0, false},
		{"stale", ServiceConflict, 0, false}, {"privilege", ServiceConflict, 0, false}, {"plan-foreign", ServiceConflict, 0, false}, {"plan-unavailable", ServiceManagerUnavailable, 0, false},
		{"plan-conflict", ServiceConflict, 0, false}, {"plan-handoff", ServiceConflict, 0, false}, {"plan-host", ServiceConflict, 0, false},
		{"apply-error", ServiceRegistrationFailed, 1, false}, {"apply-lost", ServiceRegistrationFailed, 1, false}, {"apply-owner", ServiceConflict, 1, false},
		{"cancel-inspect", ServiceCancelled, 0, false}, {"cancel-plan", ServiceCancelled, 0, false}, {"cancel-apply-error", ServiceCancelled, 1, false},
		{"cancel-apply", ServiceRegisteredUnhealthy, 1, false}, {"cancel-status", ServiceRegisteredUnhealthy, 1, false},
		{"early-exit", ServiceRegisteredUnhealthy, 1, false}, {"unit-failed", ServiceRegisteredUnhealthy, 1, false}, {"fails-late", ServiceRegisteredUnhealthy, 1, false}, {"deferred", "", 1, false}, {"generation", ServiceRegisteredUnhealthy, 1, false},
		{"peer", ServiceRegisteredUnhealthy, 1, false}, {"last-peer", ServiceRegisteredUnhealthy, 1, false}, {"replaced", ServiceRegisteredUnhealthy, 1, false},
		{"unhealthy", ServiceRegisteredUnhealthy, 1, false}, {"desired", ServiceRegisteredUnhealthy, 1, false}, {"state", ServiceRegisteredUnhealthy, 1, false},
		{"inflight", ServiceRegisteredUnhealthy, 1, false}, {"status-busy", "", 1, false}, {"status-not-ready", "", 1, false}, {"status-error", ServiceStatusUnavailable, 1, false},
		{"no-endpoint", ServiceStatusUnavailable, 1, false}, {"id", ServiceConflict, 1, false}, {"descriptor", ServiceConflict, 1, false},
		{"manager-gap", "", 1, false}, {"cancel-control", ServiceRegisteredUnhealthy, 1, false},
		{"cancel-pid", ServiceRegisteredUnhealthy, 1, false}, {"cancel-peer", ServiceRegisteredUnhealthy, 1, false},
		{"lost-unit", ServiceRegisteredUnhealthy, 1, false}, {"lost-owner", ServiceConflict, 1, false},
		{"inactive", "", 1, false}, {"inactive-foreground", ServiceBusy, 0, false}, {"busy-unregistered", ServiceBusy, 0, false},
		{"failed-before", "", 1, false}, {"repeat", "", 0, true}, {"repeat-busy", "", 0, true}, {"repeat-tick", "", 0, true}, {"repeat-timeout", ServiceBusy, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			home := t.TempDir()
			t.Setenv("WITSELF_HOME", home)
			dsh := t.TempDir()
			t.Setenv("DSH_HOME", dsh)
			inactive := tc.name == "inactive" || tc.name == "inactive-foreground"
			owned := tc.repeat || inactive || tc.name == "failed-before"
			var old localcell.ServiceDescriptor
			if tc.name != "first" {
				// Focused -run cases also start with settled running intent.
				removeMust(t, base.prepare(ctx, root, r.InstallationID))
				cell, err := localcell.New(localcell.Config{Root: root})
				removeMust(t, err)
				removeMust(t, cell.SetServiceDesiredState(ctx, "running"))
				old = serviceDescriptor(t, root)
				if tc.name == "inactive-foreground" || tc.repeat {
					removeHeld(t, root, ".service-host.lock")
				}
			}
			before := serviceTree(t, root)
			c := base
			var events []string
			var applies, controls, peers, pids, checks, pauses, prepares, clocks int
			var admissionPauses int
			busyAdmission := tc.name == "busy-unregistered" || tc.name == "repeat-busy"
			admissionChecks := 1
			if busyAdmission {
				admissionChecks += 20
			}
			var plan localcell.ServicePlan
			var expire context.CancelFunc
			m := testServiceManager{}
			m.inspect = func(d localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
				events = append(events, "inspect")
				if !reflect.DeepEqual(d, serviceDescriptor(t, root)) {
					t.Fatal("stale inspect")
				}
				o := localcell.ServiceObservation{Available: true, Registered: true, Owned: true}
				if applies == 0 {
					if !owned && tc.name != "foreign" {
						o.Registered = false
						o.Owned = false
					}
					switch tc.name {
					case "foreign":
						o.Owned = false
					case "unavailable":
						return o, fmt.Errorf("wrapped: %w", localcell.ErrServiceManagerUnavailable)
					case "inspect-error":
						return o, errors.New("redact")
					case "cancel-inspect":
						cancel()
					}
				} else {
					switch tc.name {
					case "manager-gap":
						if controls == 1 {
							return o, localcell.ErrServiceManagerUnavailable
						}
					case "lost-unit":
						o.Registered = false
						o.Owned = false
					case "lost-owner":
						o.Owned = false
					case "descriptor":
						d.Revision++
						removeJSON(t, root, removeDescriptor, d)
					}
				}
				return o, nil
			}
			m.plan = func(d localcell.ServiceDescriptor) (localcell.ServicePlan, error) {
				events = append(events, "plan")
				serviceGuards(t, root, true, true)
				if !reflect.DeepEqual(d, serviceDescriptor(t, root)) || d.DesiredState != "running" || d.Revision != max(uint64(1), old.Revision)+1 {
					t.Fatal("plan did not receive fresh revision")
				}
				plan = localcell.ServicePlan{Spec: d, RequiredPrivilege: "user", Observation: localcell.ServiceObservation{Available: true}}
				switch tc.name {
				case "inactive":
					plan.Observation.Registered, plan.Observation.Owned = true, true
				case "plan-conflict":
					return plan, fmt.Errorf("wrapped: %w", localcell.ErrServiceOwnershipConflict)
				case "plan-handoff", "plan-host":
					name := ".service-host.lock"
					if tc.name == "plan-handoff" {
						name = "payload/.handoff.lock"
					}
					removeMust(t, os.Remove(filepath.Join(root, name)))
					removeWrite(t, root, name, nil)
				case "stale":
					plan.Spec.Revision--
				case "privilege":
					plan.RequiredPrivilege = "system"
				case "plan-foreign":
					plan.Observation.Registered = true
				case "plan-unavailable":
					plan.Observation.Available = false
				case "cancel-plan":
					cancel()
				}
				return plan, nil
			}
			m.apply = func(p localcell.ServicePlan) error {
				events = append(events, "apply")
				applies++
				if applies > tc.applies {
					t.Fatal("unexpected Apply")
				}
				serviceGuards(t, root, false, true)
				if !reflect.DeepEqual(plan, p) || !errors.Is(base.prepare(ctx, root, r.InstallationID), trust.ReasonInstallationBusy) {
					t.Fatal("Apply handoff not exclusive")
				}
				raw, err := localcell.RenderSystemdUserUnit(p.Spec)
				want := "[Unit]\nDescription=Witself local cell witself-cell-" + removeID + ".service\n\n[Service]\nType=simple\nEnvironment=WITSELF_RUNTIME=local\nEnvironment=WITSELF_LOCALCELL_INSTALLATION=" + removeID + "\nExecStart=\"" + payload.Host + "\"\nRestart=no\nKillMode=mixed\nTimeoutStopSec=90s\n\n[Install]\nWantedBy=default.target\n"
				if err != nil || string(raw) != want {
					t.Fatal("rendered unit differs")
				}
				switch tc.name {
				case "apply-error":
					return errors.New("private")
				case "apply-lost":
					return fmt.Errorf("%w: post_enable: %w", localcell.ErrServiceRegistrationFailed, localcell.ErrServiceManagerUnavailable)
				case "apply-owner":
					return fmt.Errorf("wrapped: %w", localcell.ErrServiceOwnershipConflict)
				case "cancel-apply-error":
					cancel()
					return localcell.ErrServiceRegistrationFailed
				case "cancel-apply":
					cancel()
				}
				return nil
			}
			c.manager = func() localcell.ServiceAdapter { return m }
			c.status = func(ctx context.Context, path string) (StatusResult, error) {
				events = append(events, "status")
				checks++
				if checks <= admissionChecks {
					s, err := Status(ctx, path)
					if busyAdmission {
						s.State = "busy"
					}
					return s, err
				}
				s := StatusResult{InstallationID: removeID, Ready: true, State: "running", Endpoint: endpoint}
				switch tc.name {
				case "status-busy", "repeat-busy":
					if checks == admissionChecks+1 {
						s.State = "busy"
					}
				case "status-not-ready":
					s.Ready = checks != 2
				case "status-error":
					return StatusResult{}, StatusUnreadable
				case "no-endpoint":
					s.Endpoint = ""
				case "id":
					s.InstallationID = "different"
				case "cancel-status":
					cancel()
				}
				return s, nil
			}
			c.prepare = func(ctx context.Context, path, installationID string) error {
				events = append(events, "prepare")
				prepares++
				if tc.repeat || ctx.Err() != nil {
					t.Fatal("repeat or cancelled call reached Prepare")
				}
				return base.prepare(ctx, path, installationID)
			}
			c.timeout = func(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
				clocks++
				if d != 5*time.Minute || parent != ctx || (!owned && applies != 1) {
					t.Fatal("incorrect confirmation deadline")
				}
				var child context.Context
				child, expire = context.WithCancel(parent)
				return child, expire
			}
			c.pause = func(ctx context.Context, d time.Duration) {
				if d == launchWaitTick {
					if !busyAdmission || ctx.Err() != nil || admissionPauses >= 20 || checks != admissionPauses+1 || clocks != 0 || len(events) != checks {
						t.Fatal("unexpected admission pause")
					}
					admissionPauses++
					return
				}
				if d != 250*time.Millisecond || ctx.Err() != nil {
					t.Fatal("retry timing")
				}
				pauses++
				if pauses >= 2 {
					expire()
				}
			}
			c.mainPID = func(_ context.Context, id string) int {
				events = append(events, "pid")
				pids++
				if tc.name == "cancel-pid" {
					cancel()
				}
				if id != removeID {
					t.Fatal("manager target")
				}
				if applies == 1 {
					serviceGuards(t, root, false, false)
				}
				if inactive && applies == 0 || tc.name == "early-exit" {
					return 0
				}
				if tc.name == "unit-failed" || tc.name == "failed-before" && applies == 0 || tc.name == "fails-late" && pids > 1 {
					return unitFailed
				}
				if tc.name == "replaced" && pids%2 == 0 {
					return 43
				}
				return 42
			}
			c.peer = func(_ context.Context, path string) int {
				events = append(events, "peer")
				peers++
				if tc.name == "cancel-peer" {
					cancel()
				}
				if path != root {
					t.Fatal("peer target")
				}
				if tc.name == "peer" || tc.name == "last-peer" && peers%2 == 0 || tc.name == "replaced" && pids%2 == 0 {
					return 43
				}
				return 42
			}
			c.control = func(_ *localcell.Cell, _ context.Context, action string) (localcell.ServiceStatus, error) {
				events = append(events, action)
				controls++
				if tc.name == "cancel-control" {
					cancel()
				}
				if tc.repeat && action != "observe" || !tc.repeat && (action != "health" || applies != 1) {
					t.Fatal("incorrect control action")
				}
				h := localcell.ServiceStatus{State: "running", DesiredState: "running", Healthy: true, Generation: payload.Generation}
				switch tc.name {
				case "deferred":
					if controls == 1 {
						return h, errors.New("deferred")
					}
				case "generation":
					h.Generation = "different"
				case "unhealthy":
					h.Healthy = false
				case "desired":
					h.DesiredState = "stopped"
				case "state":
					h.State = "stopped"
				case "repeat-tick":
					h.WorkInFlight = controls == 1
				case "inflight", "repeat-timeout":
					h.WorkInFlight = true
				}
				return h, nil
			}
			// Directory watches are not recursive. Watch the token parent too.
			account := filepath.Join(home, "tokens", "accounts", "default")
			removeWrite(t, home, "config.json", []byte(`{"accounts":{"default":{"id":"account"}}}`))
			removeWrite(t, account, "owner.token", []byte("invented-test-value"))
			saved := serviceTree(t, home)
			watch, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
			removeMust(t, err)
			defer func() { _ = unix.Close(watch) }()
			for _, dir := range []string{home, account, dsh} {
				_, err := unix.InotifyAddWatch(watch, dir, unix.IN_OPEN|unix.IN_ACCESS|unix.IN_CREATE|unix.IN_DELETE|unix.IN_MODIFY)
				removeMust(t, err)
			}
			got, err := c.run(ctx, root, true)
			if _, readErr := unix.Read(watch, make([]byte, 4096)); !errors.Is(readErr, unix.EAGAIN) {
				t.Fatal("unexpected account directory access")
			}
			if tc.name == "cancel-pid" && peers != 0 || tc.name == "cancel-peer" && controls != 0 || tc.name == "cancel-control" && pids != 1 {
				t.Fatal("work after cancellation")
			}
			// A focused repeat can be the first registration on this fixture.
			path := filepath.Join(root, registrationRecord)
			_, recorded := before[path]
			backfill := tc.repeat && tc.want == "" && !recorded
			if backfill {
				before[path] = serviceTree(t, root)[path]
			}
			if applies != tc.applies || got.InstallationID != removeID || got.MayHaveChanged != (backfill || prepares != 0 && tc.name != "inactive-foreground") {
				t.Fatalf("unexpected effects %v", events)
			}
			wantClocks := 1
			if inactive || tc.name == "failed-before" {
				wantClocks++ // confirm once before Apply and again afterwards
			}
			if tc.want != "" {
				if err != tc.want || got.Endpoint != "" || got.AlreadyHealthy {
					t.Fatalf("expected %s without success, got %v", tc.want, err)
				}
			} else if err != nil || got.Endpoint != endpoint || got.AlreadyHealthy != tc.repeat || clocks != wantClocks {
				t.Fatalf("success must use last endpoint and correct repeat flag, got %v", err)
			}
			if busyAdmission && (admissionPauses != 20 || len(events) <= admissionChecks || events[admissionChecks] != "inspect") {
				t.Fatal("manager inspection must follow persistent status contention")
			}
			if tc.name == "busy-unregistered" && (checks != 21 || len(events) != 22 || pauses != 0 || prepares != 0 || clocks != 0) {
				t.Fatal("busy unregistered service went beyond manager inspection")
			}
			if tc.name == "repeat-busy" && checks != 23 {
				t.Fatal("expected two further confirmation statuses")
			}
			if inactive && (pauses != 0 || !slices.Equal(events[:min(4, len(events))], []string{"status", "inspect", "pid", "prepare"})) {
				t.Fatalf("inactive unit should proceed directly to Prepare, events=%v pauses=%d", events, pauses)
			}
			if tc.name == "first" && !slices.Equal(events, []string{"status", "prepare", "plan", "apply", "pid", "peer", "health", "pid", "peer", "inspect", "status"}) {
				t.Fatalf("registration order %v", events)
			}
			if tc.name == "repeat" && !slices.Equal(events, []string{"status", "inspect", "pid", "peer", "observe", "pid", "peer", "inspect", "status"}) {
				t.Fatalf("repeat order %v", events)
			}
			if (tc.name == "manager-gap" || tc.name == "deferred" || tc.name == "repeat-tick" || tc.name == "status-busy" || tc.name == "status-not-ready" || tc.name == "repeat-busy") && (controls != 2 || pauses != 1) {
				t.Fatalf("want two control calls and one pause, got %d and %d", controls, pauses)
			}
			if tc.name == "unit-failed" && pauses != 0 || tc.name == "fails-late" && pauses != 1 {
				t.Fatal("waited for a unit that had failed")
			}
			if (tc.repeat || !got.MayHaveChanged) && !maps.Equal(before, serviceTree(t, root)) {
				t.Fatal("read-only call changed files")
			}
			if !maps.Equal(saved, serviceTree(t, home)) {
				t.Fatal("saved sign-in changed")
			}
		})
		serviceGuards(t, root, false, false)
	}
}

func TestServiceRegistrationRecord(t *testing.T) {
	r, manager := serviceFixture(t)
	home := removeLogin(t, r.Root)
	removeStage(t, r.Root)
	c := serviceDefaults()
	path := filepath.Join(r.Root, "service", "registered")
	unit := filepath.Join(home, "old-session", "systemd", "user", removeUnit)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "old-session"))
	t.Run("blocked", func(t *testing.T) {
		removeMust(t, os.MkdirAll(path, 0700))
		defer func() { removeMust(t, os.Remove(path)) }()
		before := removeSnapshot(t, filepath.Dir(r.Root))
		c.manager = func() localcell.ServiceAdapter {
			t.Fatal("contacted manager with a blocked registration record")
			return nil
		}
		if _, err := c.run(t.Context(), r.Root, true); err != ServiceConflict {
			t.Fatalf("blocked registration returned %v", err)
		}
		if !maps.Equal(before, removeSnapshot(t, filepath.Dir(r.Root))) {
			t.Fatal("blocked registration changed the cell or login")
		}
	})
	removeMust(t, c.prepare(t.Context(), r.Root, r.InstallationID))
	plan := func(d localcell.ServiceDescriptor) (localcell.ServicePlan, error) {
		return localcell.ServicePlan{Spec: d, RequiredPrivilege: "user", Observation: localcell.ServiceObservation{Available: true}}, nil
	}
	t.Run("owner", func(t *testing.T) {
		removeHeld(t, r.Root, ".owner.lock")
		before := removeSnapshot(t, filepath.Dir(r.Root))
		if _, err := recordRegistration(t.Context(), serviceDescriptor(t, r.Root), localcell.NewServiceAdapter(), nil, func() error { return nil }); !errors.Is(err, lockfile.ErrBusy) || !maps.Equal(before, removeSnapshot(t, filepath.Dir(r.Root))) {
			t.Fatal("published outside descriptor exclusion")
		}
	})
	t.Run("publication", func(t *testing.T) {
		var before map[string]removeEntry
		m := testServiceManager{
			inspect: func(localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
				return localcell.ServiceObservation{Available: true}, nil
			},
			plan: func(d localcell.ServiceDescriptor) (localcell.ServicePlan, error) {
				// Fail publication after the launch path has prepared running intent.
				serviceGuards(t, r.Root, true, true)
				dir := filepath.Dir(path)
				removeMust(t, os.Chmod(dir, 0500))
				t.Cleanup(func() { removeMust(t, os.Chmod(dir, 0700)) })
				before = removeSnapshot(t, filepath.Dir(r.Root))
				return plan(d)
			},
			apply: func(localcell.ServicePlan) error {
				t.Fatal("attempted unit write or enable after publication failed")
				return nil
			},
		}
		calls := serviceDefaults()
		calls.manager = func() localcell.ServiceAdapter { return m }
		if _, err := calls.run(t.Context(), r.Root, true); err != ServiceRegistrationFailed || before == nil || !maps.Equal(before, removeSnapshot(t, filepath.Dir(r.Root))) {
			t.Fatal("publication failure did not preserve the cell and login")
		}
	})
	t.Run("stopped", func(t *testing.T) {
		m := testServiceManager{plan: plan}
		enabled := false
		m.inspect = func(localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
			return localcell.ServiceObservation{Available: true, Registered: enabled, Owned: enabled}, nil
		}
		m.apply = func(plan localcell.ServicePlan) error {
			serviceGuards(t, r.Root, false, true)
			info, err := os.Lstat(path)
			if err != nil || info.Mode() != 0600 {
				t.Fatal("missing private record before unit creation")
			}
			raw, err := localcell.RenderSystemdUserUnit(plan.Spec)
			removeMust(t, err)
			removeWrite(t, home, filepath.Join("old-session", "systemd", "user", removeUnit), raw)
			enabled = true
			return nil
		}
		c.manager = func() localcell.ServiceAdapter { return m }
		c.mainPID = func(context.Context, string) int { return 42 }
		c.peer = c.mainPID
		c.control = func(*localcell.Cell, context.Context, string) (localcell.ServiceStatus, error) {
			return localcell.ServiceStatus{Healthy: true, State: "running", DesiredState: "running", Generation: serviceDescriptor(t, r.Root).Payload.Generation}, nil
		}
		c.status = func(context.Context, string) (StatusResult, error) {
			return StatusResult{InstallationID: r.InstallationID, Ready: true, State: "running", Endpoint: "http://127.0.0.1:29991"}, nil
		}
		_, err := c.run(t.Context(), r.Root, true)
		removeMust(t, err)
		cell, err := localcell.New(localcell.Config{Root: r.Root})
		removeMust(t, err)
		removeMust(t, cell.SetServiceDesiredState(t.Context(), "stopped"))
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
		if !enabled || slices.Contains(removeUnitDirectories(), filepath.Dir(unit)) {
			t.Fatal("expected a registered unit outside the current search path")
		}
		_, err = os.Stat(unit)
		removeMust(t, err)
		manager.inspectErr = localcell.ErrServiceManagerUnavailable
		removeUnchanged(t.Context(), t, r, RemoveManagerUnavailable, "account")
	})
}
