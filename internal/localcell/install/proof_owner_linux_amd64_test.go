package install

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/runtimeconfig"
)

// A joined installer says nothing about the programs it started: initdb and
// the postmaster outlive a killed installer. The owner below therefore keeps
// one order. It joins every launcher, ends every recorded descendant and only
// then repairs permissions and removes the folder. Whatever it cannot prove it
// keeps, together with a private note, and it starts nothing after that.
//
// The records name initdb, pg_ctl, the bootstrap and the postmaster, not every
// program that an installer runs. A launcher therefore counts as ended only if
// its own records show that it was not inside an unrecorded command: its call
// had returned, it declared the cut that ended it, or its last record is an
// open command, which is then settled by its identity.

const (
	proofLaunchVariable = "WITSELF_PROOF_LAUNCHES"
	proofLaunchFolder   = ".launches"
	proofNote           = "recovery-note.json"
	proofStopBudget     = time.Minute     // For each root.
	proofCleanupMargin  = 5 * time.Second // Left to the parent after every cleanup wait.
	proofReturnWait     = 5 * time.Second // For a direct launch that heeds its context.
	proofRecordLost     = 87              // Exit code of a launcher that cannot close a record.
)

var (
	errProofHeld     = errors.New("proof owner already holds an unresolved outcome")
	errProofTimeouts = errors.New("proof child has more than one timeout")
	proofLaunchName  = regexp.MustCompile(`^([0-9]+-[0-9]+)-([0-9]{4})\.(intent|identity|failed|returned|cut)$`)
)

type proofLaunchHook = func(root, program, tool string) (func(phase string, pid int), error)

// proofBudget bounds a child below the caller's remaining time, less the
// reserve that its cleanup needs. testing treats a zero timeout as none.
func proofBudget(now, outer time.Time, bounded bool) (time.Duration, error) {
	budget := proofChildTimeout
	if bounded {
		budget = min(budget, outer.Sub(now)-proofMarkerWait)
	}
	if budget = budget.Truncate(time.Millisecond); budget <= 0 {
		return 0, context.DeadlineExceeded
	}
	return budget, nil
}

// proofAdmission keeps a direct launch from starting when its own finite waits
// plainly do not fit before the cleanup reserve. It is no bound: a step without
// a limit is the business of the owner's deadline.
func proofAdmission(now, outer time.Time, bounded bool, waits ...time.Duration) (time.Duration, error) {
	budget, err := proofBudget(now, outer, bounded)
	if err != nil {
		return 0, err
	}
	var sum time.Duration
	for _, wait := range waits {
		sum += wait
	}
	if budget <= sum {
		return 0, context.DeadlineExceeded
	}
	return budget, nil
}

// capProofChild replaces the one timeout of a test child. Another program has
// none and stays bounded by its owner's wait.
func capProofChild(cmd *exec.Cmd, budget time.Duration) error {
	if budget = budget.Truncate(time.Millisecond); budget <= 0 {
		return context.DeadlineExceeded
	}
	found := -1
	for i, arg := range cmd.Args {
		if name, _, _ := strings.Cut(arg, "="); name == "-test.timeout" || name == "--test.timeout" {
			if found >= 0 {
				return errProofTimeouts
			}
			found = i
		}
	}
	if found >= 0 {
		cmd.Args[found] = "-test.timeout=" + budget.String()
	}
	return nil
}

// proofLimit is a cleanup deadline. The test's own context is already done.
func proofLimit(t *testing.T, budget time.Duration) time.Time {
	outer, bounded := t.Deadline()
	return proofBefore(time.Now().Add(budget), outer, bounded)
}

// proofBefore ends a cleanup wait while the parent can still report it.
func proofBefore(limit, outer time.Time, bounded bool) time.Time {
	if end := outer.Add(-proofCleanupMargin); bounded && end.Before(limit) {
		return end
	}
	return limit
}

// startContender owns the only Wait. Registration directly follows Start.
func startContender(t *testing.T, cmd *exec.Cmd, limit func(*testing.T) time.Time, started func(int)) (*proofContender, error) {
	t.Helper()
	c := &proofContender{cmd: cmd, done: make(chan struct{})}
	// The test context is canceled before t.Cleanup. Let the registered
	// join own termination once Start has succeeded.
	cmd.Cancel = nil
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	t.Cleanup(func() { c.stopAndWait(limit(t)) })
	if started != nil {
		started(cmd.Process.Pid) // Not reaped yet, so its identity is readable.
	}
	go func() {
		_ = cmd.Wait()
		close(c.done)
	}()
	return c, nil
}

// proofBirth names one process, not a number that a later one can take.
type proofBirth struct {
	PID   int
	Start string
}

// proofIdentity matches localcell's record format. An exited process that
// nobody reaped still has a start, but it is not alive.
func proofIdentity(pid int) (string, bool, error) {
	if pid <= 1 {
		return "", false, errors.New("no process number")
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return "", false, nil
	}
	if err != nil {
		return "", false, errors.New("process state unreadable")
	}
	fields := strings.Fields(string(raw[bytes.LastIndexByte(raw, ')')+1:]))
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil || len(fields) < 20 || len(bytes.TrimSpace(boot)) == 0 {
		return "", false, errors.New("process state invalid")
	}
	return "linux:" + string(bytes.TrimSpace(boot)) + ":" + fields[19], fields[0] != "Z" && fields[0] != "X", nil
}

func proofBorn(pid int) (proofBirth, error) {
	start, _, err := proofIdentity(pid)
	if err == nil && start == "" {
		err = errors.New("process already gone")
	}
	return proofBirth{PID: pid, Start: start}, err
}

// live is the one comparison behind every wait and every signal.
func (b proofBirth) live() (bool, error) {
	start, alive, err := proofIdentity(b.PID)
	if err != nil {
		return false, err
	}
	return alive && start == b.Start, nil
}

func (o *proofOwner) await(b proofBirth, until time.Time) bool {
	for {
		if live, err := o.live(b); err == nil && !live {
			return true
		}
		if !time.Now().Before(until) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// proofGroupEmpty only asks. Nothing here signals a group.
func proofGroupEmpty(group int, until time.Time) bool {
	for {
		if errors.Is(syscall.Kill(-group, 0), syscall.ESRCH) {
			return true
		}
		if !time.Now().Before(until) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// proofRecord is one phase of one launch or product call. The intent is written
// before it can happen and is never rewritten, so a cut anywhere shows.
type proofRecord struct {
	Root       string
	Attempt    int
	Generation string
	Role       string
	Launcher   proofBirth
	Phase      string
	Birth      proofBirth
	Group      int
}

type proofRecorder struct {
	mu       sync.Mutex
	dir      string
	self     proofBirth
	next     int
	attempts map[string]int
	call     *proofEntry // The product call that is running.
}

type proofEntry struct {
	recorder *proofRecorder
	sequence int
	record   proofRecord
}

func proofPrivate(path string, mode os.FileMode) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil || info.Mode() != mode || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, errors.New("private proof path invalid")
	}
	return info, nil
}

func openProofRecorder(dir string) (*proofRecorder, error) {
	if _, err := proofPrivate(dir, os.ModeDir|0700); err != nil {
		return nil, err
	}
	self, err := proofBorn(os.Getpid())
	return &proofRecorder{dir: dir, self: self, attempts: map[string]int{}}, err
}

func (b proofBirth) name() string {
	return strconv.Itoa(b.PID) + "-" + b.Start[strings.LastIndexByte(b.Start, ':')+1:]
}

func proofPhysical(root string) (string, error) {
	parent, err := filepath.EvalSymlinks(filepath.Dir(root))
	return filepath.Join(parent, filepath.Base(root)), err
}

// attempt registers root before a product call can use it, retries included.
func (r *proofRecorder) attempt(root string) (*proofEntry, error) {
	root, err := proofPhysical(root)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.attempts[root]++
	r.mu.Unlock()
	call, err := r.intend(root, "", "attempt")
	r.mu.Lock()
	r.call = call
	r.mu.Unlock()
	return call, err
}

// made counts this process's records. It does not share the files' fate.
func (r *proofRecorder) made() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.next
}

func (r *proofRecorder) intend(root, generation, role string) (*proofEntry, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	attempt := r.attempts[root]
	if attempt == 0 && role != "launcher" {
		return nil, errors.New("launch from an unregistered root")
	}
	r.next++
	entry := &proofEntry{recorder: r, sequence: r.next, record: proofRecord{
		Root: root, Attempt: attempt, Generation: generation, Role: role, Launcher: r.self,
	}}
	return entry, entry.write("intent", proofBirth{}, 0)
}

func (e *proofEntry) write(phase string, birth proofBirth, group int) error {
	record := e.record
	record.Phase, record.Birth, record.Group = phase, birth, group
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return proofWrite(filepath.Join(e.recorder.dir, e.id()+"."+phase), append(raw, '\n'))
}

func (e *proofEntry) id() string {
	return fmt.Sprintf("%s-%04d", e.recorder.self.name(), e.sequence)
}

func (e *proofEntry) identify(pid, group int) error {
	birth, err := proofBorn(pid)
	if err != nil {
		return err
	}
	return e.write("identity", birth, group)
}

func proofWrite(path string, raw []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	return errors.Join(err, f.Close())
}

// launch is what the overlay calls around initdb and pg_ctl start. pg_ctl
// leaves a second process behind, so that one gets its own intent. A phase
// that cannot be written leaves an open intent, and that keeps the root. The
// next command may be one that nobody records, so a process that cannot close
// this one ends here, where its last record is still true.
func (r *proofRecorder) launch(root, program, tool string) (func(string, int), error) {
	generation := ""
	if rel, err := filepath.Rel(filepath.Join(root, "payload"), program); err == nil && filepath.IsLocal(rel) {
		generation, _, _ = strings.Cut(rel, "/")
	}
	command, err := r.intend(root, generation, tool)
	if err != nil {
		return nil, err
	}
	entries := []*proofEntry{command}
	if tool == "pg_ctl" {
		server, err := r.intend(root, generation, "postgres")
		if err != nil {
			return nil, err
		}
		entries = append(entries, server)
	}
	return func(phase string, pid int) {
		switch phase {
		case "failed":
			for _, entry := range entries {
				_ = entry.write("failed", proofBirth{}, 0)
			}
		case "identity":
			group := 0
			if tool == "initdb" {
				group = pid
			}
			_ = command.identify(pid, group)
		case "postmaster":
			if proofPostmaster(root, program, pid) {
				_ = entries[1].identify(pid, 0)
			}
		case "returned":
			if command.write("returned", proofBirth{}, 0) != nil {
				os.Exit(proofRecordLost)
			}
		}
	}, nil
}

func proofPostmaster(root, program string, pid int) bool {
	if pid <= 1 {
		return false
	}
	want, err := os.Stat(filepath.Join(filepath.Dir(program), "postgres"))
	if err != nil {
		return false
	}
	running, err := os.Stat(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil || !os.SameFile(want, running) {
		return false
	}
	cwd, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid))
	return err == nil && cwd == filepath.Join(root, "pg")
}

// proofLaunches is set only in a child that an owner started.
var proofLaunches *proofRecorder

func adoptProofLaunches(t *testing.T) {
	t.Helper()
	dir := os.Getenv(proofLaunchVariable)
	if dir == "" {
		return
	}
	recorder, err := openProofRecorder(dir)
	if err != nil {
		t.Fatal("proof launch records unavailable")
	}
	proofLaunches = recorder
	if attachLaunches != nil {
		attachLaunches(recorder.launch)
	}
}

// proofAttempt opens the record of one product call. The returned function
// closes it and belongs directly behind that call: a cut, a kill or a test that
// gives up inside the call leaves it open.
func proofAttempt(t *testing.T, root string) func() {
	t.Helper()
	if proofLaunches == nil {
		return func() {}
	}
	call, err := proofLaunches.attempt(root)
	if err != nil {
		t.Fatal("cannot register installation attempt")
	}
	return func() {
		t.Helper()
		if call.write("returned", proofBirth{}, 0) != nil {
			t.Fatal("cannot record the return of a product call")
		}
	}
}

// proofCut declares that this process ends itself next. If that cannot be
// written, the owner keeps the root.
func proofCut() {
	if proofLaunches != nil && proofLaunches.call != nil {
		_ = proofLaunches.call.write("cut", proofBirth{}, 0)
	}
}

// proofBootstrap runs before the bootstrap is suspended.
func proofBootstrap(t *testing.T, root string, leader, child int) {
	t.Helper()
	if proofLaunches == nil {
		return
	}
	root, err := proofPhysical(root)
	removeMust(t, err)
	entry, err := proofLaunches.intend(root, "", "bootstrap")
	if err != nil || entry.identify(child, leader) != nil {
		t.Fatal("cannot record the bootstrap before suspending it")
	}
}

type proofRun struct {
	mode  string
	birth proofBirth
	c     *proofContender
}

type proofLaunch struct {
	proofRecord
	id       string
	mode     string
	call     string // Of a direct launch that may still run.
	ordinal  int    // Of the launcher or the root, in the order of registration.
	phases   map[string]proofRecord
	damaged  bool
	mismatch bool // A later phase does not belong to the intent.
}

func (l *proofLaunch) reached(phase string) bool {
	_, ok := l.phases[phase]
	return ok
}

func (l *proofLaunch) label() string {
	if l.Role == "launcher" {
		return fmt.Sprintf("mode %q launcher %d", l.mode, l.ordinal)
	}
	return fmt.Sprintf("mode %q root %d role %s", l.mode, l.ordinal, l.Role)
}

type proofUnresolved struct {
	Root, Mode, Role, Reason string
	Call                     string `json:",omitempty"`
	Birth                    proofBirth
}

type proofOwner struct {
	dir        string
	info       os.FileInfo
	recordInfo os.FileInfo
	recorder   *proofRecorder
	runs       []*proofRun
	settled    map[string]bool
	unresolved []proofUnresolved
	homes      int
	budget     time.Duration
	product    map[string]func(context.Context) error

	// The hermetic cases replace these.
	outer func(*testing.T) (time.Time, bool)
	tools func(context.Context, string) (string, error)
	live  func(proofBirth) (bool, error)
	pin   func(pid int) (int, error)
	send  func(fd, pid int, sig syscall.Signal) error
}

