//go:build linux || windows

package localcell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
)

type drillProcessObserver struct {
	context.Context
	at func(caller, parent string) error
}

func (o drillProcessObserver) Err() error {
	var pcs [2]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
	caller, _ := frames.Next()
	parent, _ := frames.Next()
	if err := o.at(caller.Function, parent.Function); err != nil {
		return err
	}
	return o.Context.Err()
}

func drillProcessRebind(t *testing.T, root *os.Root, name string) bool {
	t.Helper()
	data := drillCopyFixtureBytes(t, root, name)
	before, err := root.Stat(name)
	drillAssert(t, err == nil, "publication fault fixture could not stat original")
	err = root.Rename(name, "displaced")
	if runtime.GOOS == "windows" && drillCopyWindowsRenamePinned(err) {
		fmt.Fprintf(os.Stderr, "NOT RUN %s: filesystem pins the open record name\n", t.Name())
		return false
	}
	drillAssert(t, err == nil, "publication fault fixture could not displace name")
	f := drillCopyFixtureCreate(t, root, name)
	drillCopyFixtureWrite(t, f, data)
	after, err := f.Stat()
	drillAssert(t, err == nil && !os.SameFile(before, after) && f.Close() == nil,
		"publication fault fixture did not install a different object")
	return true
}

func testDrillProcessFaults(t *testing.T, intent drillLaunchEvidence) {
	t.Run("close_observation", func(t *testing.T) {
		file, err := os.CreateTemp(t.TempDir(), "close-observation")
		drillAssert(t, err == nil, "close observation could not create the file")
		drillAssert(t, file.Close() == nil, "close observation could not close the open file")
		drillAssert(t, errors.Is(file.Close(), os.ErrClosed), "close observation did not report os.ErrClosed for the closed file")
	})

	arm := drillProcessStep{kind: drillProcessArm, evidence: intent}
	for _, row := range []struct{ name, failure string }{
		{"stale_writer", "stale writer accepted"},
		{"short_write", "short successful write accepted"},
		{"short_write_far", "far short successful write count 1 accepted"},
		{"reopen_changed", "reopened replacement accepted"},
		{"stale_predecessor", "stale predecessor accepted"},
		{"reopen_readback", "different readback accepted"},
		{"reopen_removed", "removed live name did not refuse at reopen"},
		{"reopen_final_name", "different final name accepted"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _ := drillStartupFixture(t, nil, nil)
			s := drillPublishAdmitted(t, r)
			previous, predecessor := s.record, s.recordFile
			next, err := drillArm(previous, s.op, intent)
			drillAssert(t, err == nil && next.State == "armed", "publication fault fixture could not arm")
			competes := row.name == "reopen_changed" || row.name == "reopen_readback" || row.name == "reopen_removed"
			wantNames := drillProcessNames(t, s.drill)
			wantBytes := drillJSON(t, next)
			var staged *os.File
			var stagedInfo os.FileInfo
			var changed, unavailable bool
			var writes, renamed, reopens, readbacks, checks, dirSyncs int
			drillCopySeam(t, &drillCopyRecordWrite, func(f *os.File, data []byte) (int, error) {
				writes++
				staged = f
				n := drillCopyFixtureWrite(t, f, data)
				if row.name == "short_write_far" {
					drillAssert(t, len(data) > 2 && n == len(data) && bytes.Equal(data, wantBytes),
						"far short write fixture did not write the complete record")
					changed = true
					return 1, nil
				}
				if row.name == "short_write" {
					changed = true
					n--
				}
				return n, nil
			})
			rebind := func(name string) {
				changed = drillProcessRebind(t, s.drill, name)
				unavailable = !changed
			}
			drillCopySeam(t, &drillCopyRenameFault, func(*os.Root) error {
				switch row.name {
				case "stale_writer":
					rebind(drillReservePending)
				case "stale_predecessor":
					rebind(drillRootRecordName)
				}
				return nil
			})
			r.on["process_record_renamed"] = func() {
				renamed++
				if competes {
					var err error
					stagedInfo, err = staged.Stat()
					drillAssert(t, err == nil, "competing change fixture found a closed staged writer")
					live, err := s.drill.Stat(drillRootRecordName)
					drillAssert(t, err == nil && os.SameFile(stagedInfo, live) &&
						slices.Equal(drillProcessNames(t, s.drill), wantNames) &&
						bytes.Equal(drillCopyFixtureBytes(t, s.drill, drillRootRecordName), wantBytes),
						"competing change fixture missed the successful writer rename")
				}
				switch row.name {
				case "reopen_changed":
					rebind(drillRootRecordName)
				case "reopen_readback":
					other := next
					other.LaunchEvidence.Port++
					data := drillJSON(t, other)
					reparsed, err := drillParseRecord(data)
					drillAssert(t, err == nil && reparsed == other && len(data) == len(drillJSON(t, next)),
						"publication fault fixture needs different valid same-width bytes")
					n, err := staged.WriteAt(data, 0)
					drillAssert(t, err == nil && n == len(data), "publication fault fixture could not change held bytes")
					wantBytes = data
					changed = true
				case "reopen_removed":
					err := s.drill.Remove(drillRootRecordName)
					if runtime.GOOS == "windows" && drillCopyWindowsRenamePinned(err) {
						fmt.Fprintf(os.Stderr, "NOT RUN %s: filesystem pins the live record name\n", t.Name())
						unavailable = true
						return
					}
					drillAssert(t, err == nil, "remove fixture could not remove the renamed live record")
					changed = true
				}
			}
			drillCopySeam(t, &drillRootSync, func(*os.Root) error {
				dirSyncs++
				return nil
			})
			ctx := drillProcessObserver{r.ctx, func(caller, parent string) error {
				if strings.HasSuffix(parent, ".publishDrillProcessRecord") {
					if strings.HasSuffix(caller, ".drillCopyOpen") {
						reopens++
					}
					if strings.HasSuffix(caller, ".drillCopyContextResult") {
						checks++
					}
					if strings.HasSuffix(caller, ".drillReadHeldRecord") {
						readbacks++
						if row.name == "reopen_final_name" {
							rebind(drillRootRecordName)
						}
					}
				}
				return nil
			}}
			err = r.c.publishDrillProcessRecord(ctx, s, arm)
			if unavailable {
				return
			}
			drillAssert(t, changed, "publication fault fixture missed its injection point")
			drillAssert(t, err == (drillCopyError{reason: "record_publish"}) && dirSyncs == 0, row.failure)
			if row.name == "short_write_far" {
				drillAssert(t, writes == 1 && renamed == 0, "far short write escaped its write stage")
			}
			if competes {
				got, heldErr := drillReadHeldRecord(r.ctx, predecessor)
				drillAssert(t, heldErr == nil && got == previous, "competing change lost the held predecessor: "+row.name)
				drillAssert(t, writes == 1 && renamed == 1 && reopens >= 1, "competing change altered writer attempts: "+row.name)
				wantReadbacks, wantChecks := 0, 6
				if row.name == "reopen_readback" {
					wantReadbacks = 1
				}
				if row.name == "reopen_removed" {
					wantChecks = 5
				}
				drillAssert(t, readbacks == wantReadbacks && checks == wantChecks,
					"competing change escaped its reopen stage: "+row.name)
			}
			drillAssert(t, s.record == previous && s.recordFile == predecessor, "publication fault adopted a record")
			drillAssert(t, errors.Is(staged.Close(), os.ErrClosed), "publication fault left the staged writer open")
			switch row.name {
			case "reopen_removed":
				_, err = s.drill.Lstat(drillRootRecordName)
				wantNames = slices.DeleteFunc(wantNames, func(name string) bool { return name == drillRootRecordName })
				drillAssert(t, errors.Is(err, os.ErrNotExist) && slices.Equal(drillProcessNames(t, s.drill), wantNames),
					"removed live record reappeared or left an unexpected name")
				return
			case "reopen_changed", "reopen_readback":
				live, err := s.drill.Stat(drillRootRecordName)
				drillAssert(t, err == nil && os.SameFile(stagedInfo, live) == (row.name == "reopen_readback"),
					"live record identity differed after "+row.name)
				if row.name == "reopen_changed" {
					displaced, err := s.drill.Stat("displaced")
					drillAssert(t, err == nil && os.SameFile(stagedInfo, displaced) &&
						bytes.Equal(drillCopyFixtureBytes(t, s.drill, "displaced"), wantBytes),
						"replacement did not preserve the displaced staged object and bytes")
					wantNames = append(wantNames, "displaced")
					slices.Sort(wantNames)
				}
				drillAssert(t, slices.Equal(drillProcessNames(t, s.drill), wantNames) &&
					bytes.Equal(drillCopyFixtureBytes(t, s.drill, drillRootRecordName), wantBytes),
					"live record bytes or directory names differed after "+row.name)
			}
			want := previous
			if strings.HasPrefix(row.name, "reopen_") {
				want = next
				if row.name == "reopen_readback" {
					want.LaunchEvidence.Port++
				}
			}
			disk, err := drillParseRecord(drillCopyFixtureBytes(t, s.drill, drillRootRecordName))
			drillAssert(t, err == nil && disk == want && (renamed == 1) == (want != previous),
				row.failure)
		})
	}
}

