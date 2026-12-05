//go:build linux || windows

package localcell

import (
	"bytes"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

type drillCopyLeafFixture struct {
	t        *testing.T
	run      *drillReserveRun
	state    *drillCopyState
	entry    *checkpointInventoryEntry
	payload  []byte
	syncErr  error
	closeErr error
}

func (f *drillCopyLeafFixture) moveSlot(data []byte) {
	f.t.Helper()
	s := f.state
	drillAssert(f.t, s.drill.Rename(drillReserveClone+"/"+f.entry.Path, "aside") == nil, "leaf fixture did not move the slot")
	slot := drillCopyFixtureCreate(f.t, s.clone, f.entry.Path)
	defer func() { drillAssert(f.t, slot.Close() == nil, "leaf fixture replacement did not close") }()
	drillAssert(f.t, drillPlatformAllocate(slot, 0, uint64(*f.entry.Size)) == nil, "leaf fixture did not allocate the replacement")
	if data != nil {
		drillCopyFixtureWrite(f.t, slot, data)
		drillAssert(f.t, slot.Sync() == nil, "leaf fixture replacement did not sync")
	}
}

func TestDrillCopyLeaf(t *testing.T) {
	type effects struct{ writes, syncs, closes int }
	for _, row := range []struct {
		name, reason string
		effects      effects
		payload      bool
		prepare      func(*drillCopyLeafFixture)
	}{
		{"writer_moved", "target_moved", effects{}, false, func(f *drillCopyLeafFixture) {
			f.run.on["copy_before_writer"] = func() { f.moveSlot(nil) }
		}},
		{"writer_unallocated", "allocation_unproved", effects{}, false, func(f *drillCopyLeafFixture) {
			drillAssert(f.t, f.state.clone.Remove(f.entry.Path) == nil, "leaf fixture did not remove the allocated slot")
			slot := drillCopyFixtureCreate(f.t, f.state.clone, f.entry.Path)
			defer func() { drillAssert(f.t, slot.Close() == nil, "leaf fixture sparse slot did not close") }()
			size := uint64(*f.entry.Size)
			drillAssert(f.t, drillReserveSparse(f.t)(slot, 0, size) == nil, "leaf fixture did not plant a sparse slot")
		}},
		{"writer_late_link", "target_alias", effects{}, false, func(f *drillCopyLeafFixture) {
			f.run.on["copy_before_writer"] = func() {
				slot := filepath.Join(f.state.clone.Name(), filepath.FromSlash(f.entry.Path))
				alias := filepath.Join(f.state.drill.Name(), "linked")
				drillAssert(f.t, os.Link(slot, alias) == nil, "leaf fixture did not add a second link")
			}
		}},
		{"writer_source_alias", "target_alias", effects{}, false, nil},
		{"before_write_moved", "target_moved", effects{}, false, func(f *drillCopyLeafFixture) {
			f.run.on["copy_before_write_pair"] = func() { f.moveSlot(nil) }
		}},
		{"after_write_moved", "target_moved", effects{1, 1, 0}, true, func(f *drillCopyLeafFixture) {
			f.run.on["copy_file_synced"] = func() { f.moveSlot(f.payload) }
		}},
		{"flush_full", "storage_exhausted", effects{1, 1, 0}, true, func(f *drillCopyLeafFixture) {
			f.syncErr = drillReserveFull
		}},
		{"flush_failed", "copy_io", effects{1, 1, 0}, true, func(f *drillCopyLeafFixture) {
			f.syncErr = syscall.EIO
		}},
		{"writer_close", "copy_io", effects{1, 1, 1}, true, func(f *drillCopyLeafFixture) {
			f.closeErr = syscall.EIO
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, s := drillCopyTestReservation(t)
			entry := r.file()
			drillAssert(t, *entry.Size <= 128<<10, "leaf fixture exceeds one transfer pair")
			f := &drillCopyLeafFixture{t: t, run: r, state: s, entry: entry, payload: drillCopyFixtureBytes(t, s.source, entry.Path)}
			held := s.record
			disk := drillCopyFixtureBytes(t, s.drill, drillRootRecordName)
			kept := drillCopyTestTree(t, s.source)
			original := drillCopyFixtureBytes(t, s.clone, entry.Path)
			drillAssert(t, !bytes.Equal(original, f.payload), "leaf fixture cannot distinguish written from reserved bytes")
			if row.prepare != nil {
				row.prepare(f)
			}
			allocation := drillCopyAdmissionSnapshot(t, s.clone)
			var seen effects
			drillCopySeam(t, &drillCopyWriteAt, func(w *os.File, data []byte, off int64) (int, error) {
				seen.writes++
				return w.WriteAt(data, off)
			})
			drillCopySeam(t, &drillCopyWriterSync, func(w *os.File) error {
				seen.syncs++
				drillAssert(t, w.Sync() == nil, "leaf fixture writer sync failed")
				return f.syncErr
			})
			drillCopySeam(t, &drillCopyWriterClose, func(w *os.File) error {
				seen.closes++
				drillAssert(t, w.Close() == nil, "leaf fixture writer close failed")
				return f.closeErr
			})
			var err error
			var result checkpointVerifyResult
			if row.name == "writer_source_alias" {
				// Exercise the leaf guard with one inode and two scoped opens.
				// A hard link would let the one-link check mask the alias check.
				leaf := *s
				leaf.source = s.clone
				err = leaf.copyFile(r.ctx, *entry, make([]byte, 128<<10))
			} else {
				result, err = r.c.runDrillCopy(r.ctx, s)
			}
			drillAssert(t, seen == row.effects, "leaf crossed its expected effect boundary")
			drillAssert(t, result == "", "refused leaf returned a result")
			drillCopyRefusal(t, err, row.reason)
			drillAssert(t, s.record == held && s.record.State == "reserved", "refused leaf advanced the held record")
			drillAssert(t, bytes.Equal(drillCopyFixtureBytes(t, s.drill, drillRootRecordName), disk), "refused leaf changed the reserved disk record")
			_, err = s.drill.Lstat(drillReservePending)
			drillAssert(t, errors.Is(err, fs.ErrNotExist), "refused leaf staged a record")
			wantSlot := original
			if row.payload {
				wantSlot = f.payload
			}
			drillAssert(t, bytes.Equal(drillCopyFixtureBytes(t, s.clone, entry.Path), wantSlot), "leaf slot holds unexpected bytes")
			switch row.name {
			case "writer_moved", "before_write_moved", "after_write_moved":
				drillAssert(t, bytes.Equal(drillCopyFixtureBytes(t, s.drill, "aside"), wantSlot), "displaced leaf holds unexpected bytes")
			case "writer_late_link":
				drillAssert(t, bytes.Equal(drillCopyFixtureBytes(t, s.drill, "linked"), original), "linked leaf holds unexpected bytes")
				drillAssert(t, s.drill.Remove("linked") == nil, "leaf fixture alias did not unlink")
			}
			drillAssert(t, maps.Equal(drillCopyAdmissionSnapshot(t, s.clone), allocation), "refused leaf changed the expected clone allocation")
			drillAssert(t, maps.Equal(drillCopyTestTree(t, s.source), kept), "refused leaf changed the kept checkpoint")
		})
	}
}
