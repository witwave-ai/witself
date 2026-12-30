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
	"strings"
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
					w.Header().Set("X-Witself-Process-ID", strconv.Itoa(os.Getpid()))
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
					d.Payload.Host == filepath.Join(root, "witself-service-host") && d.Payload.Generation == r.InstallationID+"-1"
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
				return localcell.ServiceStatus{State: "running", DesiredState: d.DesiredState, Healthy: true, Generation: payload.Generation}, nil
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

func TestServiceRegisterBindingRepeat(t *testing.T) {
	for _, row := range []struct {
		name, binding, host string
		want                error
		prepare, changed    bool
	}{
		{"healthy", "right", "healthy", nil, false, false},
		{"predecessor", "predecessor", "healthy", nil, false, false},
		{"pred_rev", "predecessor_revision", "healthy", ServiceConflict, false, false},
		{"reported_t", "predecessor", "old_busy", ServiceBusy, false, false},
		{"old_revision", "revision", "healthy", ServiceConflict, false, false},
		{"older", "older", "healthy", ServiceConflict, false, false},
		{"no_binding", "absent", "healthy", ServiceConflict, false, false},
		{"damaged", "damaged", "healthy", ServiceConflict, false, false},
		{"foreign", "link", "healthy", ServiceConflict, false, false},
		{"other", "generation", "healthy", ServiceConflict, false, false},
		{"other_busy", "generation", "live_busy", ServiceConflict, false, false},
		{"edited", "right", "edited", nil, false, false},
		{"dead", "right", "dead", ServiceRegisteredUnhealthy, true, true},
		{"dead_absent", "absent", "dead", ServiceConflict, false, false},
		{"dead_damaged", "damaged", "dead", ServiceConflict, false, false},
		{"dead_foreign", "link", "dead", ServiceConflict, false, false},
		{"dead_other", "generation", "dead", ServiceConflict, true, true},
		{"dead_revision", "revision", "dead", ServiceConflict, true, true},
		{"manager_down", "absent", "unavailable", ServiceManagerUnavailable, false, false},
		{"busy", "absent", "busy", ServiceBusy, false, false},
		{"fault", "right", "fault", ServiceStateRefused, false, false},
		{"pred_fault", "predecessor", "fault", ServiceStateRefused, false, false},
		{"lost_fault", "absent", "fault", ServiceConflict, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _ := serviceFixture(t)
			first, activateNext := removeStageWithSuccessor(t, r.Root, nil)
			payload := first
			removeLogin(t, r.Root)
			c := serviceDefaults()
			removeMust(t, c.prepare(t.Context(), r.Root, r.InstallationID))
			d := serviceDescriptor(t, r.Root)
			d.DesiredState, d.Revision = "running", d.Revision+1
			if row.host == "edited" {
				d.Payload.Generation = "edited-placeholder"
			}
			removeJSON(t, r.Root, removeDescriptor, d)
			switch row.binding {
			case "predecessor", "predecessor_revision":
				previous := serviceActiveRecord(t, r.Root)
				payload = activateNext()
				if row.binding == "predecessor_revision" {
					previous.ActivationRevision++
					serviceWriteBinding(t, r.Root, previous)
				}
			case "older":
				activateNext()
				payload = activateNext()
				registerEntryLink(t, r.Root, payload)
			default:
				changeServiceBinding(t, r.Root, row.binding)
			}
			var prepares, plans, applies, controls int
			if row.host == "healthy" || row.host == "fault" || row.host == "old_busy" || row.host == "live_busy" {
				removeHeld(t, r.Root, ".service-host.lock")
			}
			manager := testServiceManager{
				inspect: func(localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
					return localcell.ServiceObservation{Available: row.host != "unavailable", Registered: true, Owned: true}, nil
				},
				plan: func(d localcell.ServiceDescriptor) (localcell.ServicePlan, error) {
					plans++
					if row.name != "dead" {
						t.Fatal("unexpected Plan after a binding refusal or healthy repeat")
					}
					return localcell.ServicePlan{Spec: d, RequiredPrivilege: "user", Observation: localcell.ServiceObservation{Available: true}}, nil
				},
				apply: func(localcell.ServicePlan) error { applies++; return nil },
			}
			paths := plannedPaths(manager, d)
			removeWrite(t, r.Root, registrationRecord, []byte("v1\x00"+paths.unit+"\x00"+paths.link))
			before := serviceTree(t, r.Root)
			c.manager = func() localcell.ServiceAdapter { return manager }
			prepare := c.prepare
			c.prepare = func(ctx context.Context, path, id string) error {
				prepares++
				if !row.prepare {
					t.Fatal("repeat refused or confirmed too late")
				}
				return prepare(ctx, path, id)
			}
			c.pause = func(context.Context, time.Duration) {}
			c.status = func(context.Context, string) (StatusResult, error) {
				state := "running"
				if controls == 0 && (row.host == "busy" || row.host == "old_busy" || row.host == "live_busy") {
					state = "busy"
				}
				return StatusResult{InstallationID: r.InstallationID, State: state, Ready: true, Endpoint: "ready"}, nil
			}
			c.mainPID = func(context.Context, string) int {
				if applies != 0 {
					return unitFailed
				}
				if row.host == "dead" {
					return 0
				}
				return 42
			}
			c.peer = c.mainPID
			c.control = func(*localcell.Cell, context.Context, string) (localcell.ServiceStatus, error) {
				controls++
				if row.binding == "absent" || row.binding == "damaged" || row.binding == "link" {
					t.Fatal("repeat queried a host without a usable binding")
				}
				state := "running"
				if row.host == "fault" {
					state = "faulted"
				}
				reported := payload.Generation
				if row.host == "old_busy" {
					reported = first.Generation
				}
				return localcell.ServiceStatus{State: state, DesiredState: "running", Healthy: state == "running", Generation: reported}, nil
			}
			got, err := c.run(t.Context(), r.Root, true)
			if err != row.want || (prepares != 0) != row.prepare || got.MayHaveChanged != row.changed ||
				got.DescriptorKind != ServiceDescriptorCut || got.AlreadyHealthy != (row.want == nil) || got.Faulted != (row.want == ServiceStateRefused) {
				t.Fatalf("repeat got %+v, %v after %d observations", got, err, controls)
			}
			if row.name == "edited" && controls != 1 {
				t.Fatalf("repeat with the edited placeholder queried its host %d times, want once", controls)
			}
			if row.name == "dead" {
				if plans != 1 || applies != 1 {
					t.Fatal("dead registered host did not reach Apply exactly once")
				}
			} else if plans+applies != 0 || !maps.Equal(before, serviceTree(t, r.Root)) {
				t.Fatal("repeat changed the existing registration or requested state")
			}
		})
	}
}

func registerEntryLink(t *testing.T, root string, payload localcell.ServicePayload) {
	t.Helper()
	text, err := filepath.Rel(root, payload.Host)
	removeMust(t, err)
	entry := filepath.Join(root, "witself-service-host")
	removeMust(t, os.Remove(entry))
	removeMust(t, os.Symlink(text, entry))
}

