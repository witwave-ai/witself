package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/install"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/version"
)

const localUpdateTestUsage = "usage: witself local update apply --root=PATH --set=DIR\n" +
	"       witself local update apply --root=PATH\n" +
	"       witself local update discard --root=PATH --operation=ID --confirm=discard-pending-update\n" +
	"Updates the installation at PATH, not this program. PATH and DIR are absolute.\n" +
	"apply with --set starts an update to this program's own release, from the component set in DIR.\n" +
	"apply without --set continues the update that is pending. While one is pending, --set starts no other.\n" +
	"discard gives up the held update ID. The installed release stays.\n"

const localUpdateTestID = "update_abcdefghijklmnop"

func TestLocalUpdateUsage(t *testing.T) {
	parent, root := lcaRoot(t)
	dir := filepath.Join(parent, "component set")
	before := lcaTree(t, parent)

	rootArg := "--root=" + root
	setArg := "--set=" + dir
	operationArg := "--operation=" + localUpdateTestID
	confirmArg := "--confirm=discard-pending-update"
	start := []string{"apply", rootArg, setArg}
	continuing := []string{"apply", rootArg}
	discard := []string{"discard", rootArg, operationArg, confirmArg}
	noApplyRoot := continuing[:1]
	noDiscardRoot := slices.Concat(discard[:1], discard[2:])
	noDiscardOperation := slices.Concat(discard[:2], discard[3:])
	noDiscardConfirm := discard[:3]
	withWord := func(args []string, word string) []string {
		return slices.Concat(args, []string{word})
	}
	for _, tc := range []struct {
		name string
		args []string
		help bool
	}{
		{"bare", nil, false},
		{"missing_verb", continuing[1:], false},
		{"unknown_verb", withWord([]string{"recover"}, rootArg), false},
		{"uppercase_verb", withWord([]string{"Apply"}, rootArg), false},
		{"extra_argument", withWord(continuing, "private-extra-word"), false},
		{"json_flag", withWord(continuing, "--json"), false},
		{"set_dir_flag", withWord(continuing, "--set-dir="+dir), false},
		{"release_tag_flag", withWord(continuing, "--release-tag=v0.0.348"), false},
		{"missing_set_value", withWord(continuing, "--set"), false},
		{"set_with_discard", withWord(discard, setArg), false},
		{"operation_with_apply", withWord(continuing, operationArg), false},
		{"confirm_with_apply", withWord(continuing, confirmArg), false},
		{"repeated_root", withWord(continuing, rootArg), false},
		{"repeated_set", withWord(start, setArg), false},
		{"repeated_operation", withWord(discard, operationArg), false},
		{"repeated_confirm", withWord(discard, confirmArg), false},
		{"missing_apply_root", noApplyRoot, false},
		{"empty_apply_root", withWord(noApplyRoot, "--root="), false},
		{"relative_apply_root", withWord(noApplyRoot, "--root=relative-root"), false},
		{"spaced_apply_root", withWord(noApplyRoot, "--root= "+root), false},
		{"missing_discard_root", noDiscardRoot, false},
		{"empty_discard_root", withWord(noDiscardRoot, "--root="), false},
		{"relative_discard_root", withWord(noDiscardRoot, "--root=relative-root"), false},
		{"spaced_discard_root", withWord(noDiscardRoot, "--root= "+root), false},
		{"empty_set", withWord(continuing, "--set="), false},
		{"relative_set", withWord(continuing, "--set=relative-set"), false},
		{"spaced_set", withWord(continuing, "--set= "+dir), false},
		{"missing_operation", noDiscardOperation, false},
		{"empty_operation", withWord(noDiscardOperation, "--operation="), false},
		{"missing_confirm", noDiscardConfirm, false},
		{"empty_confirm", withWord(noDiscardConfirm, "--confirm="), false},
		{"old_confirm", withWord(noDiscardConfirm, "--confirm=discard-update"), false},
		{"short_confirm", withWord(noDiscardConfirm, "--confirm=discard-pending"), false},
		{"uppercase_confirm", withWord(noDiscardConfirm, "--confirm=Discard-pending-update"), false},
		{"spaced_confirm", withWord(noDiscardConfirm, confirmArg+" "), false},
		{"namespace_help", []string{"--help"}, true},
		{"namespace_short_help", []string{"-h"}, true},
		{"apply_help", []string{"apply", "--help"}, true},
		{"discard_help", []string{"discard", "--help"}, true},
		{"unknown_flag", withWord(continuing, "--private-flag"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantCode := 2
			if tc.help {
				wantCode = 0
			}
			calls := 0
			stdout, stderr, code := capturePlanCLI(t, func() int {
				return localUpdateCommand(tc.args, func(localUpdateRequest) int {
					calls++
					return 7
				}, os.Stderr)
			})
			if code != wantCode {
				t.Errorf("exit = %d, want %d", code, wantCode)
			}
			if stdout != "" {
				t.Error("usage wrote to stdout")
			}
			if stderr != localUpdateTestUsage {
				t.Error("stderr differs from the fixed usage")
			}
			if calls != 0 {
				t.Error("usage reached adapter")
			}
		})
	}
	if !maps.Equal(before, lcaTree(t, parent)) {
		t.Fatal("usage changed the cell tree")
	}
}

func TestLocalUpdateRequests(t *testing.T) {
	parent, root := lcaRoot(t)
	dir := filepath.Join(parent, "component set")
	start := localUpdateRequest{operation: "apply", intent: "start", root: root, setDir: dir, releaseTag: "v0.0.348"}
	continuing := localUpdateRequest{operation: "apply", intent: "continue", root: root, releaseTag: "v0.0.348"}
	discard := localUpdateRequest{operation: "discard", root: root, operationID: localUpdateTestID, confirm: "discard-pending-update", releaseTag: "v0.0.348"}
	literalRoot := continuing
	literalRoot.root += " "
	literalOperation := discard
	literalOperation.operationID = " " + localUpdateTestID
	flagValueOperation := discard
	flagValueOperation.operationID = "--flag-like-operation-id"
	development := start
	development.releaseTag = ""
	snapshot := continuing
	snapshot.releaseTag = "v0.0.348-SNAPSHOT"

	rootArg := "--root=" + root
	setArg := "--set=" + dir
	operationArg := "--operation=" + localUpdateTestID
	confirmArg := "--confirm=discard-pending-update"
	for _, tc := range []struct {
		name, build string
		args        []string
		want        localUpdateRequest
	}{
		{"start", "0.0.348", []string{"apply", rootArg, setArg}, start},
		{"continue", "0.0.348", []string{"apply", rootArg}, continuing},
		{"discard", "0.0.348", []string{"discard", rootArg, operationArg, confirmArg}, discard},
		{"start_separate_values", "0.0.348", []string{"apply", "--root", root, "--set", dir}, start},
		{"discard_separate_values", "0.0.348", []string{"discard", "--root", root, "--operation", localUpdateTestID, "--confirm", "discard-pending-update"}, discard},
		{"set_before_root", "0.0.348", []string{"apply", setArg, rootArg}, start},
		{"literal_root", "0.0.348", []string{"apply", rootArg + " "}, literalRoot},
		{"literal_operation", "0.0.348", []string{"discard", rootArg, "--operation= " + localUpdateTestID, confirmArg}, literalOperation},
		{"flag_value_operation", "0.0.348", []string{"discard", rootArg, "--operation", "--flag-like-operation-id", confirmArg}, flagValueOperation},
		{"development", "dev", []string{"apply", rootArg, setArg}, development},
		{"snapshot", "0.0.348-SNAPSHOT", []string{"apply", rootArg}, snapshot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			localUpdateTestBuild(t, tc.build)
			localUpdateTestRequest(t, localUpdateTestRun(t, tc.args), tc.want)
		})
	}
}

func TestLocalUpdateUsageForms(t *testing.T) {
	parent, root := lcaRoot(t)
	dir := filepath.Join(parent, "component set")
	localUpdateTestBuild(t, "0.0.348")
	lines := strings.Split(localUpdateUsage, "\n")
	for index, tc := range []struct {
		name string
		want localUpdateRequest
	}{
		{"start", localUpdateRequest{operation: "apply", intent: "start", root: root, setDir: dir, releaseTag: "v0.0.348"}},
		{"continue", localUpdateRequest{operation: "apply", intent: "continue", root: root, releaseTag: "v0.0.348"}},
		{"discard", localUpdateRequest{operation: "discard", root: root, operationID: localUpdateTestID, releaseTag: "v0.0.348"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if len(lines) <= index {
				t.Fatal("usage is missing a command form")
			}
			words := strings.Fields(lines[index])
			verb := slices.Index(words, tc.want.operation)
			if verb < 0 {
				t.Fatal("usage form is missing its verb")
			}
			args := words[verb:]
			for i, word := range args {
				name, value, _ := strings.Cut(word, "=")
				switch value {
				case "PATH":
					args[i] = name + "=" + root
				case "DIR":
					args[i] = name + "=" + dir
				case "ID":
					args[i] = name + "=" + localUpdateTestID
				}
			}
			got := localUpdateTestRun(t, args)
			confirmation := got.confirm
			got.confirm = ""
			localUpdateTestRequest(t, got, tc.want)
			if tc.name == "discard" {
				observed := update.DiscardOperation{ID: localUpdateTestID, Generation: 2}
				if _, reason := update.ConsentToDiscard(got.operationID, confirmation, observed); reason != update.DiscardConsentGranted {
					t.Fatal("documented discard was refused at consent")
				}
			}
		})
	}
}

