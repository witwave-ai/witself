package main

import (
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"
)

func TestAllocationClosesManifest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "allocation")
	writeExecModule(t, path, "store-runner-allocation v1\nslot 1 fixture_secondary\n")
	manifest, err := os.Stat(path)
	if err != nil {
		t.Fatal("stat allocation manifest", err)
	}
	// A finalizer must not mask a missing close when the parser returns.
	gcPercent := debug.SetGCPercent(-1)
	t.Cleanup(func() { debug.SetGCPercent(gcPercent) })
	if _, err := readAllocation(path, 2); err != nil {
		t.Fatal("read valid allocation manifest", err)
	}
	const descriptors = "/proc/self/fd"
	entries, err := os.ReadDir(descriptors)
	if err != nil {
		t.Fatal("inspect open descriptors", err)
	}
	for _, entry := range entries {
		info, err := os.Stat(filepath.Join(descriptors, entry.Name()))
		if err == nil && os.SameFile(info, manifest) {
			t.Fatal("allocation manifest is still open after parsing")
		}
	}
}
