//go:build !linux || !amd64

package install

import "testing"

func TestUnsupported(t *testing.T) {
	got, err := Install(t.Context(), Request{})
	if got != (Result{}) || err == nil || err.Error() != "unsupported" {
		t.Fatal("unsupported platform accepted installation")
	}
}
