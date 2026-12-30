package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"golang.org/x/sys/unix"
)

const stopProbePrefix = "WITSELF_TEST_HANDOVER_STOP="
const stopProbeEnv = stopProbePrefix + "join"

func TestMain(m *testing.M) {
	if len(os.Args) == 1 {
		executable, err := os.Executable()
		if err == nil && filepath.Base(executable) == "witself-service-host" {
			mode := os.Getenv("WITSELF_TEST_HANDOVER_STOP")
			switch mode {
			case "images":
				exitProbe(hostImageProbe(executable))
			case "attempt":
				exitProbe(hostHandoverAttemptProbe(executable))
			}
			if os.Args[0] == executable {
				if slices.Equal(os.Environ(), []string{stopProbeEnv}) {
					exitProbe(hostStopJoinProbe())
				}
				exitProbe(hostExecutionProbe(mode, executable))
			}
			exitProbe(90)
		}
	}
	os.Exit(m.Run())
}

// exitProbe ends a probe. In a test binary built for coverage, os.Exit runs hooks
// that write a warning to stderr unless GOCOVERDIR is set, and the tests compare a
// probe's streams and environment byte for byte. The warning is all that is skipped:
// a data race is written to stderr when it is found.
func exitProbe(code int) {
	if testing.CoverMode() != "" {
		syscall.Exit(code)
	}
	os.Exit(code)
}

func hostStopJoinProbe() int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{})
	permit := make(chan struct{})
	_, end := notifyStops(func() {
		close(entered)
		<-permit
		cancel()
	})
	if !writeStopProbe(os.Stdout, 'r') {
		return 1
	}
	<-entered
	if !writeStopProbe(os.Stdout, 'c') || !readStopProbe(os.Stdin, 's') {
		return 2
	}
	ended := make(chan struct{})
	go func() {
		end()
		close(ended)
	}()
	if !waitForStopJoin(ended) {
		_ = writeStopProbe(os.Stdout, 'e')
		return 3
	}
	if !writeStopProbe(os.Stdout, 'b') || !readStopProbe(os.Stdin, 'g') {
		return 4
	}
	close(permit)
	<-ended
	end()
	if ctx.Err() != context.Canceled {
		_ = writeStopProbe(os.Stdout, 'n')
		return 5
	}
	if !stopPreventsExecution(ctx, nil) {
		return 7
	}
	if !writeStopProbe(os.Stdout, 'd') {
		return 6
	}
	return 0
}

func waitForStopJoin(ended <-chan struct{}) bool {
	// The callback is still blocked on permit. Observe end blocked in
	// notifyStops itself before allowing the callback to finish.
	stack := make([]byte, 32*1024)
	for {
		select {
		case <-ended:
			return false
		default:
		}
		n := runtime.Stack(stack, true)
		for goroutine := range bytes.SplitSeq(stack[:n], []byte("\n\n")) {
			header, frames, _ := bytes.Cut(goroutine, []byte{'\n'})
			frame, _, _ := bytes.Cut(frames, []byte{'\n'})
			if bytes.HasSuffix(header, []byte(" [chan receive]:")) && bytes.Contains(frame, []byte(".notifyStops.")) {
				return true
			}
		}
		if n == len(stack) {
			stack = make([]byte, len(stack)*2)
		}
		runtime.Gosched()
	}
}

func readStopProbe(reader io.Reader, want byte) bool {
	var observed [1]byte
	_, err := io.ReadFull(reader, observed[:])
	return err == nil && observed[0] == want
}

func writeStopProbe(writer io.Writer, value byte) bool {
	n, err := writer.Write([]byte{value})
	return err == nil && n == 1
}

