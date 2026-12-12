package localcell

import (
	"os"
	"path/filepath"
	"testing"
)

func testDrillLaunchWindowsPaths(*testing.T) {}

func TestDrillLaunchAdmissionPaths(t *testing.T) {
	for _, row := range []string{"relative", "wrong_pgdata", "symlink_root"} {
		t.Run(row, func(t *testing.T) {
			f := newDrillProcessFixture(t)
			root := f.r.c.cfg.Root
			pg := f.r.c.path("recovery", drillSequenceID, drillReserveClone, "pg")
			switch row {
			case "relative":
				root = filepath.Base(root)
			case "wrong_pgdata":
				pg = t.TempDir()
			case "symlink_root":
				alias := filepath.Join(t.TempDir(), "alias")
				drillAssert(t, os.Symlink(root, alias) == nil, "could not plant path alias")
				info, err := os.Lstat(alias)
				target, readErr := os.Readlink(alias)
				drillAssert(t, err == nil && info.Mode()&os.ModeSymlink != 0 && readErr == nil && target == root,
					"path fixture did not link to the intended root")
				pg = filepath.Join(alias, "recovery", drillSequenceID, drillReserveClone, "pg")
			}
			held, err := drillPlatformProcessPath(t.Context(), root, pg, f.h.state.clone)
			_ = held.Close()
			drillAssert(t, held == nil && err == (drillStartupError{reason: "profile_rebound"}), "process path refusal differed for "+row)
		})
	}
}
