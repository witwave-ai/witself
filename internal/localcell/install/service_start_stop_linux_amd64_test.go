package install

import (
	"context"
	"maps"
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

func TestForegroundStartUpdateAdmission(t *testing.T) {
	for _, row := range []struct {
		name, state string
		want        ServiceReason
	}{
		{"early", "line", ServiceUnfinished},
		{"handoff_line", "line", ServiceUnfinished},
		{"handoff_fence", "fence", ServiceStateRefused},
		{"exec_line", "line", ServiceUnfinished},
		{"exec_fence", "fence", ServiceStateRefused},
		{"torn", "torn", ServiceExecFailed},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _ := serviceFixture(t)
			removeStage(t, r.Root)
			calls := serviceDefaults()
			var prepared, protected, execs int
			prepare := calls.prepare
			calls.prepare = func(ctx context.Context, root, id string) error {
				prepared++
				return prepare(ctx, root, id)
			}
			calls.closeRange = func(uint, uint, uint) error {
				protected++
				return nil
			}
			calls.exec = func(string, []string, []string) error {
				execs++
				return unix.ENOEXEC
			}
			var before map[string]removeEntry
			cut := func() {
				writeStartUpdateCut(t, r.Root, row.state)
				before = serviceTree(t, r.Root)
			}
			ctx := t.Context()
			if row.name == "early" || row.name == "torn" {
				cut()
			} else if strings.HasPrefix(row.name, "exec_") {
				calls.closeRange = func(uint, uint, uint) error {
					protected++
					serviceGuards(t, r.Root, true, true)
					cut()
					return nil
				}
			} else {
				ctx = &removeCutContext{Context: ctx, at: "/install.(*serviceLaunch).launchFresh", afterFlock: true, cut: func() {
					serviceGuards(t, r.Root, true, true)
					if serviceDescriptor(t, r.Root).DesiredState != "running" {
						t.Fatal("handoff cut came before the running wish")
					}
					cut()
				}}
			}
			got, err := calls.run(ctx, r.Root, false)
			if before == nil || err != row.want || got.Faulted || got.Endpoint != "" {
				t.Fatalf("foreground start returned %+v, %v, want %v at the selected cut", got, err, row.want)
			}
			after := serviceTree(t, r.Root)
			if row.name == "torn" {
				journal := filepath.Join(r.Root, "journal", "operations.jsonl")
				if prepared != 1 || protected != 1 || execs != 1 || before[journal] != after[journal] ||
					serviceDescriptor(t, r.Root).DesiredState != "running" {
					t.Fatal("a torn suffix changed the foreground launch or was rewritten")
				}
				return
			}
			wantProtected := 0
			if strings.HasPrefix(row.name, "exec_") {
				wantProtected = 1
			}
			if row.name == "early" && (prepared != 0 || got.MayHaveChanged) ||
				row.name != "early" && (prepared != 1 || !got.MayHaveChanged) ||
				protected != wantProtected || execs != 0 || !maps.Equal(before, after) {
				t.Fatal("foreground refusal prepared or changed the cell beyond the selected cut")
			}
		})
	}
}

func TestServiceStartStops(t *testing.T) {
	if mode := os.Getenv("LC_START_STOP_PROBE"); mode != "" {
		number, err := strconv.Atoi(os.Getenv("LC_START_STOP_SIGNAL"))
		removeMust(t, err)
		serviceStartStopProbe(t, mode, unix.Signal(number), os.Getenv("LC_START_STOP_ROOT"))
		return
	}

	self, err := os.Executable()
	removeMust(t, err)
	run := func(t *testing.T, mode string, sig unix.Signal) {
		var root string
		if mode != "dispositions" && mode != "quiet" && mode != "kernel" {
			r, _ := serviceFixture(t)
			removeStage(t, r.Root)
			root = r.Root
			if mode == "recovery" || mode == "queued_recovery" {
				removeOpenOperation(t, root, "update")
			}
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, self, "-test.run=^TestServiceStartStops$")
		cmd.Env = []string{
			"LC_START_STOP_PROBE=" + mode,
			"LC_START_STOP_SIGNAL=" + strconv.Itoa(int(sig)),
			"LC_START_STOP_ROOT=" + root,
			"TMPDIR=" + os.TempDir(),
			"HOME=" + t.TempDir(),
			"USER=start-stop-test",
			"WITSELF_RUNTIME=local",
			"WITSELF_HOME=" + t.TempDir(),
			"DSH_HOME=" + t.TempDir(),
		}
		if mode == "recovery" {
			// Under nohup the child would inherit an ignored stop, and get that
			// back with its last subscription. Exec resets a caught one.
			caught := make(chan os.Signal, 1)
			signal.Notify(caught, sig)
			defer signal.Stop(caught)
		}
		output, err := cmd.CombinedOutput()
		if mode == "kernel" || mode == "recovery" {
			if cmd.ProcessState != nil {
				status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
				if ok && status.Signaled() && status.Signal() == sig {
					return
				}
			}
			t.Fatalf("replacement child did not die from %v: %v\n%s", sig, err, output)
		}
		if err != nil {
			t.Fatalf("replacement child failed: %v\n%s", err, output)
		}
	}

	for _, mode := range []string{"dispositions", "quiet", "cleanup"} {
		t.Run(mode, func(t *testing.T) { run(t, mode, 0) })
	}
	for _, sig := range []unix.Signal{unix.SIGINT, unix.SIGTERM, unix.SIGHUP} {
		for _, mode := range []string{"queued", "queued_recovery", "kernel", "recovery"} {
			t.Run(mode+"/"+sig.String(), func(t *testing.T) { run(t, mode, sig) })
		}
	}
}