// newProofOwner registers the last cleanup of dir before anything can use it.
func newProofOwner(t *testing.T, dir string) *proofOwner {
	t.Helper()
	o := &proofOwner{
		dir: dir, settled: map[string]bool{}, budget: proofStopBudget,
		product: map[string]func(context.Context) error{},
		outer:   (*testing.T).Deadline, tools: proofTools, live: proofBirth.live,
		pin:  func(pid int) (int, error) { return unix.PidfdOpen(pid, 0) },
		send: func(fd, _ int, sig syscall.Signal) error { return unix.PidfdSendSignal(fd, sig, nil, 0) },
	}
	physical, err := filepath.EvalSymlinks(dir)
	if err != nil || physical != dir {
		t.Fatal("proof folder is not a physical path")
	}
	records := filepath.Join(dir, proofLaunchFolder)
	removeMust(t, os.Mkdir(records, 0700))
	o.info, err = proofPrivate(dir, os.ModeDir|0700)
	removeMust(t, err)
	o.recordInfo, err = proofPrivate(records, os.ModeDir|0700)
	removeMust(t, err)
	o.recorder, err = openProofRecorder(records)
	removeMust(t, err)
	t.Cleanup(func() { o.close(t) })
	return o
}

// process keeps proofProcess's arguments. The homes belong to the protected
// folder: TempDir would delete them under a launcher that never ended.
func (o *proofOwner) process(t *testing.T, binary, input, mode string) *exec.Cmd {
	t.Helper()
	o.admit(t)
	cmd := proofProcess(t, binary, input, mode)
	cmd.Env = o.environment(t)
	return cmd
}

func (o *proofOwner) environment(t *testing.T) []string {
	t.Helper()
	o.homes++
	return append(proofHomes(t, o.dir, o.homes), proofLaunchVariable+"="+o.recorder.dir)
}

func proofHomes(t *testing.T, dir string, ordinal int) []string {
	t.Helper()
	var environment []string
	for _, name := range []string{"WITSELF_HOME", "DSH_HOME"} {
		home := filepath.Join(dir, fmt.Sprintf("home-%d-%s", ordinal, name[:1]))
		removeMust(t, os.Mkdir(home, 0700))
		environment = append(environment, name+"="+home)
	}
	return environment
}

func (o *proofOwner) held() bool { return len(o.unresolved) != 0 }

// admit comes before every write into the folder: only the note follows a hold.
func (o *proofOwner) admit(t *testing.T) {
	t.Helper()
	if o.held() {
		t.Fatal(errProofHeld)
	}
}

func (o *proofOwner) start(t *testing.T, mode string, cmd *exec.Cmd, limit func(*testing.T) time.Time) (*proofContender, error) {
	t.Helper()
	if o.held() {
		return nil, errProofHeld
	}
	outer, bounded := o.outer(t)
	budget, err := proofBudget(time.Now(), outer, bounded)
	if err != nil {
		return nil, err
	}
	if err := capProofChild(cmd, budget); err != nil {
		return nil, err
	}
	entry, err := o.recorder.intend(o.dir, "", "launcher")
	if err != nil {
		return nil, err
	}
	run := &proofRun{mode: mode}
	c, err := startContender(t, cmd, limit, func(pid int) {
		run.birth, _ = proofBorn(pid)
		_ = entry.write("identity", run.birth, 0)
	})
	if err != nil {
		_ = entry.write("failed", proofBirth{}, 0)
		return nil, err
	}
	run.c = c
	o.runs = append(o.runs, run)
	return c, nil
}

// begin starts a single launcher with its own join budget.
func (o *proofOwner) begin(t *testing.T, mode string, cmd *exec.Cmd) *proofContender {
	t.Helper()
	c, err := o.start(t, mode, cmd, func(t *testing.T) time.Time { return proofLimit(t, proofMarkerWait) })
	if err != nil {
		reason := "start failed" // The error itself can name a private path.
		if errors.Is(err, errProofHeld) || errors.Is(err, context.DeadlineExceeded) {
			reason = err.Error()
		}
		t.Fatalf("proof launcher %q did not start: %s", mode, reason)
	}
	return c
}

// join waits for a launcher to end by itself. One that the registered cleanup
// has to kill must not look like the crash that a caller expects.
func (o *proofOwner) join(t *testing.T, c *proofContender) *os.ProcessState {
	t.Helper()
	outer, bounded := o.outer(t)
	budget, err := proofBudget(time.Now(), outer, bounded)
	if err != nil {
		t.Fatal("proof launcher exhausted its time budget")
	}
	c.waitUntil(time.Now().Add(budget))
	if c.state == nil {
		t.Fatal("proof launcher wait did not establish terminal state")
	}
	return c.state
}

func (o *proofOwner) run(t *testing.T, mode string, cmd *exec.Cmd) *os.ProcessState {
	t.Helper()
	return o.join(t, o.begin(t, mode, cmd))
}

// proofCall is one product call by this process, which runs without the overlay.
type proofCall struct {
	name  string // For the note, if the call may still run.
	root  string
	roles []string
	waits []time.Duration // Its finite waits, from the values it is configured with.

	// refused is set for a call that may only refuse. Any other result can
	// leave a process behind that no record names.
	refused func(error) bool
}

// proofDirect bounds a call by the owner's deadline, not by the call's own
// limits: the product detaches some steps from cancellation, and one of them
// has no deadline. A call that outlives the owner's deadline is not joined. It
// runs on, so it gets no testing.T, and its result reaches nobody.
func proofDirect[T any](t *testing.T, o *proofOwner, call proofCall, launch func(context.Context) (T, error)) (T, error) {
	t.Helper()
	o.admit(t)
	now := time.Now()
	outer, bounded := o.outer(t)
	budget, err := proofAdmission(now, outer, bounded, call.waits...)
	if err != nil {
		t.Fatal("direct launch exhausted its time budget")
	}
	deadline := now.Add(budget)
	entry, stop := o.watch(t, call)
	// A call that heeds its context returns before the owner stops waiting.
	ctx, cancel := context.WithDeadline(t.Context(), deadline.Add(-min(proofReturnWait, budget/2)))
	defer cancel()
	type result struct {
		value T
		err   error
	}
	returned := make(chan result, 1)
	go func() {
		value, err := launch(ctx)
		returned <- result{value, err}
	}()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	var got result
	select {
	case got = <-returned:
	case <-timer.C:
		stop()
		o.holdCall(t, entry, call, "direct launch not joined")
		t.FailNow()
	}
	stop()
	if call.refused != nil && !call.refused(got.err) {
		o.holdCall(t, entry, call, "refusal did not happen")
		return got.value, got.err
	}
	removeMust(t, entry.write("returned", proofBirth{}, 0))
	return got.value, got.err
}

func (o *proofOwner) holdCall(t *testing.T, entry *proofEntry, call proofCall, reason string) {
	t.Helper()
	held := &proofLaunch{mode: "parent", proofRecord: entry.record}
	if launches, err := o.read(); err == nil {
		if i := slices.IndexFunc(launches, func(l *proofLaunch) bool { return l.id == entry.id() }); i >= 0 {
			held = launches[i]
		}
	}
	held.call = call.name
	o.hold(t, held, reason)
}

