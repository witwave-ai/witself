package memorycurator

import (
	"os"
	"syscall"
	"testing"
)

type curatorWindowsFileInfo struct {
	os.FileInfo
	attrs *syscall.Win32FileAttributeData
}

func (i curatorWindowsFileInfo) Sys() any { return i.attrs }

func TestCuratorRejectsRegularModeReparsePoint(t *testing.T) {
	file, err := os.CreateTemp(t.TempDir(), "regular")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if !regularCuratorFile(info) {
		t.Fatal("rejected ordinary file")
	}
	if regularCuratorFile(curatorWindowsFileInfo{info, &syscall.Win32FileAttributeData{FileAttributes: syscall.FILE_ATTRIBUTE_REPARSE_POINT}}) {
		t.Fatal("accepted regular-mode reparse point")
	}
}
