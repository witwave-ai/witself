package localcell

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func drillProcessReaderHeld(t *testing.T, root *os.Root) (held, observable bool) {
	t.Helper()
	const descriptors = "/proc/self/fd"
	entries, err := os.ReadDir(descriptors)
	if err != nil {
		fmt.Fprintf(os.Stderr, "NOT RUN %s: no process descriptor inventory\n", t.Name())
		return false, false
	}
	info, err := root.Stat(drillRootRecordName)
	drillAssert(t, err == nil, "reader cleanup fixture could not identify the live record")
	for _, entry := range entries {
		other, err := os.Stat(filepath.Join(descriptors, entry.Name()))
		if err == nil && os.SameFile(info, other) {
			return true, true
		}
	}
	return false, true
}