// watch writes the intents of a direct launch first. The identities are the
// product's own process records, read while the call runs: the call can remove
// them before it returns. The returned function joins the reader.
func (o *proofOwner) watch(t *testing.T, call proofCall) (*proofEntry, func()) {
	t.Helper()
	physical, err := proofPhysical(call.root)
	removeMust(t, err)
	known := map[proofBirth]bool{}
	launches, err := o.read()
	removeMust(t, err)
	for _, l := range launches {
		known[l.Birth] = true
	}
	entry, err := o.recorder.attempt(physical)
	removeMust(t, err)
	open := map[string]*proofEntry{}
	for _, role := range call.roles {
		open[role], err = o.recorder.intend(physical, "", role)
		removeMust(t, err)
	}
	look := func() {
		for _, role := range call.roles {
			var record localcell.ProcessRecord
			raw, err := os.ReadFile(filepath.Join(physical, "run", role+".json"))
			if err != nil || json.Unmarshal(raw, &record) != nil || record.Root != physical ||
				record.Component != role || record.PID <= 1 || record.StartTime == "" {
				continue
			}
			birth := proofBirth{PID: record.PID, Start: record.StartTime}
			if known[birth] {
				continue
			}
			known[birth] = true
			if open[role] == nil {
				open[role], _ = o.recorder.intend(physical, "", role)
			}
			if open[role] != nil && open[role].write("identity", birth, 0) == nil {
				open[role] = nil
			}
		}
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			look()
			select {
			case <-stop:
				look()
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	return entry, func() {
		close(stop)
		<-done
	}
}

// read returns every recorded launch. A record that is missing, partial or
// altered is reported: the absence of a launch is never inferred from it.
func (o *proofOwner) read() ([]*proofLaunch, error) {
	damaged := errors.New("launch records damaged")
	if info, err := proofPrivate(o.recorder.dir, os.ModeDir|0700); err != nil || !os.SameFile(info, o.recordInfo) {
		return nil, damaged
	}
	entries, err := os.ReadDir(o.recorder.dir)
	if err != nil {
		return nil, damaged
	}
	byID := map[string]*proofLaunch{}
	// A last launch that lost all its files leaves no gap. Only this process
	// still knows its own number of them.
	self := o.recorder.self.name()
	last := map[string]int{self: 0}
	for _, entry := range entries {
		name := proofLaunchName.FindStringSubmatch(entry.Name())
		if name == nil {
			return nil, damaged
		}
		sequence, _ := strconv.Atoi(name[2])
		last[name[1]] = max(last[name[1]], sequence)
		id := name[1] + "-" + name[2]
		l := byID[id]
		if l == nil {
			l = &proofLaunch{id: id, phases: map[string]proofRecord{}}
			byID[id] = l
		}
		record, err := readProofRecord(filepath.Join(o.recorder.dir, entry.Name()))
		if err != nil || record.Phase != name[3] || record.Launcher.name() != name[1] {
			l.damaged = true
			continue
		}
		l.phases[record.Phase] = record
	}
	if last[self] != o.recorder.made() {
		return nil, errors.New("launch records missing")
	}
	var launches []*proofLaunch
	for launcher, count := range last {
		for sequence := 1; sequence <= count; sequence++ {
			l := byID[fmt.Sprintf("%s-%04d", launcher, sequence)]
			if l == nil || !l.reached("intent") && !l.damaged {
				return nil, damaged
			}
			l.join()
			launches = append(launches, l)
		}
	}
	// Launchers in the order this owner started them, each in its own order.
	rank := func(l *proofLaunch) int {
		return slices.IndexFunc(o.runs, func(run *proofRun) bool { return run.birth == l.Launcher })
	}
	slices.SortFunc(launches, func(a, b *proofLaunch) int {
		if order := rank(a) - rank(b); order != 0 {
			return order
		}
		return strings.Compare(a.id, b.id)
	})
	ordinals := map[string]int{}
	for _, l := range launches {
		l.mode = "parent"
		if i := rank(l); i >= 0 {
			l.mode = o.runs[i].mode
		}
		if l.Role == "launcher" {
			if i := slices.IndexFunc(o.runs, func(run *proofRun) bool { return run.birth == l.Birth }); i >= 0 {
				l.mode, l.ordinal = o.runs[i].mode, i+1
			}
			continue
		}
		if l.Root == "" {
			continue
		}
		if ordinals[l.Root] == 0 {
			ordinals[l.Root] = len(ordinals) + 1
		}
		l.ordinal = ordinals[l.Root]
	}
	return launches, nil
}

// join takes what a launch is from its intent and only its process from the
// identity. A phase that names another launch counts for neither.
func (l *proofLaunch) join() {
	l.proofRecord = l.phases["intent"]
	for phase, record := range l.phases {
		if record.Root != l.Root || record.Attempt != l.Attempt || record.Generation != l.Generation || record.Role != l.Role {
			l.mismatch = true
			delete(l.phases, phase)
		}
	}
	if identity, ok := l.phases["identity"]; ok {
		l.Birth, l.Group = identity.Birth, identity.Group
		l.damaged = l.damaged || l.Birth.PID <= 1 || l.Birth.Start == "" || l.reached("failed")
	}
}

// proofEndShown reads one launcher's records in their order. An exit status is
// no such record: a timeout and a kill look like an expected end. A call that
// was left open before a later one is none either.
func proofEndShown(launches []*proofLaunch, launcher proofBirth) bool {
	var call, last *proofLaunch
	for _, l := range launches {
		if l.Launcher != launcher {
			continue
		}
		switch l.Role {
		case "attempt":
			if call != nil && !call.reached("returned") {
				return false
			}
			call, last = l, l
		case "initdb", "pg_ctl":
			last = l
		}
	}
	if call == nil {
		return false
	}
	return call.reached("returned") || call.reached("cut") ||
		last != call && !last.reached("returned") && !last.reached("failed")
}

func readProofRecord(path string) (proofRecord, error) {
	var record proofRecord
	info, err := proofPrivate(path, 0600)
	if err != nil || info.Size() > 64<<10 || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return record, errors.New("launch record invalid")
	}
	raw, err := os.ReadFile(path)
	if err != nil || !bytes.HasSuffix(raw, []byte("\n")) {
		return record, errors.New("launch record incomplete")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return record, decoder.Decode(&record)
}

func (o *proofOwner) hold(t *testing.T, l *proofLaunch, reason string) {
	t.Helper()
	o.unresolved = append(o.unresolved, proofUnresolved{Root: l.Root, Mode: l.mode, Role: l.Role, Reason: reason, Call: l.call, Birth: l.Birth})
	t.Errorf("proof owner retained %s: %s", l.label(), reason)
}

// settle proves that nothing recorded so far is still running. It goes on past
// a launch it cannot prove, but it asks for no descendant while a launcher is
// not joined or may have left one that has no record.
func (o *proofOwner) settle(t *testing.T) bool {
	t.Helper()
	if o.held() {
		return false
	}
	launcher := func(i int) *proofLaunch {
		run := o.runs[i]
		return &proofLaunch{mode: run.mode, ordinal: i + 1, proofRecord: proofRecord{Root: o.dir, Role: "launcher", Birth: run.birth}}
	}
	for i, run := range o.runs {
		if run.c.state == nil {
			o.hold(t, launcher(i), "join unproved")
			return false
		}
	}
	launches, err := o.read()
	if err != nil {
		o.hold(t, &proofLaunch{mode: "parent", proofRecord: proofRecord{Root: o.dir, Role: "records"}}, err.Error())
		return false
	}
	for i, run := range o.runs {
		if !proofEndShown(launches, run.birth) {
			o.hold(t, launcher(i), "ended outside a record")
		}
	}
	if o.held() {
		return false
	}
	// One root after the other, each with its own budget. In it, a suspended
	// bootstrap keeps initdb waiting, so it comes first.
	order := []string{"launcher", "bootstrap", "initdb", "pg_ctl", "worker", "server", "postgres"}
	root := func(l *proofLaunch) int {
		if l.Role == "launcher" {
			return 0
		}
		return l.ordinal
	}
	slices.SortStableFunc(launches, func(a, b *proofLaunch) int {
		if by := root(a) - root(b); by != 0 {
			return by
		}
		return slices.Index(order, a.Role) - slices.Index(order, b.Role)
	})
	for len(launches) > 0 {
		end := slices.IndexFunc(launches, func(l *proofLaunch) bool { return root(l) != root(launches[0]) })
		if end < 0 {
			end = len(launches)
		}
		o.settleRoot(t, launches[:end], proofLimit(t, o.budget))
		launches = launches[end:]
	}
	return !o.held()
}

func (o *proofOwner) settleRoot(t *testing.T, launches []*proofLaunch, until time.Time) {
	t.Helper()
	for _, l := range launches {
		if o.settled[l.id] {
			continue
		}
		if reason := o.prove(t, l, until); reason != "" {
			o.hold(t, l, reason)
			continue
		}
		o.settled[l.id] = l.Group == 0
	}
	// Ask for each group only after its recorded members are gone.
	for _, l := range launches {
		if l.Group == 0 || o.settled[l.id] {
			continue
		}
		if !proofGroupEmpty(l.Group, proofHalf(until)) {
			o.hold(t, l, "process group still has a member")
			continue
		}
		o.settled[l.id] = true
	}
	for _, l := range launches {
		if l.Role == "attempt" && proofUnrecorded(l.Root) {
			o.hold(t, l, "PID file names a process without a proven record")
			return // Once for all attempts on this root.
		}
	}
}

// proofHalf leaves the later means of a cleanup some of its time.
func proofHalf(until time.Time) time.Time {
	return time.Now().Add(max(0, time.Until(until)/2))
}

// prove returns why l may still be running, or nothing.
func (o *proofOwner) prove(t *testing.T, l *proofLaunch, until time.Time) string {
	t.Helper()
	switch {
	case l.damaged:
		return "record partial or altered"
	case l.mismatch:
		return "record does not match its intent"
	case l.Role != "launcher" && filepath.Dir(l.Root) != o.dir:
		return "root outside the protected folder"
	case l.reached("failed") || l.Role == "attempt":
		return ""
	case l.Birth.PID <= 1 || l.Birth.Start == "":
		return "identity missing after intent"
	}
	switch l.Role {
	case "launcher": // Its Wait has returned.
		return ""
	case "initdb", "pg_ctl":
		// Both end by themselves. Neither is ever signaled.
		if !o.await(l.Birth, proofHalf(until)) {
			return "still running"
		}
		return ""
	case "bootstrap":
		return o.endBootstrap(l, until)
	case "postgres", "server", "worker":
		return o.shutdown(t, l, until)
	}
	return "unknown role"
}

// endBootstrap ends exactly the recorded process. A suspended one cannot act
// on a request, and no data in an unfinished cluster needs one.
func (o *proofOwner) endBootstrap(l *proofLaunch, until time.Time) string {
	if o.await(l.Birth, time.Now().Add(min(time.Second, time.Until(until)/4))) {
		return ""
	}
	if err := o.signal(l.Birth, syscall.SIGKILL); err != nil {
		return "signal refused"
	}
	if !o.await(l.Birth, proofHalf(until)) {
		return "still running"
	}
	return ""
}

// signal pins pid first and compares afterwards: the pinned process is then
// the recorded one, or nothing is sent.
func (o *proofOwner) signal(birth proofBirth, sig syscall.Signal) error {
	fd, err := o.pin(birth.PID)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	live, err := o.live(birth)
	if err != nil || !live {
		return err
	}
	if err := o.send(fd, birth.PID, sig); !errors.Is(err, unix.ESRCH) {
		return err
	}
	return nil
}

// shutdown never kills a postmaster. It asks the product, then the root's own
// pg_ctl, then the recorded process itself: first smart, then fast. Only the
// end of that process counts, not a command's success or a missing PID file.
func (o *proofOwner) shutdown(t *testing.T, l *proofLaunch, until time.Time) string {
	t.Helper()
	live, err := o.live(l.Birth)
	if err != nil {
		return "identity unreadable"
	}
	if !live {
		return ""
	}
	type means struct {
		name string
		stop func(context.Context) error
	}
	var stops []means
	if stop := o.product[l.Root]; stop != nil {
		stops = append(stops, means{"product stop", stop})
	}
	if l.Role == "postgres" {
		stops = append(stops, means{"database stop", func(ctx context.Context) error { return o.stopDatabase(ctx, l) }})
	}
	for _, by := range stops {
		ctx, cancel := context.WithDeadline(context.Background(), proofHalf(until))
		err := by.stop(ctx)
		cancel()
		if err != nil {
			t.Errorf("proof owner %s: %s refused: %v", l.label(), by.name, err)
			continue
		}
		if o.await(l.Birth, proofHalf(proofHalf(until))) {
			return ""
		}
	}
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
		if o.signal(l.Birth, sig) != nil {
			return "signal refused"
		}
		if o.await(l.Birth, proofHalf(until)) {
			return ""
		}
	}
	return "still running"
}

// proofTools finds a root's own programs through its verified generation.
func proofTools(ctx context.Context, root string) (string, error) {
	unavailable := errors.New("verified generation unavailable")
	name, err := trust.ReadActivatedGeneration(ctx, root)
	if err != nil {
		return "", unavailable
	}
	generation, err := trust.LoadGeneration(root, name)
	if err != nil || trust.RecheckGeneration(root, generation) != nil {
		return "", unavailable
	}
	cfg, err := configuration(root, generation)
	if err != nil || cfg.Binaries.PostgresDir == "" {
		return "", unavailable
	}
	return cfg.Binaries.PostgresDir, nil
}

func proofPIDFile(root string) (int, error) {
	data := filepath.Join(root, "pg")
	raw, err := os.ReadFile(filepath.Join(data, "postmaster.pid"))
	if err != nil {
		return 0, err
	}
	lines := strings.Split(string(raw), "\n")
	pid, err := strconv.Atoi(lines[0])
	if err != nil || pid > 0 && (len(lines) < 3 || lines[1] != data) {
		return 0, errors.New("invalid PID file")
	}
	return pid, nil
}

// proofUnrecorded runs after every recorded process of root is gone.
func proofUnrecorded(root string) bool {
	pid, err := proofPIDFile(root)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil || pid == 0 || pid == -1 {
		return true
	}
	_, alive, err := proofIdentity(max(pid, -pid))
	return err != nil || alive
}

func (o *proofOwner) stopDatabase(ctx context.Context, l *proofLaunch) error {
	tools, err := o.tools(ctx, l.Root)
	if err != nil {
		return err
	}
	// pg_ctl signals whatever the file names, so the file must name the record.
	if pid, err := proofPIDFile(l.Root); err != nil || pid != l.Birth.PID {
		return errors.New("PID file does not name the recorded postmaster")
	}
	if live, err := o.live(l.Birth); err != nil || !live {
		return err
	}
	cmd := exec.CommandContext(ctx, filepath.Join(tools, "pg_ctl"), "stop", "-D", filepath.Join(l.Root, "pg"), "-m", "fast", "-w")
	cmd.Env = []string{"LC_ALL=C"}
	if err := cmd.Run(); err != nil {
		// Threading the underlying error keeps the exit-code or signal visible
		// in shutdown's reported line, so a future budget regression says
		// "command failed: signal: killed" instead of the opaque "command
		// failed". No outer test asserts an exact "command failed" string.
		return fmt.Errorf("command failed: %w", err)
	}
	return nil
}

// close is the last cleanup of the protected folder.
func (o *proofOwner) close(t *testing.T) {
	t.Helper()
	if o.settle(t) {
		err := o.reclaim()
		if err == nil {
			return
		}
		o.hold(t, &proofLaunch{mode: "parent", proofRecord: proofRecord{Root: o.dir, Role: "folder"}}, err.Error())
	}
	o.retain(t)
}

// mine is false for a folder that took the place of the one created here.
func (o *proofOwner) mine() bool {
	info, err := proofPrivate(o.dir, os.ModeDir|0700)
	return err == nil && os.SameFile(info, o.info)
}

func (o *proofOwner) retain(t *testing.T) {
	t.Helper()
	raw, err := json.MarshalIndent(o.unresolved, "", " ")
	if err != nil || !o.mine() || proofWrite(filepath.Join(o.dir, proofNote), append(raw, '\n')) != nil {
		t.Error("proof owner could not write its private note")
	}
}

// reclaim runs only after settle. Generations are read-only on purpose.
func (o *proofOwner) reclaim() error {
	failed := errors.New("could not remove the short temporary folder")
	if !o.mine() {
		return errors.New("proof folder is no longer the one created here")
	}
	launches, err := o.read()
	if err != nil {
		return err
	}
	for _, l := range launches {
		if l.Role != "attempt" {
			continue
		}
		_ = filepath.WalkDir(filepath.Join(l.Root, "payload"), func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(path, 0700)
			}
			return err
		})
	}
	if os.RemoveAll(o.dir) != nil {
		return failed
	}
	return nil
}

// Everything below drives that owner without PostgreSQL. Each case runs an
// inner test that fails on purpose, and looks at the helpers' pipes while the
// inner process still lives. A helper holds two pipes: it ends when its
// lifeline closes, and its exit pipe reaches EOF only when it has ended.

const (
	proofInnerMode  = "proof-owner-inner"
	proofHelperMode = "proof-owner-helper"
	proofInnerWait  = 90 * time.Second
	proofPipeWait   = 20 * time.Second
	proofFirstPair  = 5 // After the inner test's receipt and answer pipes.
)

func init() {
	switch base := filepath.Base(os.Args[0]); {
	case base == "pg_ctl" && len(os.Args) > 3:
		proofFakeControl(os.Args[1], os.Args[3])
	case base == "postgres" && len(os.Args) == 2 && os.Args[1] == proofHelperMode:
		signal.Ignore(syscall.SIGTERM) // A smart shutdown can wait forever.
		proofHold(proofPipes(3, 2))
	case len(os.Args) > 2 && os.Args[1] == proofHelperMode:
		proofHelper(os.Args[2], os.Args[3:])
	}
}

func proofPipes(first, count int) []*os.File {
	files := make([]*os.File, count)
	for i := range files {
		syscall.CloseOnExec(first + i) // Only the named heir may hold a pipe open.
		files[i] = os.NewFile(uintptr(first+i), "proof pipe")
		if files[i] == nil {
			os.Exit(90)
		}
	}
	return files
}

// proofHold announces this process and lives until its lifeline closes. The
// exit pipe must stay reachable: collecting it would close it early.
func proofHold(pair []*os.File) {
	time.AfterFunc(4*time.Minute, func() { os.Exit(91) })
	if _, err := fmt.Fprintf(pair[1], "ready %d\n", os.Getpid()); err != nil {
		os.Exit(92)
	}
	_, _ = io.Copy(io.Discard, pair[0])
	runtime.KeepAlive(pair)
	os.Exit(0)
}

func proofHelper(kind string, args []string) {
	runtime.LockOSThread() // procfs lists children per thread.
	binary, err := os.Executable()
	if err != nil {
		os.Exit(93)
	}
	switch kind {
	case "hold":
		proofIdle()
		proofHold(proofPipes(3, 2))
	case "brief":
		time.Sleep(200 * time.Millisecond)
		os.Exit(0)
	case "exit":
		// Minimal helper mode: exit as soon as init() dispatches here. Used to
		// measure one fork+exec+Go-runtime+race initialization of the test
		// binary from a running process, as a proxy for the subprocess-startup
		// latency a budget must cover under the current load.
		os.Exit(0)
	case "--boot":
		if os.WriteFile(args[0], fmt.Appendf(nil, "-%d\n", os.Getpid()), 0600) != nil {
			os.Exit(94)
		}
		proofHold(proofPipes(3, 2))
	case "leader":
		// Like initdb: wait for the bootstrap, then end.
		pipes := proofPipes(3, 4)
		cmd := exec.Command(binary, proofHelperMode, "--boot", args[0])
		cmd.Env, cmd.ExtraFiles = []string{}, pipes[2:]
		if cmd.Start() != nil || pipes[2].Close() != nil || pipes[3].Close() != nil {
			os.Exit(95)
		}
		if _, err := fmt.Fprintf(pipes[1], "ready %d\n", os.Getpid()); err != nil {
			os.Exit(92)
		}
		go func() {
			_, _ = io.Copy(io.Discard, pipes[0])
			os.Exit(0)
		}()
		_ = cmd.Wait()
		runtime.KeepAlive(pipes)
		os.Exit(1)
	case "foreign":
		pipes := proofPipes(3, 2)
		signals := make(chan os.Signal, 8)
		signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGCONT)
		go func() {
			for range signals {
				_, _ = fmt.Fprintln(pipes[1], "signal")
			}
		}()
		time.AfterFunc(4*time.Minute, func() { os.Exit(91) })
		_, _ = fmt.Fprintf(pipes[1], "ready %d\n", os.Getpid())
		var ping [1]byte
		for {
			if _, err := pipes[0].Read(ping[:]); err != nil {
				os.Exit(0)
			}
			_, _ = fmt.Fprintln(pipes[1], "answer")
		}
	case "installer":
		proofInstaller(args[0], args[1:])
	}
	os.Exit(96)
}

