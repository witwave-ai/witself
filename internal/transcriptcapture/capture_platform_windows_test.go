//go:build windows

package transcriptcapture

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestTrustedWindowsOwnerMatchesCurrentUserAndRootEquivalents(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if !trustedWindowsOwner(user.User.Sid, user.User.Sid) {
		t.Fatal("current token user was not trusted as an owner")
	}
	for _, sidType := range []windows.WELL_KNOWN_SID_TYPE{
		windows.WinLocalSystemSid,
		windows.WinBuiltinAdministratorsSid,
	} {
		sid, err := windows.CreateWellKnownSid(sidType)
		if err != nil {
			t.Fatal(err)
		}
		if !trustedWindowsOwner(sid, user.User.Sid) {
			t.Fatalf("root-equivalent owner SID type %d was not trusted", sidType)
		}
	}
	users, err := windows.CreateWellKnownSid(windows.WinBuiltinUsersSid)
	if err != nil {
		t.Fatal(err)
	}
	if trustedWindowsOwner(users, user.User.Sid) {
		t.Fatal("ordinary local Users group was trusted as an owner")
	}
}

func TestSkippedSessionLockReleaseEndsWhileAReaderStays(t *testing.T) {
	oldWait := skippedSessionLockWait
	skippedSessionLockWait = 25 * time.Millisecond
	t.Cleanup(func() { skippedSessionLockWait = oldWait })

	markerPath := filepath.Join(t.TempDir(), "marker.json")
	release, err := acquireSkippedSessionLock(markerPath)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(markerPath + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan struct{})
	go func() { release(); close(released) }()
	select {
	case <-released:
	case <-time.After(10 * time.Second):
		t.Error("release waits for a reader without an end")
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	<-released
}

// A deleted file can keep its name until its last handle closes. Until then
// Windows answers "access denied" to every use of the name.
func TestSkippedSessionLockWaitsForTheNameOfADeletedLock(t *testing.T) {
	oldWait := skippedSessionLockWait
	t.Cleanup(func() { skippedSessionLockWait = oldWait })

	markerPath := filepath.Join(t.TempDir(), "marker.json")
	name, err := windows.UTF16PtrFromString(markerPath + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	deleted, err := windows.CreateFile(name, windows.DELETE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	remove := byte(1)
	if err := windows.SetFileInformationByHandle(deleted, windows.FileDispositionInfo, &remove, 1); err != nil {
		_ = windows.CloseHandle(deleted)
		t.Fatal(err)
	}

	skippedSessionLockWait = 25 * time.Millisecond
	_, err = acquireSkippedSessionLock(markerPath)
	if err == nil || !strings.Contains(err.Error(), "timed out") || !errors.Is(err, os.ErrPermission) {
		t.Errorf("acquire while the name is taken = %v, want a timeout that names the refusal", err)
	}

	skippedSessionLockWait = 10 * time.Second
	closed := make(chan error, 1)
	time.AfterFunc(100*time.Millisecond, func() { closed <- windows.CloseHandle(deleted) })
	release, err := acquireSkippedSessionLock(markerPath)
	if closeErr := <-closed; closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	release()
}
