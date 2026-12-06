//go:build linux || windows

package localcell

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestDrillCopyProof(t *testing.T) {
	for _, row := range []struct {
		name, reason string
		plant        func(*testing.T, *drillCopyState, *checkpointInventoryEntry)
	}{
		{"byte_changed", "copy_mismatch", func(t *testing.T, s *drillCopyState, entry *checkpointInventoryEntry) {
			data := drillCopyFixtureBytes(t, s.clone, entry.Path)
			last := len(data) - 1
			data[last] ^= 1
			f, err := s.clone.OpenFile(entry.Path, os.O_WRONLY, 0)
			drillAssert(t, err == nil, "proof fixture could not open the copy for byte damage")
			n, err := f.WriteAt(data[last:], int64(last))
			drillAssert(t, f.Close() == nil && err == nil && n == 1, "proof fixture did not change one byte")
		}},
		{"truncated", "target_shape", func(t *testing.T, s *drillCopyState, entry *checkpointInventoryEntry) {
			drillCopyProofTruncate(t, s.clone, entry.Path, *entry.Size-1)
		}},
		{"extended", "target_shape", func(t *testing.T, s *drillCopyState, entry *checkpointInventoryEntry) {
			drillCopyProofTruncate(t, s.clone, entry.Path, *entry.Size+1)
		}},
		{"extra_entry", "target_shape", func(t *testing.T, s *drillCopyState, _ *checkpointInventoryEntry) {
			f := drillCopyFixtureCreate(t, s.clone, "pg/base/1/extra")
			drillAssert(t, f.Close() == nil, "proof fixture did not close the extra entry")
		}},
		{"missing_entry", "target_shape", func(t *testing.T, s *drillCopyState, _ *checkpointInventoryEntry) {
			// No file reopen would notice the loss of this empty directory.
			children, exists := s.planned["pg/pg_tblspc"]
			drillAssert(t, exists && len(children) == 0, "proof fixture lacks its empty directory")
			drillAssert(t, s.clone.Remove("pg/pg_tblspc") == nil, "proof fixture did not remove the empty directory")
		}},
		{"directory_in_place", "target_shape", func(t *testing.T, s *drillCopyState, entry *checkpointInventoryEntry) {
			drillAssert(t, s.clone.Remove(entry.Path) == nil, "proof fixture did not remove the file")
			drillAssert(t, s.clone.Mkdir(entry.Path, 0o700) == nil, "proof fixture did not substitute another entry type")
		}},
		{"clone_sparse", "allocation_unproved", func(t *testing.T, s *drillCopyState, entry *checkpointInventoryEntry) {
			drillCopyProofSparse(t, s.clone, entry.Path, *entry.Size)
		}},
		{"clone_link", "target_alias", func(t *testing.T, s *drillCopyState, entry *checkpointInventoryEntry) {
			alias := drillReserveClone + "/" + entry.Path
			drillAssert(t, s.drill.Link(alias, "extra-link") == nil, "proof fixture did not link the clone file")
		}},
		{"allowance_sparse", "allocation_unproved", func(t *testing.T, s *drillCopyState, _ *checkpointInventoryEntry) {
			drillCopyProofSparse(t, s.drill, drillReserveAllowance, int64(s.allowance))
		}},
		{"allowance_link", "target_alias", func(t *testing.T, s *drillCopyState, _ *checkpointInventoryEntry) {
			drillAssert(t, s.drill.Link(drillReserveAllowance, "extra-link") == nil, "proof fixture did not link the allowance")
		}},
		{"missing_custody", "missing_custody", func(t *testing.T, s *drillCopyState, _ *checkpointInventoryEntry) {
			index := slices.IndexFunc(s.inventory.Entries, func(e checkpointInventoryEntry) bool {
				return e.Type == "file" && strings.HasPrefix(e.Path, "run/")
			})
			drillAssert(t, index >= 0, "proof fixture lacks a custody file")
			drillAssert(t, s.clone.Remove(s.inventory.Entries[index].Path) == nil, "proof fixture did not remove the custody file")
		}},
		{"missing_run", "missing_custody", func(t *testing.T, s *drillCopyState, _ *checkpointInventoryEntry) {
			drillAssert(t, s.drill.Rename(drillReserveClone+"/run", "aside") == nil, "proof fixture did not move the custody directory")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, s := drillCopyTestReservation(t, func(r *drillReserveRun) {
				if row.name == "clone_sparse" {
					// The hole must keep the inventoried length and digest.
					r.write(drillCopyFixturePayload, make([]byte, 16<<10))
					r.contentSeal(drillCopyFixturePayload)
				}
			})
			kept := drillCopyTestTree(t, s.source)
			entry := r.entry(drillCopyFixturePayload)
			drillAssert(t, entry.Type == "file" && *entry.Size > 1, "proof fixture lacks a payload file")
			copied := s.record
			copied.State = "copied"
			r.on["copy_copied"] = func() {
				drillAssert(t, s.record == copied, "proof damage was planted before the held copied record")
				row.plant(t, s, entry)
			}

			result, err := r.c.runDrillCopy(r.ctx, s)
			drillAssert(t, r.stages["copy_copied"] == 1, "proof damage stage did not run")
			drillAssert(t, result == "", "proof returned a result for a damaged clone")
			drillCopyRefusal(t, err, row.reason)
			drillAssert(t, r.stages["copy_proved"] == 0, "proof accepted a damaged clone")
			drillCopyAssertRecord(t, s, copied)
			drillAssert(t, maps.Equal(kept, drillCopyTestTree(t, s.source)), "proof refusal changed the kept checkpoint")
		})
	}
}

func drillCopyAssertRecord(t *testing.T, s *drillCopyState, want drillRecord) {
	t.Helper()
	drillAssert(t, s.record == want, "copy held record differs from the expected whole record")
	disk, err := drillParseRecord(drillCopyFixtureBytes(t, s.drill, drillRootRecordName))
	drillAssert(t, err == nil && disk == want, "copy disk record differs from the expected whole record")
}

func drillCopyProofTruncate(t *testing.T, root *os.Root, name string, size int64) {
	t.Helper()
	f, err := root.OpenFile(name, os.O_WRONLY, 0)
	drillAssert(t, err == nil, "proof fixture could not open the copy to change its size")
	err = f.Truncate(size)
	drillAssert(t, f.Close() == nil && err == nil, "proof fixture did not change the copy size")
}

func drillCopyProofSparse(t *testing.T, root *os.Root, name string, size int64) {
	t.Helper()
	drillAssert(t, root.Remove(name) == nil, "proof fixture did not remove the allocated file")
	f := drillCopyFixtureCreate(t, root, name)
	err := drillReserveSparse(t)(f, 0, uint64(size))
	drillAssert(t, f.Close() == nil && err == nil, "proof fixture did not plant a sparse file")
}
