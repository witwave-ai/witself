package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const (
	updateEntryControlSetupFailed = iota + 3
	updateEntryControlCleanupFailed
	updateEntrySelectionFailed
	updateEntrySampleFailed
	updateEntryPostSampleFailed
	updateEntryWrongStartingTable
	updateEntryLaunchFailed
	updateEntryLaunchFixtureFailed
	updateEntryStartingSampleFailed
	updateEntryWrongEnvironment
)

const (
	updateEntryGoroutine   = 1
	updateEntryDescriptor  = 3
	updateEntryFile        = 9
	updateEntryMeasured    = 64
	updateEntryPostSample  = updateEntryMeasured + 27
	updateEntryLaunch      = "--update-entry-launch"
	updateEntryAmbientFD   = "inherited_descriptor"
	updateEntryDeclaredFD  = "wrong_starting_table"
	updateEntryEnvironment = "measured_environment"
)

func init() {
	runUpdateEntryTestChild = func(mode string) int {
		if len(os.Args) == 3 && os.Args[1] == updateEntryLaunch {
			return launchUpdateEntryChild(os.Args[2])
		}
		return measureUpdateEntryChild(mode)
	}
}

func TestUpdateRestrictedEntryResources(t *testing.T) {
	for _, row := range []struct {
		name, mode string
		want       int
	}{
		{"clean", "clean", updateEntryMeasured},
		{"waiting_goroutine", "waiting_goroutine", updateEntryMeasured + updateEntryGoroutine},
		{"open_descriptor", "open_descriptor", updateEntryMeasured + updateEntryDescriptor},
		{"created_file", "created_file", updateEntryMeasured + updateEntryFile},
		{updateEntryAmbientFD, "clean", updateEntryMeasured},
		{updateEntryDeclaredFD, "clean", updateEntryWrongStartingTable},
		{updateEntryEnvironment, updateEntryEnvironment, updateEntryMeasured},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := t.TempDir()
			if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
				t.Fatal("child root did not start empty")
			}
			self, err := os.Executable()
			if err != nil {
				t.Fatal("could not locate the existing test binary")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			child := exec.CommandContext(ctx, self, updateEntryLaunch, row.name)
			child.Env = []string{updateEntryChildSelector + "=" + row.mode}
			if testing.CoverMode() != "" {
				child.Env = append(child.Env, "GOCOVERDIR="+t.TempDir())
			}
			if row.name == updateEntryAmbientFD || row.name == updateEntryDeclaredFD {
				rootFD, err := os.Open(root)
				if err != nil {
					t.Fatal("could not open launch fixture descriptor")
				}
				defer func() { _ = rootFD.Close() }()
				child.ExtraFiles = []*os.File{rootFD}
			}
			child.Dir = root
			child.WaitDelay = time.Second
			var streams bytes.Buffer
			child.Stdout, child.Stderr = &streams, &streams
			err = child.Run()
			var exited *exec.ExitError
			if ctx.Err() != nil || !errors.As(err, &exited) {
				t.Fatal("child did not return a joined measurement status")
			}
			code := exited.ExitCode()
			if code != row.want {
				t.Fatalf("child returned %s, want %s", describeUpdateEntryStatus(code), describeUpdateEntryStatus(row.want))
			}
			if streams.Len() != 0 {
				t.Fatal("measurement child emitted on the standard streams")
			}
			if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
				t.Fatal("child root was not empty after cleanup")
			}
		})
	}
}