func testDrillProcessRetry(t *testing.T, intent drillLaunchEvidence) {
	for _, fault := range []string{"write", "sync", "staged_name", "reopen"} {
		t.Run("retry_"+fault, func(t *testing.T) {
			r, _ := drillStartupFixture(t, nil, nil)
			s := drillPublishAdmitted(t, r)
			old, oldFile := s.record, s.recordFile
			step := drillProcessStep{kind: drillProcessArm, evidence: intent}
			next, err := drillArm(old, s.op, intent)
			drillAssert(t, err == nil, "retry fixture could not arm")
			names := drillProcessNames(t, s.drill)
			failed := errors.New("injected publication fault")
			var hit, writes, dirs, directChecks int
			var staged *os.File
			var unavailable bool
			sync := drillCopyRecordSync
			drillCopySeam(t, &drillCopyRecordWrite, func(f *os.File, data []byte) (int, error) {
				staged = f
				writes++
				n := drillCopyFixtureWrite(t, f, data)
				if hit == 0 && fault == "write" {
					hit++
					return n, failed
				}
				return n, nil
			})
			drillCopySeam(t, &drillCopyRecordSync, func(f *os.File) error {
				if hit == 0 && fault == "sync" {
					hit++
					return failed
				}
				return sync(f)
			})
			drillCopySeam(t, &drillCopyRenameFault, func(*os.Root) error {
				if hit == 0 && fault == "staged_name" {
					hit++
					unavailable = !drillProcessRebind(t, s.drill, drillReservePending)
				}
				return nil
			})
			drillCopySeam(t, &drillRootSync, func(*os.Root) error {
				dirs++
				return nil
			})
			ctx := drillProcessObserver{r.ctx, func(caller, parent string) error {
				if strings.HasSuffix(caller, ".drillCopyContextResult") && strings.HasSuffix(parent, ".publishDrillProcessRecord") {
					directChecks++
				}
				if hit == 0 && fault == "reopen" && strings.HasSuffix(caller, ".drillCopyOpen") &&
					strings.HasSuffix(parent, ".publishDrillProcessRecord") {
					hit++
					return failed
				}
				return nil
			}}
			first := r.c.publishDrillProcessRecord(ctx, s, step)
			if unavailable {
				return
			}
			drillAssert(t, hit == 1, "retry fixture missed its injection point")
			if fault == "reopen" {
				drillAssert(t, directChecks == 5, "publication continued past a failed reopen")
			}
			second := r.c.publishDrillProcessRecord(ctx, s, step)
			refused := drillCopyError{reason: "record_publish"}
			drillAssert(t, first == refused && second == refused && s.record == old &&
				s.recordFile == oldFile && writes == 1 && dirs == 0, "second publication changed custody after "+fault)
			drillAssert(t, errors.Is(staged.Close(), os.ErrClosed), "retry left a staged writer open")
			want := old
			if fault == "reopen" {
				want = next
			} else {
				names = append(names, drillReservePending)
				drillAssert(t, bytes.Equal(drillCopyFixtureBytes(t, s.drill, drillReservePending), drillJSON(t, next)),
					"retry changed the pending record")
			}
			if fault == "staged_name" {
				names = append(names, "displaced")
				drillAssert(t, bytes.Equal(drillCopyFixtureBytes(t, s.drill, "displaced"), drillJSON(t, next)),
					"retry changed the displaced staged record")
			}
			slices.Sort(names)
			disk, err := drillParseRecord(drillCopyFixtureBytes(t, s.drill, drillRootRecordName))
			drillAssert(t, err == nil && disk == want && slices.Equal(drillProcessNames(t, s.drill), names),
				"retry changed the publication footprint after "+fault)
		})
	}
}

