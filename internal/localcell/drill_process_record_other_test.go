//go:build !linux && !windows

package localcell

import "testing"

func testDrillProcessPublication(*testing.T, drillLaunchEvidence, drillLaunchEvidence) {}