func TestRegisterEntry(t *testing.T) {
	for _, phase := range []struct {
		name    string
		applies int
		refused error
	}{
		{"repeat", 0, ServiceConflict},
		{"applied", 1, ServiceRegisteredUnhealthy},
	} {
		applied := phase.applies > 0
		for _, row := range []struct {
			name    string
			healthy bool
		}{
			{"active", true},
			{"predecessor", true},
			{"dangling", true},
			{"missing", false},
			{"foreign", false},
			{"wrong_text", false},
			{"older", false},
			{"unreadable", false},
		} {
			t.Run(phase.name+"/"+row.name, func(t *testing.T) {
				r, _ := serviceFixture(t)
				root, ctx := r.Root, t.Context()
				oldest, next := removeStageWithSuccessor(t, root, nil)
				previous := next()
				active := next()
				registerEntryLink(t, root, active)
				c := serviceDefaults()
				var tree map[string]removeEntry
				changeEntry := func() {
					entry := filepath.Join(root, "witself-service-host")
					switch row.name {
					case "predecessor":
						registerEntryLink(t, root, previous)
					case "dangling":
						dir := filepath.Dir(active.Host)
						info, err := os.Stat(dir)
						removeMust(t, err)
						removeMust(t, os.Chmod(dir, 0700))
						removeMust(t, os.Remove(active.Host))
						removeMust(t, os.Chmod(dir, info.Mode().Perm()))
					case "missing":
						removeMust(t, os.Remove(entry))
					case "foreign":
						removeMust(t, os.Remove(entry))
						removeWrite(t, root, "witself-service-host", nil)
					case "wrong_text":
						other := active
						other.Host += ".other"
						registerEntryLink(t, root, other)
					case "older":
						registerEntryLink(t, root, oldest)
					}
					removeHeld(t, root, ".service-host.lock")
					tree = serviceTree(t, root)
				}
				var applies, controls int
				m := retryManager{dir: filepath.Join(t.TempDir(), "systemd", "user")}
				m.inspect = func(localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
					registered := !applied || applies > 0
					return localcell.ServiceObservation{Available: true, Registered: registered, Owned: registered}, nil
				}
				m.plan = func(d localcell.ServiceDescriptor) (localcell.ServicePlan, error) {
					return localcell.ServicePlan{Spec: d, RequiredPrivilege: "user", Observation: localcell.ServiceObservation{Available: true}}, nil
				}
				m.apply = func(localcell.ServicePlan) error {
					applies++
					changeEntry()
					return nil
				}
				if !applied {
					removeMust(t, c.prepare(ctx, root, r.InstallationID))
					d := serviceDescriptor(t, root)
					d.DesiredState, d.Revision = "running", d.Revision+1
					removeJSON(t, root, removeDescriptor, d)
					removeWrite(t, root, registrationRecord, []byte(plannedPaths(m, d).encode()))
					changeEntry()
				}
				if row.name == "unreadable" {
					read := c.activation
					c.activation = func(path, id string) (trust.RegistrationActivation, error) {
						pair, err := read(path, id)
						if err != nil || !pair.EntryMatches() {
							t.Fatal("fixture did not supply an accepted entry and journal")
						}
						pair.EntryRead = false
						return pair, nil
					}
				}
				c.manager = func() localcell.ServiceAdapter { return m }
				c.mainPID = func(context.Context, string) int { return 42 }
				c.peer = c.mainPID
				c.status = func(context.Context, string) (StatusResult, error) {
					return StatusResult{InstallationID: r.InstallationID, State: "running", Ready: true, Endpoint: "ready"}, nil
				}
				c.control = func(_ *localcell.Cell, _ context.Context, action string) (localcell.ServiceStatus, error) {
					controls++
					if action != "observe" && action != "health" || (action == "health") != applied {
						t.Fatal("unexpected host question")
					}
					return localcell.ServiceStatus{State: "running", DesiredState: "running", Healthy: true, Generation: active.Generation}, nil
				}
				c.pause = func(context.Context, time.Duration) { t.Fatal("stable entry triggered a retry") }

				got, err := c.run(ctx, root, true)
				want := ServiceResult{InstallationID: r.InstallationID, MayHaveChanged: applied, DescriptorKind: ServiceDescriptorCut}
				if applied {
					want.DescriptorKind = ServiceDescriptorNone
				}
				wantErr := phase.refused
				if row.healthy {
					want.Endpoint, want.AlreadyHealthy, wantErr = "ready", !applied, nil
				}
				if err != wantErr || got != want || controls != 1 || applies != phase.applies {
					t.Fatalf("registration gave %+v, %v with %d applies and %d questions, want %+v, %v",
						got, err, applies, controls, want, wantErr)
				}
				if !maps.Equal(tree, serviceTree(t, root)) {
					t.Fatal("confirmation changed the entry or installation records")
				}
			})
		}
	}
}

type testEnablementManager struct {
	retryManager
	repair func(context.Context, localcell.ServiceDescriptor) (bool, error)
}

func (m testEnablementManager) RepairEnablement(ctx context.Context, d localcell.ServiceDescriptor) (bool, error) {
	return m.repair(ctx, d)
}

