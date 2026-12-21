package memorycurator

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestAutoSyncDirectoryForPlatform(t *testing.T) {
	// A missing directory distinguishes a no-op from an attempted open on
	// every host. Only the automation wrapper tolerates a missing directory.
	missing := filepath.Join(t.TempDir(), "missing")
	if err := syncDirectoryForPlatform("windows", missing); err != nil {
		t.Fatalf("Windows directory sync attempted I/O: %v", err)
	}
	for _, platform := range []string{"darwin", "linux"} {
		if err := syncDirectoryForPlatform(platform, missing); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s directory sync lost open error: %v", platform, err)
		}
	}
	if err := syncDirectory(missing); err != nil {
		t.Fatalf("absent automation directory: %v", err)
	}
}

func TestAutoPrivateFileModeForPlatform(t *testing.T) {
	for _, mode := range []os.FileMode{0o666, 0o444} {
		if !privateFileModeForPlatform("windows", mode) {
			t.Errorf("Windows rejected projected mode %#o", mode)
		}
	}
	for _, platform := range []string{"darwin", "linux"} {
		for _, mode := range []os.FileMode{0o640, 0o604, 0o620, 0o601} {
			if privateFileModeForPlatform(platform, mode) {
				t.Errorf("%s accepted non-private mode %#o", platform, mode)
			}
		}
		for _, mode := range []os.FileMode{0o400, 0o600, 0o700} {
			if !privateFileModeForPlatform(platform, mode) {
				t.Errorf("%s rejected owner-only mode %#o", platform, mode)
			}
		}
	}
}

func assertCuratorFileMode(t *testing.T, info os.FileInfo, want os.FileMode) {
	t.Helper()
	got := info.Mode()
	if got.Type() != want.Type() || (runtime.GOOS != "windows" && got.Perm() != want.Perm()) {
		t.Fatalf("%s mode = %v, want %v", info.Name(), got, want)
	}
}
