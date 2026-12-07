//go:build !linux && !windows

package localcell

import (
	"context"
	"testing"
)

func testDrillCopyRefusesVerified(*testing.T) {}
func testDrillStartupLocks(*testing.T)        {}
func testDrillStartupContexts(*testing.T)     {}
func testDrillStartupConfigs(*testing.T)      {}
func testDrillStartupSources(*testing.T)      {}

func testDrillStartupRecord(*testing.T)    {}
func testDrillStartupClone(*testing.T)     {}
func testDrillStartupFootprint(*testing.T) {}

func testDrillStartupPolicyFiles(*testing.T)     {}
func testDrillStartupServiceMetadata(*testing.T) {}
func testDrillStartupListings(*testing.T)        {}
func testDrillStartupPortBoundaries(*testing.T)  {}
func testDrillStartupConfigSizes(*testing.T)     {}
func testDrillStartupFinalRecord(*testing.T)     {}
func testDrillStartupAdmissionGuards(*testing.T) {}

func TestDrillStartupUnsupported(t *testing.T) {
	var cell *Cell
	state, err := cell.admitDrillLaunchLocked(context.Background(), nil, "", "", "", 0)
	if state != nil || err != (drillStartupError{reason: "unsupported_fs"}) {
		t.Fatal("unsupported startup used the receiver")
	}
	t.Log("drill-unsupported returned before opening the source")
}