func TestHostHandoverStop(t *testing.T) {
	t.Run("context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if !stopPreventsExecution(ctx, make(chan os.Signal, 1)) {
			t.Fatal("a cancelled context did not prevent execution and finish cleanly")
		}
	})
	t.Run("buffer", func(t *testing.T) {
		for _, name := range []string{"live", "cancelled"} {
			t.Run(name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if name == "cancelled" {
					cancel()
				}
				stops := make(chan os.Signal, 1)
				stops <- syscall.SIGTERM
				if !stopPreventsExecution(ctx, stops) || len(stops) != 0 {
					t.Fatal("a buffered stop was not consumed before a clean cancelled result")
				}
			})
		}
	})
	t.Run("join", func(t *testing.T) {
		child, acks := startHandoverProbe(t, copyStopProbe(t), []string{stopProbeEnv}, nil)
		waitProbeByte(t, acks, 'r')
		if child.command.Process.Signal(syscall.SIGTERM) != nil {
			t.Fatal("could not signal the isolated receiver")
		}
		waitProbeByte(t, acks, 'c')
		writeProbePermit(t, child, 's')
		waitProbeByte(t, acks, 'b')
		permitProbe(t, child)
		waitProbeByte(t, acks, 'd')
		assertHostResult(t, child.wait(t), 0, "", "")
		checkProbeOutputEnd(t, acks)
	})

	t.Run("quiet", func(t *testing.T) {
		for _, name := range []string{"error", "nil"} {
			t.Run(name, func(t *testing.T) { requireExecutionProbe(t, "quiet_"+name) })
		}
	})

	t.Run("after_looks", func(t *testing.T) {
		probe := copyStopProbe(t)
		child, acks := startHandoverProbe(t, probe, []string{stopProbePrefix + "after_looks"}, nil)
		waitProbeByte(t, acks, 'e')
		if child.command.Process.Signal(syscall.SIGTERM) != nil || !child.waitForExit() {
			t.Fatal("post-look execution interval did not end on TERM")
		}
		status, ok := child.command.ProcessState.Sys().(syscall.WaitStatus)
		if !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
			t.Fatal("post-look TERM did not take its default action")
		}
		checkProbeOutputEnd(t, acks)
		if child.stderr.Len() != 0 {
			t.Fatal("post-look TERM wrote a diagnostic")
		}
	})
	t.Run("new_image", func(t *testing.T) {
		t.Setenv("WITSELF_RUNTIME", "local")
		binary := buildHost(t)
		for _, name := range []string{"single", "repeated"} {
			t.Run(name, func(t *testing.T) {
				f := activateHostHandover(t, binary)
				seenShutdown := make(chan struct{})
				var stderr io.Writer
				if name == "repeated" {
					stderr = &shutdownReceiptProbe{started: seenShutdown}
				}
				child := startStagedHostWithStderr(t, f.entry, hostEnvironment(t, "local"), nil, stderr, f.root)
				waitForStopped(t, f.stagedHost, child)
				checkHandoverImage(t, child, f.next.Host, f.entry)
				requireHandoverBusy(t, f.root)
				if name == "single" {
					stopHandoverHost(t, f.root, child, syscall.SIGTERM)
					return
				}
				repeatHandoverStops(t, f.root, child, seenShutdown)
			})
		}
	})
	t.Run("vector", func(t *testing.T) {
		for _, name := range []string{"unit", "absent"} {
			t.Run(name, func(t *testing.T) { requireExecutionProbe(t, "vector_"+name) })
		}
	})
	t.Run("stop_defaults", func(t *testing.T) {
		requireExecutionProbe(t, "stop_defaults")
	})
	t.Run("mask_and_files", func(t *testing.T) {
		requireExecutionProbe(t, "mask_and_files")
	})
	t.Run("fallback", func(t *testing.T) {
		for _, name := range []string{"enosys", "einval", "eperm"} {
			t.Run(name, func(t *testing.T) { requireExecutionProbe(t, "fallback_"+name) })
		}
	})
}

func TestHostBadMarkerClosedStderr(t *testing.T) {
	cmd := exec.Command(buildHost(t), "bad-argument")
	cmd.Env = append(hostEnvironment(t, "local"), markerName+"=")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = hostHangLimit
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	reader, err := cmd.StderrPipe()
	if err != nil || reader.Close() != nil {
		t.Fatal("could not close the marker refusal's stderr reader")
	}
	child := &stagedProcess{command: cmd, done: make(chan struct{})}
	if cmd.Start() != nil {
		t.Fatal("could not start host with a closed stderr reader")
	}
	go func() {
		child.err = cmd.Wait()
		close(child.done)
	}()
	t.Cleanup(func() { child.stop(t) })
	result := child.wait(t)
	result.stdout = stdout.String()
	assertHostResult(t, result, 6, "", "")
}

func stopPreventsExecution(ctx context.Context, stops <-chan os.Signal) bool {
	calls := 0
	err := handOver(ctx, stops, "/unused", func(string, []string, []string) error {
		calls++
		return nil
	})
	var stderr bytes.Buffer
	return err == nil && calls == 0 && finish(ctx, &stderr, false, err) == 0 && stderr.Len() == 0
}