func testDrillProcessCleanup(t *testing.T, intent drillLaunchEvidence) {
	for _, name := range []string{"order_predecessor", "order_readback", "published_cleanup", "staged_panic",
		"directory_sync_failure", "predecessor_close_failure", "binding_failure", "rename_failure"} {
		t.Run(name, func(t *testing.T) {
			r, _ := drillStartupFixture(t, nil, nil)
			s := drillPublishAdmitted(t, r)
			old, oldFile := s.record, s.recordFile
			step := drillProcessStep{kind: drillProcessArm, evidence: intent}
			fault := errors.New("injected cleanup fault")
			var staged *os.File
			var dirs, reads, renamed int
			var readerHeld, observable bool
			drillCopySeam(t, &drillCopyRecordWrite, func(f *os.File, data []byte) (int, error) {
				staged = f
				if name == "staged_panic" {
					panic(fault)
				}
				return f.Write(data)
			})
			dirSync := drillRootSync
			drillCopySeam(t, &drillRootSync, func(root *os.Root) error {
				dirs++
				switch name {
				case "order_predecessor":
					_, err := oldFile.Stat()
					drillAssert(t, err == nil, "predecessor closed before directory sync")
				case "published_cleanup":
					readerHeld, observable = drillProcessReaderHeld(t, root)
					return fault
				case "directory_sync_failure":
					return fault
				case "predecessor_close_failure":
					drillAssert(t, oldFile.Close() == nil, "close failure fixture did not close predecessor")
				}
				return dirSync(root)
			})
			if name == "binding_failure" {
				err := s.recovery.Rename(s.record.Binding.CheckpointID, "displaced")
				if runtime.GOOS == "windows" && drillCopyWindowsRenamePinned(err) {
					fmt.Fprintf(os.Stderr, "NOT RUN %s: filesystem pins the open checkpoint name\n", t.Name())
					return
				}
				drillAssert(t, err == nil, "binding failure fixture could not displace checkpoint")
			}
			r.on["process_record_renamed"] = func() { renamed++ }
			ctx := drillProcessObserver{r.ctx, func(caller, _ string) error {
				if strings.HasSuffix(caller, ".drillReadHeldRecord") {
					reads++
					if name == "order_readback" {
						_, err := staged.Stat()
						drillAssert(t, err == nil, "staged writer closed before readback")
					}
				}
				return nil
			}}
			var unavailable bool
			if name == "rename_failure" {
				ctx.at = func(caller, parent string) error {
					if strings.HasSuffix(caller, ".drillCopyContextResult") &&
						strings.HasSuffix(parent, ".publishDrillProcessRecord") {
						reads++
						if reads == 5 {
							err := s.drill.Rename(drillReservePending, "displaced")
							unavailable = runtime.GOOS == "windows" && drillCopyWindowsRenamePinned(err)
							if !unavailable {
								drillAssert(t, err == nil, "rename failure fixture could not move pending after its proof")
							}
						}
					}
					return nil
				}
			}
			if name == "staged_panic" {
				defer func() {
					drillAssert(t, recover() == fault && staged != nil, "staged panic fixture missed the write")
					drillAssert(t, errors.Is(staged.Close(), os.ErrClosed), "panic left staged writer open")
				}()
			}
			err := r.c.publishDrillProcessRecord(ctx, s, step)
			switch name {
			case "order_predecessor", "order_readback":
				drillAssert(t, err == nil && renamed == 1 && reads == 1 && dirs == 1 && s.record.State == "armed",
					"publication order fixture did not reach adoption")
				_, err := s.recordFile.Stat()
				drillAssert(t, err == nil, "publication closed the adopted reader")
			case "published_cleanup":
				if !observable {
					return
				}
				drillAssert(t, readerHeld, "reader cleanup fixture did not find the published reader")
				held, ok := drillProcessReaderHeld(t, s.drill)
				drillAssert(t, ok && !held, "publication error left reopened reader held")
			case "binding_failure":
				drillAssert(t, err == (drillCopyError{reason: "target_moved"}) && staged == nil && dirs == 0,
					"publication passed a stale checkpoint binding")
			case "rename_failure":
				if unavailable {
					fmt.Fprintf(os.Stderr, "NOT RUN %s: filesystem pins the staged record name\n", t.Name())
					return
				}
				drillAssert(t, reads == 5 && err == (drillCopyError{reason: "record_publish"}) && renamed == 0 && dirs == 0,
					"publication continued past a failed rename")
			default:
				drillAssert(t, err == (drillCopyError{reason: "record_publish"}) && renamed == 1 && dirs == 1 &&
					s.record == old && s.recordFile == oldFile, "publication adopted after "+name)
				disk, err := drillParseRecord(drillCopyFixtureBytes(t, s.drill, drillRootRecordName))
				drillAssert(t, err == nil && disk.State == "armed", "late failure fixture lost the renamed record")
			}
		})
	}
}