// proofIdle is what a launcher records that has no product call left to finish.
func proofIdle() {
	dir := os.Getenv(proofLaunchVariable)
	if dir == "" {
		return // Not a launcher.
	}
	recorder, err := openProofRecorder(dir)
	if err != nil {
		os.Exit(97)
	}
	call, err := recorder.attempt(filepath.Join(filepath.Dir(dir), "idle"))
	if err != nil || call.write("returned", proofBirth{}, 0) != nil {
		os.Exit(97)
	}
}

// proofInstaller launches one fake postmaster per root through the recorder
// the overlay uses, then waits to be killed.
func proofInstaller(cut string, roots []string) {
	pipes := proofPipes(3, 2+2*len(roots))
	recorder, err := openProofRecorder(os.Getenv(proofLaunchVariable))
	if err != nil {
		os.Exit(97)
	}
	for i, root := range roots {
		program := filepath.Join(root, "tools", "pg_ctl")
		if _, err := recorder.launch(root, program, "pg_ctl"); err == nil {
			os.Exit(98) // An unregistered root must not launch.
		}
		call, err := recorder.attempt(root)
		if err != nil {
			os.Exit(97)
		}
		launched, err := recorder.launch(root, program, "pg_ctl")
		if err != nil {
			os.Exit(97)
		}
		if cut != "" {
			break // Cut after the intent.
		}
		cmd := exec.Command(program, "start", "-D", filepath.Join(root, "pg"))
		cmd.Env, cmd.ExtraFiles = []string{}, pipes[2+2*i:4+2*i]
		if cmd.Start() != nil {
			os.Exit(95)
		}
		launched("identity", cmd.Process.Pid)
		waitErr := cmd.Wait()
		pid, pidErr := proofPIDFile(root)
		if waitErr != nil || pidErr != nil {
			os.Exit(95)
		}
		launched("postmaster", pid)
		launched("returned", 0)
		if call.write("returned", proofBirth{}, 0) != nil {
			os.Exit(97)
		}
	}
	if len(roots) == 0 {
		proofIdle()
	}
	for _, pipe := range pipes[2:] {
		_ = pipe.Close()
	}
	proofHold(pipes[:2])
}

// proofFakeControl is a pg_ctl. Its start leaves an orphan, as the real one
// does. Its stop only unlinks the PID file and still reports success.
func proofFakeControl(verb, data string) {
	path := filepath.Join(data, "postmaster.pid")
	switch verb {
	case "start":
		pair := proofPipes(3, 2)
		cmd := exec.Command(filepath.Join(filepath.Dir(os.Args[0]), "postgres"), proofHelperMode)
		cmd.Dir, cmd.Env, cmd.ExtraFiles = data, []string{}, pair
		if cmd.Start() != nil || os.WriteFile(path, fmt.Appendf(nil, "%d\n%s\n%d\n", cmd.Process.Pid, data, time.Now().Unix()), 0600) != nil {
			os.Exit(95)
		}
		os.Exit(0)
	case "stop":
		if os.Remove(path) != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(96)
}

// proofMeasureLaunch times one fork+exec+Go-runtime+race initialization of the
// test binary in the minimal "exit" helper mode. A later budget can then be
// derived from the current host's subprocess-startup latency instead of a
// guessed absolute wall-clock value. Two attempts are run and the larger is
// returned, so a one-off fast run does not shorten the budget for a loaded
// host.
func proofMeasureLaunch(t *testing.T) time.Duration {
	t.Helper()
	binary, err := os.Executable()
	removeMust(t, err)
	var longest time.Duration
	for range 2 {
		start := time.Now()
		cmd := exec.Command(binary, proofHelperMode, "exit")
		cmd.Env = []string{}
		removeMust(t, cmd.Run())
		if d := time.Since(start); d > longest {
			longest = d
		}
	}
	return longest
}

type proofPipePair struct {
	life, exit           *os.File // The outer ends.
	childLife, childExit *os.File
	lines                *bufio.Reader
	birth                proofBirth
	ended                bool
}

// proofChild is a direct child of the outer test. Only its Wait closes done.
type proofChild struct {
	name string
	cmd  *exec.Cmd
	done chan struct{}
}

// proofCase is the outer side of one case.
type proofCase struct {
	t        *testing.T
	name     string
	dir      string
	binary   string
	pairs    []*proofPipePair
	files    []*os.File
	children []*proofChild // The helpers started out here.
	inner    *proofChild
	limit    func() time.Time     // Of one wait in the cleanup.
	fail     func(string, ...any) // Of the cleanup.
	output   bytes.Buffer
	receipts *os.File
	lines    *bufio.Reader
	answer   *os.File
	seen     []string
}

func newProofCase(t *testing.T, name string, helpers int) *proofCase {
	t.Helper()
	binary, err := os.Executable()
	removeMust(t, err)
	dir, err := os.MkdirTemp("", "proof-owner-")
	removeMust(t, err)
	dir, err = filepath.EvalSymlinks(dir)
	removeMust(t, err)
	p := &proofCase{t: t, name: name, dir: dir, binary: binary, fail: t.Errorf}
	p.limit = func() time.Time { return proofLimit(t, proofPipeWait) }
	// Registered before any launch, and enough on its own for a broken inner.
	t.Cleanup(p.reclaim)
	for range helpers {
		pair := &proofPipePair{}
		pair.childLife, pair.life = p.pipe()
		pair.exit, pair.childExit = p.pipe()
		pair.lines = bufio.NewReader(pair.exit)
		p.pairs = append(p.pairs, pair)
	}
	return p
}

func (p *proofCase) pipe() (*os.File, *os.File) {
	p.t.Helper()
	read, write, err := os.Pipe()
	removeMust(p.t, err)
	p.files = append(p.files, read, write)
	return read, write
}

// spawn starts a direct child and publishes its end as soon as it is reaped.
func (p *proofCase) spawn(name string, cmd *exec.Cmd) *proofChild {
	p.t.Helper()
	child := &proofChild{name: name, cmd: cmd, done: make(chan struct{})}
	removeMust(p.t, cmd.Start())
	go func() {
		_ = cmd.Wait()
		close(child.done)
	}()
	return child
}

// joins waits no longer than the outer test itself can.
func (p *proofCase) joins(child *proofChild) bool {
	timer := time.NewTimer(time.Until(p.limit()))
	defer timer.Stop()
	select {
	case <-child.done:
		return true
	case <-timer.C:
		return false
	}
}

func (p *proofCase) reclaim() {
	for _, pair := range p.pairs {
		_, _ = pair.childLife.Close(), pair.childExit.Close()
		_ = pair.life.Close()
	}
	for _, pair := range p.pairs {
		// A stopped helper cannot see its lifeline. The same comparison as in
		// the owner decides whether it is still the one that announced itself.
		if live, err := pair.birth.live(); err == nil && live && proofState(pair.birth.PID) == "T" {
			if fd, err := unix.PidfdOpen(pair.birth.PID, 0); err == nil {
				if live, err := pair.birth.live(); err == nil && live {
					_ = unix.PidfdSendSignal(fd, unix.SIGCONT, nil, 0)
				}
				_ = unix.Close(fd)
			}
		}
	}
	reclaimed := true
	if p.inner != nil {
		_ = p.answer.Close()
		if !p.joins(p.inner) {
			_ = p.inner.cmd.Process.Kill()
			if !p.joins(p.inner) {
				p.fail("%s: %s was not joined; its folder is retained", p.name, p.inner.name)
				reclaimed = false
			}
		}
	}
	for i, pair := range p.pairs {
		if !p.ends(pair, time.Until(p.limit())) {
			p.fail("%s: helper %d was not reclaimed by its lifeline", p.name, i)
			reclaimed = false
		}
	}
	for _, child := range p.children {
		if !p.joins(child) {
			p.fail("%s: %s was not joined; its folder is retained", p.name, child.name)
			reclaimed = false
		}
	}
	for _, file := range p.files {
		_ = file.Close()
	}
	if !reclaimed {
		return
	}
	_ = filepath.WalkDir(p.dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(path, 0700)
		}
		return err
	})
	if os.RemoveAll(p.dir) != nil {
		p.fail("%s: outer folder was not reclaimed", p.name)
	}
}

// proofState is the scheduler state letter, "T" for a stopped process.
func proofState(pid int) string {
	raw, _ := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if fields := strings.Fields(string(raw[bytes.LastIndexByte(raw, ')')+1:])); len(fields) > 0 {
		return fields[0]
	}
	return ""
}

func (p *proofCase) ready(i int) {
	p.t.Helper()
	pair := p.pairs[i]
	removeMust(p.t, pair.exit.SetReadDeadline(time.Now().Add(proofPipeWait)))
	line, err := pair.lines.ReadString('\n')
	text, ok := strings.CutPrefix(strings.TrimSpace(line), "ready ")
	pid, convErr := strconv.Atoi(text)
	if err != nil || !ok || convErr != nil {
		p.t.Fatalf("%s: helper %d did not become ready", p.name, i)
	}
	pair.birth, err = proofBorn(pid)
	removeMust(p.t, err)
	if live, err := pair.birth.live(); err != nil || !live {
		p.t.Fatalf("%s: helper %d ended while becoming ready", p.name, i)
	}
}

// ends reports EOF, which no signal or message of the inner test can imitate.
func (p *proofCase) ends(pair *proofPipePair, wait time.Duration) bool {
	for deadline := time.Now().Add(wait); !pair.ended; {
		_ = pair.exit.SetReadDeadline(deadline)
		_, err := pair.lines.ReadString('\n')
		if errors.Is(err, io.EOF) {
			pair.ended = true
		} else if err != nil {
			return false
		}
	}
	return true
}

// open is asked while the inner process waits for an answer.
func (p *proofCase) open(i int) bool { return !p.ends(p.pairs[i], 100*time.Millisecond) }

func (p *proofCase) start(args ...string) {
	t := p.t
	t.Helper()
	receipts, childReceipts := p.pipe()
	childAnswer, answer := p.pipe()
	p.receipts, p.answer, p.lines = receipts, answer, bufio.NewReader(receipts)
	cmd := exec.Command(p.binary, append([]string{"-test.run=^TestProofOwnerInner$", "-test.timeout=" + proofInnerWait.String(), "--", proofInnerMode, p.name, p.dir}, args...)...)
	cmd.Env = []string{"WITSELF_HOME=" + t.TempDir(), "DSH_HOME=" + t.TempDir(), "TMPDIR=" + os.TempDir()}
	cmd.ExtraFiles = []*os.File{childReceipts, childAnswer}
	for _, pair := range p.pairs {
		// A helper started out here already has its pair. The inner test must
		// not hold a copy that would keep the pipe open.
		if len(p.children) == 0 {
			cmd.ExtraFiles = append(cmd.ExtraFiles, pair.childLife, pair.childExit)
		}
	}
	cmd.Stdout, cmd.Stderr = &p.output, &p.output
	p.inner = p.spawn("inner test", cmd)
	_, _ = childReceipts.Close(), childAnswer.Close()
	for _, pair := range p.pairs {
		_, _ = pair.childLife.Close(), pair.childExit.Close()
	}
}

// receipt returns the inner test's next event. It then waits for answer.
func (p *proofCase) receipt() (string, string) { return p.receiptWithin(proofInnerWait) }

func (p *proofCase) receiptWithin(wait time.Duration) (string, string) {
	p.t.Helper()
	removeMust(p.t, p.receipts.SetReadDeadline(time.Now().Add(wait)))
	line, err := p.lines.ReadString('\n')
	if err != nil {
		return "", ""
	}
	event, detail, _ := strings.Cut(strings.TrimSpace(line), " ")
	p.seen = append(p.seen, event)
	return event, detail
}

func (p *proofCase) expect(want string) string {
	p.t.Helper()
	event, detail := p.receipt()
	if event != want {
		p.t.Fatalf("%s: inner test reached %q, want %q", p.name, event, want)
	}
	return detail
}

func (p *proofCase) resume() {
	p.t.Helper()
	if _, err := p.answer.Write([]byte{1}); err != nil {
		p.t.Fatalf("%s: inner test left its handshake", p.name)
	}
}

// failed joins the inner test and checks that it failed for the listed reasons
// and no other.
func (p *proofCase) failed(want ...string) {
	t := p.t
	t.Helper()
	if !p.joins(p.inner) {
		t.Fatalf("%s: inner test did not exit after its handshake", p.name)
	}
	if code := p.inner.cmd.ProcessState.ExitCode(); code != 1 {
		t.Fatalf("%s: inner test exited with %d, want its intentional failure", p.name, code)
	}
	var got []string
	for _, match := range regexp.MustCompile(`(?m)^\s+[a-z0-9_]+_test\.go:[0-9]+: (.*)$`).FindAllStringSubmatch(p.output.String(), -1) {
		got = append(got, match[1])
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s: inner failures %q, want %q", p.name, got, want)
	}
}

func (p *proofCase) folder(want bool) {
	p.t.Helper()
	if _, err := os.Lstat(p.dir); (err == nil) != want || err != nil && !errors.Is(err, os.ErrNotExist) {
		p.t.Errorf("%s: folder present %t, want %t", p.name, !want, want)
	}
}

// retained checks the folder and its note without printing either.
func (p *proofCase) retained(role, root string) { p.t.Helper(); p.retainedCall(role, root, "") }

