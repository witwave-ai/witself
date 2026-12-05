//go:build linux || windows

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"runtime"
	"syscall"
	"testing"
)

func drillCopyDiskFull() error {
	if runtime.GOOS == "windows" {
		return syscall.Errno(112) // ERROR_DISK_FULL
	}
	return syscall.ENOSPC
}

func drillCopyFixtureBytes(t *testing.T, root *os.Root, name string) []byte {
	t.Helper()
	f, err := drillPlatformOpen(root, name, false)
	drillAssert(t, err == nil, "copy fixture name did not open")
	defer func() { drillAssert(t, f.Close() == nil, "copy fixture reader did not close") }()
	data, err := io.ReadAll(f)
	drillAssert(t, err == nil, "copy fixture name did not read")
	return data
}

func drillCopyFixtureCreate(t *testing.T, root *os.Root, name string) *os.File {
	t.Helper()
	f, err := drillPlatformCreate(nil, nil, root, "", name)
	drillAssert(t, err == nil, "copy fixture name was not created")
	return f
}

func drillCopyFixtureWrite(t *testing.T, file *os.File, data []byte) int {
	t.Helper()
	n, err := file.Write(data)
	drillAssert(t, n == len(data) && err == nil, "copy fixture did not write all bytes")
	return n
}

type drillCopyPublication struct {
	t      *testing.T
	run    *drillReserveRun
	state  *drillCopyState
	cancel context.CancelFunc
	write  func(*os.File, []byte) (int, error)
	sync   func(*os.File) error
	rename func()
	dir    func(*os.Root) error
}

func (p *drillCopyPublication) move(name string) {
	p.t.Helper()
	drillAssert(p.t, p.state.drill.Rename(name, "aside") == nil, "publication fixture did not move the name")
}

func (p *drillCopyPublication) replace(name string) {
	p.t.Helper()
	data := drillCopyFixtureBytes(p.t, p.state.drill, name)
	p.move(name)
	f := drillCopyFixtureCreate(p.t, p.state.drill, name)
	drillCopyFixtureWrite(p.t, f, data)
	drillAssert(p.t, f.Close() == nil, "publication fixture replacement did not close")
}

