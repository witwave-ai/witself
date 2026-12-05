package localcell

import (
	"context"
	"crypto/sha256"
	"errors"
	"io/fs"
	"maps"
	"os"
	"testing"
)

func drillCopySeam[T any](t *testing.T, slot *T, seam T) {
	before := *slot
	t.Cleanup(func() { *slot = before })
	*slot = seam
}

func drillCopyRefusal(t *testing.T, err error, want string) {
	t.Helper()
	var refusal drillCopyError
	drillAssert(t, errors.As(err, &refusal), "copy did not return a closed refusal")
	drillAssert(t, err.Error() == "drill copy refused", "copy refusal text changed")
	if refusal.reason != want {
		switch refusal.reason {
		case "unsupported_fs", "lock_required", "cancelled", "boundary_refused", "drill_outstanding", "record_unreadable", "record_state", "record_binding",
			"source_unverified", "source_changed", "missing_custody", "target_exists", "target_shape", "target_alias", "target_moved",
			"allocation_unproved", "storage_exhausted", "copy_io", "copy_mismatch", "record_publish":
			t.Fatal("unexpected copy refusal: " + refusal.reason)
		default:
			t.Fatal("copy returned an unknown refusal reason")
		}
	}
	cause := errors.Unwrap(err)
	if want == "cancelled" {
		cut, ok := cause.(*leaseWaitCut)
		drillAssert(t, ok, "copy did not retain a typed operation cut")
		drillAssert(t, errors.Unwrap(cut) == context.Canceled, "copy cut retained a non-cancellation cause")
	} else {
		drillAssert(t, cause == nil, "copy refusal retained an underlying error")
	}
}

func drillCopyTestTree(t *testing.T, root *os.Root) map[string]retainedEntry {
	t.Helper()
	tree := map[string]retainedEntry{}
	err := fs.WalkDir(root.FS(), ".", func(name string, item fs.DirEntry, err error) error {
		drillAssert(t, err == nil, "copy snapshot enumeration failed")
		info, err := item.Info()
		drillAssert(t, err == nil, "copy snapshot metadata failed")
		entry := retainedEntry{mode: info.Mode(), size: info.Size()}
		if info.Mode().IsRegular() {
			data, err := root.ReadFile(name)
			drillAssert(t, err == nil, "copy snapshot read failed")
			entry.data = string(data)
		}
		tree[name] = entry
		return nil
	})
	drillAssert(t, err == nil, "copy snapshot walk failed")
	return tree
}

func TestDrillCopyTransfer(t *testing.T) {
	for _, row := range []struct {
		name, source, contents, refusal string
		writes, short                   int
		readShort, writeError           bool
	}{
		{"exact", "abcde", "abcde", "", 2, 0, false, false},
		{"source_short", "abcde", "00000", "source_changed", 0, 0, true, false},
		{"source_grew", "abcdef", "abcde", "source_changed", 2, 0, false, false},
		{"short_io", "abcde", "ab000", "copy_io", 1, 1, false, false},
		{"write_error", "abcde", "abc00", "copy_io", 1, 0, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, err := os.OpenRoot(t.TempDir())
			drillAssert(t, err == nil, "transfer fixture root open failed")
			t.Cleanup(func() { _ = root.Close() })
			drillAssert(t, root.WriteFile("kept", []byte(row.source), 0o600) == nil, "transfer source setup failed")
			drillAssert(t, root.WriteFile("slot", []byte("00000"), 0o600) == nil, "transfer slot setup failed")
			source, err := root.Open("kept")
			drillAssert(t, err == nil, "transfer source open failed")
			t.Cleanup(func() { _ = source.Close() })
			writer, err := root.OpenFile("slot", os.O_WRONLY, 0)
			drillAssert(t, err == nil, "transfer writer open failed")
			t.Cleanup(func() { _ = writer.Close() })
			before := drillCopyTestTree(t, root)

			writes := 0
			drillCopySeam(t, &drillCopyWriteAt, func(file *os.File, data []byte, off int64) (int, error) {
				writes++
				if row.short != 0 && len(data) > row.short {
					data = data[:len(data)-row.short]
				}
				n, err := file.WriteAt(data, off)
				if row.writeError && err == nil {
					err = errors.New("fixture write failure")
				}
				return n, err
			})
			if row.readShort {
				drillCopySeam(t, &drillCopyReadAt, func(file *os.File, data []byte, off int64) (int, error) {
					return file.ReadAt(data[:len(data)-1], off)
				})
			}
			digest, err := drillCopyTransfer(t.Context(), source, writer, 5, make([]byte, 3))
			drillAssert(t, writes == row.writes, "transfer write count differs from its boundary")
			if row.refusal == "" {
				drillAssert(t, err == nil, "exact transfer was refused")
				drillAssert(t, digest == sha256.Sum256([]byte(row.source)), "transfer digest differs from exact source")
			} else {
				drillCopyRefusal(t, err, row.refusal)
			}
			slot := before["slot"]
			slot.data = row.contents
			before["slot"] = slot
			drillAssert(t, maps.Equal(before, drillCopyTestTree(t, root)), "transfer changed bytes outside its expected effect")
		})
	}
}
