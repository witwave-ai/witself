package localcell_test

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// The closed vocabulary of checkpointCommandClass: exit codes and durations as
// words, the receipt's outcomes, and the released command's failure classes and
// reasons. The CI result checker prints a class line only when every word of
// it is a string literal of this package's tests, so each word stands here as
// one. A value outside its list is printed as "other": the line can name a
// refusal, and can never carry a path, an identifier or any other value of the
// run.
var (
	checkpointCommandGeneral = strings.Fields("" +
		"exit took outcome class reason cleanup stderr " +
		"zero one two other none empty present unreadable complete incomplete " +
		"instant seconds minute longer")
	checkpointCommandOutcomes = strings.Fields("succeeded failed refused")
	checkpointCommandClasses  = strings.Fields("" +
		"local_cell_layout_refused local_cell_locked " +
		"local_checkpoint_arguments_invalid local_checkpoint_command_disabled " +
		"local_checkpoint_confirmation_required local_checkpoint_copy_failed " +
		"local_checkpoint_identity_mismatch local_checkpoint_incomplete " +
		"local_checkpoint_interrupted local_checkpoint_limit_reached " +
		"local_checkpoint_metadata_unsupported local_checkpoint_operation_failed " +
		"local_checkpoint_source_unsupported local_checkpoint_state_unsupported " +
		"local_checkpoint_storage_insufficient local_checkpoint_witness_mismatch " +
		"local_maintenance_fence_active local_migration_phase_required " +
		"local_principal_credentials_refused local_principal_layout_invalid " +
		"local_principal_provision_refused local_principal_repair_required " +
		"local_privileged_sessions_present local_reinstall_identity_mismatch " +
		"local_reinstall_state_unsupported local_reinstall_version_mismatch " +
		"local_runtime_login_owns_tables local_update_partial_state")
	checkpointCommandReasons = strings.Fields("" +
		"absent alias allocation_collision allocation_unproved allowance_invalid " +
		"boundary_noncanonical boundary_not_private boundary_refused " +
		"boundary_unreadable cancelled checkpoint_absent checkpoint_target " +
		"checkpoint_unverified descendant_refused drill_outstanding foreign_owner " +
		"identity_invalid journal_pending path_too_long remove_failed running " +
		"storage_exhausted storage_insufficient tree_unreadable unknown_entries " +
		"unknown_kind unsupported_fs")
)

// checkpointCommandWord returns value when it is one of the closed words of
// its own list, "none" when it is empty, and "other" for everything else.
func checkpointCommandWord(closed []string, value string) string {
	switch {
	case value == "":
		return "none"
	case slices.Contains(closed, value):
		return value
	}
	return "other"
}

// checkpointCommandClass names one call of the released command by closed words
// only: its exit code, how long it took, and its receipt's outcome, failure
// class and reason. It is printed when the exit code is not the expected one,
// so that a failure seen only on a hosted runner says which refusal it was.
func checkpointCommandClass(code int, took time.Duration, stdout []byte, stderrLen int) string {
	exit := map[int]string{0: "zero", 1: "one", 2: "two"}[code]
	if exit == "" {
		exit = "other"
	}
	// The command's own waits end near one minute; the bands tell a call that
	// refused at once from one that waited for something and gave up.
	elapsed := "longer"
	switch {
	case took < 5*time.Second:
		elapsed = "instant"
	case took < 50*time.Second:
		elapsed = "seconds"
	case took < 75*time.Second:
		elapsed = "minute"
	}
	var receipt struct {
		Outcome string
		Failure *struct {
			Class, Reason     string
			CleanupIncomplete bool `json:"cleanup_incomplete"`
		}
	}
	outcome, class, reason, cleanup := "unreadable", "none", "none", "none"
	if len(stdout) == 0 {
		outcome = "none"
	} else if json.Unmarshal(stdout, &receipt) == nil {
		outcome = checkpointCommandWord(checkpointCommandOutcomes, receipt.Outcome)
		if receipt.Failure != nil {
			class, reason, cleanup = checkpointCommandWord(checkpointCommandClasses, receipt.Failure.Class), checkpointCommandWord(checkpointCommandReasons, receipt.Failure.Reason), "complete"
			if receipt.Failure.CleanupIncomplete {
				cleanup = "incomplete"
			}
		}
	}
	errors := "empty"
	if stderrLen != 0 {
		errors = "present"
	}
	return "exit=" + exit + " took=" + elapsed + " outcome=" + outcome + " class=" + class + " reason=" + reason + " cleanup=" + cleanup + " stderr=" + errors
}

