//go:build linux || windows

package localcell

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"runtime"
	"strings"
	"testing"
)

// Match the successful final binding check in publication. The parent
// distinguishes it from earlier calls of the same binding helper.
func drillCopyPublicationBindingCheck() bool {
	var pcs [4]uintptr
	n := runtime.Callers(3, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	for _, suffix := range []string{".(*drillCopyCutContext).Err", ".drillCopyContextResult", ".(*Cell).checkDrillCopyBindings", ".(*Cell).publishDrillCopyRecord"} {
		frame, _ := frames.Next()
		if !strings.HasSuffix(frame.Function, suffix) {
			return false
		}
	}
	return true
}

func TestDrillCopyCut(t *testing.T) {
	for _, row := range []struct {
		name    string
		chunked bool
	}{
		{"transfer_loop_head", true},
		{"transfer_before_write", false},
		{"before_slot_sync", false},
		{"before_record_create", false},
		{"before_record_write", false},
		{"before_record_sync", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, s := drillCopyTestReservation(t, func(r *drillReserveRun) {
				if row.chunked {
					r.write(drillCopyFixturePayload, bytes.Repeat([]byte{1}, 256<<10))
					r.contentSeal(drillCopyFixturePayload)
				}
			})
			reserved := s.record
			kept := drillCopyTestTree(t, s.source)
			leaf := r.file().Path
			var priorCloses int
			if row.chunked {
				leaf = drillCopyFixturePayload
				for _, entry := range s.inventory.Entries {
					if entry.Path == leaf {
						break
					}
					if entry.Type == "file" {
						priorCloses++
					}
				}
			}
			type effects struct {
				reads, writes, slotSyncs, recordWrites, recordSyncs int
				opens, closes, renames, directorySyncs, leafWrites  int
				pending                                             bool
			}
			var seen, atCut effects
			var slotAtCut []byte
			pending := func() fs.FileInfo {
				info, err := s.drill.Lstat(drillReservePending)
				drillAssert(t, err == nil || errors.Is(err, fs.ErrNotExist), "cut fixture could not inspect the pending record")
				return info
			}
			inner, cancel := context.WithCancel(r.ctx)
			t.Cleanup(cancel)
			cut := func() {
				seen.pending = pending() != nil
				atCut = seen
				cancel()
				slotAtCut = drillCopyFixtureBytes(t, s.clone, leaf)
			}
			ctx := &drillCopyCutContext{Context: inner, cancel: cut}
			if row.name == "before_record_create" || row.name == "before_record_write" {
				ctx.afterErr = func() {
					if !drillCopyPublicationBindingCheck() {
						return
					}
					ctx.afterErr = nil
					if row.name == "before_record_create" {
						cut()
					} else {
						// Exclusive create has no seam. End at the
						// first context check with its new name visible.
						ctx.beforeErr = func() {
							if pending() != nil {
								ctx.beforeErr = nil
								cut()
							}
						}
					}
				}
			}
			drillCopySeam(t, &drillCopyReadAt, func(f *os.File, data []byte, off int64) (int, error) {
				seen.reads++
				n, err := f.ReadAt(data, off)
				if row.name == "transfer_before_write" && err == nil && seen.reads == 1 {
					cut()
				}
				return n, err
			})
			drillCopySeam(t, &drillCopyWriteAt, func(f *os.File, data []byte, off int64) (int, error) {
				seen.writes++
				if r.stages["copy_file_closed"] == priorCloses {
					seen.leafWrites++
				}
				n, err := f.WriteAt(data, off)
				if err == nil && off == 0 && r.stages["copy_file_closed"] == priorCloses {
					switch row.name {
					case "transfer_loop_head":
						cut()
					case "before_slot_sync":
						// Sample the check after the transfer loop before
						// cancelling. The cut falls between transfer and sync.
						ctx.remaining = 1
					}
				}
				return n, err
			})
			syncSlot, syncRecord := drillCopyWriterSync, drillCopyRecordSync
			drillCopySeam(t, &drillCopyWriterSync, func(f *os.File) error {
				seen.slotSyncs++
				return syncSlot(f)
			})
			drillCopySeam(t, &drillCopyRecordWrite, func(f *os.File, data []byte) (int, error) {
				seen.recordWrites++
				n, err := f.Write(data)
				if row.name == "before_record_sync" && err == nil && n == len(data) {
					cut()
				}
				return n, err
			})
			drillCopySeam(t, &drillCopyRecordSync, func(f *os.File) error {
				seen.recordSyncs++
				return syncRecord(f)
			})
			closeSlot, syncDir := drillCopyWriterClose, drillRootSync
			drillCopySeam(t, &drillCopyWriterOpened, func(*os.File) error { seen.opens++; return nil })
			drillCopySeam(t, &drillCopyWriterClose, func(f *os.File) error {
				seen.closes++
				return closeSlot(f)
			})
			drillCopySeam(t, &drillCopyRenameFault, func(*os.Root) error { seen.renames++; return nil })
			drillCopySeam(t, &drillRootSync, func(root *os.Root) error {
				seen.directorySyncs++
				return syncDir(root)
			})

			result, err := r.c.runDrillCopy(ctx, s)
			drillAssert(t, inner.Err() == context.Canceled, "cut fixture did not end the operation")
			if row.name == "before_slot_sync" {
				drillAssert(t, atCut.leafWrites == 1, "copy did not write the leaf exactly once before the slot sync cut")
			}
			finalPending := pending()
			seen.pending = finalPending != nil
			var wantRecordWrites int
			if row.name == "before_record_sync" {
				wantRecordWrites = 1
			}
			drillAssert(t, seen == atCut && seen.recordWrites == wantRecordWrites, "copy crossed the cut effect boundary")
			drillAssert(t, result == "", "cut copy returned a result")
			drillCopyRefusal(t, err, "cancelled")
			drillCopyAssertRecord(t, s, reserved)
			drillAssert(t, bytes.Equal(slotAtCut, drillCopyFixtureBytes(t, s.clone, leaf)), "cut copy changed payload after cancellation")
			drillAssert(t, r.stages["copy_record_staged"] == 0, "cut copy staged the record after cancellation")
			switch row.name {
			case "before_record_write":
				drillAssert(t, finalPending != nil && finalPending.Size() == 0, "cut copy did not leave an empty pending record")
			case "before_record_sync":
				reserved.State = "copied"
				next, err := drillParseRecord(drillCopyFixtureBytes(t, s.drill, drillReservePending))
				drillAssert(t, err == nil && next == reserved, "cut copy did not leave a complete pending record")
			default:
				drillAssert(t, finalPending == nil, "cut copy created a pending record after cancellation")
			}
			drillAssert(t, maps.Equal(kept, drillCopyTestTree(t, s.source)), "cut copy changed the kept checkpoint")
		})
	}
}