func copyStopProbe(t *testing.T) string {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal("could not locate the test executable")
	}
	raw, err := os.ReadFile(executable)
	probe := filepath.Join(t.TempDir(), "witself-service-host")
	if err != nil || os.WriteFile(probe, raw, 0700) != nil {
		t.Fatal("could not copy the isolated test executable")
	}
	return probe
}

func startHandoverProbe(t *testing.T, path string, environment []string, extra []*os.File) (*stagedProcess, *os.File) {
	t.Helper()
	acks, announce, err := os.Pipe()
	if err != nil {
		t.Fatal("could not open probe acknowledgment pipe")
	}
	t.Cleanup(func() { _ = acks.Close() })
	defer func() { _ = announce.Close() }()
	wait, permit, err := os.Pipe()
	if err != nil {
		t.Fatal("could not open probe permit pipe")
	}
	t.Cleanup(func() { _ = permit.Close() })
	defer func() { _ = wait.Close() }()
	cmd := exec.Command(path)
	cmd.Dir, cmd.Env = t.TempDir(), environment
	cmd.Stdin, cmd.Stdout = wait, announce
	cmd.ExtraFiles = extra
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = hostHangLimit
	child := &stagedProcess{command: cmd, permit: permit, done: make(chan struct{})}
	cmd.Stderr = &child.stderr
	if cmd.Start() != nil {
		t.Fatal("could not start the isolated handover probe")
	}
	go func() {
		child.err = cmd.Wait()
		close(child.done)
	}()
	t.Cleanup(func() { child.stop(t) })
	return child, acks
}

func waitProbeByte(t *testing.T, acks *os.File, want byte) {
	t.Helper()
	if acks.SetReadDeadline(time.Now().Add(hostHangLimit)) != nil || !readStopProbe(acks, want) {
		t.Fatalf("handover probe did not acknowledge barrier %q", want)
	}
}

func permitProbe(t *testing.T, child *stagedProcess) {
	t.Helper()
	writeProbePermit(t, child, 'g')
}

func writeProbePermit(t *testing.T, child *stagedProcess, permit byte) {
	t.Helper()
	if child.permit.SetWriteDeadline(time.Now().Add(hostHangLimit)) != nil || !writeStopProbe(child.permit, permit) {
		t.Fatalf("could not send handover permit %q", permit)
	}
}

func checkProbeOutputEnd(t *testing.T, acks *os.File) {
	t.Helper()
	var extra [1]byte
	if acks.SetReadDeadline(time.Now().Add(hostHangLimit)) != nil {
		t.Fatal("could not bound closure of the acknowledgment pipe")
	}
	if n, err := acks.Read(extra[:]); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatal("handover probe wrote unexpected stdout after its acknowledgments")
	}
}

func probeVectorEnvironment(mode string) []string {
	environment := []string{stopProbePrefix + mode, "WITSELF_RUNTIME=local", "VALUE_EMPTY=", "VALUE_SPACE=a b", "VALUE_EQUALS=a=b"}
	if mode == "vector_unit" {
		environment = append(environment, localcell.ServiceInstallationEnvironment+"="+handoverInstallation)
	}
	return environment
}

func requireExecutionProbe(t *testing.T, mode string) {
	t.Helper()
	environment := []string{stopProbePrefix + mode}
	if strings.HasPrefix(mode, "vector_") {
		environment = probeVectorEnvironment(mode)
	}
	file := openProbeFile(t, filepath.Join(t.TempDir(), "extra"))
	child, acks := startHandoverProbe(t, copyStopProbe(t), environment, []*os.File{file})
	assertHostResult(t, child.wait(t), 0, "", "")
	checkProbeOutputEnd(t, acks)
}

