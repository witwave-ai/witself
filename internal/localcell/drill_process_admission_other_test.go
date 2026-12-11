//go:build !linux && !windows

package localcell

import "testing"

func TestDrillLaunchAdmission(t *testing.T) {
	// A supported build can reach the handoff checks. This build refuses even
	// the zero inputs, both through the native stub and through the entry.
	t.Run("unsupported", func(t *testing.T) {
		want := drillStartupError{reason: "unsupported_fs"}
		held, err := drillPlatformProcessPath(t.Context(), "", "", nil)
		drillAssert(t, held == nil && err == want, "unsupported process path crossed the platform gate")

		var cell *Cell
		plan, err := cell.admitDrillProcess(nil, nil, drillStartEvidence{})
		drillAssert(t, plan == nil && err == want, "unsupported process admission crossed the platform gate")
	})
}
