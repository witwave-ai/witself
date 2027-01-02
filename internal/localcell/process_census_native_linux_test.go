//go:build linux

package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const (
	censusStarterArgument = "--census-starter"
	censusAskArgument     = "--census-ask"
	censusHiddenArgument  = "--census-hidden"
)

// The helpers of these rows run before the test main, like the launch helper.
func init() {
	if len(os.Args) < 3 {
		return
	}
	switch os.Args[1] {
	case censusStarterArgument:
		censusStarterMain(os.Args[2], os.Args[3])
	case censusAskArgument:
		c, err := New(Config{Root: os.Args[2]})
		if err != nil {
			os.Exit(1)
		}
		result, err := censusAsk(context.Background(), c)
		if err != nil || json.NewEncoder(os.Stdout).Encode(result) != nil {
			os.Exit(1)
		}
		os.Exit(0)
	case censusHiddenArgument:
		if unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0) != nil {
			os.Exit(1)
		}
		fmt.Println("ready")
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(0)
	}
}

// censusStarterMain is the host that is killed: it holds the host lock and, in
// Start, both operation locks, and starts PostgreSQL as every host does.
func censusStarterMain(root, pgbin string) {
	c, err := New(Config{Root: root, Binaries: Binaries{PostgresDir: pgbin}})
	if err != nil {
		os.Exit(1)
	}
	host, err := openLockFile(context.Background(), c.path(".service-host.lock"), true)
	if err != nil || lockFile(host) != nil {
		os.Exit(1)
	}
	// The first start of a program in a Go process also forks a child that only
	// probes the kernel. The signal tells the tracer that this is over.
	if exec.Command("/bin/true").Run() != nil || syscall.Kill(os.Getpid(), syscall.SIGUSR2) != nil {
		os.Exit(1)
	}
	err = c.Start(context.Background())
	runtime.KeepAlive(host)
	if err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

// censusWholeNamespace answers for the one question that a container cannot: no
// process of these rows lives outside the namespace of the test.
type censusWholeNamespace struct{ processCensusProc }

func (r censusWholeNamespace) link(path string) (string, error) {
	if path == "/proc/self/ns/pid" {
		return processInitialNamespace, nil
	}
	return r.processCensusProc.link(path)
}

// censusAsk is processCensus, in a nested namespace without its refusal there.
func censusAsk(ctx context.Context, c *Cell) (censusResult, error) {
	if namespace, err := os.Readlink("/proc/self/ns/pid"); err == nil && namespace == processInitialNamespace {
		return c.processCensus(ctx)
	}
	return c.processSurvey(censusWholeNamespace{}).run(ctx)
}

func censusExpect(t *testing.T, c *Cell, when string, answer censusAnswer, pid int, fact string) censusResult {
	t.Helper()
	result, err := censusAsk(t.Context(), c)
	if err != nil {
		t.Fatalf("%s: the census failed: %v", when, err)
	}
	if result.Answer != answer || pid != 0 && result.PID != pid || fact != "" && result.Fact != fact {
		t.Fatalf("%s: the census said %+v, want %s of process %d by %q", when, result, answer, pid, fact)
	}
	return result
}

// censusProcess is a process that a row started. Its descriptor was opened while
// the process could not be gone, so a signal never meets another one.
type censusProcess struct{ pid, fd int }

func censusHold(t *testing.T, pid int) censusProcess {
	t.Helper()
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		t.Fatalf("cannot hold process %d of this test: %v", pid, err)
	}
	p := censusProcess{pid, fd}
	t.Cleanup(func() {
		_ = unix.PidfdSendSignal(p.fd, unix.SIGKILL, nil, 0)
		if !p.gone(10 * time.Second) {
			t.Errorf("process %d of this test did not end", p.pid)
		}
		_ = unix.Close(p.fd)
	})
	return p
}

func (p censusProcess) signal(t *testing.T, signal unix.Signal) {
	t.Helper()
	if err := unix.PidfdSendSignal(p.fd, signal, nil, 0); err != nil {
		t.Fatalf("cannot signal process %d of this test: %v", p.pid, err)
	}
}

func (p censusProcess) gone(wait time.Duration) bool {
	for deadline := time.Now().Add(wait); ; {
		ready, err := unix.Poll([]unix.PollFd{{Fd: int32(p.fd), Events: unix.POLLIN}}, max(0, int(time.Until(deadline).Milliseconds())))
		if err != nil && errors.Is(err, unix.EINTR) {
			continue
		}
		return err == nil && ready == 1
	}
}

