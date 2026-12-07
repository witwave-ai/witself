package localcell

import (
	"os"
	"strings"
	"testing"
)

func testDrillStartupNativeNames(t *testing.T) {
	testDrillStartupPIDAliases(t, []string{"postmaster.pid.", "postmaster.pid "})
	testDrillStartupTransitionAliases(t, []string{"transition.json.", "transition.json "})
	testDrillStartupPrivacy(t)
	testDrillStartupCanonicalNeighbors(t)
}

func drillStartupHandleCount(t *testing.T, c *Cell) int {
	t.Helper()
	return drillStartupHandles(t, c)
}

func testDrillStartupPrivacy(t *testing.T) {
	for _, row := range []struct {
		name, dir, reason, boundary, failure string
		mode                                 os.FileMode
		cuts                                 int
	}{
		{"live_root_mode", ".", "source_intent", "drillSourceIntent", "startup accepted a live root with mode 0755", 0o755, 0},
		{"live_pg_mode", "pg", "source_not_cold", "drillSourceCold", "startup accepted live PGDATA with mode 0750", 0o750, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _ := drillStartupFixture(t, nil, nil)
			drillAssert(t, os.Chmod(r.c.path(row.dir), row.mode) == nil, "startup fixture could not widen directory permissions")
			before := checkpointTreeState(t, r.c)
			cuts := 0
			prefix := "drillCopyContextResult|(*Cell)." + row.boundary + "|"
			ctx := drillStartupProbe{r.ctx, func(stack string) {
				if strings.HasPrefix(stack, prefix) {
					cuts++
				}
			}}
			s, err := drillStartupAdmit(ctx, r, r.lock)
			drillStartupResult(t, s, err, row.reason, row.failure)
			drillAssert(t, cuts == row.cuts, row.failure)
			checkpointUnchanged(t, r.c, before)
		})
	}
}

func testDrillStartupCanonicalNeighbors(t *testing.T) {
	for _, row := range []struct {
		name string
		dir  bool
	}{
		{"Service", true},
		{"service.", true},
		{"service ", true},
		{"service/Descriptor.json", false},
		{"service/descriptor.json.", false},
		{"service/descriptor.json ", false},
	} {
		t.Run("canonical_neighbor/"+row.name, func(t *testing.T) {
			r, _ := drillStartupFixture(t, nil, nil)
			drillStartupStoppedService(t, r)
			if row.dir {
				drillAssert(t, makePrivateDir(r.c.path(row.name)) == nil, "startup fixture could not create a separate service alias")
			} else {
				f, err := os.OpenFile(r.c.path(row.name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
				drillAssert(t, err == nil && f.Close() == nil, "startup fixture could not create a separate descriptor alias")
			}
			before := checkpointTreeState(t, r.c)
			walked := false
			r.c.observeRootWalk = func(bool) { walked = true }
			s, err := drillStartupAdmit(r.ctx, r, r.lock)
			failure := "startup intent listing did not refuse canonical neighbor " + row.name + " before walking"
			drillStartupResult(t, s, err, "source_intent", failure)
			drillAssert(t, !walked, failure)
			checkpointUnchanged(t, r.c, before)
		})
	}
}
