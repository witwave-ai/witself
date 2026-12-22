package main

import (
	"path/filepath"
	"strings"
	"testing"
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