func censusWait(t *testing.T, what string, done func() bool) time.Duration {
	t.Helper()
	start := time.Now()
	for !done() {
		if time.Since(start) > 30*time.Second {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(time.Millisecond)
	}
	return time.Since(start)
}

func censusState(pid int) string {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		return ""
	}
	_, rest, _ := strings.Cut(string(data), "\nState:")
	return strings.TrimSpace(rest)[:1]
}

// censusCell is an installed, stopped cell with a real database folder.
func censusCell(t *testing.T) (*Cell, *Manifest) {
	t.Helper()
	pgbin := os.Getenv("WITSELF_LOCALCELL_PGBIN")
	if pgbin == "" {
		_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: no PostgreSQL binaries\n", t.Name())
		t.Skip("no PostgreSQL binaries")
	}
	if os.Geteuid() == 0 {
		_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: PostgreSQL refuses root\n", t.Name())
		t.Skip("PostgreSQL refuses root")
	}
	c, m := unitCell(t)
	c.cfg.Timeout, c.cfg.Binaries.PostgresDir = 30*time.Second, pgbin
	ports, err := c.allocateAvailablePorts(Ports{}, "")
	if err != nil {
		t.Fatal(err)
	}
	m.Ports = ports
	if err := errors.Join(writeAtomic(c.path("manifest.json"), m, nil), c.makePassword()); err != nil {
		t.Fatal(err)
	}
	initdb := exec.CommandContext(t.Context(), filepath.Join(pgbin, "initdb"), "-D", c.path("pg"), "-U", m.Role, "--auth=trust", "--encoding=UTF8", "--locale=C", "--no-sync")
	initdb.Env = append([]string{"PATH=" + pgbin, "LC_ALL=C"}, censusAccount(t)...)
	if output, err := initdb.CombinedOutput(); err != nil {
		t.Fatalf("initdb: %v\n%s", err, output)
	}
	if err := c.configurePostgres(m); err != nil {
		t.Fatal(err)
	}
	return c, m
}

// censusAccount names this user for initdb in a container that has no entry for
// it but brings the wrapper for that. USER alone satisfies only Go.
func censusAccount(t *testing.T) []string {
	t.Helper()
	uid := strconv.Itoa(os.Geteuid())
	accounts, _ := os.ReadFile("/etc/passwd")
	wrapper, _ := filepath.Glob("/usr/lib/*/libnss_wrapper.so")
	if len(wrapper) != 1 || strings.Contains(string(accounts), ":x:"+uid+":") {
		return nil
	}
	dir := t.TempDir()
	passwd, group := filepath.Join(dir, "passwd"), filepath.Join(dir, "group")
	if err := errors.Join(os.WriteFile(passwd, []byte("t:x:"+uid+":"+uid+"::/tmp:/bin/false\n"), 0o600), os.WriteFile(group, []byte("t:x:"+uid+":\n"), 0o600)); err != nil {
		t.Fatal(err)
	}
	return []string{"LD_PRELOAD=" + wrapper[0], "NSS_WRAPPER_PASSWD=" + passwd, "NSS_WRAPPER_GROUP=" + group}
}

// The places at which a start is cut. The kernel stops the process there for its
// tracer: a new process before its first instruction, a program before its own.
const (
	censusCutHost     = "host_child"     // after the host's fork, before the exec of pg_ctl
	censusCutPgCtl    = "pg_ctl"         // pg_ctl, before its first instruction
	censusCutChild    = "pg_ctl_child"   // after pg_ctl's fork, before the exec of the shell
	censusCutShell    = "shell"          // the shell, before the exec of postgres
	censusCutPostgres = "postgres_early" // postgres, before postmaster.pid
)

// censusCut starts a host, stops the process at the place, kills the host and,
// when it is not the one, pg_ctl, and leaves the process stopped and untraced.
func censusCut(t *testing.T, c *Cell, place string) censusProcess {
	t.Helper()
	pid, err := 0, error(nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread() // a tracer is one thread; this one ends with the goroutine
		pid, err = censusTrace(c, place)
	}()
	<-done
	if err != nil {
		t.Fatalf("%s: %v", place, err)
	}
	p := censusHold(t, pid)
	censusWait(t, "the cut process did not stop", func() bool { return censusState(pid) == "T" })
	return p
}

