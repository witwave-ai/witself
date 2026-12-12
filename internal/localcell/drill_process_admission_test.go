//go:build linux || windows

package localcell

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"math"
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
	if p != nil {
		t.Cleanup(func() { _ = p.close() })
	}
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
			func() {
				defer func() {
					if recover() != nil {
						t.Error("empty plan close panicked")
					}
				}()
				drillAssert(t, file.close() == invalid, "empty plan accepted close")
			}()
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
	testDrillLaunchWindowsPaths(t)
	testDrillLaunchLinuxAdmission(t)
	// A live state and guard need an operation context. Nil refuses before
	// the first context question. The original context is the accepted side.
	t.Run("no_context", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		ctx, state, guard := f.h.ctx, f.h.state, f.h.guard
		f.h.ctx = nil
		t.Cleanup(func() { f.h.ctx = ctx })
		f.admit(t, f.h, f.r.lock, drillStartupError{reason: "handoff_invalid"}, "process refusal differed for no_context")
		drillAssert(t, f.h.state == state && f.h.guard == guard, "no_context lost the live handoff")
	})
	testDrillProcessWindowsOfCancellation(t)
	testDrillProcessProfileEdges(t)
	testDrillProcessEvidenceEdges(t)
	testDrillProcessCleanupErrors(t)
}

const processDirectContext = "drillCopyContextResult|(*Cell).admitDrillProcess|"

func (f drillProcessFixture) watchContext(t *testing.T, observe func(string)) {
	t.Helper()
	ctx := f.h.ctx
	f.h.ctx = drillStartupProbe{ctx, observe}
	t.Cleanup(func() { f.h.ctx = ctx })
}

func testDrillProcessWindowsOfCancellation(t *testing.T) {
	// A nil budget refuses before any context question. The fixture's
	// non-nil budget admits the same live guard and state.
	t.Run("budget_absent", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		state, budget := f.h.state, f.h.state.budget
		state.budget = nil
		t.Cleanup(func() { state.budget = budget })
		f.admit(t, f.h, f.r.lock, drillStartupError{reason: "handoff_invalid"}, "admission refusal differed for budget_absent")
	})

	// Each direct window accepts a nil context error and refuses cancellation.
	// The uncanceled control reaches all twelve direct questions. A cut
	// must stop at the question that observed it, before the next open or
	// check. In the loop, exercise each of the three positions separately.
	for _, row := range []struct {
		name, failure string
		checks        []int
	}{
		{"entry_cut", "admission refusal differed for entry_cut", []int{1}},
		{"intermediate_cut_after_count", "admission refusal differed for intermediate_cut_after_count", []int{2}},
		{"intermediate_cut_before_open", "admission refusal differed for intermediate_cut_before_open", []int{3, 5, 7}},
		{"intermediate_cut_after_open", "admission refusal differed for intermediate_cut_after_open", []int{4, 6, 8}},
		{"intermediate_cut_after_leaves", "admission refusal differed for intermediate_cut_after_leaves", []int{9}},
		{"intermediate_cut_after_clone", "admission refusal differed for intermediate_cut_after_clone", []int{10}},
		{"intermediate_cut_after_path", "admission refusal differed for intermediate_cut_after_path", []int{11}},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, boundary := range row.checks {
				f := newDrillProcessFixture(t)
				direct, later := 0, 0
				f.watchContext(t, func(stack string) {
					if f.op.Err() != nil {
						later++
					}
					if strings.HasPrefix(stack, processDirectContext) {
						direct++
						if direct == boundary {
							f.cut()
						}
					}
				})
				f.admit(t, f.h, f.r.lock, drillCopyCancelled(context.Canceled), row.failure)
				drillAssert(t, direct == boundary && later == 0, row.failure)
			}
		})
	}

	// Each predecessor accepts a live context and refuses a cut at its
	// first question, before opening anything. Only the listed refusal
	// translations may ask again. The control reaches all three proofs.
	const boundaryRefusal = "drillCopyFailure|(*Cell).checkDrillCopyBindings|"
	const startupRefusal = "drillCopyContextResult|drillStartupRefusal|"
	for _, row := range []struct {
		name, predecessor, failure string
		after                      []string
	}{
		{"operation_cut_at_record_binding", "(*Cell).checkDrillProfileRecord|", "admission refusal differed for operation_cut_at_record_binding",
			[]string{boundaryRefusal, startupRefusal + "(*Cell).checkDrillProfileRecord|", startupRefusal + "(*Cell).admitDrillProcess|"}},
		{"operation_cut_at_clone", "(*Cell).verifyClone|", "admission refusal differed for operation_cut_at_clone",
			[]string{boundaryRefusal}},
		{"operation_cut_at_path", "drillPlatformProcessPath|", "admission refusal differed for operation_cut_at_path",
			[]string{startupRefusal + "(*Cell).admitDrillProcess|"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDrillProcessFixture(t)
			var after []string
			f.watchContext(t, func(stack string) {
				if f.op.Err() != nil {
					after = append(after, stack)
				} else if strings.Contains(stack, row.predecessor) {
					f.cut()
				}
			})
			f.admit(t, f.h, f.r.lock, drillCopyCancelled(context.Canceled), row.failure)
			drillAssert(t, len(after) == len(row.after), row.failure)
			for i, prefix := range row.after {
				drillAssert(t, strings.HasPrefix(after[i], prefix), row.failure)
			}
		})
	}
}

