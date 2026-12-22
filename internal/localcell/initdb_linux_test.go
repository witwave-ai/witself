package localcell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The script publishes its own group only after its children are ready.
func startInitDBScript(t *testing.T, c *Cell, script string) (int, int, context.CancelFunc, <-chan error) {
	t.Helper()
	c.cfg.Binaries.PostgresDir = c.cfg.Root
	if err := os.WriteFile(c.path("initdb"), []byte("#!/bin/sh\n"+script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- c.pgCommand(ctx, "initdb") }()
	timer := time.NewTimer(5 * c.cfg.Timeout)
	defer timer.Stop()
	for {
		data, _ := os.ReadFile(c.path("ready"))
		var group, child int
		if n, _ := fmt.Sscanf(string(data), "%d %d", &group, &child); n == 2 && strings.HasSuffix(string(data), "\n") && group > 1 {
			if pgid, err := syscall.Getpgid(group); err != nil || pgid != group {
				cancel()
				t.Fatal("initdb has no private group")
			}
			return group, child, cancel, done
		}
		select {
		case err := <-done:
			cancel()
			t.Fatalf("initdb exited before ready: %v", err)
		case <-timer.C:
			cancel()
			t.Fatal("initdb did not become ready")
		case <-time.After(time.Millisecond):
		}
	}
}

func TestInitDBReapedAtCancel(t *testing.T) {
	c, _ := unitCell(t)
	// Once exec has selected cancellation, let the command exit normally.
	// Wait reaps it before the group kill and joins Cancel before returning.
	c.beforeInitDBKill = func(pid int) {
		if err := os.WriteFile(c.path("finish"), nil, 0600); err != nil {
			t.Error(err)
			return
		}
		deadline := time.Now().Add(5 * c.cfg.Timeout)
		for !errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH) {
			if time.Now().After(deadline) {
				t.Error("initdb was not reaped")
				return
			}
			time.Sleep(time.Millisecond)
		}
	}
	_, _, cancel, done := startInitDBScript(t, c, `echo "$$ 0" > ready
while [ ! -f finish ]; do /bin/sleep 0.01; done
exit 0
`)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("cancellation overrode successful exit: %v", err)
	}
}

func TestInitDBGroupDrains(t *testing.T) {
	// Adopt only this script's orphan, in an isolated process. Hold it
	// unreaped so even a fast system reaper cannot hide a missing wait.
	if os.Args[len(os.Args)-1] != "initdb-subreaper" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestInitDBGroupDrains$", "--", "initdb-subreaper")
		cmd.Env = []string{}
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	c, _ := unitCell(t)
	group, pid, cancel, done := startInitDBScript(t, c, `trap '' TERM HUP PIPE
/bin/sleep 60 &
echo "$$ $!" > ready
wait
`)
	defer cancel()
	if pgid, err := syscall.Getpgid(pid); pid <= 1 || err != nil || pgid != group {
		t.Fatal("background child outside initdb group")
	}
	child, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = child.Kill()
		_, _ = child.Wait()
	}()
	cancel()
	select {
	case err := <-done:
		t.Fatalf("returned before the group drained: %v", err)
	case <-time.After(c.initdbGroupWait / 20):
	}
	if _, alive, err := processIdentity(pid); err != nil || alive {
		t.Fatal("background child survived cancellation")
	}
	if _, err := child.Wait(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != fixedCause("PostgreSQL command cancelled") {
		t.Fatalf("unexpected initdb result: %v", err)
	}
	if !errors.Is(syscall.Kill(-group, 0), syscall.ESRCH) {
		t.Fatal("initdb group still present after pgCommand")
	}
}

func TestInitDBGroupTimeout(t *testing.T) {
	c, _ := unitCell(t)
	if c.initdbGroupWait <= 0 {
		t.Fatal("initdb group wait disabled")
	}
	c.initdbGroupWait /= 20
	group, _, cancel, done := startInitDBScript(t, c, `echo "$$ 0" > ready
exec /bin/sleep 60
`)
	defer cancel()
	// This test owns the second process, so the group cannot disappear
	// until the test reaps it, even after both members receive SIGKILL.
	member := exec.Command("/bin/sleep", "60")
	member.Env = []string{}
	member.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: group}
	if err := member.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = member.Process.Kill(); _ = member.Wait() }()
	start := time.Now()
	cancel()
	select {
	case err := <-done:
		if err != fixedCause("initdb process group did not exit") {
			t.Fatalf("lost process group failure: %v", err)
		}
		if time.Since(start) < c.initdbGroupWait {
			t.Fatal("gave up before group deadline")
		}
	case <-time.After(10 * c.initdbGroupWait):
		t.Fatal("group wait exceeded its bound")
	}
}
