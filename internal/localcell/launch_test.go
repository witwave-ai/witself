//go:build darwin || linux

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A row holds a launch helper at a gate below its cell, before the helper does
// anything: this file's initializer runs before the one of process_test.go,
// which dispatches the helper. The product knows no gate.
func init() {
	if len(os.Args) != 5 || os.Args[1] != childLaunchArgument {
		return
	}
	gate := launchGatePath(os.Args[2], os.Args[3])
	if os.Rename(gate, gate+".taken") != nil {
		return // Not armed, or taken by an earlier helper.
	}
	identity, alive, err := processIdentity(os.Getpid())
	if err != nil || !alive || writeLaunchMark(gate+".held", ProcessRecord{PID: os.Getpid(), StartTime: identity}) != nil {
		os.Exit(124)
	}
	for range 24000 { // Two minutes: no row leaves a held helper behind for good.
		if _, err := os.Lstat(gate + ".open"); err == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	os.Exit(124)
}

func launchGatePath(root, component string) string {
	return filepath.Join(root, "tmp", "launch-gate-"+component)
}

func writeLaunchMark(path string, record ProcessRecord) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".new", data, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

func readLaunchMark(path string) (record ProcessRecord, found bool) {
	data, err := os.ReadFile(path)
	return record, err == nil && json.Unmarshal(data, &record) == nil && record.PID > 1 && record.StartTime != ""
}

// ArmLaunchGateForTest holds the next helper that a launch of component starts.
func ArmLaunchGateForTest(root, component string) error {
	return os.WriteFile(launchGatePath(root, component), nil, 0o600)
}

// HeldLaunchHelperForTest is the helper that waits at the armed gate.
func HeldLaunchHelperForTest(root, component string) (ProcessRecord, bool) {
	return readLaunchMark(launchGatePath(root, component) + ".held")
}

// OpenLaunchGateForTest lets the held helper go.
func OpenLaunchGateForTest(root, component string) error {
	return os.WriteFile(launchGatePath(root, component)+".open", nil, 0o600)
}

// HoldLaunchRecordForTest stops the start of this process, for its caller to
// kill, where the record of component is about to get its name, or with named
// set where it just got it and the helper has no byte yet.
func HoldLaunchRecordForTest(root, component string, named bool) {
	flush := syncFile
	syncFile = func(f *os.File) error {
		if err := flush(f); err != nil {
			return err
		}
		record, found := readLaunchMark(f.Name())
		if !found || record.Component != component {
			return nil
		}
		run := filepath.Join(root, "run")
		if named && (os.Rename(f.Name(), filepath.Join(run, component+".json")) != nil || syncDirectory(run) != nil) {
			os.Exit(124)
		}
		if writeLaunchMark(filepath.Join(root, "tmp", "launch-record-held"), record) != nil {
			os.Exit(124)
		}
		time.Sleep(2 * time.Minute)
		os.Exit(124)
		return nil
	}
}

// HeldLaunchRecordForTest is the record at which the other process stopped.
func HeldLaunchRecordForTest(root string) (ProcessRecord, bool) {
	return readLaunchMark(filepath.Join(root, "tmp", "launch-record-held"))
}

// LaunchEventuallyForTest waits for a state that another process brings about.
func LaunchEventuallyForTest(reached func() bool) bool {
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if reached() {
			return true
		}
	}
	return reached()
}

// EndLaunchForTest leaves nothing of a row behind, however the row ended.
func EndLaunchForTest(record ProcessRecord) {
	if alive, err := RecordAliveForTest(record); err == nil && alive {
		_ = syscall.Kill(record.PID, syscall.SIGKILL)
	}
}

// launchCell is a cell whose component is a script that leaves a mark.
func launchCell(t *testing.T, script string) (*Cell, string) {
	t.Helper()
	c, _ := unitCell(t)
	c.cfg.Timeout = time.Minute
	binary := c.path("tmp", "launch-program")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nprintf ran > tmp/ran\n"+script), 0o700); err != nil {
		t.Fatal("cannot create the launched program")
	}
	return c, binary
}

func launchProgramRan(c *Cell) bool {
	_, err := os.Lstat(c.path("tmp", "ran"))
	return !errors.Is(err, os.ErrNotExist)
}

// launchServer runs the real launch and returns its answer and its observer.
func launchServer(ctx context.Context, t *testing.T, c *Cell, binary string) (*childObservation, error) {
	t.Helper()
	environment, err := c.baseEnvironment()
	if err != nil {
		t.Fatal("cannot prepare the launch environment")
	}
	log, err := c.logFile(t.Context(), "server")
	if err != nil {
		t.Fatal("cannot open the launch log")
	}
	defer func() { _ = log.Close() }()
	c.beginChildObservation("server", 0)
	observation := c.children["server"]
	err = c.launchChild(ctx, binary, "server", appendEnvironment(environment, "LAUNCH_VALUE=given"), log)
	return observation, err
}

