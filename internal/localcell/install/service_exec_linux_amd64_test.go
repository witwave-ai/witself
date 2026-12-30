package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"golang.org/x/sys/unix"
)

func buildServiceBinary(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	build := exec.CommandContext(ctx, "go", "build", "-o", path, "./cmd/"+name)
	build.Dir = "../../.."
	if build.Run() != nil {
		if ctx.Err() != nil {
			t.Fatalf("build %s: %v", name, ctx.Err())
		}
		t.Fatal("could not build " + name)
	}
	return path
}

func serviceSignalSet() unix.Sigset_t {
	var mask unix.Sigset_t
	mask.Val[0] = 1<<(unix.SIGINT-1) | 1<<(unix.SIGTERM-1) | 1<<(unix.SIGHUP-1)
	return mask
}

func serviceBlocked(t *testing.T) uint64 {
	t.Helper()
	var mask unix.Sigset_t
	removeMust(t, unix.PthreadSigmask(unix.SIG_SETMASK, nil, &mask))
	return mask.Val[0] & serviceSignalSet().Val[0]
}

func serviceWait(ctx context.Context, t *testing.T, what string, ready func() bool) {
	t.Helper()
	for !ready() {
		select {
		case <-ctx.Done():
			t.Fatal("timed out waiting for " + what)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

const (
	serviceExecPhaseWait   = 45 * time.Second
	serviceExecPipeWait    = 5 * time.Second
	serviceExecCleanupWait = 10 * time.Second
	serviceExecReserve     = serviceExecCleanupWait + 5*time.Second
)

func serviceLease(t *testing.T, root string, pid int, id string) {
	t.Helper()
	var lease struct {
		PID            int
		InstallationID string `json:"installation_id"`
	}
	if json.Unmarshal(fixtureBytes(t, filepath.Join(root, "service", "lease.json")), &lease) != nil || lease.PID != pid || lease.InstallationID != id {
		t.Fatal("lease differs from process or installation")
	}
}

func wantServiceExecEnvironment(id, home, user string) []string {
	return []string{"WITSELF_RUNTIME=local", "WITSELF_LOCALCELL_INSTALLATION=" + id, "HOME=" + home, "USER=" + user}
}

func checkServiceExecEnvironment(t *testing.T, proc, id string) {
	t.Helper()
	want := strings.Join(wantServiceExecEnvironment(id, os.Getenv("HOME"), os.Getenv("USER")), "\x00") + "\x00"
	if string(fixtureBytes(t, filepath.Join(proc, "environ"))) != want {
		t.Fatal("exec child environment differs from the four launch values")
	}
}

func TestServiceExec(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	switch os.Getenv("LC_EXEC_PROBE") {
	case "failed-start":
		ctx, stop := signal.NotifyContext(t.Context(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
		defer stop()
		got, err := Start(ctx, os.Getenv("LC_EXEC_ROOT"))
		if err != ServiceExecFailed {
			t.Fatalf("Start with an inert host returned %v, want %v", err, ServiceExecFailed)
		}
		if want := os.Getenv("LC_EXEC_DESCRIPTOR_KIND"); strconv.Itoa(int(got.DescriptorKind)) != want {
			t.Fatalf("Start saw descriptor kind %d, want %s", got.DescriptorKind, want)
		}
		checkServiceStopDispositions(t)
		return
	case "1":
		runtime.LockOSThread()
		signal.Ignore(syscall.SIGINT, syscall.SIGHUP)
		mask := serviceSignalSet()
		removeMust(t, unix.PthreadSigmask(unix.SIG_BLOCK, &mask, nil))
		cli := os.Getenv("LC_EXEC_CLI")
		removeMust(t, syscall.Exec(cli, []string{cli, "local", "start", "--root", os.Getenv("LC_EXEC_ROOT")}, os.Environ()))
		t.Fatal("launcher returned")
	}
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	for _, tc := range []struct {
		name           string
		sweepErr, want error
	}{
		{"cancelled", nil, context.Canceled},
		{"close-range", unix.EPERM, ServiceExecFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.want == context.Canceled {
				cancel()
			}
			s := serviceLaunch{serviceCalls: serviceDefaults()}
			s.closeRange = func(uint, uint, uint) error { return tc.sweepErr }
			called := false
			s.exec = func(string, []string, []string) error {
				called = true
				return unix.ENOEXEC
			}
			if err := s.replace(ctx, "host", removeID); err != tc.want || called {
				t.Fatalf("replace returned %v, want %v without exec, called=%t", err, tc.want, called)
			}
		})
	}
	cli := buildServiceBinary(t, "witself")
	host := buildServiceBinary(t, "witself-service-host")
	t.Run("entry", func(t *testing.T) {
		for _, name := range []string{"missing", "directory", "file", "dangling"} {
			t.Run(name, func(t *testing.T) {
				r, _ := serviceFixture(t)
				removeStageHost(t, r.Root, fixtureBytes(t, "/bin/true"))
				removeMust(t, serviceDefaults().prepare(t.Context(), r.Root, r.InstallationID))
				entry := filepath.Join(r.Root, repairEntryName)
				removeMust(t, os.Remove(entry))
				switch name {
				case "directory":
					removeMust(t, os.Mkdir(entry, 0700))
				case "file":
					removeMust(t, os.WriteFile(entry, nil, 0600))
				case "dangling":
					removeMust(t, os.Symlink("payload/"+removeOtherGeneration+"/service_host/service_host/witself-service-host", entry))
				}
				s := managedService{t: t, cli: cli, root: r.Root, id: r.InstallationID}
				got := s.local(1, "start")
				d := serviceDescriptor(t, r.Root)
				const message = "The service host could not be launched. If the cell is stopped, witself local repair with the same --root may fix this. Then run this command again."
				if got.Message != message {
					t.Fatalf("exec failure beside a cut descriptor gave message %q, want %q", got.Message, message)
				}
				if got.Reason != "exec_failed" || got.Outcome != "failed" || !strings.Contains(got.Message, "witself local repair") ||
					d.DesiredState != "running" || d.Revision != 2 {
					t.Fatal("unusable entry did not fail at the native exec after writing running intent")
				}
			})
		}
	})
	failExec := func(t *testing.T, kind ServiceDescriptorKind) {
		fixture := func() RemoveRequest {
			r, _ := serviceFixture(t)
			removeStage(t, r.Root)
			if kind == ServiceDescriptorCut {
				removeMust(t, serviceDefaults().prepare(t.Context(), r.Root, r.InstallationID))
			}
			return r
		}
		r := fixture()
		// The injected launch writes a descriptor even when exec fails.
		childRoot := fixture().Root
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		var saved unix.Sigset_t
		mask := serviceSignalSet()
		removeMust(t, unix.PthreadSigmask(unix.SIG_BLOCK, &mask, &saved))
		defer func() { _ = unix.PthreadSigmask(unix.SIG_SETMASK, &saved, nil) }()
		t.Setenv("HOME", t.TempDir())
		t.Setenv("USER", "synthetic")
		t.Setenv("LC_EXTRA", "must-not-survive")
		extra, err := unix.Dup(0)
		removeMust(t, err)
		// Exercise both the first non-standard descriptor and a higher one.
		if extra == 3 {
			defer func() { _ = unix.Close(3) }()
			extra, err = unix.Dup(0)
			removeMust(t, err)
		}
		defer func() { _ = unix.Close(extra) }()
		fds := []uintptr{3, uintptr(extra)}
		savedFlags, err := unix.FcntlInt(3, unix.F_GETFD, 0)
		removeMust(t, err)
		defer func() { _, _ = unix.FcntlInt(3, unix.F_SETFD, savedFlags) }()
		check := func() {
			t.Helper()
			for _, fd := range fds {
				flags, err := unix.FcntlInt(fd, unix.F_GETFD, 0)
				if err != nil || flags&unix.FD_CLOEXEC == 0 {
					t.Fatalf("descriptor %d is inheritable", fd)
				}
			}
		}
		for _, cause := range []error{unix.ENOSYS, unix.EINVAL, unix.EPERM} {
			for _, fd := range fds {
				_, err := unix.FcntlInt(fd, unix.F_SETFD, 0)
				removeMust(t, err)
			}
			err = protectDescriptors(func(first, last, flags uint) error {
				if first != 3 || last < 1<<32-1 || flags != unix.CLOSE_RANGE_CLOEXEC {
					t.Fatal("wrong close range")
				}
				return cause
			})
			if cause == unix.EPERM {
				if err != cause {
					t.Fatal("ambiguous sweep accepted")
				}
				continue
			}
			removeMust(t, err)
			check()
		}
		c := serviceDefaults()
		called := false
		c.exec = func(path string, argv, environment []string) error {
			called = true
			if path != filepath.Join(r.Root, repairEntryName) || !slices.Equal(argv, []string{path}) {
				t.Fatal("exec path or argv mismatch")
			}
			if !slices.Equal(environment, wantServiceExecEnvironment(r.InstallationID, os.Getenv("HOME"), "synthetic")) {
				t.Fatal("exec environment mismatch")
			}
			serviceGuards(t, r.Root, true, true)
			serviceGuard(t, r.Root, ".owner.lock", false)
			serviceGuard(t, filepath.Join(r.Root, "run"), "operation.lock", false)
			if serviceBlocked(t) != 0 {
				t.Fatal("signal mask not cleared")
			}
			check()
			return unix.ENOEXEC
		}
		got, err := c.run(t.Context(), r.Root, false)
		want := ServiceResult{InstallationID: r.InstallationID, MayHaveChanged: true, DescriptorKind: kind}
		if got != want {
			t.Fatalf("exec failure returned %+v, want %+v", got, want)
		}
		if err != ServiceExecFailed || !got.MayHaveChanged || !called || serviceBlocked(t) != mask.Val[0] {
			t.Fatal("exec return or mask restoration")
		}
		serviceGuards(t, r.Root, false, false)
		// A failed public Start leaves the kernel dispositions at defaults.
		// Keep that change out of the parent test process.
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		self, err := os.Executable()
		removeMust(t, err)
		cmd := exec.CommandContext(ctx, self, "-test.run=^TestServiceExec$")
		cmd.Env = []string{
			"LC_EXEC_PROBE=failed-start",
			"LC_EXEC_ROOT=" + childRoot,
			"LC_EXEC_DESCRIPTOR_KIND=" + strconv.Itoa(int(kind)),
			"TMPDIR=" + os.TempDir(),
			"HOME=" + os.Getenv("HOME"),
			"USER=synthetic",
			"WITSELF_RUNTIME=local",
			"WITSELF_HOME=" + os.Getenv("WITSELF_HOME"),
			"DSH_HOME=" + os.Getenv("DSH_HOME"),
		}
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("failed-start child: %v\n%s", err, output)
		}
	}
	t.Run("failure", func(t *testing.T) {
		t.Run("fresh", func(t *testing.T) { failExec(t, ServiceDescriptorNone) })
		t.Run("cut", func(t *testing.T) { failExec(t, ServiceDescriptorCut) })
	})
	probe := func(t *testing.T, described, repair bool) {
		r, _ := serviceFixture(t)
		// cat blocks on stdin without a runtime changing the inherited signal state.
		payload := removeStageHost(t, r.Root, fixtureBytes(t, "/bin/cat"))
		want := "service_conflict"
		if described {
			removeMust(t, serviceDefaults().prepare(t.Context(), r.Root, r.InstallationID))
			want = "exec_failed"
		}
		entry := filepath.Join(r.Root, repairEntryName)
		if repair {
			removeMust(t, os.Remove(entry))
			s := managedService{t: t, cli: cli, root: r.Root, id: r.InstallationID}
			if got := s.local(1, "start"); got.Reason != want {
				t.Fatal("native foreground start bypassed the missing entry")
			}
			if result := Repair(t.Context(), r.Root); result.Reason != RepairNone || result.Entry.State != RepairEntryWritten ||
				result.Entry.NoDescriptor == described {
				t.Fatal("repair did not restore the entry after the foreground refusal")
			}
		} else {
			repairEntryAbsent(t, r.Root, removeDescriptor, repairBinding)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		self, err := os.Executable()
		removeMust(t, err)
		cmd := exec.CommandContext(ctx, self, "-test.run=^TestServiceExec$")
		cmd.Env = append(os.Environ(), "LC_EXEC_PROBE=1", "LC_EXEC_CLI="+cli, "LC_EXEC_ROOT="+r.Root)
		f, err := os.Open(os.DevNull)
		removeMust(t, err)
		defer func() { _ = f.Close() }()
		cmd.ExtraFiles = []*os.File{f}
		output, err := cmd.StdoutPipe()
		removeMust(t, err)
		input, err := cmd.StdinPipe()
		removeMust(t, err)
		removeMust(t, cmd.Start())
		defer func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		}()
		// Wait until the dynamic loader has closed its transient file handles.
		_, err = input.Write([]byte{'x'})
		removeMust(t, err)
		var ack [1]byte
		if _, err := io.ReadFull(output, ack[:]); err != nil || ack[0] != 'x' {
			t.Fatal("exec probe did not preserve standard streams")
		}
		proc := filepath.Join("/proc", strconv.Itoa(cmd.Process.Pid))
		serviceWait(ctx, t, "exec probe", func() bool { target, _ := os.Readlink(filepath.Join(proc, "exe")); return target == payload.Host })
		if string(fixtureBytes(t, filepath.Join(proc, "cmdline"))) != entry+"\x00" {
			t.Fatal("extra exec arguments")
		}
		checkServiceExecEnvironment(t, proc, r.InstallationID)
		fds, err := os.ReadDir(filepath.Join(proc, "fd"))
		removeMust(t, err)
		for _, fd := range fds {
			n, err := strconv.Atoi(fd.Name())
			removeMust(t, err)
			if n > 2 {
				t.Fatal("exec inherited a descriptor above stderr")
			}
		}
		fields := 0
		for line := range strings.SplitSeq(string(fixtureBytes(t, filepath.Join(proc, "status"))), "\n") {
			if strings.HasPrefix(line, "SigBlk:") || strings.HasPrefix(line, "SigIgn:") {
				v, err := strconv.ParseUint(strings.Fields(line)[1], 16, 64)
				if err != nil || v&serviceSignalSet().Val[0] != 0 {
					t.Fatal("exec inherited blocked or ignored shutdown signals")
				}
				fields++
			}
		}
		if fields != 2 {
			t.Fatal("missing process signal fields")
		}
		serviceGuards(t, r.Root, false, false)
		removeMust(t, input.Close())
		removeMust(t, cmd.Wait())
	}
	t.Run("probe", func(t *testing.T) { probe(t, true, true) })
	t.Run("probe_fresh", func(t *testing.T) { probe(t, false, true) })
	t.Run("probe_clean", func(t *testing.T) {
		t.Setenv("WITSELF_LOCALCELL_INSTALLATION", "foreign-installation")
		probe(t, false, false)
	})
	for _, name := range []string{"host", "lease-blocked"} {
		t.Run(name, func(t *testing.T) {
			r, _ := serviceFixture(t)
			payload := removeStageHost(t, r.Root, fixtureBytes(t, host))
			if name == "lease-blocked" {
				removeMust(t, os.MkdirAll(filepath.Join(r.Root, "service", "lease.json"), 0700))
			}
			end := time.Now().Add(3 * serviceExecPhaseWait)
			if deadline, ok := t.Deadline(); ok && deadline.Add(-serviceExecReserve).Before(end) {
				end = deadline.Add(-serviceExecReserve)
			}
			rowCtx, cancelRow := context.WithDeadline(t.Context(), end)
			defer cancelRow()
			cmd := exec.CommandContext(rowCtx, cli, "local", "start", "--root", r.Root)
			cmd.Cancel = func() error {
				err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				if errors.Is(err, syscall.ESRCH) {
					return os.ErrProcessDone
				}
				return err
			}
			cmd.WaitDelay = serviceExecPipeWait
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			removeMust(t, cmd.Start())
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			waited := false
			defer func() {
				if !waited || t.Failed() {
					_ = cmd.Cancel()
				}
				if waited {
					return
				}
				select {
				case <-done:
				case <-time.After(serviceExecCleanupWait):
					t.Error("could not reap the foreground process group after SIGKILL")
				}
			}()
			waitExit := func(phase string) error {
				ctx, cancel := context.WithTimeout(rowCtx, serviceExecPhaseWait)
				defer cancel()
				select {
				case err := <-done:
					waited = true
					return err
				case <-ctx.Done():
					t.Fatal("timed out waiting for " + phase)
					return ctx.Err()
				}
			}
			if name == "lease-blocked" {
				if waitExit("lease refusal") == nil || cmd.ProcessState.ExitCode() != 8 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "service failed") {
					t.Fatal("admitted lease failure must exit 8 without receipt")
				}
				serviceGuards(t, r.Root, false, false)
				return
			}
			pid := cmd.Process.Pid
			cell, err := localcell.New(localcell.Config{Root: r.Root, Timeout: time.Second})
			removeMust(t, err)
			readyCtx, cancelReady := context.WithTimeout(rowCtx, serviceExecPhaseWait)
			defer cancelReady()
			serviceWait(readyCtx, t, "idle foreground", func() bool {
				if socketPeer(readyCtx, r.Root) != pid {
					return false
				}
				h, err := cell.Control(readyCtx, "observe")
				return err == nil && !h.WorkInFlight
			})
			cancelReady()
			serviceLease(t, r.Root, pid, removeID)
			proc := filepath.Join("/proc", strconv.Itoa(pid))
			target, err := os.Readlink(filepath.Join(proc, "exe"))
			if err != nil || target != payload.Host {
				t.Fatal("foreground executable changed")
			}
			checkServiceExecEnvironment(t, proc, r.InstallationID)
			serviceGuards(t, r.Root, true, false)
			if !t.Run("remove", func(t *testing.T) {
				removeLogin(t, r.Root)
				t.Setenv("XDG_RUNTIME_DIR", "")
				ctx, cancel := context.WithTimeout(rowCtx, serviceExecPhaseWait)
				defer cancel()
				// The host keeps its lifetime lock while stopped. Pause its
				// writes so even its own records stay in the full comparison.
				removeMust(t, cmd.Process.Signal(syscall.SIGSTOP))
				defer func() { removeMust(t, cmd.Process.Signal(syscall.SIGCONT)) }()
				serviceWait(ctx, t, "foreground pause", func() bool {
					var info unix.Siginfo
					removeMust(t, unix.Waitid(unix.P_PID, pid, &info, unix.WSTOPPED|unix.WNOHANG, nil))
					return info.Signo != 0
				})
				checkBusyReceipt(ctx, t, cli, r, runningHostMessage)
			}) {
				return
			}
			removeMust(t, syscall.Kill(-pid, syscall.SIGINT))
			if waitExit("foreground shutdown") != nil || stdout.Len() != 0 {
				t.Fatalf("group INT exit %d or receipt", cmd.ProcessState.ExitCode())
			}
			if _, err := os.Lstat(filepath.Join(r.Root, "service/control.sock")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("control socket survived")
			}
			serviceGuards(t, r.Root, false, false)
		})
	}
}