func localUpdateTestBuild(t *testing.T, build string) {
	t.Helper()
	oldVersion := version.Version
	t.Cleanup(func() { version.Version = oldVersion })
	version.Version = build
}

func localUpdateTestRun(t *testing.T, args []string) localUpdateRequest {
	t.Helper()
	var request localUpdateRequest
	calls := 0
	stdout, stderr, code := capturePlanCLI(t, func() int {
		return localUpdateCommand(args, func(got localUpdateRequest) int {
			calls++
			request = got
			return 7
		}, os.Stderr)
	})
	if code != 7 {
		t.Fatal("command did not return the adapter exit code")
	}
	if calls != 1 {
		t.Fatal("adapter was not called exactly once")
	}
	if stdout != "" || stderr != "" {
		t.Fatal("accepted command wrote output")
	}
	return request
}

func localUpdateTestRequest(t *testing.T, got, want localUpdateRequest) {
	t.Helper()
	switch {
	case got.operation != want.operation:
		t.Fatal("adapter operation differs")
	case got.intent != want.intent:
		t.Fatal("adapter intent differs")
	case got.root != want.root:
		t.Fatal("adapter root differs")
	case got.setDir != want.setDir:
		t.Fatal("adapter set directory differs")
	case got.operationID != want.operationID:
		t.Fatal("adapter operation ID differs")
	case got.confirm != want.confirm:
		t.Fatal("adapter confirmation differs")
	case got.releaseTag != want.releaseTag:
		t.Fatal("adapter release tag differs")
	case got != want:
		t.Fatal("adapter request differs")
	}
}

// localUpdateTestPending is the open update. It is never the ID that is typed.
const localUpdateTestPending = "update_ponmlkjihgfedcba"

// localUpdateTestMessages are the whole messages for a value of
// localUpdateTestValue, one for each pair of the closed table.
var localUpdateTestMessages = []struct{ outcome, reason, message string }{
	{"refused", "already_installed", "No update was started. The installed release and its data are as before. v0.0.348 is already installed. Renew this program with witself update, then run witself local update apply with the component set of its new release."},
	{"refused", "target_not_newer", "No update was started. The installed release and its data are as before. The component set is not newer than the newest one that this installation has ever accepted, and that one can be newer than the installed release. Renew this program with witself update, then run witself local update apply with the component set of its new release."},
	{"refused", "release_pair_not_supported", "No update was started. The installed release and its data are as before. This program cannot update v0.0.347 to v0.0.348. A release whose update was discarded once cannot be installed by a second update either. Renew this program with witself update, then run witself local update apply with the component set of its new release."},
	{"refused", "set_not_accepted", "No update was started. The installed release and its data are as before. The component set given with --set is incomplete, damaged, or not the set of this program's release for this system. Get the component set of this program's release again, then run this command again."},
	{"refused", "cell_never_started", "No update was started. The installed release and its data are as before. No finished start is recorded for this cell, so there is no database to carry over. No unit is recorded, so the next login starts nothing. To start the cell now, run witself local start. Stop it when it is ready, then run this command again."},
	{"refused", "cell_differs", "No update was started. The installed release and its data are as before. The cell is not in a state from which an update can begin. Run witself local repair with the same --root. If it finds no fault, start the cell once, stop it, and run this command again."},
	{"refused", "history_missing", "No update was started. The installed release and its data are as before. The records of earlier updates in journal/ are missing or do not belong to the installed release, and no command of this release restores them. Keep the installation's folder as it is, and do not delete journal/."},
	{"refused", "names_not_ours", "No update was started. The installed release and its data are as before. The name witself-service-host or the record service/binding.json is not this installation's own. Run witself local repair with the same --root; it checks both."},
	{"refused", "leftover_unexplained", "No update was started. The installed release and its data are as before. journal/updates/x.json in the installation's folder belongs to no update that this command knows, and it was not deleted. Move only this one out of the installation's folder, then run this command again."},
	{"refused", "not_enough_space", "No update was started. The installed release and its data are as before. There is too little room in this installation for a copy of the database and the new release. Free some space on its file system, then run this command again."},
	{"refused", "file_system_not_supported", "No update was started. The installed release and its data are as before. An installation can be updated only on one ext4 file system with nothing else mounted inside its folder. If something is mounted inside it, unmount that and run this command again. Otherwise keep the installed release."},
	{"refused", "processes_not_visible", "No update was started. The installed release and its data are as before. This command could not prove that every program of this cell has ended. Stop the cell, then run this command again from a login where systemctl --user show --property=Version works. If it says the same, disable the automatic start of the cell, restart the machine, and run this command again before you start the cell."},
	{"refused", "busy", "No update was started. The installed release and its data are as before. Another command or the service host is using this cell. If witself local start runs it in a terminal, press Ctrl-C there. If witself local start runs it without a terminal, have the program that started it end that host with a normal SIGTERM. Then run this command again."},
	{"refused", "stopped", "No update was started. The installed release and its data are as before. The command was stopped before an update began. Run this command again."},
	{"refused", "nothing_pending", "No update is pending. To start one, run witself local update apply with --set and the absolute path of the component set of this program's release."},
	{"refused", "nothing_to_discard", "No update waits to be discarded. Run witself local update apply without --set: it continues an update that is still open, or says that none is pending."},
	{"refused", "operation_mismatch", "This command discarded nothing. The pending update has another ID than the one given with --operation. Run witself local update apply without --set: it continues the pending update, or prints the line that discards it."},
	{"refused", "update_committed", "v0.0.348 is already the selected release, so this update cannot be discarded any more. Run witself local update apply without --set to finish the update."},
	{"refused", "development_build", "This program is a development build. Only a released witself starts, continues or discards an update. This command changed nothing. Run the same command with a released program."},
	{"refused", "platform_not_supported", "Only a witself program for Linux on amd64 can update an installation. This command changed nothing. Run the same command with a released witself for Linux on amd64, on the machine that holds the installation."},
	{"refused", "not_installed", "There is no installation at this root. This command changed nothing. Check the path given with --root. To make a new installation, run witself local install."},
	{"not_updated", "step_failed", "The update to v0.0.348 could not be completed and was taken back. v0.0.347 is still installed, with its own database. The cell is stopped. No unit is recorded, so the next login starts nothing. To start the cell now, run witself local start."},
	{"not_updated", "stopped", "The command was stopped, and the update to v0.0.348 was taken back. v0.0.347 is still installed, with its own database. The cell is stopped. No unit is recorded, so the next login starts nothing. To start the cell now, run witself local start."},
	{"not_updated", "discarded", "The interrupted update was discarded. v0.0.347 is still installed, with its own database. The cell is stopped. No unit is recorded, so the next login starts nothing. To start the cell now, run witself local start."},
	{"not_updated_not_ready", "step_failed", "The update to v0.0.348 could not be completed. v0.0.347 is still the selected release, with its own database. Taking the update back is not finished. The data is kept inside the installation's folder; do not delete journal/. Run witself local update apply without --set to finish this before you start the cell."},
	{"not_updated_not_ready", "stopped", "The command was stopped, and the update to v0.0.348 was given up. v0.0.347 is still the selected release, with its own database. Taking the update back is not finished. The data is kept inside the installation's folder; do not delete journal/. Run witself local update apply without --set to finish this before you start the cell."},
	{"not_updated_not_ready", "discarded", "The interrupted update was discarded. v0.0.347 is still the selected release, with its own database. Taking the update back is not finished. The data is kept inside the installation's folder; do not delete journal/. Run witself local update apply without --set to finish this before you start the cell."},
	{"held", "activation_pending", "The update to v0.0.348 stopped between its last two steps, and the cell stays closed. v0.0.347 and its own database are still the selected ones. The data is kept inside the installation's folder; do not delete journal/. To give the update up and keep v0.0.347, run this line with the path of this installation: witself local update discard --root=ABSOLUTE_PATH --operation=update_ponmlkjihgfedcba --confirm=discard-pending-update"},
	{"updated", "", "v0.0.348 is installed. The cell is stopped. No unit is recorded, so the next login starts nothing. To start the cell now, run witself local start."},
	{"updated_not_ready", "settlement_unfinished", "v0.0.348 is the selected release, with its new database. The last steps of the update are not finished. The data is kept inside the installation's folder; do not delete journal/. Run witself local update apply without --set to finish this before you start the cell."},
	{"updated_not_ready", "data_held", "v0.0.348 and its new database are the selected ones, but this command could not finish the update. The data is kept inside the installation's folder; do not delete journal/. Run witself local update apply without --set once more. If it says the same, keep the installation's folder as it is."},
	{"unfinished", "busy", "Another command or the service host is using this cell. It is not known whether an update is open or how far it came. Do not delete anything in the installation's folder, above all not journal/. If witself local start runs it in a terminal, press Ctrl-C there. If witself local start runs it without a terminal, have the program that started it end that host with a normal SIGTERM. Then run this command again."},
	{"unfinished", "lock_lost", "This command can no longer prove that it alone works on this installation. It is not known whether an update is open or how far it came. Do not delete anything in the installation's folder, above all not journal/. Run witself local update apply without --set once more. If it says the same, run witself local status."},
	{"unfinished", "records_not_readable", "This program cannot read a record of this installation. It is not known whether an update is open or how far it came. Do not delete anything in the installation's folder, above all not journal/. Run witself local update apply without --set with the witself program of v0.0.348."},
	{"unfinished", "process_alive", "A program of this cell could not be proved to have ended. It is not known whether an update is open or how far it came. Do not delete anything in the installation's folder, above all not journal/. Run witself local update apply without --set once more. If it says the same, run witself local status."},
	{"unfinished", "state_unclear", "The records of this installation do not fit together, or this command could not read all of them. It is not known whether an update is open or how far it came. Do not delete anything in the installation's folder, above all not journal/. Run witself local update apply without --set once more. If it says the same, run witself local status."},
}

