//go:build !linux && !darwin

package trust

import "testing"

func holdTestLock(t *testing.T, _ string) func() {
	t.Helper()
	t.Error("unexpected installation lock on unsupported platform")
	return func() {}
}
