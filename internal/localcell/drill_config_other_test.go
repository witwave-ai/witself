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

func TestDrillStartupUnsupported(t *testing.T) {
	var cell *Cell
	state, err := cell.admitDrillLaunchLocked(context.Background(), nil, "", "", "", 0)
	if state != nil || err != (drillStartupError{reason: "unsupported_fs"}) {
		t.Fatal("unsupported startup used the receiver")
	}
	t.Log("drill-unsupported returned before opening the source")
}