func testDrillProcessProfileEdges(t *testing.T) {
	rebound := drillStartupError{reason: "profile_rebound"}
	// The byte guard admits zero, max-1 and exactly drillConfigMax for file
	// checking. The first refused size is max+1, and twice max also refuses.
	t.Run("profile_byte_cap", func(t *testing.T) {
		for _, size := range []int{0, drillConfigMax - 1, drillConfigMax, drillConfigMax + 1, 2 * drillConfigMax} {
			f := newDrillProcessFixture(t)
			f.h.profile.main = bytes.Repeat([]byte{'x'}, size)
			name := f.r.c.path("recovery", drillSequenceID, drillLaunchConfig)
			drillAssert(t, os.WriteFile(name, f.h.profile.main, 0o600) == nil, "profile byte cap fixture could not set the exact length")
			direct := 0
			f.watchContext(t, func(stack string) {
				if strings.HasPrefix(stack, processDirectContext) {
					direct++
				}
			})
			f.admit(t, f.h, f.r.lock, rebound, "profile_byte_cap did not return the typed refusal")
			want := 2
			if size <= drillConfigMax {
				want = 11 // All readers and the path proof precede marker rejection.
			}
			drillAssert(t, direct == want, "admission refusal differed for profile_byte_cap")
		}
	})

	// A nil error from the first open reaches its byte proof. The second
	// leaf's absent name returns a non-transient error, before link checking.
	t.Run("profile_open_error", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		state := f.h.state
		ops := state.ops
		t.Cleanup(func() { state.ops = ops })
		name := f.r.c.path("recovery", drillSequenceID, drillLaunchHBA)
		calls, faults, direct := 0, 0, 0
		heldName := false
		t.Cleanup(func() {
			if heldName {
				_ = os.Rename(name+".held", name)
			}
		})
		state.ops.now = func() time.Time {
			calls++
			if calls == 2 {
				drillAssert(t, os.Rename(name, name+".held") == nil, "profile open error fixture could not hold the second name")
				heldName = true
			}
			return time.Time{}
		}
		state.ops.transient = func(err error) bool {
			drillAssert(t, calls == 2 && errors.Is(err, os.ErrNotExist), "profile open error fixture did not observe the missing second name")
			drillAssert(t, os.Rename(name+".held", name) == nil, "profile open error fixture could not restore the second name")
			heldName = false
			faults++
			return false
		}
		f.watchContext(t, func(stack string) {
			if strings.HasPrefix(stack, processDirectContext) {
				direct++
			}
		})
		f.admit(t, f.h, f.r.lock, rebound, "admission refusal differed for profile_open_error")
		drillAssert(t, calls == 2 && faults == 1 && direct == 5, "admission refusal differed for profile_open_error")
	})

	// Marker rendering refuses bytes with no marker line even when the
	// matched profile file has those exact bytes. Canonical bytes admit.
	t.Run("marker_render_fail", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.h.profile.main = []byte("cluster_name is absent\n")
		name := f.r.c.path("recovery", drillSequenceID, drillLaunchConfig)
		drillAssert(t, os.WriteFile(name, f.h.profile.main, 0o600) == nil, "marker render fixture could not replace the profile")
		f.admit(t, f.h, f.r.lock, rebound, "admission refusal differed for marker_render_fail")
	})

	// Canonical bytes admit. Changing one byte in a nonempty profile, or
	// adding one to empty ident, refuses when the file matches the handoff.
	for _, row := range []struct {
		leaf, name, failure string
		profileBytes        func(*drillProfile) *[]byte
	}{
		{drillLaunchConfig, "canonical_main_mismatch", "admission refusal differed for canonical_main_mismatch", func(p *drillProfile) *[]byte { return &p.main }},
		{drillLaunchHBA, "canonical_hba_mismatch", "admission refusal differed for canonical_hba_mismatch", func(p *drillProfile) *[]byte { return &p.hba }},
		{drillLaunchIdent, "canonical_ident_mismatch", "admission refusal differed for canonical_ident_mismatch", func(p *drillProfile) *[]byte { return &p.ident }},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDrillProcessFixture(t)
			part := row.profileBytes(&f.h.profile)
			replacement := slices.Clone(*part)
			if len(replacement) == 0 {
				replacement = []byte{'x'}
			} else {
				replacement[0] ^= 1
			}
			*part = replacement
			name := f.r.c.path("recovery", drillSequenceID, row.leaf)
			drillAssert(t, os.WriteFile(name, replacement, 0o600) == nil, "canonical profile fixture could not set the changed byte")
			f.admit(t, f.h, f.r.lock, rebound, row.failure)
		})
	}
}