func censusTrace(c *Cell, place string) (int, error) {
	self, err := os.Executable()
	if err != nil {
		return 0, err
	}
	starter := exec.Command(self, censusStarterArgument, c.cfg.Root, c.cfg.Binaries.PostgresDir)
	starter.Env, starter.Dir = []string{"HOME=" + c.path("home")}, "/"
	starter.SysProcAttr = &syscall.SysProcAttr{Ptrace: true}
	if err := starter.Start(); err != nil {
		return 0, err
	}
	host, pgctl, child := starter.Process.Pid, 0, 0
	_ = starter.Process.Release()
	next := func() (int, syscall.WaitStatus, error) {
		for {
			var status syscall.WaitStatus
			pid, err := syscall.Wait4(-1, &status, syscall.WALL|syscall.WNOTHREAD, nil)
			if err != syscall.EINTR {
				return pid, status, err
			}
		}
	}
	if pid, status, err := next(); err != nil || pid != host || !status.Stopped() {
		return 0, fmt.Errorf("the host did not stop at its start: %v", err)
	}
	if err := syscall.PtraceSetOptions(host, syscall.PTRACE_O_TRACEFORK|syscall.PTRACE_O_TRACEVFORK|syscall.PTRACE_O_TRACECLONE|syscall.PTRACE_O_TRACEEXEC); err != nil {
		return 0, err
	}
	const born = "born"
	kind, waiting, execs := map[int]string{host: "host"}, map[int]bool{}, map[int]int{}
	// arrived gives the place at which a process stands after its event.
	arrived := func(pid int, event string) string {
		switch {
		case event == born && pid == pgctl:
			return censusCutHost
		case event == born && pid == child:
			return censusCutChild
		case event == born:
			return ""
		case pid == pgctl:
			return censusCutPgCtl
		case pid == child && execs[pid] == 1:
			return censusCutShell
		case pid == child:
			return censusCutPostgres
		}
		return ""
	}
	target, starts := 0, false
	if err := syscall.PtraceCont(host, 0); err != nil {
		return 0, err
	}
	for target == 0 {
		pid, status, err := next()
		if err != nil {
			return 0, err
		}
		if !status.Stopped() {
			if pid == host {
				return 0, errors.New("the host ended before the place")
			}
			continue
		}
		at, signal := "", 0
		switch event := status.TrapCause(); {
		case event == syscall.PTRACE_EVENT_CLONE || event == syscall.PTRACE_EVENT_FORK || event == syscall.PTRACE_EVENT_VFORK:
			message, err := syscall.PtraceGetEventMsg(pid)
			if err != nil {
				return 0, err
			}
			created := int(message)
			switch {
			case event == syscall.PTRACE_EVENT_CLONE:
				kind[created] = kind[pid]
			case kind[pid] == "host" && starts && pgctl == 0:
				pgctl, kind[created] = created, "pg_ctl"
			case pid == pgctl && event == syscall.PTRACE_EVENT_FORK:
				// pg_ctl asks postgres for its version through a vfork first.
				child, kind[created] = created, "child"
			default:
				kind[created] = "other"
			}
			if waiting[created] {
				if arrived(created, born) == place {
					target = created
				} else if err := syscall.PtraceCont(created, 0); err != nil {
					return 0, err
				}
			}
		case event == syscall.PTRACE_EVENT_EXEC:
			execs[pid]++
			at = arrived(pid, "exec")
		case status.StopSignal() == syscall.SIGSTOP && !waiting[pid] && pid != host:
			waiting[pid] = true
			if kind[pid] == "" {
				continue // its parent's event comes next
			}
			at = arrived(pid, born)
		case kind[pid] == "host" && status.StopSignal() == syscall.SIGUSR2:
			starts = true
		default:
			signal = int(status.StopSignal())
		}
		if at == place && at != "" {
			target = pid
			break
		}
		if err := syscall.PtraceCont(pid, signal); err != nil && err != syscall.ESRCH {
			return 0, err
		}
	}
	remaining := map[int]bool{host: true}
	if pgctl != 0 && pgctl != target {
		remaining[pgctl] = true
	}
	for pid := range remaining {
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			return 0, err
		}
	}
	for len(remaining) > 0 {
		pid, status, err := next()
		if err != nil {
			return 0, err
		}
		if status.Exited() || status.Signaled() {
			delete(remaining, pid)
		} else if pid != target {
			_ = syscall.PtraceCont(pid, 0)
		}
	}
	// The pending stop takes effect when the tracer lets go.
	if err := syscall.Kill(target, syscall.SIGSTOP); err != nil {
		return 0, err
	}
	return target, syscall.PtraceDetach(target)
}

// censusSpeaks names every fact of a process that speaks for the root, also
// those that the census does not read.
func censusSpeaks(c *Cell, pid int) []string {
	dir := "/proc/" + strconv.Itoa(pid)
	s := c.processSurvey(processCensusProc{})
	var facts []string
	for _, name := range []string{"cwd", "exe", "root"} {
		if text, err := os.Readlink(dir + "/" + name); err == nil && s.inside(text) {
			facts = append(facts, name)
		}
	}
	if command, err := os.ReadFile(dir + "/cmdline"); err == nil && s.named(command) {
		facts = append(facts, "cmdline")
	}
	if maps, err := os.ReadFile(dir + "/maps"); err == nil && strings.Contains(string(maps), " "+c.cfg.Root+"/") {
		facts = append(facts, "maps")
	}
	open, _ := os.ReadDir(dir + "/fd")
	for _, entry := range open {
		if text, err := os.Readlink(dir + "/fd/" + entry.Name()); err == nil && s.inside(text) {
			facts = append(facts, "fd")
			break
		}
	}
	return facts
}