func hostExecutionProbe(mode, executable string) int {
	want := []string{stopProbePrefix + mode}
	if strings.HasPrefix(mode, "vector_") {
		want = probeVectorEnvironment(mode)
	}
	if !slices.Equal(os.Environ(), want) {
		return 90
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	switch mode {
	case "quiet_error", "quiet_nil", "after_looks":
		stops, end := notifyStops(cancel)
		end()
		if mode != "after_looks" {
			end()
			select {
			case <-stops:
				return 101
			default:
			}
		}
		calls := 0
		err := handOver(ctx, stops, executable, func(string, []string, []string) error {
			calls++
			if mode == "after_looks" && writeStopProbe(os.Stdout, 'e') {
				_ = readStopProbe(os.Stdin, 'g')
			}
			if mode == "quiet_nil" {
				return nil
			}
			return unix.ENOEXEC
		})
		if mode != "after_looks" && ctx.Err() == nil && calls == 1 && err == trust.ReasonHandoverFailed {
			return 0
		}
	case "vector_unit", "vector_absent":
		os.Args[0] = "original invocation with spaces"
		wantArgs := []string{os.Args[0]}
		calls := 0
		var matched bool
		err := handOver(ctx, nil, executable, func(path string, args, environment []string) error {
			calls++
			matched = path == executable && slices.Equal(args, wantArgs) &&
				slices.Equal(environment, append(slices.Clone(want), markerName+"=1"))
			return unix.ENOEXEC
		})
		if calls == 1 && matched && err == trust.ReasonHandoverFailed && slices.Equal(os.Environ(), want) {
			return 0
		}
	case "mask_and_files":
		return probeHandoverMask(ctx, executable)
	case "stop_defaults":
		return probeStopDefaults(ctx, executable, cancel)
	case "fallback_enosys", "fallback_einval", "fallback_eperm":
		return probeDescriptorFallback(mode)
	}
	return 91
}

const handoverHighFD = 30

func checkProbeFDs(high int, marked bool) bool {
	for _, fd := range []int{3, high} {
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		if err != nil || (flags&unix.FD_CLOEXEC != 0) != marked {
			return false
		}
	}
	return true
}

func probeHandoverMask(ctx context.Context, executable string) int {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var wanted, saved, initial unix.Sigset_t
	wanted.Val[0] = 1 << (unix.SIGUSR1 - 1)
	if unix.PthreadSigmask(unix.SIG_BLOCK, &wanted, &saved) != nil {
		return 92
	}
	defer func() { _ = unix.PthreadSigmask(unix.SIG_SETMASK, &saved, nil) }()
	if unix.PthreadSigmask(unix.SIG_SETMASK, nil, &initial) != nil || initial.Val[0]&wanted.Val[0] == 0 {
		return 92
	}
	high, err := unix.FcntlInt(0, unix.F_DUPFD, handoverHighFD)
	if err != nil {
		return 93
	}
	defer func() { _ = unix.Close(high) }()
	if !checkProbeFDs(high, false) {
		return 93
	}
	var standard [3]int
	for fd := range standard {
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		if err != nil {
			return 93
		}
		standard[fd] = flags
	}
	ready := false
	err = handOver(ctx, nil, executable, func(string, []string, []string) error {
		var current unix.Sigset_t
		ready = unix.PthreadSigmask(unix.SIG_SETMASK, nil, &current) == nil &&
			current == (unix.Sigset_t{}) && checkProbeFDs(high, true)
		for fd, want := range standard {
			flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
			ready = ready && err == nil && flags == want
		}
		return unix.ENOEXEC
	})
	var restored unix.Sigset_t
	if !ready || err != trust.ReasonHandoverFailed ||
		unix.PthreadSigmask(unix.SIG_SETMASK, nil, &restored) != nil || restored != initial {
		return 94
	}
	return 0
}

// caughtStops counts the three stops that a handler of this process catches.
func caughtStops() (int, bool) {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, false
	}
	for line := range strings.Lines(string(status)) {
		if mask, ok := strings.CutPrefix(line, "SigCgt:"); ok {
			caught, err := strconv.ParseUint(strings.TrimSpace(mask), 16, 64)
			count := 0
			for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
				count += int(caught >> (sig - 1) & 1)
			}
			return count, err == nil
		}
	}
	return 0, false
}

func probeStopDefaults(ctx context.Context, executable string, cancel context.CancelFunc) int {
	stops, end := notifyStops(cancel)
	end()
	if before, ok := caughtStops(); !ok || before != 3 {
		return 99
	}
	after, ok := -1, false
	err := handOver(ctx, stops, executable, func(string, []string, []string) error {
		after, ok = caughtStops()
		return unix.ENOEXEC
	})
	if !ok || after != 0 || err != trust.ReasonHandoverFailed {
		return 100
	}
	return 0
}

