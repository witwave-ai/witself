package localcell

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testDrillLaunchLinuxAdmission(t *testing.T) {
	rebound := drillStartupError{reason: "profile_rebound"}

	// The drill directory renamed after the handoff is refused by the first
	// binding check, before any profile file is opened.
	t.Run("target_moved", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		f.moveDrill(t)
		opens := 0
		f.watchContext(t, func(stack string) {
			if strings.HasPrefix(stack, "drillCopyOpen|") {
				opens++
			}
		})
		f.admit(t, f.h, f.r.lock, rebound, "admission refusal differed for target_moved")
		drillAssert(t, opens == 0, "admission refusal differed for target_moved")
	})

	// A root with a trailing separator passes every check that cleans it and
	// is refused by the path proof, after the tenth direct question.
	t.Run("root_trailing_separator_in_admission", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		root := f.r.c.cfg.Root
		f.r.c.cfg.Root = root + "/"
		t.Cleanup(func() { f.r.c.cfg.Root = root })
		direct := 0
		f.watchContext(t, func(stack string) {
			if strings.HasPrefix(stack, processDirectContext) {
				direct++
			}
		})
		f.admit(t, f.h, f.r.lock, rebound, "admission refusal differed for root_trailing_separator_in_admission")
		drillAssert(t, direct == 10, "admission refusal differed for root_trailing_separator_in_admission")
	})

	// Each call below asks the operation itself and refuses a cut at its first
	// question. Only the listed questions follow the cut.
	const startupRefusal = "drillCopyContextResult|drillStartupRefusal|(*Cell).admitDrillProcess|"
	for _, row := range []struct {
		name, predecessor, failure string
		after                      []string
	}{
		{"operation_cut_at_bindings", "(*Cell).checkDrillCopyBindings|(*Cell).admitDrillProcess|", "admission refusal differed for operation_cut_at_bindings",
			[]string{"drillCopyFailure|(*Cell).checkDrillCopyBindings|(*Cell).admitDrillProcess|", startupRefusal}},
		{"operation_cut_at_intent", "(*Cell).drillSourceIntent|(*Cell).admitDrillProcess|", "admission refusal differed for operation_cut_at_intent", nil},
		{"operation_cut_at_cold", "(*Cell).drillSourceCold|(*Cell).admitDrillProcess|", "admission refusal differed for operation_cut_at_cold", nil},
		{"operation_cut_at_open", "drillCopyOpen|(*Cell).admitDrillProcess.", "admission refusal differed for operation_cut_at_open",
			[]string{"retryCheckpointStep.func2|retryPublish|retryCheckpointStep|(*Cell).admitDrillProcess|", startupRefusal}},
		{"operation_cut_at_same_name", "drillCopySameName|(*Cell).admitDrillProcess|", "admission refusal differed for operation_cut_at_same_name",
			[]string{startupRefusal}},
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
			matched := len(after) == len(row.after)
			for i := 0; matched && i < len(after); i++ {
				matched = strings.HasPrefix(after[i], row.after[i])
			}
			drillAssert(t, matched, row.failure)
		})
	}

	// An operation cut during the wait after a transient profile open failure
	// ends the retry: no further open and no further transient question.
	t.Run("operation_cut_in_profile_retry", func(t *testing.T) {
		f := newDrillProcessFixture(t)
		name := f.r.c.path("recovery", drillSequenceID, drillLaunchConfig)
		stage, transients, opens := 0, 0, 0
		t.Cleanup(func() {
			if stage == 1 {
				_ = os.Rename(name+".held", name)
			}
		})
		ops := &f.h.state.ops
		ops.now = func() time.Time {
			if stage == 0 {
				drillAssert(t, os.Rename(name, name+".held") == nil, "profile retry fixture could not hold the name")
				stage = 1
			}
			return time.Time{}
		}
		ops.transient = func(err error) bool {
			transients++
			return errors.Is(err, os.ErrNotExist)
		}
		ops.sleep = func(context.Context, time.Duration) {
			f.cut()
			drillAssert(t, os.Rename(name+".held", name) == nil, "profile retry fixture could not release the name")
			stage = 2
		}
		f.watchContext(t, func(stack string) {
			if f.op.Err() != nil && strings.HasPrefix(stack, "drillCopyOpen|") {
				opens++
			}
		})
		f.admit(t, f.h, f.r.lock, drillCopyCancelled(context.Canceled), "operation cut in the profile retry did not end it")
		drillAssert(t, stage == 2 && transients == 1 && opens == 0, "operation cut in the profile retry did not end it")
	})

	// Each refusal asks the operation once more. A cut taken at that question
	// is the result; without the cut each row returns its plain refusal.
	for _, row := range []struct{ name, failure string }{
		{"refusal_cut_profile_count", "admission refusal differed for refusal_cut_profile_count"},
		{"refusal_cut_target_moved", "admission refusal differed for refusal_cut_target_moved"},
		{"refusal_cut_profile_oversize", "admission refusal differed for refusal_cut_profile_oversize"},
		{"refusal_cut_profile_open_error", "admission refusal differed for refusal_cut_profile_open_error"},
		{"refusal_cut_profile_bytes", "admission refusal differed for refusal_cut_profile_bytes"},
		{"refusal_cut_argv_changed", "admission refusal differed for refusal_cut_argv_changed"},
		{"refusal_cut_marker_render_fail", "admission refusal differed for refusal_cut_marker_render_fail"},
		{"refusal_cut_wrong_image", "admission refusal differed for refusal_cut_wrong_image"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDrillProcessFixture(t)
			f.plantRefusal(t, strings.TrimPrefix(row.name, "refusal_cut_"))
			cuts := 0
			f.watchContext(t, func(stack string) {
				if f.op.Err() == nil && strings.HasPrefix(stack, startupRefusal) {
					cuts++
					f.cut()
				}
			})
			f.admit(t, f.h, f.r.lock, drillCopyCancelled(context.Canceled), row.failure)
			drillAssert(t, cuts == 1, row.failure)
		})
	}

	// A refusal after the profile files, and then the PGDATA, were opened
	// leaves no descriptor below the subtest's directory.
	for _, row := range []struct{ name, failure string }{
		{"handles_released_after_profile_bytes", "refused admission left a descriptor open after profile_bytes"},
		{"handles_released_after_argv_changed", "refused admission left a descriptor open after argv_changed"},
		{"handles_released_after_wrong_image", "refused admission left a descriptor open after wrong_image"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDrillProcessFixture(t)
			scope := processDescriptorScope(t, f)
			plant := strings.TrimPrefix(row.name, "handles_released_after_")
			f.plantRefusal(t, plant)
			want := rebound
			if plant == "wrong_image" {
				want = drillStartupError{reason: "start_evidence"}
			}
			leaked := processLeakedBelow(t, scope, func() *os.File {
				f.admit(t, f.h, f.r.lock, want, row.failure)
				return nil
			})
			if len(leaked) != 0 {
				t.Logf("descriptors left open below the subtest directory %q", leaked)
			}
			drillAssert(t, len(leaked) == 0, row.failure)
		})
	}
}