// localUpdateTestValue has every text member set and the registration read.
func localUpdateTestValue(outcome, reason string) install.UpdateResult {
	return install.UpdateResult{
		Token: update.ResultToken(outcome), Reason: update.ResultReason(reason),
		InstallationID: liID, Operation: localUpdateTestPending,
		Installed: "v0.0.347", Target: "v0.0.348", Object: "journal/updates/x.json",
		Registration: install.RepairUnregistered, DesiredState: "running",
	}
}

// localUpdateTestForm is one accepted form of the command and its request.
type localUpdateTestForm struct {
	args []string
	want localUpdateRequest
}

type localUpdateTestForms struct {
	parent                     string
	start, continuing, discard localUpdateTestForm
}

func localUpdateTestSetup(t *testing.T) localUpdateTestForms {
	t.Helper()
	localUpdateTestBuild(t, "0.0.348")
	parent, root := lcaRoot(t)
	dir := filepath.Join(parent, "component set")
	rootArg := "--root=" + root
	return localUpdateTestForms{
		parent: parent,
		start: localUpdateTestForm{[]string{"apply", rootArg, "--set=" + dir},
			localUpdateRequest{operation: "apply", intent: "start", root: root, setDir: dir, releaseTag: "v0.0.348"}},
		continuing: localUpdateTestForm{[]string{"apply", rootArg},
			localUpdateRequest{operation: "apply", intent: "continue", root: root, releaseTag: "v0.0.348"}},
		discard: localUpdateTestForm{[]string{"discard", rootArg, "--operation=" + localUpdateTestID, "--confirm=discard-pending-update"},
			localUpdateRequest{operation: "discard", root: root, operationID: localUpdateTestID, confirm: "discard-pending-update", releaseTag: "v0.0.348"}},
	}
}

