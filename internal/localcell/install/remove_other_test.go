//go:build !linux

package install

import "testing"

func TestRemoveUnsupported(t *testing.T) {
	result, err := Remove(t.Context(), RemoveRequest{})
	if result != (RemoveResult{}) || err != RemoveUnsupported || err.Error() != "remove: unsupported" {
		t.Fatal("expected unsupported platform")
	}
}
