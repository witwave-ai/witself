//go:build linux || windows

package localcell

import (
	"context"
	"maps"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func drillStartFixtureEvidence(h *drillStartupHandoff) drillStartEvidence {
	s := h.state
	marker, _ := drillProcessMarker(h.profile, h.guard.endpoint.Port())
	a := drillStartMeasurement{
		image: [32]byte{1}, dependencies: [32]byte{2}, abi: [32]byte{3}, major: s.record.Binding.PostgresMajor, minor: "fixture-minor",
		inventoryDigest: s.record.Binding.InventorySHA256, control: s.witness.Control, operation: s.op, marker: marker,
		profileVersion: drillProcessProfileVersion, platform: runtime.GOOS, startupAllowed: true, catalogAllowed: true,
	}
	for _, entry := range s.inventory.Entries {
		if entry.Path == "pg/global/pg_control" {
			a.controlDigest = entry.SHA256
		}
	}
	m := a
	return drillStartEvidence{approved: &a, measured: &m}
}

type drillProcessFixture struct {
	r            *drillReserveRun
	h            *drillStartupHandoff
	listener     *drillCountingListener
	evidence     drillStartEvidence
	op, step     context.Context
	cut, cutStep context.CancelFunc
}

func newDrillProcessFixture(t *testing.T) drillProcessFixture {
	t.Helper()
	r, _ := drillPublishFixture(t)
	op, cut := context.WithCancel(r.ctx)
	step, cutStep := context.WithCancel(r.ctx)
	t.Cleanup(cut)
	t.Cleanup(cutStep)
	listener := drillFixtureListener(65535)
	h, err := r.c.prepareDrillStartupWithSource(withBindOperation(step, op), r.lock, drillSequenceID, r.id, r.operation, r.allowance,
		func(context.Context) (net.Listener, error) { return listener, nil })
	drillAssert(t, h != nil && err == nil && h.ctx == op, "process fixture did not obtain the live operation handoff")
	t.Cleanup(func() { _ = h.close() })
	return drillProcessFixture{r, h, listener, drillStartFixtureEvidence(h), op, step, cut, cutStep}
}

func (f drillProcessFixture) admit(t *testing.T, h *drillStartupHandoff, lock *operationLock, want error, failure string) *drillProcessPlan {
	t.Helper()
	tree, closes := checkpointTreeState(t, f.r.c), f.listener.closes
	defer func() {
		if recover() != nil {
			t.Error(failure)
		}
		drillAssert(t, maps.Equal(tree, checkpointTreeState(t, f.r.c)) && closes == f.listener.closes, failure+" changed custody or disk")
	}()
	p, err := f.r.c.admitDrillProcess(h, lock, f.evidence)
	t.Cleanup(func() { _ = p.close() })
	drillAssert(t, reflect.DeepEqual(err, want) && (p != nil) == (want == nil), failure)
	return p
}

func TestDrillLaunchAdmission(t *testing.T) {
	invalid, lockRequired := drillStartupError{reason: "handoff_invalid"}, drillStartupError{reason: "lock_required"}
	t.Run("control", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		args, profile := slices.Clone(f.h.args), f.h.profile
		marker := f.evidence.measured.marker
		p := f.admit(t, f.h, f.r.lock, nil, "control could not acquire plan")
		drillAssert(t, slices.Equal(p.args, append(args, "-c", "cluster_name="+string(marker))), "control did not append the canonical marker once")
		drillAssert(t, f.h.state == nil && f.h.guard == nil && p.state != nil && p.lock == f.r.lock && p.ctx == f.op && p.measurement == *f.evidence.measured && slices.Equal(p.profile.main, profile.main), "control did not transfer custody")
		for _, file := range p.files {
			drillAssert(t, file != nil, "control did not retain a live handle")
		}
		copied := *p
		drillAssert(t, copied.close() == invalid && f.listener.closes == 0, "copied plan released live custody")
		drillAssert(t, p.releaseGuard() == nil && p.close() == nil && f.listener.closes == 1 && f.r.c.drillSourceLockHeld(f.r.lock), "control plan did not close its custody exactly once")
		drillAssert(t, p.close() == invalid, "spent plan accepted another close")
		for _, file := range []*drillProcessPlan{nil, {}} {
			drillAssert(t, file.close() == invalid, "empty plan accepted close")
		}
	})
	for _, row := range []struct {
		name string
		want error
	}{
		{"nil_handoff", invalid}, {"zero_handoff", invalid}, {"closed_handoff", invalid}, {"consumed", invalid},
		{"no_guard", invalid}, {"no_guard_listener", invalid},
		{"nil_lock", lockRequired}, {"wrong_lock", lockRequired}, {"released_lock", lockRequired},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDrillProcessFixture(t)
			h, lock := f.h, f.r.lock
			switch row.name {
			case "nil_handoff":
				h = nil
			case "zero_handoff":
				h = &drillStartupHandoff{}
			case "closed_handoff":
				drillAssert(t, h.close() == nil, "could not close the handoff fixture")
			case "consumed":
				f.admit(t, h, lock, nil, "could not consume the handoff fixture")
			case "no_guard":
				guard := h.guard
				h.guard = nil
				defer func() { h.guard = guard }()
			case "no_guard_listener":
				h.guard.listener = nil
				defer func(guard *drillPortGuard) { guard.listener = f.listener }(h.guard)
			case "nil_lock":
				lock = nil
			case "wrong_lock":
				lock = &operationLock{files: f.r.lock.files}
			case "released_lock":
				drillAssert(t, lock.Close() == nil, "could not close the lent lock fixture")
			}
			f.admit(t, h, lock, row.want, "process refusal differed for "+row.name)
		})
	}
	t.Run("operation_cut", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		direct := 0
		f.h.ctx = drillStartupProbe{f.op, func(stack string) {
			if strings.HasPrefix(stack, "drillCopyContextResult|(*Cell).admitDrillProcess|") {
				direct++
				if direct == 12 {
					f.cut()
				}
			}
		}}
		f.admit(t, f.h, f.r.lock, drillCopyCancelled(context.Canceled), "final operation cut did not win")
		drillAssert(t, direct == 12 && f.h.state != nil, "final operation check did not retain the handoff")
	})
	t.Run("after_step_cut", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.h.ctx = withBindOperation(f.h.ctx, f.step)
		name := f.r.c.path("recovery", drillSequenceID, drillLaunchConfig)
		stage := 0
		f.h.state.ops.now = func() time.Time {
			if stage == 0 {
				drillAssert(t, os.Rename(name, name+".held") == nil, "profile fixture could not hold the name")
				stage++
			}
			return time.Time{}
		}
		f.h.state.ops.transient = func(err error) bool {
			if stage != 1 {
				return false
			}
			drillAssert(t, err != nil, "profile fixture did not witness a failed open")
			f.cutStep()
			stage++
			return true
		}
		f.h.state.ops.sleep = func(ctx context.Context, _ time.Duration) {
			drillAssert(t, stage == 2 && f.step.Err() != nil && ctx.Err() == nil, "profile wait did not use the operation bound")
			drillAssert(t, os.Rename(name+".held", name) == nil, "profile fixture could not release the name")
			stage++
		}
		f.admit(t, f.h, f.r.lock, nil, "step cut stopped profile admission")
		drillAssert(t, stage == 3, "profile holder release did not follow the step cut")
	})
	testDrillLaunchProfile(t)
	testDrillLaunchBindings(t)
}