func launchEnded(observation *childObservation) bool {
	select {
	case <-observation.done:
		return true
	case <-time.After(30 * time.Second):
		return false
	}
}

// atLaunchRecord runs do when the launch is about to name its record, after the
// record's bytes were written. An error of do is the failure of that write.
func atLaunchRecord(t *testing.T, do func(ProcessRecord) error) {
	t.Helper()
	flush := syncFile
	t.Cleanup(func() { syncFile = flush })
	syncFile = func(f *os.File) error {
		if record, found := readLaunchMark(f.Name()); found && record.Component == "server" {
			if err := do(record); err != nil {
				return err
			}
		}
		return flush(f)
	}
}

func TestChildLaunchPublishesIdentityBeforeExec(t *testing.T) {
	c, binary := launchCell(t, `
[ -f manifest.json ] || exit 22
[ "$#" -eq 1 ] && [ "$1" = serve ] && [ "$0" = "$PWD/tmp/launch-program" ] || exit 20
[ "$LAUNCH_VALUE" = given ] && [ "$HOME" = "$PWD/home" ] || exit 21
recorded=no
while IFS= read -r line; do
  [ "$line" = "  \"pid\": $$," ] && recorded=yes
done < run/server.json
[ "$recorded" = yes ] || exit 23
printf 'to stdout\n'
printf 'to stderr\n' >&2
`)
	observation, err := launchServer(t.Context(), t, c, binary)
	if err != nil {
		t.Fatal("launch refused a sound program")
	}
	if !launchEnded(observation) {
		t.Fatal("launched program did not end")
	}
	switch observation.status.ExitCode() {
	case 0:
	case 20:
		t.Fatal("launched program has another argument list")
	case 21:
		t.Fatal("launched program has another environment")
	case 22:
		t.Fatal("launched program has another folder")
	case 23:
		t.Fatal("launched program runs without its record")
	default:
		t.Fatal("launched program ended for another reason")
	}
	output, err := os.ReadFile(c.path("logs", "server.log"))
	if err != nil || string(output) != "to stdout\nto stderr\n" {
		t.Fatal("launched program has another log")
	}
	state, record, err := c.processStateWithRecord(t.Context(), "server")
	if err != nil || state.PID != observation.pid || state.Alive || record.Root != c.cfg.Root || record.Component != "server" {
		t.Fatal("launch published another record than its child's")
	}
}

func TestChildLaunchRecordFailurePreventsExec(t *testing.T) {
	c, binary := launchCell(t, "")
	atLaunchRecord(t, func(ProcessRecord) error { return errors.New("no space") })
	observation, err := launchServer(t.Context(), t, c, binary)
	if !launchEnded(observation) {
		t.Fatal("helper survived a launch without a record")
	}
	if launchProgramRan(c) {
		t.Fatal("program ran without a durable record")
	}
	if err == nil {
		t.Fatal("launch hid the failure of its record")
	}
	if observation.status.ExitCode() != 125 {
		t.Fatal("helper did not end at the end of its pipe")
	}
	if _, err := os.Lstat(c.path("run", "server.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed launch left a record")
	}
}

// The helper ends after its identity was read and before it gets its byte.
func TestChildLaunchEarlyEndKeepsItsText(t *testing.T) {
	c, binary := launchCell(t, "")
	if ArmLaunchGateForTest(c.cfg.Root, "server") != nil {
		t.Fatal("cannot arm the launch gate")
	}
	atLaunchRecord(t, func(record ProcessRecord) error {
		EndLaunchForTest(record)
		if !launchEnded(c.children["server"]) {
			t.Error("early helper did not end")
		}
		return nil
	})
	_, err := launchServer(t.Context(), t, c, binary)
	if err == nil || err.Error() != "local cell launch helper exited before publishing ownership" {
		t.Fatal("early end of the helper lost its fixed text")
	}
	if state, err := c.processState(t.Context(), "server"); err != nil || state.PID <= 1 || state.Alive {
		t.Fatal("early end of the helper is not the record of an ended process")
	}
}

// The helper refuses after its byte was written: the readiness wait says so,
// with the status that the one observer of the child has read.
func TestChildLaunchLateRefusalIsReportedByReadiness(t *testing.T) {
	c, binary := launchCell(t, "")
	if ArmLaunchGateForTest(c.cfg.Root, "server") != nil {
		t.Fatal("cannot arm the launch gate")
	}
	observation, err := launchServer(t.Context(), t, c, binary)
	if err != nil {
		t.Fatal("launch waited for more than its own record")
	}
	t.Cleanup(func() { _ = os.Chmod(c.cfg.Root, 0o700) })
	if os.Chmod(c.cfg.Root, 0o750) != nil || OpenLaunchGateForTest(c.cfg.Root, "server") != nil {
		t.Fatal("cannot let the helper go below a foreign folder")
	}
	if !launchEnded(observation) {
		t.Fatal("helper neither refused nor ended")
	}
	if launchProgramRan(c) {
		t.Fatal("helper became the program below a refused folder")
	}
	if os.Chmod(c.cfg.Root, 0o700) != nil {
		t.Fatal("cannot restore the cell folder")
	}
	err = c.waitReady(t.Context(), "server", 1)
	if err == nil || err.Error() != "local cell server exited before readiness (exit status 125): value-free diagnostic unavailable; wait_observation=wait_completed recovered_alive=false" {
		t.Fatal("readiness lost the end of a helper that refused")
	}
}