func testDrillProcessEvidenceEdges(t *testing.T) {
	// Nil approval refuses. The distinct fixture approval accepts.
	t.Run("evidence_nil_approved", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.approved = nil
		f.admitBadEvidence(t, "admission refusal differed for evidence_nil_approved")
	})

	// Nil measurement refuses. The distinct fixture measurement accepts.
	t.Run("evidence_nil_measured", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.measured = nil
		f.admitBadEvidence(t, "admission refusal differed for evidence_nil_measured")
	})

	// The same pointer twice refuses. Two distinct equal values accept.
	t.Run("evidence_alias", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.measured = f.evidence.approved
		f.admitBadEvidence(t, "admission refusal differed for evidence_alias")
	})

	// Two zero image hashes refuse. Matching nonzero {1} hashes accept.
	t.Run("evidence_image_zero", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.approved.image = [32]byte{}
		f.evidence.measured.image = [32]byte{}
		f.admitBadEvidence(t, "admission refusal differed for evidence_image_zero")
	})

	// Two zero dependency hashes refuse. Matching nonzero {2} hashes accept.
	t.Run("evidence_dependencies_zero", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.approved.dependencies = [32]byte{}
		f.evidence.measured.dependencies = [32]byte{}
		f.admitBadEvidence(t, "admission refusal differed for evidence_dependencies_zero")
	})

	// Distinct nonzero dependency hashes refuse. Matching {2} hashes accept.
	t.Run("evidence_dependencies_mismatch", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.measured.dependencies = [32]byte{255}
		f.admitBadEvidence(t, "admission refusal differed for evidence_dependencies_mismatch")
	})

	// Two zero ABI hashes refuse. Matching nonzero {3} hashes accept.
	t.Run("evidence_abi_zero", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.approved.abi = [32]byte{}
		f.evidence.measured.abi = [32]byte{}
		f.admitBadEvidence(t, "admission refusal differed for evidence_abi_zero")
	})

	// Matching empty minors refuse. A matching fixture-minor accepts.
	t.Run("evidence_minor_empty", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.approved.minor = ""
		f.evidence.measured.minor = ""
		f.admitBadEvidence(t, "admission refusal differed for evidence_minor_empty")
	})

	// A different nonempty measured minor refuses. A matching fixture-minor accepts.
	t.Run("evidence_minor_mismatch", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.measured.minor = "different-minor"
		f.admitBadEvidence(t, "admission refusal differed for evidence_minor_mismatch")
	})

	// Empty major values refuse even when all three anchors are equal.
	// The record parser rejects this anchor before admission can compare it.
	t.Run("evidence_major_empty", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		drillAssert(t, f.evidence.binds(f.h.state, f.evidence.measured.marker), "fixture evidence did not bind before editing")
		f.h.state.record.Binding.PostgresMajor = ""
		f.evidence.approved.major = ""
		f.evidence.measured.major = ""
		drillAssert(t, !f.evidence.binds(f.h.state, f.evidence.measured.marker), "admission refusal differed for evidence_major_empty")
	})

	// Only a different approved major refuses. The record's major accepts.
	t.Run("evidence_major_mismatch", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.approved.major = "different"
		f.admitBadEvidence(t, "admission refusal differed for evidence_major_mismatch")
	})

	// Agreement on a different major refuses. The record's major accepts.
	t.Run("evidence_major_record", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.approved.major = "different"
		f.evidence.measured.major = "different"
		f.admitBadEvidence(t, "admission refusal differed for evidence_major_record")
	})

	// Empty inventory digests refuse even with equal anchors.
	// The record parser rejects this anchor before admission can compare it.
	t.Run("evidence_inventory_digest_empty", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		drillAssert(t, f.evidence.binds(f.h.state, f.evidence.measured.marker), "fixture evidence did not bind before editing")
		f.h.state.record.Binding.InventorySHA256 = ""
		f.evidence.approved.inventoryDigest = ""
		f.evidence.measured.inventoryDigest = ""
		drillAssert(t, !f.evidence.binds(f.h.state, f.evidence.measured.marker), "admission refusal differed for evidence_inventory_digest_empty")
	})

	// A different approved digest refuses. The record's digest accepts.
	t.Run("evidence_inventory_digest_mismatch", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.approved.inventoryDigest = "different"
		f.admitBadEvidence(t, "admission refusal differed for evidence_inventory_digest_mismatch")
	})

	// Agreement on a different digest refuses. The record's digest accepts.
	t.Run("evidence_inventory_digest_record", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.approved.inventoryDigest = "different"
		f.evidence.measured.inventoryDigest = "different"
		f.admitBadEvidence(t, "admission refusal differed for evidence_inventory_digest_record")
	})

	// A different approved control value refuses. The witness control accepts.
	t.Run("evidence_control_approved", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.approved.control = pgControlData{}
		f.admitBadEvidence(t, "admission refusal differed for evidence_control_approved")
	})

	// Agreement on a different control value refuses. The witness control accepts.
	t.Run("evidence_control_witness", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.approved.control = pgControlData{}
		f.evidence.measured.control = pgControlData{}
		f.admitBadEvidence(t, "admission refusal differed for evidence_control_witness")
	})

	// Empty operations refuse even with equal anchors. The fixture operation accepts.
	// The record parser rejects this anchor before admission can compare it.
	t.Run("evidence_operation_empty", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		drillAssert(t, f.evidence.binds(f.h.state, f.evidence.measured.marker), "fixture evidence did not bind before editing")
		f.h.state.op = ""
		f.h.state.record.OperationID = ""
		f.evidence.approved.operation = ""
		f.evidence.measured.operation = ""
		drillAssert(t, !f.evidence.binds(f.h.state, f.evidence.measured.marker), "admission refusal differed for evidence_operation_empty")
	})

	// A different approved operation refuses. The fixture operation accepts.
	t.Run("evidence_operation_approved", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.approved.operation = "different-operation"
		f.admitBadEvidence(t, "admission refusal differed for evidence_operation_approved")
	})

	// Only the copied state's different operation refuses. The fixture operation accepts.
	t.Run("evidence_operation_state", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.h.state.op = "different-operation"
		f.admitBadEvidence(t, "admission refusal differed for evidence_operation_state")
	})

	// State and receipts agree on a different operation. Only the record refuses.
	t.Run("evidence_operation_record", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.h.state.op = "different-operation"
		f.evidence.approved.operation = f.h.state.op
		f.evidence.measured.operation = f.h.state.op
		f.admitBadEvidence(t, "admission refusal differed for evidence_operation_record")
	})

	// Only the approved marker differs. The measured canonical marker accepts.
	t.Run("evidence_marker_approved", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.approved.marker = ""
		f.admitBadEvidence(t, "admission refusal differed for evidence_marker_approved")
	})

	// An approved version of zero refuses. Matching version 1 accepts.
	t.Run("evidence_profile_version_mismatch", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.approved.profileVersion = 0
		f.admitBadEvidence(t, "admission refusal differed for evidence_profile_version_mismatch")
	})

	// Matching version 0, its successor 2, MinInt or MaxInt refuses. Matching
	// current version 1 accepts.
	t.Run("evidence_profile_version_current", func(t *testing.T) {
		for _, version := range []int{0, drillProcessProfileVersion + 1, math.MinInt, math.MaxInt} {
			f := newDrillProcessFixture(t)
			f.evidence.approved.profileVersion = version
			f.evidence.measured.profileVersion = version
			f.admitBadEvidence(t, "admission refusal differed for evidence_profile_version_current")
		}
	})

	// A different approved platform refuses. Matching runtime.GOOS accepts.
	t.Run("evidence_platform_mismatch", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.approved.platform = ""
		f.admitBadEvidence(t, "admission refusal differed for evidence_platform_mismatch")
	})

	// Agreement on a platform other than runtime.GOOS refuses. The native name accepts.
	t.Run("evidence_platform_native", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.approved.platform = "different-os"
		f.evidence.measured.platform = "different-os"
		f.admitBadEvidence(t, "admission refusal differed for evidence_platform_native")
	})

	// False measured startup approval refuses. True accepts.
	t.Run("evidence_startup_measured", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.measured.startupAllowed = false
		f.admitBadEvidence(t, "admission refusal differed for evidence_startup_measured")
	})

	// False approved startup permission refuses. True accepts.
	t.Run("evidence_startup_approved", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.approved.startupAllowed = false
		f.admitBadEvidence(t, "admission refusal differed for evidence_startup_approved")
	})

	// False approved catalog permission refuses. True accepts.
	t.Run("evidence_catalog_approved", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.approved.catalogAllowed = false
		f.admitBadEvidence(t, "admission refusal differed for evidence_catalog_approved")
	})

	// An empty control digest refuses even with an equal entry. The genuine digest accepts.
	t.Run("evidence_control_digest_empty", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.approved.controlDigest = ""
		f.evidence.measured.controlDigest = ""
		f.changeControlEntryDigest(t, "")
		f.admitBadEvidence(t, "admission refusal differed for evidence_control_digest_empty")
	})

	// A different approved control digest refuses. The inventory's control digest accepts.
	t.Run("evidence_control_digest_mismatch", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.evidence.approved.controlDigest = "different"
		f.admitBadEvidence(t, "admission refusal differed for evidence_control_digest_mismatch")
	})

	// No pg_control entry refuses. The fixture's pg_control entry accepts.
	t.Run("evidence_inventory_entry_missing", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		state := f.h.state
		i := processControlEntry(t, state)
		state.inventory.Entries = slices.Delete(state.inventory.Entries, i, i+1)
		f.admitBadEvidence(t, "admission refusal differed for evidence_inventory_entry_missing")
	})

	// A non-file control entry refuses. The original file entry accepts.
	t.Run("evidence_inventory_entry_type", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		state := f.h.state
		i := processControlEntry(t, state)
		state.inventory.Entries[i].Type = "dir"
		f.admitBadEvidence(t, "admission refusal differed for evidence_inventory_entry_type")
	})

	// A different control entry digest refuses. The original digest accepts.
	t.Run("evidence_inventory_entry_digest", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.changeControlEntryDigest(t, "different")
		f.admitBadEvidence(t, "admission refusal differed for evidence_inventory_entry_digest")
	})
}