// censusStopped requires that every record of the cell says stopped.
func censusStopped(t *testing.T, c *Cell) {
	t.Helper()
	inspection, err := c.Inspect(t.Context())
	if err != nil || inspection.Locked || inspection.Interrupted != nil || inspection.JournalTailIncomplete || !inspection.Manifest.Installed {
		t.Fatalf("the records do not say stopped: %v", err)
	}
	for component, state := range inspection.Processes {
		if state.Alive {
			t.Fatalf("the records name a live %s", component)
		}
	}
	if err := c.verifyAll(t.Context()); err != nil {
		t.Fatalf("the records are refused: %v", err)
	}
}

// censusPostmaster waits until postgres has written its number into the folder.
func censusPostmaster(t *testing.T, c *Cell) censusProcess {
	t.Helper()
	pid := 0
	censusWait(t, "postgres did not write postmaster.pid", func() bool {
		found, err := c.postmaster(t.Context())
		pid = found
		return err == nil && found != 0
	})
	return censusHold(t, pid)
}

// The counterexample: a start is cut before postmaster.pid, a repair closes the
// journal, every record says stopped, and the child still lives. The census finds
// it. Woken afterwards, it writes into the folder that a copy would have read.
func TestProcessCensusCutStart(t *testing.T) {
	for _, place := range []string{censusCutPgCtl, censusCutChild, censusCutShell, censusCutPostgres} {
		t.Run(place, func(t *testing.T) {
			c, _ := censusCell(t)
			censusExpect(t, c, "before the start", censusEmpty, 0, "")
			p := censusCut(t, c, place)
			if inspection, err := c.Inspect(t.Context()); err != nil || inspection.Interrupted == nil || inspection.Interrupted.Step != "postgres" {
				t.Fatalf("the cut start left no open journal: %v", err)
			}
			if err := c.Repair(t.Context()); err != nil {
				t.Fatalf("the repair refused: %v", err)
			}
			censusStopped(t, c)
			for _, name := range []string{"pg/postmaster.pid", "run/postgres.json"} {
				if _, err := os.Lstat(c.path(filepath.FromSlash(name))); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the cut was too late: %s exists", name)
				}
			}
			t.Logf("facts that speak: %v", censusSpeaks(c, p.pid))
			censusExpect(t, c, "with the child asleep", censusFound, p.pid, censusFactFolder)

			p.signal(t, unix.SIGCONT)
			start := time.Now()
			postmaster := censusPostmaster(t, c)
			t.Logf("postmaster.pid was written %v after the wake-up", time.Since(start).Round(time.Millisecond))
			censusExpect(t, c, "with the child awake", censusFound, 0, censusFactFolder)

			postmaster.signal(t, unix.SIGQUIT)
			if !postmaster.gone(20*time.Second) || !p.gone(20*time.Second) {
				t.Fatal("the woken database did not end")
			}
			censusExpect(t, c, "after the child", censusEmpty, 0, "")
		})
	}
}

// A child of the host before its exec holds copies of the three locks, so neither
// a repair nor a later command gets as far as a census. After the exec the locks
// are free and the census finds what runs.
func TestProcessCensusHostChildHoldsLocks(t *testing.T) {
	c, _ := censusCell(t)
	p := censusCut(t, c, censusCutHost)
	host := func() error {
		f, err := openLockFile(t.Context(), c.path(".service-host.lock"), false)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		return lockFile(f)
	}
	if err := c.Repair(t.Context()); !errors.Is(err, ErrLocked) {
		t.Fatalf("the repair met no operation lock: %v", err)
	}
	if err := host(); !errors.Is(err, ErrLocked) {
		t.Fatalf("the host lock is free: %v", err)
	}
	t.Logf("facts that speak before the exec: %v", censusSpeaks(c, p.pid))
	p.signal(t, unix.SIGCONT)
	censusWait(t, "the exec did not release the locks", func() bool { return host() == nil })
	lock, err := c.own(t.Context(), false)
	if err != nil {
		t.Fatalf("the operation locks are held after the exec: %v", err)
	}
	censusExpect(t, c, "after the exec", censusFound, 0, censusFactFolder)
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	postmaster := censusPostmaster(t, c)
	postmaster.signal(t, unix.SIGQUIT)
	if !postmaster.gone(20*time.Second) || !p.gone(20*time.Second) {
		t.Fatal("the woken database did not end")
	}
	censusExpect(t, c, "after the database", censusEmpty, 0, "")
}

