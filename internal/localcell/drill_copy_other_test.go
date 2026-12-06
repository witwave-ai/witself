//go:build !linux && !windows

package localcell

import (
	"context"
	"errors"
	"os"
	"reflect"
	"testing"
)

func TestDrillCopyOtherPlatform(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	drillAssert(t, err == nil, "unsupported fixture root open failed")
	defer func() { _ = root.Close() }()
	drillAssert(t, !drillCopySupported, "unsupported platform advertised copy support")
	f, err := drillCopyOpen(context.Background(), root, "slot", true)
	if f != nil {
		_ = f.Close()
	}
	drillAssert(t, f == nil, "unsupported adapter returned a writer")
	drillAssert(t, err != nil, "unsupported adapter returned no error")
	var refusal drillStorageError
	drillAssert(t, errors.As(err, &refusal), "unsupported adapter returned an unclassified error")
	switch refusal.reason {
	case "unsupported_fs":
	case "allocation_collision", "allocation_unproved", "allowance_invalid", "boundary_refused",
		"cancelled", "checkpoint_absent", "checkpoint_unverified", "drill_outstanding",
		"identity_invalid", "journal_pending", "path_too_long", "storage_exhausted", "storage_insufficient":
		drillAssert(t, false, "unsupported adapter returned "+refusal.reason)
	default:
		drillAssert(t, false, "unsupported adapter returned an unknown reason")
	}
	drillAssert(t, !drillCopySingleLink(nil), "unsupported adapter reported a single link")
	names, err := drillRootNames(root)
	drillAssert(t, err == nil, "unsupported fixture listing failed")
	drillAssert(t, len(names) == 0, "unsupported adapter wrote a fixture name")
	t.Log("copy refused before writes")
}

// The copy's admission outside Linux and Windows: it refuses unsupported_fs with the fixed text and no cause,
// returns no held state and leaves the cell's tree as it was (macOS and every other system).
func TestDrillCopyAdmissionOther(t *testing.T) {
	v := newCheckpointVerifyCase(t, false)
	before := checkpointTreeState(t, v.c)
	state, err := v.c.admitDrillCopy(t.Context(), "drill_aaaaaaaaaaaaaaaa", v.id, "op_copy", 1)
	if state != nil {
		_ = state.close()
	}
	drillAssert(t, state == nil, "the admission returned held state outside its platforms")
	var refusal drillCopyError
	drillAssert(t, errors.As(err, &refusal), "the admission returned no copy refusal outside its platforms")
	drillAssert(t, refusal.reason == "unsupported_fs", "the admission refused at another step outside its platforms")
	drillAssert(t, err.Error() == "drill copy refused" && errors.Unwrap(err) == nil, "the admission's refusal has another text or a cause outside its platforms")
	drillAssert(t, reflect.DeepEqual(before, checkpointTreeState(t, v.c)), "the admission changed the cell's tree outside its platforms")
}

func TestDrillCopyRunOther(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	drillAssert(t, err == nil, "unsupported run fixture root open failed")
	t.Cleanup(func() { _ = root.Close() })
	drillAssert(t, root.WriteFile("kept", []byte("fixture"), 0o600) == nil, "unsupported run fixture setup failed")
	before := drillCopyTestTree(t, root)
	var c Cell
	result, err := c.runDrillCopy(t.Context(), &drillCopyState{recovery: root})
	drillAssert(t, result == "", "unsupported run returned a result")
	drillCopyRefusal(t, err, "unsupported_fs")
	drillAssert(t, reflect.DeepEqual(before, drillCopyTestTree(t, root)), "unsupported run changed its fixture")
}

func TestDrillCopyOther(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	drillAssert(t, err == nil, "unsupported sequence fixture root open failed")
	t.Cleanup(func() { _ = root.Close() })
	drillAssert(t, root.WriteFile("kept", []byte("fixture"), 0o600) == nil, "unsupported sequence fixture setup failed")
	before := drillCopyTestTree(t, root)
	c := &Cell{cfg: Config{Root: dir}}
	id, result, err := c.reserveAndCopyDrillLocked(t.Context(), nil, "", "", 0)
	drillAssert(t, id == "", "unsupported sequence returned a drill")
	drillAssert(t, result == "", "unsupported sequence returned a result")
	drillAssert(t, errors.Unwrap(err) == nil, "unsupported sequence refusal retained a cause")
	drillCopyRefusal(t, err, "unsupported_fs")
	drillAssert(t, reflect.DeepEqual(before, drillCopyTestTree(t, root)), "unsupported sequence changed its fixture")
	t.Log("copy refused before writes")
}