func serviceStartStopProbe(t *testing.T, mode string, sig unix.Signal, root string) {
	t.Helper()
	if mode == "cleanup" {
		checkServiceStartStopCleanup(t, root)
		return
	}

	// Keep the CLI's NotifyContext subscription in place. For the queued
	// stops, withhold its cancellation from the launch.
	command, stop := signal.NotifyContext(t.Context(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	if mode == "recovery" {
		// The caller gives its subscription back while the recovery runs.
		_, err := StartAndRecover(command, root, launchUpdateTag, func() func() {
			stop()
			removeMust(t, unix.Kill(unix.Getpid(), sig))
			time.Sleep(5 * time.Second)
			return func() {}
		})
		t.Fatalf("a stop during the recovery was swallowed, the start gives %v", err)
	}
	s := serviceLaunch{serviceCalls: serviceDefaults()}
	if mode == "queued_recovery" {
		mode = "queued"
		s.update = func(context.Context, string, string) (updateEnd, error) {
			launchUpdateEnded(t, root)
			return updateEnd{entered: true}, nil
		}
	}
	if mode == "queued" {
		ctx := context.WithoutCancel(command)
		s.closeRange = func(first, last, flags uint) error {
			// Linux runs this signal handler before returning to userspace
			// on the calling, unmasked thread, before dispositions change.
			removeMust(t, unix.Tgkill(unix.Getpid(), unix.Gettid(), sig))
			return unix.CloseRange(first, last, flags)
		}
		execCalls := 0
		s.exec = func(string, []string, []string) error {
			execCalls++
			return unix.ENOEXEC
		}
		if err := s.start(ctx, root); err != context.Canceled || execCalls != 0 || ctx.Err() != nil {
			t.Fatalf("queued %v: launch returned %v, exec calls=%d, held context=%v", sig, err, execCalls, ctx.Err())
		}
		return
	}

	cell, err := localcell.New(localcell.Config{Root: t.TempDir()})
	removeMust(t, err)
	s.cell = cell
	s.stops = make(chan os.Signal, 1)
	signal.Notify(s.stops, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(s.stops)
	if mode == "quiet" {
		checkQuietServiceReplacement(command, t, &s)
		return
	}

	execCalls := 0
	s.exec = func(string, []string, []string) error {
		execCalls++
		if mode == "kernel" {
			removeMust(t, unix.Tgkill(unix.Getpid(), unix.Gettid(), sig))
			t.Fatalf("returned to Go after sending %v inside the exec stand-in", sig)
		}
		checkServiceStopDispositions(t)
		if serviceBlocked(t) != 0 {
			t.Fatal("blocked stop on the exec thread")
		}
		return unix.ENOEXEC
	}
	if err := s.replace(command, "/fixture/host", removeID); err != ServiceExecFailed || execCalls != 1 {
		t.Fatalf("replace returned %v, want %v and one exec call, got %d", err, ServiceExecFailed, execCalls)
	}
}

func checkServiceStopDispositions(t *testing.T) {
	t.Helper()
	found := 0
	for line := range strings.SplitSeq(string(fixtureBytes(t, "/proc/thread-self/status")), "\n") {
		name, value, ok := strings.Cut(line, ":")
		if !ok || (name != "SigCgt" && name != "SigIgn") {
			continue
		}
		set, err := strconv.ParseUint(strings.TrimSpace(value), 16, 64)
		removeMust(t, err)
		if stops := set & serviceSignalSet().Val[0]; stops != 0 {
			t.Fatalf("%s still contains stop signals (mask %#x)", name, stops)
		}
		found++
	}
	if found != 2 {
		t.Fatal("missing stop signal dispositions")
	}
}

func checkQuietServiceReplacement(ctx context.Context, t *testing.T, s *serviceLaunch) {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	tid := unix.Gettid()
	mask := serviceSignalSet()
	var saved unix.Sigset_t
	removeMust(t, unix.PthreadSigmask(unix.SIG_BLOCK, &mask, &saved))
	defer func() { _ = unix.PthreadSigmask(unix.SIG_SETMASK, &saved, nil) }()
	fd, err := unix.FcntlInt(0, unix.F_DUPFD, 3)
	removeMust(t, err)
	defer func() { _ = unix.Close(fd) }()
	const host = "/fixture/host"
	execCalls := 0
	s.exec = func(path string, argv, environment []string) error {
		execCalls++
		if path != host || !slices.Equal(argv, []string{host}) ||
			!slices.Equal(environment, wantServiceExecEnvironment(removeID, os.Getenv("HOME"), "start-stop-test")) {
			t.Fatal("quiet replacement changed the executable, argv or environment")
		}
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		if err != nil || flags&unix.FD_CLOEXEC == 0 || serviceBlocked(t) != 0 || unix.Gettid() != tid {
			t.Fatal("quiet replacement lost descriptor protection, the cleared mask or the OS thread")
		}
		return unix.ENOEXEC
	}
	if err := s.replace(ctx, host, removeID); err != ServiceExecFailed || execCalls != 1 || serviceBlocked(t) != mask.Val[0] {
		t.Fatalf("quiet replace returned %v, exec calls=%d, or failed to restore the thread mask", err, execCalls)
	}
}

func checkServiceStartStopCleanup(t *testing.T, root string) {
	t.Helper()
	for _, row := range []struct {
		name string
		want error
	}{
		{"cancelled", context.Canceled},
		{"invalid", ServiceRequestInvalid},
		{"status-error", StatusNotInstalled},
		{"unfinished", ServiceUnfinished},
		{"busy", ServiceBusy},
		{"cancelled-after-status", context.Canceled},
		{"prepare-error", ServiceStateRefused},
		{"register", StatusNotInstalled},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s := serviceLaunch{serviceCalls: serviceDefaults()}
			s.pause = func(context.Context, time.Duration) {}
			s.exec = func(string, []string, []string) error {
				t.Fatal("refused start reached exec")
				return nil
			}
			path := root
			switch row.name {
			case "cancelled":
				cancel()
			case "invalid":
				path = filepath.Join(root, strings.Repeat("a", 108))
			case "status-error", "register":
				s.status = func(context.Context, string) (StatusResult, error) {
					return StatusResult{}, StatusNotInstalled
				}
			case "unfinished", "busy", "cancelled-after-status":
				s.status = func(context.Context, string) (StatusResult, error) {
					if row.name == "cancelled-after-status" {
						cancel()
					}
					return StatusResult{InstallationID: removeID, State: row.name}, nil
				}
			case "prepare-error":
				s.prepare = func(context.Context, string, string) error { return ServiceStateRefused }
			}
			register := row.name == "register"
			var err error
			if register {
				err = s.launch(ctx, path, true)
			} else {
				err = s.start(ctx, path)
			}
			if err != row.want {
				t.Fatalf("launch returned %v, want %v", err, row.want)
			}
			if (s.stops == nil) != register {
				t.Fatal("private stop channel registration did not match the launch verb")
			}
			observer := make(chan os.Signal, 1)
			signal.Notify(observer, syscall.SIGTERM)
			defer signal.Stop(observer)
			removeMust(t, syscall.Kill(os.Getpid(), syscall.SIGTERM))
			<-observer
			// Wait for the observer's entire dispatch before checking for a
			// leaked registration, even if the observer received first.
			signal.Stop(observer)
			select {
			case sig := <-s.stops:
				t.Fatalf("refused launch still received %v", sig)
			default:
			}
		})
	}
}