// censusChildren holds the children of a process by the name they show.
func censusChildren(t *testing.T, parent int) map[string]censusProcess {
	t.Helper()
	children := map[string]censusProcess{}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		status, err := os.ReadFile("/proc/" + entry.Name() + "/status")
		if err != nil || !strings.Contains(string(status), "\nPPid:\t"+strconv.Itoa(parent)+"\n") {
			continue
		}
		title, _ := os.ReadFile("/proc/" + entry.Name() + "/cmdline")
		children[strings.TrimSpace(strings.Trim(string(title), "\x00"))] = censusHold(t, pid)
	}
	return children
}

// A child of postgres that outlives it: postmaster.pid and the record name a dead
// process, and the title of the child names nothing.
func TestProcessCensusOrphans(t *testing.T) {
	for _, name := range []string{"checkpointer", "SELECT"} {
		t.Run(name, func(t *testing.T) {
			c, m := censusCell(t)
			if err := c.startPostgres(t.Context(), m); err != nil {
				t.Fatal(err)
			}
			pid, err := c.postmaster(t.Context())
			if err != nil || pid == 0 {
				t.Fatal("no postmaster")
			}
			postmaster := censusHold(t, pid)
			client := exec.Command(filepath.Join(c.cfg.Binaries.PostgresDir, "psql"), "-X", "-h", "127.0.0.1", "-p", strconv.Itoa(m.Ports.Postgres), "-U", m.Role, "-d", "postgres", "-c", "SELECT pg_sleep(600)")
			client.Env = []string{"HOME=/", "LC_ALL=C"}
			client.Dir = "/"
			if err := client.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = client.Process.Kill(); _ = client.Wait() }()
			var children map[string]censusProcess
			var orphan censusProcess
			censusWait(t, "the backend did not appear", func() bool {
				children = censusChildren(t, pid)
				for title, child := range children {
					// Before its title a child still shows the path of this row.
					if strings.HasPrefix(title, "postgres: ") && strings.Contains(title, name) {
						orphan = child
					}
				}
				return orphan.pid != 0 && len(children) >= 5
			})
			orphan.signal(t, unix.SIGSTOP)
			censusWait(t, "the child did not stop", func() bool { return censusState(orphan.pid) == "T" })
			postmaster.signal(t, unix.SIGKILL)
			if !postmaster.gone(10 * time.Second) {
				t.Fatal("the postmaster did not end")
			}
			for _, child := range children {
				if child.pid != orphan.pid && !child.gone(20*time.Second) {
					t.Fatal("a running child outlived the postmaster")
				}
			}
			censusStopped(t, c)
			t.Logf("facts that speak: %v", censusSpeaks(c, orphan.pid))
			censusExpect(t, c, "with the orphan", censusFound, orphan.pid, censusFactFolder)
			orphan.signal(t, unix.SIGCONT)
			if !orphan.gone(20 * time.Second) {
				orphan.signal(t, unix.SIGKILL)
				_ = orphan.gone(10 * time.Second)
			}
			censusExpect(t, c, "after the orphan", censusEmpty, 0, "")
		})
	}
}

// censusRun starts a program of a row and waits until it stands in its folder.
func censusRun(t *testing.T, dir, program string, args ...string) censusProcess {
	t.Helper()
	cmd := exec.Command(program, args...)
	cmd.Dir, cmd.Env = dir, []string{}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := censusHold(t, cmd.Process.Pid)
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return p
}

func censusCopy(t *testing.T, program, dir string) string {
	t.Helper()
	from, err := exec.LookPath(program)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	to := filepath.Join(dir, "program")
	if err := os.WriteFile(to, data, 0o700); err != nil { //nolint:gosec // a program of this row
		t.Fatal(err)
	}
	return to
}

