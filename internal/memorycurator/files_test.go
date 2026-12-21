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

func TestAutoDirectorySyncErrorsForPlatform(t *testing.T) {
	original := syncOpenedDirectory
	t.Cleanup(func() { syncOpenedDirectory = original })
	dir := t.TempDir()
	for _, failure := range []error{os.ErrNotExist, os.ErrPermission} {
		injected := &os.PathError{Op: "sync", Path: dir, Err: failure}
		syncOpenedDirectory = func(*os.File) error { return injected }
		for _, platform := range []string{"darwin", "linux"} {
			if err := flushDirectory(platform, dir, true); !errors.Is(err, injected) {
				t.Errorf("%s lost directory sync error %v, got %v", platform, failure, err)
			}
		}
		if err := flushDirectory("windows", dir, true); err != nil {
			t.Errorf("Windows attempted directory sync: %v", err)
		}
	}
}

func TestAutoEnableRollsBackMissingAtDirectorySync(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows skips directory sync")
	}
	store, _ := newAutoTestStore(t)
	enableAutoTestStore(t, store, nil)
	if err := store.Disable(); err != nil {
		t.Fatal(err)
	}
	config, _ := readOptionalAutoTestFile(t, store.configPath())
	status, _ := readOptionalAutoTestFile(t, store.statusPath())
	original := syncOpenedDirectory
	t.Cleanup(func() { syncOpenedDirectory = original })
	injected := &os.PathError{Op: "sync", Path: store.Root, Err: os.ErrNotExist}
	// Fail only the directory flush after the final config rename. Both
	// rollback writes must still be able to flush normally.
	store.BeforeWrite = func(path string) error {
		if path == store.configPath() {
			syncOpenedDirectory = func(*os.File) error {
				syncOpenedDirectory = original
				return injected
			}
		}
		return nil
	}
	if _, err := store.Enable(validAutoSettings(store)); !errors.Is(err, injected) {
		t.Errorf("Enable lost final directory sync error: %v", err)
	}
	assertOptionalAutoTestFile(t, store.configPath(), config, true)
	assertOptionalAutoTestFile(t, store.statusPath(), status, true)
}

func TestCuratorFileModesForPlatform(t *testing.T) {
	for _, platform := range []string{"darwin", "linux", "windows"} {
		for _, mode := range []os.FileMode{0o444, 0o666, 0o400, 0o600} {
			if fileModeMatchesPlatform(platform, mode, 0o600) != (platform == "windows" || mode == 0o600) {
				t.Errorf("%s prompt permissions incorrectly classified %#o", platform, mode)
			}
		}
	}
}

func curatorTestSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("Windows symlink fixture unavailable: %v", err)
		}
		t.Fatal(err)
	}
}

func TestAutoStateRejectsFinalSymlink(t *testing.T) {
	store, _ := newAutoTestStore(t)
	enableAutoTestStore(t, store, nil)
	path := store.configPath()
	target := path + ".regular"
	if err := os.Rename(path, target); err != nil {
		t.Fatal(err)
	}
	curatorTestSymlink(t, target, path)
	if _, err := snapshotAutoFile(path); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Errorf("snapshot accepted a linked policy or treated it as missing: %v", err)
	}
	if _, err := store.LoadConfig(); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Errorf("LoadConfig accepted a linked policy or treated it as missing: %v", err)
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if _, err := snapshotAutoFile(path); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Errorf("snapshot treated a dangling link as missing: %v", err)
	}
}

func TestCuratorReadRejectsChangedIdentity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := lstatCuratorFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readPrivateFile(path, "curator state", before); err == nil {
		t.Fatal("read a replacement file under the original identity")
	}
}
