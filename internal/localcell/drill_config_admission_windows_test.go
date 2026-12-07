package localcell

import (
	"os"
	"slices"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func init() { drillStartupWindowsRows = testDrillStartupWindows }

func testDrillStartupNativeNames(*testing.T) {}

func drillStartupHandleCount(t *testing.T, _ *Cell) int {
	t.Helper()
	var count uint32
	err := windows.NtQueryInformationProcess(windows.CurrentProcess(), windows.ProcessHandleCount,
		unsafe.Pointer(&count), uint32(unsafe.Sizeof(count)), nil)
	drillAssert(t, err == nil && count > 0, "startup fixture could not count open handles")
	return int(count)
}

func testDrillStartupWindows(t *testing.T) {
	t.Run("windows_alias", func(t *testing.T) {
		r, _ := drillStartupFixture(t, func(c *Cell) { checkpointWrite(t, c, "pg/POSTGRESQL.AUTO.CONF", startupKept) }, nil)
		before := checkpointTreeState(t, r.c)
		s, err := drillStartupAdmit(r.ctx, r, r.lock)
		drillStartupResult(t, s, err, "startup_alias", "startup accepted the NTFS config alias")
		checkpointUnchanged(t, r.c, before)
		t.Log("drill-windows canonical startup names passed")
	})
	t.Run("windows_trailing", func(t *testing.T) {
		r, _ := drillStartupFixture(t, nil, nil)
		drillStartupService(t, r, true)
		name := r.c.path("service", "transition.json")
		alias := `\\?\` + name + "."
		before := checkpointTreeState(t, r.c)
		drillAssert(t, os.Rename(name, alias) == nil, "startup fixture could not plant the NTFS trailing alias")
		t.Cleanup(func() { _ = os.Remove(alias) })
		names, err := os.ReadDir(r.c.path("service"))
		drillAssert(t, err == nil && slices.ContainsFunc(names, func(e os.DirEntry) bool { return e.Name() == "transition.json." }), "startup fixture did not preserve the NTFS trailing character")
		entered := false
		r.c.observeRootWalk = func(bool) { entered = true }
		s, err := drillStartupAdmit(r.ctx, r, r.lock)
		drillAssert(t, !entered, "startup inspected a descriptor through the NTFS transition alias")
		drillStartupResult(t, s, err, "source_intent", "startup accepted the NTFS transition alias")
		drillAssert(t, os.Rename(alias, name) == nil, "startup lost the NTFS transition alias")
		checkpointUnchanged(t, r.c, before)
		t.Log("drill-windows trailing startup name refusal passed")
	})
	t.Run("windows_reparse", func(t *testing.T) {
		r, _ := drillStartupFixture(t, nil, nil)
		name := r.c.path("recovery", drillSequenceID, drillReserveClone, "pg", "pg_notify")
		drillAssert(t, os.Remove(name) == nil, "startup fixture could not clear the junction name")
		createTestJunction(t, name, testPrivateRoot(t))
		before := checkpointTreeState(t, r.c)
		entered := false
		ctx := drillStartupProbe{r.ctx, func(stack string) { entered = entered || strings.Contains(stack, "drillCopyCheckAllocation|") }}
		s, err := drillStartupAdmit(ctx, r, r.lock)
		drillStartupClose(t, s)
		// The whole recovery tree is validated before the clone is looked at:
		// a junction below it is refused at that boundary, not as a clone shape.
		drillAssert(t, !entered, "startup reached the allocation proof behind an NTFS clone junction")
		drillAssert(t, s == nil, "startup returned a state for a clone that holds an NTFS junction")
		drillAssert(t, err == (drillCopyError{reason: "boundary_refused"}), "startup did not refuse the NTFS clone junction at the recovery boundary")
		checkpointUnchanged(t, r.c, before)
		t.Log("drill-windows startup tree reparse refusal passed")
	})
}