// localUpdateTestPrinted runs the command with an update that gives value. It
// checks what holds for every accepted run and returns the one line without its
// line feed, the exit code and the number of updates.
func localUpdateTestPrinted(t *testing.T, form localUpdateTestForm, value install.UpdateResult) (line string, code, calls int) {
	t.Helper()
	stdout, stderr, code := capturePlanCLI(t, func() int {
		return localUpdateCommand(form.args, localUpdateAnswer(func(got localUpdateRequest) install.UpdateResult {
			calls++
			localUpdateTestRequest(t, got, form.want)
			return value
		}, os.Stdout), os.Stderr)
	})
	if stderr != "" {
		t.Error("an accepted command wrote to stderr")
	}
	line, rest, ended := strings.Cut(stdout, "\n")
	if !ended || rest != "" {
		t.Error("the answer is not one line with one line feed")
	}
	if strings.Contains(line, "did not ask") {
		t.Error("the answer says that somebody was not asked")
	}
	// A Windows path has its backslashes doubled on the line.
	text := strings.ReplaceAll(line, `\\`, `\`)
	for _, typed := range []string{form.want.root, filepath.Join(filepath.Dir(form.want.root), "component set"), localUpdateTestID} {
		if strings.Contains(text, typed) {
			t.Error("the answer repeats a typed value")
		}
	}
	return line, code, calls
}

func localUpdateTestLine(t *testing.T, form localUpdateTestForm, value install.UpdateResult, wantLine string, wantCode int) string {
	t.Helper()
	line, code, calls := localUpdateTestPrinted(t, form, value)
	if calls != 1 {
		t.Errorf("update ran %d times, want once", calls)
	}
	if line != wantLine {
		t.Errorf("line = %s\nwant   %s", line, wantLine)
	}
	if code != wantCode {
		t.Errorf("exit = %d, want %d", code, wantCode)
	}
	return line
}

// localUpdateTestJSON writes the expected line for a value with both IDs.
func localUpdateTestJSON(operation, outcome, reason, message string) string {
	if reason != "" {
		reason = `"reason":"` + reason + `",`
	}
	return `{"operation":"` + operation + `","outcome":"` + outcome + `",` + reason + `"installation_id":"` + liID +
		`","update_operation":"update_ponmlkjihgfedcba","message":"` + message + `"}`
}

// The product of the 36 pairs, both verbs and both values of Success: 144 cases,
// and exactly the two in succeeds exit 0.
func TestLocalUpdateAnswerPairs(t *testing.T) {
	forms := localUpdateTestSetup(t)
	before := lcaTree(t, forms.parent)
	table := map[string]string{
		"refused": "already_installed target_not_newer nothing_pending nothing_to_discard operation_mismatch update_committed " +
			"release_pair_not_supported development_build set_not_accepted cell_never_started cell_differs history_missing " +
			"names_not_ours leftover_unexplained not_enough_space file_system_not_supported processes_not_visible busy stopped platform_not_supported not_installed",
		"not_updated":           "step_failed stopped discarded",
		"not_updated_not_ready": "step_failed stopped discarded",
		"held":                  "activation_pending",
		"updated_not_ready":     "settlement_unfinished data_held",
		"unfinished":            "busy lock_lost records_not_readable process_alive state_unclear",
	}
	want := map[[2]string]bool{{"updated", ""}: true}
	for outcome, reasons := range table {
		for _, reason := range strings.Fields(reasons) {
			want[[2]string{outcome, reason}] = true
		}
	}
	succeeds := map[string]bool{
		"updated//apply/true":                true,
		"not_updated/discarded/discard/true": true,
	}
	seen := map[[2]string]bool{}
	for _, row := range localUpdateTestMessages {
		seen[[2]string{row.outcome, row.reason}] = true
		t.Run(row.outcome+"_"+row.reason, func(t *testing.T) {
			for _, form := range []localUpdateTestForm{forms.start, forms.discard} {
				for _, success := range []bool{true, false} {
					name := form.want.operation + "/" + strconv.FormatBool(success)
					wantCode := 1
					if succeeds[row.outcome+"/"+row.reason+"/"+name] {
						wantCode = 0
					}
					t.Run(name, func(t *testing.T) {
						value := localUpdateTestValue(row.outcome, row.reason)
						value.Success = success
						line := localUpdateTestLine(t, form, value, localUpdateTestJSON("update_"+form.want.operation, row.outcome, row.reason, row.message), wantCode)
						localUpdateTestMembers(t, line)
					})
				}
			}
		})
	}
	if !maps.Equal(seen, want) || len(localUpdateTestMessages) != 36 || len(succeeds) != 2 {
		t.Errorf("%d rows for %d pairs, want one for each of the 36 of the closed table", len(localUpdateTestMessages), len(seen))
	}
	if !maps.Equal(before, lcaTree(t, forms.parent)) {
		t.Error("the answer changed the cell tree")
	}
}

// localUpdateTestMembers checks the form of a line whose value had every member.
func localUpdateTestMembers(t *testing.T, line string) {
	t.Helper()
	var got struct {
		Operation       *string `json:"operation"`
		Outcome         *string `json:"outcome"`
		Reason          *string `json:"reason"`
		InstallationID  *string `json:"installation_id"`
		UpdateOperation *string `json:"update_operation"`
		Message         *string `json:"message"`
	}
	decoder := json.NewDecoder(strings.NewReader(line))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&got); err != nil {
		t.Fatalf("the line does not have the closed form: %v", err)
	}
	if got.Operation == nil || got.Outcome == nil || got.InstallationID == nil || got.UpdateOperation == nil || got.Message == nil {
		t.Fatal("the line lacks a member")
	}
	if (got.Reason == nil) != (*got.Outcome == "updated") {
		t.Error("only updated stands without a reason")
	}
}

func TestLocalUpdateAnswerParts(t *testing.T) {
	forms := localUpdateTestSetup(t)
	const (
		unit     = "witself-cell-" + liID + ".service"
		unknown  = "It is not known whether an update is open or how far it came. Do not delete anything in the installation's folder, above all not journal/. "
		busy     = "Another command or the service host is using this cell. " + unknown
		ctrlC    = "If witself local start runs it in a terminal, press Ctrl-C there. If witself local start runs it without a terminal, have the program that started it end that host with a normal SIGTERM. "
		begin    = "No update was started. The installed release and its data are as before. "
		nameless = begin + "A name in journal/updates belongs to no update that this command knows, and it was not deleted. Keep the installation's folder as it is, and do not delete journal/."
		held     = "v0.0.348 and its new database are the selected ones, but this command could not finish the update. The data is kept inside the installation's folder; do not delete journal/. "
		noUnit   = "No unit is recorded, so the next login starts nothing. To start the cell now, run witself local start."
		differs  = begin + "The cell is not in a state from which an update can begin. Run witself local repair with the same --root. If it finds no fault, start the cell once, stop it, and run this command again."
	)
	registration := func(state install.RepairRegistration, desired string) func(*install.UpdateResult) {
		return func(r *install.UpdateResult) {
			r.Registration, r.DesiredState = state, desired
			if state == install.RepairRegistered {
				r.Unit = unit
			}
		}
	}
	hostRunning := func(state install.RepairRegistration) func(*install.UpdateResult) {
		return func(r *install.UpdateResult) {
			registration(state, "running")(r)
			r.HostRunning = true
		}
	}
	untagged := func(r *install.UpdateResult) { r.Installed, r.Target = "", "" }
	object := func(name string) func(*install.UpdateResult) {
		return func(r *install.UpdateResult) { r.Object = name }
	}
	long := strings.Repeat("a", 200)
	for _, tc := range []struct {
		name, outcome, reason string
		change                func(*install.UpdateResult)
		message               string
	}{
		{"start_recorded_running", "updated", "", registration(install.RepairRegistered, "running"),
			"v0.0.348 is installed. The cell is stopped. If the recorded unit is enabled, the cell starts at the next login. To start it now, run witself local register."},
		{"start_recorded_stopped", "updated", "", registration(install.RepairRegistered, "stopped"),
			"v0.0.348 is installed. The cell is stopped. The cell stays stopped: at the next login an enabled unit starts only the service host. To start the cell now, run witself local register."},
		{"start_no_unit", "updated", "", registration(install.RepairUnregistered, "running"),
			"v0.0.348 is installed. The cell is stopped. " + noUnit},
		{"start_unreadable", "updated", "", registration(install.RepairRegistrationUnreadable, ""),
			"v0.0.348 is installed. The cell is stopped. The registration record cannot be read, so no command is named here for starting the cell."},
		{"start_unread", "updated", "", registration("", ""),
			"v0.0.348 is installed. The cell is stopped. Start it with witself local start, or with witself local register if a unit is registered."},
		{"stop_recorded", "unfinished", "busy", registration(install.RepairRegistered, "running"),
			busy + ctrlC + "Only if the recorded unit runs this installation's host instead, run systemctl --user stop " + unit + ". Then run this command again."},
		{"stop_no_unit", "unfinished", "busy", registration(install.RepairUnregistered, "running"),
			busy + ctrlC + "Then run this command again."},
		{"stop_unreadable", "unfinished", "busy", registration(install.RepairRegistrationUnreadable, ""),
			busy + "The registration record cannot be read, so no unit is named here. " + ctrlC + "Then run this command again."},
		{"stop_unread", "unfinished", "busy", registration("", ""),
			busy + "Stop it or wait until it has ended, then run this command again."},
		{"host_refused_recorded", "refused", "busy", hostRunning(install.RepairRegistered),
			"No update was started. The installed release and its data are as before. A service host is running. If witself local start runs it in a terminal, press Ctrl-C there. If witself local start runs it without a terminal, have the program that started it end that host with a normal SIGTERM. Only if the recorded unit runs this installation's host instead, run systemctl --user stop witself-cell-" + liID + ".service. Then run this command again."},
		{"host_refused_no_unit", "refused", "busy", hostRunning(install.RepairUnregistered),
			"No update was started. The installed release and its data are as before. A service host is running. If witself local start runs it in a terminal, press Ctrl-C there. If witself local start runs it without a terminal, have the program that started it end that host with a normal SIGTERM. Then run this command again."},
		{"host_refused_unreadable", "refused", "busy", hostRunning(install.RepairRegistrationUnreadable),
			"No update was started. The installed release and its data are as before. A service host is running. The registration record cannot be read, so no unit is named here. If witself local start runs it in a terminal, press Ctrl-C there. If witself local start runs it without a terminal, have the program that started it end that host with a normal SIGTERM. Then run this command again."},
		{"host_refused_unread", "refused", "busy", hostRunning(""),
			"No update was started. The installed release and its data are as before. A service host is running. Stop it or wait until it has ended, then run this command again."},
		{"host_unfinished_recorded", "unfinished", "busy", hostRunning(install.RepairRegistered),
			"A service host is running. It is not known whether an update is open or how far it came. Do not delete anything in the installation's folder, above all not journal/. If witself local start runs it in a terminal, press Ctrl-C there. If witself local start runs it without a terminal, have the program that started it end that host with a normal SIGTERM. Only if the recorded unit runs this installation's host instead, run systemctl --user stop witself-cell-" + liID + ".service. Then run this command again."},
		{"host_unfinished_no_unit", "unfinished", "busy", hostRunning(install.RepairUnregistered),
			"A service host is running. It is not known whether an update is open or how far it came. Do not delete anything in the installation's folder, above all not journal/. If witself local start runs it in a terminal, press Ctrl-C there. If witself local start runs it without a terminal, have the program that started it end that host with a normal SIGTERM. Then run this command again."},
		{"host_unfinished_unreadable", "unfinished", "busy", hostRunning(install.RepairRegistrationUnreadable),
			"A service host is running. It is not known whether an update is open or how far it came. Do not delete anything in the installation's folder, above all not journal/. The registration record cannot be read, so no unit is named here. If witself local start runs it in a terminal, press Ctrl-C there. If witself local start runs it without a terminal, have the program that started it end that host with a normal SIGTERM. Then run this command again."},
		{"host_unfinished_unread", "unfinished", "busy", hostRunning(""),
			"A service host is running. It is not known whether an update is open or how far it came. Do not delete anything in the installation's folder, above all not journal/. Stop it or wait until it has ended, then run this command again."},
		{"host_lock_lost", "unfinished", "lock_lost", hostRunning(install.RepairUnregistered),
			"This command can no longer prove that it alone works on this installation. It is not known whether an update is open or how far it came. Do not delete anything in the installation's folder, above all not journal/. Run witself local update apply without --set once more. If it says the same, run witself local status."},
		{"untagged_updated", "updated", "", untagged,
			"The new release is installed. The cell is stopped. " + noUnit},
		{"untagged_not_updated_not_ready", "not_updated_not_ready", "step_failed", untagged,
			"The update to the new release could not be completed. The earlier release is still the selected release, with its own database. Taking the update back is not finished. The data is kept inside the installation's folder; do not delete journal/. Run witself local update apply without --set to finish this before you start the cell."},
		{"untagged_held", "held", "activation_pending", untagged,
			"The update to the new release stopped between its last two steps, and the cell stays closed. The earlier release and its own database are still the selected ones. The data is kept inside the installation's folder; do not delete journal/. To give the update up and keep the earlier release, run this line with the path of this installation: witself local update discard --root=ABSOLUTE_PATH --operation=update_ponmlkjihgfedcba --confirm=discard-pending-update"},
		{"untagged_already_installed", "refused", "already_installed", untagged,
			begin + "This release is already installed. Renew this program with witself update, then run witself local update apply with the component set of its new release."},
		{"untagged_records", "unfinished", "records_not_readable", untagged,
			"This program cannot read a record of this installation. " + unknown + "Renew this program with witself update, then run witself local update apply without --set."},
		{"tagged_records", "unfinished", "records_not_readable", nil,
			"This program cannot read a record of this installation. " + unknown + "Run witself local update apply without --set with the witself program of v0.0.348."},
		{"data_held_again", "updated_not_ready", "data_held", nil,
			held + "Run witself local update apply without --set once more. If it says the same, keep the installation's folder as it is."},
		{"data_held_no_space", "updated_not_ready", "data_held", func(r *install.UpdateResult) { r.NoSpace = true },
			held + "Free some space on its file system, then run witself local update apply without --set."},
		{"object", "refused", "leftover_unexplained", object("journal/updates/x.json"),
			begin + "journal/updates/x.json in the installation's folder belongs to no update that this command knows, and it was not deleted. Move only this one out of the installation's folder, then run this command again."},
		{"object_200_bytes", "refused", "leftover_unexplained", object(long),
			begin + long + " in the installation's folder belongs to no update that this command knows, and it was not deleted. Move only this one out of the installation's folder, then run this command again."},
		{"object_201_bytes", "refused", "leftover_unexplained", object(long + "a"), nameless},
		{"object_unread", "refused", "leftover_unexplained", object(""), nameless},
		{"object_line_feed", "refused", "leftover_unexplained", object("journal/updates/x\n.json"), nameless},
		{"object_blank", "refused", "leftover_unexplained", object("journal/updates/x .json"), nameless},
		{"checkpoint", "refused", "cell_differs", object("ckpt_abcdefghijklmnop"),
			begin + "The checkpoint ckpt_abcdefghijklmnop stands in the way. Either it is incomplete or in a form that this program cannot read, for example from another release, or it is the older of two, and an update begins with one checkpoint at most. " +
				"If you may still need it, first copy recovery/ckpt_abcdefghijklmnop from the installation's folder to a private place outside of it. Then delete it and run this command again. " +
				"To delete it, run this line with the path of this installation: witself local checkpoint delete --checkpoint-mode=cold-v1 --root=ABSOLUTE_PATH --checkpoint-id=ckpt_abcdefghijklmnop"},
		{"checkpoint_unread", "refused", "cell_differs", object(""), differs},
		{"checkpoint_folder", "refused", "cell_differs", object("recovery/ckpt_abcdefghijklmnop"), differs},
		{"checkpoint_line_feed", "refused", "cell_differs", object("ckpt_abcdefghijklmnop\n"), differs},
		{"checkpoint_long", "refused", "cell_differs", object("ckpt_abcdefghijklmnopq"), differs},
		{"checkpoint_digits", "refused", "cell_differs", object("ckpt_abcdefghijklmn01"), differs},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := localUpdateTestValue(tc.outcome, tc.reason)
			if tc.change != nil {
				tc.change(&value)
			}
			code := 1
			if value.Success = tc.outcome == "updated"; value.Success {
				code = 0
			}
			localUpdateTestLine(t, forms.continuing, value, localUpdateTestJSON("update_apply", tc.outcome, tc.reason, tc.message), code)
			if tc.reason == "cell_differs" && localUpdateCheckpoint(value.Object) != localCheckpointID.MatchString(value.Object) {
				t.Error("the update and the checkpoint command do not agree on the form of a checkpoint ID")
			}
		})
	}
}

