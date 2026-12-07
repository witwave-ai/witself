package localcell

import (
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
	})
}