// moveDrill renames the drill directory, which the handoff holds open, and
// restores the name before the fixture's own cleanup.
func (f drillProcessFixture) moveDrill(t *testing.T) {
	t.Helper()
	name := f.r.c.path("recovery", drillSequenceID)
	drillAssert(t, os.Rename(name, name+"-moved") == nil, "moved drill fixture could not rename the drill directory")
	t.Cleanup(func() { _ = os.Rename(name+"-moved", name) })
}

// plantRefusal plants the input of one refusal of admitDrillProcess.
func (f drillProcessFixture) plantRefusal(t *testing.T, plant string) {
	t.Helper()
	name := f.r.c.path("recovery", drillSequenceID, drillLaunchConfig)
	switch plant {
	case "profile_count":
		checkpointWrite(t, f.r.c, filepath.Join("recovery", drillSequenceID, "zz-extra"), "")
	case "target_moved":
		f.moveDrill(t)
	case "profile_oversize":
		f.h.profile.main = bytes.Repeat([]byte{'x'}, drillConfigMax+1)
	case "profile_open_error":
		stage := 0
		t.Cleanup(func() {
			if stage == 1 {
				_ = os.Rename(name+".held", name)
			}
		})
		f.h.state.ops.now = func() time.Time {
			if stage == 0 {
				drillAssert(t, os.Rename(name, name+".held") == nil, "profile open fixture could not hold the name")
				stage = 1
			}
			return time.Time{}
		}
		f.h.state.ops.transient = func(err error) bool {
			drillAssert(t, stage == 1 && errors.Is(err, os.ErrNotExist) && os.Rename(name+".held", name) == nil,
				"profile open fixture did not observe and restore the missing name")
			stage = 2
			return false
		}
	case "profile_bytes":
		checkpointRewrite(t, name)
	case "argv_changed":
		f.h.args[1] += ".foreign"
	case "marker_render_fail":
		f.h.profile.main = []byte("cluster_name is absent\n")
		drillAssert(t, os.WriteFile(name, f.h.profile.main, 0o600) == nil, "marker fixture could not replace the profile")
	case "wrong_image":
		f.evidence.measured.image[0]++
	default:
		t.Fatal("refusal fixture has no such plant")
	}
}