func TestLocalUpdateAnswerAdditions(t *testing.T) {
	forms := localUpdateTestSetup(t)
	const (
		noUnit = "No unit is recorded, so the next login starts nothing. To start the cell now, run witself local start."
		unused = "The component set given with --set was not used, because the update to v0.0.348 was already open. When that one is finished, run this command again for the set. "
	)
	for _, tc := range []struct {
		name, outcome, reason      string
		stopped, setUnused, tagged bool
		message                    string
		code                       int
	}{
		{"stopped_updated", "updated", "", true, false, true,
			"v0.0.348 is installed. The cell is stopped. The command was stopped while it worked. " + noUnit, 0},
		{"stopped_by_reason", "not_updated", "stopped", true, false, true,
			"The command was stopped, and the update to v0.0.348 was taken back. v0.0.347 is still installed, with its own database. The cell is stopped. " + noUnit, 1},
		{"set_unused_updated", "updated", "", false, true, true,
			"v0.0.348 is installed. The cell is stopped. " + unused + noUnit, 0},
		{"set_unused_not_updated", "not_updated", "step_failed", false, true, true,
			"The update to v0.0.348 could not be completed and was taken back. v0.0.347 is still installed, with its own database. The cell is stopped. " + unused + noUnit, 1},
		{"set_unused_untagged", "updated", "", false, true, false,
			"The new release is installed. The cell is stopped. The component set given with --set was not used, because the update to the new release was already open. When that one is finished, run this command again for the set. " + noUnit, 0},
		{"both_held", "held", "activation_pending", true, true, true,
			"The update to v0.0.348 stopped between its last two steps, and the cell stays closed. v0.0.347 and its own database are still the selected ones. The data is kept inside the installation's folder; do not delete journal/. The command was stopped while it worked. " + unused + "To give the update up and keep v0.0.347, run this line with the path of this installation: witself local update discard --root=ABSOLUTE_PATH --operation=update_ponmlkjihgfedcba --confirm=discard-pending-update", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := localUpdateTestValue(tc.outcome, tc.reason)
			value.Success = tc.code == 0
			value.Stopped, value.SetUnused = tc.stopped, tc.setUnused
			if !tc.tagged {
				value.Target = ""
			}
			localUpdateTestLine(t, forms.start, value, localUpdateTestJSON("update_apply", tc.outcome, tc.reason, tc.message), tc.code)
		})
	}
}

// An answer that the table does not have, and a hold without the ID that its
// line needs, are closed before they are printed.
func TestLocalUpdateAnswerCloses(t *testing.T) {
	forms := localUpdateTestSetup(t)
	const message = "The records of this installation do not fit together, or this command could not read all of them. It is not known whether an update is open or how far it came. Do not delete anything in the installation's folder, above all not journal/. Run witself local update apply without --set once more. If it says the same, run witself local status."
	const bare = `{"operation":"update_apply","outcome":"unfinished","reason":"state_unclear","message":"` + message + `"}`
	full := localUpdateTestJSON("update_apply", "unfinished", "state_unclear", message)
	withoutID := localUpdateTestValue("held", "activation_pending")
	withoutID.Operation = ""
	for _, tc := range []struct {
		name  string
		value install.UpdateResult
		want  string
	}{
		{"updated_stopped", localUpdateTestValue("updated", "stopped"), full},
		{"held_lock_lost", localUpdateTestValue("held", "lock_lost"), full},
		{"refused_without_reason", localUpdateTestValue("refused", ""), full},
		{"foreign_words", localUpdateTestValue("private detail", "private detail"), full},
		{"zero", install.UpdateResult{}, bare},
		{"held_without_id", withoutID, strings.Replace(full, `"update_operation":"update_ponmlkjihgfedcba",`, "", 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name != "zero" {
				tc.value.Success = true
			}
			localUpdateTestLine(t, forms.continuing, tc.value, tc.want, 1)
		})
	}
}

// A person copies the end of the message and puts in the path.
func TestLocalUpdateAnswerDiscardLine(t *testing.T) {
	forms := localUpdateTestSetup(t)
	line, _, _ := localUpdateTestPrinted(t, forms.continuing, localUpdateTestValue("held", "activation_pending"))
	var got struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(line), &got); err != nil {
		t.Fatal(err)
	}
	words := strings.Fields(got.Message[strings.LastIndex(got.Message, ":")+1:])
	verb := slices.Index(words, "discard")
	if verb < 0 {
		t.Fatal("the printed line has no discard")
	}
	args := words[verb:]
	for i := range args {
		args[i] = strings.Replace(args[i], "ABSOLUTE_PATH", forms.discard.want.root, 1)
	}
	request, err := localUpdateParse(args)
	if err != nil {
		t.Fatal("the printed discard line is not accepted")
	}
	if request.root != forms.discard.want.root {
		t.Fatal("the printed discard line lost the root")
	}
	observed := update.DiscardOperation{ID: localUpdateTestPending, Generation: 2}
	if _, reason := update.ConsentToDiscard(request.operationID, request.confirm, observed); reason != update.DiscardConsentGranted {
		t.Fatal("the printed discard line was refused at consent")
	}
}

// The same for the line that deletes the checkpoint in the way.
func TestLocalUpdateAnswerDeleteLine(t *testing.T) {
	const id = "ckpt_abcdefghijklmnop"
	forms := localUpdateTestSetup(t)
	value := localUpdateTestValue("refused", "cell_differs")
	value.Object = id
	line, _, _ := localUpdateTestPrinted(t, forms.continuing, value)
	var got struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(line), &got); err != nil {
		t.Fatal(err)
	}
	words := strings.Fields(got.Message[strings.LastIndex(got.Message, ":")+1:])
	verb := slices.Index(words, "delete")
	if verb < 0 {
		t.Fatal("the printed line has no delete")
	}
	root := forms.continuing.want.root
	args := words[verb:]
	for i := range args {
		args[i] = strings.Replace(args[i], "ABSOLUTE_PATH", root, 1)
	}
	request, refusal := localCheckpointParse(args)
	if refusal != "" {
		t.Fatalf("the printed delete line is refused with %s", refusal)
	}
	if request.operation != "delete" || request.root != root || request.checkpointID != id {
		t.Fatal("the printed delete line lost its operation, its root or its checkpoint")
	}
}

