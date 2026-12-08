//go:build !linux && !windows

package localcell

import "testing"

func testDrillPublish(t *testing.T) {
	t.Run("footprint", func(t *testing.T) { t.Run("path_helper", testDrillPublishPathHelper) })
	t.Run("publish_unsupported", func(t *testing.T) {
		var c *Cell
		h, err := c.prepareDrillStartupLocked(t.Context(), nil, "", "", "", 0)
		drillAssert(t, h == nil && err == (drillStartupError{reason: "unsupported_fs"}), "unavailable publication touched the receiver")
	})
}