func testDrillProcessStagedClose(t *testing.T, intent drillLaunchEvidence) {
	t.Run("staged_close_failure", func(t *testing.T) {
		r, _ := drillStartupFixture(t, nil, nil)
		s := drillPublishAdmitted(t, r)
		previous, predecessor := s.record, s.recordFile
		next, err := drillArm(previous, s.op, intent)
		drillAssert(t, err == nil, "staged close fixture could not arm")
		names := drillProcessNames(t, s.drill)
		var staged *os.File
		var stagedInfo os.FileInfo
		var writes, renamed, readbacks, checks, closes, syncs int
		var readerHeld, observable bool
		drillCopySeam(t, &drillCopyRecordWrite, func(f *os.File, data []byte) (int, error) {
			writes++
			staged = f
			return f.Write(data)
		})
		drillCopySeam(t, &drillRootSync, func(*os.Root) error {
			syncs++
			return nil
		})
		r.on["process_record_renamed"] = func() { renamed++ }
		ctx := drillProcessObserver{r.ctx, func(caller, parent string) error {
			if !strings.HasSuffix(parent, ".publishDrillProcessRecord") {
				return nil
			}
			if strings.HasSuffix(caller, ".drillReadHeldRecord") {
				readbacks++
			}
			if strings.HasSuffix(caller, ".drillCopyContextResult") {
				checks++
				if checks == 7 {
					drillAssert(t, writes == 1 && renamed == 1 && readbacks == 1 && syncs == 0,
						"staged close fixture missed the checkpoint after readback and the final name proof")
					var err error
					stagedInfo, err = staged.Stat()
					drillAssert(t, err == nil && staged.Close() == nil, "staged close fixture could not close the writer")
					closes++
					readerHeld, observable = drillProcessReaderHeld(t, s.drill)
				}
			}
			return nil
		}}
		err = r.c.publishDrillProcessRecord(ctx, s, drillProcessStep{kind: drillProcessArm, evidence: intent})
		drillAssert(t, closes == 1, "staged close fixture did not inject a close failure")
		drillAssert(t, err == (drillCopyError{reason: "record_publish"}) && checks == 7 && syncs == 0 && renamed == 1,
			"staged close failure did not stop the writer before directory sync")
		drillAssert(t, s.record == previous && s.recordFile == predecessor, "staged close failure adopted a record")
		got, err := drillReadHeldRecord(r.ctx, predecessor)
		drillAssert(t, err == nil && got == previous, "staged close failure lost the held predecessor")
		drillAssert(t, errors.Is(staged.Close(), os.ErrClosed), "staged close failure left the writer open")
		live, err := s.drill.Stat(drillRootRecordName)
		drillAssert(t, err == nil && os.SameFile(stagedInfo, live) && slices.Equal(drillProcessNames(t, s.drill), names) &&
			bytes.Equal(drillCopyFixtureBytes(t, s.drill, drillRootRecordName), drillJSON(t, next)),
			"staged close failure disturbed the renamed record or sibling names")
		if observable {
			held, ok := drillProcessReaderHeld(t, s.drill)
			drillAssert(t, readerHeld && ok && !held, "staged close failure did not release the reopened reader")
		}
	})
}

