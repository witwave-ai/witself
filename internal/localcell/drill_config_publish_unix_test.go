//go:build linux && !windows

package localcell

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testDrillPublishBeforeCreatePlatform(t *testing.T) {
	t.Run("long_profile_off_windows", func(t *testing.T) {
		parent := filepath.Join(t.TempDir(), strings.Repeat("p", 120))
		cell := filepath.Join(parent, strings.Repeat("c", 160))
		r, root := drillPublishFixtureAt(t, func(c *Cell) {
			drillAssert(t, privateDir(parent, true) == nil, "long profile fixture could not create its parent")
			drillPublishMoveCell(t, c, cell)
		})
		profile := filepath.Join(r.c.recoveryDir(), drillSequenceID)
		pg := filepath.Join(profile, drillReserveClone, "pg")
		drillAssert(t, drillPublishPathUnits(filepath.Join(profile, drillLaunchPending)) >= 260 &&
			!drillProfilePathsFit(profile, pg), "long profile fixture fits the Windows bounds")

		var candidates []*drillCountingListener
		h, err := drillPublishPrepare(r.ctx, t, r, r.lock, drillPublishTestSource(r.ctx, t, &candidates))
		drillAssert(t, err == nil && h != nil && h.state != nil && h.guard != nil && len(candidates) == 1,
			"long Unix profile did not publish a live handoff")
		drillAssert(t, h.guard.listener == candidates[0] && candidates[0].closes == 0,
			"long Unix profile handoff did not retain the candidate")
		info, err := root.Stat(drillLaunchConfig)
		drillAssert(t, err == nil && info.Mode().IsRegular(), "long Unix profile did not publish the final file")
		drillAssert(t, h.close() == nil, "long Unix profile handoff did not close")
	})
}

func testDrillPublishStagedReopenPlatform(t *testing.T) {
	t.Run("staged", func(t *testing.T) {
		r, root := drillPublishFixture(t)
		s := drillPublishAdmitted(t, r)
		var writer *os.File
		proofs, reopens := 0, 0
		makeWriteOnly := func() {
			drillAssert(t, writer.Chmod(0o200) == nil, "staged reopen fixture could not remove read access")
			f, err := root.Open(drillLaunchHBA)
			if f != nil {
				_ = f.Close()
			}
			drillAssert(t, errors.Is(err, os.ErrPermission), "staged reopen fixture still allowed a read-only open")
		}
		drillConfigSync = func(f *os.File) error {
			if err := f.Sync(); err != nil {
				return err
			}
			writer = f
			makeWriteOnly()
			// Both opens need read access. Restore it for the first proof,
			// then reapply the sync seam's fault at the second open.
			drillAssert(t, !drillCopySameName(r.ctx, root, drillLaunchHBA, writer),
				"staged reopen fixture did not observe the first proof's read requirement")
			return nil
		}
		ctx := drillStartupProbe{r.ctx, func(stack string) {
			switch {
			case strings.HasPrefix(stack, "drillCopyOpen|drillCopySameName|(*Cell).stageDrillConfig|"):
				proofs++
				drillAssert(t, writer != nil && writer.Chmod(0o600) == nil, "staged reopen fixture could not allow the first name proof")
			case strings.HasPrefix(stack, "drillCopyOpen|(*Cell).stageDrillConfig|"):
				reopens++
				drillAssert(t, proofs == 1, "staged reopen fixture reached its second open without the first proof")
				makeWriteOnly()
			}
		}}
		staged, err := r.c.stageDrillConfig(ctx, s, drillLaunchHBA, []byte("staged proof bytes"))
		if staged != nil {
			_ = staged.Close()
		}
		drillAssert(t, proofs == 1 && reopens == 1, "staged reopen fixture did not reach both opens exactly once")
		assertDrillRefusal(t, err, "profile_rebound", "unreadable staged reopen did not report a rebound")
		drillAssert(t, staged == nil, "unreadable staged reopen returned the writer")
	})
}
