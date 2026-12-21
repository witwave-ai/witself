package legacyrunnercleanup

import (
	"os"
	"syscall"
	"testing"
)

type markerReparseInfo struct{ os.FileInfo }

func (markerReparseInfo) Sys() any {
	return &syscall.Win32FileAttributeData{FileAttributes: syscall.FILE_ATTRIBUTE_REPARSE_POINT}
}

func TestCleanupMarkerRejectsReparseAttributes(t *testing.T) {
	cleaner := testCleaner(t, "windows")
	if err := cleaner.MarkCompleted(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(cleaner.completionMarkerPath())
	if err != nil {
		t.Fatal(err)
	}
	if plainMarkerEntry(markerReparseInfo{info}) {
		t.Fatal("accepted a regular-mode reparse point")
	}
}
