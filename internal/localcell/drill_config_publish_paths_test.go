package localcell

import (
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

func drillPublishPathUnits(path string) int {
	return len(utf16.Encode([]rune(path)))
}

func testDrillPublishPathHelper(t *testing.T) {
	t.Run("leaf_bound", func(t *testing.T) {
		const dir = "profile"
		for _, units := range []int{25, 259, 260, 300} {
			name := "𐐀" + strings.Repeat("x", units-drillPublishPathUnits(filepath.Join(dir, "𐐀")))
			drillAssert(t, drillPublishPathUnits(filepath.Join(dir, name)) == units, "leaf bound fixture has the wrong UTF-16 width")
			if drillProfileLeafFits(dir, name) != (units < 260) {
				t.Fatalf("leaf fit disagreed with its UTF-16 bound at %d units", units)
			}
		}
	})
	t.Run("pg_directory_bound", func(t *testing.T) {
		const profile = "profile"
		for _, units := range []int{25, 225, 226, 300} {
			pg := "𐐀" + strings.Repeat("x", units-2)
			drillAssert(t, drillPublishPathUnits(pg) == units &&
				drillPublishPathUnits(filepath.Join(profile, drillLaunchPending)) < 260,
				"PGDATA bound fixture did not isolate the directory width")
			if drillProfilePathsFit(profile, pg) != (units+34 < 260) {
				t.Fatalf("PGDATA fit disagreed with its UTF-16 directory bound at %d units", units)
			}
		}
	})
	t.Run("pending_leaf_decides", func(t *testing.T) {
		const pg = "pg"
		for _, units := range []int{259, 260} {
			profile := strings.Repeat("x", units-drillPublishPathUnits(filepath.Join("x", drillLaunchPending))+1)
			drillAssert(t, drillPublishPathUnits(filepath.Join(profile, drillLaunchPending)) == units &&
				drillPublishPathUnits(filepath.Join(profile, drillLaunchHBA)) < 260 &&
				drillPublishPathUnits(filepath.Join(profile, drillLaunchIdent)) < 260 &&
				drillPublishPathUnits(filepath.Join(profile, drillLaunchConfig)) < 260 &&
				drillPublishPathUnits(pg)+34 < 260, "pending leaf fixture did not isolate its own width")
			if drillProfilePathsFit(profile, pg) != (units < 260) {
				t.Fatalf("profile fit ignored the pending leaf boundary at %d units", units)
			}
		}
	})
}