func (f drillProcessFixture) admitBadEvidence(t *testing.T, failure string) {
	t.Helper()
	f.admit(t, f.h, f.r.lock, drillStartupError{reason: "start_evidence"}, failure)
}

func processControlEntry(t *testing.T, state *drillCopyState) int {
	t.Helper()
	index := slices.IndexFunc(state.inventory.Entries, func(entry checkpointInventoryEntry) bool {
		return entry.Path == "pg/global/pg_control"
	})
	drillAssert(t, index >= 0, "evidence fixture could not find the control entry")
	return index
}

func (f drillProcessFixture) changeControlEntryDigest(t *testing.T, digest string) {
	t.Helper()
	state := f.h.state
	entry := &state.inventory.Entries[processControlEntry(t, state)]
	original := entry.SHA256
	t.Cleanup(func() { entry.SHA256 = original })
	direct, changed := 0, 0
	f.watchContext(t, func(stack string) {
		if strings.HasPrefix(stack, processDirectContext) {
			direct++
			if direct == 11 {
				// The copied state's inventory shares this entry.
				// Alter it after verifyClone and before evidence binding.
				entry.SHA256 = digest
				changed++
			}
		}
	})
	t.Cleanup(func() { drillAssert(t, changed == 1, "control digest fixture missed the post-clone window") })
}