func probeDescriptorFallback(mode string) int {
	high, err := unix.FcntlInt(0, unix.F_DUPFD, handoverHighFD)
	if err != nil || !checkProbeFDs(high, false) {
		return 95
	}
	defer func() { _ = unix.Close(high) }()
	cause := map[string]error{"fallback_enosys": unix.ENOSYS, "fallback_einval": unix.EINVAL, "fallback_eperm": unix.EPERM}[mode]
	calls := 0
	valid := false
	err = protectDescriptors(func(first, last, flags uint) error {
		calls++
		valid = first == 3 && last == ^uint(0) && flags == unix.CLOSE_RANGE_CLOEXEC
		return cause
	})
	if !valid || calls != 1 {
		return 96
	}
	if cause == unix.EPERM {
		if err == cause && checkProbeFDs(high, false) {
			return 0
		}
		return 97
	}
	// ReadDir includes its own directory descriptor and closes it before the
	// sweep. The resulting EBADF is part of a successful fallback.
	if err != nil || !checkProbeFDs(high, true) {
		return 98
	}
	return 0
}

type shutdownReceiptProbe struct {
	pending []byte
	started chan struct{}
}

func (probe *shutdownReceiptProbe) Write(data []byte) (int, error) {
	if probe.started == nil {
		return len(data), nil
	}
	probe.pending = append(probe.pending, data...)
	for {
		line, rest, complete := bytes.Cut(probe.pending, []byte{'\n'})
		if !complete {
			return len(data), nil
		}
		probe.pending = rest
		if bytes.HasPrefix(line, []byte("service_shutdown ")) {
			close(probe.started)
			probe.started, probe.pending = nil, nil
			return len(data), nil
		}
	}
}

func repeatHandoverStops(t *testing.T, root string, child *stagedProcess, started <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), hostHangLimit)
	defer cancel()
	var owner *lockfile.Guard
	for {
		var err error
		owner, err = lockfile.AcquireExisting(ctx, root, ".owner.lock")
		if !errors.Is(err, lockfile.ErrBusy) {
			if err != nil {
				t.Fatal("could not hold the owner lock during replacement shutdown")
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	defer func() { _ = owner.Close() }()
	if child.command.Process.Signal(syscall.SIGTERM) != nil {
		t.Fatal("could not request replacement shutdown")
	}
	select {
	case <-started:
	case <-child.done:
		t.Fatal("replacement exited before acknowledging shutdown")
	case <-time.After(hostHangLimit):
		t.Fatal("replacement did not acknowledge shutdown while the owner lock was held")
	}
	for range 10 {
		if child.command.Process.Signal(syscall.SIGTERM) != nil {
			t.Fatal("replacement exited during repeated signals")
		}
		time.Sleep(50 * time.Millisecond)
	}
	requireHandoverBusy(t, root)
	if child.exited() || owner.Close() != nil {
		t.Fatal("replacement did not wait for the owner lock")
	}
	requireHostShutdown(t, root, child)
}

func imageProbeEnvironment(previous, next, entry string, files [2]string, unitID *string) []string {
	result := []string{
		stopProbePrefix + "images", "WITSELF_RUNTIME=local",
		"WITSELF_TEST_PREVIOUS=" + previous, "WITSELF_TEST_ACTIVATED=" + next, "WITSELF_TEST_ENTRY=" + entry,
		"WITSELF_TEST_LOW_FILE=" + files[0], "WITSELF_TEST_HIGH_FILE=" + files[1],
		"WITSELF_TEST_VALUE=a b=c", "WITSELF_TEST_EMPTY=",
	}
	if unitID != nil {
		result = append(result, "WITSELF_TEST_UNIT_ID="+*unitID, localcell.ServiceInstallationEnvironment+"="+*unitID)
	}
	return result
}

func probeOwnsInheritedFD(path string, fd int) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	candidate, fdErr := os.Stat(filepath.Join("/proc/self/fd", strconv.Itoa(fd)))
	if errors.Is(fdErr, os.ErrNotExist) {
		return false, nil
	}
	return fdErr == nil && os.SameFile(info, candidate), fdErr
}

func hostImageProbe(executable string) int {
	previous, next, entry := os.Getenv("WITSELF_TEST_PREVIOUS"), os.Getenv("WITSELF_TEST_ACTIVATED"), os.Getenv("WITSELF_TEST_ENTRY")
	if entry == "" || os.Args[0] != entry || previous == next {
		return 70
	}
	var unitID *string
	if id, ok := os.LookupEnv("WITSELF_TEST_UNIT_ID"); ok {
		unitID = &id
	}
	files := [2]string{os.Getenv("WITSELF_TEST_LOW_FILE"), os.Getenv("WITSELF_TEST_HIGH_FILE")}
	want := imageProbeEnvironment(previous, next, entry, files, unitID)
	var ack byte
	switch executable {
	case previous:
		ack = 't'
		fd, err := unix.FcntlInt(4, unix.F_DUPFD, handoverHighFD)
		if err != nil || fd != handoverHighFD || unix.Close(4) != nil {
			return 70
		}
	case next:
		ack = 's'
		want = append(want, markerName+"=1")
	default:
		return 70
	}
	for i, fd := range []int{3, handoverHighFD} {
		same, err := probeOwnsInheritedFD(files[i], fd)
		if err != nil || same != (executable == previous) {
			return 71
		}
	}
	if !slices.Equal(os.Environ(), want) || !writeStopProbe(os.Stdout, ack) || !readStopProbe(os.Stdin, 'g') {
		return 72
	}
	code := run(os.Args[1:], os.Stdout, os.Stderr)
	if _, ok := os.LookupEnv(markerName); ok {
		return 73
	}
	return code
}

func startImageBarriers(t *testing.T, f hostHandoverFixture, unitID *string) (*stagedProcess, *os.File, string) {
	t.Helper()
	dir := t.TempDir()
	files := [2]string{filepath.Join(dir, "low"), filepath.Join(dir, "high")}
	extra := []*os.File{openProbeFile(t, files[0]), openProbeFile(t, files[1])}
	child, acks := startHandoverProbe(t, f.entry, imageProbeEnvironment(f.host, f.next.Host, f.entry, files, unitID), extra)
	waitProbeByte(t, acks, 't')
	checkHandoverImage(t, child, f.host, f.entry)
	return child, acks, liveProcessIdentity(t, child.command.Process.Pid)
}

func openProbeFile(t *testing.T, path string) *os.File {
	t.Helper()
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal("could not open an inherited fixture file")
	}
	t.Cleanup(func() { _ = file.Close() })
	return file
}

