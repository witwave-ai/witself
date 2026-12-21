package legacyrunnercleanup

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCleanupMarkerModeForPlatform(t *testing.T) {
	for _, platform := range []string{"darwin", "linux", "windows"} {
		for _, test := range []struct {
			mode, wantType os.FileMode
			unix, windows  bool
		}{
			{0o600, 0, true, true},
			{0o666, 0, false, true},
			{0o444, 0, false, true},
			{os.ModeDir | 0o700, os.ModeDir, true, true},
			{os.ModeDir | 0o777, os.ModeDir, false, true},
			{os.ModeDir | 0o555, os.ModeDir, false, true},
			{os.ModeDir | 0o700, 0, false, false},
			{0o600, os.ModeDir, false, false},
			{os.ModeSymlink | 0o600, 0, false, false},
			{os.ModeSymlink | 0o700, os.ModeDir, false, false},
		} {
			want := test.unix
			if platform == "windows" {
				want = test.windows
			}
			if markerModeMatches(platform, test.mode, test.wantType) != want {
				t.Errorf("%s marker mode %v for type %v, want accepted=%t", platform, test.mode, test.wantType, want)
			}
		}
	}
}

func TestCleanupCompletionMarkerRejectsLinks(t *testing.T) {
	for _, name := range []string{"marker", "directory"} {
		t.Run(name, func(t *testing.T) {
			cleaner := testCleaner(t, runtime.GOOS)
			if err := cleaner.MarkCompleted(); err != nil {
				t.Fatal(err)
			}
			path := cleaner.completionMarkerPath()
			if name == "directory" {
				path = filepath.Dir(path)
			}
			target := path + ".original"
			if err := os.Rename(path, target); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				if runtime.GOOS == "windows" {
					t.Skipf("Windows symlink fixture unavailable: %v", err)
				}
				t.Fatal(err)
			}
			if complete, err := cleaner.Completed(); complete || err == nil {
				t.Fatal("accepted a linked cleanup marker")
			}
			if err := cleaner.MarkCompleted(); err == nil {
				t.Fatal("recorded completion through a link")
			}
		})
	}
}

func TestCleanupCompletionMarkerRequiresExactContent(t *testing.T) {
	cleaner := testCleaner(t, runtime.GOOS)
	if err := cleaner.MarkCompleted(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cleaner.completionMarkerPath(), []byte("completed\nextra"), 0o600); err != nil {
		t.Fatal(err)
	}
	if complete, err := cleaner.Completed(); complete || err == nil {
		t.Fatal("accepted unexpected marker contents")
	}
}

func TestCleanupCompletionMarkerRejectsChangedIdentity(t *testing.T) {
	cleaner := testCleaner(t, runtime.GOOS)
	if err := cleaner.MarkCompleted(); err != nil {
		t.Fatal(err)
	}
	path := cleaner.completionMarkerPath()
	before, err := lstatMarkerFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("completed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if complete, err := readCompletionMarker(path, before); complete || err == nil || !strings.Contains(err.Error(), "changed while opening") {
		t.Fatalf("replacement marker returned complete=%t, err=%v", complete, err)
	}
}