func (p *proofCase) retainedCall(role, root, call string) {
	t := p.t
	t.Helper()
	if _, err := proofPrivate(p.dir, os.ModeDir|0700); err != nil {
		t.Fatalf("%s: unresolved folder was not retained as private", p.name)
	}
	path := filepath.Join(p.dir, proofNote)
	if _, err := proofPrivate(path, 0600); err != nil {
		t.Fatalf("%s: private recovery note is missing", p.name)
	}
	var note []proofUnresolved
	if json.Unmarshal(fixtureBytes(t, path), &note) != nil || len(note) == 0 {
		t.Fatalf("%s: private recovery note is unreadable", p.name)
	}
	for _, item := range note {
		if item.Role == role && item.Root == root && item.Reason != "" && item.Call == call {
			return
		}
	}
	t.Errorf("%s: private recovery note does not identify the held root", p.name)
}

// proofInner is the inner side of one case.
type proofInner struct {
	t        *testing.T
	name     string
	dir      string
	args     []string
	receipts *os.File
	answer   *os.File
	late     chan struct{}
}

// inert replaces the only sender. The case then reaches no process, compared
// or not, and an attempt still shows.
func (n *proofInner) inert(o *proofOwner) {
	o.send = func(int, int, syscall.Signal) error {
		n.say("signal", "")
		return nil
	}
}

func (n *proofInner) say(event, detail string) {
	var answer [1]byte
	if _, err := fmt.Fprintf(n.receipts, "%s %s\n", event, detail); err != nil {
		os.Exit(88)
	}
	if _, err := io.ReadFull(n.answer, answer[:]); err != nil {
		os.Exit(89) // The outer test is gone or has already failed.
	}
}

// TestProofOwnerInner is a case's other process. Alone it has nothing to do.
func TestProofOwnerInner(t *testing.T) {
	at := slices.Index(os.Args, "--")
	if at < 0 || len(os.Args) < at+4 || os.Args[at+1] != proofInnerMode {
		return
	}
	name, dir, args := os.Args[at+2], os.Args[at+3], os.Args[at+4:]
	switch name {
	case "suspend":
		proofSuspend(t, dir, args)
		return
	case "outside":
		proofOutside(t, dir)
		return
	}
	pipes := proofPipes(3, 2)
	n := &proofInner{t: t, name: name, dir: dir, args: args, receipts: pipes[0], answer: pipes[1]}
	// Registered first, so it reports after the owner's own last cleanup.
	t.Cleanup(func() {
		n.say("cleanup", "")
		if n.late != nil { // A call that the owner did not wait for.
			detail := "running"
			select {
			case <-n.late:
				detail = "returned"
			case <-time.After(proofPipeWait):
			}
			n.say("late", detail)
		}
	})
	o := newProofOwner(t, dir)
	o.budget = 8 * time.Second
	o.tools = func(_ context.Context, root string) (string, error) { return filepath.Join(root, "tools"), nil }
	switch name {
	case "SecondStart":
		n.secondStart(o)
	case "Suspended", "UnknownMember":
		n.suspended(o)
	case "ForeignPID":
		n.foreign(o)
	case "HandleRecheck":
		n.recheck(o)
	case "IntentMismatch":
		n.mismatch(o)
	case "OutsideRecord", "CappedEnd":
		n.outside(o)
	case "DirectContext":
		n.directContext(o)
	case "DirectUnjoined":
		n.directUnjoined(o)
	case "LostTail":
		n.lostTail(o)
	case "Adopted":
		n.adopted(o)
	case "Reclaim":
		n.unreclaimed(o)
	default:
		n.descendants(o)
	}
}

// root lays out one protected root with a read-only generation and tools.
func (n *proofInner) root(name string) string {
	t := n.t
	t.Helper()
	root := filepath.Join(n.dir, name)
	binary, err := os.Executable()
	removeMust(t, err)
	for _, dir := range []string{root, filepath.Join(root, "pg"), filepath.Join(root, "tools")} {
		removeMust(t, os.Mkdir(dir, 0700))
	}
	for _, tool := range []string{"pg_ctl", "postgres"} {
		removeMust(t, os.Symlink(binary, filepath.Join(root, "tools", tool)))
	}
	removeWrite(t, root, "payload/generation/file", nil)
	removeMust(t, os.Chmod(filepath.Join(root, "payload", "generation"), 0500))
	return root
}

func (n *proofInner) helper(o *proofOwner, pairs int, args ...string) *exec.Cmd {
	n.t.Helper()
	binary, err := os.Executable()
	removeMust(n.t, err)
	cmd := exec.CommandContext(n.t.Context(), binary, append([]string{proofHelperMode}, args...)...)
	cmd.Env = o.environment(n.t)
	cmd.ExtraFiles = proofPipes(proofFirstPair, 2*pairs)
	return cmd
}

func (n *proofInner) secondStart(o *proofOwner) {
	t := n.t
	pair := &proofPair{owner: o, modes: [2]string{"first", "second"}}
	t.Cleanup(func() {
		// Only the registered join sets the state.
		if c := pair.contenders[0]; c != nil && c.state != nil {
			n.say("join", "joined")
			return
		}
		n.say("join", "unjoined")
	})
	absent := filepath.Join(n.dir, "absent-executable")
	err := pair.run(t, func(i int) (*exec.Cmd, error) {
		if i == 0 {
			return n.helper(o, 1, "hold"), nil
		}
		for _, file := range pair.contenders[0].cmd.ExtraFiles {
			removeMust(t, file.Close())
		}
		n.say("first", "")
		return exec.CommandContext(t.Context(), absent), nil
	})
	var startErr *os.PathError
	if !errors.As(err, &startErr) || startErr.Path != absent || !errors.Is(startErr, syscall.ENOENT) {
		t.Fatal("inner: wrong second start result")
	}
	t.Fatal("inner: second start returned ENOENT")
}

// descendants runs the cases whose installer leaves fake postmasters.
func (n *proofInner) descendants(o *proofOwner) {
	t := n.t
	names, cut := []string{"cell"}, ""
	if n.name == "NumberedRoots" {
		names = []string{"0", "1"}
	}
	budgets := n.name == "NumberedRoots" && len(n.args) > 0
	if budgets {
		// The outer process measures one fork+exec+init of the race-instrumented
		// test binary on the current host and passes a derived budget as the
		// second argument. budget/2 must cover one such fork (via proofHalf on
		// the shutdown of root 1 below). An absent or unparseable value fails
		// loudly instead of silently reusing a flaky absolute wall value.
		if len(n.args) < 2 {
			t.Fatal("inner: NumberedRoots/budgets requires a budget argument")
		}
		d, err := time.ParseDuration(n.args[1])
		if err != nil || d <= 0 {
			t.Fatalf("inner: invalid budget argument %q: %v", n.args[1], err)
		}
		o.budget = d
	}
	if n.name == "Retains" {
		if cut = n.args[0]; cut == "direct" {
			names = nil // This process launches instead.
		}
	}
	args := []string{"installer", cut}
	for _, name := range names {
		args = append(args, n.root(name))
	}
	send := o.send
	o.send = func(fd, pid int, sig syscall.Signal) error {
		if cwd, _ := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid)); budgets && cwd == filepath.Join(n.dir, "0", "pg") {
			return nil // This one never hears of it and spends its root's budget.
		}
		if n.name == "PIDFileGone" && sig == syscall.SIGTERM {
			detail := "present"
			if _, err := os.Lstat(filepath.Join(n.dir, "cell", "pg", "postmaster.pid")); errors.Is(err, os.ErrNotExist) {
				detail = "absent"
			}
			n.say("fallback", detail)
		}
		return send(fd, pid, sig)
	}
	var c *proofContender
	t.Cleanup(func() {
		if c != nil && c.state != nil && c.killAttempted {
			n.say("join", "joined")
			return
		}
		n.say("join", "unjoined")
	})
	cmd := n.helper(o, 1+len(names), args...)
	c = o.begin(t, "installer", cmd)
	for _, file := range cmd.ExtraFiles {
		removeMust(t, file.Close())
	}
	n.say("ready", "")
	switch n.name {
	case "OpenStart":
		n.openStart(o)
	case "Retains":
		if cut == "direct" {
			n.direct(o)
			break
		}
		names, err := filepath.Glob(filepath.Join(o.recorder.dir, "*-0002.intent"))
		if err != nil || len(names) != 1 {
			t.Fatal("inner: no open intent")
		}
		switch cut {
		case "partial": // The write of the identity was cut short.
			fixtureWrite(t, strings.TrimSuffix(names[0], "intent")+"identity", []byte(`{"Root":`))
		case "lost": // The next record still shows that there was one.
			removeMust(t, os.Remove(names[0]))
		case "unjoined": // No descendant is asked for beside such a launcher.
			o.runs = append(o.runs, &proofRun{mode: "stuck", c: &proofContender{done: make(chan struct{})}})
		}
	case "ParentLoss":
		if syscall.Kill(os.Getpid(), syscall.SIGKILL) != nil {
			t.Fatal("inner: could not end itself")
		}
		select {}
	}
	t.Fatal("inner: installer abandoned")
}

// direct launches from this process. One program publishes its product record
// while it runs and has ended since; the other one never shows an identity.
func (n *proofInner) direct(o *proofOwner) {
	t := n.t
	root := n.root("cell")
	binary, err := os.Executable()
	removeMust(t, err)
	_, err = proofDirect(t, o, proofCall{name: "brief", root: root, roles: []string{"postgres", "server"}}, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, proofPublished(root, exec.CommandContext(ctx, binary, proofHelperMode, "brief"))
	})
	removeMust(t, err)
}

// proofPublished runs cmd as the product runs its postmaster in a direct call:
// a process record appears while the command lives.
func proofPublished(root string, cmd *exec.Cmd) error {
	cmd.Env = []string{}
	if err := cmd.Start(); err != nil {
		return err
	}
	for _, file := range cmd.ExtraFiles {
		_ = file.Close() // Only the command holds its pipes.
	}
	birth, err := proofBorn(cmd.Process.Pid)
	if err == nil {
		var raw []byte
		if raw, err = json.Marshal(localcell.ProcessRecord{PID: birth.PID, StartTime: birth.Start, Root: root, Component: "postgres"}); err == nil {
			run := filepath.Join(root, "run")
			err = errors.Join(os.Mkdir(run, 0700), os.WriteFile(filepath.Join(run, "postgres.json"), raw, 0600))
		}
	}
	return errors.Join(err, cmd.Wait())
}

// adopted asks twice for a refusal. The second call does not refuse.
func (n *proofInner) adopted(o *proofOwner) {
	t := n.t
	refusal := errors.New("refused")
	call := proofCall{name: "refused call", root: n.root("cell"), refused: func(err error) bool { return errors.Is(err, refusal) }}
	for _, result := range []error{refusal, nil} {
		if o.held() {
			t.Fatal("inner: the refusal was held")
		}
		if _, err := proofDirect(t, o, call, func(context.Context) (struct{}, error) { return struct{}{}, result }); !errors.Is(err, result) {
			t.Fatal("inner: wrong result of the call")
		}
	}
	t.Fatal("inner: call did not refuse")
}

// unreclaimed leaves a folder that the owner has settled but cannot remove.
func (n *proofInner) unreclaimed(o *proofOwner) {
	t := n.t
	root := n.root("cell")
	call, err := o.recorder.attempt(root)
	removeMust(t, err)
	removeMust(t, call.write("returned", proofBirth{}, 0))
	removeWrite(t, root, "pg/closed/file", nil)
	removeMust(t, os.Chmod(filepath.Join(root, "pg", "closed"), 0500))
	t.Fatal("inner: folder cannot be removed")
}

// directContext launches a call that ends only with its context. The helper is
// its command, so the outer test can also end it.
func (n *proofInner) directContext(o *proofOwner) {
	t := n.t
	root := n.root("cell")
	binary, err := os.Executable()
	removeMust(t, err)
	pipes := proofPipes(proofFirstPair, 2)
	const budget = 6 * time.Second
	reserve := time.Now().Add(budget)
	o.outer = func(*testing.T) (time.Time, bool) { return reserve.Add(proofMarkerWait), true }
	_, err = proofDirect(t, o, proofCall{name: "cooperative", root: root, roles: []string{"postgres"}}, func(ctx context.Context) (struct{}, error) {
		detail := "missing"
		if deadline, ok := ctx.Deadline(); ok {
			detail = "late"
			if deadline.Before(reserve) {
				detail = "before"
			}
		}
		cmd := exec.CommandContext(ctx, binary, proofHelperMode, "hold")
		cmd.ExtraFiles = pipes
		go n.say("context", detail)
		return struct{}{}, proofPublished(root, cmd)
	})
	detail := "late"
	if time.Now().Before(reserve) {
		detail = "before"
	}
	n.say("returned", detail)
	var ended *exec.ExitError
	if !errors.As(err, &ended) {
		t.Fatal("inner: the call did not end with its context")
	}
	t.Fatal("inner: cooperative call returned")
}

// directUnjoined launches a call that nothing here can end.
func (n *proofInner) directUnjoined(o *proofOwner) {
	t := n.t
	root := n.root("cell")
	binary, err := os.Executable()
	removeMust(t, err)
	pipes := proofPipes(proofFirstPair, 2)
	n.inert(o)
	n.late = make(chan struct{})
	outer := time.Now().Add(proofMarkerWait + 2*time.Second)
	o.outer = func(*testing.T) (time.Time, bool) { return outer, true }
	t.Run("deaf", func(t *testing.T) {
		_, _ = proofDirect(t, o, proofCall{name: "deaf call", root: root, roles: []string{"postgres"}}, func(context.Context) (struct{}, error) {
			defer close(n.late)
			cmd := exec.Command(binary, proofHelperMode, "hold")
			cmd.ExtraFiles = pipes
			return struct{}{}, proofPublished(root, cmd)
		})
		t.Fatal("inner: deaf call returned")
	})
	n.closed(o)
	t.Fatal("inner: deaf call abandoned")
}

