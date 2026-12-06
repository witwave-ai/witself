package localcell

import (
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func drillSequenceBlock(t *testing.T, r *drillReserveRun, name string, writer bool) func() {
	t.Helper()
	pointer, err := windows.UTF16PtrFromString(r.c.path("recovery", drillSequenceID, filepath.FromSlash(name)))
	drillAssert(t, err == nil, "operation cut could not prepare its sharing fixture")
	share := uint32(windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE)
	if writer {
		share = windows.FILE_SHARE_READ | windows.FILE_SHARE_DELETE
	}
	held, err := windows.CreateFile(pointer, windows.GENERIC_READ, share, nil, windows.OPEN_EXISTING, 0, 0)
	drillAssert(t, err == nil, "operation cut could not hold its sharing fixture")
	release := func() {
		if held != windows.InvalidHandle {
			drillAssert(t, windows.CloseHandle(held) == nil, "operation cut could not release its sharing fixture")
			held = windows.InvalidHandle
		}
	}
	t.Cleanup(release)
	return release
}
