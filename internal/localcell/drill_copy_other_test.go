//go:build !linux && !windows

package localcell

import (
	"context"
	"errors"
	"os"
	"testing"
)

func TestDrillCopyOtherPlatform(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	drillAssert(t, err == nil, "unsupported fixture root open failed")
	defer func() { _ = root.Close() }()
	drillAssert(t, !drillCopySupported, "unsupported platform advertised copy support")
	f, err := drillCopyOpen(context.Background(), root, "slot", true)
	if f != nil {
		_ = f.Close()
	}
	drillAssert(t, f == nil, "unsupported adapter returned a writer")
	drillAssert(t, err != nil, "unsupported adapter returned no error")
	var refusal drillStorageError
	drillAssert(t, errors.As(err, &refusal), "unsupported adapter returned an unclassified error")
	switch refusal.reason {
	case "unsupported_fs":
	case "allocation_collision", "allocation_unproved", "allowance_invalid", "boundary_refused",
		"cancelled", "checkpoint_absent", "checkpoint_unverified", "drill_outstanding",
		"identity_invalid", "journal_pending", "path_too_long", "storage_exhausted", "storage_insufficient":
		drillAssert(t, false, "unsupported adapter returned "+refusal.reason)
	default:
		drillAssert(t, false, "unsupported adapter returned an unknown reason")
	}
	drillAssert(t, !drillCopySingleLink(nil), "unsupported adapter reported a single link")
	names, err := drillRootNames(root)
	drillAssert(t, err == nil, "unsupported fixture listing failed")
	drillAssert(t, len(names) == 0, "unsupported adapter wrote a fixture name")
	t.Log("copy refused before writes")
}
