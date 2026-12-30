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
		install.RepairEntryBlocked, install.RepairReinstallRequired,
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

		// The sentences about the entry.
		s1        = "The installation's entry witself-service-host was missing or out of date and was written again. "
		s2        = "The installation's entry witself-service-host was not checked, because a service host or another command is using this installation. Run this command again when no service host is running."
		s3        = "The installation's entry witself-service-host was not checked, because the cell is under maintenance."
		s4        = "The name witself-service-host in the installation folder is not a link of this user, so this command did not replace it. Remove it by hand, and then run this command again."
		s4next    = "The name .witself-service-host.next in the installation folder is not a link of this user, so this command did not replace it. Remove it by hand, and then run this command again."
		s5        = "The installation's record of its versions has a form that this program does not read, or its trust records do not match it, so its entry cannot be checked. Remove the installation with witself local remove, and then install again. The removal deletes the database and every checkpoint below recovery/."
		s6        = "The installation's entry witself-service-host could not be checked. Run witself local status."
		s7        = "The installation's entry witself-service-host was not checked, because an installation or a removal of this cell did not finish. Run witself local status."
		s8        = "The command was cancelled before the entry witself-service-host was checked. Run it again."
		s9        = "If a removal of this cell was cut off, do not start the cell; run witself local remove again."
		s10       = s1 + "The command was then cancelled and did nothing else. Run it again."
		s11       = "The installation's entry witself-service-host may have been changed. The command was then cancelled and did nothing else. Run it again."
		s12       = "The installation's entry witself-service-host could not be written completely and may have been changed. Run witself local status. If the disk is full, free some space. Then run this command again."
		s13       = "The installation's record binding.json was missing, damaged or out of date and was written again. "
		s4b       = "The name binding.json in the folder service of the installation is not a private file of this user, so this command did not replace it. Remove it by hand, and then run this command again."
		s14       = "The command was cancelled before the installation's record binding.json was written again. Run it again."
		s15       = "The installation's record binding.json or its service record could not be read, so this command did not restore the installation's entry witself-service-host, which is missing or out of date. Run this command again, and if it says the same, run witself local status."
		s16       = "The installation's record binding.json or its service record could not be read or written when this command checked them, and that check changed neither. Run this command again, and if it says the same, run witself local status."
		s17       = s1 + "The installation's record binding.json could not be checked or written, and this command did not change it. Run witself local status. If the disk is full, free some space. Then run this command again."
		s11record = "The installation's record binding.json may have been changed. The command was then cancelled and did nothing else. Run it again."
		s11both   = "The installation's entry witself-service-host and its record binding.json may have been changed. The command was then cancelled and did nothing else. Run it again."
		s12record = "The installation's record binding.json could not be written completely and may have been changed. Run witself local status. If the disk is full, free some space. Then run this command again."
		s12both   = "The installation's entry witself-service-host and its record binding.json could not be written completely and may have been changed. Run witself local status. If the disk is full, free some space. Then run this command again."
		cleared   = "The fault is cleared. Nothing was started. "
		next      = "No unit is recorded, so the next login starts nothing. To start the cell now, run witself local start."
		pending   = "A write of the service record was interrupted, and it is not this command's own. witself local start drops that write and sets the requested state to stopped, whatever the write asked for; it refuses if the service record says maintenance. It then refuses because of the fault. After that, run this command again."
		other     = "Another command or a service host that does not answer is using this cell. Try again when it has ended."
		running   = "A service host is running. If witself local start runs it in a terminal, press Ctrl-C there. If witself local start runs it without a terminal, have the program that started it end that host with a normal SIGTERM. Then run this command again."
		held2     = "While this command ran, a lock of this cell was held or no longer valid, or the records of this cell changed. "
		open      = "The installation is incomplete or an operation on it did not finish, and this command does not finish it. "
		unread    = "The record named here is missing, cannot be read, does not match this installation, or cannot be advanced. This command does not replace it."
		programs  = "A program of this cell may still be running, and the installed programs that would stop it could not be verified."
		under     = "The cell is under maintenance, which this command does not end."
		unchanged = absent + nothing
		uncleared = "This command did not clear a fault. "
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
	// beside is the answer of a fault repair beside what is known of the entry.
	beside := func(reason install.RepairReason, entry install.RepairEntry, change func(*install.RepairResult)) install.RepairResult {
		return found(reason, func(r *install.RepairResult) {
			switch reason {
			case install.RepairNone, install.RepairEntryBlocked, install.RepairReinstallRequired:
				r.Marked = false
			}
			r.Entry, r.MayHaveChanged = entry, entry.State == install.RepairEntryWritten
			if change != nil {
				change(r)
			}
		})
	}
	cause := func(cause install.RepairEntryCause) install.RepairEntry { return install.RepairEntry{Cause: cause} }
	written := install.RepairEntry{State: install.RepairEntryWritten}
	undescribed := install.RepairEntry{State: install.RepairEntryWritten, NoDescriptor: true}
	blocked := install.RepairEntry{Cause: install.RepairCauseBlocked, Leaf: "witself-service-host"}
	blockedNext := install.RepairEntry{Cause: install.RepairCauseBlocked, Leaf: ".witself-service-host.next"}
	finished := func(r *install.RepairResult) { r.RecordWriteFinished, r.MayHaveChanged = true, true }
	unfinished := func(r *install.RepairResult) { r.Unfinished = true }
	// ended is the result of a repair that ended before the fault repair.
	ended := func(reason install.RepairReason, entry install.RepairEntry) install.RepairResult {
		return install.RepairResult{Reason: reason, InstallationID: liID, Registration: install.RepairUnregistered, MayHaveChanged: true, Entry: entry, EndedAtEntry: true}
	}
	const finishedKey = `,"record_write_finished":true`
	// The record binding.json, written alone, written with the entry, and not
	// known to be whole.
	alone := install.RepairEntry{State: install.RepairEntryWritten, Binding: install.RepairBindingWritten, Alone: true}
	both := install.RepairEntry{State: install.RepairEntryWritten, Binding: install.RepairBindingWritten}
	inTheWay := install.RepairEntry{Cause: install.RepairCauseBlocked, Leaf: "binding.json"}
	stoppedRight := install.RepairEntry{State: install.RepairEntryRight, Cancelled: true}
	unrestored := install.RepairEntry{Cause: install.RepairCauseUnreadable, Binding: install.RepairBindingRefused}
	unjudged := install.RepairEntry{State: install.RepairEntryRight, Cause: install.RepairCauseUnreadable, Binding: install.RepairBindingRefused}
	unsure := func(state install.RepairEntryState, alone, undescribed bool) install.RepairEntry {
		return install.RepairEntry{State: state, Binding: install.RepairBindingUnsure, Alone: alone, NoDescriptor: undescribed}
	}
	untouched := func(undescribed bool) install.RepairEntry {
		return install.RepairEntry{State: install.RepairEntryWritten, Binding: install.RepairBindingRefused, NoDescriptor: undescribed}
	}
	type receipt struct {
		name          string
		result        install.RepairResult
		outcome, keys string
		message       string
	}
	// Every answer after the record was written, alone and with the entry, as the
	// rows C3 have them after the entry alone.
	var bound []receipt
	for name, row := range map[string]struct {
		entry install.RepairEntry
		says  string
	}{"alone": {alone, s13}, "both": {both, s1 + s13}} {
		for _, tc := range []receipt{
			{"repaired", beside(install.RepairRepaired, row.entry, taken), "succeeded", "", cleared + row.says + next},
			{"none", beside(install.RepairNone, row.entry, nil), "succeeded", "", absent + row.says + check},
			{"none finished", beside(install.RepairNone, row.entry, finished), "succeeded", finishedKey, absent + row.says + write + check},
			{"pending", beside(install.RepairRecordWritePending, row.entry, nil), "failed", "", row.says + pending},
			{"busy", beside(install.RepairBusy, row.entry, nil), "failed", "", row.says + other},
			{"host running", beside(install.RepairHostRunning, row.entry, nil), "failed", "", row.says + running},
			{"maintenance", beside(install.RepairMaintenance, row.entry, nil), "failed", "", row.says + under},
			{"binaries", beside(install.RepairBinariesUnavailable, row.entry, nil), "failed", "", row.says + programs},
			{"operation unfinished", beside(install.RepairOperationOpen, row.entry, unfinished), "failed", "", uncleared + open + row.says + check},
			{"operation", beside(install.RepairOperationOpen, row.entry, nil), "failed", "", held + row.says + check},
			{"unreadable", beside(install.RepairStateUnreadable, row.entry, nil), "failed", "", uncleared + unread + " " + row.says + check},
			{"not stopped", beside(install.RepairNotStopped, row.entry, nil), "failed", "", still + row.says + stop},
			{"write failed", beside(install.RepairWriteFailed, row.entry, nil), "failed", "", row.says + failed},
		} {
			tc.name = "binding C1 " + name + " " + tc.name
			bound = append(bound, tc)
		}
	}
	// The two failed looks at the record, each beside the same five answers.
	for name, row := range map[string]struct {
		entry install.RepairEntry
		says  string
	}{"C2c": {unrestored, s15}, "C2d": {unjudged, s16}} {
		for _, tc := range []receipt{
			{"none", beside(install.RepairNone, row.entry, nil), "succeeded", "", unchanged + row.says},
			{"none finished", beside(install.RepairNone, row.entry, finished), "succeeded", finishedKey, absent + write + row.says + " " + check},
			{"repaired", beside(install.RepairRepaired, row.entry, taken), "succeeded", "", cleared + next + " " + row.says},
			{"unreadable", beside(install.RepairStateUnreadable, row.entry, nil), "refused", "", nothing + unread + " " + row.says},
			{"not stopped", beside(install.RepairNotStopped, row.entry, taken), "failed", "", still + steps + stop + " " + row.says},
		} {
			tc.name = "binding " + name + " " + tc.name
			bound = append(bound, tc)
		}
	}
	seen := map[install.RepairReason]bool{}
	for _, tc := range append([]receipt{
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

		// C1: the cause's sentence beside none, and beside an answer that does
		// not say the same.
		{"C1 busy none", beside(install.RepairNone, cause(install.RepairCauseBusy), nil), "succeeded", "", unchanged + s2},
		{"C1 busy repaired", beside(install.RepairRepaired, cause(install.RepairCauseBusy), taken), "succeeded", "", cleared + next + " " + s2},
		{"C1 maintenance none", beside(install.RepairNone, cause(install.RepairCauseMaintenance), nil), "succeeded", "", unchanged + s3},
		{"C1 maintenance repaired", beside(install.RepairRepaired, cause(install.RepairCauseMaintenance), taken), "succeeded", "", cleared + next + " " + s3},
		{"C1 maintenance unreadable", beside(install.RepairStateUnreadable, cause(install.RepairCauseMaintenance), nil), "refused", "", nothing + unread + " " + s3},
		{"C1 blocked repaired", beside(install.RepairRepaired, blocked, taken), "succeeded", "", cleared + next + " " + s4},
		{"C1 blocked cancelled", beside(install.RepairNotStopped, blockedNext, nil), "refused", "", nothing + cancel + " " + s4next},
		{"C1 blocked operation", beside(install.RepairOperationOpen, blocked, unfinished), "refused", "", nothing + open + s4 + " " + check},
		// Such an installation is to be removed, so the message names no command
		// that starts its cell. Every other cause keeps that advice.
		{"C1 reinstall repaired", beside(install.RepairRepaired, cause(install.RepairCauseReinstall), taken), "succeeded", "", cleared + s5},
		{"C1 reinstall repaired registered", beside(install.RepairRepaired, cause(install.RepairCauseReinstall), func(r *install.RepairResult) { taken(r); registered(r) }), "succeeded", "", cleared + s5},
		{"C1 reinstall binaries", beside(install.RepairBinariesUnavailable, cause(install.RepairCauseReinstall), nil), "refused", "", nothing + programs + " " + s5},
		// witself local start refuses such an installation, so the interrupted
		// write's answer does not name it either. Every other cause keeps it.
		{"C1 reinstall pending", beside(install.RepairRecordWritePending, cause(install.RepairCauseReinstall), nil), "refused", "", nothing + "A write of the service record was interrupted, and it is not this command's own. " + s5},
		{"C1 busy pending", beside(install.RepairRecordWritePending, cause(install.RepairCauseBusy), nil), "refused", "", nothing + pending + " " + s2},
		{"C1 unreadable none", beside(install.RepairNone, cause(install.RepairCauseUnreadable), nil), "succeeded", "", unchanged + s6},
		{"C1 unreadable repaired", beside(install.RepairRepaired, cause(install.RepairCauseUnreadable), taken), "succeeded", "", cleared + next + " " + s6},
		{"C1 unreadable state", beside(install.RepairStateUnreadable, cause(install.RepairCauseUnreadable), nil), "refused", "", nothing + unread + " " + s6},
		{"C1 incomplete none", beside(install.RepairNone, cause(install.RepairCauseIncomplete), nil), "succeeded", "", unchanged + s7},
		{"C1 incomplete repaired", beside(install.RepairRepaired, cause(install.RepairCauseIncomplete), taken), "succeeded", "", cleared + next + " " + s7},
		{"C1 incomplete ownership", beside(install.RepairOperationOpen, cause(install.RepairCauseIncomplete), nil), "refused", "", nothing + held2 + s7 + " " + check},
		{"C1 cancelled none", beside(install.RepairNone, install.RepairEntry{Cancelled: true}, nil), "succeeded", "", unchanged + s8},
		{"C1 cancelled none finished", beside(install.RepairNone, install.RepairEntry{Cancelled: true}, finished), "succeeded", finishedKey, absent + write + s8 + " " + check},
		{"C1 nothing none", beside(install.RepairNone, cause(install.RepairCauseNothing), nil), "succeeded", "", absent + "Nothing was changed."},
		{"C1 nothing repaired", beside(install.RepairRepaired, cause(install.RepairCauseNothing), taken), "succeeded", "", cleared + next},
		{"C1 right none", beside(install.RepairNone, install.RepairEntry{State: install.RepairEntryRight}, nil), "succeeded", "", absent + "Nothing was changed."},

		// C2: an answer that says the same keeps today's text.
		{"C2 busy", beside(install.RepairBusy, cause(install.RepairCauseBusy), nil), "refused", "", nothing + other},
		{"C2 host running", beside(install.RepairHostRunning, cause(install.RepairCauseBusy), nil), "refused", "", nothing + running},
		{"C2 maintenance", beside(install.RepairMaintenance, cause(install.RepairCauseMaintenance), nil), "refused", "", nothing + under},
		{"C2 incomplete", beside(install.RepairOperationOpen, cause(install.RepairCauseIncomplete), unfinished), "refused", "", nothing + open + check},

		// C3: every answer after the entry was written.
		{"C3 repaired", beside(install.RepairRepaired, written, taken), "succeeded", "", cleared + s1 + next},
		{"C3 none", beside(install.RepairNone, written, nil), "succeeded", "", absent + s1 + check},
		{"C3 none finished", beside(install.RepairNone, written, finished), "succeeded", finishedKey, absent + s1 + write + check},
		{"C3 pending", beside(install.RepairRecordWritePending, written, nil), "failed", "", s1 + pending},
		{"C3 busy", beside(install.RepairBusy, written, nil), "failed", "", s1 + other},
		{"C3 host running", beside(install.RepairHostRunning, written, nil), "failed", "", s1 + running},
		{"C3 maintenance", beside(install.RepairMaintenance, written, nil), "failed", "", s1 + under},
		{"C3 binaries", beside(install.RepairBinariesUnavailable, written, nil), "failed", "", s1 + programs},
		{"C3 operation unfinished", beside(install.RepairOperationOpen, written, unfinished), "failed", "", uncleared + open + s1 + check},
		{"C3 operation", beside(install.RepairOperationOpen, written, nil), "failed", "", held + s1 + check},
		{"C3 unreadable", beside(install.RepairStateUnreadable, written, nil), "failed", "", uncleared + unread + " " + s1 + check},
		{"C3 not stopped", beside(install.RepairNotStopped, written, nil), "failed", "", still + s1 + stop},
		{"C3 write failed", beside(install.RepairWriteFailed, written, nil), "failed", "", s1 + failed},

		// C4: a none that changed something keeps its reason, and the check of
		// the status stays last.
		{"C4 finished blocked", beside(install.RepairNone, blocked, finished), "succeeded", finishedKey, absent + write + s4 + " " + check},
		{"C4 finished reinstall", beside(install.RepairNone, cause(install.RepairCauseReinstall), finished), "succeeded", finishedKey, absent + write + s5 + " " + check},
		{"C4 later blocked", beside(install.RepairNone, blocked, taken), "succeeded", "", absent + steps + s4 + " " + check},
		{"C4 later reinstall", beside(install.RepairNone, cause(install.RepairCauseReinstall), taken), "succeeded", "", absent + steps + s5 + " " + check},

		// C5: the two reasons.
		{"C5 blocked", beside(install.RepairEntryBlocked, blocked, nil), "refused", "", unchanged + s4},
		{"C5 blocked next", beside(install.RepairEntryBlocked, blockedNext, nil), "refused", "", unchanged + s4next},
		{"C5 reinstall", beside(install.RepairReinstallRequired, cause(install.RepairCauseReinstall), nil), "refused", "", unchanged + s5},

		// C6: an entry written beside no service record, and the answers of a
		// repair that ended before the fault repair.
		{"C6 no record", beside(install.RepairNone, undescribed, nil), "succeeded", "", absent + s1 + s9 + " " + check},
		{"C6 no record pending", beside(install.RepairRecordWritePending, undescribed, nil), "failed", "", s1 + pending + " " + s9},
		{"C6 cancelled written", ended(install.RepairNotStopped, written), "failed", "", s10},
		{"C6 cancelled written no record", ended(install.RepairNotStopped, undescribed), "failed", "", s10 + " " + s9},
		{"C6 cancelled perhaps written", ended(install.RepairNotStopped, install.RepairEntry{}), "failed", "", s11},
		{"C6 write failed", ended(install.RepairWriteFailed, install.RepairEntry{}), "failed", "", s12},

		// The record binding.json is in the way.
		{"binding C2 blocked", beside(install.RepairEntryBlocked, inTheWay, nil), "refused", "", unchanged + s4b},
		{"binding C2 repaired", beside(install.RepairRepaired, inTheWay, taken), "succeeded", "", cleared + next + " " + s4b},
		{"binding C2 none finished", beside(install.RepairNone, inTheWay, finished), "succeeded", finishedKey, absent + write + s4b + " " + check},
		// The command was cancelled before it wrote the record.
		{"binding C2b none", beside(install.RepairNone, stoppedRight, nil), "succeeded", "", unchanged + s14},
		{"binding C2b none finished", beside(install.RepairNone, stoppedRight, finished), "succeeded", finishedKey, absent + write + s14 + " " + check},
		// The command was cancelled after a write that it made or began.
		{"binding C3 entry written", ended(install.RepairNotStopped, written), "failed", "", s10},
		{"binding C3 both written", ended(install.RepairNotStopped, both), "failed", "", s1 + s13 + "The command was then cancelled and did nothing else. Run it again."},
		{"binding C3 alone written", ended(install.RepairNotStopped, alone), "failed", "", s13 + "The command was then cancelled and did nothing else. Run it again."},
		{"binding C3 entry written unsure", ended(install.RepairNotStopped, unsure(install.RepairEntryWritten, false, false)), "failed", "", s1 + s11record},
		{"binding C3 alone unsure", ended(install.RepairNotStopped, unsure("", true, false)), "failed", "", s11record},
		{"binding C3 both unsure", ended(install.RepairNotStopped, unsure("", false, false)), "failed", "", s11both},
		// A write of the record failed after it began.
		{"binding C4 entry written unsure", ended(install.RepairWriteFailed, unsure(install.RepairEntryWritten, false, false)), "failed", "", s1 + s12record},
		{"binding C4 entry written unsure no record", ended(install.RepairWriteFailed, unsure(install.RepairEntryWritten, false, true)), "failed", "", s1 + s12record + " " + s9},
		{"binding C4 alone unsure", ended(install.RepairWriteFailed, unsure("", true, false)), "failed", "", s12record},
		{"binding C4 both unsure", ended(install.RepairWriteFailed, unsure("", false, false)), "failed", "", s12both},
		// The record was refused after the entry was written.
		{"binding C4b", ended(install.RepairWriteFailed, untouched(false)), "failed", "", s17},
		{"binding C4b no record", ended(install.RepairWriteFailed, untouched(true)), "failed", "", s17 + " " + s9},
	}, bound...) {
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
			if tc.result.MayHaveChanged && strings.Contains(tc.message, "Nothing was changed") {
				t.Fatal("the message after a change says that nothing was changed")
			}
			if tc.result.EndedAtEntry && (strings.Contains(tc.message, "fault") || strings.Contains(tc.message, "process")) {
				t.Fatal("the message speaks of a fault that this command did not look for")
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
				assertLocalNoEarlierBuild(t, "repair", tc.name, stdout)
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
