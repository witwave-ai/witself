//go:build !linux

package hostentry

import "testing"

func TestPrepareUnsupported(t *testing.T) {
	if err := Prepare(t.Context(), t.TempDir(), "lc_abcdefghijklmnop"); err == nil || err.Error() != "localcell: managed service host is unsupported" {
		t.Fatal("unsupported platform did not refuse preparation")
	}
}
