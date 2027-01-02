package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestLocalHomeOtherVolume(t *testing.T) {
	f := liSetup(t)
	// A bare volume root needs no filesystem lookup on the other drive.
	root := `Z:\`
	if strings.EqualFold(filepath.VolumeName(root), filepath.VolumeName(f.home)) {
		root = `Y:\`
	}
	if inside, err := localHomeInsideInstallation(root); err != nil || inside {
		t.Fatal("a home on a different volume must be allowed")
	}
}

// Most folders with a long name also have a short one, such as RUNNER~1. Either
// path can come with it.
func TestLocalInstallNestedHomeShortName(t *testing.T) {
	for _, spelled := range []string{"root", "home"} {
		for _, state := range []string{"missing", "existing"} {
			t.Run(spelled+"/"+state, func(t *testing.T) {
				f := liSetup(t)
				long, err := filepath.EvalSymlinks(f.parent)
				liMust(t, err)
				path, err := windows.UTF16PtrFromString(long)
				liMust(t, err)
				name := make([]uint16, windows.MAX_LONG_PATH)
				n, err := windows.GetShortPathName(path, &name[0], uint32(len(name)))
				liMust(t, err)
				short := windows.UTF16ToString(name[:n])
				if strings.EqualFold(short, long) {
					t.Skip("this drive makes no short names")
				}
				root, home := short, long
				if spelled == "home" {
					root, home = long, short
				}
				f.root = filepath.Join(root, "cell")
				home = filepath.Join(home, "cell", "home", ".witself")
				if state == "existing" {
					liMust(t, os.MkdirAll(home, 0700))
				}
				t.Setenv("WITSELF_HOME", home)
				liCheckHomeRefusal(t, f, localCellReceipt{
					Operation: "install", Outcome: "failed", Reason: "foreign_content", Message: liInsideMessage,
				})
			})
		}
	}
}
