//go:build darwin || linux

package localcell_test

import (
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
)

const launchOwnerVariable = "LOCALCELL_TEST_LAUNCH_OWNER"

// launchOwner is a start in a process of its own, which its row kills.
type launchOwner struct {
	Root, Component string
	Binaries        localcell.Binaries
	Named           bool
}

// TestLaunchOwnerProcess is that process. It never gets past the record of its
// component; without an order from a row it has nothing to do.
func TestLaunchOwnerProcess(t *testing.T) {
	order, ordered := os.LookupEnv(launchOwnerVariable)
	if !ordered {
		return
	}
	var owner launchOwner
	if json.Unmarshal([]byte(order), &owner) != nil {
		t.Fatal("cannot read the launch owner's order")
	}
	cell, err := localcell.New(localcell.Config{Root: owner.Root, Binaries: owner.Binaries, Timeout: time.Minute})
	if err != nil {
		t.Fatal("cannot open the launch owner's cell")
	}
	localcell.HoldLaunchRecordForTest(owner.Root, owner.Component, owner.Named)
	_ = cell.Start(t.Context())
	t.Fatal("launch owner passed its record")
}

func startLaunchOwner(t *testing.T, owner launchOwner) *exec.Cmd {
	t.Helper()
	order, err := json.Marshal(owner)
	if err != nil {
		t.Fatal("cannot write the launch owner's order")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal("cannot find the launch owner")
	}
	cmd := exec.CommandContext(t.Context(), self, "-test.run=^TestLaunchOwnerProcess$")
	cmd.Env = append(os.Environ(), launchOwnerVariable+"="+string(order))
	if cmd.Start() != nil {
		t.Fatal("cannot start the launch owner")
	}
	t.Cleanup(func() { killLaunchOwner(cmd) })
	return cmd
}

func killLaunchOwner(cmd *exec.Cmd) {
	if cmd.ProcessState == nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
}

func launchOwnerCell(t *testing.T) (*localcell.Cell, string, localcell.Binaries) {
	t.Helper()
	binaries := buildLifecycleFixture(t)
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	cell, root := disposableCell(t, binaries, nil)
	if err := cell.Install(t.Context(), localcell.InstallOptions{}); err != nil {
		t.Fatal("cannot install the launch cell")
	}
	return cell, root, binaries
}

func readLaunchRecord(path string) (record localcell.ProcessRecord, data []byte, err error) {
	if data, err = os.ReadFile(path); err == nil {
		err = json.Unmarshal(data, &record)
	}
	return record, data, err
}

func launchRecordEnded(record localcell.ProcessRecord) func() bool {
	return func() bool {
		alive, err := localcell.RecordAliveForTest(record)
		return err == nil && !alive
	}
}

