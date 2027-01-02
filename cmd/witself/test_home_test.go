package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// setTestHome makes home the user's home folder for this test. Windows takes it
// from USERPROFILE, so HOME alone would leave the real profile in use.
func setTestHome(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
}

// linksWork reports whether this login can make symbolic links. On Windows an
// administrator can, and everybody can in developer mode.
func linksWork(t testing.TB) bool {
	t.Helper()
	return runtime.GOOS != "windows" || os.Symlink("missing", filepath.Join(t.TempDir(), "link")) == nil
}

func needLinks(t testing.TB) {
	t.Helper()
	if !linksWork(t) {
		t.Skip("this login cannot make symbolic links")
	}
}