// closed tries to use a held folder again. Nothing may start or be written.
func (n *proofInner) closed(o *proofOwner) {
	t := n.t
	before := n.entries(o)
	if c, err := o.start(t, "again", exec.Command(filepath.Join(n.dir, "absent-executable")), nil); c != nil || !errors.Is(err, errProofHeld) {
		t.Error("inner: a held owner launched again")
	}
	t.Run("again", func(t *testing.T) { o.process(t, "binary", "input", "mode") })
	if !slices.Equal(before, n.entries(o)) {
		t.Error("inner: a held folder was written")
	}
}

func (n *proofInner) entries(o *proofOwner) []string {
	n.t.Helper()
	var names []string
	for _, dir := range []string{o.dir, o.recorder.dir} {
		entries, err := os.ReadDir(dir)
		removeMust(n.t, err)
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
	}
	return names
}

// lostTail loses everything this process wrote about its last launch.
func (n *proofInner) lostTail(o *proofOwner) {
	t := n.t
	n.inert(o)
	pipes := proofPipes(proofFirstPair, 4)
	binary, err := os.Executable()
	removeMust(t, err)
	for i, mode := range []string{"first", "last"} {
		cmd := exec.CommandContext(t.Context(), binary, proofHelperMode, "hold")
		cmd.Env, cmd.ExtraFiles = o.environment(t), pipes[2*i:2*i+2]
		o.begin(t, mode, cmd)
		for _, file := range cmd.ExtraFiles {
			removeMust(t, file.Close())
		}
	}
	n.say("ready", "") // Both have written their own records.
	last := fmt.Sprintf("%s-%04d.", o.recorder.self.name(), o.recorder.made())
	for _, phase := range []string{"intent", "identity"} {
		removeMust(t, os.Remove(filepath.Join(o.recorder.dir, last+phase)))
	}
	t.Fatal("inner: last launch lost its records")
}

// outside joins an installer that ended inside a command without a record.
func (n *proofInner) outside(o *proofOwner) {
	t := n.t
	n.inert(o)
	binary, err := os.Executable()
	removeMust(t, err)
	cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestProofOwnerInner$", "-test.timeout=1m", "--", proofInnerMode, "outside", n.root("cell"))
	cmd.Env, cmd.ExtraFiles = o.environment(t), proofPipes(proofFirstPair, 2)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if n.name == "CappedEnd" {
		short := time.Now().Add(proofMarkerWait + 4*time.Second)
		o.outer = func(*testing.T) (time.Time, bool) { return short, true }
	}
	c := o.begin(t, "installer", cmd)
	o.outer = (*testing.T).Deadline // The cap is the launcher's alone.
	for _, file := range cmd.ExtraFiles {
		removeMust(t, file.Close())
	}
	n.say("ready", "")
	if n.name == "CappedEnd" {
		if state := o.join(t, c); state.ExitCode() != 2 || !strings.Contains(output.String(), "panic: test timed out after ") {
			t.Fatal("inner: installer did not end by its own timeout")
		}
	} else {
		c.stopAndWait(proofLimit(t, proofMarkerWait))
		if c.state == nil || c.state.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatal("inner: installer was not ended by its owner")
		}
	}
	n.say("ended", "")
	if !o.settle(t) {
		n.closed(o)
	}
	t.Fatal("inner: installer ended")
}

// proofOutside is an installer inside a command that nobody records, right
// after a recorded one has returned.
func proofOutside(t *testing.T, root string) {
	binary, err := os.Executable()
	removeMust(t, err)
	pipes := proofPipes(3, 2)
	adoptProofLaunches(t)
	returned := proofAttempt(t, root)
	launched, err := proofLaunches.launch(root, filepath.Join(root, "tools", "initdb"), "initdb")
	removeMust(t, err)
	recorded := exec.Command(binary, proofHelperMode, "brief")
	recorded.Env = []string{}
	removeMust(t, recorded.Start())
	launched("identity", recorded.Process.Pid)
	removeMust(t, recorded.Wait())
	launched("returned", 0)
	cmd := exec.Command(binary, proofHelperMode, "hold")
	cmd.Env, cmd.ExtraFiles = []string{}, pipes
	removeMust(t, cmd.Start())
	for _, pipe := range pipes {
		removeMust(t, pipe.Close())
	}
	_ = cmd.Wait()
	returned()
}

// openStart gives the root the product state of a start cut after its
// postmaster, for the real Stop to refuse.
func (n *proofInner) openStart(o *proofOwner) {
	t := n.t
	root := filepath.Join(n.dir, "cell")
	launches, err := o.read()
	removeMust(t, err)
	at := slices.IndexFunc(launches, func(l *proofLaunch) bool { return l.Role == "postgres" })
	if at < 0 {
		t.Fatal("inner: no recorded postmaster")
	}
	birth := launches[at].Birth
	removeManifest(t, root, removeID)
	removeWrite(t, root, ".owner.lock", nil)
	removeWrite(t, root, "run/operation.lock", nil)
	removeProcess(t, root, "postgres", birth.PID, birth.Start)
	removeOpenOperation(t, root, "start")
	cell, err := localcell.New(localcell.Config{Root: root})
	removeMust(t, err)
	state, err := cell.Inspect(t.Context())
	if err != nil || state.Interrupted == nil || state.Interrupted.Operation != "start" || !state.Processes["postgres"].Matches {
		t.Fatal("inner: no live postmaster behind an open start")
	}
	o.product[root] = cell.Stop
}

// foreign records another birth under the number of a process out there.
func (n *proofInner) foreign(o *proofOwner) {
	birth := n.stranger()
	birth.Start += "1"
	entry := n.recorded(o, "postgres")
	removeMust(n.t, entry.write("identity", birth, 0))
	n.inert(o)
	n.t.Fatal("inner: foreign process number abandoned")
}

// recheck gives the number to another process right after the handle is open:
// the first comparison still matched.
func (n *proofInner) recheck(o *proofOwner) {
	entry := n.recorded(o, "server") // No command stops it before a signal.
	removeMust(n.t, entry.write("identity", n.stranger(), 0))
	n.inert(o)
	pin, taken := o.pin, false
	o.pin = func(pid int) (int, error) {
		fd, err := pin(pid)
		n.say("pinned", "")
		taken = true
		return fd, err
	}
	o.live = func(birth proofBirth) (bool, error) {
		if taken {
			birth.Start += "1"
		}
		return birth.live()
	}
	n.t.Fatal("inner: number taken after the handle")
}

// mismatch records a live process under an intent that is not its own.
func (n *proofInner) mismatch(o *proofOwner) {
	entry := n.recorded(o, "postgres")
	switch intent := entry.record; n.args[1] {
	case "root":
		entry.record.Root = filepath.Join(n.dir, "other")
	case "attempt":
		entry.record.Attempt = intent.Attempt + 1
	case "generation":
		entry.record.Generation = "other"
	case "role":
		entry.record.Role = "server"
	}
	removeMust(n.t, entry.write("identity", n.stranger(), 0))
	n.inert(o)
	n.t.Fatal("inner: mismatched identity abandoned")
}

// stranger is a live process that the outer test owns.
func (n *proofInner) stranger() proofBirth {
	n.t.Helper()
	pid, err := strconv.Atoi(n.args[0])
	removeMust(n.t, err)
	birth, err := proofBorn(pid)
	removeMust(n.t, err)
	return birth
}

func (n *proofInner) recorded(o *proofOwner, role string) *proofEntry {
	n.t.Helper()
	root := n.root("cell")
	_, err := o.recorder.attempt(root)
	removeMust(n.t, err)
	entry, err := o.recorder.intend(root, "generation", role)
	removeMust(n.t, err)
	return entry
}

// suspended joins an installer that runs the real suspended-bootstrap test
// against synthetic members of a group that the outer test made.
func (n *proofInner) suspended(o *proofOwner) {
	t := n.t
	binary, err := os.Executable()
	removeMust(t, err)
	cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestProofOwnerInner$", "-test.timeout=1m", "--", proofInnerMode, "suspend", filepath.Join(n.dir, "cell"), n.args[0])
	cmd.Env = o.environment(t)
	var output bytes.Buffer
	cmd.Stdout = &output
	state := o.run(t, "suspend", cmd)
	if state.ExitCode() != 1 || !strings.Contains(output.String(), "installation returned with an initdb group member") {
		t.Fatal("inner: the suspended bootstrap did not reach its group check")
	}
	launches, err := o.read()
	removeMust(t, err)
	at := slices.IndexFunc(launches, func(l *proofLaunch) bool { return l.Role == "bootstrap" })
	if at < 0 {
		t.Fatal("inner: no recorded bootstrap")
	}
	raw, err := json.Marshal(launches[at].proofRecord)
	removeMust(t, err)
	n.say("suspended", string(raw))
	t.Fatal("inner: suspended bootstrap abandoned")
}

// proofSuspend stands in for Install alone: it reports the synthetic initdb and
// returns while the group still lives, which the product promises not to do.
func proofSuspend(t *testing.T, root string, args []string) {
	leader, err := strconv.Atoi(args[0])
	removeMust(t, err)
	adoptProofLaunches(t)
	var observe func(string) error
	attachObserver = func(fn func(string) error, _ rowCheck) { observe = fn }
	testSuspendedBootstrap(t, Request{Root: root}, func(context.Context, Request) (Result, error) {
		launched, err := proofLaunches.launch(root, filepath.Join(root, "tools", "initdb"), "initdb")
		removeMust(t, err)
		launched("identity", leader)
		removeMust(t, observe("initdb_pid "+strconv.Itoa(leader)))
		return Result{}, &Error{Reason: Failed}
	})
}

func TestProofOwnerSecondStart(t *testing.T) {
	p := newProofCase(t, "SecondStart", 1)
	p.start()
	p.expect("first")
	p.ready(0)
	if !p.open(0) {
		t.Fatal("SecondStart: first helper ended before the second start")
	}
	p.resume()
	if verdict := p.expect("join"); verdict != "joined" {
		t.Fatalf("SecondStart: join receipt records %s", verdict)
	}
	if p.open(0) {
		t.Fatal("SecondStart: joined helper still holds its pipe")
	}
	p.folder(true)
	p.resume()
	p.expect("cleanup")
	p.folder(false)
	p.resume()
	p.failed("inner: second start returned ENOENT")
}

// proofDescendants runs an inner test up to its last receipt. After the join of
// the killed installer its postmasters must still run: that is the gap.
func proofDescendants(p *proofCase, args ...string) {
	t := p.t
	t.Helper()
	p.start(args...)
	p.expect("ready")
	for i := range p.pairs {
		p.ready(i)
	}
	p.resume()
	if verdict := p.expect("join"); verdict != "joined" || p.open(0) {
		t.Fatalf("%s: installer wait did not complete", p.name)
	}
	for i := range p.pairs[1:] {
		if !p.open(i + 1) {
			t.Fatalf("%s: descendant %d did not outlive its installer", p.name, i+1)
		}
	}
	p.folder(true)
	p.resume()
}

// proofEnded checks the descendants while the inner test still waits.
func (p *proofCase) proofEnded() {
	p.t.Helper()
	for i := range p.pairs[1:] {
		if p.open(i + 1) {
			p.t.Errorf("%s: descendant %d still holds its pipe after cleanup and before inner exit", p.name, i+1)
		}
	}
	if p.t.Failed() {
		p.t.FailNow()
	}
	p.folder(false)
	p.resume()
}

func TestProofOwnerContenderKilled(t *testing.T) {
	p := newProofCase(t, "ContenderKilled", 2)
	proofDescendants(p)
	p.expect("cleanup")
	p.proofEnded()
	p.failed("inner: installer abandoned")
}