func testDrillProcessCleanupErrors(t *testing.T) {
	// An already closed file produces an error. Closing each fresh handle
	// succeeds in control.
	t.Run("cleanup_file_close_errors", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		p := f.admit(t, f.h, f.r.lock, nil, "file cleanup fixture did not acquire a plan")
		drillAssert(t, p.files[0] != nil && p.files[0].Close() == nil, "file cleanup fixture could not preclose a plan file")
		err := p.close()
		drillAssert(t, err == (drillStartupError{reason: "profile_io"}), "admission refusal differed for cleanup_file_close_errors")
	})

	// An already closed record file makes state close return copy_io.
	// Closing the untouched state succeeds in control.
	t.Run("cleanup_state_close", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		p := f.admit(t, f.h, f.r.lock, nil, "state cleanup fixture did not acquire a plan")
		drillAssert(t, p.state != nil && p.state.recordFile != nil && p.state.recordFile.Close() == nil,
			"state cleanup fixture could not preclose the record file")
		err := p.close()
		drillAssert(t, err == (drillStartupError{reason: "profile_io"}), "admission refusal differed for cleanup_state_close")
	})

	// A release error becomes the result after clean file closes. A nil
	// release error succeeds in control.
	t.Run("cleanup_guard_release_error", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		p := f.admit(t, f.h, f.r.lock, nil, "guard cleanup fixture did not acquire a plan")
		release := p.releaseGuard
		t.Cleanup(func() {
			if p.owner == p {
				p.releaseGuard = release
			}
		})
		want := errors.New("fixture guard release error")
		releases := 0
		p.releaseGuard = func() error {
			releases++
			drillAssert(t, release() == nil, "guard cleanup fixture could not release the listener")
			return want
		}
		err := p.close()
		drillAssert(t, err == want, "admission refusal differed for cleanup_guard_release_error")
		drillAssert(t, releases == 1 && f.listener.closes == 1, "guard cleanup did not release custody exactly once")
	})

	// A release error stays the result when the state close then fails too.
	// Each error alone is the result in the two rows above.
	t.Run("cleanup_guard_release_and_state_close", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		p := f.admit(t, f.h, f.r.lock, nil, "guard and state cleanup fixture did not acquire a plan")
		release := p.releaseGuard
		t.Cleanup(func() {
			if p.owner == p {
				p.releaseGuard = release
			}
		})
		want := errors.New("fixture guard release error before a state close error")
		p.releaseGuard = func() error {
			drillAssert(t, release() == nil, "guard and state cleanup fixture could not release the listener")
			return want
		}
		drillAssert(t, p.state != nil && p.state.recordFile != nil && p.state.recordFile.Close() == nil,
			"guard and state cleanup fixture could not preclose the record file")
		err := p.close()
		drillAssert(t, err == want && f.listener.closes == 1, "admission refusal differed for cleanup_guard_release_and_state_close")
	})
}

