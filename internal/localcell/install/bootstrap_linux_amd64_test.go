package install

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Find only descendants of this fixture's initdb. Depending on the shell,
// postgres can be its direct child or a child of the shell.
func bootstrapChild(parent int) int {
	children, _ := os.ReadFile(fmt.Sprintf("/proc/%d/task/%d/children", parent, parent))
	for _, field := range strings.Fields(string(children)) {
		pid, err := strconv.Atoi(field)
		if err != nil || pid <= 1 {
			continue
		}
		args, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if bytes.Contains(args, []byte("\x00--boot\x00")) {
			return pid
		}
		if child := bootstrapChild(pid); child != 0 {
			return child
		}
	}
	return 0
}

func testSuspendedBootstrap(t *testing.T, r Request) {
	var leader, child int
	pidFile := filepath.Join(r.Root, "pg", "postmaster.pid")
	ownsLock := func(pid int) bool {
		data, err := os.ReadFile(pidFile)
		return err == nil && bytes.HasPrefix(data, fmt.Appendf(nil, "-%d\n", pid))
	}
	attachObserver(func(step string) error {
		if text, ok := strings.CutPrefix(step, "initdb_pid "); ok && leader == 0 {
			var err error
			leader, err = strconv.Atoi(text)
			removeMust(t, err)
			pgid, err := syscall.Getpgid(leader)
			if err != nil || pgid != leader {
				t.Error("initdb has no private process group")
				return nil
			}
			// Let the install's own deadline, rather than a test timer,
			// end the suspended bootstrap.
			for {
				child = bootstrapChild(leader)
				if child != 0 && ownsLock(child) {
					if group, err := syscall.Getpgid(child); err != nil || group != leader {
						t.Fatal("bootstrap outside initdb group")
					}
					removeMust(t, syscall.Kill(child, syscall.SIGSTOP))
					break
				}
				if _, alive := removeChildIdentity(t, leader); !alive {
					t.Fatal("missed bootstrap")
				}
				time.Sleep(time.Millisecond)
			}
		}
		return nil
	}, checkOwnerRows)
	result, err := Install(t.Context(), r)
	if child == 0 {
		t.Fatal("bootstrap was not suspended")
	}
	if !errors.Is(syscall.Kill(-leader, 0), syscall.ESRCH) {
		_ = syscall.Kill(-leader, syscall.SIGKILL)
		t.Fatal("installation returned with an initdb group member")
	}
	requireRefusal(t, result, err, Failed, "")
	if !ownsLock(child) {
		t.Fatal("suspended bootstrap did not leave its standalone lock file")
	}
	s, err := Status(t.Context(), r.Root)
	if err != nil || s.State != "unfinished" {
		t.Fatal("bootstrap deadline lost unfinished installation")
	}
	removeGone(t, RemoveRequest{Root: r.Root, InstallationID: s.InstallationID}, "")
	next, err := Install(t.Context(), r)
	removeMust(t, err)
	s, err = Status(t.Context(), r.Root)
	if err != nil || s.State != "stopped" || s.InstallationID != next.InstallationID {
		t.Fatal("new installation did not complete")
	}
	removeGone(t, RemoveRequest{Root: r.Root, InstallationID: s.InstallationID}, s.AccountID)
}