func TestProofOwnerNumberedRoots(t *testing.T) {
	p := newProofCase(t, "NumberedRoots", 3)
	proofDescendants(p)
	p.expect("cleanup")
	for i, name := range []string{"0", "1"} {
		if p.open(i + 1) {
			t.Errorf("NumberedRoots: descendant of root %s was not ended", name)
		}
		if _, err := os.Lstat(filepath.Join(p.dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("NumberedRoots: root %s was not removed", name)
		}
	}
	p.proofEnded()
	p.failed("inner: installer abandoned")
	t.Run("budgets", func(t *testing.T) {
		p := newProofCase(t, "NumberedRoots", 3)
		// Measure one fork+exec+init of the race-instrumented test binary on
		// this host, then derive the inner's per-root budget from it. The fake
		// pg_ctl stop the inner runs during root 1's shutdown is a symlink to
		// the same binary and runs under a proofHalf(budget)-deadlined context,
		// so budget/2 must cover one such fork comfortably.
		measured := proofMeasureLaunch(t)
		// Eight times the measurement leaves four launches' worth of time
		// inside the half of the budget that a stop command gets. The floor
		// is the two seconds this case had before. The ceiling is a ninth of
		// proofInnerWait, which is both the inner test's own time limit and
		// the wait the outer test gives each of its messages: the first root
		// spends its whole budget and the second at most half of one, so the
		// two together stay within a sixth of that wait.
		budget := max(2*time.Second, 8*measured)
		if ceiling := proofInnerWait / 9; budget > ceiling {
			budget = ceiling
		}
		proofDescendants(p, "budgets", budget.String())
		p.expect("cleanup")
		if !p.open(1) || p.open(2) {
			t.Fatal("NumberedRoots: the first root spent the budget of the second")
		}
		p.retained("postgres", filepath.Join(p.dir, "0"))
		p.resume()
		p.failed("inner: installer abandoned", `proof owner retained mode "installer" root 1 role postgres: still running`)
	})
}

func TestProofOwnerPIDFileGone(t *testing.T) {
	p := newProofCase(t, "PIDFileGone", 2)
	proofDescendants(p)
	event, detail := p.receipt()
	if event == "fallback" {
		if detail != "absent" || !p.open(1) {
			t.Fatal("PIDFileGone: the fake stop did not leave a live process without its file")
		}
		p.resume()
		event, _ = p.receipt()
	}
	if event != "cleanup" {
		t.Fatalf("PIDFileGone: inner test reached %q, want its cleanup receipt", event)
	}
	p.proofEnded()
	if !slices.Contains(p.seen, "fallback") {
		t.Error("PIDFileGone: the fake stop was not followed by a fallback")
	}
	p.failed("inner: installer abandoned")
}

func TestProofOwnerOpenStart(t *testing.T) {
	p := newProofCase(t, "OpenStart", 2)
	proofDescendants(p)
	p.expect("cleanup")
	p.proofEnded()
	p.failed("inner: installer abandoned",
		`proof owner mode "installer" root 1 role postgres: product stop refused: `+proofOpenJournal)
}

// The product's fixed refusal of an ordinary command behind an open one.
const proofOpenJournal = "local cell operation interrupted; run repair first"

func TestProofOwnerRetains(t *testing.T) {
	const held = "proof owner retained mode "
	missing := held + `"installer" root 1 role postgres: identity missing after intent`
	for _, tc := range []struct {
		cut, role string
		want      []string
	}{
		{"missing", "pg_ctl", []string{held + `"installer" root 1 role pg_ctl: identity missing after intent`, missing}},
		{"partial", "pg_ctl", []string{held + `"installer" root 1 role pg_ctl: record partial or altered`, missing}},
		{"lost", "records", []string{held + `"parent" root 0 role records: launch records damaged`}},
		{"unjoined", "launcher", []string{held + `"stuck" launcher 2: join unproved`}},
		{"direct", "server", []string{held + `"parent" root 1 role server: identity missing after intent`}},
	} {
		t.Run(tc.cut, func(t *testing.T) {
			p := newProofCase(t, "Retains", 2)
			// Nothing starts, so the second pair has no holder at all.
			p.start(tc.cut)
			p.expect("ready")
			p.ready(0)
			p.resume()
			if verdict := p.expect("join"); verdict != "joined" || p.open(0) {
				t.Fatal("Retains: installer wait did not complete")
			}
			p.resume()
			p.expect("cleanup")
			root := filepath.Join(p.dir, "cell")
			if tc.role == "records" || tc.role == "launcher" {
				p.retained(tc.role, p.dir) // Any root below may be affected.
			} else {
				p.retained(tc.role, root)
			}
			if _, err := os.Lstat(filepath.Join(root, "payload", "generation", "file")); err != nil {
				t.Error("Retains: root content was removed")
			}
			if info, err := os.Lstat(filepath.Join(root, "payload", "generation")); err != nil || info.Mode().Perm() != 0500 {
				t.Error("Retains: permissions of the unresolved root were changed")
			}
			p.resume()
			p.failed(append([]string{"inner: installer abandoned"}, tc.want...)...)
		})
	}
	t.Run("adopted", func(t *testing.T) {
		p := newProofCase(t, "Adopted", 0)
		p.start()
		p.expect("cleanup")
		p.retainedCall("attempt", filepath.Join(p.dir, "cell"), "refused call")
		p.resume()
		p.failed(held+`"parent" root 1 role attempt: refusal did not happen`, "inner: call did not refuse")
	})
	t.Run("reclaim", func(t *testing.T) {
		p := newProofCase(t, "Reclaim", 0)
		p.start()
		p.expect("cleanup")
		p.retained("folder", p.dir)
		p.resume()
		p.failed("inner: folder cannot be removed", held+`"parent" root 0 role folder: could not remove the short temporary folder`)
	})
}

// proofStranger starts the process that ForeignPID and its relatives record.
func proofStranger(t *testing.T, name string, args ...string) *proofCase {
	t.Helper()
	p := newProofCase(t, name, 1)
	pair := p.pairs[0]
	cmd := exec.Command(p.binary, proofHelperMode, "foreign")
	cmd.Env, cmd.ExtraFiles = []string{}, []*os.File{pair.childLife, pair.childExit}
	p.children = append(p.children, p.spawn("foreign process", cmd))
	p.ready(0)
	p.start(append([]string{strconv.Itoa(pair.birth.PID)}, args...)...)
	return p
}

// untouched proves that the foreign process lives and heard no signal.
func (p *proofCase) untouched() {
	t, pair := p.t, p.pairs[0]
	t.Helper()
	_, err := pair.life.Write([]byte{1})
	removeMust(t, err)
	removeMust(t, pair.exit.SetReadDeadline(time.Now().Add(proofPipeWait)))
	if line, err := pair.lines.ReadString('\n'); err != nil || line != "answer\n" {
		t.Fatalf("%s: the foreign process was signaled or no longer answers", p.name)
	}
	if live, err := pair.birth.live(); err != nil || !live {
		t.Fatalf("%s: the foreign process did not survive", p.name)
	}
}

func TestProofOwnerForeignPID(t *testing.T) {
	p := proofStranger(t, "ForeignPID")
	if event, _ := p.receipt(); event == "signal" {
		t.Fatal("ForeignPID: a signal was attempted for a process with another birth")
	} else if event != "cleanup" {
		t.Fatalf("ForeignPID: inner test reached %q, want its cleanup receipt", event)
	}
	p.folder(false)
	p.resume()
	p.failed("inner: foreign process number abandoned")
	p.untouched()
}

func TestProofOwnerHandleRecheck(t *testing.T) {
	p := proofStranger(t, "HandleRecheck")
	p.expect("pinned") // Only a first comparison that matched leads here.
	p.resume()
	if event, _ := p.receipt(); event == "signal" {
		t.Fatal("HandleRecheck: a signal was attempted after the number had changed hands")
	} else if event != "cleanup" {
		t.Fatalf("HandleRecheck: inner test reached %q, want its cleanup receipt", event)
	}
	p.folder(false)
	p.resume()
	p.failed("inner: number taken after the handle")
	p.untouched()
}

func TestProofOwnerIntentMismatch(t *testing.T) {
	for _, field := range []string{"root", "attempt", "generation", "role"} {
		t.Run(field, func(t *testing.T) {
			p := proofStranger(t, "IntentMismatch", field)
			if event, _ := p.receipt(); event == "signal" {
				t.Fatal("IntentMismatch: the root was not held before a signal was attempted")
			} else if event != "cleanup" {
				t.Fatalf("IntentMismatch: inner test reached %q, want its cleanup receipt", event)
			}
			p.retained("postgres", filepath.Join(p.dir, "cell"))
			p.resume()
			p.failed("inner: mismatched identity abandoned",
				`proof owner retained mode "parent" root 1 role postgres: record does not match its intent`)
			p.untouched()
		})
	}
}

// proofOutsideRecord follows an installer that ends inside an unrecorded
// command. The helper is that command, and only its lifeline ends it.
func proofOutsideRecord(t *testing.T, name string) {
	t.Helper()
	p := newProofCase(t, name, 1)
	p.start()
	p.expect("ready")
	p.ready(0)
	p.resume()
	p.expect("ended")
	if !p.open(0) {
		t.Fatalf("%s: the unrecorded command ended with its installer", name)
	}
	p.folder(true)
	p.resume()
	if event, _ := p.receipt(); event != "cleanup" {
		t.Fatalf("%s: inner test reached %q, want its cleanup receipt", name, event)
	}
	p.retained("launcher", p.dir)
	if !p.open(0) {
		t.Fatalf("%s: the unrecorded command was ended", name)
	}
	p.resume()
	p.failed(`proof owner retained mode "installer" launcher 1: ended outside a record`,
		errProofHeld.Error(), "inner: installer ended")
	removeMust(t, p.pairs[0].life.Close())
	if !p.ends(p.pairs[0], proofPipeWait) {
		t.Fatalf("%s: the unrecorded command did not end with its lifeline", name)
	}
}

func TestProofOwnerOutsideRecord(t *testing.T) {
	proofOutsideRecord(t, "OutsideRecord")
	// Which last record shows an end, read back from real files.
	type step = func(*proofRecorder, string)
	call := func(phases ...string) step {
		return func(r *proofRecorder, root string) {
			entry, err := r.attempt(root)
			removeMust(t, err)
			for _, phase := range phases {
				removeMust(t, entry.write(phase, proofBirth{}, 0))
			}
		}
	}
	command := func(tool string, phases ...string) step {
		return func(r *proofRecorder, root string) {
			launched, err := r.launch(root, filepath.Join(root, "tools", tool), tool)
			removeMust(t, err)
			for _, phase := range phases {
				launched(phase, os.Getpid())
			}
		}
	}
	for _, tc := range []struct {
		name  string
		steps []step
		want  bool
	}{
		{"nothing", nil, false},
		{"open_call", []step{call()}, false},
		{"returned_call", []step{call("returned")}, true},
		{"declared_cut", []step{call("cut")}, true},
		{"command_intent", []step{call(), command("initdb")}, true},
		{"command_identity", []step{call(), command("pg_ctl", "identity")}, true},
		{"returned_command", []step{call(), command("initdb", "identity", "returned")}, false},
		{"failed_command", []step{call(), command("pg_ctl", "failed")}, false},
		{"second_command", []step{call(), command("initdb", "identity", "returned"), command("pg_ctl", "identity")}, true},
		{"command_then_return", []step{call("returned"), command("initdb", "identity")}, true},
		{"second_call", []step{call("returned"), call()}, false},
		{"abandoned_call", []step{call(), call("returned")}, false},
		{"abandoned_command", []step{call(), command("initdb", "identity"), call("returned")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Nobody has to end the process that these records name: this one.
			o := &proofOwner{}
			dir := filepath.Join(t.TempDir(), "records")
			err := os.Mkdir(dir, 0700)
			removeMust(t, err)
			o.recordInfo, err = proofPrivate(dir, os.ModeDir|0700)
			removeMust(t, err)
			o.recorder, err = openProofRecorder(dir)
			removeMust(t, err)
			for _, step := range tc.steps {
				step(o.recorder, filepath.Join(filepath.Dir(dir), "cell"))
			}
			launches, err := o.read()
			removeMust(t, err)
			if got := proofEndShown(launches, o.recorder.self); got != tc.want {
				t.Fatalf("end shown %t, want %t", got, tc.want)
			}
		})
	}
}

func TestProofOwnerCappedEnd(t *testing.T) { proofOutsideRecord(t, "CappedEnd") }

func TestProofOwnerDirectContext(t *testing.T) {
	p := newProofCase(t, "DirectContext", 1)
	p.start()
	if detail := p.expect("context"); detail != "before" {
		t.Fatalf("DirectContext: deadline of the launch before the reserve: %s", detail)
	}
	p.ready(0)
	p.resume()
	if event, detail := p.receiptWithin(proofPipeWait); event != "returned" || detail != "before" {
		t.Fatalf("DirectContext: cooperative call reached %q %s, want its return before the reserve", event, detail)
	}
	if p.open(0) {
		t.Fatal("DirectContext: the call returned beside its command")
	}
	p.folder(true)
	p.resume()
	p.expect("cleanup")
	p.folder(false)
	p.resume()
	p.failed("inner: cooperative call returned")

	t.Run("admission", func(t *testing.T) {
		now := time.Now()
		cfg := localcell.Config{Timeout: 7 * time.Second, MigrationWait: 11 * time.Second}
		for _, tc := range []struct {
			name    string
			waits   []time.Duration
			sum     time.Duration
			bounded bool
		}{
			{"none", nil, 0, true},
			{"install", proofInstallWaits(cfg), 4*cfg.Timeout + cfg.MigrationWait, true},
			{"recovery", proofRecoveryWaits(cfg), 9*cfg.Timeout + 2*cfg.MigrationWait, true},
			{"unbounded", proofRecoveryWaits(cfg), 9*cfg.Timeout + 2*cfg.MigrationWait, false},
			{"beyond_maximum", []time.Duration{proofChildTimeout}, 0, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				enough := now.Add(proofMarkerWait + tc.sum + time.Millisecond)
				got, err := proofAdmission(now, enough, tc.bounded, tc.waits...)
				if tc.name == "beyond_maximum" {
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Fatal("waits beyond the longest budget were admitted")
					}
					return
				}
				if want := tc.sum + time.Millisecond; err != nil || tc.bounded && got != want || !tc.bounded && got != proofChildTimeout {
					t.Fatalf("budget %v (%v) for waits of %v", got, err, tc.sum)
				}
				if _, err := proofAdmission(now, enough.Add(-time.Millisecond), true, tc.waits...); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal("a launch without time beyond its waits and the reserve was admitted")
				}
			})
		}
		// A product default stands in only where the configuration has none.
		cfg.MigrationWait = 0
		if proofReadiness(cfg) != cfg.Timeout+runtimeconfig.DefaultMigrationWait {
			t.Fatal("the default migration wait is not the product's")
		}
	})
}

func TestProofOwnerDirectUnjoined(t *testing.T) {
	p := newProofCase(t, "DirectUnjoined", 1)
	p.start()
	p.ready(0)
	event, _ := p.receiptWithin(proofPipeWait)
	if event != "cleanup" {
		t.Fatalf("DirectUnjoined: %q instead of retention at the owner's deadline", event)
	}
	if !p.open(0) {
		t.Fatal("DirectUnjoined: the call did not outlive the owner's deadline")
	}
	p.retainedCall("attempt", filepath.Join(p.dir, "cell"), "deaf call")
	p.resume()
	removeMust(t, p.pairs[0].life.Close())
	if detail := p.expect("late"); detail != "returned" || p.open(0) {
		t.Fatal("DirectUnjoined: the released call did not complete")
	}
	p.resume()
	p.failed(`proof owner retained mode "parent" root 1 role attempt: direct launch not joined`, errProofHeld.Error(),
		"inner: deaf call abandoned")
}

func TestProofOwnerLostTail(t *testing.T) {
	p := newProofCase(t, "LostTail", 2)
	p.start()
	p.expect("ready")
	p.ready(0)
	p.ready(1)
	p.resume()
	if event, _ := p.receipt(); event != "cleanup" {
		t.Fatalf("LostTail: inner test reached %q, want its cleanup receipt", event)
	}
	if p.open(0) || p.open(1) {
		t.Fatal("LostTail: a joined launcher still holds its pipe")
	}
	p.retained("records", p.dir)
	p.resume()
	p.failed("inner: last launch lost its records",
		`proof owner retained mode "parent" root 0 role records: launch records missing`)
}