func describeUpdateEntryStatus(code int) string {
	failures := map[int]string{
		updateEntryControlSetupFailed:   "control setup failed",
		updateEntryControlCleanupFailed: "control cleanup failed",
		updateEntrySelectionFailed:      "restricted selection failed",
		updateEntrySampleFailed:         "selection sample failed",
		updateEntryPostSampleFailed:     "post-control sample failed",
		updateEntryWrongStartingTable:   "wrong starting descriptor table",
		updateEntryLaunchFailed:         "private launch failed",
		updateEntryLaunchFixtureFailed:  "inheritable launch fixture missing",
		updateEntryStartingSampleFailed: "starting descriptor sample failed",
		updateEntryWrongEnvironment:     "wrong measured environment",
	}
	switch {
	case code >= updateEntryMeasured && code < updateEntryPostSample:
		return fmt.Sprintf("status=%d, selection sample %s", code, describeUpdateEntrySample(code-updateEntryMeasured))
	case code > updateEntryPostSample && code < updateEntryPostSample+27:
		return fmt.Sprintf("status=%d, post-control residue %s", code, describeUpdateEntrySample(code-updateEntryPostSample))
	case failures[code] != "":
		return fmt.Sprintf("status=%d, %s", code, failures[code])
	default:
		return fmt.Sprintf("unexpected status=%d", code)
	}
}

func describeUpdateEntrySample(sample int) string {
	return fmt.Sprintf("goroutines=%d descriptors=%d files=%d (2 means at least 2)",
		sample%3, sample/updateEntryDescriptor%3, sample/updateEntryFile)
}

func launchUpdateEntryChild(row string) int {
	// os/exec maps the explicit fixture to fd 3.
	// Check its identity and inheritance before excluding or delivering it.
	first := uint(3)
	if row == updateEntryAmbientFD || row == updateEntryDeclaredFD {
		var fixture, root unix.Stat_t
		flags, err := unix.FcntlInt(3, unix.F_GETFD, 0)
		if err != nil || flags&unix.FD_CLOEXEC != 0 ||
			unix.Fstat(3, &fixture) != nil || unix.Stat(".", &root) != nil ||
			fixture.Dev != root.Dev || fixture.Ino != root.Ino {
			return updateEntryLaunchFixtureFailed
		}
		if row == updateEntryDeclaredFD {
			first++
		}
	}
	// Apply close-on-exec to the entire undesignated range in this thread's
	// private table. Exec on the same thread retains the PID and wait boundary.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := unix.CloseRange(first, ^uint(0), unix.CLOSE_RANGE_UNSHARE|unix.CLOSE_RANGE_CLOEXEC); err != nil {
		return updateEntryLaunchFailed
	}
	// Disable container-aware GOMAXPROCS in the measured image so Go startup
	// does not keep a cgroup descriptor open at the exact starting-table check.
	_ = syscall.Exec("/proc/self/exe", os.Args[:1], append(os.Environ(), "GODEBUG=containermaxprocs=0"))
	return updateEntryLaunchFailed
}

func measureUpdateEntryChild(mode string) int {
	fds, standard, err := sampleUpdateEntryDescriptors()
	if err != nil {
		return updateEntryStartingSampleFailed
	}
	if fds != 3 || !standard {
		return updateEntryWrongStartingTable
	}
	cleanup, err := prepareUpdateEntryControl(mode)
	if err != nil {
		return updateEntryControlSetupFailed
	}
	var sample int
	var measured, ordinary bool
	status := runServerEntry(proofOrder(func() *updateEntryRequest {
		sample, err = sampleUpdateEntryResources()
		measured = true
		return nil
	}), func() int { ordinary = true; return 2 })
	if cleanup() != nil {
		return updateEntryControlCleanupFailed
	}
	if !measured || ordinary || status != 1 {
		return updateEntrySelectionFailed
	}
	if err != nil {
		return updateEntrySampleFailed
	}
	after, err := sampleUpdateEntryResources()
	if err != nil {
		return updateEntryPostSampleFailed
	}
	if after != 0 {
		return updateEntryPostSample + after
	}
	if mode == updateEntryEnvironment && !hasExpectedUpdateEntryEnvironment() {
		return updateEntryWrongEnvironment
	}
	// This status is a test observation, separate from private answer delivery.
	return updateEntryMeasured + sample
}

