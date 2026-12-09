//go:build linux || darwin

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const (
	jobPackage = "./internal/jobcontrol"
	jobImport  = "example.com/storefixture/internal/jobcontrol"
)

func TestExecInheritsWorkerGroupAndSession(t *testing.T) {
	const fatal = "routed worker did not inherit the plain worker's process group and session"
	anchor, _ := startJobObserver(t, fatal)
	f := newJobFixture(t, "identity")
	path := filepath.Join(t.TempDir(), "identity")
	f.env = append(f.env, "STORE_FIXTURE_JOB_RECEIPT="+path)
	type identity struct{ group, session int }
	var arms []identity
	for _, arm := range []string{"plain", "routed"} {
		runJobFixture(t, f, arm, anchor)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s worker did not leave a readable identity receipt", arm)
		}
		var id identity
		if _, err := fmt.Sscan(string(data), &id.group, &id.session); err != nil {
			t.Fatalf("%s worker did not report both group and session", arm)
		}
		if id.group != anchor {
			t.Fatalf("%s worker did not inherit the observer's process group", arm)
		}
		if id.session <= 0 {
			t.Fatalf("%s worker did not report a positive session", arm)
		}
		if os.Remove(path) != nil {
			t.Fatalf("%s worker identity receipt could not be cleared", arm)
		}
		arms = append(arms, id)
		checkJobScratch(t, f, arm)
	}
	if arms[0] != arms[1] {
		t.Fatal("routed worker identity differed from plain worker identity")
	}
}

func TestExecWorkerGroupSignalReachesParentGroup(t *testing.T) {
	const fatal = "routed worker's group signal did not reach the observer reached by plain go test"
	anchor, observed := startJobObserver(t, fatal)
	f := newJobFixture(t, "signal")
	f.env = append(f.env, "STORE_FIXTURE_JOB_GROUP="+strconv.Itoa(anchor))
	for i, arm := range []string{"plain", "routed"} {
		runJobFixture(t, f, arm, anchor)
		if !waitForHostile(f2Delay, func() bool {
			data, err := os.ReadFile(observed)
			return err == nil && string(data) == strings.Repeat("signal\n", i+1)
		}) {
			t.Fatalf("%s worker group signal did not produce the expected observer receipt", arm)
		}
		checkJobScratch(t, f, arm)
	}
}

func runJobFixture(t *testing.T, f *processFixture, arm string, anchor int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), processLimit)
	defer cancel()
	cmd := f.command(ctx, arm == "routed", jobPackage, f2TimeoutFlag)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: anchor}
	output, err := cmd.CombinedOutput()
	result := completedProcess(output, err)
	if failure := jobCommandFailure(arm, cmd.Process != nil, result.status, err); failure != "" {
		t.Fatal(failure)
	}
	if !result.packageStatus(0, jobImport) {
		t.Fatalf("%s child go test did not report the fixture package ok", arm)
	}
}

func jobCommandFailure(arm string, started bool, status int, err error) string {
	if err == nil {
		return ""
	}
	if !started {
		message := arm + " child go test failed to start"
		var errno syscall.Errno
		if errors.As(err, &errno) {
			name := unix.ErrnoName(errno)
			if name == "" {
				name = strconv.FormatUint(uint64(errno), 10)
			}
			return message + " (" + name + ")"
		}
		return message
	}
	if exit, ok := err.(*exec.ExitError); ok {
		if wait, ok := exit.Sys().(syscall.WaitStatus); ok && wait.Signaled() {
			name := unix.SignalName(wait.Signal())
			if name == "" {
				name = wait.Signal().String()
			}
			return fmt.Sprintf("%s child go test was terminated by %s", arm, name)
		}
		if status >= 0 {
			return fmt.Sprintf("%s child go test exited with status %d", arm, status)
		}
	}
	return fmt.Sprintf("%s child go test failed while waiting or collecting output", arm)
}