// censusSmallCell is a cell whose folder is not the end of a random name, so that
// a neighbour can be put beside it.
func censusSmallCell(t *testing.T) *Cell {
	t.Helper()
	unit, _ := unitCell(t)
	root := filepath.Join(unit.cfg.Root, "tmp", "cell")
	c, err := New(Config{Root: root})
	if err == nil {
		err = c.validateRoot(true)
	}
	if err == nil {
		err = c.layout()
	}
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Another installation whose path begins with the same text is not this one, by
// none of the three facts, and each fact alone names a process of this one.
func TestProcessCensusNeighbours(t *testing.T) {
	for _, suffix := range []string{"2", "-old", " (copy)", " (deleted)"} {
		t.Run(contractRowName("beside"+suffix), func(t *testing.T) {
			c := censusSmallCell(t)
			beside := c.cfg.Root + suffix
			if err := os.Mkdir(beside, 0o700); err != nil {
				t.Fatal(err)
			}
			log := filepath.Join(beside, "log")
			if err := os.WriteFile(log, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			censusRun(t, beside, censusCopy(t, "tail", beside), "-f", log)
			censusExpect(t, c, "with a neighbour", censusEmpty, 0, "")
		})
	}
	for _, row := range []struct{ name, fact string }{
		{"folder", censusFactFolder}, {"folder_deleted", censusFactFolder},
		{"program", censusFactProgram}, {"program_deleted", censusFactProgram},
		{"tail_on_the_log", censusFactArgument},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := censusSmallCell(t)
			dir := c.path("tmp", "inner")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			var p censusProcess
			switch row.name {
			case "folder", "folder_deleted":
				p = censusRun(t, dir, "sleep", "600")
			case "program", "program_deleted":
				p = censusRun(t, "/", censusCopy(t, "sleep", dir), "600")
			default:
				log := c.path("logs", "postgres.log")
				if err := os.WriteFile(log, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				p = censusRun(t, "/", "tail", "-f", log)
			}
			if strings.HasSuffix(row.name, "_deleted") {
				if err := os.RemoveAll(dir); err != nil {
					t.Fatal(err)
				}
			}
			result := censusExpect(t, c, "with the process", censusFound, p.pid, row.fact)
			if identity, alive, err := processIdentity(p.pid); err != nil || !alive || identity != result.Identity {
				t.Fatalf("the result does not carry the process identity: %v", err)
			}
			t.Logf("facts that speak: %v", censusSpeaks(c, p.pid))
			p.signal(t, unix.SIGKILL)
			if !p.gone(10 * time.Second) {
				t.Fatal("the process did not end")
			}
			// It is not reaped yet: a zombie runs nothing.
			censusExpect(t, c, "after the process", censusEmpty, 0, "")
		})
	}
}

// A process that hid its links, as ssh-agent does, is excluded by the owner that
// the kernel gives them, and still found by its arguments.
func TestProcessCensusHiddenLinks(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("NOT RUN: hidden procfs links need a non-root caller")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, named := range []bool{false, true} {
		t.Run(fmt.Sprintf("named=%t", named), func(t *testing.T) {
			c := censusSmallCell(t)
			argument := "/"
			if named {
				argument = c.path("pg")
			}
			hidden := exec.Command(self, censusHiddenArgument, argument)
			hidden.Dir, hidden.Env = "/", []string{}
			input, err := hidden.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = input.Close(); _ = hidden.Wait() }()
			output, err := hidden.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := hidden.Start(); err != nil {
				t.Fatal(err)
			}
			if _, err := output.Read(make([]byte, 5)); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Readlink("/proc/" + strconv.Itoa(hidden.Process.Pid) + "/cwd"); !errors.Is(err, os.ErrPermission) {
				t.Fatalf("the links are not hidden: %v", err)
			}
			if named {
				censusExpect(t, c, "with a hidden process that names the root", censusFound, hidden.Process.Pid, censusFactArgument)
			} else {
				censusExpect(t, c, "with a hidden process", censusEmpty, 0, "")
			}
		})
	}
}