// The pairs that a passive reading can give, with the whole message of each.
// A finished update has none, because its cell may run again.
func TestLocalUpdateStatusTexts(t *testing.T) {
	const (
		unknown = " It is not known whether an update is open or how far it came. Do not delete anything in the installation's folder, above all not journal/."
		kept    = " The data is kept inside the installation's folder; do not delete journal/."
		finish  = " Run witself local update apply without --set to finish this before you start the cell."
		open    = "v0.0.347 is still the selected release, with its own database. Taking the update back is not finished." + kept + finish
		older   = "The earlier release is still the selected release, with its own database. Taking the update back is not finished." + kept + finish
		unclear = "The records of this installation do not fit together, or this command could not read all of them." + unknown
		server  = " A private database server of this update is still running. Do not stop it by hand: discarding the update ends it."
		line    = ", run this line with the path of this installation: witself local update discard --root=ABSOLUTE_PATH --operation=update_ponmlkjihgfedcba --confirm=discard-pending-update"
		held    = "The update to v0.0.348 stopped between its last two steps, and the cell stays closed. v0.0.347 and its own database are still the selected ones." + kept
		bare    = "The update to the new release stopped between its last two steps, and the cell stays closed. The earlier release and its own database are still the selected ones." + kept
		unread  = "This program cannot read a record of this installation." + unknown
		renew   = " Renew this program with witself update, then run witself local update apply without --set."
	)
	for _, row := range []struct {
		outcome, reason  string
		record           string
		server           bool
		tagged, untagged string // The whole message with both tags and with none.
	}{
		{"unfinished", "busy", "", false,
			"Another command or the service host is using this cell." + unknown + " Stop it or wait until it has ended, then run this command again.",
			"Another command or the service host is using this cell." + unknown + " Stop it or wait until it has ended, then run this command again."},
		{"unfinished", "state_unclear", "", false, unclear, unclear},
		{"unfinished", "records_not_readable", "", false,
			unread + " Run witself local update apply without --set with the witself program of v0.0.348.", unread + renew},
		{"unfinished", "records_not_readable", "manifest.json", false,
			unread + " The record is manifest.json. Run witself local update apply without --set with the witself program of v0.0.348.",
			unread + " The record is manifest.json." + renew},
		{"held", "activation_pending", "", false,
			held + " To give the update up and keep v0.0.347" + line, bare + " To give the update up and keep the earlier release" + line},
		{"held", "activation_pending", "", true,
			held + server + " To give the update up and keep v0.0.347" + line, bare + server + " To give the update up and keep the earlier release" + line},
		{"updated", "", "", false, "", ""},
		{"updated_not_ready", "settlement_unfinished", "", false,
			"v0.0.348 is the selected release, with its new database. The last steps of the update are not finished." + kept + finish,
			"The new release is the selected release, with its new database. The last steps of the update are not finished." + kept + finish},
		{"not_updated", "step_failed", "", false, "", ""},
		{"not_updated", "discarded", "", false, "", ""},
		{"not_updated_not_ready", "step_failed", "", false,
			"The update to v0.0.348 could not be completed. " + open, "The update to the new release could not be completed. " + older},
		{"not_updated_not_ready", "discarded", "", false,
			"The interrupted update was discarded. " + open, "The interrupted update was discarded. " + older},
	} {
		name := row.outcome + "_" + row.reason
		if row.record != "" {
			name += "_record"
		}
		if row.server {
			name += "_server"
		}
		for tags, message := range map[string]string{"tagged": row.tagged, "untagged": row.untagged} {
			t.Run(name+"/"+tags, func(t *testing.T) {
				value := install.UpdateStatusResult{UpdateResult: install.UpdateResult{Token: update.ResultToken(row.outcome),
					Reason: update.ResultReason(row.reason), InstallationID: liID, Operation: localUpdateTestPending}, Record: row.record, Server: row.server}
				if tags == "tagged" {
					value.Installed, value.Target = "v0.0.347", "v0.0.348"
				}
				got := localUpdateStatusTexts(value)
				if want := (localStatusUpdate{localUpdateTestPending, row.outcome, row.reason, message}); got != want {
					t.Errorf("texts = %+v\nwant    %+v", got, want)
				}
				if strings.Contains(got.message, "The cell is stopped") || strings.Contains(got.message, "local status") {
					t.Error("the message speaks of a stopped cell or sends the person back to this command")
				}
			})
		}
	}
}

// Words that do not fit together, and a hold without its ID, close here as in
// the update command. No words stay none, whatever stands beside them.
func TestLocalUpdateStatusTextsClose(t *testing.T) {
	const unclear = "The records of this installation do not fit together, or this command could not read all of them. It is not known whether an update is open or how far it came. Do not delete anything in the installation's folder, above all not journal/."
	for _, tc := range []struct {
		name, outcome, reason, operation string
		want                             localStatusUpdate
	}{
		{"foreign_pair", "updated", "stopped", localUpdateTestPending, localStatusUpdate{localUpdateTestPending, "unfinished", "state_unclear", unclear}},
		{"foreign_words", "private detail", "private detail", localUpdateTestPending, localStatusUpdate{localUpdateTestPending, "unfinished", "state_unclear", unclear}},
		{"held_without_id", "held", "activation_pending", "", localStatusUpdate{"", "unfinished", "state_unclear", unclear}},
		{"no_words", "", "", localUpdateTestPending, localStatusUpdate{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := install.UpdateStatusResult{UpdateResult: localUpdateTestValue(tc.outcome, tc.reason)}
			value.Operation = tc.operation
			if got := localUpdateStatusTexts(value); got != tc.want {
				t.Errorf("texts = %+v\nwant    %+v", got, tc.want)
			}
		})
	}
}

// A hold with a running server still ends with the line that a person copies.
func TestLocalUpdateStatusDiscardLine(t *testing.T) {
	forms := localUpdateTestSetup(t)
	got := localUpdateStatusTexts(install.UpdateStatusResult{UpdateResult: localUpdateTestValue("held", "activation_pending"), Server: true})
	words := strings.Fields(got.message[strings.LastIndex(got.message, ":")+1:])
	if len(words) < 4 || !slices.Equal(words[:3], []string{"witself", "local", "update"}) {
		t.Fatalf("the message ends with %q, want the discard line", words)
	}
	args := words[3:]
	for i := range args {
		args[i] = strings.Replace(args[i], "ABSOLUTE_PATH", forms.discard.want.root, 1)
	}
	request, err := localUpdateParse(args)
	if err != nil || request.operation != "discard" || request.root != forms.discard.want.root {
		t.Fatal("the printed discard line is not accepted")
	}
	observed := update.DiscardOperation{ID: localUpdateTestPending, Generation: 2}
	if _, reason := update.ConsentToDiscard(request.operationID, request.confirm, observed); reason != update.DiscardConsentGranted {
		t.Fatal("the printed discard line was refused at consent")
	}
}

// Nothing stands at this root, so the closed answer of install has no words.
func TestLocalUpdateStatusWithoutInstallation(t *testing.T) {
	_, root := lcaRoot(t)
	if got := localUpdateStatus(t.Context(), root, liID, false); got != (localStatusUpdate{}) {
		t.Errorf("a root without an installation gave %+v", got)
	}
}

func TestLocalUpdateAnswerDevelopmentBuild(t *testing.T) {
	forms := localUpdateTestSetup(t)
	for _, tc := range []struct {
		name string
		form localUpdateTestForm
		// The success of the verb, which a development build must not reach.
		value install.UpdateResult
	}{
		{"start", forms.start, localUpdateTestValue("updated", "")},
		{"continue", forms.continuing, localUpdateTestValue("updated", "")},
		{"discard", forms.discard, localUpdateTestValue("not_updated", "discarded")},
	} {
		tc.value.Success = true
		t.Run(tc.name+"_development", func(t *testing.T) {
			localUpdateTestBuild(t, "dev")
			form := tc.form
			form.want.releaseTag = ""
			line, code, calls := localUpdateTestPrinted(t, form, tc.value)
			want := `{"operation":"update_` + form.want.operation + `","outcome":"refused","reason":"development_build","message":"This program is a development build. Only a released witself starts, continues or discards an update. This command changed nothing. Run the same command with a released program."}`
			if line != want || code != 1 || calls != 0 {
				t.Errorf("a development build gave exit %d after %d updates: %s", code, calls, line)
			}
		})
		t.Run(tc.name+"_release", func(t *testing.T) {
			if _, code, calls := localUpdateTestPrinted(t, tc.form, tc.value); code != 0 || calls != 1 {
				t.Errorf("a release gave exit %d after %d updates, want 0 after one", code, calls)
			}
		})
	}
}