// TestProofOwnerOuterDeadline withholds the end of one real child at a time.
// The cleanup of a case must give up on it, keep the folder and say so. An
// observer of its own releases the child if the cleanup does not.
func TestProofOwnerOuterDeadline(t *testing.T) {
	for _, name := range []string{"inner test", "leader", "member"} {
		t.Run(strings.ReplaceAll(name, " ", "_"), func(t *testing.T) {
			binary, err := os.Executable()
			removeMust(t, err)
			_, answer, err := os.Pipe()
			removeMust(t, err)
			var failures []string
			p := &proofCase{t: t, name: "OuterDeadline", dir: proofTestFolder(t), binary: binary, answer: answer}
			p.fail = func(format string, args ...any) { failures = append(failures, fmt.Sprintf(format, args...)) }
			// Start with the generous proofPipeWait limit so the setup can wait
			// for every stand-in to finish BEFORE the short reclaim limit is
			// installed. One fork+exec+Go-runtime+race init of the test binary
			// can approach or exceed a one-second wall limit under whole-repo
			// parallel race load; waiting for stand-ins first means reclaim's
			// short limit below is exercised only against the withheld child,
			// which is the behaviour this test is here to prove.
			p.limit = func() time.Time { return proofLimit(t, proofPipeWait) }
			cmd := exec.Command(binary, proofHelperMode, "brief")
			cmd.Env = []string{}
			withheld := &proofChild{name: name, cmd: cmd, done: make(chan struct{})}
			ended := p.spawn(name, cmd)
			release := sync.OnceFunc(func() { close(withheld.done) })
			t.Cleanup(release)
			var other *proofChild
			if name == "inner test" {
				p.inner = withheld
			} else {
				otherCmd := exec.Command(binary, proofHelperMode, "brief")
				otherCmd.Env = []string{}
				other = p.spawn("other", otherCmd)
				p.children = []*proofChild{other, withheld}
			}
			// Wait for every stand-in's own end under the generous limit above.
			// p.joins receives from a channel the spawn goroutine closes when
			// cmd.Wait returns; nothing else between this point and reclaim
			// below reads p.limit or iterates p.children, so joining early
			// changes nothing for the reclaim that follows.
			if !p.joins(ended) {
				t.Fatal("OuterDeadline: stand-in did not end before reclaim")
			}
			if other != nil && !p.joins(other) {
				t.Fatal("OuterDeadline: other stand-in did not end before reclaim")
			}
			// The short limit bounds only waits that are meant to expire: every
			// stand-in has ended, and the withheld child's end is released by
			// this test alone. The inner case waits twice (before and after its
			// kill), the others once, far below the observer's ten seconds.
			p.limit = func() time.Time { return proofLimit(t, time.Second) }
			reclaim := func() bool {
				done := make(chan struct{})
				go func() {
					defer close(done)
					p.reclaim()
				}()
				select {
				case <-done:
					return true
				case <-time.After(10 * time.Second):
					release()
					<-done
					return false
				}
			}
			if !reclaim() {
				t.Fatal("OuterDeadline: the final wait has no limit of its own")
			}
			if !slices.Equal(failures, []string{"OuterDeadline: " + name + " was not joined; its folder is retained"}) {
				t.Fatalf("OuterDeadline: cleanup reported %q", failures)
			}
			p.folder(true)
			// Restore the generous limit for the second reclaim, which must
			// complete without any failure once release() closes withheld.done.
			p.limit = func() time.Time { return proofLimit(t, proofPipeWait) }
			release()
			failures = nil
			if !reclaim() || len(failures) != 0 {
				t.Fatalf("OuterDeadline: cleanup after the release reported %q", failures)
			}
			p.folder(false)
		})
	}
}

// proofTestFolder is a physical folder of this test's own.
func proofTestFolder(t *testing.T) string {
	t.Helper()
	folder, err := os.MkdirTemp("", "proof-owner-")
	removeMust(t, err)
	folder, err = filepath.EvalSymlinks(folder)
	removeMust(t, err)
	return folder
}

// proofGroup makes a group of its own: a leader started here, the bootstrap
// that this leader starts and, if asked for, one member nobody else knows.
func proofGroup(p *proofCase, member bool) {
	t := p.t
	t.Helper()
	root := filepath.Join(p.dir, "cell")
	removeMust(t, os.Mkdir(root, 0700))
	removeMust(t, os.Mkdir(filepath.Join(root, "pg"), 0700))
	cmd := exec.Command(p.binary, proofHelperMode, "leader", filepath.Join(root, "pg", "postmaster.pid"))
	cmd.Env = []string{}
	cmd.ExtraFiles = []*os.File{p.pairs[0].childLife, p.pairs[0].childExit, p.pairs[1].childLife, p.pairs[1].childExit}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p.children = append(p.children, p.spawn("leader", cmd))
	p.ready(0)
	p.ready(1)
	leader := p.pairs[0].birth.PID
	if member {
		extra := exec.Command(p.binary, proofHelperMode, "hold")
		extra.Env = []string{}
		extra.ExtraFiles = []*os.File{p.pairs[2].childLife, p.pairs[2].childExit}
		extra.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: leader}
		p.children = append(p.children, p.spawn("unrecorded member", extra))
		p.ready(2)
	}
	// The group holds these helpers and nothing else, least of all this test.
	if own, err := syscall.Getpgid(0); err != nil || own == leader {
		t.Fatalf("%s: helper group is not isolated", p.name)
	}
	for i, pair := range p.pairs {
		if group, err := syscall.Getpgid(pair.birth.PID); err != nil || group != leader {
			t.Fatalf("%s: helper %d is outside the isolated group", p.name, i)
		}
	}
}

// suspendedCheckpoint compares the durable record with the live helper.
func (p *proofCase) suspendedCheckpoint() {
	t := p.t
	t.Helper()
	detail := p.expect("suspended")
	if len(p.pairs) > 2 && !p.open(2) {
		t.Fatalf("%s: unrecorded member pipe closed before its lifeline was released", p.name)
	}
	var record proofRecord
	removeMust(t, json.Unmarshal([]byte(detail), &record))
	bootstrap := p.pairs[1].birth
	if record.Birth != bootstrap || record.Group != p.pairs[0].birth.PID || record.Root != filepath.Join(p.dir, "cell") {
		t.Fatalf("%s: recorded bootstrap is not the suspended helper", p.name)
	}
	if group, err := syscall.Getpgid(bootstrap.PID); err != nil || group != record.Group || proofState(bootstrap.PID) != "T" || !p.open(0) || !p.open(1) {
		t.Fatalf("%s: helper is not stopped in the recorded group", p.name)
	}
	p.resume()
}

func TestProofOwnerSuspended(t *testing.T) {
	p := newProofCase(t, "Suspended", 2)
	proofGroup(p, false)
	leader := p.pairs[0].birth.PID
	p.start(strconv.Itoa(leader))
	p.suspendedCheckpoint()
	p.expect("cleanup")
	p.proofEnded()
	if p.open(0) || !proofGroupEmpty(leader, time.Now()) {
		t.Error("Suspended: the group still has a member after cleanup")
	}
	p.failed("inner: suspended bootstrap abandoned")
}

func TestProofOwnerUnknownMember(t *testing.T) {
	p := newProofCase(t, "UnknownMember", 3)
	proofGroup(p, true)
	leader := p.pairs[0].birth.PID
	p.start(strconv.Itoa(leader))
	p.suspendedCheckpoint()
	p.expect("cleanup")
	if p.open(1) {
		t.Fatal("UnknownMember: the recorded bootstrap still holds its pipe")
	}
	if !p.open(2) {
		t.Fatal("UnknownMember: unrecorded member pipe closed before its lifeline was released")
	}
	if proofGroupEmpty(leader, time.Now()) {
		t.Fatal("UnknownMember: the group is empty beside a live member")
	}
	p.retained("bootstrap", filepath.Join(p.dir, "cell"))
	p.resume()
	p.failed("inner: suspended bootstrap abandoned",
		`proof owner retained mode "suspend" root 1 role bootstrap: process group still has a member`,
		`proof owner retained mode "suspend" root 1 role initdb: process group still has a member`)
	if !p.open(2) {
		t.Fatal("UnknownMember: unrecorded member did not outlive the inner test")
	}
	removeMust(t, p.pairs[2].life.Close())
	if !p.ends(p.pairs[2], proofPipeWait) {
		t.Fatal("UnknownMember: unrecorded member did not end with its lifeline")
	}
}

// TestProofOwnerParentLoss shows a limit, not a recovery: cleanup dies with its
// process. The helpers stay until this test closes their lifelines.
func TestProofOwnerParentLoss(t *testing.T) {
	p := newProofCase(t, "ParentLoss", 2)
	p.start()
	p.expect("ready")
	p.ready(0)
	p.ready(1)
	p.resume()
	if event, _ := p.receipt(); event != "" {
		t.Fatalf("ParentLoss: lost parent still reported %q", event)
	}
	if !p.joins(p.inner) {
		t.Fatal("ParentLoss: lost parent was not joined")
	}
	if status := p.inner.cmd.ProcessState.Sys().(syscall.WaitStatus); !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatal("ParentLoss: parent did not end by the expected signal")
	}
	p.folder(true)
	for i, pair := range p.pairs {
		if !p.open(i) {
			t.Fatalf("ParentLoss: helper %d ended without its lifeline", i)
		}
		removeMust(t, pair.life.Close())
		if !p.ends(pair, proofPipeWait) {
			t.Fatalf("ParentLoss: helper %d did not end with its lifeline", i)
		}
	}
	p.folder(true)
}

func TestProofOwnerDeadline(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name    string
		left    time.Duration
		bounded bool
		want    time.Duration
	}{
		{"unbounded", 0, false, proofChildTimeout},
		{"ample", time.Hour, true, proofChildTimeout},
		{"maximum", proofChildTimeout + proofMarkerWait, true, proofChildTimeout},
		{"below_maximum", proofChildTimeout + proofMarkerWait - time.Millisecond, true, proofChildTimeout - time.Millisecond},
		{"last_unit", proofMarkerWait + time.Millisecond, true, time.Millisecond},
		{"below_unit", proofMarkerWait + time.Millisecond - 1, true, 0},
		{"reserve_only", proofMarkerWait, true, 0},
		{"expired", -time.Second, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := proofBudget(now, now.Add(tc.left), tc.bounded)
			if got != tc.want || (err != nil) != (tc.want == 0) || err != nil && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("budget %v (%v), want %v", got, err, tc.want)
			}
			folder := proofTestFolder(t)
			o := newProofOwner(t, folder)
			o.outer = func(*testing.T) (time.Time, bool) { return time.Now().Add(tc.left), tc.bounded }
			// Only the absent program could run, and its arguments carry the cap.
			cmd := exec.Command(filepath.Join(folder, "absent-executable"), "-test.timeout=15m")
			c, err := o.start(t, "deadline", cmd, func(t *testing.T) time.Time { return proofLimit(t, time.Second) })
			records, readErr := os.ReadDir(o.recorder.dir)
			removeMust(t, readErr)
			if c != nil || cmd.Process != nil {
				t.Fatal("the absent program started")
			}
			if tc.want == 0 {
				if !errors.Is(err, context.DeadlineExceeded) || len(records) != 0 || cmd.Args[1] != "-test.timeout=15m" {
					t.Fatal("an exhausted budget did not refuse before the launch")
				}
				return
			}
			if tc.name == "last_unit" && errors.Is(err, context.DeadlineExceeded) {
				return // The unit can pass before the owner looks again.
			}
			value, ok := strings.CutPrefix(cmd.Args[1], "-test.timeout=")
			child, parseErr := time.ParseDuration(value)
			if !errors.Is(err, syscall.ENOENT) || len(records) != 2 || !ok || parseErr != nil || child <= 0 || child > tc.want {
				t.Fatal("the launch was not attempted once within its budget")
			}
		})
	}
	t.Run("cleanup", func(t *testing.T) {
		limit := now.Add(proofMarkerWait)
		for _, tc := range []struct {
			left    time.Duration
			bounded bool
			want    time.Time
		}{
			{0, false, limit},
			{time.Hour, true, limit},
			{proofMarkerWait + proofCleanupMargin, true, limit},
			{proofMarkerWait, true, limit.Add(-proofCleanupMargin)},
			{proofCleanupMargin, true, now},
		} {
			if got := proofBefore(limit, now.Add(tc.left), tc.bounded); !got.Equal(tc.want) {
				t.Errorf("cleanup ends %v after now with %v left, want %v", got.Sub(now), tc.left, tc.want.Sub(now))
			}
		}
	})
	t.Run("arguments", func(t *testing.T) {
		// HALFMADE owns these children and depends on the literal flag.
		cmd := proofProcess(t, "binary", "input", "mode")
		if !slices.Equal(cmd.Args, []string{"binary", "-test.run=^TestManagedInstall$", "-test.timeout=15m", "input", "mode"}) || len(cmd.Env) != 2 {
			t.Fatal("the default proof child changed")
		}
		if err := capProofChild(cmd, 90*time.Second); err != nil || cmd.Args[2] != "-test.timeout=1m30s" {
			t.Fatal("the one timeout was not replaced")
		}
		cmd.Args = append(cmd.Args, "--test.timeout=1h")
		if err := capProofChild(cmd, time.Minute); !errors.Is(err, errProofTimeouts) {
			t.Fatal("a second timeout was accepted")
		}
		if err := capProofChild(exec.Command("other"), 0); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("an exhausted cap was accepted")
		}
	})
	t.Run("held", func(t *testing.T) {
		o := &proofOwner{unresolved: []proofUnresolved{{}}}
		cmd := exec.Command("other")
		if _, err := o.start(t, "held", cmd, nil); !errors.Is(err, errProofHeld) || cmd.Process != nil {
			t.Fatal("an owner with an unresolved outcome launched again")
		}
	})
}
