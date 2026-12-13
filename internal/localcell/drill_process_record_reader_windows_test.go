package localcell

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func drillProcessReaderHeld(t *testing.T, root *os.Root) (held, observable bool) {
	t.Helper()
	path, err := windows.UTF16PtrFromString(filepath.Join(root.Name(), drillRootRecordName))
	drillAssert(t, err == nil, "reader cleanup fixture could not encode the record name")
	handle, err := windows.CreateFile(path, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		return true, true
	}
	drillAssert(t, err == nil && windows.CloseHandle(handle) == nil, "reader cleanup fixture could not probe the live record")
	return false, true
}