func TestLocalUpdateAnswerUnwritten(t *testing.T) {
	forms := localUpdateTestSetup(t)
	value := localUpdateTestValue("updated", "")
	value.Success = true
	stdout, stderr, code := capturePlanCLI(t, func() int {
		return localUpdateCommand(forms.continuing.args, localUpdateAnswer(func(localUpdateRequest) install.UpdateResult { return value }, liFull{}), os.Stderr)
	})
	if code != 1 || stdout != "" || stderr != "" {
		t.Fatalf("an answer that could not be written gave exit %d, want 1 and no other output", code)
	}
}

const localUpdateTestSentence = "Finishing safely. Press Ctrl-C again to stop now; the update can be continued later.\n"

// localUpdateTestNotes stands for the signals and for stderr, and keeps the
// order of what happens. slow is how long stderr takes for one write.
type localUpdateTestNotes struct {
	mu     sync.Mutex
	notes  []string
	signal context.CancelFunc
	slow   time.Duration
}

func (n *localUpdateTestNotes) note(what string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.notes = append(n.notes, what)
}

func (n *localUpdateTestNotes) Write(data []byte) (int, error) {
	time.Sleep(n.slow)
	n.note(string(data))
	return len(data), nil
}

// signals gives a stop that ends the context, as signal.NotifyContext does.
func (n *localUpdateTestNotes) signals() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	n.signal = cancel
	return ctx, func() {
		n.note("stop")
		cancel()
	}
}

func (n *localUpdateTestNotes) expect(t *testing.T, want ...string) {
	t.Helper()
	n.mu.Lock()
	defer n.mu.Unlock()
	if !slices.Equal(n.notes, want) {
		t.Errorf("order = %q, want %q", n.notes, want)
	}
}

func TestLocalUpdateActionSignals(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "initial")
	value := localUpdateTestValue("updated", "")
	value.Success = true
	// Each row is one run. after is what update does before it returns value.
	act := func(t *testing.T, n *localUpdateTestNotes, stderr io.Writer, after func()) {
		t.Helper()
		calls := 0
		got := localUpdateAction(n.signals, func(context.Context, install.UpdateRequest) install.UpdateResult {
			calls++
			after()
			return value
		}, stderr)(localUpdateRequest{operation: "apply"})
		if got != value || calls != 1 {
			t.Errorf("%d updates gave %+v, want the value of one", calls, got)
		}
	}
	t.Run("first_signal", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			n := &localUpdateTestNotes{}
			act(t, n, n, func() {
				n.signal()
				synctest.Wait()
				n.note("return")
			})
			n.expect(t, "stop", localUpdateTestSentence, "return", "stop")
		})
	})
	t.Run("quiet", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			n := &localUpdateTestNotes{}
			act(t, n, n, func() { n.note("return") })
			synctest.Wait()
			n.expect(t, "return", "stop")
		})
	})
	t.Run("sentence_before_answer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			n := &localUpdateTestNotes{slow: time.Second}
			act(t, n, n, func() { n.signal() })
			n.expect(t, "stop", localUpdateTestSentence, "stop")
			// A writer that nobody waited for must end before the bubble does.
			time.Sleep(2 * n.slow)
		})
	})
	t.Run("failing_stderr", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			n := &localUpdateTestNotes{}
			act(t, n, liFull{}, func() {
				n.signal()
				synctest.Wait()
			})
			n.expect(t, "stop", "stop")
		})
	})
}

func TestLocalUpdateActionRuntime(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "initial")
	n := &localUpdateTestNotes{}
	seen := ""
	localUpdateAction(n.signals, func(context.Context, install.UpdateRequest) install.UpdateResult {
		seen = os.Getenv("WITSELF_RUNTIME")
		return install.UpdateResult{}
	}, n)(localUpdateRequest{operation: "apply"})
	if seen != "local" {
		t.Errorf("update ran with the runtime %q, want local", seen)
	}
}

func TestLocalUpdateActionRequests(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "initial")
	forms := localUpdateTestSetup(t)
	root := forms.start.want.root
	for _, tc := range []struct {
		name string
		args []string
		want install.UpdateRequest
	}{
		{"start", forms.start.args, install.UpdateRequest{Command: update.ResultApply, SetDir: filepath.Join(forms.parent, "component set")}},
		{"continue", forms.continuing.args, install.UpdateRequest{Command: update.ResultApply}},
		{"discard", forms.discard.args, install.UpdateRequest{Command: update.ResultDiscard, Operation: localUpdateTestID, Confirmation: "discard-pending-update"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := &localUpdateTestNotes{}
			var got install.UpdateRequest
			before := time.Now()
			localUpdateCommand(tc.args, localUpdateAnswer(localUpdateAction(n.signals, func(_ context.Context, r install.UpdateRequest) install.UpdateResult {
				got = r
				return install.UpdateResult{}
			}, n), io.Discard), n)
			after := time.Now()
			if now := got.Clock.Now; now.Before(before) || now.After(after) || now.Location() != time.UTC {
				t.Errorf("the clock says %v, want the time of this run in UTC", now)
			}
			// No key ID gets into the output of a failed row.
			if !slices.Equal(got.Roots, trust.ProductionRoots()) {
				t.Error("the roots are not the production roots")
			}
			got.Roots = nil
			tc.want.Root, tc.want.ReleaseTag = root, "v0.0.348"
			tc.want.Clock = trust.Clock{Now: got.Clock.Now, Trusted: true}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("request = %+v\nwant      %+v", got, tc.want)
			}
		})
	}
}

// TestLocalUpdateSignalHelperProcess is the child of the rows with real signals
// when its last argument is local-update-signal-helper. Its update says blocked,
// waits for its context and then works on until stdin ends, each for at most
// 20 s. An update that returned with the signal could be faster than the
// sentence, which is then rightly not written.
func TestLocalUpdateSignalHelperProcess(_ *testing.T) {
	if os.Args[len(os.Args)-1] != "local-update-signal-helper" {
		return
	}
	version.Version = "0.0.348"
	released := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		close(released)
	}()
	os.Exit(localUpdateMain([]string{"apply", "--root=" + filepath.Join(os.TempDir(), "no-cell")}, func(ctx context.Context, _ install.UpdateRequest) install.UpdateResult {
		_, _ = io.WriteString(os.Stderr, "blocked\n")
		select {
		case <-ctx.Done():
		case <-time.After(20 * time.Second):
			return install.UpdateResult{}
		}
		select {
		case <-released:
		case <-time.After(20 * time.Second):
		}
		return install.UpdateResult{Token: update.ResultUpdated, Success: true}
	}))
}

const localUpdateTestChildAnswer = `{"operation":"update_apply","outcome":"updated","message":"The new release is installed. The cell is stopped. Start it with witself local start, or with witself local register if a unit is registered."}` + "\n"

// localUpdateTestChild is the helper, whose update blocks. closes is the end
// of its stdout that this process holds, for a row that closes it.
type localUpdateTestChild struct {
	*exec.Cmd
	name           string // The signal of the row.
	release        io.Closer
	stdout         bytes.Buffer
	closes, stderr io.ReadCloser
	lines          *bufio.Reader
}

// localUpdateTestStart returns once the update blocks. The helper is killed
// after 30 s. Without closes its stdout is collected.
func localUpdateTestStart(t *testing.T, name string, closes bool) *localUpdateTestChild {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	c := &localUpdateTestChild{name: name}
	c.Cmd = exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLocalUpdateSignalHelperProcess$", "--", "local-update-signal-helper")
	// A coverage build writes its data on exit, here into the row's own directory.
	c.Env = []string{"WITSELF_HOME=" + t.TempDir(), "DSH_HOME=" + t.TempDir(), "GOCOVERDIR=" + t.TempDir()}
	release, inErr := c.StdinPipe()
	c.release = release
	var outErr, errErr error
	if closes {
		c.closes, outErr = c.StdoutPipe()
	} else {
		c.Stdout = &c.stdout
	}
	c.stderr, errErr = c.StderrPipe()
	if inErr != nil || outErr != nil || errErr != nil || lcsStart(c.Cmd, name) != nil {
		t.Fatal("cannot start the signal helper")
	}
	t.Cleanup(func() {
		_ = c.Process.Kill()
		_ = c.Wait()
	})
	c.lines = bufio.NewReader(c.stderr)
	if line, err := c.lines.ReadString('\n'); err != nil || line != "blocked\n" {
		t.Fatal("the signal helper did not block in its update")
	}
	return c
}

func (c *localUpdateTestChild) send(t *testing.T) {
	t.Helper()
	if lcsSend(c.Process, c.name) != nil {
		t.Fatal("cannot signal the signal helper")
	}
}

// sentence reads the one sentence, which stands there while the update works.
func (c *localUpdateTestChild) sentence(t *testing.T) {
	t.Helper()
	if line, err := c.lines.ReadString('\n'); err != nil || line != localUpdateTestSentence {
		t.Fatalf("stderr = %q, want the one sentence", line)
	}
}