func TestDrillCopyPublish(t *testing.T) {
	const (
		absent = ""
		next   = "next"
		plant  = "planted"
	)
	type steps struct{ write, sync, staged, rename, renamed, dir int }
	for _, row := range []struct {
		name, reason, pending string
		steps                 steps
		prepare               func(*drillCopyPublication)
	}{
		{"advance_refused", "record_state", absent, steps{}, nil},
		{"pending_exists", "record_publish", plant, steps{}, func(p *drillCopyPublication) {
			f := drillCopyFixtureCreate(p.t, p.state.drill, drillReservePending)
			drillCopyFixtureWrite(p.t, f, []byte(plant))
			drillAssert(p.t, f.Close() == nil, "publication fixture pending name did not close")
		}},
		{"record_short", "record_publish", next, steps{write: 1}, func(p *drillCopyPublication) {
			p.write = func(f *os.File, data []byte) (int, error) {
				return drillCopyFixtureWrite(p.t, f, data) - 1, nil
			}
		}},
		{"record_write_error", "record_publish", next, steps{write: 1}, func(p *drillCopyPublication) {
			p.write = func(f *os.File, data []byte) (int, error) {
				return drillCopyFixtureWrite(p.t, f, data), syscall.EIO
			}
		}},
		{"record_write_full", "storage_exhausted", next, steps{write: 1}, func(p *drillCopyPublication) {
			p.write = func(f *os.File, data []byte) (int, error) {
				return drillCopyFixtureWrite(p.t, f, data), drillCopyDiskFull()
			}
		}},
		{"record_sync_error", "record_publish", next, steps{write: 1, sync: 1}, func(p *drillCopyPublication) {
			p.sync = func(f *os.File) error {
				drillAssert(p.t, f.Sync() == nil, "publication fixture record sync failed")
				return syscall.EIO
			}
		}},
		{"record_sync_full", "storage_exhausted", next, steps{write: 1, sync: 1}, func(p *drillCopyPublication) {
			p.sync = func(f *os.File) error {
				drillAssert(p.t, f.Sync() == nil, "publication fixture record sync failed")
				return drillCopyDiskFull()
			}
		}},
		{"pending_moved", "record_publish", next, steps{write: 1, sync: 1, staged: 1}, func(p *drillCopyPublication) {
			p.run.on["copy_record_staged"] = func() { p.replace(drillReservePending) }
		}},
		{"record_moved", "record_publish", next, steps{write: 1, sync: 1, staged: 1}, func(p *drillCopyPublication) {
			p.run.on["copy_record_staged"] = func() { p.replace(drillRootRecordName) }
		}},
		{"rename_fault", "record_publish", next, steps{write: 1, sync: 1, staged: 1, rename: 1}, func(p *drillCopyPublication) {
			drillCopySeam(p.t, &drillCopyRenameFault, func(*os.Root) error { return syscall.EIO })
		}},
		{"rename_full", "storage_exhausted", next, steps{write: 1, sync: 1, staged: 1, rename: 1}, func(p *drillCopyPublication) {
			drillCopySeam(p.t, &drillCopyRenameFault, func(*os.Root) error { return drillCopyDiskFull() })
		}},
		{"rename_real_failure", "record_publish", absent, steps{write: 1, sync: 1, staged: 1, rename: 1}, func(p *drillCopyPublication) {
			p.rename = func() { p.move(drillReservePending) }
		}},
		{"cut_staged", "cancelled", next, steps{write: 1, sync: 1, staged: 1}, func(p *drillCopyPublication) {
			p.run.on["copy_record_staged"] = p.cancel
		}},
		{"cut_before_rename", "cancelled", next, steps{write: 1, sync: 1, staged: 1, rename: 1}, func(p *drillCopyPublication) {
			p.rename = p.cancel
		}},
		{"reopen_failed", "record_publish", absent, steps{1, 1, 1, 1, 1, 1}, func(p *drillCopyPublication) {
			p.run.on["copy_record_renamed"] = func() { p.move(drillRootRecordName) }
			sync := p.dir
			p.dir = func(root *os.Root) error {
				drillAssert(p.t, root.Rename("aside", drillRootRecordName) == nil, "publication fixture did not restore the name")
				return sync(root)
			}
		}},
		{"reopen_other", "record_publish", absent, steps{1, 1, 1, 1, 1, 1}, func(p *drillCopyPublication) {
			p.run.on["copy_record_renamed"] = func() { p.replace(drillRootRecordName) }
		}},
		{"dir_sync_error", "record_publish", absent, steps{1, 1, 1, 1, 1, 1}, func(p *drillCopyPublication) {
			p.dir = func(*os.Root) error { return syscall.EIO }
		}},
		{"dir_sync_full", "storage_exhausted", absent, steps{1, 1, 1, 1, 1, 1}, func(p *drillCopyPublication) {
			p.dir = func(*os.Root) error { return drillCopyDiskFull() }
		}},
		{"cut_at_renamed", "cancelled", absent, steps{1, 1, 1, 1, 1, 1}, func(p *drillCopyPublication) {
			p.run.on["copy_record_renamed"] = p.cancel
		}},
		{"cut_in_dir_sync", "cancelled", absent, steps{1, 1, 1, 1, 1, 1}, func(p *drillCopyPublication) {
			sync := p.dir
			p.dir = func(root *os.Root) error {
				err := sync(root)
				p.cancel()
				return err
			}
		}},
		{"old_reader_close_fails", "record_publish", absent, steps{1, 1, 1, 1, 1, 1}, func(p *drillCopyPublication) {
			old := p.state.recordFile
			p.run.on["copy_record_renamed"] = func() {
				drillAssert(p.t, old.Close() == nil, "publication fixture could not close the old reader")
				p.t.Cleanup(func() {
					if p.state.recordFile == old {
						p.state.recordFile = nil
					}
				})
			}
		}},
		{"clone_moved_before_publish", "target_moved", absent, steps{}, func(p *drillCopyPublication) {
			drillAssert(p.t, p.state.drill.Rename(drillReserveClone, "aside") == nil, "publication fixture did not move the clone")
			drillAssert(p.t, p.state.drill.Mkdir(drillReserveClone, 0o700) == nil, "publication fixture did not replace the clone")
		}},
		{"valid", "", absent, steps{1, 1, 1, 1, 1, 1}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, s := drillCopyTestReservation(t)
			before := s.record
			old := s.recordFile
			previous := drillCopyFixtureBytes(t, s.drill, drillRootRecordName)
			kept := drillCopyTestTree(t, s.source)
			keptAllocation := drillCopyAdmissionSnapshot(t, s.source)
			copied := before
			copied.State = "copied"
			encoded, err := json.Marshal(copied)
			drillAssert(t, err == nil, "publication fixture record did not encode")
			ctx, cancel := context.WithCancel(r.ctx)
			t.Cleanup(cancel)
			p := &drillCopyPublication{t: t, run: r, state: s, cancel: cancel, write: (*os.File).Write, sync: drillCopyRecordSync, dir: drillRootSync}
			state := "copied"
			if row.name == "advance_refused" {
				state = "verified"
			}
			if row.prepare != nil {
				row.prepare(p)
			}
			renameFault := drillCopyRenameFault
			var seen steps
			drillCopySeam(t, &drillCopyRecordWrite, func(f *os.File, data []byte) (int, error) {
				seen.write++
				return p.write(f, data)
			})
			drillCopySeam(t, &drillCopyRecordSync, func(f *os.File) error {
				seen.sync++
				return p.sync(f)
			})
			drillCopySeam(t, &drillCopyRenameFault, func(root *os.Root) error {
				seen.rename++
				drillAssert(t, root == s.drill, "publication rename used a different root")
				if p.rename != nil {
					p.rename()
				}
				if renameFault != nil {
					return renameFault(root)
				}
				return nil
			})
			drillCopySeam(t, &drillRootSync, func(root *os.Root) error {
				seen.dir++
				drillAssert(t, root == s.drill, "publication directory sync used a different root")
				return p.dir(root)
			})
			err = r.c.publishDrillCopyRecord(ctx, s, state)
			seen.staged = r.stages["copy_record_staged"]
			seen.renamed = r.stages["copy_record_renamed"]
			drillAssert(t, seen == row.steps, "publication crossed its expected effect boundary")
			wantDisk, wantHeld := previous, before
			if row.steps.renamed == 1 {
				wantDisk = encoded
			}
			if row.reason == "" {
				drillAssert(t, err == nil, "valid publication refused")
				wantHeld = copied
				info, statErr := s.drill.Stat(drillRootRecordName)
				drillAssert(t, s.recordFile != old && drillReserveSame(s.recordFile, info, statErr), "publication did not bind the new reader")
			} else {
				drillCopyRefusal(t, err, row.reason)
				drillAssert(t, s.recordFile == old, "refused publication replaced the held reader")
			}
			drillAssert(t, s.record == wantHeld, "publication changed the held record outside its expected state")
			drillAssert(t, bytes.Equal(drillCopyFixtureBytes(t, s.drill, drillRootRecordName), wantDisk), "publication disk record differs from the expected whole record")
			switch row.pending {
			case absent:
				_, err := s.drill.Lstat(drillReservePending)
				drillAssert(t, errors.Is(err, fs.ErrNotExist), "publication left an unexpected pending name")
			case next:
				drillAssert(t, bytes.Equal(drillCopyFixtureBytes(t, s.drill, drillReservePending), encoded), "publication pending record differs")
			case plant:
				drillAssert(t, string(drillCopyFixtureBytes(t, s.drill, drillReservePending)) == plant, "publication overwrote an existing pending name")
			}
			if row.name == "rename_real_failure" {
				drillAssert(t, bytes.Equal(drillCopyFixtureBytes(t, s.drill, "aside"), encoded), "publication real rename lost the displaced pending record")
			}
			drillAssert(t, maps.Equal(drillCopyTestTree(t, s.source), kept), "publication changed the kept checkpoint")
			drillAssert(t, maps.Equal(drillCopyAdmissionSnapshot(t, s.source), keptAllocation), "publication changed kept checkpoint allocation")
		})
	}
}