// TestCheckpointCommandClassIsClosed pins the diagnosis itself: exact lines
// for a failed, a succeeded and an unreadable receipt; a value outside the
// vocabulary never printed; and every possible line inside the shape and the
// length the CI result checker accepts for a class line.
func TestCheckpointCommandClassIsClosed(t *testing.T) {
	for _, row := range []struct {
		code      int
		took      time.Duration
		stdout    string
		stderrLen int
		want      string
	}{
		{1, 2 * time.Second, `{"operation":"create","outcome":"failed","failure":{"class":"local_checkpoint_storage_insufficient","cleanup_incomplete":false}}`, 0,
			"exit=one took=instant outcome=failed class=local_checkpoint_storage_insufficient reason=none cleanup=complete stderr=empty"},
		{1, 62 * time.Second, `{"outcome":"failed","failure":{"class":"local_checkpoint_state_unsupported","reason":"unknown_entries","cleanup_incomplete":true}}`, 0,
			"exit=one took=minute outcome=failed class=local_checkpoint_state_unsupported reason=unknown_entries cleanup=incomplete stderr=empty"},
		{0, 20 * time.Second, `{"outcome":"succeeded"}`, 0,
			"exit=zero took=seconds outcome=succeeded class=none reason=none cleanup=none stderr=empty"},
		{2, 0, ``, 9, "exit=two took=instant outcome=none class=none reason=none cleanup=none stderr=present"},
		{-1, 3 * time.Minute, `not a receipt`, 0, "exit=other took=longer outcome=unreadable class=none reason=none cleanup=none stderr=empty"},
		// A value the vocabulary does not hold is never printed, whatever it is.
		{1, 0, `{"outcome":"C:\\cell\\root","failure":{"class":"local_checkpoint_new_class","reason":"/home/someone","cleanup_incomplete":false}}`, 0,
			"exit=one took=instant outcome=other class=other reason=other cleanup=complete stderr=empty"},
	} {
		if got := checkpointCommandClass(row.code, row.took, []byte(row.stdout), row.stderrLen); got != row.want {
			t.Fatal("the released checkpoint command class line differs")
		}
	}
	// A class is never printed as a reason, nor a reason as a class.
	if got := checkpointCommandClass(1, 0, []byte(`{"outcome":"failed","failure":{"class":"running","reason":"local_cell_locked","cleanup_incomplete":false}}`), 0); got !=
		"exit=one took=instant outcome=failed class=other reason=other cleanup=complete stderr=empty" {
		t.Fatal("the released checkpoint command class line crossed its lists")
	}
	// The checker's rule for a class value: lower-case words joined by single
	// separators, at most 160 bytes. Every class with every reason must fit,
	// and every word of every line must be one of the literals above.
	shape := regexp.MustCompile(`^[a-z][a-z_-]*(?:[ ,=][a-z][a-z_-]*)*$`)
	words := slices.Concat(checkpointCommandGeneral, checkpointCommandOutcomes, checkpointCommandClasses, checkpointCommandReasons)
	for _, class := range checkpointCommandClasses {
		for _, reason := range checkpointCommandReasons {
			receipt := `{"outcome":"refused","failure":{"class":"` + class + `","reason":"` + reason + `","cleanup_incomplete":true}}`
			line := checkpointCommandClass(9, time.Hour, []byte(receipt), 1)
			if !shape.MatchString(line) || len(line) > 160 || !strings.Contains(line, " class="+class+" reason="+reason+" ") {
				t.Fatal("a released checkpoint command class line is outside the checker's shape")
			}
			for _, part := range strings.FieldsFunc(line, func(r rune) bool { return r == ' ' || r == '=' }) {
				if !slices.Contains(words, part) {
					t.Fatal("a released checkpoint command class line holds a word outside its vocabulary")
				}
			}
		}
	}
}