func hasExpectedUpdateEntryEnvironment() bool {
	// Read the measured image's exec environment after sampling its resources.
	// The raw entries let the check reject duplicate assignments as well.
	raw, err := os.ReadFile("/proc/self/environ")
	if err != nil || !bytes.HasSuffix(raw, []byte{0}) {
		return false
	}
	entries := strings.Split(string(raw[:len(raw)-1]), "\x00")
	if !slices.Contains(entries, updateEntryChildSelector+"="+updateEntryEnvironment) ||
		!slices.Contains(entries, "GODEBUG=containermaxprocs=0") {
		return false
	}
	if testing.CoverMode() == "" {
		return len(entries) == 2
	}
	return len(entries) == 3 && slices.ContainsFunc(entries, func(entry string) bool {
		value, found := strings.CutPrefix(entry, "GOCOVERDIR=")
		return found && value != ""
	})
}

func prepareUpdateEntryControl(mode string) (func() error, error) {
	switch mode {
	case "clean", updateEntryEnvironment:
		return func() error { return nil }, nil
	case "waiting_goroutine":
		started, stop, joined := make(chan struct{}), make(chan struct{}), make(chan struct{})
		go func() {
			defer close(joined)
			close(started)
			<-stop
		}()
		<-started
		return func() error {
			close(stop)
			<-joined
			// The deferred close runs just before the goroutine exits.
			deadline := time.Now().Add(time.Second)
			for runtime.NumGoroutine() != 1 {
				if !time.Now().Before(deadline) {
					return errors.New("control goroutine did not finish")
				}
				runtime.Gosched()
			}
			return nil
		}, nil
	case "open_descriptor":
		fd, err := syscall.Open(".", syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
		return func() error { return syscall.Close(fd) }, err
	case "created_file":
		const name = "control"
		fd, err := syscall.Open(name, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_CLOEXEC, 0o600)
		if err != nil {
			return nil, err
		}
		return func() error { return os.Remove(name) }, syscall.Close(fd)
	default:
		return nil, errors.New("unknown measurement control")
	}
}

func sampleUpdateEntryResources() (int, error) {
	// NumGoroutine excludes runtime system goroutines. The current goroutine
	// is main, running TestMain before m.Run.
	g := runtime.NumGoroutine() - 1
	fds, standard, err := sampleUpdateEntryDescriptors()
	if err != nil {
		return 0, err
	}
	if !standard || g < 0 {
		return 0, errors.New("invalid inherited stream or goroutine sample")
	}
	entries, _, err := readUpdateEntryDirectory(".")
	if err != nil {
		return 0, err
	}
	return min(g, 2)*updateEntryGoroutine + min(fds-3, 2)*updateEntryDescriptor + min(len(entries), 2)*updateEntryFile, nil
}

func sampleUpdateEntryDescriptors() (int, bool, error) {
	fds, enumerator, err := readUpdateEntryDirectory("/proc/self/fd")
	if err != nil {
		return 0, false, err
	}
	// os/exec installs only the three standard streams. The enumerator must
	// see itself and is explicitly removed from the observation.
	key := strconv.Itoa(enumerator)
	if _, ok := fds[key]; !ok {
		return 0, false, errors.New("enumeration descriptor missing")
	}
	delete(fds, key)
	for name := range fds {
		fd, err := strconv.Atoi(name)
		if err != nil || fd < 0 || strconv.Itoa(fd) != name {
			return 0, false, errors.New("invalid descriptor sample")
		}
	}
	_, stdin := fds["0"]
	_, stdout := fds["1"]
	_, stderr := fds["2"]
	return len(fds), stdin && stdout && stderr, nil
}

func readUpdateEntryDirectory(path string) (map[string]struct{}, int, error) {
	// Use raw directory reads so the observer cannot initialize the Go poller.
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, 0, err
	}
	entries := make(map[string]struct{})
	var buf [4096]byte
	for {
		n, err := syscall.ReadDirent(fd, buf[:])
		if err != nil || n == 0 {
			return entries, fd, errors.Join(err, syscall.Close(fd))
		}
		used, _, names := syscall.ParseDirent(buf[:n], -1, nil)
		if used != n {
			_ = syscall.Close(fd)
			return nil, 0, errors.New("incomplete directory sample")
		}
		for _, name := range names {
			if _, duplicate := entries[name]; duplicate {
				_ = syscall.Close(fd)
				return nil, 0, errors.New("duplicate directory entry")
			}
			entries[name] = struct{}{}
		}
	}
}