func reachActivatedBarrier(t *testing.T, f hostHandoverFixture, child *stagedProcess, acks *os.File, identity string) {
	t.Helper()
	permitProbe(t, child)
	waitProbeByte(t, acks, 's')
	checkHandoverImage(t, child, f.next.Host, f.entry)
	if liveProcessIdentity(t, child.command.Process.Pid) != identity {
		t.Fatal("the two images did not share one process identity")
	}
}

func TestHostHandoverGap(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "local")
	f := activateHostHandover(t, copyStopProbe(t))
	before := fixtureTree(t, f.root)
	child, acks, identity := startImageBarriers(t, f, nil)
	reachActivatedBarrier(t, f, child, acks, identity)
	guard, err := lockfile.AcquireExisting(t.Context(), f.root, ".service-host.lock")
	if err != nil {
		t.Fatal("writer could not take the lifetime lock after the old image ended")
	}
	defer func() { _ = guard.Close() }()
	permitProbe(t, child)
	assertHostResult(t, child.wait(t), 7, "", hostBusy)
	checkProbeOutputEnd(t, acks)
	assertFixtureTree(t, f.root, before)
	if guard.Close() != nil {
		t.Fatal("could not close the writer's lifetime lock")
	}
	requireHostLockFree(t, f.root)
}