// The helper of a start that died before its record is let go only after a
// second start has completed (M619 A).
func TestLaunchOwnerLateHelperKeepsTheRecord(t *testing.T) {
	for _, component := range []string{"server", "worker"} {
		t.Run(component, func(t *testing.T) {
			cell, root, binaries := launchOwnerCell(t)
			path := filepath.Join(root, "run", component+".json")
			if localcell.ArmLaunchGateForTest(root, component) != nil {
				t.Fatal("cannot arm the launch gate")
			}
			first := startLaunchOwner(t, launchOwner{Root: root, Component: component, Binaries: binaries})
			var late localcell.ProcessRecord
			t.Cleanup(func() { localcell.EndLaunchForTest(late) })
			if !localcell.LaunchEventuallyForTest(func() (held bool) {
				late, held = localcell.HeldLaunchHelperForTest(root, component)
				return held
			}) {
				t.Fatal("helper of the first start did not reach its gate")
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("first start has a record before its helper did anything")
			}
			killLaunchOwner(first)
			if err := cell.Repair(t.Context()); err != nil {
				t.Fatal("cannot settle the dead first start")
			}
			if err := startLifecycle(t, cell, root); err != nil {
				t.Fatal("second start did not complete")
			}
			manifest := assertReady(t, cell)
			program, data, err := readLaunchRecord(path)
			if err != nil || program.PID == late.PID {
				t.Fatal("second start has no record of its own program")
			}
			if alive, err := localcell.RecordAliveForTest(late); err != nil || !alive {
				t.Fatal("helper of the first start did not outlive the second start")
			}
			if localcell.OpenLaunchGateForTest(root, component) != nil {
				t.Fatal("cannot open the launch gate")
			}
			if !localcell.LaunchEventuallyForTest(launchRecordEnded(late)) {
				t.Fatal("helper of the first start did not end")
			}
			if after, _, err := readLaunchRecord(path); err != nil || after != program {
				_ = os.WriteFile(path, data, 0o600) // The cell's cleanup ends the program by it.
				t.Fatal("late helper replaced the record of the running program")
			}
			inspection, err := cell.Inspect(t.Context())
			if state := inspection.Processes[component]; err != nil || inspection.Interrupted != nil || state.PID != program.PID || !state.Alive || !state.Matches {
				t.Fatal("inspection does not find the running program healthy")
			}
			assertReady(t, cell)
			if err := cell.Stop(t.Context()); err != nil {
				t.Fatal("stop failed after the late helper")
			}
			if alive, err := localcell.RecordAliveForTest(program); err != nil || alive {
				t.Fatal("stop left the running program")
			}
			port := manifest.Ports.ServerHealth
			if component == "worker" {
				port = manifest.Ports.WorkerHealth
			}
			listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
			if err != nil {
				t.Fatal("stop left the program's port taken")
			}
			_ = listener.Close()
		})
	}
}

// A start dies right before its record gets its name, or right after it and
// before the helper has its byte.
func TestLaunchOwnerDeathLeavesNoProgram(t *testing.T) {
	for _, stage := range []struct {
		name  string
		named bool
	}{{"before_record", false}, {"after_record", true}} {
		t.Run(stage.name, func(t *testing.T) {
			cell, root, binaries := launchOwnerCell(t)
			path := filepath.Join(root, "run", "server.json")
			first := startLaunchOwner(t, launchOwner{Root: root, Component: "server", Binaries: binaries, Named: stage.named})
			var helper localcell.ProcessRecord
			t.Cleanup(func() { localcell.EndLaunchForTest(helper) })
			if !localcell.LaunchEventuallyForTest(func() (held bool) {
				helper, held = localcell.HeldLaunchRecordForTest(root)
				return held
			}) {
				t.Fatal("start did not reach its record")
			}
			if alive, err := localcell.RecordAliveForTest(helper); err != nil || !alive || helper.PID == first.Process.Pid {
				t.Fatal("start does not record the child it created")
			}
			killLaunchOwner(first)
			if !localcell.LaunchEventuallyForTest(launchRecordEnded(helper)) {
				t.Fatal("helper did not end with its start")
			}
			if _, err := os.Lstat(filepath.Join(root, "run", "fixture-launches-server")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("program ran for a dead start")
			}
			record, _, err := readLaunchRecord(path)
			if !stage.named && !errors.Is(err, os.ErrNotExist) {
				t.Fatal("start that died before its record left one")
			}
			if stage.named && (err != nil || record != helper) {
				t.Fatal("start that died after its record left another one")
			}
			if err := cell.Repair(t.Context()); err != nil {
				t.Fatal("cannot settle the dead start")
			}
			if err := cell.Stop(t.Context()); err != nil {
				t.Fatal("stop does not take the helper for an ended process")
			}
			assertStopped(t, cell)
			if err := startLifecycle(t, cell, root); err != nil {
				t.Fatal("next start does not take the helper for an ended process")
			}
			assertReady(t, cell)
			if after, _, err := readLaunchRecord(path); err != nil || after.PID == helper.PID {
				t.Fatal("next start kept the record of the ended helper")
			}
		})
	}
}
