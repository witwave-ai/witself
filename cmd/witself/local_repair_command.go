package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/install"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

// localRepairReceipt always has its first three members. The others are left
// out when they are empty or false.
type localRepairReceipt struct {
	Operation               string `json:"operation"`
	Outcome                 string `json:"outcome"`
	Reason                  string `json:"reason"`
	Record                  string `json:"record,omitempty"`
	InstallationID          string `json:"installation_id,omitempty"`
	DesiredState            string `json:"desired_state,omitempty"`
	JournalTailDiscarded    bool   `json:"journal_tail_discarded,omitempty"`
	StaleBootRecordsRemoved bool   `json:"stale_boot_records_removed,omitempty"`
	RecordWriteFinished     bool   `json:"record_write_finished,omitempty"`
	Message                 string `json:"message,omitempty"`
}

// localFaultAdvice is the one line that status adds for a faulted cell.
func localFaultAdvice(supported bool) string {
	if !supported {
		return "The service has a recorded fault, so it does not start the cell. witself local repair clears a fault on Linux amd64 only."
	}
	return "The service has a recorded fault, so it does not start the cell. When no service host is running, clear the fault with witself local repair."
}

func localRepairCommand(ctx context.Context, args []string, a localCellActions, _ []trust.PublicKey, out io.Writer) int {
	fs := flag.NewFlagSet("local repair", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	configureCommandUsage(fs, "usage: witself local repair --root PATH")
	var root string
	var seen bool
	fs.Func("root", "absolute installation path", func(path string) error {
		if seen {
			return errors.New("supply --root only once")
		}
		root, seen = path, true
		return nil
	})
	if ok, code := parseCommandFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 || !filepath.IsAbs(root) {
		fs.Usage()
		return 2
	}
	// The control socket and the stop programs require the local runtime.
	got := install.RepairResult{Reason: install.RepairWriteFailed}
	if os.Setenv("WITSELF_RUNTIME", "local") == nil {
		got = a.repair(ctx, root)
	}
	r := localRepairReceiptFor(got)
	if json.NewEncoder(out).Encode(r) != nil || r.Outcome != "succeeded" {
		return 1
	}
	return 0
}

// localRepairReceiptFor closes the reasons and names the outcome: refused
// means that nothing at all was changed.
func localRepairReceiptFor(got install.RepairResult) localRepairReceipt {
	message, known := localRepairMessage(got)
	if !known {
		got.Reason, got.MayHaveChanged = install.RepairWriteFailed, true
		message, _ = localRepairMessage(got)
	}
	r := localRepairReceipt{
		Operation: "repair", Outcome: "refused", Reason: string(got.Reason), Record: got.Record,
		InstallationID: got.InstallationID, DesiredState: got.DesiredState,
		JournalTailDiscarded:    got.JournalTailDiscarded,
		StaleBootRecordsRemoved: got.StaleBootRecordsRemoved,
		RecordWriteFinished:     got.RecordWriteFinished,
		Message:                 message,
	}
	switch {
	case got.Reason == install.RepairRepaired || got.Reason == install.RepairNone:
		r.Outcome = "succeeded"
	case got.Reason == install.RepairWriteFailed || got.MayHaveChanged:
		r.Outcome = "failed"
	}
	return r
}

// localRepairMessage gives the advice for one closed reason, and what the entry
// needs. A message that ends with the check of the status still ends with it.
func localRepairMessage(got install.RepairResult) (message string, known bool) {
	message, known = localRepairAnswer(got)
	entry := localRepairEntry(got)
	if !known || entry == "" {
		return message, known
	}
	if answer, check := strings.CutSuffix(message, localRepairCheck); check {
		return answer + entry + " " + localRepairCheck, true
	}
	return message + " " + entry, true
}

func localRepairAnswer(got install.RepairResult) (message string, known bool) {
	// The answers that say that nothing was changed name the entry or the record
	// binding.json instead when this command wrote one of them.
	written := localRepairEntryWritten(got)
	unchanged := "Nothing was changed. "
	if written != "" {
		unchanged = written
	}
	switch got.Reason {
	case install.RepairRepaired:
		cleared := "The fault is cleared. Nothing was started. " + written
		if got.Entry.Cause == install.RepairCauseReinstall {
			// The way out is a removal, so no command that starts the cell is named.
			return strings.TrimSpace(cleared), true
		}
		return cleared + localRepairNext(got), true
	case install.RepairNone, install.RepairEntryBlocked, install.RepairReinstallRequired:
		const last = "No fault was recorded when this command read the records last, and it did not clear one. "
		switch {
		case got.Marked || got.Failures:
			return "", false // the last read has a fault, whatever else was done
		case got.MayHaveChanged:
			return last + localRepairChanges(got) + localRepairCheck, true
		}
		return last + "Nothing was changed.", true
	case install.RepairRecordWritePending:
		interrupted := unchanged + "A write of the service record was interrupted, and it is not this command's own. "
		if got.Entry.Cause == install.RepairCauseReinstall {
			// witself local start refuses such an installation before it drops
			// anything, so it is not named; the way out is a removal.
			return strings.TrimSpace(interrupted), true
		}
		return interrupted + localRepairPending(got), true
	case install.RepairBusy:
		return unchanged + "Another command or a service host that does not answer is using this cell. Try again when it has ended.", true
	case install.RepairHostRunning:
		return unchanged + "A service host is running. " + localRepairStopHost(got), true
	case install.RepairUnsupported:
		return "", true
	case install.RepairMaintenance:
		return unchanged + "The cell is under maintenance, which this command does not end.", true
	case install.RepairOperationOpen:
		const unfinished = "The installation is incomplete or an operation on it did not finish, and this command does not finish it. "
		const ownershipOrRecordsChanged = "a lock of this cell was held or no longer valid, or the records of this cell changed. "
		switch {
		case got.Unfinished && got.MayHaveChanged:
			return "This command did not clear a fault. " + unfinished + localRepairChanges(got) + localRepairCheck, true
		case got.MayHaveChanged:
			return "This command did not clear a fault. While it ran, " + ownershipOrRecordsChanged + localRepairChanges(got) + localRepairCheck, true
		case got.Unfinished:
			return "Nothing was changed. " + unfinished + localRepairCheck, true
		}
		return "Nothing was changed. While this command ran, " + ownershipOrRecordsChanged + localRepairCheck, true
	case install.RepairStateUnreadable:
		const unreadable = "The record named here is missing, cannot be read, does not match this installation, or cannot be advanced. This command does not replace it."
		if got.MayHaveChanged {
			return "This command did not clear a fault. " + unreadable + " " + localRepairChanges(got) + localRepairCheck, true
		}
		return "Nothing was changed. " + unreadable, true
	case install.RepairBinariesUnavailable:
		return unchanged + "A program of this cell may still be running, and the installed programs that would stop it could not be verified.", true
	case install.RepairNotStopped:
		const cancelled = "The command was then cancelled and did nothing else. Run it again."
		switch {
		case got.EndedAtEntry && written != "" && got.Entry.Binding != install.RepairBindingUnsure:
			return written + cancelled, true
		case got.EndedAtEntry:
			return written + localRepairUnsure(got) + " may have been changed. " + cancelled, true
		case !got.MayHaveChanged:
			return "Nothing was changed. The command was cancelled before it stopped anything. Run it again.", true
		}
		fault := "The fault is still recorded. "
		if !got.Marked && !got.Failures {
			fault = "The fault may still be recorded. " // the last read shows none, or failed
		}
		return fault + localRepairChanges(got) + "The command was cancelled, or a process that a record of this cell names could not be proven stopped. A process that does not match its record is never signalled. Run witself local status, and then this command again.", true
	case install.RepairWriteFailed:
		const again = " Run witself local status. If the disk is full, free some space. Then run this command again."
		switch {
		case got.EndedAtEntry && got.Entry.Binding == install.RepairBindingRefused:
			return written + "The installation's record binding.json could not be checked or written, and this command did not change it." + again, true
		case got.EndedAtEntry:
			return written + localRepairUnsure(got) + " could not be written completely and may have been changed." + again, true
		}
		return written + "A record of this cell could not be written, and the fault may still be recorded." + again, true
	}
	return "", false
}

const localRepairCheck = "Check witself local status before running this command again."

// localRepairEntryWritten names the entry and the record binding.json when this
// command wrote them.
func localRepairEntryWritten(got install.RepairResult) (written string) {
	if got.Entry.State != install.RepairEntryWritten {
		return ""
	}
	if !got.Entry.Alone {
		written = "The installation's entry witself-service-host was missing or out of date and was written again. "
	}
	if got.Entry.Binding == install.RepairBindingWritten {
		written += "The installation's record binding.json was missing, damaged or out of date and was written again. "
	}
	return written
}

// localRepairUnsure names what a command that ended at the entry may have
// changed without knowing it.
func localRepairUnsure(got install.RepairResult) string {
	switch {
	case got.Entry.Binding != install.RepairBindingUnsure:
		return "The installation's entry witself-service-host"
	case got.Entry.Alone || got.Entry.State == install.RepairEntryWritten:
		return "The installation's record binding.json"
	}
	return "The installation's entry witself-service-host and its record binding.json"
}

// localRepairEntry says why the entry or the record binding.json was not checked
// or not replaced, and what to do about it. It is empty when there is nothing to
// do, and when the answer beside it says the same.
func localRepairEntry(got install.RepairResult) string {
	const unchecked = "The installation's entry witself-service-host was not checked, because "
	switch got.Entry.Cause {
	case install.RepairCauseBusy:
		if got.Reason == install.RepairBusy || got.Reason == install.RepairHostRunning {
			return ""
		}
		return unchecked + "a service host or another command is using this installation. Run this command again when no service host is running."
	case install.RepairCauseMaintenance:
		if got.Reason == install.RepairMaintenance {
			return ""
		}
		return unchecked + "the cell is under maintenance."
	case install.RepairCauseBlocked:
		where := " in the installation folder is not a link of this user"
		if got.Entry.Leaf == install.RepairBindingLeaf {
			where = " in the folder service of the installation is not a private file of this user"
		}
		return "The name " + got.Entry.Leaf + where + ", so this command did not replace it. Remove it by hand, and then run this command again."
	case install.RepairCauseReinstall:
		return "The installation's record of its versions has a form that this program does not read, or its trust records do not match it, so its entry cannot be checked. Remove the installation with witself local remove, and then install again. The removal deletes the database and every checkpoint below recovery/."
	case install.RepairCauseUnreadable:
		// The service record is read to judge a record binding.json that is
		// missing or damaged, so it can be the one that could not be read.
		const again = " Run this command again, and if it says the same, run witself local status."
		switch {
		case got.Entry.Binding != install.RepairBindingRefused:
			return "The installation's entry witself-service-host could not be checked. Run witself local status."
		case got.Entry.State == install.RepairEntryRight:
			return "The installation's record binding.json or its service record could not be read or written when this command checked them, and that check changed neither." + again
		}
		return "The installation's record binding.json or its service record could not be read, so this command did not restore the installation's entry witself-service-host, which is missing or out of date." + again
	case install.RepairCauseIncomplete:
		if got.Reason == install.RepairOperationOpen && got.Unfinished {
			return ""
		}
		return unchecked + "an installation or a removal of this cell did not finish. Run witself local status."
	}
	switch {
	case got.Entry.Cancelled && got.Entry.State == install.RepairEntryRight:
		return "The command was cancelled before the installation's record binding.json was written again. Run it again."
	case got.Entry.Cancelled:
		return "The command was cancelled before the entry witself-service-host was checked. Run it again."
	case got.Entry.NoDescriptor:
		return "If a removal of this cell was cut off, do not start the cell; run witself local remove again."
	}
	return "" // RepairCauseNothing has no sentence
}

// localRepairChanges names what this command changed itself: the changes it
// saw, and after its first step those it cannot rule out.
func localRepairChanges(got install.RepairResult) (changes string) {
	changes = localRepairEntryWritten(got)
	if got.RecordWriteFinished {
		changes += "An interrupted write of the service record was finished. "
	}
	if got.StaleBootRecordsRemoved {
		changes += "Process records of an earlier boot were removed. "
	}
	if got.JournalTailDiscarded {
		changes += "A last journal record that was cut off was discarded. "
	}
	if got.StepsTaken {
		changes += "This command may have stopped programs of this cell and updated its journal and process records. "
	}
	return changes
}

// localRepairNext says what the next login does and which command starts the
// cell now, for the state and the registration that the repair found.
func localRepairNext(got install.RepairResult) string {
	switch {
	case got.Registration == install.RepairRegistered && got.DesiredState == "running":
		return "If the recorded unit is enabled, the cell starts at the next login. To start it now, run witself local register."
	case got.Registration == install.RepairRegistered:
		return "The cell stays stopped: at the next login an enabled unit starts only the service host. To start the cell now, run witself local register."
	case got.Registration == install.RepairUnregistered:
		return "No unit is recorded, so the next login starts nothing. To start the cell now, run witself local start."
	}
	return "The registration record cannot be read, so no command is named here for starting the cell."
}

// localRepairPending names witself local start, whose preparation drops the
// interrupted write. What follows depends on the fault.
func localRepairPending(got install.RepairResult) string {
	const drops = "witself local start drops that write and sets the requested state to stopped, whatever the write asked for; it refuses if the service record says maintenance. "
	switch {
	case got.Marked:
		return drops + "It then refuses because of the fault. After that, run this command again."
	case got.Failures:
		return drops + "It then requests running and starts a service host, which only reports the fault. End that host with Ctrl-C in its terminal, or without a terminal with a normal SIGTERM from the program that started it. Then run this command again."
	}
	return "There is no fault. " + drops + "It then requests running and starts the cell in this terminal."
}

// localRepairStopHost says that a repair never asks the service manager.
func localRepairStopHost(got install.RepairResult) string {
	return localRepairStopAdvice(got, ". This command did not ask the service manager, so check the unit first. ")
}

// localRepairStopAdvice puts the foreground host first: a recorded unit does
// not prove that it runs this host. The text after follows the unit's name.
func localRepairStopAdvice(got install.RepairResult, after string) string {
	const (
		foreground = "If witself local start runs it in a terminal, press Ctrl-C there. " +
			"If witself local start runs it without a terminal, have the program that started it end that host with a normal SIGTERM. "
		again = "Then run this command again."
	)
	switch got.Registration {
	case install.RepairRegistered:
		return foreground + "Only if the recorded unit runs this installation's host instead, run systemctl --user stop " + got.Unit + after + again
	case install.RepairUnregistered:
		return foreground + again
	}
	return "The registration record cannot be read, so no unit is named here. " + foreground + again
}
