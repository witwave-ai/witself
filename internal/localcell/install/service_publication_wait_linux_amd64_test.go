package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

type publicationWaitManager struct {
	testServiceManager
	paths func(localcell.ServiceIdentity) unitPaths
}

func (m publicationWaitManager) SystemdUnitPaths(d localcell.ServiceIdentity) (string, string) {
	p := m.paths(d)
	return p.unit, p.link
}

func TestServicePublicationWait(t *testing.T) {
	for _, site := range []string{"desired", "fresh-record", "healthy-record", "apply"} {
		t.Run(site, func(t *testing.T) {
			// Use the service fixture's building blocks without installing its
			// package-wide removal adapter. Each launch gets its own login.
			root := filepath.Join(shortTempDir(t), "cell")
			home := removeLogin(t, root)
			t.Setenv("WITSELF_RUNTIME", "local")
			dir := filepath.Join(home, "config", "systemd", "user")
			paths := unitPaths{filepath.Join(dir, removeUnit), filepath.Join(dir, "default.target.wants", removeUnit)}
			removeMust(t, trust.CreateInstallation(t.Context(), root, removeID))
			removeManifest(t, root, removeID)
			removeWrite(t, root, ".owner.lock", nil)
			removeWrite(t, root, "run/operation.lock", nil)
			removeMust(t, os.Mkdir(filepath.Join(root, "pg"), 0700))
			payload := removeStage(t, root)
			if site == "desired" {
				removeWrite(t, root, registrationRecord, []byte(paths.encode()))
			}
			synctest.Test(t, func(t *testing.T) {
				publicationWaitLaunch(t, site, root, paths, payload)
			})
		})
	}
}

// Release synchronously at the third pause boundary so the next admission
// cannot race a timer waking at the same virtual instant.
type publicationWaitLock struct {
	root   string
	owner  *lockfile.Guard
	start  time.Time
	pauses int
	check  func()
}

const publicationWaitTick = 100 * time.Millisecond

func (l *publicationWaitLock) hold(t *testing.T) {
	if !l.start.IsZero() {
		t.Fatal("repeated contention site")
	}
	owner, err := lockfile.AcquireExisting(t.Context(), l.root, ".owner.lock")
	if err != nil {
		t.Fatal("could not hold owner")
	}
	l.owner, l.start = owner, time.Now()
	t.Cleanup(func() {
		if l.owner != nil {
			removeMust(t, l.owner.Close())
		}
	})
	l.check()
}

func (l *publicationWaitLock) release(t *testing.T) {
	if time.Since(l.start) != 3*publicationWaitTick || l.owner.Close() != nil {
		t.Fatal("owner release missed the third tick")
	}
	l.owner = nil
}

func (l *publicationWaitLock) wrap(t *testing.T, calls *serviceCalls) {
	pause := calls.pause
	calls.pause = func(ctx context.Context, delay time.Duration) {
		if l.owner == nil || delay != publicationWaitTick || time.Since(l.start) != time.Duration(l.pauses)*delay {
			t.Fatal("unexpected pause outside the owner wait or wrong cadence")
		}
		l.check()
		pause(ctx, delay)
		l.pauses++
		l.check()
		if l.pauses == 3 {
			l.release(t)
		}
	}
}

