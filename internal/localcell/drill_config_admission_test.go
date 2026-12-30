//go:build linux || windows

package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
)

const (
	startupAuto  = "pg/postgresql.auto.conf"
	startupClone = drillSequenceID + "/" + drillReserveClone + "/" + startupAuto
	startupKept  = "# kept\n"
	startupEdit  = "# edit\n"
)

func drillStartupFixture(t *testing.T, plant func(*Cell), edit func(*checkpointVerifyCase)) (*drillReserveRun, *os.Root) {
	t.Helper()
	v := newCheckpointVerifyCase(t, false, func(c *Cell) {
		if plant != nil {
			plant(c)
		}
	})
	if edit != nil {
		edit(v)
	}
	r, root := drillSequenceStartWith(t, v)
	id, err := r.reserve()
	drillAssert(t, id == drillSequenceID && err == nil, "startup fixture did not reserve the real copy")
	s, err := r.c.admitDrillTree(r.ctx, id, r.id, r.operation, r.allowance, false)
	drillAssert(t, s != nil && err == nil, "startup fixture did not admit the real copy")
	result, err := r.c.runDrillCopy(r.ctx, s)
	drillAssert(t, s.close() == nil && err == nil && result == checkpointIntegrityVerified, "startup fixture did not complete and close the real copy")
	return r, root
}

func drillStartupAdmit(ctx context.Context, r *drillReserveRun, lock *operationLock) (*drillCopyState, error) {
	return r.c.admitDrillLaunchLocked(ctx, lock, drillSequenceID, r.id, r.operation, r.allowance)
}

func drillStartupResult(t *testing.T, state *drillCopyState, err error, reason, failure string) {
	t.Helper()
	if state != nil {
		drillAssert(t, state.close() == nil, "startup fixture could not close admitted state")
	}
	drillAssert(t, state == nil && err == (drillStartupError{reason: reason}), failure)
}

func testDrillCopyRefusesVerified(t *testing.T) {
	t.Run("copy_refuses_verified", func(t *testing.T) {
		r, _ := drillStartupFixture(t, nil, nil)
		before := checkpointTreeState(t, r.c)
		s, err := r.c.admitDrillCopy(r.ctx, drillSequenceID, r.id, r.operation, r.allowance)
		if s != nil {
			_ = s.close()
		}
		drillAssert(t, s == nil && err == (drillCopyError{reason: "record_state"}), "copy entry admitted a verified record")
		checkpointUnchanged(t, r.c, before)
	})
}

func testDrillStartupLocks(t *testing.T) {
	for _, row := range []struct{ name, failure string }{
		{"lock_missing", "startup entered admission without any lock"},
		{"lock_wrong_root", "startup entered admission with the wrong root lock"},
		{"lock_closed", "startup entered admission with a closed lock"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _ := drillStartupFixture(t, nil, nil)
			lock := r.lock
			switch row.name {
			case "lock_missing":
				lock = nil
			case "lock_wrong_root":
				wrong, err := acquireLock(r.ctx, testPrivateRoot(t), true)
				drillAssert(t, err == nil && wrong != nil, "startup fixture could not acquire a different root lock")
				t.Cleanup(func() { _ = wrong.Close() })
				lock = wrong
			case "lock_closed":
				drillAssert(t, lock.Close() == nil, "startup fixture could not close operation ownership")
			}
			before := checkpointTreeState(t, r.c)
			entered := false
			r.c.checkpointTest.beforeStep = func(step, _ string) { entered = entered || step == "copy_source" }
			s, err := drillStartupAdmit(r.ctx, r, lock)
			drillAssert(t, !entered, row.failure)
			drillStartupResult(t, s, err, "lock_required", row.failure)
			checkpointUnchanged(t, r.c, before)
		})
	}
}

// Observe the operation's context at a read boundary without a production hook.
type drillStartupProbe struct {
	context.Context
	observe func(string)
}

func (p drillStartupProbe) Err() error {
	var pcs [24]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
	var stack strings.Builder
	for frame, more := frames.Next(); ; frame, more = frames.Next() {
		if _, fn, found := strings.Cut(frame.Function, "/localcell."); found {
			stack.WriteString(fn)
			stack.WriteByte('|')
		}
		if !more {
			break
		}
	}
	p.observe(stack.String())
	return p.Context.Err()
}

func drillStartupAutoFile(t *testing.T, c *Cell) {
	t.Helper()
	checkpointWrite(t, c, startupAuto, startupKept)
	checkpointWrite(t, c, "pg/postgresql.conf", "# main\n")
}