// A process with a capability that the command lacks: the kernel refuses its links
// although they show its user, and the command line judges. Only root can give a
// capability away, so this row runs as root and asks as an ordinary user.
func TestProcessCensusCapability(t *testing.T) {
	if os.Geteuid() != 0 {
		_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: only root can start a process with a capability\n", t.Name())
		t.Skip("only root can start a process with a capability")
	}
	const user = 54321 // no process of the system
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	root := filepath.Join(dir, "cell")
	log := filepath.Join(root, "log")
	if err := errors.Join(os.Chmod(filepath.Dir(dir), 0o711), os.Mkdir(root, 0o755), os.WriteFile(log, nil, 0o644)); err != nil { //nolint:gosec // another user reads them
		t.Fatal(err)
	}
	as := func(cmd *exec.Cmd, capabilities ...uintptr) *exec.Cmd {
		cmd.Dir, cmd.Env = "/", []string{}
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: user, Gid: user}, AmbientCaps: capabilities}
		return cmd
	}
	for _, row := range []struct {
		name         string
		capabilities []uintptr
		program      string
		args         []string
		want         censusResult
	}{
		{"elsewhere", []uintptr{unix.CAP_NET_BIND_SERVICE}, "/usr/bin/sleep", []string{"/usr/bin/sleep", "600"}, censusResult{Answer: censusEmpty}},
		{"names_the_root", []uintptr{unix.CAP_NET_BIND_SERVICE}, "/usr/bin/tail", []string{"/usr/bin/tail", "-f", log}, censusResult{Answer: censusFound, Fact: censusFactArgument}},
		{"title", []uintptr{unix.CAP_NET_BIND_SERVICE}, "/usr/bin/sleep", []string{"postgres: checkpointer ", "600"}, censusResult{Answer: censusUnknown, Reason: censusReasonPrivileged}},
		{"title_without_capability", nil, "/usr/bin/sleep", []string{"postgres: checkpointer ", "600"}, censusResult{Answer: censusEmpty}},
	} {
		t.Run(row.name, func(t *testing.T) {
			cmd := as(&exec.Cmd{Path: row.program, Args: row.args}, row.capabilities...)
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			p := censusHold(t, cmd.Process.Pid)
			defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
			status, err := os.ReadFile("/proc/" + strconv.Itoa(p.pid) + "/status")
			if held, known := permittedCapabilities(status); err != nil || !known || (held != 0) != (row.capabilities != nil) {
				t.Fatalf("the process holds the capabilities %#x, known %t (%v)", held, known, err)
			}
			if owner, err := (processCensusProc{}).linkOwner("/proc/" + strconv.Itoa(p.pid) + "/cwd"); err != nil || owner != user {
				t.Fatalf("the links belong to user %d (%v), want %d", owner, err, user)
			}
			output, err := as(exec.CommandContext(t.Context(), self, censusAskArgument, root)).Output()
			var got censusResult
			if err != nil || json.Unmarshal(output, &got) != nil {
				t.Fatalf("the command did not answer: %v", err)
			}
			if row.want.Answer != censusEmpty {
				row.want.PID = p.pid
			}
			if got.Identity = ""; got != row.want {
				t.Fatalf("the census said %+v, want %+v", got, row.want)
			}
		})
	}
}

// The command and a script that names the root are not counted. A command from a
// folder of the installation gets its own answer.
func TestProcessCensusFamily(t *testing.T) {
	for _, row := range []struct {
		name string
		want censusResult
	}{{"script", censusResult{Answer: censusEmpty}}, {"inside", censusResult{Answer: censusFound, Fact: censusFactInside}}} {
		t.Run(row.name, func(t *testing.T) {
			c := censusSmallCell(t)
			script := exec.CommandContext(t.Context(), "/bin/sh", "-c", `"$0" "$@"; exit $?`, censusCopyOf(t, c), censusAskArgument, c.cfg.Root)
			script.Dir, script.Env = "/", []string{}
			if row.name == "inside" {
				script.Dir = c.path("logs")
			}
			output, err := script.Output()
			var got censusResult
			if err != nil || json.Unmarshal(output, &got) != nil {
				t.Fatalf("the command did not answer: %v", err)
			}
			got.PID, got.Identity = 0, ""
			if got != row.want {
				t.Fatalf("the command was told %+v, want %+v", got, row.want)
			}
		})
	}
}

// censusCopyOf puts this test binary into the installation as its command.
func censusCopyOf(t *testing.T, c *Cell) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return censusCopy(t, self, c.path("tmp"))
}

// Outside a nested namespace the census answers; in one it never says empty.
func TestProcessCensusNamespace(t *testing.T) {
	c := censusSmallCell(t)
	namespace, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		t.Fatal(err)
	}
	result, err := c.processCensus(t.Context())
	want := censusResult{Answer: censusEmpty}
	if namespace != processInitialNamespace {
		want = censusResult{Answer: censusUnknown, Reason: censusReasonNamespace}
	}
	if err != nil || result != want {
		t.Fatalf("the census said %+v (%v), want %+v", result, err, want)
	}
}

// censusNoise starts and ends short programs of this user until the row ends.
func censusNoise(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var wait sync.WaitGroup
	for range 4 {
		wait.Go(func() {
			for ctx.Err() == nil {
				noise := exec.Command("/bin/sh", "-c", "/bin/true & /bin/true & wait")
				noise.Dir, noise.Env = "/", []string{}
				_ = noise.Run()
			}
		})
	}
	t.Cleanup(func() { cancel(); wait.Wait() })
}

