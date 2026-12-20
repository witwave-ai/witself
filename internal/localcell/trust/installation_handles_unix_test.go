//go:build linux || darwin

package trust

import (
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"testing"
)

func installationOpenDescriptors(t *testing.T) int {
	t.Helper()
	// Both counts include the descriptor that reads the list.
	entries, err := os.ReadDir("/dev/fd")
	requireInstallationPublishFixture(t, err)
	return len(entries)
}

// A dropped file is closed by the garbage collector, which would hide a handle
// that is never closed. Close what earlier tests dropped, then switch it off.
// The setting and the count belong to the process, so no test may run beside.
func withoutInstallationCollection(t *testing.T) {
	t.Helper()
	percent := debug.SetGCPercent(-1)
	t.Cleanup(func() { debug.SetGCPercent(percent) })
	// One goroutine runs the finalizers in order, so the second round ends
	// after every finalizer of the first.
	for range 2 {
		done := make(chan struct{})
		runtime.SetFinalizer(new(*int), func(**int) { close(done) })
		runtime.GC()
		<-done
	}
}

func TestInstallationHandles(t *testing.T) {
	const rounds = 5
	parent := installationParent(t)
	root := installedRoot(t)
	holder, err := openWriterSession(t.Context(), root)
	requireInstallationPublishFixture(t, err)
	t.Cleanup(func() { requireInstallationPublishFixture(t, holder.close()) })
	create := func(name string) {
		requireInstallationPublishFixture(t, CreateInstallation(t.Context(), filepath.Join(parent, name), testInstallationID))
	}
	// The first use of each can open something for the whole process.
	create("first")
	requireWriterRefusal(t, root, ReasonInstallationBusy)
	withoutInstallationCollection(t)

	before := installationOpenDescriptors(t)
	witness, err := os.Open(root)
	requireInstallationPublishFixture(t, err)
	if installationOpenDescriptors(t) != before+1 {
		t.Fatal("the count misses an open handle")
	}
	requireInstallationPublishFixture(t, witness.Close())

	for range rounds {
		requireWriterRefusal(t, root, ReasonInstallationBusy)
	}
	if after := installationOpenDescriptors(t); after != before {
		t.Errorf("%d refused opens left %d handles", rounds, after-before)
	}
	before = installationOpenDescriptors(t)
	for i := range rounds {
		create(strconv.Itoa(i))
	}
	if after := installationOpenDescriptors(t); after != before {
		t.Errorf("%d creations left %d handles", rounds, after-before)
	}
}
