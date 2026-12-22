//go:build !windows

package local

import (
	"os"
	"testing"
)

func restrictNeighbourListing(t *testing.T, dir string) func() {
	t.Helper()
	signInCheck(t, os.Chmod(dir, 0300))
	return func() { signInCheck(t, os.Chmod(dir, 0700)) }
}