// Forty cut starts at all places, among short programs of the same user:
// never empty while the child lives, never found without it. One round in five
// is woken, so that the census also reads a start that moves.
func TestProcessCensusRepeat(t *testing.T) {
	c, _ := censusCell(t)
	censusNoise(t)
	places := []string{censusCutPgCtl, censusCutChild, censusCutShell, censusCutPostgres}
	moved, longest := 0, time.Duration(0)
	for i := range 40 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			place := places[i%len(places)]
			p := censusCut(t, c, place)
			start := time.Now()
			censusExpect(t, c, place, censusFound, p.pid, censusFactFolder)
			longest = max(longest, time.Since(start))
			if i/len(places)%5 == 0 {
				p.signal(t, unix.SIGCONT)
				for deadline := time.Now().Add(30 * time.Second); ; moved++ {
					censusExpect(t, c, place+" while it starts", censusFound, 0, censusFactFolder)
					if pid, err := c.postmaster(t.Context()); err == nil && pid != 0 {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("postgres did not write postmaster.pid")
					}
				}
				postmaster := censusPostmaster(t, c)
				postmaster.signal(t, unix.SIGQUIT)
				if !postmaster.gone(20 * time.Second) {
					t.Fatal("the woken database did not end")
				}
			} else {
				p.signal(t, unix.SIGKILL)
			}
			if !p.gone(20 * time.Second) {
				t.Fatal("the child did not end")
			}
			start = time.Now()
			censusExpect(t, c, place+" ended", censusEmpty, 0, "")
			longest = max(longest, time.Since(start))
			if err := c.Repair(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Logf("%d answers while a start moved, longest census %v", moved, longest.Round(100*time.Microsecond))
}

// What an ordinary session looks like: for a host with a login. It prints numbers,
// states and the kernel's short names, never a command line or a path, and it
// measures the census. The user's own manager, systemd --user, is in every
// session that has one, and it must be excluded whatever it may do.
func TestProcessCensusSession(t *testing.T) {
	c := censusSmallCell(t)
	proc, own, hidden, managers := processCensusProc{}, 0, 0, 0
	s := c.processSurvey(proc)
	entries, err := proc.processes()
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if _, err := strconv.Atoi(name); err != nil {
			continue
		}
		status, _ := proc.read("/proc/" + name + "/status")
		if ours, _, ok := s.owner(status); !ok || !ours {
			continue
		}
		own++
		short, _ := proc.read("/proc/" + name + "/comm")
		group, _ := proc.read("/proc/" + name + "/cgroup")
		scope := filepath.Base(strings.TrimSpace(string(group)))
		_, linkErr := proc.link("/proc/" + name + "/cwd")
		closed := linkErr != nil && !processGone(linkErr)
		manager := strings.TrimSpace(string(short)) == "systemd" && scope == "init.scope"
		if !closed && !manager {
			continue
		}
		owner, ownerErr := proc.linkOwner("/proc/" + name + "/cwd")
		fact, reason := s.facts("/proc/"+name, status)
		t.Logf("process %s %q, group %q: links closed %t, they belong to user %d (%v), more capabilities than this test %t, fact %q, unknown because %q",
			name, strings.TrimSpace(string(short)), scope, closed, owner, ownerErr, s.privileged(status), fact, reason)
		if closed {
			hidden++
		}
		if manager {
			managers++
			if fact != "" || reason != "" {
				t.Errorf("the manager of this session, process %s, is not excluded", name)
			}
		}
	}
	if _, err := os.Lstat(fmt.Sprintf("/run/user/%d/systemd/private", os.Geteuid())); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: the row of systemd --user, this session has none\n", t.Name())
	} else if managers == 0 {
		t.Error("this session has a systemd --user, but the list did not show it")
	}
	var times []time.Duration
	for range 100 {
		start := time.Now()
		censusExpect(t, c, "in this session", censusEmpty, 0, "")
		times = append(times, time.Since(start))
	}
	slices.Sort(times)
	t.Logf("%d names, %d processes of this user, %d unreadable; census median %v, longest %v", len(entries), own, hidden, times[50].Round(10*time.Microsecond), times[99].Round(10*time.Microsecond))
}

// Three hundred more processes of this user, as in a full session. One process
// costs the census no more than it did before, however slow the machine is.
func TestProcessCensusTime(t *testing.T) {
	c := censusSmallCell(t)
	measure := func(when string) (processes int, fastest time.Duration) {
		entries, err := os.ReadDir("/proc")
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if _, err := strconv.Atoi(entry.Name()); err == nil {
				processes++
			}
		}
		for range 15 {
			start := time.Now()
			censusExpect(t, c, when, censusEmpty, 0, "")
			if took := time.Since(start); fastest == 0 || took < fastest {
				fastest = took
			}
		}
		return processes, fastest
	}
	few, before := measure("among few")
	for range 300 {
		censusRun(t, "/", "sleep", "600")
	}
	many, after := measure("among many")
	t.Logf("fastest census: %v of %d processes, %v of %d", before, few, after, many)
	if after/time.Duration(many) > 4*before/time.Duration(few) {
		t.Fatal("a process costs the census more among many others")
	}
}