// rest reads stderr to its end, which is the end of the helper, for at most
// ten seconds. With again it repeats the signal every 50 ms. The helper is not
// reaped while signals are sent, so its identifier cannot name another process.
func (c *localUpdateTestChild) rest(t *testing.T, again bool) string {
	t.Helper()
	ended := make(chan string, 1)
	go func() {
		rest, _ := io.ReadAll(c.lines)
		ended <- string(rest)
	}()
	for deadline := time.Now().Add(10 * time.Second); ; {
		select {
		case rest := <-ended:
			_ = c.Wait()
			return rest
		case <-time.After(50 * time.Millisecond):
			if time.Now().After(deadline) {
				t.Fatal("the signalled command did not end within its bound")
			}
			if again {
				_ = lcsSend(c.Process, c.name)
			}
		}
	}
}

// The first signal ends the context of the update, which then answers.
func TestLocalUpdateSignal(t *testing.T) {
	for _, name := range lcsNames {
		t.Run(name, func(t *testing.T) {
			child := localUpdateTestStart(t, name, false)
			child.send(t)
			child.sentence(t)
			_ = child.release.Close()
			if rest := child.rest(t, false); rest != "" || child.ProcessState.ExitCode() != 0 || child.stdout.String() != localUpdateTestChildAnswer {
				t.Errorf("the command gave %v, more stderr %q, stdout %q, want exit 0 and the answer", child.ProcessState, rest, &child.stdout)
			}
		})
	}
}

// A second signal ends the command while its update still works.
func TestLocalUpdateSecondSignal(t *testing.T) {
	for _, name := range lcsNames {
		t.Run(name, func(t *testing.T) {
			child := localUpdateTestStart(t, name, false)
			child.send(t)
			child.sentence(t)
			if rest := child.rest(t, true); rest != "" || child.stdout.Len() != 0 || !lcsEndedBy(child.ProcessState, name) {
				t.Errorf("the command gave %v, stderr %q, stdout %q, want only the end by that signal", child.ProcessState, rest, &child.stdout)
			}
		})
	}
}

// With 2>&1 | tee the same Ctrl-C ends the reader first.
func TestLocalUpdateBrokenPipe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("NOT RUN on Windows: a broken pipe raises no signal there")
	}
	t.Run("stderr", func(t *testing.T) {
		child := localUpdateTestStart(t, "terminate", false)
		if child.stderr.Close() != nil {
			t.Fatal("cannot close stderr")
		}
		child.send(t)
		// Nobody can see the sentence now, so its write gets a second. A command
		// that has not tried it by then passes too.
		time.Sleep(time.Second)
		_ = child.release.Close()
		_ = child.Wait() // At most until the helper is killed.
		if code := child.ProcessState.ExitCode(); code != 0 || child.stdout.String() != localUpdateTestChildAnswer {
			t.Errorf("the command gave %v, stdout %q, want exit 0 and the answer", child.ProcessState, &child.stdout)
		}
	})
	t.Run("stdout", func(t *testing.T) {
		child := localUpdateTestStart(t, "terminate", true)
		if child.closes.Close() != nil {
			t.Fatal("cannot close stdout")
		}
		child.send(t)
		child.sentence(t)
		_ = child.release.Close()
		if rest := child.rest(t, false); rest != "" || child.ProcessState.ExitCode() != 1 {
			t.Errorf("the command gave %v, more stderr %q, want exit 1", child.ProcessState, rest)
		}
	})
}

func TestLocalUpdateMainUsage(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "initial")
	for _, tc := range []struct {
		name string
		args []string
		code int
	}{
		{"help", []string{"--help"}, 0},
		{"missing_root", []string{"apply"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			stdout, stderr, code := capturePlanCLI(t, func() int {
				return localUpdateMain(tc.args, func(context.Context, install.UpdateRequest) install.UpdateResult {
					calls++
					return install.UpdateResult{}
				})
			})
			if code != tc.code || stdout != "" || stderr != localUpdateTestUsage || calls != 0 {
				t.Errorf("exit %d after %d updates, want %d, none and the usage on stderr", code, calls, tc.code)
			}
		})
	}
}

// The command with the real update of this system, at a root where nothing is.
func TestLocalUpdateMainInstall(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "initial")
	localUpdateTestBuild(t, "0.0.348")
	parent, _ := lcaRoot(t)
	rootArg := "--root=" + filepath.Join(parent, "absent")
	answer := `"outcome":"refused","reason":"platform_not_supported","message":"Only a witself program for Linux on amd64 can update an installation. This command changed nothing. Run the same command with a released witself for Linux on amd64, on the machine that holds the installation."}` + "\n"
	if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
		answer = `"outcome":"refused","reason":"not_installed","message":"There is no installation at this root. This command changed nothing. Check the path given with --root. To make a new installation, run witself local install."}` + "\n"
	}
	before := lcaTree(t, parent)
	for _, tc := range []struct {
		name, operation string
		args            []string
	}{
		{"start", "update_apply", []string{"apply", rootArg, "--set=" + filepath.Join(parent, "component set")}},
		{"continue", "update_apply", []string{"apply", rootArg}},
		{"discard", "update_discard", []string{"discard", rootArg, "--operation=" + localUpdateTestID, "--confirm=discard-pending-update"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, code := capturePlanCLI(t, func() int { return localUpdateMain(tc.args, install.Update) })
			if want := `{"operation":"` + tc.operation + `",` + answer; stdout != want {
				t.Errorf("line = %swant   %s", stdout, want)
			}
			if code != 1 || stderr != "" {
				t.Errorf("exit = %d, stderr = %q, want 1 and nothing", code, stderr)
			}
			if !maps.Equal(before, lcaTree(t, parent)) {
				t.Error("the update changed the folder beside the absent root")
			}
		})
	}
}

func TestLocalUpdateDispatcherRemainsUnknown(t *testing.T) {
	parent, root := lcaRoot(t)
	dir := filepath.Join(parent, "component set")
	before := lcaTree(t, parent)
	stdout, stderr, code := capturePlanCLI(t, func() int { return localCmd([]string{"unknown-local-verb"}) })
	if code != 2 || stdout != "" || stderr == "" {
		t.Fatal("unknown local verb must give usage on stderr and exit 2")
	}
	rootArg := "--root=" + root
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"bare", []string{"update"}},
		{"start", []string{"update", "apply", rootArg, "--set=" + dir}},
		{"continue", []string{"update", "apply", rootArg}},
		{"discard", []string{"update", "discard", rootArg, "--operation=" + localUpdateTestID, "--confirm=discard-pending-update"}},
		{"help", []string{"update", "--help"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gotOut, gotErr, gotCode := capturePlanCLI(t, func() int { return localCmd(tc.args) })
			if gotOut != stdout || gotErr != stderr || gotCode != code {
				t.Fatal("update route differs from the shipped unknown-verb response")
			}
		})
	}
	if !maps.Equal(before, lcaTree(t, parent)) {
		t.Fatal("update route changed the cell tree")
	}
}

func TestLocalUpdateHasNoReferencesOutsideItsFiles(t *testing.T) {
	const commandFile = "local_update_command.go"
	const testFile = "local_update_command_test.go"
	files := token.NewFileSet()
	product, err := parser.ParseFile(files, commandFile, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("package_names", func(t *testing.T) {
		check := func(ident *ast.Ident) {
			if !strings.HasPrefix(ident.Name, "localUpdate") {
				t.Errorf("%s has an unprefixed package name %s", files.Position(ident.Pos()), ident.Name)
			}
		}
		for _, decl := range product.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Recv == nil {
					check(decl.Name)
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						check(spec.Name)
					case *ast.ValueSpec:
						for _, name := range spec.Names {
							check(name)
						}
					}
				}
			}
		}
	})
	t.Run("imports", func(t *testing.T) {
		allowed := []string{
			"context", "encoding/json", "errors", "flag", "io", "os", "os/signal", "path/filepath", "slices", "strings", "syscall", "time",
			"github.com/witwave-ai/witself/internal/localcell/install",
			"github.com/witwave-ai/witself/internal/localcell/trust",
			"github.com/witwave-ai/witself/internal/localcell/update",
		}
		for _, imp := range product.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil || !slices.Contains(allowed, path) {
				t.Errorf("%s has an unexpected import", files.Position(imp.Pos()))
			}
		}
	})
	t.Run("foreign_references", func(t *testing.T) {
		entries, err := os.ReadDir(".")
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || name == commandFile || name == testFile {
				continue
			}
			file, err := parser.ParseFile(files, name, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			// Read every platform's files, including tests.
			ast.Inspect(file, func(node ast.Node) bool {
				if ident, ok := node.(*ast.Ident); ok && strings.HasPrefix(ident.Name, "localUpdate") {
					t.Errorf("%s references hidden update identifier %s", files.Position(ident.Pos()), ident.Name)
				}
				return true
			})
		}
	})
}
