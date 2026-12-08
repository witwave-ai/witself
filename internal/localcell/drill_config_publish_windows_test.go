package localcell

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestDrillStartupWindowsPrimitives(t *testing.T) {
	t.Run("windows_path_bound", func(t *testing.T) {
		t.Run("entry", testDrillPublishWindowsEntryBound)
		for _, name := range []string{drillLaunchHBA, drillLaunchIdent, drillLaunchPending, drillLaunchConfig, "pg"} {
			t.Run(name, func(t *testing.T) {
				for _, units := range []int{259, 260, 1024} {
					width := units - len(name) - 1
					if name == "pg" {
						width = units - 34
					}
					input := strings.Repeat("𐐀", width/2) + strings.Repeat("a", width%2)
					fits := drillProfileLeafFits(input, name)
					if name == "pg" {
						fits = drillProfilePathsFit("a", input)
					}
					drillAssert(t, fits == (units == 259), "Windows publication misjudged its UTF-16 path bound")
				}
			})
		}
		t.Log("drill-windows UTF-16 profile path bound passed")
	})
	t.Run("relative_publish", func(t *testing.T) {
		t.Run("sharing", func(t *testing.T) {
			_, root := drillReserveWindowsRoot(t)
			writer := drillCopyFixtureCreate(t, root, drillLaunchPending)
			t.Cleanup(func() { _ = writer.Close() })
			// The private writer keeps delete access, so no handle that denies delete
			// sharing can exist beside it: a plain open is refused, and the move works.
			drillWindowsProfileSharing(t, root, drillLaunchPending)
			drillAssert(t, root.Rename(drillLaunchPending, drillLaunchConfig) == nil, "Windows publication could not move a live private writer")
			reopened, err := drillCopyOpen(t.Context(), root, drillLaunchConfig, false)
			drillAssert(t, err == nil, "Windows publication could not reopen its moved private writer")
			info, statErr := reopened.Stat()
			matched := drillReserveSame(writer, info, statErr) && drillCopySingleLink(reopened)
			drillAssert(t, reopened.Close() == nil && matched, "Windows publication lost the live writer identity")
			t.Log("drill-windows delete sharing passed")
		})
		t.Run("junction", func(t *testing.T) {
			dir, root := drillReserveWindowsRoot(t)
			target := testPrivateRoot(t)
			createTestJunction(t, filepath.Join(dir, drillLaunchConfig), target)
			f, err := drillCopyOpen(t.Context(), root, drillLaunchConfig, false)
			if f != nil {
				_ = f.Close()
			}
			entries, readErr := os.ReadDir(target)
			drillAssert(t, f == nil && err != nil && readErr == nil && len(entries) == 0, "Windows publication followed a final name junction")
			t.Log("drill-windows junction refusal passed")
		})
	})
	t.Run("windows_profile_handles", func(t *testing.T) {
		testDrillPublishPrivate(t)
		t.Log("drill-windows integrated publication passed")
		for _, row := range []struct{ name, hold string }{
			{"live_order", ""},
			{"record_sharing", drillRootRecordName},
			{"sibling_sharing", drillLaunchHBA},
		} {
			t.Run(row.name, func(t *testing.T) { testDrillPublishWindowsLive(t, row.hold) })
		}
	})
}

