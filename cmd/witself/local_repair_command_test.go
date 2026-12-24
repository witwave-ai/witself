package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/install"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const localRepairUsage = "usage: witself local repair --root PATH\n  -root value\n    \tabsolute installation path\n"

func TestLocalRepairAdapter(t *testing.T) {
	if reflect.ValueOf(localCellAdapter().repair).Pointer() != reflect.ValueOf(install.Repair).Pointer() {
		t.Fatal("the repair command is not bound to Repair")
	}
	// The verb runs its own command, and an unknown verb never removes.
	f := liSetup(t)
	before := lcaTree(t, f.parent)
	reason := `"unsupported"}`
	if install.RepairSupported {
		reason = `"state_unreadable","record":"installation","message":"Nothing was changed. The record named here is missing, cannot be read, does not match this installation, or cannot be advanced. This command does not replace it."}`
	}
	stdout, stderr, code := capturePlanCLI(t, func() int { return run([]string{"local", "repair", "--root", f.root}) })
	if code != 1 || stderr != "" || stdout != `{"operation":"repair","outcome":"refused","reason":`+reason+"\n" {
		t.Fatal("the released repair verb differs for a path without an installation")
	}
	for _, verb := range []string{"repairs", "Repair", "reset", "repair-journal"} {
		stdout, stderr, code := capturePlanCLI(t, func() int { return run([]string{"local", verb, "--root", f.root}) })
		if code != 2 || stdout != "" || !strings.HasPrefix(stderr, "usage: witself local install|status|remove|start|register|repair --root=ABSOLUTE_PATH") {
			t.Fatalf("%s is not a usage error", verb)
		}
	}
	for args, want := range map[string]bool{
		"local repair": true, "local repair --bad": true, "local repair --help": true, "local repair --root x": true,
		"local repairs": false, "other repair": false, "repair": false,
	} {
		if localCellInvocation(strings.Fields(args)) != want {
			t.Errorf("wrong startup decision for %q", args)
		}
	}
	if after := lcaTree(t, f.parent); !reflect.DeepEqual(before, after) {
		t.Fatal("a refused repair changed the home or the root's parent")
	}
}

func TestLocalRepairUsage(t *testing.T) {
	f := liSetup(t)
	unused := localCellActions{repair: func(context.Context, string) install.RepairResult {
		t.Error("invalid usage reached the repair")
		return install.RepairResult{}
	}}
	for _, tc := range []struct {
		args   []string
		code   int
		prefix string
	}{
		{nil, 2, ""}, {[]string{"--root"}, 2, "flag needs an argument: -root\n"},
		{[]string{"--root="}, 2, ""}, {[]string{"--root", "relative"}, 2, ""},
		{[]string{"--root", f.root, "extra"}, 2, ""}, {[]string{"extra", "--root", f.root}, 2, ""},
		{[]string{"--root", f.root, "--root=" + f.root}, 2, fmt.Sprintf("invalid value %q for flag -root: supply --root only once\n", f.root)},
		{[]string{"--force"}, 2, "flag provided but not defined: -force\n"},
		{[]string{"--root", f.root, "--installation-id", liID}, 2, "flag provided but not defined: -installation-id\n"},
		{[]string{"-h"}, 0, ""}, {[]string{"--help"}, 0, ""},
	} {
		for _, call := range []func() int{
			func() int { return run(append([]string{"local", "repair"}, tc.args...)) },
			func() int {
				return localRepairCommand(t.Context(), tc.args, unused, []trust.PublicKey{{}}, os.Stdout)
			},
		} {
			stdout, stderr, code := capturePlanCLI(t, call)
			if stdout != "" || stderr != tc.prefix+localRepairUsage || code != tc.code || os.Getenv("WITSELF_RUNTIME") != "initial" {
				t.Fatalf("usage or help differs for %d arguments: exit %d, want %d", len(tc.args), code, tc.code)
			}
		}
	}

	// The built command leaves the startup's cleanup of old services alone,
	// for a usage error as for a refusal.
	binary := filepath.Join(t.TempDir(), "witself.exe")
	liMust(t, exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".").Run())
	state := filepath.Join(f.home, "message-runners", "codex", "state.json")
	liMust(t, os.MkdirAll(filepath.Dir(state), 0o700))
	liMust(t, os.WriteFile(state, []byte(`{"schema":"witself.message-runner-state.v1","notifications":[]}`), 0o600))
	before := lcaTree(t, f.home)
	for _, tc := range []struct {
		arg  string
		code int
	}{{"--help", 0}, {"--bad", 2}, {"--root=" + f.root, 1}} {
		cmd := exec.CommandContext(t.Context(), binary, "local", "repair", tc.arg)
		cmd.Env = append(os.Environ(), "HOME="+f.parent, "XDG_CONFIG_HOME="+f.dir)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		_ = cmd.Run()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.code || (stdout.Len() != 0) != (tc.code == 1) || (stderr.Len() != 0) != (tc.code != 1) {
			t.Fatal("the built command's streams or exit differ")
		}
		if !reflect.DeepEqual(before, lcaTree(t, f.home)) {
			t.Fatal("the startup touched the home of a repair")
		}
	}
}

