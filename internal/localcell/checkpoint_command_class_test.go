package localcell_test

import (
	"encoding/json"
	"go/scanner"
	"go/token"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The closed vocabulary of checkpointCommandClass: exit codes and durations as
// words, the receipt's outcomes, and the failure classes and reasons the
// released command lets into a receipt. A value outside its own list is printed
// as "other": the line can name a refusal, and can never carry a path, an
// identifier or any other value of the run.
//
// The CI result checker prints a class line only when every word of it is a
// string literal of this package's tests, and it keeps one vocabulary for all
// class lines of the package. Every word below is therefore one that another
// test of this package already holds as a literal: this file adds no word to
// that vocabulary, so no other class line can print anything it could not
// print before (TestCheckpointCommandClassAddsNoWord). That is why three
// classes the command gives for its arguments alone, before it touches a cell
// (arguments invalid, confirmation required, metadata unsupported), are not
// listed and print as "other".
var (
	checkpointCommandGeneral = strings.Fields("" +
		"exit took outcome class reason cleanup stderr " +
		"zero one two other none empty present unreadable complete incomplete " +
		"immediate short long longer")
	checkpointCommandOutcomes = strings.Fields("succeeded failed refused")
	checkpointCommandClasses  = strings.Fields("" +
		"local_cell_layout_refused local_cell_locked " +
		"local_checkpoint_command_disabled local_checkpoint_copy_failed " +
		"local_checkpoint_identity_mismatch local_checkpoint_incomplete " +
		"local_checkpoint_interrupted local_checkpoint_limit_reached " +
		"local_checkpoint_operation_failed local_checkpoint_source_unsupported " +
		"local_checkpoint_state_unsupported local_checkpoint_storage_insufficient " +
		"local_checkpoint_witness_mismatch local_maintenance_fence_active")
	checkpointCommandReasons = strings.Fields("" +
		"boundary_noncanonical boundary_not_private boundary_unreadable " +
		"descendant_refused tree_unreadable unknown_entries")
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
	// The bands follow the two budgets a call can run to: the command's own
	// default of 30s, and the 100s the native proof gives its selected calls.
	// "long" is a call that outlived the default; "longer" one that ran to the
	// proof's budget; "immediate" one that refused before it did any work.
	elapsed := "longer"
	switch {
	case took < 5*time.Second:
		elapsed = "immediate"
	case took < 30*time.Second:
		elapsed = "short"
	case took < 95*time.Second:
		elapsed = "long"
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
// for a failed, a succeeded, an empty and an unreadable receipt; a value
// outside the vocabulary never printed; and every possible line inside the
// shape and the length the CI result checker accepts for a class line.
func TestCheckpointCommandClassIsClosed(t *testing.T) {
	for _, row := range []struct {
		code      int
		took      time.Duration
		stdout    string
		stderrLen int
		want      string
	}{
		{1, 2 * time.Second, `{"operation":"create","outcome":"failed","failure":{"class":"local_checkpoint_storage_insufficient","cleanup_incomplete":false}}`, 0,
			"exit=one took=immediate outcome=failed class=local_checkpoint_storage_insufficient reason=none cleanup=complete stderr=empty"},
		{1, 62 * time.Second, `{"outcome":"failed","failure":{"class":"local_checkpoint_state_unsupported","reason":"unknown_entries","cleanup_incomplete":true}}`, 0,
			"exit=one took=long outcome=failed class=local_checkpoint_state_unsupported reason=unknown_entries cleanup=incomplete stderr=empty"},
		{0, 20 * time.Second, `{"outcome":"succeeded"}`, 0,
			"exit=zero took=short outcome=succeeded class=none reason=none cleanup=none stderr=empty"},
		{2, 0, ``, 9, "exit=two took=immediate outcome=none class=none reason=none cleanup=none stderr=present"},
		{-1, 3 * time.Minute, `not a receipt`, 0, "exit=other took=longer outcome=unreadable class=none reason=none cleanup=none stderr=empty"},
		// The bands' edges.
		{0, 5*time.Second - 1, `{"outcome":"succeeded"}`, 0, "exit=zero took=immediate outcome=succeeded class=none reason=none cleanup=none stderr=empty"},
		{0, 5 * time.Second, `{"outcome":"succeeded"}`, 0, "exit=zero took=short outcome=succeeded class=none reason=none cleanup=none stderr=empty"},
		{0, 30*time.Second - 1, `{"outcome":"succeeded"}`, 0, "exit=zero took=short outcome=succeeded class=none reason=none cleanup=none stderr=empty"},
		{0, 30 * time.Second, `{"outcome":"succeeded"}`, 0, "exit=zero took=long outcome=succeeded class=none reason=none cleanup=none stderr=empty"},
		{0, 95*time.Second - 1, `{"outcome":"succeeded"}`, 0, "exit=zero took=long outcome=succeeded class=none reason=none cleanup=none stderr=empty"},
		{0, 95 * time.Second, `{"outcome":"succeeded"}`, 0, "exit=zero took=longer outcome=succeeded class=none reason=none cleanup=none stderr=empty"},
		// A value the vocabulary does not hold is never printed, whatever it is.
		{1, 0, `{"outcome":"C:\\cell\\root","failure":{"class":"local_checkpoint_new_class","reason":"/home/someone","cleanup_incomplete":false}}`, 0,
			"exit=one took=immediate outcome=other class=other reason=other cleanup=complete stderr=empty"},
		// A class is never printed as a reason, nor a reason as a class.
		{1, 0, `{"outcome":"failed","failure":{"class":"unknown_entries","reason":"local_cell_locked","cleanup_incomplete":false}}`, 0,
			"exit=one took=immediate outcome=failed class=other reason=other cleanup=complete stderr=empty"},
	} {
		if got := checkpointCommandClass(row.code, row.took, []byte(row.stdout), row.stderrLen); got != row.want {
			t.Fatal("the released checkpoint command class line differs")
		}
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
				t.Fatal("the released checkpoint command class line is outside the checker shape")
			}
			for _, part := range strings.FieldsFunc(line, func(r rune) bool { return r == ' ' || r == '=' }) {
				if !slices.Contains(words, part) {
					t.Fatal("the released checkpoint command class line is not closed")
				}
			}
		}
	}
}

// checkpointCommandVocabulary collects, by the CI result checker's rule, the
// words that the string literals of the named test sources enrol in the
// package's class vocabulary: interpreted string literals of lower-case words,
// spaces, commas, equals signs, underscores and hyphens, at most 80 bytes.
func checkpointCommandVocabulary(t *testing.T, names []string) map[string]bool {
	t.Helper()
	literal, word := regexp.MustCompile(`^[a-z _=,-]{1,80}$`), regexp.MustCompile(`^[a-z][a-z_-]{0,39}$`)
	vocabulary := map[string]bool{}
	for _, name := range names {
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatal("cannot read the test sources of the package")
		}
		var s scanner.Scanner
		files := token.NewFileSet()
		s.Init(files.AddFile(name, files.Base(), len(source)), source, nil, 0)
		for {
			_, kind, text := s.Scan()
			if kind == token.EOF {
				break
			}
			if kind != token.STRING || !strings.HasPrefix(text, `"`) {
				continue
			}
			value, err := strconv.Unquote(text)
			if err != nil || !literal.MatchString(value) {
				continue
			}
			for _, part := range strings.FieldsFunc(value, func(r rune) bool { return r == ' ' || r == ',' || r == '=' }) {
				if word.MatchString(part) {
					vocabulary[part] = true
				}
			}
		}
	}
	return vocabulary
}

// TestCheckpointCommandClassAddsNoWord pins that this file widens nothing: every
// word its literals enrol in the checker's class vocabulary is enrolled by
// another test source of the package already, and every word of the diagnosis
// is among them. A new word here would become printable in every other class
// line of the package.
func TestCheckpointCommandClassAddsNoWord(t *testing.T) {
	const own = "checkpoint_command_class_test.go"
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal("cannot read the test sources of the package")
	}
	var others []string
	for _, entry := range entries {
		if name := entry.Name(); strings.HasSuffix(name, "_test.go") && name != own {
			others = append(others, name)
		}
	}
	known := checkpointCommandVocabulary(t, others)
	for part := range checkpointCommandVocabulary(t, []string{own}) {
		if !known[part] {
			t.Fatal("a literal of the released checkpoint command class is new to the package")
		}
	}
	for _, part := range slices.Concat(checkpointCommandGeneral, checkpointCommandOutcomes, checkpointCommandClasses, checkpointCommandReasons) {
		if !known[part] {
			t.Fatal("the released checkpoint command class line is not closed")
		}
	}
}