func TestHostHandoverUnitIdentity(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "local")
	probe := copyStopProbe(t)
	for _, name := range []string{"wrong", "empty", "damaged", "correct", "absent"} {
		t.Run(name, func(t *testing.T) {
			f := activateHostHandover(t, probe)
			wrong, empty, correct := "lc_abcdefghijklmnox", "", handoverInstallation
			id := map[string]*string{"wrong": &wrong, "empty": &empty, "damaged": &wrong, "correct": &correct}[name]
			if name == "damaged" {
				if os.Chmod(f.next.Host, 0400) != nil {
					t.Fatal("could not prevent executing the activated host")
				}
				requireHandoverExecutionAttempt(t, f)
			}
			before := fixtureTree(t, f.root)
			child, acks, identity := startImageBarriers(t, f, id)
			switch name {
			case "damaged":
				permitProbe(t, child)
				assertHostResult(t, child.wait(t), 6, "", startRefused+"handover_failed\n")
			case "wrong", "empty":
				reachActivatedBarrier(t, f, child, acks, identity)
				permitProbe(t, child)
				assertHostResult(t, child.wait(t), 6, "", "localcell: installation identity differs\n")
			default:
				reachActivatedBarrier(t, f, child, acks, identity)
				permitProbe(t, child)
				requireStoppedImage(t, f.stagedHost, child, f.next.Host, f.entry)
				stopHandoverHost(t, f.root, child, syscall.SIGTERM)
			}
			checkProbeOutputEnd(t, acks)
			if name != "correct" && name != "absent" {
				assertFixtureTree(t, f.root, before)
				requireHostLockFree(t, f.root)
			}
		})
	}
}

type handoverFileIdentity struct {
	device, inode uint64
	owner, group  uint32
	mode          fs.FileMode
}

func handoverFileIdentities(t *testing.T, f hostHandoverFixture) map[string]handoverFileIdentity {
	t.Helper()
	identities := make(map[string]handoverFileIdentity)
	for name, path := range map[string]string{
		"entry":            f.entry,
		"binding":          filepath.Join(f.root, "service", servicebinding.FileName),
		"descriptor":       filepath.Join(f.root, "service", "descriptor.json"),
		"predecessor host": f.host,
		"activated host":   f.next.Host,
	} {
		info, err := os.Lstat(path)
		if name == "binding" && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatalf("could not stat the handover %s", name)
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			t.Fatalf("could not read the handover %s identity", name)
		}
		identities[name] = handoverFileIdentity{stat.Dev, stat.Ino, stat.Uid, stat.Gid, info.Mode()}
	}
	return identities
}

func assertHandoverFileIdentities(t *testing.T, f hostHandoverFixture, before map[string]handoverFileIdentity) {
	t.Helper()
	after := handoverFileIdentities(t, f)
	for name, identity := range before {
		if after[name] != identity {
			t.Errorf("service host changed the identity of the handover %s", name)
		}
	}
	if len(before) != len(after) {
		t.Error("service host changed the presence of a handover file")
	}
}

func TestHostHandoverTree(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "local")
	probe := copyStopProbe(t)
	for _, name := range []string{"active_binding", "predecessor_binding", "binding_absent"} {
		t.Run(name, func(t *testing.T) {
			f := activateHostHandover(t, probe)
			setHandoverBinding(t, f, name)
			before := fixtureTree(t, f.root)
			identities := handoverFileIdentities(t, f)
			child, acks, identity := startImageBarriers(t, f, nil)
			reachActivatedBarrier(t, f, child, acks, identity)
			assertHandoverFileIdentities(t, f, identities)
			assertFixtureTree(t, f.root, before)
			requireHostLockFree(t, f.root)
			permitProbe(t, child)
			if name != "binding_absent" {
				requireStoppedImage(t, f.stagedHost, child, f.next.Host, f.entry)
				stopHandoverHost(t, f.root, child, syscall.SIGTERM)
			} else {
				assertHostResult(t, child.wait(t), 6, "", startRefused+"service_mismatch\n")
				assertFixtureTree(t, f.root, before)
				requireHostLockFree(t, f.root)
			}
			assertHandoverFileIdentities(t, f, identities)
			checkProbeOutputEnd(t, acks)
		})
	}
}

func TestHostHandoverBadEntry(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "local")
	probe := copyStopProbe(t)
	for _, name := range []string{"absent", "foreign"} {
		t.Run(name, func(t *testing.T) {
			f := activateHostHandover(t, probe)
			setHandoverBinding(t, f, "binding_absent")
			child, acks, identity := startImageBarriers(t, f, nil)
			setTestHostEntry(t, f, name)
			before := fixtureTree(t, f.root)
			reachActivatedBarrier(t, f, child, acks, identity)
			assertFixtureTree(t, f.root, before)
			requireHostLockFree(t, f.root)
			permitProbe(t, child)
			assertHostResult(t, child.wait(t), 6, "", entryRefused)
			checkProbeOutputEnd(t, acks)
			assertFixtureTree(t, f.root, before)
			requireHostLockFree(t, f.root)
		})
	}
}
