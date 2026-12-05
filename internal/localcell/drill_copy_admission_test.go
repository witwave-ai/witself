//go:build linux || windows

package localcell

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestDrillCopyAdmission(t *testing.T) {
	for name, want := range map[string]string{"source_absent": "boundary_refused", "source_case_alias": "source_unverified", "second_drill": "drill_outstanding", "valid": ""} {
		t.Run(name, func(t *testing.T) {
			r := drillReserveStart(t)
			drillID, err := r.reserve()
			drillAssert(t, err == nil, "fixture reservation failed")
			root, err := os.OpenRoot(r.c.recoveryDir())
			drillAssert(t, err == nil, "fixture recovery root open failed")
			t.Cleanup(func() { _ = root.Close() })
			switch name {
			case "source_absent":
				drillAssert(t, root.Rename(r.id, "parked") == nil, "fixture source move failed")
			case "source_case_alias":
				alias := strings.ToUpper(r.id)
				if runtime.GOOS == "windows" {
					drillAssert(t, root.Rename(r.id, "parked") == nil, "fixture case move preparation failed")
					drillAssert(t, root.Rename("parked", alias) == nil, "fixture alternate spelling move failed")
				} else {
					drillAssert(t, drillPlatformMkdir(nil, root, root, "", alias) == nil, "fixture case variant creation failed")
				}
			case "second_drill":
				drillAssert(t, root.Rename(drillID, "parked") == nil, "fixture first drill move failed")
				other, err := r.reserve()
				drillAssert(t, err == nil, "fixture second reservation failed")
				drillAssert(t, other != drillID, "fixture reservation repeated its identifier")
				drillAssert(t, root.Rename("parked", drillID) == nil, "fixture first drill name restore failed")
			}
			before := drillCopyAdmissionSnapshot(t, root)
			opens := 0
			r.c.checkpointTest = &checkpointOperations{beforeStep: func(_, _ string) { opens++ }}
			state, err := r.c.admitDrillCopy(r.ctx, drillID, r.id, r.operation, r.allowance)
			if state != nil {
				drillAssert(t, state.close() == nil, "admitted state close failed")
			}
			drillAssert(t, maps.Equal(before, drillCopyAdmissionSnapshot(t, root)), "admission changed the recovery tree")
			if want == "" {
				drillAssert(t, err == nil, "valid reserved drill refused")
				drillAssert(t, state != nil, "admission lost its held state")
				drillAssert(t, state.witness.CheckpointID == r.id && state.inventory.CheckpointID == r.id && state.planned["."] != nil && state.budget != nil && state.ops.open != nil && state.op == r.operation && state.allowance == r.allowance, "admission lost its copy binding")
				drillAssert(t, opens == 1, "fixture could not observe one source open")
				return
			}
			drillAssert(t, state == nil, "refusal returned held state")
			var refusal drillCopyError
			drillAssert(t, errors.As(err, &refusal), "admission returned a non-copy refusal")
			drillAssert(t, err.Error() == "drill copy refused", "admission refusal text changed")
			drillAssert(t, errors.Unwrap(err) == nil, "admission refusal retained a cause")
			drillAssert(t, opens == 0, "recovery name guard reached the source open")
			if refusal.reason != want {
				switch refusal.reason {
				case "unsupported_fs", "lock_required", "cancelled", "boundary_refused", "drill_outstanding", "record_unreadable", "record_state", "record_binding",
					"source_unverified", "source_changed", "missing_custody", "target_exists", "target_shape", "target_alias", "target_moved",
					"allocation_unproved", "storage_exhausted", "copy_io", "copy_mismatch", "record_publish":
					t.Fatal("unexpected copy refusal: " + refusal.reason)
				default:
					t.Fatal("admission returned an unknown refusal reason")
				}
			}
		})
	}
}

func drillCopyAdmissionSnapshot(t *testing.T, root *os.Root) map[string][3]int64 {
	t.Helper()
	tree := map[string][3]int64{}
	err := fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		drillAssert(t, err == nil, "fixture snapshot enumeration failed")
		info, err := entry.Info()
		drillAssert(t, err == nil, "fixture snapshot metadata failed")
		var blocks int64
		if info.Mode().IsRegular() {
			f, err := drillPlatformOpen(root, name, false)
			drillAssert(t, err == nil, "fixture snapshot file open failed")
			single := drillCopySingleLink(f)
			drillAssert(t, f.Close() == nil, "fixture snapshot file close failed")
			drillAssert(t, single, "fixture snapshot expected one link")
			if runtime.GOOS == "linux" {
				blocks = reflect.ValueOf(info.Sys()).Elem().FieldByName("Blocks").Int()
			}
		}
		tree[name] = [3]int64{int64(info.Mode()), info.Size(), blocks}
		return nil
	})
	drillAssert(t, err == nil, "fixture snapshot failed")
	return tree
}