func TestServiceRegisterEnablement(t *testing.T) {
	for _, row := range []struct {
		name                    string
		publish, changed        bool
		wantPauses, wantRepairs int
		repairErr, wantErr      error
		cut                     string
	}{
		{name: "existing", wantRepairs: 1},
		{name: "repaired", changed: true, wantRepairs: 1},
		{name: "published", publish: true, wantRepairs: 1},
		{name: "wait", changed: true, wantPauses: 1, wantRepairs: 2},
		// After a possible write the loop reports busy and retains MayHaveChanged.
		{name: "changed_locked", changed: true, wantRepairs: 1, repairErr: localcell.ErrLocked, wantErr: ServiceBusy},
		// Only an unchanged repair returning the bare sentinel can retry.
		{name: "wrapped_locked", wantRepairs: 1, repairErr: fmt.Errorf("repair: %w", localcell.ErrLocked), wantErr: ServiceBusy},
		{name: "exhausted", wantPauses: 20, wantRepairs: 21, wantErr: ServiceBusy},
		{name: "cancelled", wantPauses: 1, wantRepairs: 1, wantErr: ServiceCancelled},
		{name: "failed", changed: true, wantRepairs: 1, repairErr: localcell.ErrServiceRegistrationFailed, wantErr: ServiceRegistrationFailed},
		{name: "refused", wantRepairs: 1, repairErr: localcell.ErrServiceOwnershipConflict, wantErr: ServiceConflict},
		{name: "publish_refused", publish: true, wantRepairs: 1, repairErr: localcell.ErrServiceOwnershipConflict, wantErr: ServiceConflict},
		{name: "sync_line", cut: "line", wantErr: ServiceUnfinished},
		{name: "sync_fence", cut: "fence", wantErr: ServiceStateRefused},
		{name: "publish_line", publish: true, cut: "line", wantErr: ServiceUnfinished},
		{name: "publish_fence", publish: true, cut: "fence", wantErr: ServiceStateRefused},
		{name: "start", wantErr: ServiceBusy},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r, _ := serviceFixture(t)
			home := removeLogin(t, r.Root)
			payload := removeStage(t, r.Root)
			c := serviceDefaults()
			removeMust(t, c.prepare(ctx, r.Root, r.InstallationID))
			cell, err := localcell.New(localcell.Config{Root: r.Root})
			removeMust(t, err)
			removeMust(t, cell.SetServiceDesiredState(ctx, "running"))
			d := serviceDescriptor(t, r.Root)
			removeHeld(t, r.Root, ".service-host.lock")

			register := row.name != "start"
			m := testEnablementManager{retryManager: retryManager{dir: filepath.Join(home, "config", "systemd", "user")}}
			paths := plannedPaths(m, d)
			if !row.publish {
				removeWrite(t, r.Root, registrationRecord, []byte(paths.encode()))
			}
			var observations, repairs, pauses int
			var owner *lockfile.Guard
			m.inspect = func(got localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
				if !reflect.DeepEqual(got, d) || repairs != 0 {
					t.Fatal("unexpected ownership observation")
				}
				return localcell.ServiceObservation{Available: true, Registered: true, Owned: true}, nil
			}
			m.plan = func(localcell.ServiceDescriptor) (localcell.ServicePlan, error) {
				t.Fatal("healthy register planned a new launch")
				return localcell.ServicePlan{}, nil
			}
			m.apply = func(localcell.ServicePlan) error {
				t.Fatal("healthy register applied a new launch")
				return nil
			}
			m.repair = func(callCtx context.Context, got localcell.ServiceDescriptor) (bool, error) {
				if callCtx != ctx || !reflect.DeepEqual(got, d) || observations != 1 {
					t.Fatal("repaired enablement without the confirmed host and descriptor")
				}
				if record, err := readRegistration(r.Root, r.InstallationID); err != nil || record != paths {
					t.Fatal("repaired enablement before publishing the registration paths")
				}
				serviceGuard(t, r.Root, ".service-host.lock", true)
				repairs++
				if row.wantPauses > 0 && repairs == 1 {
					// Model an owner arriving between publication and adapter admission.
					guard, err := lockfile.AcquireExisting(callCtx, r.Root, ".owner.lock")
					removeMust(t, err)
					owner = guard
					t.Cleanup(func() { removeMust(t, guard.Close()) })
				}
				if owner != nil {
					serviceGuard(t, r.Root, ".owner.lock", true)
					return false, localcell.ErrLocked
				}
				serviceGuard(t, r.Root, ".owner.lock", false)
				return row.changed, row.repairErr
			}
			c.manager = func() localcell.ServiceAdapter {
				if !register {
					t.Fatal("foreground start consulted the service manager")
				}
				return m
			}
			c.prepare = func(context.Context, string, string) error {
				if register {
					t.Fatal("healthy register prepared a new launch")
				}
				return trust.ReasonInstallationBusy
			}
			c.mainPID = func(context.Context, string) int { return 42 }
			c.peer = c.mainPID
			c.control = func(_ *localcell.Cell, _ context.Context, action string) (localcell.ServiceStatus, error) {
				if action != "observe" {
					t.Fatal("changed the running host while confirming enablement")
				}
				observations++
				return localcell.ServiceStatus{Healthy: true, State: "running", DesiredState: "running", Generation: payload.Generation}, nil
			}
			const endpoint = "http://127.0.0.1:29991"
			var beforeCut map[string]removeEntry
			c.status = func(context.Context, string) (StatusResult, error) {
				if observations == 1 && row.cut != "" {
					writeStartUpdateCut(t, r.Root, row.cut)
					beforeCut = removeSnapshot(t, filepath.Dir(r.Root))
				}
				return StatusResult{InstallationID: r.InstallationID, Ready: true, State: "running", Endpoint: endpoint}, nil
			}
			c.pause = func(wait context.Context, delay time.Duration) {
				if wait != ctx || delay != launchWaitTick || repairs != pauses+1 || pauses >= row.wantPauses {
					t.Fatal("unexpected pause while repairing enablement")
				}
				serviceGuard(t, r.Root, ".owner.lock", true)
				switch row.name {
				case "wait":
					removeMust(t, owner.Close())
					owner = nil
				case "cancelled":
					cancel()
				}
				pauses++
			}

			got, err := c.run(ctx, r.Root, register)
			want := ServiceResult{InstallationID: r.InstallationID, MayHaveChanged: row.changed || row.publish && row.cut == "", DescriptorKind: ServiceDescriptorCut}
			if row.wantErr == nil {
				want.AlreadyHealthy, want.Endpoint = true, endpoint
			}
			if err != row.wantErr || got != want {
				t.Fatalf("registration result = %+v, %v, want %+v, %v", got, err, want, row.wantErr)
			}
			wantObservations := 1
			if !register {
				wantObservations = 0
			}
			if observations != wantObservations || repairs != row.wantRepairs || pauses != row.wantPauses {
				t.Fatalf("got %d observations, %d repairs and %d pauses", observations, repairs, pauses)
			}
			if row.cut != "" {
				if beforeCut == nil || !maps.Equal(beforeCut, removeSnapshot(t, filepath.Dir(r.Root))) {
					t.Fatal("healthy registration changed the cell or login after admission closed")
				}
			} else if row.publish {
				if record, err := readRegistration(r.Root, r.InstallationID); err != nil || record != paths {
					t.Fatal("repair did not preserve the published registration record")
				}
			}
		})
	}
}

