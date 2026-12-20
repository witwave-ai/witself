//go:build !linux

package install

import "testing"

func TestStatus(t *testing.T) {
	if result, err := Status(t.Context(), t.TempDir()); err != StatusUnsupported || result != (StatusResult{}) || err.Error() != "status: unsupported" {
		t.Fatal("expected unsupported")
	}
}