func testDrillProcessPendingCreate(t *testing.T, intent drillLaunchEvidence) {
	t.Run("pending_create_failure", func(t *testing.T) {
		r, _ := drillStartupFixture(t, nil, nil)
		s := drillPublishAdmitted(t, r)
		previous, predecessor := s.record, s.recordFile
		pending := drillCopyFixtureCreate(t, s.drill, drillReservePending)
		pendingBytes := []byte("existing pending record")
		drillCopyFixtureWrite(t, pending, pendingBytes)
		pendingInfo, err := pending.Stat()
		drillAssert(t, err == nil && pending.Close() == nil, "pending create fixture could not hold the existing object")
		names := drillProcessNames(t, s.drill)
		var writes, renamed, syncs, checks int
		drillCopySeam(t, &drillCopyRecordWrite, func(*os.File, []byte) (int, error) {
			writes++
			return 0, os.ErrInvalid
		})
		drillCopySeam(t, &drillRootSync, func(*os.Root) error {
			syncs++
			return nil
		})
		r.on["process_record_renamed"] = func() { renamed++ }
		ctx := drillProcessObserver{r.ctx, func(caller, parent string) error {
			if strings.HasSuffix(caller, ".drillCopyContextResult") && strings.HasSuffix(parent, ".publishDrillProcessRecord") {
				checks++
			}
			return nil
		}}
		err = r.c.publishDrillProcessRecord(ctx, s, drillProcessStep{kind: drillProcessArm, evidence: intent})
		drillAssert(t, err == (drillCopyError{reason: "record_publish"}) && checks == 2 && writes == 0 && renamed == 0 && syncs == 0,
			"exclusive pending create failure did not stop before the write")
		drillAssert(t, s.record == previous && s.recordFile == predecessor, "pending create failure adopted a record")
		got, err := drillReadHeldRecord(r.ctx, predecessor)
		drillAssert(t, err == nil && got == previous, "pending create failure lost the held predecessor")
		live, err := s.drill.Stat(drillReservePending)
		drillAssert(t, err == nil && os.SameFile(pendingInfo, live) && slices.Equal(drillProcessNames(t, s.drill), names) &&
			bytes.Equal(drillCopyFixtureBytes(t, s.drill, drillReservePending), pendingBytes),
			"pending create failure altered the existing pending object")
	})
}

