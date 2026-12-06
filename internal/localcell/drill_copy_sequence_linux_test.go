package localcell

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func drillSequenceBlock(t *testing.T, r *drillReserveRun, name string, writer bool) func() {
	t.Helper()
	bounded := leaseWait
	bounded.ceiling = 4 * bounded.longest
	drillCopySeam(t, &leaseWait, bounded)
	f, err := os.Open(r.c.path("recovery", drillSequenceID, filepath.FromSlash(name)))
	drillAssert(t, err == nil, "operation cut could not open its lease fixture")
	release := func() { _ = f.Close() }
	t.Cleanup(release)
	kind := unix.F_WRLCK
	if writer {
		kind = unix.F_RDLCK
	}
	_, err = unix.FcntlInt(f.Fd(), unix.F_SETLEASE, kind)
	drillAssert(t, err == nil, "operation cut could not take its fixture lease")
	return release
}
