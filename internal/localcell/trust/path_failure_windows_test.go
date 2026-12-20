package trust

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestPathFailureWindows(t *testing.T) {
	dir := t.TempDir()
	_, missing := os.Lstat(filepath.Join(dir, "missing"))
	_, parent := os.Lstat(filepath.Join(dir, "missing", "child"))
	if !errors.Is(missing, os.ErrNotExist) || !errors.Is(parent, os.ErrNotExist) {
		t.Fatal("expected missing leaf and missing path")
	}
	for _, code := range []error{missing, parent, windows.ERROR_ACCESS_DENIED,
		windows.ERROR_DIRECTORY, windows.ERROR_STOPPED_ON_SYMLINK, windows.ERROR_CANT_RESOLVE_FILENAME} {
		if pathFailure(&os.PathError{Err: code}, ExtractEntryType, ExtractFilesystem) != ExtractEntryType {
			t.Errorf("content error %v was retryable", code)
		}
	}
	for _, code := range []error{windows.ERROR_TOO_MANY_OPEN_FILES, windows.ERROR_SHARING_VIOLATION, windows.ERROR_READ_FAULT} {
		if pathFailure(&os.PathError{Err: code}, ExtractEntryType, ExtractFilesystem) != ExtractFilesystem {
			t.Errorf("temporary error %v condemned a file", code)
		}
	}
}