func testDrillProcessCustody(t *testing.T, intent drillLaunchEvidence) {
	for _, name := range []string{"context", "cell", "record_file", "drill", "recovery", "held", "source", "clone"} {
		t.Run("custody/"+name, func(t *testing.T) {
			r, _ := drillStartupFixture(t, nil, nil)
			s := *drillPublishAdmitted(t, r)
			c := r.c
			contextChecks := 0
			var ctx context.Context = drillProcessObserver{r.ctx, func(_, _ string) error {
				contextChecks++
				return nil
			}}
			switch name {
			case "context":
				ctx = nil
			case "cell":
				c = nil
			case "record_file":
				s.recordFile = nil
			case "drill":
				s.drill = nil
			case "recovery":
				s.recovery = nil
			case "held":
				s.held = nil
			case "source":
				s.source = nil
			case "clone":
				s.clone = nil
			}
			defer func() {
				if recover() != nil {
					t.Fatal("publication crossed missing custody for " + name)
				}
			}()
			err := c.publishDrillProcessRecord(ctx, &s, drillProcessStep{kind: drillProcessArm, evidence: intent})
			drillAssert(t, err == (drillCopyError{reason: "record_publish"}) && contextChecks == 0,
				"publication crossed missing custody for "+name)
		})
	}
}