// localRepairReasons is the closed set. The guide has a row for each.
func localRepairReasons() []install.RepairReason {
	return []install.RepairReason{
		install.RepairRepaired, install.RepairNone, install.RepairRecordWritePending, install.RepairBusy,
		install.RepairHostRunning, install.RepairUnsupported, install.RepairMaintenance, install.RepairOperationOpen,
		install.RepairStateUnreadable, install.RepairBinariesUnavailable, install.RepairNotStopped, install.RepairWriteFailed,
	}
}

// localRepairUnproven is what no receipt can prove, in the message or the guide.
var localRepairUnproven = []string{"another repair", "another command changed", "began during", "operation began"}

// localRepairRemains is in no message or row for none and operation_open.
var localRepairRemains = []string{"still recorded", "still be recorded", "fault remains"}

func TestLocalRepairReceipts(t *testing.T) {
	f := liSetup(t)
	const (
		nothing = "Nothing was changed. "
		drops   = nothing + "A write of the service record was interrupted, and it is not this command's own. witself local start drops that write and sets the requested state to stopped, whatever the write asked for; it refuses if the service record says maintenance. "
		unit    = "witself-cell-" + liID + ".service"
		check   = "Check witself local status before running this command again."
		steps   = "This command may have stopped programs of this cell and updated its journal and process records. "
		held    = "This command did not clear a fault. While it ran, a lock of this cell was held or no longer valid, or the records of this cell changed. "
		absent  = "No fault was recorded when this command read the records last, and it did not clear one. "
		write   = "An interrupted write of the service record was finished. "
		failed  = "A record of this cell could not be written, and the fault may still be recorded. Run witself local status. If the disk is full, free some space. Then run this command again."
		still   = "The fault is still recorded. "
		stop    = "The command was cancelled, or a process that a record of this cell names could not be proven stopped. A process that does not match its record is never signalled. Run witself local status, and then this command again."
		cancel  = "The command was cancelled before it stopped anything. Run it again."
	)
	found := func(reason install.RepairReason, change func(*install.RepairResult)) install.RepairResult {
		r := install.RepairResult{Reason: reason, InstallationID: liID, DesiredState: "running", Marked: true, Registration: install.RepairUnregistered}
		if change != nil {
			change(&r)
		}
		return r
	}
	registered := func(r *install.RepairResult) { r.Registration, r.Unit = install.RepairRegistered, unit }
	unreadable := func(r *install.RepairResult) { r.Registration = install.RepairRegistrationUnreadable }
	taken := func(r *install.RepairResult) { r.StepsTaken, r.MayHaveChanged = true, true }
	seen := map[install.RepairReason]bool{}
	for _, tc := range []struct {
		name          string
		result        install.RepairResult
		outcome, keys string
		message       string
	}{
		{"repaired registered running", found(install.RepairRepaired, registered), "succeeded", "",
			"The fault is cleared. Nothing was started. If the recorded unit is enabled, the cell starts at the next login. To start it now, run witself local register."},
		{"repaired registered stopped", found(install.RepairRepaired, func(r *install.RepairResult) { registered(r); r.DesiredState = "stopped" }), "succeeded", "",
			"The fault is cleared. Nothing was started. The cell stays stopped: at the next login an enabled unit starts only the service host. To start the cell now, run witself local register."},
		{"repaired foreground running", found(install.RepairRepaired, nil), "succeeded", "",
			"The fault is cleared. Nothing was started. No unit is recorded, so the next login starts nothing. To start the cell now, run witself local start."},
		{"repaired foreground stopped", found(install.RepairRepaired, func(r *install.RepairResult) { r.DesiredState = "stopped" }), "succeeded", "",
			"The fault is cleared. Nothing was started. No unit is recorded, so the next login starts nothing. To start the cell now, run witself local start."},
		{"repaired registration unreadable", found(install.RepairRepaired, unreadable), "succeeded", "",
			"The fault is cleared. Nothing was started. The registration record cannot be read, so no command is named here for starting the cell."},
		{"repaired with changes", found(install.RepairRepaired, func(r *install.RepairResult) {
			taken(r)
			r.JournalTailDiscarded, r.StaleBootRecordsRemoved, r.RecordWriteFinished = true, true, true
		}), "succeeded", `,"journal_tail_discarded":true,"stale_boot_records_removed":true,"record_write_finished":true`,
			"The fault is cleared. Nothing was started. No unit is recorded, so the next login starts nothing. To start the cell now, run witself local start."},
		{"none", found(install.RepairNone, func(r *install.RepairResult) { r.Marked = false }), "succeeded", "", absent + "Nothing was changed."},
		{"none finished", found(install.RepairNone, func(r *install.RepairResult) {
			r.Marked, r.RecordWriteFinished, r.MayHaveChanged = false, true, true
		}), "succeeded", `,"record_write_finished":true`,
			absent + write + check},
		{"none later", found(install.RepairNone, func(r *install.RepairResult) { taken(r); r.Marked, r.DesiredState = false, "stopped" }), "succeeded", "",
			absent + steps + check},
		{"none later finished", found(install.RepairNone, func(r *install.RepairResult) { taken(r); r.Marked, r.RecordWriteFinished = false, true }), "succeeded", `,"record_write_finished":true`,
			absent + write + steps + check},
		{"pending marked", found(install.RepairRecordWritePending, nil), "refused", "",
			drops + "It then refuses because of the fault. After that, run this command again."},
		{"pending failures", found(install.RepairRecordWritePending, func(r *install.RepairResult) { r.Marked, r.Failures = false, true }), "refused", "",
			drops + "It then requests running and starts a service host, which only reports the fault. End that host with Ctrl-C in its terminal, or without a terminal with a normal SIGTERM from the program that started it. Then run this command again."},
		{"pending clear", found(install.RepairRecordWritePending, func(r *install.RepairResult) { r.Marked = false }), "refused", "",
			strings.Replace(drops, "own. ", "own. There is no fault. ", 1) + "It then requests running and starts the cell in this terminal."},
		{"busy", found(install.RepairBusy, nil), "refused", "", nothing + "Another command or a service host that does not answer is using this cell. Try again when it has ended."},
		{"host registered", found(install.RepairHostRunning, registered), "refused", "",
			nothing + "A service host is running. If witself local start runs it in a terminal, press Ctrl-C there. If witself local start runs it without a terminal, have the program that started it end that host with a normal SIGTERM. Only if the recorded unit runs this installation's host instead, run systemctl --user stop " + unit + ". This command did not ask the service manager, so check the unit first. Then run this command again."},
		{"host foreground", found(install.RepairHostRunning, nil), "refused", "",
			nothing + "A service host is running. If witself local start runs it in a terminal, press Ctrl-C there. If witself local start runs it without a terminal, have the program that started it end that host with a normal SIGTERM. Then run this command again."},
		{"host registration unreadable", found(install.RepairHostRunning, unreadable), "refused", "",
			nothing + "A service host is running. The registration record cannot be read, so no unit is named here. If witself local start runs it in a terminal, press Ctrl-C there. If witself local start runs it without a terminal, have the program that started it end that host with a normal SIGTERM. Then run this command again."},
		{"unsupported", install.RepairResult{Reason: install.RepairUnsupported}, "refused", "", ""},
		{"maintenance", found(install.RepairMaintenance, func(r *install.RepairResult) { r.DesiredState = "" }), "refused", "",
			nothing + "The cell is under maintenance, which this command does not end."},
		{"operation", found(install.RepairOperationOpen, func(r *install.RepairResult) { r.Unfinished = true }), "refused", "",
			nothing + "The installation is incomplete or an operation on it did not finish, and this command does not finish it. " + check},
		{"operation ownership or records", found(install.RepairOperationOpen, func(r *install.RepairResult) { r.Marked, r.Failures = false, true }), "refused", "",
			nothing + "While this command ran, a lock of this cell was held or no longer valid, or the records of this cell changed. " + check},
		{"operation later", found(install.RepairOperationOpen, taken), "failed", "", held + steps + check},
		{"operation_open_after_steps", found(install.RepairOperationOpen, func(r *install.RepairResult) {
			taken(r)
			r.Unfinished = true
		}), "failed", "", "This command did not clear a fault. The installation is incomplete or an operation on it did not finish, and this command does not finish it. " + steps + check},
		{"operation later changes", found(install.RepairOperationOpen, func(r *install.RepairResult) {
			taken(r)
			r.JournalTailDiscarded, r.StaleBootRecordsRemoved, r.RecordWriteFinished = true, true, true
		}), "failed", `,"journal_tail_discarded":true,"stale_boot_records_removed":true,"record_write_finished":true`,
			held + write + "Process records of an earlier boot were removed. A last journal record that was cut off was discarded. " + steps + check},
		{"operation finished write", found(install.RepairOperationOpen, func(r *install.RepairResult) { r.RecordWriteFinished, r.MayHaveChanged = true, true }), "failed", `,"record_write_finished":true`,
			held + write + check},
		{"unreadable", found(install.RepairStateUnreadable, func(r *install.RepairResult) { r.Record, r.DesiredState = "journal", "" }), "refused", "",
			nothing + "The record named here is missing, cannot be read, does not match this installation, or cannot be advanced. This command does not replace it."},
		{"state_unreadable_after_steps", found(install.RepairStateUnreadable, func(r *install.RepairResult) {
			taken(r)
			r.Record = "owner_lock"
		}), "failed", "", "This command did not clear a fault. The record named here is missing, cannot be read, does not match this installation, or cannot be advanced. This command does not replace it. " + steps + check},
		{"binaries", found(install.RepairBinariesUnavailable, nil), "refused", "",
			nothing + "A program of this cell may still be running, and the installed programs that would stop it could not be verified."},
		{"not stopped", found(install.RepairNotStopped, taken), "failed", "", still + steps + stop},
		{"not stopped failures", found(install.RepairNotStopped, func(r *install.RepairResult) { taken(r); r.Marked, r.Failures = false, true }), "failed", "", still + steps + stop},
		{"not stopped changes", found(install.RepairNotStopped, func(r *install.RepairResult) {
			taken(r)
			r.JournalTailDiscarded, r.StaleBootRecordsRemoved, r.RecordWriteFinished = true, true, true
		}), "failed", `,"journal_tail_discarded":true,"stale_boot_records_removed":true,"record_write_finished":true`,
			still + write + "Process records of an earlier boot were removed. A last journal record that was cut off was discarded. " + steps + stop},
		{"not stopped no last read", found(install.RepairNotStopped, func(r *install.RepairResult) { taken(r); r.Marked, r.DesiredState = false, "" }), "failed", "",
			"The fault may still be recorded. " + steps + stop},
		{"cancelled", found(install.RepairNotStopped, nil), "refused", "", nothing + cancel},
		{"cancelled finished write", found(install.RepairNotStopped, func(r *install.RepairResult) { r.RecordWriteFinished, r.MayHaveChanged = true, true }), "failed", `,"record_write_finished":true`,
			still + write + stop},
		{"write failed", found(install.RepairWriteFailed, func(r *install.RepairResult) { taken(r); r.StaleBootRecordsRemoved = true }), "failed", `,"stale_boot_records_removed":true`, failed},
	} {
		t.Run(strings.ReplaceAll(tc.name, " ", "_"), func(t *testing.T) {
			seen[tc.result.Reason] = true
			for _, claim := range localRepairUnproven {
				if strings.Contains(strings.ToLower(tc.message), claim) {
					t.Fatalf("the message claims what no receipt can prove: %s", claim)
				}
			}
			if tc.result.Reason == install.RepairNone || tc.result.Reason == install.RepairOperationOpen {
				for _, claim := range append([]string{"there is no fault."}, localRepairRemains...) {
					if strings.Contains(strings.ToLower(tc.message), claim) {
						t.Fatal("the message says whether a fault is recorded now")
					}
				}
				if tc.result.MayHaveChanged && !strings.HasSuffix(tc.message, check) {
					t.Fatal("the message after a change does not lead to the status")
				}
			}
			if disk := strings.Contains(tc.message, "disk"); disk != (tc.result.Reason == install.RepairWriteFailed) {
				t.Fatal("only a failed write speaks of the disk")
			}
			t.Setenv("WITSELF_RUNTIME", "initial")
			calls := 0
			a := localCellActions{repair: func(ctx context.Context, root string) install.RepairResult {
				calls++
				if ctx.Err() != nil || root != f.root || os.Getenv("WITSELF_RUNTIME") != "local" {
					t.Error("wrong repair request or runtime")
				}
				return tc.result
			}}
			want := `{"operation":"repair","outcome":"` + tc.outcome + `","reason":"` + string(tc.result.Reason) + `"`
			for _, member := range [][2]string{{"record", tc.result.Record}, {"installation_id", tc.result.InstallationID}, {"desired_state", tc.result.DesiredState}} {
				if member[1] != "" {
					want += `,"` + member[0] + `":"` + member[1] + `"`
				}
			}
			want += tc.keys
			if tc.message != "" {
				want += `,"message":"` + tc.message + `"`
			}
			exit := 1
			if tc.outcome == "succeeded" {
				exit = 0
			}
			for _, args := range [][]string{{"--root", f.root}, {"-root=" + f.root}} {
				stdout, stderr, code := capturePlanCLI(t, func() int { return localRepairCommand(t.Context(), args, a, nil, os.Stdout) })
				if stderr != "" || code != exit {
					t.Fatalf("exit %d, want %d, or a diagnostic appeared", code, exit)
				}
				if stdout != want+"}\n" {
					t.Fatal("the receipt differs")
				}
				if strings.Contains(stdout, f.root) {
					t.Fatal("the receipt holds the installation path")
				}
			}
			if calls != 2 {
				t.Fatalf("the repair ran %d times, want 2", calls)
			}
		})
	}
	all := localRepairReasons()
	for _, reason := range all {
		if !seen[reason] {
			t.Errorf("no receipt was checked for %s", reason)
		}
	}
	if len(seen) != len(all) {
		t.Fatalf("%d reasons have receipts, want %d", len(seen), len(all))
	}
	t.Run("unknown_reason", func(t *testing.T) {
		r := localRepairReceiptFor(install.RepairResult{Reason: "private detail", InstallationID: liID})
		if r.Outcome != "failed" || r.Reason != "write_failed" || strings.Contains(r.Message, "private detail") {
			t.Fatal("a reason outside the closed set reached the receipt")
		}
	})
	// A result that names no fault over a read that has one is not a success,
	// also when it finished a write of the service record.
	t.Run("none_with_fault", func(t *testing.T) {
		for _, failures := range []bool{false, true} {
			r := localRepairReceiptFor(found(install.RepairNone, func(r *install.RepairResult) {
				r.Marked, r.Failures, r.RecordWriteFinished, r.MayHaveChanged = !failures, failures, true, true
			}))
			if r.Outcome != "failed" || r.Reason != "write_failed" || r.Message != failed || !r.RecordWriteFinished {
				t.Fatal("a finished write passed for a cleared fault")
			}
		}
	})
	t.Run("closed_output", func(t *testing.T) {
		a := localCellActions{repair: func(context.Context, string) install.RepairResult { return found(install.RepairRepaired, nil) }}
		if localRepairCommand(t.Context(), []string{"--root", f.root}, a, nil, localRepairClosed{}) != 1 {
			t.Fatal("a receipt that could not be written exits 0")
		}
	})
	t.Run("status_advice", func(t *testing.T) {
		if advice := localFaultAdvice(true); advice != "The service has a recorded fault, so it does not start the cell. When no service host is running, clear the fault with witself local repair." {
			t.Fatal("the advice for a supported platform differs")
		}
		if advice := localFaultAdvice(false); advice != "The service has a recorded fault, so it does not start the cell. witself local repair clears a fault on Linux amd64 only." {
			t.Fatal("the advice for another platform differs")
		}
		if install.RepairSupported != (runtime.GOOS == "linux" && runtime.GOARCH == "amd64") {
			t.Fatal("the supported platform differs")
		}
	})
}

type localRepairClosed struct{}

func (localRepairClosed) Write([]byte) (int, error) { return 0, errors.New("synthetic closed output") }