// The row is the parent: it dies before the byte while the record already names
// the program of a later start.
func TestChildLaunchParentEOFPreventsExec(t *testing.T) {
	c, binary := launchCell(t, "")
	identity, _, err := processIdentity(os.Getpid())
	if err != nil || writeAtomic(c.path("run", "server.json"), ProcessRecord{PID: os.Getpid(), StartTime: identity, Root: c.cfg.Root, Component: "server"}, nil) != nil {
		t.Fatal("cannot record the program of a later start")
	}
	before, err := os.ReadFile(c.path("run", "server.json"))
	if err != nil {
		t.Fatal("cannot read the record of a later start")
	}
	cmd, err := childCommand(binary, c.cfg.Root, "server")
	if err != nil {
		t.Fatal(err)
	}
	cmd.Env, err = c.baseEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Dir, cmd.Stdout, cmd.Stderr = c.cfg.Root, io.Discard, io.Discard
	permit, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	limit := time.AfterFunc(30*time.Second, func() { _ = cmd.Process.Kill() })
	defer limit.Stop()
	if err := permit.Close(); err != nil {
		t.Fatal(err)
	}
	err = cmd.Wait()
	if launchProgramRan(c) {
		t.Fatal("program ran after its parent disappeared")
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 125 {
		t.Fatal("helper did not refuse after its parent disappeared")
	}
	after, err := os.ReadFile(c.path("run", "server.json"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("late helper changed the record of a later start")
	}
}

func TestChildLaunchDeadlineEndsHelper(t *testing.T) {
	c, binary := launchCell(t, "")
	if ArmLaunchGateForTest(c.cfg.Root, "server") != nil {
		t.Fatal("cannot arm the launch gate")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var helper ProcessRecord
	t.Cleanup(func() { EndLaunchForTest(helper) })
	atLaunchRecord(t, func(record ProcessRecord) error {
		helper = record
		if !LaunchEventuallyForTest(func() bool { _, held := HeldLaunchHelperForTest(c.cfg.Root, "server"); return held }) {
			t.Error("helper did not reach its gate")
		}
		cancel()
		return nil
	})
	observation, err := launchServer(ctx, t, c, binary)
	if err == nil || err.Error() != "local cell launch ownership deadline exceeded" {
		t.Fatal("launch passed its deadline")
	}
	if !launchEnded(observation) {
		t.Fatal("deadline left its helper")
	}
	if status, ok := observation.status.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
		t.Fatal("deadline did not end its helper")
	}
	if launchProgramRan(c) {
		t.Fatal("program ran after its deadline")
	}
}

// No row can give the number of an ended child to another process, so what rules
// it out is read in the source: the identity is read before anyone can reap the
// child, the child is observed whatever was read, and the only signal is bound
// to that identity.
func TestChildLaunchSignalsOnlyItsChild(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "launch_unix.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal("cannot parse the launch source")
	}
	called := func(statement ast.Stmt) string {
		if assign, ok := statement.(*ast.AssignStmt); ok && len(assign.Rhs) == 1 {
			if call, ok := assign.Rhs[0].(*ast.CallExpr); ok {
				return types.ExprString(call.Fun)
			}
		}
		return ""
	}
	observed, signals, bound := false, 0, 0
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.BlockStmt:
			for i := 1; i+1 < len(node.List); i++ {
				start, ok := node.List[i-1].(*ast.IfStmt)
				observed = observed || ok && start.Init != nil && called(start.Init) == "cmd.Start" &&
					called(node.List[i]) == "processIdentity" && called(node.List[i+1]) == "c.observeChildExit"
			}
		case *ast.CallExpr:
			switch types.ExprString(node.Fun) {
			case "signalTerminate", "syscall.Kill", "cmd.Process.Kill", "cmd.Process.Signal":
				signals++
			}
		case *ast.IfStmt:
			if types.ExprString(node.Cond) == "identityErr == nil && alive && current == identity" && len(node.Body.List) == 1 && called(node.Body.List[0]) == "signalTerminate" {
				bound++
			}
		}
		return true
	})
	if !observed {
		t.Fatal("launch does not read its child's identity right before it observes the child")
	}
	if signals != 1 || bound != 1 {
		t.Fatal("launch signals a process other than by its creation identity")
	}
}