func publicationWaitLaunch(t *testing.T, site, root string, paths unitPaths, payload localcell.ServicePayload) {
	calls := serviceDefaults()
	cell, err := localcell.New(localcell.Config{Root: root})
	removeMust(t, err)
	healthy := site == "healthy-record"
	seeded := site == "desired"
	var prepared, running localcell.ServiceDescriptor
	if healthy {
		removeMust(t, calls.prepare(t.Context(), root, removeID))
		removeMust(t, cell.SetServiceDesiredState(t.Context(), "running"))
		running = serviceDescriptor(t, root)
	}
	var record os.FileInfo
	checkRecord := func(present bool) {
		t.Helper()
		got, err := readRegistration(root, removeID)
		if err != nil || present && got != paths || !present && got != (unitPaths{}) {
			t.Fatal("unexpected registration contents")
		}
		if present {
			info, err := os.Lstat(filepath.Join(root, registrationRecord))
			if err != nil || record != nil && !os.SameFile(record, info) {
				t.Fatal("registration missing or replaced")
			}
			record = info
		}
	}
	checkRecord(seeded)

	const fresh = "status manager prepare plan"
	const repeat = "status manager inspect pid peer observe pid peer inspect ready"
	blocked := map[string]string{
		"desired":        "status manager prepare",
		"fresh-record":   fresh,
		"healthy-record": repeat,
		"apply":          fresh,
	}[site]
	var trace string
	var attempts, effects, pathCalls int
	wait := publicationWaitLock{root: root}
	wait.check = func() {
		serviceGuard(t, root, ".owner.lock", true)
		serviceGuards(t, root, !healthy && site != "apply", !healthy)
		checkRecord(seeded || site == "apply")
		want := running
		if seeded {
			want = prepared
		}
		if trace != blocked || !reflect.DeepEqual(serviceDescriptor(t, root), want) {
			t.Fatal("wrong phase or descriptor during owner contention")
		}
	}
	wait.wrap(t, &calls)

	prepare := calls.prepare
	calls.prepare = func(ctx context.Context, path, id string) error {
		if healthy || path != root || id != removeID || trace != "status manager" {
			t.Fatal("unexpected preparation")
		}
		serviceGuards(t, root, false, false)
		if err := prepare(ctx, path, id); err != nil {
			t.Fatal("preparation failed")
		}
		trace += " prepare"
		prepared = serviceDescriptor(t, root)
		if prepared.InstallationID != id || prepared.Root != root || prepared.DesiredState != "stopped" ||
			prepared.Revision != 1 || prepared.Payload.Host != filepath.Join(root, "witself-service-host") || prepared.Payload.Generation != id+"-1" ||
			prepared.Payload.Args == nil || len(prepared.Payload.Args) != 0 {
			t.Fatal("unexpected prepared descriptor")
		}
		running = prepared
		running.DesiredState = "running"
		running.Revision++
		return nil
	}

	var manager publicationWaitManager
	calls.manager = func() localcell.ServiceAdapter {
		trace += " manager"
		return &manager
	}
	manager.paths = func(d localcell.ServiceIdentity) unitPaths {
		pathCalls++
		if d.InstallationID != removeID {
			t.Fatal("path lookup changed installation")
		}
		switch {
		case seeded && pathCalls == 1:
			serviceGuards(t, root, false, false)
			if trace != "status manager" || d.Root != "" {
				t.Fatal("missing initial record comparison")
			}
		case seeded && pathCalls == 2:
			if !reflect.DeepEqual(d, prepared) {
				t.Fatal("second comparison missed prepared descriptor")
			}
			wait.hold(t)
		default:
			serviceGuards(t, root, !healthy, !healthy)
			checkRecord(seeded)
			if !reflect.DeepEqual(d, running) || !healthy && trace != fresh || healthy && trace != repeat {
				t.Fatal("registration outside publication phase")
			}
			// A record retry may reuse the paths or look them up again.
			if !seeded && site != "apply" && pathCalls == 1 {
				wait.hold(t)
			}
		}
		return paths
	}
	var plan localcell.ServicePlan
	manager.plan = func(d localcell.ServiceDescriptor) (localcell.ServicePlan, error) {
		serviceGuards(t, root, true, true)
		if healthy || !reflect.DeepEqual(d, running) {
			t.Fatal("plan missed the single desired revision")
		}
		trace += " plan"
		plan = localcell.ServicePlan{Spec: d, RequiredPrivilege: "user", Observation: localcell.ServiceObservation{Available: true}}
		return plan, nil
	}
	manager.apply = func(p localcell.ServicePlan) error {
		serviceGuards(t, root, false, true)
		checkRecord(true)
		if healthy || trace != fresh || !reflect.DeepEqual(p, plan) || !reflect.DeepEqual(serviceDescriptor(t, root), running) {
			t.Fatal("apply changed plan, descriptor or phase")
		}
		attempts++
		if site == "apply" && attempts == 1 {
			wait.hold(t)
		}
		// Exercise the same acquireLock contention as adapter admission on
		// a stopped fixture. No unit writes or manager commands are run.
		hold, err := cell.HoldForRemoval(t.Context())
		if err != nil {
			if site != "apply" || wait.owner == nil || !errors.Is(err, localcell.ErrLocked) {
				t.Fatal("unexpected admission refusal")
			}
			return err
		}
		effects++
		trace += " effect"
		removeMust(t, hold.Close())
		return nil
	}

	manager.inspect = func(d localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
		serviceGuards(t, root, false, false)
		if !reflect.DeepEqual(d, running) || !healthy && effects != 1 {
			t.Fatal("inspection without a matching running service")
		}
		trace += " inspect"
		return localcell.ServiceObservation{Available: true, Owned: true, Registered: true}, nil
	}
	calls.mainPID = func(_ context.Context, id string) int {
		serviceGuards(t, root, false, false)
		if id != removeID {
			t.Fatal("manager lookup changed installation")
		}
		trace += " pid"
		return 42
	}
	calls.peer = func(_ context.Context, path string) int {
		if path != root {
			t.Fatal("peer lookup changed root")
		}
		trace += " peer"
		return 42
	}
	calls.control = func(_ *localcell.Cell, _ context.Context, action string) (localcell.ServiceStatus, error) {
		serviceGuards(t, root, false, false)
		checkRecord(!healthy)
		if healthy && action != "observe" || !healthy && action != "health" {
			t.Fatal("unexpected control action")
		}
		trace += " " + action
		return localcell.ServiceStatus{Healthy: true, State: "running", DesiredState: "running", Generation: payload.Generation}, nil
	}
	const endpoint = "ready"
	calls.status = func(_ context.Context, path string) (StatusResult, error) {
		serviceGuards(t, root, false, false)
		if path != root {
			t.Fatal("status changed root")
		}
		if trace == "" {
			trace = "status"
			if !healthy {
				return StatusResult{InstallationID: removeID, State: "stopped"}, nil
			}
		} else {
			trace += " ready"
		}
		return StatusResult{InstallationID: removeID, State: "running", Ready: true, Endpoint: endpoint}, nil
	}
	calls.exec = func(string, []string, []string) error {
		t.Fatal("unexpected exec")
		return nil
	}
	calls.closeRange = func(uint, uint, uint) error {
		t.Fatal("unexpected descriptor handoff")
		return nil
	}

	got, err := calls.run(t.Context(), root, true)
	if wait.start.IsZero() {
		t.Fatal("launch did not reach the intended owner acquisition")
	}
	elapsed := time.Since(wait.start)
	serviceGuards(t, root, false, false)
	if wait.owner != nil {
		// Preserve the full hold even when launch returns early. Only the
		// caller's pauses and elapsed time at return count as progress.
		serviceGuard(t, root, ".owner.lock", true)
		serviceDefaults().pause(t.Context(), 3*publicationWaitTick-elapsed)
		wait.release(t)
	}
	serviceGuard(t, root, ".owner.lock", false)
	if err != nil {
		checkRecord(seeded || site == "apply")
		want := running
		if seeded {
			want = prepared
		}
		kind := ServiceDescriptorNone
		if healthy {
			kind = ServiceDescriptorCut
		}
		partial := ServiceResult{InstallationID: removeID, MayHaveChanged: !healthy, DescriptorKind: kind}
		if err != ServiceBusy || got != partial || trace != blocked || effects != 0 ||
			!reflect.DeepEqual(serviceDescriptor(t, root), want) {
			t.Fatal("unexpected refusal or effects outside the contested site")
		}
		t.Fatalf("%s returned busy instead of continuing after three pauses: elapsed=%v pauses=%d paths=%d admissions=%d effects=%d trace=%s",
			site, elapsed, wait.pauses, pathCalls, attempts, effects, trace)
	}
	if wait.pauses != 3 || elapsed != 3*publicationWaitTick {
		t.Fatalf("continuation took %v in %d pauses, want three 100ms pauses", elapsed, wait.pauses)
	}
	wantTrace := fresh + " effect pid peer health pid peer inspect ready"
	wantAttempts, wantEffects := 1, 1
	if healthy {
		wantTrace, wantAttempts, wantEffects = repeat, 0, 0
	} else if site == "apply" {
		wantAttempts = 4
	}
	if trace != wantTrace || attempts != wantAttempts || effects != wantEffects ||
		seeded && pathCalls != 3 || site == "apply" && pathCalls != 1 {
		t.Fatalf("launch phases changed: paths=%d admissions=%d effects=%d trace=%s", pathCalls, attempts, effects, trace)
	}
	checkRecord(true)
	if !reflect.DeepEqual(serviceDescriptor(t, root), running) {
		t.Fatal("final descriptor differs from the confirmed revision")
	}
	kind := ServiceDescriptorNone
	if healthy {
		kind = ServiceDescriptorCut
	}
	if got != (ServiceResult{InstallationID: removeID, Endpoint: endpoint, AlreadyHealthy: healthy, MayHaveChanged: true, DescriptorKind: kind}) {
		t.Fatal("continuation lost the confirmed result or publication effect")
	}
}