func TestJobCommandFailure(t *testing.T) {
	const outputMarker = "job-diagnostic-output-marker"
	for _, row := range []struct {
		name string
		path string
		args []string
		want string
	}{
		{"start", filepath.Join(t.TempDir(), "absent-executable-marker"), []string{"job-diagnostic-argument-marker"}, "failed to start (ENOENT)"},
		{"exit", "/bin/sh", []string{"-c", `printf '%s\n' "$1"; exit 23`, "fixture", outputMarker}, "exited with status 23"},
		{"signal", "/bin/sh", []string{"-c", `printf '%s\n' "$1"; kill -TERM "$$"`, "fixture", outputMarker}, "was terminated by SIGTERM"},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, arm := range []string{"plain", "routed"} {
				t.Run(arm, func(t *testing.T) {
					cmd := exec.Command(row.path, row.args...)
					cmd.Env = []string{"STORE_FIXTURE_JOB_DIAGNOSTIC=job-diagnostic-environment-marker"}
					output, err := cmd.CombinedOutput()
					result := completedProcess(output, err)
					want := arm + " child go test " + row.want
					if jobCommandFailure(arm, cmd.Process != nil, result.status, err) != want {
						// A regressed diagnostic could include fixture paths or values.
						t.Fatalf("diagnostic did not equal %q", want)
					}
				})
			}
		})
	}
}

func TestJobCommandCanceledBeforeStart(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
	err := cmd.Run()
	if cmd.Process != nil || !errors.Is(err, context.Canceled) {
		t.Fatal("expected cancellation before the child started")
	}
	const want = "plain child go test failed to start"
	if jobCommandFailure("plain", cmd.Process != nil, -1, err) != want {
		t.Fatalf("diagnostic did not equal %q", want)
	}
}

func TestJobCommandStartErrno(t *testing.T) {
	for _, row := range []struct {
		name  string
		errno syscall.Errno
		want  string
	}{
		{"known", syscall.ETXTBSY, "routed child go test failed to start (ETXTBSY)"},
		{"unnamed", syscall.Errno(65535), "routed child go test failed to start (65535)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := fmt.Errorf("fixture: %w", row.errno)
			if jobCommandFailure("routed", false, -1, err) != row.want {
				t.Fatalf("diagnostic did not equal %q", row.want)
			}
		})
	}
}

func TestJobCommandWaitOrOutputFailure(t *testing.T) {
	err := fmt.Errorf("job-diagnostic-error-marker: %w", exec.ErrWaitDelay)
	result := completedProcess([]byte("job-diagnostic-output-marker"), err)
	for _, arm := range []string{"plain", "routed"} {
		t.Run(arm, func(t *testing.T) {
			want := arm + " child go test failed while waiting or collecting output"
			if jobCommandFailure(arm, true, result.status, err) != want {
				t.Fatalf("diagnostic did not equal %q", want)
			}
		})
	}
}

func checkJobScratch(t *testing.T, f *processFixture, arm string) {
	t.Helper()
	if !f.scratchEmpty() {
		t.Fatalf("%s scratch directory was unreadable or not empty", arm)
	}
}

func newJobFixture(t *testing.T, mode string) *processFixture {
	t.Helper()
	f := newProcessFixture(t)
	f.route = jobImport
	f.env = append(f.env, "STORE_FIXTURE_JOB_CONTROL="+mode)
	return f
}

func startJobObserver(t *testing.T, fatal string) (int, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(fatal)
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), processLimit)
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestFixtureJobObserver$")
	cmd.Env = append(cmd.Environ(), "STORE_FIXTURE_JOB_OBSERVER="+dir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(fatal)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})
	awaitHostile(t, f2Delay, func() bool {
		_, err := os.Stat(filepath.Join(dir, "ready"))
		return err == nil
	}, fatal)
	return cmd.Process.Pid, filepath.Join(dir, "observed")
}

func TestFixtureJobObserver(t *testing.T) {
	dir := os.Getenv("STORE_FIXTURE_JOB_OBSERVER")
	if dir == "" {
		return
	}
	notices := make(chan os.Signal, 1)
	signal.Notify(notices, syscall.SIGWINCH)
	defer signal.Stop(notices)
	file, err := os.OpenFile(filepath.Join(dir, "observed"), os.O_WRONLY|os.O_CREATE, 0600)
	if err != nil {
		t.Fatal("fixture observer could not open its signal receipt")
	}
	defer func() { _ = file.Close() }()
	if os.WriteFile(filepath.Join(dir, "ready"), nil, 0600) != nil {
		t.Fatal("fixture observer could not publish readiness")
	}
	deadline := time.NewTimer(processLimit)
	defer deadline.Stop()
	for range 2 {
		select {
		case <-notices:
			if _, err := fmt.Fprintln(file, "signal"); err != nil {
				t.Fatal("fixture observer could not record a signal")
			}
		case <-deadline.C:
			t.Fatal("fixture observer did not receive two signals")
		}
	}
	// The observer is also the identity row's process-group anchor.
	<-deadline.C
}
