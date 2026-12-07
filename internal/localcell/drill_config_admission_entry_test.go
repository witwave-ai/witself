package localcell

import "testing"

// A file entry without a size is refused before anything is opened. A
// verified inventory cannot hold one; the read does not rely on that.
func testDrillStartupSizeless(t *testing.T) {
	t.Run("config_size/sizeless", func(t *testing.T) {
		var err error
		panicked := false
		func() {
			defer func() { panicked = recover() != nil }()
			_, err = drillReadStartupFile(t.Context(), nil, checkpointInventoryEntry{Path: "pg/postgresql.conf", Type: "file"})
		}()
		drillAssert(t, !panicked && err == (drillStartupError{reason: "config_unreadable"}), "startup read a file entry without a size")
	})
}