func testDrillStartupContexts(t *testing.T) {
	for _, row := range []struct{ name, failure string }{
		{"verified_fresh", "verified admission did not use the operation context at its file read"},
		{"step_deadline", "the step deadline ended a live operation admission"},
		{"operation_cut_read", "the operation cut did not end the bounded read"},
		{"operation_cut_wait", "the operation cut did not end an entered read retry"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, root := drillStartupFixture(t, func(c *Cell) { drillStartupAutoFile(t, c) }, nil)
			before := checkpointTreeState(t, r.c)
			owned := drillSequenceOwnership(t, r.lock)
			handles := drillStartupHandles(t, r.c)
			operation, cancel := context.WithCancel(r.ctx)
			defer cancel()
			step := r.ctx
			if row.name == "step_deadline" {
				expired, stop := context.WithDeadline(r.ctx, time.Time{})
				defer stop()
				drillAssert(t, errors.Is(expired.Err(), context.DeadlineExceeded), "startup fixture did not expire its step")
				step = expired
			}
			entered, waited := false, 0
			r.c.checkpointTest.transient = func(error) bool { return entered && waited == 0 && row.name == "operation_cut_wait" }
			r.c.checkpointTest.sleep = func(context.Context, time.Duration) {
				waited++
				cancel()
			}
			observe := func(stack string) {
				if row.name == "operation_cut_wait" && !entered && strings.HasPrefix(stack, "drillCopyContextResult|drillReadStartupFile|") {
					entered = true
					drillAssert(t, root.Remove(startupClone) == nil, "startup fixture could not force a retryable open refusal")
					delete(before, "recovery/"+startupClone)
				}
				if strings.HasPrefix(stack, "checkpointContextReader.Read|") && strings.Contains(stack, "drillReadStartupFile|") {
					entered = true
					if row.name == "operation_cut_read" {
						cancel()
					}
				}
			}
			if row.name == "operation_cut_read" || row.name == "operation_cut_wait" {
				step = drillStartupProbe{step, observe}
			}
			ctx := withBindOperation(step, drillStartupProbe{operation, observe})
			s, err := drillStartupAdmit(ctx, r, r.lock)
			if s != nil {
				defer func() { drillAssert(t, s.close() == nil, "startup fixture could not close verified state") }()
			}
			if row.name == "verified_fresh" || row.name == "step_deadline" {
				drillAssert(t, s != nil && err == nil && entered, row.failure)
				drillAssert(t, s.record.State == "verified" && s.keptPorts.Postgres == 21101 && s.livePorts.Postgres == 21101,
					"verified admission did not return the bound state")
			} else {
				var cut *leaseWaitCut
				drillAssert(t, s == nil && entered && (waited == 1) == (row.name == "operation_cut_wait") &&
					errors.As(err, &cut) && errors.Is(cut, context.Canceled), row.failure)
				drillAssert(t, drillStartupHandles(t, r.c) == handles, "operation cut left a source or clone handle open")
			}
			owned()
			checkpointUnchanged(t, r.c, before)
		})
	}
}

func drillStartupHandles(t *testing.T, c *Cell) (count int) {
	t.Helper()
	if runtime.GOOS == "linux" {
		entries, err := os.ReadDir("/proc/self/fd")
		drillAssert(t, err == nil, "startup fixture could not inspect open handles")
		for _, entry := range entries {
			name, _ := os.Readlink("/proc/self/fd/" + entry.Name())
			if strings.HasPrefix(name, c.cfg.Root+"/") {
				count++
			}
		}
	}
	return count
}

func testDrillStartupConfigs(t *testing.T) {
	for _, row := range []struct{ name, failure string }{
		{"config_changed", "startup accepted changed bytes at the config read"},
		{"config_type", "startup opened an inventoried config directory"},
		{"config_vanished", "startup accepted a vanished inventoried config"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, root := drillStartupFixture(t, func(c *Cell) {
				if row.name == "config_type" {
					drillAssert(t, makePrivateDir(c.path("pg", "postgresql.auto.conf")) == nil, "startup fixture could not plant a config directory")
				} else {
					drillStartupAutoFile(t, c)
				}
			}, nil)
			before := checkpointTreeState(t, r.c)
			entered, opened := false, false
			ctx := drillStartupProbe{r.ctx, func(stack string) {
				opened = opened || strings.HasPrefix(stack, "retryCheckpointStep.func") && strings.Contains(stack, "drillReadStartupFile|")
				if entered || !strings.HasPrefix(stack, "drillCopyContextResult|drillReadStartupFile|") {
					return
				}
				entered = true
				switch row.name {
				case "config_vanished":
					drillAssert(t, root.Remove(startupClone) == nil, "startup fixture could not remove the verified config")
					delete(before, "recovery/"+startupClone)
				case "config_changed":
					f, err := root.OpenFile(startupClone, os.O_WRONLY, 0)
					drillAssert(t, err == nil, "startup fixture could not open the verified config for damage")
					n, err := f.WriteAt([]byte(startupEdit), 0)
					drillAssert(t, f.Close() == nil && err == nil && n == len(startupEdit), "startup fixture could not replace the config bytes")
					key := "recovery/" + startupClone
					entry := before[key]
					entry.data = startupEdit
					before[key] = entry
				}
			}}
			s, err := drillStartupAdmit(ctx, r, r.lock)
			drillAssert(t, entered, "startup fixture did not reach the second config proof")
			drillAssert(t, opened == (row.name != "config_type"), row.failure)
			drillStartupResult(t, s, err, "config_unreadable", row.failure)
			checkpointUnchanged(t, r.c, before)
		})
	}
}