func testDrillLaunchProfile(t *testing.T) {
	for _, row := range []string{"profile_leaf", "profile_bytes", "profile_foreign", "profile_link", "profile_count", "argv_changed"} {
		t.Run(row, func(t *testing.T) {
			f := newDrillProcessFixture(t)
			name := f.r.c.path("recovery", drillSequenceID, drillLaunchConfig)
			swapped := false
			switch row {
			case "profile_leaf":
				drillAssert(t, os.Rename(f.r.c.path("recovery", drillSequenceID, drillReserveAllowance), name+".other") == nil, "could not rename the profile fixture")
			case "profile_bytes":
				checkpointRewrite(t, name)
			case "profile_foreign":
				dir := f.h.state.drill
				recorded, err := dir.Stat(drillLaunchConfig)
				drillAssert(t, err == nil, "could not record the profile fixture identity")
				f.h.ctx = drillStartupProbe{f.op, func(stack string) {
					if !swapped && strings.HasPrefix(stack, "checkpointContextReader.Read|") && strings.Contains(stack, "drillProfileBytesMatch|") {
						swapped = true
						// Admission has opened the original. Check the replacement before its name check.
						checkpointWrite(t, f.r.c, "recovery/"+drillSequenceID+"/"+drillLaunchConfig, string(f.h.profile.main))
						current, err := dir.Stat(drillLaunchConfig)
						drillAssert(t, err == nil && !os.SameFile(recorded, current), "profile fixture identity did not change")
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
			if row == "profile_foreign" {
				drillAssert(t, swapped, "profile fixture did not reach the replacement")
			}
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