func testDrillLaunchProfile(t *testing.T) {
	for _, row := range []string{"profile_leaf", "profile_bytes", "profile_foreign", "profile_link", "profile_count", "argv_changed"} {
		t.Run(row, func(t *testing.T) {
			f := newDrillProcessFixture(t)
			name := f.r.c.path("recovery", drillSequenceID, drillLaunchConfig)
			switch row {
			case "profile_leaf":
				drillAssert(t, os.Rename(f.r.c.path("recovery", drillSequenceID, drillReserveAllowance), name+".other") == nil, "could not rename the profile fixture")
			case "profile_bytes":
				checkpointRewrite(t, name)
			case "profile_foreign":
				parked, swapped := filepath.Join(t.TempDir(), "parked"), false
				f.h.ctx = drillStartupProbe{f.op, func(stack string) {
					if !swapped && strings.HasPrefix(stack, "checkpointContextReader.Read|") && strings.Contains(stack, "drillProfileBytesMatch|") {
						swapped = true
						drillAssert(t, os.Rename(name, parked) == nil, "could not replace the held profile fixture")
						checkpointWrite(t, f.r.c, "recovery/"+drillSequenceID+"/"+drillLaunchConfig, string(f.h.profile.main))
					}
				}}
			case "profile_link":
				drillAssert(t, os.Link(name, filepath.Join(t.TempDir(), "second-link")) == nil,
					"could not link the profile fixture")
			case "profile_count":
				checkpointWrite(t, f.r.c, filepath.Join("recovery", drillSequenceID, "zz-extra"), "")
			case "argv_changed":
				f.h.args[1] += ".foreign"
			}
			f.admit(t, f.h, f.r.lock, drillStartupError{reason: "profile_rebound"}, "process refusal differed for "+row)
		})
	}
}

func testDrillLaunchBindings(t *testing.T) {
	for _, row := range []struct{ name, refusal string }{
		{"record_changed", "record_binding"}, {"clone_changed", "copy_mismatch"}, {"source_running", "source_not_cold"},
		{"source_intent", "source_intent"}, {"wrong_image", "start_evidence"}, {"wrong_abi", "start_evidence"},
		{"stale_proof", "start_evidence"}, {"catalog_unproved", "start_evidence"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDrillProcessFixture(t)
			m := f.evidence.measured
			switch row.name {
			case "record_changed":
				checkpointRewrite(t, f.r.c.path("recovery", drillSequenceID, drillRootRecordName))
			case "clone_changed":
				checkpointRewrite(t, f.r.c.path("recovery", drillSequenceID, drillReserveClone, "pg", "PG_VERSION"))
			case "source_running":
				checkpointWrite(t, f.r.c, "pg/postmaster.pid", "fixture process")
			case "source_intent":
				drillStartupService(t, f.r, false)
			case "wrong_image":
				m.image[0]++
			case "wrong_abi":
				m.abi[0]++
			case "stale_proof":
				m.marker = "drill-AAAAAAAAAAAAAAAAAAAAAAAAAA"
				f.evidence.approved.marker = m.marker
			case "catalog_unproved":
				m.catalogAllowed = false
			}
			var want error = drillStartupError{reason: row.refusal}
			if row.name == "clone_changed" {
				want = drillCopyError{reason: row.refusal}
			}
			f.admit(t, f.h, f.r.lock, want, "process refusal differed for "+row.name)
		})
	}
}