func testDrillStartupSources(t *testing.T) {
	for _, row := range []struct{ name, reason, failure string }{
		{"source_running", "source_not_cold", "startup admitted an owned running source"},
		{"source_unowned", "source_not_cold", "startup continued past an unowned source process"},
		{"source_pid", "source_not_cold", "startup accepted a dead source PID file"},
		{"service_wants_run", "source_intent", "startup admitted running service intent"},
		{"service_transition", "source_intent", "startup admitted a pending service transition"},
		{"service_binding_alone", "source_intent", "startup admitted a binding without a descriptor"},
		{"maintenance_active", "source_intent", "startup admitted an active maintenance fence"},
		{"source_control", "source_not_cold", "startup admitted a witness without shutdown state"},
		{"source_ports_invalid", "source_ports", "startup admitted an invalid recorded kept port"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _ := drillStartupFixture(t, nil, func(v *checkpointVerifyCase) {
				if row.name == "source_control" {
					v.witness.Control.State = "in production"
					v.document(checkpointWitnessName, v.witness)
				}
				if row.name == "source_ports_invalid" {
					var m Manifest
					drillAssert(t, json.Unmarshal(v.read("manifest.json"), &m) == nil, "startup fixture could not decode the kept manifest")
					m.Ports.WorkerMetrics = 65536
					v.document("manifest.json", m)
					v.contentSeal("manifest.json")
				}
			})
			switch row.name {
			case "source_running":
				start, alive, err := processIdentity(os.Getpid())
				drillAssert(t, err == nil && alive, "startup fixture could not observe the test process")
				checkpointRecord(t, r.c, start)
			case "source_unowned":
				checkpointWrite(t, r.c, "pg/postmaster.pid", fmt.Sprintf("%d\n%s\n1\n", os.Getpid(), r.c.path("pg")))
			case "source_pid":
				const pid = 2147483647
				_, alive, err := processIdentity(pid)
				drillAssert(t, err == nil && !alive, "startup fixture could not prove the selected PID dead")
				checkpointWrite(t, r.c, "pg/postmaster.pid", fmt.Sprintf("%d\n%s\n1\n", pid, r.c.path("pg")))
			case "service_wants_run", "service_transition":
				drillStartupService(t, r, row.name == "service_transition")
			case "service_binding_alone":
				drillAssert(t, privateDir(r.c.path("service"), true) == nil, "could not make the binding fixture directory")
				raw, ok := servicebinding.Encode(servicebinding.Record{Generation: admittedFixtureGeneration, ActivationRevision: 1, Revision: 1})
				drillAssert(t, ok && writeAtomicBytes(r.c.path("service", servicebinding.FileName), raw, nil) == nil, "could not write the binding fixture")
			case "maintenance_active":
				fence := maintenanceFence{Generation: 1, OperationID: r.operation, Since: time.Now()}
				drillAssert(t, writeAtomic(r.c.path("journal", "maintenance.json"), fence, nil) == nil, "startup fixture could not publish a maintenance fence")
			}
			before := checkpointTreeState(t, r.c)
			coldCuts := 0
			ctx := drillStartupProbe{r.ctx, func(stack string) {
				if strings.HasPrefix(stack, "drillCopyContextResult|(*Cell).drillSourceCold|") {
					coldCuts++
				}
			}}
			s, err := drillStartupAdmit(ctx, r, r.lock)
			drillAssert(t, row.name != "source_unowned" || coldCuts == 1, row.failure)
			drillStartupResult(t, s, err, row.reason, row.failure)
			checkpointUnchanged(t, r.c, before)
		})
	}
	if drillStartupWindowsRows != nil {
		drillStartupWindowsRows(t)
	}
}

var drillStartupWindowsRows func(*testing.T)

func drillStartupService(t *testing.T, r *drillReserveRun, transition bool) {
	t.Helper()
	uid, ownerErr := serviceOwner()
	host, hostErr := os.Executable()
	m, manifestErr := readManifest(r.ctx, r.c.cfg.Root)
	drillAssert(t, ownerErr == nil && hostErr == nil && manifestErr == nil, "startup fixture could not bind its service descriptor")
	d := ServiceDescriptor{Version: 1, InstallationID: m.InstallationID, UID: uid, Root: r.c.cfg.Root, Adapter: "foreground", Scope: "user",
		Payload: ServicePayload{Host: host, Generation: "fixture"}, Runtime: "local", DesiredState: "running", Revision: 1, ResourceProfile: "unconfigured"}
	if transition {
		d.DesiredState = "stopped"
	}
	drillAssert(t, privateDir(r.c.path("service"), true) == nil && writeAtomic(r.c.path("service", "descriptor.json"), d, nil) == nil,
		"startup fixture could not plant a valid descriptor")
	_, err := r.c.serviceDescriptor(r.ctx)
	drillAssert(t, err == nil, "startup fixture descriptor did not pass validation")
	if transition {
		drillAssert(t, writeAtomic(r.c.path("service", "transition.json"), d, nil) == nil, "startup fixture could not plant a pending transition")
	}
}
