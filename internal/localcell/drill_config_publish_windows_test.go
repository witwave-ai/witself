package localcell

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestDrillStartupWindowsPrimitives(t *testing.T) {
	t.Run("windows_path_bound", func(t *testing.T) {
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
			dir, root := drillReserveWindowsRoot(t)
			writer := drillCopyFixtureCreate(t, root, drillLaunchPending)
			t.Cleanup(func() { _ = writer.Close() })
			name, err := windows.UTF16PtrFromString(filepath.Join(dir, drillLaunchPending))
			drillAssert(t, err == nil, "Windows publication fixture has an invalid component")
			reader, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
			drillAssert(t, err == nil, "Windows publication fixture could not deny delete sharing")
			moveErr := root.Rename(drillLaunchPending, drillLaunchConfig)
			drillAssert(t, windows.CloseHandle(reader) == nil && moveErr != nil, "Windows publication moved a file with delete sharing denied")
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
		_, err := f.Stat()
		drillAssert(t, errors.Is(err, os.ErrClosed), "Windows publication retained a staged handle after final proof")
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