// Watch the native handles across both barriers. A conventional Windows open
// does not share delete, which a live staged writer and the optional holder
// have already requested.
func testDrillPublishWindowsLive(t *testing.T, holdName string) {
	r, root := drillPublishFixture(t)
	record := drillCopyFixtureBytes(t, root, drillRootRecordName)
	listener := drillFixtureListener(65535)
	names := [...]string{drillLaunchHBA, drillLaunchIdent, drillLaunchPending}
	var writers []*os.File
	var renameCalls, reopenCalls, syncCalls int
	dirSync := drillRootSync
	drillRootSync = func(dir *os.Root) error {
		syncCalls++
		return dirSync(dir)
	}
	drillConfigWrite = func(f *os.File, bytes []byte) (int, error) {
		if len(writers) >= len(names) {
			t.Fatal("Windows publication created an extra writer")
		}
		drillWindowsProfileSharing(t, root, names[len(writers)])
		writers = append(writers, f)
		return f.Write(bytes)
	}
	drillConfigRenameFault = func(dir *os.Root) error {
		renameCalls++
		_, pendingErr := dir.Lstat(drillLaunchPending)
		_, finalErr := dir.Lstat(drillLaunchConfig)
		drillAssert(t, renameCalls == 1 && syncCalls == 1 && pendingErr == nil && errors.Is(finalErr, os.ErrNotExist),
			"Windows publication did not hold a private pending main at rename")
		if holdName != "" {
			path, err := windows.UTF16PtrFromString(filepath.Join(dir.Name(), holdName))
			drillAssert(t, err == nil, "Windows profile fixture could not encode the conflicting name")
			holder, err := windows.CreateFile(path, windows.DELETE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
				nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
			drillAssert(t, err == nil, "Windows profile fixture could not hold the conflicting file")
			t.Cleanup(func() { _ = windows.CloseHandle(holder) })
			drillWindowsProfileSharing(t, dir, holdName)
		}
		return nil
	}
	drillConfigReopenFault = func(dir *os.Root) error {
		reopenCalls++
		_, pendingErr := dir.Lstat(drillLaunchPending)
		drillAssert(t, syncCalls == 1 && renameCalls == 1 && len(writers) == len(names) && errors.Is(pendingErr, os.ErrNotExist),
			"Windows publication did not rename its live pending main before reopening")
		drillWindowsProfileSharing(t, dir, drillLaunchConfig)
		f, err := drillCopyOpen(r.ctx, dir, drillLaunchConfig, false)
		drillAssert(t, err == nil && f != nil, "Windows profile fixture could not reopen the published main privately")
		info, statErr := f.Stat()
		closeErr := f.Close()
		drillAssert(t, drillReserveSame(writers[2], info, statErr) && closeErr == nil,
			"Windows publication did not rename the original live writer")
		return nil
	}
	h, err := drillPublishPrepare(r.ctx, t, r, r.lock, drillPublishFixedSource(listener))
	if err != nil || h == nil || renameCalls != 1 || reopenCalls != 1 || syncCalls != 2 {
		t.Fatal("Windows publication did not complete with all profile handles live at their proofs")
	}
	for _, f := range writers {
		// A closed file's Stat does not answer os.ErrClosed on Windows; a second Close does on every system.
		drillAssert(t, errors.Is(f.Close(), os.ErrClosed), "Windows publication retained a staged handle after final proof")
	}
	drillAssert(t, h.close() == nil && listener.closes == 1, "Windows publication did not close its selected guard once")
	drillPublishRecordUnchanged(t, root, record)
	t.Log("drill-windows live profile handles passed")
}

func drillWindowsProfileSharing(t *testing.T, dir *os.Root, name string) {
	t.Helper()
	path, err := windows.UTF16PtrFromString(filepath.Join(dir.Name(), name))
	drillAssert(t, err == nil, "Windows profile fixture could not encode its share probe")
	handle, err := windows.CreateFile(path, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err == nil {
		_ = windows.CloseHandle(handle)
	}
	drillAssert(t, errors.Is(err, windows.ERROR_SHARING_VIOLATION), "Windows publication did not keep delete access in its private handle")
}

func testDrillPublishBeforeCreatePlatform(*testing.T) {}

func testDrillPublishStagedReopenPlatform(*testing.T) {}

func drillPublishWindowsBoundFixture(t *testing.T, width int) (*drillReserveRun, string, string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	drillAssert(t, err == nil, "Windows entry fixture could not resolve its temporary parent")
	sample := filepath.Join(base, "c", "recovery", drillSequenceID, drillReserveClone, "pg")
	padding := width - drillPublishPathUnits(sample) + 1
	drillAssert(t, padding > 0 && padding < 255, "Windows entry fixture could not pad one bounded component")
	dest := filepath.Join(base, strings.Repeat("c", padding))
	profile := filepath.Join(dest, "recovery", drillSequenceID)
	pg := filepath.Join(profile, drillReserveClone, "pg")
	drillAssert(t, drillPublishPathUnits(pg) == width &&
		drillPublishPathUnits(profile) == width-drillPublishPathUnits(filepath.Join("x", drillReserveClone, "pg"))+1 &&
		drillPublishPathUnits(filepath.Join(profile, drillLaunchPending)) < 260,
		"Windows entry fixture did not isolate the PGDATA width")

	// Reservation checks every clone path itself. Complete it at the short
	// location so the later 226-unit case reaches the startup entry's check.
	r := drillReserveStartWith(t, newCheckpointVerifyCase(t, false))
	drillReserveNewID = func() (string, error) { return drillSequenceID, nil }
	id, err := r.reserve()
	drillAssert(t, err == nil && id == drillSequenceID, "Windows entry fixture could not reserve the short drill")
	s, err := r.c.admitDrillTree(r.ctx, id, r.id, r.operation, r.allowance, false)
	drillAssert(t, err == nil && s != nil, "Windows entry fixture could not admit its reserved drill")
	result, err := r.c.runDrillCopy(r.ctx, s)
	drillAssert(t, s.close() == nil && err == nil && result == checkpointIntegrityVerified,
		"Windows entry fixture could not complete and close its short drill")
	drillAssert(t, r.lock.Close() == nil, "Windows entry fixture could not release the short location's lock")
	drillPublishMoveCell(t, r.c, dest)
	r.dir = filepath.Join(r.c.recoveryDir(), r.id)
	r.lock, err = acquireLock(r.ctx, dest, false)
	drillAssert(t, err == nil && r.lock != nil, "Windows entry fixture could not lock the padded cell")
	t.Cleanup(func() { _ = r.lock.Close() })
	return r, profile, pg
}

func testDrillPublishWindowsEntryBound(t *testing.T) {
	t.Run("first_refused", func(t *testing.T) {
		r, profile, pg := drillPublishWindowsBoundFixture(t, 226)
		drillAssert(t, drillPublishPathUnits(pg) == 226 && drillPublishPathUnits(filepath.Join(profile, drillLaunchPending)) < 260,
			"first-refused fixture did not isolate the 226-unit PGDATA path")
		before := checkpointTreeState(t, r.c)
		var candidates []*drillCountingListener
		h, err := drillPublishPrepare(r.ctx, t, r, r.lock, drillPublishTestSource(r.ctx, t, &candidates))
		assertDrillRefusal(t, err, "path_too_long", "Windows entry did not refuse the first overlong PGDATA path")
		drillAssert(t, h == nil && len(candidates) == 0, "Windows overlong entry reached the candidate source")
		drillAssert(t, maps.Equal(before, checkpointTreeState(t, r.c)), "Windows overlong entry changed the cell tree")
		t.Log("Windows first-refused PGDATA entry passed")
	})
	t.Run("first_refused_step_cut", func(t *testing.T) {
		r, profile, pg := drillPublishWindowsBoundFixture(t, 226)
		drillAssert(t, drillPublishPathUnits(pg) == 226 && drillPublishPathUnits(filepath.Join(profile, drillLaunchPending)) < 260,
			"cut-step fixture did not isolate the 226-unit PGDATA path")
		short, cut := context.WithCancel(r.ctx)
		cut()
		var candidates []*drillCountingListener
		h, err := drillPublishPrepare(withBindOperation(short, r.ctx), t, r, r.lock, drillPublishTestSource(r.ctx, t, &candidates))
		assertDrillRefusal(t, err, "path_too_long", "a cut step replaced the Windows path refusal of a live operation")
		drillAssert(t, h == nil && len(candidates) == 0, "Windows overlong entry with a cut step reached the candidate source")
	})
	t.Run("last_accepted", func(t *testing.T) {
		r, profile, pg := drillPublishWindowsBoundFixture(t, 225)
		drillAssert(t, drillPublishPathUnits(pg) == 225 && drillPublishPathUnits(filepath.Join(profile, drillLaunchPending)) < 260,
			"last-accepted fixture did not isolate the 225-unit PGDATA path")
		var candidates []*drillCountingListener
		h, err := drillPublishPrepare(r.ctx, t, r, r.lock, drillPublishTestSource(r.ctx, t, &candidates))
		drillAssert(t, err == nil && h != nil && h.state != nil && h.guard != nil && len(candidates) == 1,
			"Windows entry did not publish at the last accepted PGDATA path")
		drillAssert(t, h.guard.listener == candidates[0] && candidates[0].closes == 0,
			"Windows boundary handoff did not hold its selected candidate")
		info, err := h.state.drill.Stat(drillLaunchConfig)
		drillAssert(t, err == nil && info.Mode().IsRegular(), "Windows boundary entry did not publish the final file")
		record := h.state.recordFile
		drillAssert(t, h.close() == nil && candidates[0].closes == 1,
			"Windows boundary handoff did not close its selected candidate once")
		drillAssert(t, errors.Is(record.Close(), os.ErrClosed), "Windows boundary handoff kept its retained record open")
		t.Log("Windows last-accepted PGDATA entry passed")
	})
}
