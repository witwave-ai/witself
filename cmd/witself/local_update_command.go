package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/install"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

const localUpdateDiscardConfirmation = "discard-pending-update"

const localUpdateUsage = "usage: witself local update apply --root=PATH --set=DIR\n" +
	"       witself local update apply --root=PATH\n" +
	"       witself local update discard --root=PATH --operation=ID --confirm=" + localUpdateDiscardConfirmation + "\n" +
	"Updates the installation at PATH, not this program. PATH and DIR are absolute.\n" +
	"apply with --set starts an update to this program's own release, from the component set in DIR.\n" +
	"apply without --set continues the update that is pending. While one is pending, --set starts no other.\n" +
	"discard gives up the held update ID. The installed release stays.\n"

// The intent describes the invocation. While an update is pending, apply with
// a set directory finishes or aborts only that update.
type localUpdateRequest struct {
	operation, root, setDir, operationID, confirm, releaseTag, intent string
}

func localUpdateParse(args []string) (localUpdateRequest, error) {
	var r localUpdateRequest
	errInvalidArguments := errors.New("invalid local update arguments")
	if len(args) == 1 && slices.Contains([]string{"--help", "-h"}, args[0]) {
		return r, flag.ErrHelp
	}
	if len(args) == 0 || !slices.Contains([]string{"apply", "discard"}, args[0]) {
		return r, errInvalidArguments
	}
	r.operation = args[0]
	f := flag.NewFlagSet("local update", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	seen := make(map[*string]bool)
	register := func(target *string, name string) {
		f.Func(name, "", func(value string) error {
			if seen[target] {
				return errors.New("repeated flag")
			}
			seen[target], *target = true, value
			return nil
		})
	}
	register(&r.root, "root")
	if r.operation == "discard" {
		register(&r.operationID, "operation")
		register(&r.confirm, "confirm")
	} else {
		register(&r.setDir, "set")
	}
	if err := f.Parse(args[1:]); err != nil {
		return r, err
	}
	if f.NArg() != 0 || !filepath.IsAbs(r.root) {
		return r, errInvalidArguments
	}
	if r.operation == "discard" {
		if r.operationID == "" || r.confirm != localUpdateDiscardConfirmation {
			return r, errInvalidArguments
		}
	} else {
		r.intent = "continue"
		if seen[&r.setDir] {
			if !filepath.IsAbs(r.setDir) {
				return r, errInvalidArguments
			}
			r.intent = "start"
		}
	}
	r.releaseTag = localReleaseTag()
	return r, nil
}

func localUpdateCommand(args []string, adapter func(localUpdateRequest) int, stderr io.Writer) int {
	r, err := localUpdateParse(args)
	if err == nil {
		return adapter(r)
	}
	_, _ = io.WriteString(stderr, localUpdateUsage)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	return 2
}

// localUpdateMain is the whole command for the words behind local update.
func localUpdateMain(args []string, update func(context.Context, install.UpdateRequest) install.UpdateResult) int {
	return localUpdateCommand(args, func(r localUpdateRequest) int {
		// Uncaught, SIGPIPE ends a program that writes to a closed stdout or
		// stderr, here in the middle of a settlement. Caught, the write fails.
		pipe := make(chan os.Signal, 1)
		signal.Notify(pipe, syscall.SIGPIPE)
		defer signal.Stop(pipe)
		return localUpdateAnswer(localUpdateAction(localServiceContext, update, os.Stderr), os.Stdout)(r)
	}, os.Stderr)
}

// localUpdateAction runs update once with a context that the first signal ends.
// From then on a further signal acts as usual, and one sentence says so.
func localUpdateAction(
	signals func() (context.Context, context.CancelFunc),
	update func(context.Context, install.UpdateRequest) install.UpdateResult,
	stderr io.Writer,
) func(localUpdateRequest) install.UpdateResult {
	return func(r localUpdateRequest) install.UpdateResult {
		// The control socket of the service host requires the local runtime.
		if os.Setenv("WITSELF_RUNTIME", "local") != nil {
			return install.UpdateResult{}
		}
		ctx, stop := signals()
		said := make(chan struct{})
		quiet := context.AfterFunc(ctx, func() {
			defer close(said)
			// stop comes first: the sentence promises what it does, and the write can block.
			stop()
			_, _ = io.WriteString(stderr, "Finishing safely. Press Ctrl-C again to stop now; the update can be continued later.\n")
		})
		got := update(ctx, localUpdateInstallRequest(r))
		// stop ends ctx too, so the sentence is taken back before it.
		if !quiet() {
			<-said
		}
		stop()
		return got
	}
}

func localUpdateInstallRequest(r localUpdateRequest) install.UpdateRequest {
	command := update.ResultApply
	if r.operation == "discard" {
		command = update.ResultDiscard
	}
	return install.UpdateRequest{
		Command: command, Root: r.root, SetDir: r.setDir, Operation: r.operationID, Confirmation: r.confirm,
		Roots: trust.ProductionRoots(), Clock: trust.Clock{Now: time.Now().UTC(), Trusted: true}, ReleaseTag: r.releaseTag,
	}
}

// localUpdateReceipt leaves the reason out only for updated, which has none.
type localUpdateReceipt struct {
	Operation       string `json:"operation"`
	Outcome         string `json:"outcome"`
	Reason          string `json:"reason,omitempty"`
	InstallationID  string `json:"installation_id,omitempty"`
	UpdateOperation string `json:"update_operation,omitempty"`
	Message         string `json:"message,omitempty"`
}

// localUpdateAnswer makes the adapter that runs update once and prints its
// answer. A development build never reaches update.
func localUpdateAnswer(update func(localUpdateRequest) install.UpdateResult, out io.Writer) func(localUpdateRequest) int {
	return func(r localUpdateRequest) int {
		if r.releaseTag == "" {
			return localUpdatePrint(r, localUpdateDevelopmentBuild(), out)
		}
		return localUpdatePrint(r, update(r), out)
	}
}

func localUpdateDevelopmentBuild() install.UpdateResult {
	return install.UpdateResult{Token: update.ResultRefused, Reason: update.ReasonDevelopmentBuild}
}

// localUpdateClose alone judges the pair of outcome and reason.
func localUpdateClose(got *install.UpdateResult) {
	if !update.ResultReasonFits(got.Token, got.Reason) || got.Token == update.ResultHeld && got.Operation == "" {
		got.Token, got.Reason, got.Success = update.ResultUnfinished, update.ReasonStateUnclear, false
	}
}

func localUpdateStatus(ctx context.Context, root, installation string, busy bool) localStatusUpdate {
	return localUpdateStatusTexts(install.UpdateStatus(ctx, root, installation, busy))
}

// localUpdateStatusTexts gives a finished update no message, because its cell may run again.
func localUpdateStatusTexts(got install.UpdateStatusResult) localStatusUpdate {
	if got.Token == "" {
		return localStatusUpdate{}
	}
	localUpdateClose(&got.UpdateResult)
	message, next := localUpdateSentences(got.UpdateResult)
	switch {
	case got.Token == update.ResultUpdated, got.Token == update.ResultNotUpdated:
		message, next = "", ""
	case got.Token == update.ResultHeld && got.Server:
		message += " A private database server of this update is still running. Do not stop it by hand: discarding the update ends it."
	case got.Reason == update.ReasonRecordsNotReadable && got.Record != "":
		message += " The record is " + got.Record + "."
	case got.Reason == update.ReasonStateUnclear:
		next = "" // It names local status, which has just answered.
	}
	return localStatusUpdate{got.Operation, string(got.Token), string(got.Reason), strings.TrimSpace(message + " " + next)}
}

// localUpdatePrint closes the answer, prints its one line and gives the exit code.
func localUpdatePrint(r localUpdateRequest, got install.UpdateResult, out io.Writer) int {
	localUpdateClose(&got)
	message, next := localUpdateSentences(got)
	if got.Stopped && got.Reason != update.ReasonStopped {
		message += " The command was stopped while it worked."
	}
	if got.SetUnused {
		target := got.Target
		if target == "" {
			target = "the new release"
		}
		message += " The component set given with --set was not used, because the update to " + target + " was already open. When that one is finished, run this command again for the set."
	}
	err := json.NewEncoder(out).Encode(localUpdateReceipt{
		Operation: "update_" + r.operation, Outcome: string(got.Token), Reason: string(got.Reason),
		InstallationID: got.InstallationID, UpdateOperation: got.Operation, Message: message + " " + next,
	})
	completed := r.operation == "apply" && got.Token == update.ResultUpdated ||
		r.operation == "discard" && got.Token == update.ResultNotUpdated && got.Reason == update.ReasonDiscarded
	if err != nil || !got.Success || !completed {
		return 1
	}
	return 0
}

// localUpdateCheckpoint asks for the exact form of a checkpoint ID. No other
// value gets into the line that deletes one.
func localUpdateCheckpoint(object string) bool {
	digits, ok := strings.CutPrefix(object, "ckpt_")
	return ok && len(digits) == 16 && strings.Trim(digits, "abcdefghijklmnopqrstuvwxyz234567") == ""
}

// localUpdateSentences says what stands now and the one next step. Both are
// empty for a pair that has no row here. A refusal can follow the correction
// of an earlier update's name, so no row says that nothing was changed there.
func localUpdateSentences(got install.UpdateResult) (now, next string) {
	const (
		begin   = "No update was started. The installed release and its data are as before. "
		renew   = "Renew this program with witself update, then run witself local update apply with the component set of its new release."
		finish  = "Run witself local update apply without --set to finish this before you start the cell."
		once    = "Run witself local update apply without --set once more. If it says the same, run witself local status."
		keep    = " The data is kept inside the installation's folder; do not delete journal/."
		unknown = " It is not known whether an update is open or how far it came. Do not delete anything in the installation's folder, above all not journal/."
		folder  = "Keep the installation's folder as it is, and do not delete journal/."
		plain   = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789./-_"
	)
	// A tag that nobody has read gets a name, and another one where it begins a sentence.
	target, firstTarget, thisRelease := got.Target, got.Target, got.Target
	reader := "Run witself local update apply without --set with the witself program of " + got.Target + "."
	if got.Target == "" {
		target, firstTarget, thisRelease = "the new release", "The new release", "This release"
		reader = "Renew this program with witself update, then run witself local update apply without --set."
	}
	installed, firstInstalled := got.Installed, got.Installed
	if got.Installed == "" {
		installed, firstInstalled = "the earlier release", "The earlier release"
	}
	start := "Start it with witself local start, or with witself local register if a unit is registered."
	stop := "Stop it or wait until it has ended, then run this command again."
	if got.Registration != "" {
		record := install.RepairResult{Registration: got.Registration, Unit: got.Unit, DesiredState: got.DesiredState}
		start, stop = localRepairNext(record), localRepairStopAdvice(record, ". ")
	}
	holder := "Another command or the service host is using this cell."
	if got.HostRunning {
		holder = "A service host is running."
	}
	// Anybody can have made the name, so only a plain one is printed.
	leftover, move := got.Object+" in the installation's folder", "Move only this one out of the installation's folder, then run this command again."
	if got.Object == "" || len(got.Object) > 200 || strings.Trim(got.Object, plain) != "" {
		leftover, move = "A name in journal/updates", folder
	}
	differs, settle := "The cell is not in a state from which an update can begin.", "Run witself local repair with the same --root. If it finds no fault, start the cell once, stop it, and run this command again."
	if localUpdateCheckpoint(got.Object) {
		differs = "The checkpoint " + got.Object + " stands in the way. Either it is incomplete or in a form that this program cannot read, for example from another release, or it is the older of two, and an update begins with one checkpoint at most."
		settle = "If you may still need it, first copy recovery/" + got.Object + " from the installation's folder to a private place outside of it. Then delete it and run this command again. " +
			"To delete it, run this line with the path of this installation: witself local checkpoint delete --checkpoint-mode=cold-v1 --root=ABSOLUTE_PATH --checkpoint-id=" + got.Object
	}
	again := "Run witself local update apply without --set once more. If it says the same, keep the installation's folder as it is."
	if got.NoSpace {
		again = "Free some space on its file system, then run witself local update apply without --set."
	}
	back := firstInstalled + " is still installed, with its own database. The cell is stopped."
	open := firstInstalled + " is still the selected release, with its own database. Taking the update back is not finished." + keep
	row := map[update.ResultToken]map[update.ResultReason][2]string{
		update.ResultRefused: {
			update.ReasonAlreadyInstalled:        {begin + thisRelease + " is already installed.", renew},
			update.ReasonTargetNotNewer:          {begin + "The component set is not newer than the newest one that this installation has ever accepted, and that one can be newer than the installed release.", renew},
			update.ReasonReleasePairNotSupported: {begin + "This program cannot update " + installed + " to " + target + ". A release whose update was discarded once cannot be installed by a second update either.", renew},
			update.ReasonSetNotAccepted:          {begin + "The component set given with --set is incomplete, damaged, or not the set of this program's release for this system.", "Get the component set of this program's release again, then run this command again."},
			update.ReasonCellNeverStarted:        {begin + "No finished start is recorded for this cell, so there is no database to carry over.", start + " Stop it when it is ready, then run this command again."},
			update.ReasonCellDiffers:             {begin + differs, settle},
			update.ReasonHistoryMissing:          {begin + "The records of earlier updates in journal/ are missing or do not belong to the installed release, and no command of this release restores them.", folder},
			update.ReasonNamesNotOurs:            {begin + "The name witself-service-host or the record service/binding.json is not this installation's own.", "Run witself local repair with the same --root; it checks both."},
			update.ReasonLeftoverUnexplained:     {begin + leftover + " belongs to no update that this command knows, and it was not deleted.", move},
			update.ReasonNotEnoughSpace:          {begin + "There is too little room in this installation for a copy of the database and the new release.", "Free some space on its file system, then run this command again."},
			update.ReasonFileSystemNotSupported:  {begin + "An installation can be updated only on one ext4 file system with nothing else mounted inside its folder.", "If something is mounted inside it, unmount that and run this command again. Otherwise keep the installed release."},
			update.ReasonProcessesNotVisible:     {begin + "This command could not prove that every program of this cell has ended.", "Stop the cell, then run this command again from a login where systemctl --user show --property=Version works. If it says the same, disable the automatic start of the cell, restart the machine, and run this command again before you start the cell."},
			update.ReasonBusy:                    {begin + holder, stop},
			update.ReasonStopped:                 {begin + "The command was stopped before an update began.", "Run this command again."},
			update.ReasonNothingPending:          {"No update is pending.", "To start one, run witself local update apply with --set and the absolute path of the component set of this program's release."},
			update.ReasonNothingToDiscard:        {"No update waits to be discarded.", "Run witself local update apply without --set: it continues an update that is still open, or says that none is pending."},
			update.ReasonOperationMismatch:       {"This command discarded nothing. The pending update has another ID than the one given with --operation.", "Run witself local update apply without --set: it continues the pending update, or prints the line that discards it."},
			update.ReasonUpdateCommitted:         {firstTarget + " is already the selected release, so this update cannot be discarded any more.", "Run witself local update apply without --set to finish the update."},
			update.ReasonDevelopmentBuild:        {"This program is a development build. Only a released witself starts, continues or discards an update. This command changed nothing.", "Run the same command with a released program."},
			update.ReasonPlatformNotSupported:    {"Only a witself program for Linux on amd64 can update an installation. This command changed nothing.", "Run the same command with a released witself for Linux on amd64, on the machine that holds the installation."},
			update.ReasonNotInstalled:            {"There is no installation at this root. This command changed nothing.", "Check the path given with --root. To make a new installation, run witself local install."},
		},
		update.ResultNotUpdated: {
			update.ReasonStepFailed: {"The update to " + target + " could not be completed and was taken back. " + back, start},
			update.ReasonStopped:    {"The command was stopped, and the update to " + target + " was taken back. " + back, start},
			update.ReasonDiscarded:  {"The interrupted update was discarded. " + back, start},
		},
		update.ResultNotUpdatedNotReady: {
			update.ReasonStepFailed: {"The update to " + target + " could not be completed. " + open, finish},
			update.ReasonStopped:    {"The command was stopped, and the update to " + target + " was given up. " + open, finish},
			update.ReasonDiscarded:  {"The interrupted update was discarded. " + open, finish},
		},
		update.ResultHeld: {
			update.ReasonActivationPending: {"The update to " + target + " stopped between its last two steps, and the cell stays closed. " + firstInstalled + " and its own database are still the selected ones." + keep, "To give the update up and keep " + installed + ", run this line with the path of this installation: witself local update discard --root=ABSOLUTE_PATH --operation=" + got.Operation + " --confirm=" + localUpdateDiscardConfirmation},
		},
		update.ResultUpdated: {"": {firstTarget + " is installed. The cell is stopped.", start}},
		update.ResultUpdatedNotReady: {
			update.ReasonSettlementUnfinished: {firstTarget + " is the selected release, with its new database. The last steps of the update are not finished." + keep, finish},
			update.ReasonDataHeld:             {firstTarget + " and its new database are the selected ones, but this command could not finish the update." + keep, again},
		},
		update.ResultUnfinished: {
			update.ReasonBusy:               {holder + unknown, stop},
			update.ReasonLockLost:           {"This command can no longer prove that it alone works on this installation." + unknown, once},
			update.ReasonRecordsNotReadable: {"This program cannot read a record of this installation." + unknown, reader},
			update.ReasonProcessAlive:       {"A program of this cell could not be proved to have ended." + unknown, once},
			update.ReasonStateUnclear:       {"The records of this installation do not fit together, or this command could not read all of them." + unknown, once},
		},
	}[got.Token][got.Reason]
	return row[0], row[1]
}