func TestRegisterSelectionChanges(t *testing.T) {
	for _, row := range []struct {
		name             string
		applied          bool
		want             error
		controls, pauses int
	}{
		{"binding_generation", false, ServiceConflict, 2, 1},
		{"binding_revision", false, nil, 2, 1},
		{"binding_restored", false, nil, 2, 1},
		{"journal_revision", false, nil, 2, 1},
		{"binding_foreign", false, ServiceConflict, 2, 1},
		{"journal_intent", false, ServiceConflict, 2, 1},
		{"installation", false, ServiceConflict, 2, 1},
		{"entry_text", false, nil, 2, 1},
		{"entry_kind", false, ServiceConflict, 2, 1},
		{"repeat_limit", false, ServiceBusy, 2, 2},
		{"pid", true, ServiceRegisteredUnhealthy, 1, 1},
		{"peer", true, ServiceRegisteredUnhealthy, 1, 1},
		{"switched", true, ServiceRegisteredUnhealthy, 1, 0},
		{"changed_pair", true, ServiceRegisteredUnhealthy, 1, 0},
		{"applied_entry_text", true, nil, 2, 1},
		{"applied_generation", true, ServiceRegisteredUnhealthy, 2, 1},
		{"applied_predecessor", true, nil, 2, 1},
		{"fault_fallback", true, ServiceRegisteredUnhealthy, 4, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _ := serviceFixture(t)
			root, ctx := r.Root, t.Context()
			first, activateNext := removeStageWithSuccessor(t, root, nil)
			payload := first
			switch row.name {
			case "applied_generation":
				// Leave the entry on the predecessor, which both samples accept.
				payload = activateNext()
			case "entry_text", "applied_entry_text", "applied_predecessor":
				payload = activateNext()
				registerEntryLink(t, root, payload)
			}
			removeLogin(t, root)
			c := serviceDefaults()
			removeMust(t, c.prepare(ctx, root, r.InstallationID))
			const journal = "payload/handoff.json"
			var pendingJournal []byte
			if row.name == "journal_intent" {
				path := filepath.Join(root, journal)
				settled := fixtureBytes(t, path)
				removeLeaveActivationIntent(t, root, activateNext)
				pendingJournal = fixtureBytes(t, path)
				removeWrite(t, root, journal, settled)
			}
			prepares, plans, applies, controls, pauses, pids := 0, 0, 0, 0, 0, 0
			m := testServiceManager{
				inspect: func(localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
					registered := !row.applied || applies > 0
					return localcell.ServiceObservation{Available: true, Registered: registered, Owned: registered}, nil
				},
				plan: func(d localcell.ServiceDescriptor) (localcell.ServicePlan, error) {
					plans++
					return localcell.ServicePlan{Spec: d, RequiredPrivilege: "user", Observation: localcell.ServiceObservation{Available: true}}, nil
				},
				apply: func(localcell.ServicePlan) error { applies++; return nil },
			}
			if !row.applied {
				d := serviceDescriptor(t, root)
				d.DesiredState, d.Revision = "running", d.Revision+1
				removeJSON(t, root, removeDescriptor, d)
				removeWrite(t, root, registrationRecord, []byte(plannedPaths(m, d).encode()))
				removeHeld(t, root, ".service-host.lock")
				if row.name == "entry_kind" {
					removeMust(t, os.Remove(filepath.Join(root, "witself-service-host")))
				}
			}
			lastTree := serviceTree(t, root)
			c.manager = func() localcell.ServiceAdapter { return m }
			prepare := c.prepare
			c.prepare = func(ctx context.Context, path, id string) error {
				prepares++
				if !row.applied {
					t.Fatal("unstable repeat reached fresh preparation")
				}
				return prepare(ctx, path, id)
			}
			c.status = func(context.Context, string) (StatusResult, error) {
				return StatusResult{InstallationID: r.InstallationID, State: "running", Ready: true, Endpoint: "ready"}, nil
			}
			var expire context.CancelFunc
			c.timeout = func(parent context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
				if limit != 5*time.Minute || parent != ctx || expire != nil {
					t.Fatal("registration changed its confirmation budget")
				}
				child, cancel := context.WithCancel(parent)
				expire = cancel
				return child, cancel
			}
			c.pause = func(_ context.Context, d time.Duration) {
				pauses++
				if d != 250*time.Millisecond || pauses > row.pauses {
					t.Fatal("different evidence did not use the confirmation retry budget")
				}
				if row.name == "pid" || row.name == "peer" || row.name == "repeat_limit" && pauses == row.pauses {
					expire()
				}
			}
			reported := payload.Generation
			advanceRevision := func(record map[string]any, field string) uint64 {
				t.Helper()
				n, err := strconv.ParseUint(string(record[field].(json.Number)), 10, 64)
				removeMust(t, err)
				record[field] = n + 1
				return n + 1
			}
			c.mainPID = func(context.Context, string) int {
				pids++
				if pids == 1 {
					switch row.name {
					case "binding_restored":
						changeServiceBinding(t, root, "revision")
					case "switched":
						reported = activateNext().Generation
					case "changed_pair":
						binding := serviceActiveRecord(t, root)
						repairEntryEdit(t, root, journal, func(j map[string]any) {
							advanceRevision(j, "revision")
							active := j["generations"].(map[string]any)[binding.Generation].(map[string]any)
							binding.ActivationRevision = advanceRevision(active, "activation_revision")
						})
						serviceWriteBinding(t, root, binding)
					}
				}
				if row.name == "pid" && pids == 2 {
					return 43
				}
				return 42
			}
			c.peer = func(context.Context, string) int {
				if pids == 2 && (row.name == "peer" || row.name == "pid") {
					return 43
				}
				return 42
			}
			c.control = func(_ *localcell.Cell, _ context.Context, action string) (localcell.ServiceStatus, error) {
				controls++
				faulted := row.name == "binding_foreign" || row.name == "journal_intent" || row.name == "installation" || row.name == "fault_fallback"
				if row.name == "fault_fallback" && action == "health" {
					if controls == 1 {
						d := serviceDescriptor(t, root)
						d.Faulted, d.Revision = true, d.Revision+1
						removeJSON(t, root, removeDescriptor, d)
					}
					return localcell.ServiceStatus{}, errors.New("health refused")
				}
				if controls == 1 || row.name == "repeat_limit" || row.name == "fault_fallback" && controls == 2 {
					switch row.name {
					case "binding_generation", "binding_revision", "repeat_limit":
						binding, kind, err := readServiceBinding(root)
						removeMust(t, err)
						if kind != bindingRecord {
							t.Fatal("repeat lost its binding before the control response")
						}
						if row.name == "binding_generation" {
							binding.Generation = removeOtherGeneration
						} else {
							binding.Revision++
						}
						serviceWriteBinding(t, root, binding)
					case "journal_revision":
						repairEntryEdit(t, root, journal, func(j map[string]any) { advanceRevision(j, "revision") })
					case "binding_restored":
						serviceWriteBinding(t, root, serviceActiveRecord(t, root))
					case "binding_foreign", "fault_fallback":
						changeServiceBinding(t, root, "link")
					case "journal_intent":
						removeWrite(t, root, journal, pendingJournal)
					case "installation":
						record, err := lockfile.EncodeInstallationRecord(root, strconv.Itoa(os.Geteuid()), "lc_bbcdefghijklmnop")
						removeMust(t, err)
						removeWrite(t, root, removeMarker, record)
					case "entry_text", "applied_entry_text":
						// Both texts match the same activation. Only the entry text changes.
						registerEntryLink(t, root, first)
					case "entry_kind":
						// The absent entry and foreign file both have empty link text.
						removeWrite(t, root, "witself-service-host", nil)
					case "applied_generation":
						repairEntryJournal(t, root, func(active string, rows map[string]any) {
							// Change just the generation name in the observed activation pairs.
							const renamed = "stable-99-0000000000000000"
							record := rows[active].(map[string]any)
							receipt := record["receipt"].(map[string]any)
							receipt["generation"] = renamed
							receipt["host"] = fixtureServiceMember(root, renamed)
							delete(rows, active)
							rows[renamed] = record
						})
					case "applied_predecessor":
						repairEntryJournal(t, root, func(active string, rows map[string]any) {
							// Keep the active pair, its publication revision and the entry.
							pred := rows[active].(map[string]any)["predecessor"].(map[string]any)
							n, err := strconv.ParseUint(string(pred["activation_revision"].(json.Number)), 10, 64)
							removeMust(t, err)
							pred["activation_revision"] = n - 1
							rows[pred["generation"].(string)].(map[string]any)["activation_revision"] = n - 1
						})
					}
					if !row.applied {
						lastTree = serviceTree(t, root)
					}
				}
				state := "running"
				if faulted {
					state = "faulted"
				}
				return localcell.ServiceStatus{State: state, DesiredState: "running", Healthy: !faulted, Generation: reported}, nil
			}
			got, err := c.run(ctx, root, true)
			if err != row.want || got.Faulted || got.AlreadyHealthy != (row.want == nil && !row.applied) ||
				controls != row.controls || pauses != row.pauses {
				t.Fatalf("confirmation returned %+v, %v after %d controls and %d pauses, want %v after %d controls and %d pauses",
					got, err, controls, pauses, row.want, row.controls, row.pauses)
			}
			if row.applied && (prepares != 1 || plans != 1 || applies != 1) {
				t.Fatal("the selection check replayed or skipped registration")
			}
			if !row.applied && (prepares+plans+applies != 0 || !maps.Equal(lastTree, serviceTree(t, root))) {
				t.Fatal("repeat altered the registration or requested state")
			}
		})
	}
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
		{"early-exit", ServiceRegisteredUnhealthy, 1, false}, {"early-exit-cut", ServiceRegisteredUnhealthy, 1, false},
		{"unit-failed", ServiceRegisteredUnhealthy, 1, false}, {"fails-late", ServiceRegisteredUnhealthy, 1, false}, {"deferred", "", 1, false}, {"generation", ServiceRegisteredUnhealthy, 1, false},
		{"peer", ServiceRegisteredUnhealthy, 1, false}, {"last-peer", ServiceRegisteredUnhealthy, 1, false}, {"replaced", ServiceRegisteredUnhealthy, 1, false},
		{"unhealthy", ServiceRegisteredUnhealthy, 1, false}, {"desired", ServiceRegisteredUnhealthy, 1, false}, {"state", ServiceRegisteredUnhealthy, 1, false},
		{"inflight", ServiceRegisteredUnhealthy, 1, false}, {"status-busy", "", 1, false}, {"status-not-ready", "", 1, false}, {"status-error", ServiceStatusUnavailable, 1, false},
		{"no-endpoint", ServiceStatusUnavailable, 1, false}, {"id", ServiceConflict, 1, false}, {"descriptor", ServiceConflict, 1, false},
		{"payload-edit", ServiceConflict, 1, false},
		{"manager-gap", "", 1, false}, {"cancel-control", ServiceRegisteredUnhealthy, 1, false},
		{"cancel-pid", ServiceRegisteredUnhealthy, 1, false}, {"cancel-peer", ServiceRegisteredUnhealthy, 1, false},
		{"lost-unit", ServiceRegisteredUnhealthy, 1, false}, {"lost-owner", ServiceConflict, 1, false},
		{"inactive", "", 1, false}, {"inactive-foreground", ServiceBusy, 0, false}, {"busy-unregistered", ServiceBusy, 0, false},
		{"failed-before", "", 1, false}, {"repeat", "", 0, true}, {"repeat-busy", "", 0, true}, {"repeat-tick", "", 0, true}, {"repeat-timeout", ServiceBusy, 0, true},
	} {
		earlyExit := tc.name == "early-exit" || tc.name == "early-exit-cut"
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			root, payload := root, payload
			if earlyExit {
				fresh, _ := serviceFixture(t)
				root, payload = fresh.Root, removeStage(t, fresh.Root)
				defer serviceGuards(t, root, false, false)
			}
			home := t.TempDir()
			t.Setenv("WITSELF_HOME", home)
			dsh := t.TempDir()
			t.Setenv("DSH_HOME", dsh)
			inactive := tc.name == "inactive" || tc.name == "inactive-foreground"
			owned := tc.repeat || inactive || tc.name == "failed-before"
			var old localcell.ServiceDescriptor
			if tc.name != "first" && tc.name != "early-exit" {
				removeMust(t, base.prepare(ctx, root, r.InstallationID))
				if !earlyExit {
					// Focused -run cases also start with settled running intent.
					cell, err := localcell.New(localcell.Config{Root: root})
					removeMust(t, err)
					removeMust(t, cell.SetServiceDesiredState(ctx, "running"))
				}
				old = serviceDescriptor(t, root)
				if tc.name == "inactive-foreground" || tc.repeat {
					removeHeld(t, root, ".service-host.lock")
				}
			}
			before := serviceTree(t, root)
			if earlyExit {
				repairEntryAbsent(t, root, registrationRecord)
				if tc.name == "early-exit" {
					repairEntryAbsent(t, root, removeDescriptor)
				}
			}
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
				want := serviceDescriptor(t, root)
				if tc.name == "payload-edit" && applies == 1 {
					// The loaded unit still uses the payload from Apply.
					want = plan.Spec
				}
				if !reflect.DeepEqual(d, want) {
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
				want := "[Unit]\nDescription=Witself local cell witself-cell-" + removeID + ".service\n\n[Service]\nType=simple\nEnvironment=WITSELF_RUNTIME=local\nEnvironment=WITSELF_LOCALCELL_INSTALLATION=" + removeID + "\nExecStart=\"" + filepath.Join(root, "witself-service-host") + "\"\nRestart=no\nKillMode=mixed\nTimeoutStopSec=90s\n\n[Install]\nWantedBy=default.target\n"
				if err != nil || string(raw) != want {
					t.Fatal("rendered unit differs")
				}
				if earlyExit {
					paths := plannedPaths(m, p.Spec)
					if got, err := readRegistration(root, removeID); err != nil || got != paths || got == (unitPaths{}) {
						t.Fatal("first registration did not publish its record before Apply")
					}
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
				if tc.name == "payload-edit" {
					edited := removeEntryPayload(root)
					edited.Generation = removeOtherGeneration
					removeDescribe(t, plan.Spec, edited)
					// The next row prepares this root again with the cut payload.
					applied := plan.Spec
					t.Cleanup(func() { removeDescribe(t, applied, applied.Payload) })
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
				if inactive && applies == 0 || earlyExit {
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
			if earlyExit {
				kind := ServiceDescriptorNone
				if tc.name == "early-exit-cut" {
					kind = ServiceDescriptorCut
				}
				want := ServiceResult{InstallationID: removeID, MayHaveChanged: true, DescriptorKind: kind}
				if got != want {
					t.Fatalf("first registration with early exit returned %+v, want %+v", got, want)
				}
				paths := plannedPaths(m, plan.Spec)
				if raw := string(fixtureBytes(t, path)); raw != "v1\x00"+paths.unit+"\x00"+paths.link {
					t.Fatal("first registration did not retain its record after the early exit")
				}
				if pids != 2 || pauses != 2 || peers != 0 || controls != 0 {
					t.Fatalf("early exit confirmation made %d process queries, %d pauses, %d peer queries and %d control calls, want 2, 2, 0 and 0", pids, pauses, peers, controls)
				}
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
			if tc.name == "payload-edit" && !slices.Equal(events, []string{"status", "inspect", "prepare", "plan", "apply", "pid", "peer", "health", "pid", "peer", "inspect"}) {
				t.Fatalf("registration with an edited payload reached unexpected steps %v", events)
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
		if !earlyExit {
			serviceGuards(t, root, false, false)
		}
	}
}

func TestServiceRegistrationRecord(t *testing.T) {
	r, manager := serviceFixture(t)
	home := removeLogin(t, r.Root)
	payload := removeStage(t, r.Root)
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
	for _, row := range []struct {
		state string
		want  ServiceReason
	}{
		{"line", ServiceUnfinished},
		{"fence", ServiceStateRefused},
	} {
		t.Run("publication_"+row.state, func(t *testing.T) {
			r, _ := serviceFixture(t)
			removeLogin(t, r.Root)
			removeStage(t, r.Root)
			var before map[string]removeEntry
			m := testServiceManager{
				inspect: func(localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
					return localcell.ServiceObservation{Available: true}, nil
				},
				plan: func(d localcell.ServiceDescriptor) (localcell.ServicePlan, error) {
					serviceGuards(t, r.Root, true, true)
					if d.DesiredState != "running" {
						t.Fatal("registration cut came before the running wish")
					}
					writeStartUpdateCut(t, r.Root, row.state)
					before = removeSnapshot(t, filepath.Dir(r.Root))
					return plan(d)
				},
				apply: func(localcell.ServicePlan) error {
					t.Fatal("attempted unit write or enable after registration admission closed")
					return nil
				},
			}
			calls := serviceDefaults()
			calls.manager = func() localcell.ServiceAdapter { return m }
			got, err := calls.run(t.Context(), r.Root, true)
			if err != row.want || !got.MayHaveChanged || got.Endpoint != "" || before == nil ||
				!maps.Equal(before, removeSnapshot(t, filepath.Dir(r.Root))) {
				t.Fatalf("registration at the %s returned %+v, %v or changed the cell after the cut", row.state, got, err)
			}
		})
	}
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
			return localcell.ServiceStatus{Healthy: true, State: "running", DesiredState: "running", Generation: payload.Generation}, nil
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

// faultWorld is what one confirmation sees. A hook is named after a call and
// its number, such as "observe1", and runs as that call starts.
type faultWorld struct {
	t               *testing.T
	root            string
	host            localcell.ServiceStatus
	health, control error // refuse every health command, or every command
	unit            localcell.ServiceObservation
	final           StatusResult
	finalErr        error
	pids, peers     []int // in call order; the last answer repeats
	on              map[string]func()
	cancel, expire  func()
	late            func() // runs after every check of the confirmation's context
	touched         bool
}

// lateContext lets the confirmation's context end right after a check of it.
type lateContext struct {
	context.Context
	w *faultWorld
}

func (c lateContext) Err() error {
	err := c.Context.Err()
	if c.w.late != nil {
		c.w.late()
	}
	return err
}

func (w *faultWorld) change(edit func(*localcell.ServiceDescriptor)) {
	d := serviceDescriptor(w.t, w.root)
	edit(&d)
	removeJSON(w.t, w.root, removeDescriptor, d)
	w.touched = true
}

// mark writes the service record as a host does when it records its fault.
func (w *faultWorld) mark() {
	w.change(func(d *localcell.ServiceDescriptor) { d.Faulted, d.Revision = true, d.Revision+1 })
}

// window records five failures without the mark. Status then reads the records
// itself, although all three programs run.
func (w *faultWorld) window() {
	now := time.Now().UTC()
	removeJSON(w.t, w.root, "service/supervisor.json", map[string]any{
		"version": 1, "repair_revision": serviceDescriptor(w.t, w.root).RepairRevision, "attempts": 5,
		"failures": []time.Time{now, now, now, now, now}, "next_start": now,
	})
	cell, err := localcell.New(localcell.Config{Root: w.root})
	removeMust(w.t, err)
	w.final.State = statusFault(cell, "running")
	w.touched = true
}

// A matched fault ends the attempt at once with its evidence. Everything else
// keeps its reason, its waits and a result without evidence.
func TestServiceFaultAdvice(t *testing.T) {
	const (
		endpoint = "http://127.0.0.1:29991"
		repeat   = "status inspect pid peer observe pid peer"
		first    = "status prepare plan apply pid peer health"
		again    = " observe pid peer"
		guards   = " inspect status"
	)
	hostFault := func(w *faultWorld) { w.host.State, w.host.Healthy = "faulted", false }
	// A real host answers health without its state once it is not healthy.
	refusedHealth := func(w *faultWorld) {
		hostFault(w)
		w.health = errors.New("unhealthy")
		w.on["health1"] = w.mark
	}
	statusFaulted := func(w *faultWorld) { w.final.State = "faulted" }
	// The parts of a subtest's name have at most 25 bytes together, without the
	// slashes. More could make its control socket path longer than 107 bytes.
	for _, tc := range []struct {
		name          string
		applied, busy bool // this call registers the unit; the first status stays busy
		expires       bool // the confirmation ends at its last allowed wait
		want          ServiceReason
		faulted       bool
		order         string
		set           func(*faultWorld)
	}{
		{"repeat/host", false, false, false, ServiceStateRefused, true, repeat + guards, hostFault},
		{"repeat/host-status-busy", false, false, false, ServiceStateRefused, true, repeat + guards, func(w *faultWorld) { hostFault(w); w.final.State = "busy" }},
		{"repeat/host-marked", false, false, false, ServiceStateRefused, true, repeat + guards, func(w *faultWorld) { hostFault(w); w.on["observe1"] = w.mark }},
		{"repeat/status-ready", false, false, false, ServiceStateRefused, true, repeat + guards, statusFaulted},
		{"repeat/status-unready", false, false, false, ServiceStateRefused, true, repeat + guards, func(w *faultWorld) { statusFaulted(w); w.final.Ready = false }},
		{"repeat/window", false, false, false, ServiceStateRefused, true, repeat + guards, func(w *faultWorld) { w.on["status1"] = w.window }},
		{"repeat/busy-first-host", false, true, false, ServiceStateRefused, true, repeat + guards, hostFault},
		{"repeat/busy-first-status", false, true, false, ServiceStateRefused, true, repeat + guards, statusFaulted},
		{"repeat/busy-then-fault", false, false, false, ServiceStateRefused, true, repeat + " pause pid peer observe pid peer" + guards, func(w *faultWorld) {
			hostFault(w)
			w.host.WorkInFlight = true
			w.on["observe2"] = func() { w.host.WorkInFlight = false }
		}},
		{"applied/host-refuses", true, false, false, ServiceRegisteredUnhealthy, true, first + again + guards, refusedHealth},
		{"applied/host", true, false, false, ServiceRegisteredUnhealthy, true, first + " pid peer" + guards, hostFault},
		{"applied/status-ready", true, false, false, ServiceRegisteredUnhealthy, true, first + " pid peer" + guards, statusFaulted},
		{"applied/status-unready", true, false, false, ServiceRegisteredUnhealthy, true, first + " pid peer" + guards, func(w *faultWorld) { statusFaulted(w); w.final.Ready = false }},
		{"applied/window", true, false, false, ServiceRegisteredUnhealthy, true, first + " pid peer" + guards, func(w *faultWorld) { w.on["status1"] = w.window }},
		{"applied/window-faulted", true, false, false, ServiceRegisteredUnhealthy, true, first + again + guards, func(w *faultWorld) { refusedHealth(w); w.on["health1"] = w.window }},
		{"applied/busy-then-fault", true, false, false, ServiceRegisteredUnhealthy, true, first + again + " pause pid peer health" + again + guards, func(w *faultWorld) {
			refusedHealth(w)
			w.host.WorkInFlight = true
			w.on["observe2"] = func() { w.host.WorkInFlight = false }
		}},
		// The limit ends right after the last check before the evidence is set.
		{"repeat/late-limit", false, false, false, ServiceStateRefused, true, repeat + guards, func(w *faultWorld) { hostFault(w); w.on["status1"] = func() { w.late = w.expire } }},

		// No matched evidence: a repeat goes on to Prepare, which is busy here.
		{"repeat/stopped", false, false, false, ServiceBusy, false, repeat + " prepare", func(w *faultWorld) { w.host.State, w.host.Healthy = "stopped", false }},
		{"repeat/busy-first-stopped", false, true, false, ServiceBusy, false, repeat, func(w *faultWorld) { w.host.State, w.host.Healthy = "stopped", false }},
		{"repeat/host-maintenance", false, false, false, ServiceBusy, false, repeat + " prepare", func(w *faultWorld) { w.host.State, w.host.Healthy = "maintenance", false }},
		{"repeat/old-process", false, false, false, ServiceBusy, false, repeat + " prepare", func(w *faultWorld) { hostFault(w); w.pids, w.peers = []int{42, 43}, []int{42, 43} }},
		{"repeat/old-peer", false, false, false, ServiceBusy, false, repeat + " prepare", func(w *faultWorld) { hostFault(w); w.peers = []int{42, 43} }},
		{"repeat/other-peer", false, false, false, ServiceBusy, false, "status inspect pid peer prepare", func(w *faultWorld) { hostFault(w); w.peers = []int{43} }},
		{"repeat/generation", false, false, false, ServiceBusy, false, repeat + " prepare", func(w *faultWorld) { hostFault(w); w.host.Generation = "different" }},
		{"repeat/desired", false, false, false, ServiceBusy, false, repeat + " prepare", func(w *faultWorld) { hostFault(w); w.host.DesiredState = "maintenance" }},
		{"repeat/failed-observation", false, false, false, ServiceBusy, false, repeat + " prepare", func(w *faultWorld) { hostFault(w); w.control = errors.New("lost") }},
		{"repeat/lost-unit", false, false, false, ServiceBusy, false, repeat + " inspect prepare", func(w *faultWorld) { hostFault(w); w.unit.Registered, w.unit.Owned = false, false }},
		{"repeat/foreign-unit", false, false, false, ServiceConflict, false, repeat + " inspect", func(w *faultWorld) { hostFault(w); w.unit.Owned = false }},
		{"repeat/descriptor", false, false, false, ServiceConflict, false, repeat + " inspect", func(w *faultWorld) {
			hostFault(w)
			w.on["observe1"] = func() { w.change(func(d *localcell.ServiceDescriptor) { d.Revision++ }) }
		}},
		{"repeat/marked-later", false, false, false, ServiceConflict, false, repeat + " inspect", func(w *faultWorld) {
			hostFault(w)
			w.on["observe1"] = func() { w.mark(); w.change(func(d *localcell.ServiceDescriptor) { d.Revision++ }) }
		}},
		{"repeat/installation", false, false, false, ServiceConflict, false, repeat + guards, func(w *faultWorld) { hostFault(w); w.final.InstallationID = "different" }},
		{"repeat/status-lost", false, false, false, ServiceStatusUnavailable, false, repeat + guards, func(w *faultWorld) { hostFault(w); w.finalErr = StatusUnreadable }},
		{"repeat/in-flight", false, false, true, ServiceBusy, false, repeat + " pause", func(w *faultWorld) { hostFault(w); w.host.WorkInFlight = true }},
		{"repeat/busy", false, true, true, ServiceBusy, false, repeat + guards + " pause", func(w *faultWorld) { w.final.State = "busy" }},
		{"repeat/mark-gone", false, false, true, ServiceBusy, false, repeat + guards + " pause", func(w *faultWorld) { w.on["observe1"] = w.mark }},
		{"repeat/cancel-host", false, false, false, ServiceCancelled, false, "status inspect pid peer observe", func(w *faultWorld) { hostFault(w); w.on["observe1"] = w.cancel }},
		{"repeat/cancel-status", false, false, false, ServiceCancelled, false, repeat + guards, func(w *faultWorld) { hostFault(w); w.on["status1"] = w.cancel }},
		{"repeat/late-cancel", false, false, false, ServiceCancelled, false, repeat + guards, func(w *faultWorld) { hostFault(w); w.on["status1"] = func() { w.late = w.cancel } }},
		{"repeat/deadline", false, false, false, ServiceBusy, false, repeat + guards, func(w *faultWorld) { hostFault(w); w.on["status1"] = func() { w.expire() } }},
		{"repeat/healthy", false, false, false, "", false, repeat + guards, func(*faultWorld) {}},

		// After Apply the same answers leave a registered unit and the wait.
		{"applied/unhealthy", true, false, true, ServiceRegisteredUnhealthy, false, first + " pid peer pause", func(w *faultWorld) { w.health = errors.New("unhealthy") }},
		// The records show a fault, but the host answers healthy: no evidence.
		{"applied/window-healthy", true, false, true, ServiceRegisteredUnhealthy, false, first + again + " pause", func(w *faultWorld) {
			w.health = errors.New("unhealthy")
			w.on["health1"] = func() { w.window(); w.final.State = "running" }
		}},
		{"applied/failed-observation", true, false, true, ServiceRegisteredUnhealthy, false, first + again + " pause", func(w *faultWorld) { refusedHealth(w); w.control = errors.New("lost") }},
		{"applied/in-flight", true, false, true, ServiceRegisteredUnhealthy, false, first + again + " pause", func(w *faultWorld) { refusedHealth(w); w.host.WorkInFlight = true }},
		{"applied/maintenance", true, false, true, ServiceRegisteredUnhealthy, false, first + again + " pause", func(w *faultWorld) { refusedHealth(w); w.host.State = "maintenance" }},
		{"applied/old-process", true, false, true, ServiceRegisteredUnhealthy, false, first + again + " pause", func(w *faultWorld) {
			refusedHealth(w)
			w.pids, w.peers = []int{42, 43}, []int{42, 43}
		}},
		{"applied/generation", true, false, true, ServiceRegisteredUnhealthy, false, first + again + " pause", func(w *faultWorld) { refusedHealth(w); w.host.Generation = "different" }},
		{"applied/lost-unit", true, false, true, ServiceRegisteredUnhealthy, false, first + again + " inspect pause", func(w *faultWorld) {
			refusedHealth(w)
			w.unit.Registered, w.unit.Owned = false, false
		}},
		{"applied/foreign-unit", true, false, false, ServiceConflict, false, first + again + " inspect", func(w *faultWorld) { refusedHealth(w); w.unit.Owned = false }},
		{"applied/descriptor", true, false, false, ServiceConflict, false, first + again + " inspect", func(w *faultWorld) {
			refusedHealth(w)
			w.on["observe1"] = func() { w.change(func(d *localcell.ServiceDescriptor) { d.Revision++ }) }
		}},
		{"applied/installation", true, false, false, ServiceConflict, false, first + again + guards, func(w *faultWorld) { refusedHealth(w); w.final.InstallationID = "different" }},
		{"applied/busy", true, false, true, ServiceRegisteredUnhealthy, false, first + " pid peer" + guards + " pause", func(w *faultWorld) { w.final.State = "busy" }},
		{"applied/cancel-host", true, false, false, ServiceRegisteredUnhealthy, false, first + " observe", func(w *faultWorld) { refusedHealth(w); w.on["observe1"] = w.cancel }},
		{"applied/cancel-status", true, false, false, ServiceRegisteredUnhealthy, false, first + again + guards, func(w *faultWorld) { refusedHealth(w); w.on["status1"] = w.cancel }},
		{"applied/healthy", true, false, false, "", false, first + " pid peer" + guards, func(*faultWorld) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := serviceFixture(t)
			payload := removeStage(t, r.Root)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			base := serviceDefaults()
			if !tc.applied {
				removeMust(t, base.prepare(ctx, r.Root, r.InstallationID))
				cell, err := localcell.New(localcell.Config{Root: r.Root})
				removeMust(t, err)
				removeMust(t, cell.SetServiceDesiredState(ctx, "running"))
			}
			owned := localcell.ServiceObservation{Available: true, Registered: true, Owned: true}
			w := &faultWorld{t: t, root: r.Root, unit: owned, pids: []int{42}, peers: []int{42}, on: map[string]func(){}, cancel: cancel,
				host:  localcell.ServiceStatus{State: "running", DesiredState: "running", Healthy: true, Generation: payload.Generation},
				final: StatusResult{InstallationID: removeID, State: "running", Ready: true, Endpoint: endpoint}}
			tc.set(w)

			var order []string
			confirming, applied := false, false
			admissions, waits := 0, 0
			seen := map[string]int{}
			step := func(name string) {
				order = append(order, name)
				if confirming {
					seen[name]++
					if hook := w.on[name+strconv.Itoa(seen[name])]; hook != nil {
						hook()
					}
				}
			}
			next := func(answers *[]int) int {
				answer := (*answers)[0]
				if len(*answers) > 1 {
					*answers = (*answers)[1:]
				}
				return answer
			}
			c := base
			c.status = func(context.Context, string) (StatusResult, error) {
				if !confirming {
					if admissions++; admissions == 1 {
						step("status")
					}
					state := "stopped"
					if tc.busy {
						state = "busy"
					}
					return StatusResult{InstallationID: removeID, State: state}, nil
				}
				step("status")
				return w.final, w.finalErr
			}
			c.prepare = func(ctx context.Context, root, id string) error {
				step("prepare")
				if !tc.applied {
					return trust.ReasonInstallationBusy
				}
				return base.prepare(ctx, root, id)
			}
			m := retryManager{dir: filepath.Join(t.TempDir(), "systemd", "user")}
			m.inspect = func(localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
				step("inspect")
				if confirming {
					return w.unit, nil
				}
				return owned, nil
			}
			m.plan = func(d localcell.ServiceDescriptor) (localcell.ServicePlan, error) {
				step("plan")
				return localcell.ServicePlan{Spec: d, RequiredPrivilege: "user", Observation: localcell.ServiceObservation{Available: true}}, nil
			}
			m.apply = func(localcell.ServicePlan) error {
				step("apply")
				if applied || !tc.applied {
					t.Fatal("unexpected Apply")
				}
				applied = true
				return nil
			}
			c.manager = func() localcell.ServiceAdapter { return m }
			c.mainPID = func(context.Context, string) int { step("pid"); return next(&w.pids) }
			c.peer = func(context.Context, string) int { step("peer"); return next(&w.peers) }
			c.control = func(_ *localcell.Cell, _ context.Context, action string) (localcell.ServiceStatus, error) {
				step(action)
				if action == "health" && w.health != nil {
					return localcell.ServiceStatus{}, w.health
				}
				return w.host, w.control
			}
			c.timeout = func(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
				if d != 5*time.Minute || confirming {
					t.Fatal("wrong confirmation limit")
				}
				child, expire := context.WithCancel(parent)
				confirming, w.expire = true, expire
				return lateContext{child, w}, expire
			}
			c.pause = func(_ context.Context, d time.Duration) {
				if !confirming && tc.busy && d == launchWaitTick {
					return
				}
				step("pause")
				if waits++; d != 250*time.Millisecond || waits > strings.Count(tc.order, "pause") {
					t.Fatalf("unexpected pause after %v", order)
				}
				if tc.expires {
					w.expire()
				}
			}
			c.exec = func(string, []string, []string) error {
				t.Fatal("unexpected exec")
				return nil
			}

			before := serviceTree(t, r.Root)
			got, err := c.run(ctx, r.Root, true)
			healthy := tc.want == ""
			kind := ServiceDescriptorCut
			if tc.applied {
				kind = ServiceDescriptorNone
			}
			want := ServiceResult{InstallationID: removeID, Faulted: tc.faulted, MayHaveChanged: tc.applied || healthy, AlreadyHealthy: healthy && !tc.applied, DescriptorKind: kind}
			if healthy {
				want.Endpoint = endpoint
			}
			if got != want {
				t.Fatalf("wrong immediate result %+v, want %+v after %v", got, want, order)
			}
			if healthy && err != nil || !healthy && err != tc.want {
				t.Fatalf("wrong terminal reason %v, want %q", err, tc.want)
			}
			if trace := strings.Join(order, " "); trace != tc.order {
				t.Fatalf("wrong call order\n got %s\nwant %s", trace, tc.order)
			}
			wantAdmissions := 1
			if tc.busy {
				wantAdmissions = 21
			}
			if admissions != wantAdmissions || applied != tc.applied {
				t.Fatalf("%d admission reads, applied %t", admissions, applied)
			}
			if !want.MayHaveChanged && !w.touched && !maps.Equal(before, serviceTree(t, r.Root)) {
				t.Fatal("a call that made no change changed the cell")
			}
		})
	}

	// The descriptor decides after Prepare. Only its fault can be repaired.
	for _, tc := range []struct {
		name    string
		desired string
		marked  bool
	}{{"marked", "running", true}, {"marked-stop", "stopped", true}, {"maintenance", "maintenance", false}, {"marked-maint", "maintenance", true}} {
		for _, verb := range []string{"start", "register"} {
			t.Run("desc/"+tc.name+"/"+verb, func(t *testing.T) {
				register := verb == "register"
				r := retryFixture(t)
				base := serviceDefaults()
				removeMust(t, base.prepare(t.Context(), r.Root, r.InstallationID))
				d := serviceDescriptor(t, r.Root)
				d.DesiredState, d.Faulted = tc.desired, tc.marked
				removeJSON(t, r.Root, removeDescriptor, d)
				n := retryCounts{}
				c := n.calls(t, func(int) localcell.ServiceObservation {
					return localcell.ServiceObservation{Available: true, Registered: true, Owned: true}
				})
				c.pause = func(context.Context, time.Duration) { t.Fatal("unexpected pause") }
				got, err := c.run(t.Context(), r.Root, register)
				want := ServiceResult{InstallationID: r.InstallationID, MayHaveChanged: true, Faulted: tc.desired != "maintenance", DescriptorKind: ServiceDescriptorCut}
				if got != want {
					t.Fatalf("wrong immediate result %+v, want %+v", got, want)
				}
				if err != ServiceStateRefused {
					t.Fatalf("wrong terminal reason %v", err)
				}
				counts := retryCounts{prepares: 1}
				if register {
					counts.inspects = 1
				}
				if n != counts {
					t.Fatalf("calls %+v, want %+v", n, counts)
				}
			})
		}
	}
}
