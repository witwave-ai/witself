package localcell_test

import (
	"encoding/json"
	"go/scanner"
	"go/token"
	"os"
	"regexp"
	"slices"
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
// print before (TestCheckpointCommandClassAddsNoWord). Three of the command's
// classes are not literals of any other test here (arguments invalid,
// confirmation required, metadata unsupported); each is named by one short
// word that is (checkpointCommandClassWord). The short words are names only:
// as a value of a receipt each of them prints as "other", like any word that
// is not in the list of its field.
var (
	checkpointCommandGeneral = strings.Fields("" +
		"exit took outcome class reason cleanup stderr before after " +
		"zero one two other none empty present unreadable complete incomplete " +
		"immediate short long longer")
	checkpointCommandOutcomes = strings.Fields("succeeded failed refused")
	checkpointCommandStatuses = strings.Fields("listed unavailable busy unowned")
	checkpointCommandClasses  = strings.Fields("" +
		"local_cell_layout_refused local_cell_locked " +
		"local_checkpoint_command_disabled local_checkpoint_copy_failed " +
		"local_checkpoint_identity_mismatch local_checkpoint_incomplete " +
		"local_checkpoint_interrupted local_checkpoint_limit_reached " +
		"local_checkpoint_operation_failed local_checkpoint_source_unsupported " +
		"local_checkpoint_state_unsupported local_checkpoint_storage_insufficient " +
		"local_checkpoint_witness_mismatch local_maintenance_fence_active")
	checkpointCommandShort   = strings.Fields("arguments required metadata")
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

// checkpointCommandClassWord is checkpointCommandWord for a failure class. The
// three classes below are written as raw string literals on purpose: the
// checker enrols interpreted literals only, so their names stay out of its
// vocabulary and each prints as its short word.
func checkpointCommandClassWord(value string) string {
	switch value {
	case `local_checkpoint_arguments_invalid`:
		return "arguments"
	case `local_checkpoint_confirmation_required`:
		return "required"
	case `local_checkpoint_metadata_unsupported`:
		return "metadata"
	}
	return checkpointCommandWord(checkpointCommandClasses, value)
}

// checkpointCommandDiagnosed is the part of a receipt the diagnosis reads.
type checkpointCommandDiagnosed struct {
	Outcome       string
	Failure       *checkpointCommandFailure
	Before, After *struct {
		Status  string
		Failure *checkpointCommandFailure
	}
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
	var receipt checkpointCommandDiagnosed
	outcome, class, reason, cleanup := "unreadable", "none", "none", "none"
	if len(stdout) == 0 {
		outcome = "none"
	} else if json.Unmarshal(stdout, &receipt) == nil {
		outcome = checkpointCommandWord(checkpointCommandOutcomes, receipt.Outcome)
		if receipt.Failure != nil {
			class, reason, cleanup = checkpointCommandClassWord(receipt.Failure.Class), checkpointCommandWord(checkpointCommandReasons, receipt.Failure.Reason), "complete"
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

// checkpointCommandObservation names the receipt's two observations of the
// cell, before and after the operation, each by its status and its failure
// class: a create can succeed and still exit with a failure when the
// observation after it cannot be made, and then the receipt's own class is
// none.
func checkpointCommandObservation(stdout []byte) string {
	var receipt checkpointCommandDiagnosed
	if len(stdout) == 0 || json.Unmarshal(stdout, &receipt) != nil {
		return "before=none,none after=none,none"
	}
	observed := func(status string, failure *checkpointCommandFailure, present bool) string {
		if !present {
			return "none,none"
		}
		class := "none"
		if failure != nil {
			class = checkpointCommandClassWord(failure.Class)
		}
		return checkpointCommandWord(checkpointCommandStatuses, status) + "," + class
	}
	before, after := "none,none", "none,none"
	if receipt.Before != nil {
		before = observed(receipt.Before.Status, receipt.Before.Failure, true)
	}
	if receipt.After != nil {
		after = observed(receipt.After.Status, receipt.After.Failure, true)
	}
	return "before=" + before + " after=" + after
}

// TestCheckpointCommandClassIsClosed pins the diagnosis itself: exact lines
// for a failed, a succeeded, an empty and an unreadable receipt; every field
// accepting the words of its own list and no other; a value outside the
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
			"exit=one took=immediate outcome=failed class=local_checkpoint_storage_insufficient reason=none cleanup=complete stderr=empty"},
		{1, 62 * time.Second, `{"outcome":"failed","failure":{"class":"local_checkpoint_state_unsupported","reason":"unknown_entries","cleanup_incomplete":true}}`, 0,
			"exit=one took=long outcome=failed class=local_checkpoint_state_unsupported reason=unknown_entries cleanup=incomplete stderr=empty"},
		{0, 20 * time.Second, `{"outcome":"succeeded"}`, 0,
			"exit=zero took=short outcome=succeeded class=none reason=none cleanup=none stderr=empty"},
		// Nothing on stdout is "none"; anything that is not a receipt, however
		// short, is "unreadable"; one byte on stderr is "present".
		{2, 0, ``, 9, "exit=two took=immediate outcome=none class=none reason=none cleanup=none stderr=present"},
		{2, 0, ``, 1, "exit=two took=immediate outcome=none class=none reason=none cleanup=none stderr=present"},
		{-1, 3 * time.Minute, `not a receipt`, 0, "exit=other took=longer outcome=unreadable class=none reason=none cleanup=none stderr=empty"},
		{3, 0, `!`, 0, "exit=other took=immediate outcome=unreadable class=none reason=none cleanup=none stderr=empty"},
		{0, 0, ` `, 0, "exit=zero took=immediate outcome=unreadable class=none reason=none cleanup=none stderr=empty"},
		// A receipt is one JSON value of the expected shape or it is unreadable
		// as a whole: nothing is taken from a part that decoded.
		{0, 0, `{"outcome":"failed","failure":7}`, 0, "exit=zero took=immediate outcome=unreadable class=none reason=none cleanup=none stderr=empty"},
		{0, 0, `{"outcome":"refused"} {}`, 0, "exit=zero took=immediate outcome=unreadable class=none reason=none cleanup=none stderr=empty"},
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
		// The three classes named by a short word.
		{2, 0, `{"outcome":"refused","failure":{"class":"local_checkpoint_arguments_invalid","cleanup_incomplete":false}}`, 0,
			"exit=two took=immediate outcome=refused class=arguments reason=none cleanup=complete stderr=empty"},
		{2, 0, `{"outcome":"refused","failure":{"class":"local_checkpoint_confirmation_required","cleanup_incomplete":false}}`, 0,
			"exit=two took=immediate outcome=refused class=required reason=none cleanup=complete stderr=empty"},
		{1, 0, `{"outcome":"refused","failure":{"class":"local_checkpoint_metadata_unsupported","cleanup_incomplete":false}}`, 0,
			"exit=one took=immediate outcome=refused class=metadata reason=none cleanup=complete stderr=empty"},
		// A word is its exact bytes: another case or a space around it is another value.
		{2, 0, `{"outcome":"refused","failure":{"class":"LOCAL_CHECKPOINT_ARGUMENTS_INVALID","cleanup_incomplete":false}}`, 0,
			"exit=two took=immediate outcome=refused class=other reason=none cleanup=complete stderr=empty"},
		{2, 0, `{"outcome":"refused","failure":{"class":" local_checkpoint_arguments_invalid ","cleanup_incomplete":false}}`, 0,
			"exit=two took=immediate outcome=refused class=other reason=none cleanup=complete stderr=empty"},
	} {
		if got := checkpointCommandClass(row.code, row.took, []byte(row.stdout), row.stderrLen); got != row.want {
			t.Fatal("the released checkpoint command class line differs")
		}
	}
	for _, row := range []struct{ stdout, want string }{
		{``, "before=none,none after=none,none"},
		{`not a receipt`, "before=none,none after=none,none"},
		{`{"outcome":"succeeded","before":{"status":"listed"},"after":{"status":"listed"}}`, "before=listed,none after=listed,none"},
		// Only one of the two observations present.
		{`{"outcome":"succeeded","after":{"status":"listed"}}`, "before=none,none after=listed,none"},
		{`{"outcome":"refused","failure":{"class":"local_cell_locked","cleanup_incomplete":false},"before":{"status":"unavailable","failure":{"class":"local_cell_locked","cleanup_incomplete":false}}}`,
			"before=unavailable,local_cell_locked after=none,none"},
		// An observation's failure is its own, with or without a status, and
		// the receipt's failure is not an observation's.
		{`{"before":{"status":"listed","failure":{"class":"local_cell_locked","cleanup_incomplete":false}}}`, "before=listed,local_cell_locked after=none,none"},
		{`{"before":{"failure":{"class":"local_cell_locked","cleanup_incomplete":false}}}`, "before=none,local_cell_locked after=none,none"},
		{`{"after":{"failure":{"class":"local_cell_locked","cleanup_incomplete":false}}}`, "before=none,none after=none,local_cell_locked"},
		{`{"failure":{"class":"local_checkpoint_copy_failed","cleanup_incomplete":false},"before":{"status":"listed"},"after":{"status":"busy"}}`, "before=listed,none after=busy,none"},
		// One JSON value of the expected shape, or nothing of it.
		{`{"before":{"status":"listed"},"after":7}`, "before=none,none after=none,none"},
		{`{"outcome":"refused","before":{"status":"listed"}} {}`, "before=none,none after=none,none"},
		// A create that succeeded and whose observation afterwards failed.
		{`{"outcome":"succeeded","before":{"status":"listed"},"after":{"status":"unavailable","failure":{"class":"local_checkpoint_metadata_unsupported","cleanup_incomplete":false}}}`,
			"before=listed,none after=unavailable,metadata"},
		{`{"outcome":"failed","before":{"status":"listed"},"after":{"status":"busy"}}`, "before=listed,none after=busy,none"},
		{`{"outcome":"failed","before":{"status":"unowned"},"after":{"status":"C:\\\\cell","failure":{"class":"/home/someone","cleanup_incomplete":false}}}`, "before=unowned,none after=other,other"},
	} {
		if got := checkpointCommandObservation([]byte(row.stdout)); got != row.want {
			t.Fatal("the released checkpoint observation class line differs")
		}
	}
	// The lists are written out a second time here on purpose: a word dropped
	// from one above, added to it or moved to another fails. The command gives
	// three outcomes, four statuses, seventeen classes (three of them by their
	// short word) and six reasons.
	outcomes := strings.Fields("succeeded failed refused")
	statuses := strings.Fields("listed unavailable busy unowned")
	classes := strings.Fields("" +
		"local_cell_layout_refused local_cell_locked " +
		"local_checkpoint_command_disabled local_checkpoint_copy_failed " +
		"local_checkpoint_identity_mismatch local_checkpoint_incomplete " +
		"local_checkpoint_interrupted local_checkpoint_limit_reached " +
		"local_checkpoint_operation_failed local_checkpoint_source_unsupported " +
		"local_checkpoint_state_unsupported local_checkpoint_storage_insufficient " +
		"local_checkpoint_witness_mismatch local_maintenance_fence_active")
	reasons := strings.Fields("" +
		"boundary_noncanonical boundary_not_private boundary_unreadable " +
		"descendant_refused tree_unreadable unknown_entries")
	if !slices.Equal(outcomes, checkpointCommandOutcomes) || !slices.Equal(statuses, checkpointCommandStatuses) ||
		!slices.Equal(classes, checkpointCommandClasses) || !slices.Equal(reasons, checkpointCommandReasons) ||
		!slices.Equal(strings.Fields("arguments required metadata"), checkpointCommandShort) {
		t.Fatal("the released checkpoint command class list differs")
	}
	// Each field accepts the words of its own list and no other: every word
	// of every list, the general words, the short class words and the empty
	// value are given to every field at once.
	expect := func(own []string, value string) string {
		switch {
		case value == "":
			return "none"
		case slices.Contains(own, value):
			return value
		}
		return "other"
	}
	// Each word is also given in upper case and with a space on each side:
	// a word is its exact bytes, so both are values outside every list.
	for _, word := range slices.Concat(outcomes, statuses, classes, reasons, checkpointCommandGeneral, checkpointCommandShort, []string{""}) {
		for _, value := range []string{word, strings.ToUpper(word), " " + word + " "} {
			failure := `"failure":{"class":"` + value + `","reason":"` + value + `","cleanup_incomplete":false}`
			receipt := `{"outcome":"` + value + `",` + failure + `,"before":{"status":"` + value + `",` + failure + `},"after":{"status":"` + value + `",` + failure + `}}`
			line := "exit=one took=immediate outcome=" + expect(outcomes, value) + " class=" + expect(classes, value) + " reason=" + expect(reasons, value) + " cleanup=complete stderr=empty"
			if got := checkpointCommandClass(1, 0, []byte(receipt), 0); got != line {
				t.Fatal("a field of the released checkpoint command class line took a word of another list")
			}
			observed := expect(statuses, value) + "," + expect(classes, value)
			if got := checkpointCommandObservation([]byte(receipt)); got != "before="+observed+" after="+observed {
				t.Fatal("a field of the released checkpoint observation class line took a word of another list")
			}
		}
	}
	// The checker's rule for a class value: lower-case words joined by single
	// separators, at most 160 bytes. Every class with every reason must fit,
	// and every word of every line must be one of the literals above.
	shape := regexp.MustCompile(`^[a-z][a-z_-]*(?:[ ,=][a-z][a-z_-]*)*$`)
	words := slices.Concat(checkpointCommandGeneral, outcomes, statuses, classes, checkpointCommandShort, reasons)
	closed := func(line string) bool {
		for _, part := range strings.FieldsFunc(line, func(r rune) bool { return r == ' ' || r == '=' || r == ',' }) {
			if !slices.Contains(words, part) {
				return false
			}
		}
		return shape.MatchString(line) && len(line) <= 160
	}
	named := append(slices.Clone(classes), `local_checkpoint_arguments_invalid`, `local_checkpoint_confirmation_required`, `local_checkpoint_metadata_unsupported`)
	for _, class := range named {
		for _, reason := range reasons {
			receipt := `{"outcome":"refused","failure":{"class":"` + class + `","reason":"` + reason + `","cleanup_incomplete":true}}`
			if line := checkpointCommandClass(9, time.Hour, []byte(receipt), 1); !closed(line) || strings.Contains(line, " class=other ") || !strings.Contains(line, " reason="+reason+" ") {
				t.Fatal("the released checkpoint command class line is outside the checker shape")
			}
		}
		for _, status := range statuses {
			receipt := `{"before":{"status":"` + status + `","failure":{"class":"` + class + `","cleanup_incomplete":true}},"after":{"status":"` + status + `","failure":{"class":"` + class + `","cleanup_incomplete":true}}}`
			if line := checkpointCommandObservation([]byte(receipt)); !closed(line) || strings.Contains(line, "other") || strings.Count(line, status+",") != 2 {
				t.Fatal("the released checkpoint observation class line is outside the checker shape")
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
			// The checker reads a literal with JSON.parse: an escape that only
			// Go knows (a hex or octal byte, a long code point) enrols nothing.
			var value string
			if json.Unmarshal([]byte(text), &value) != nil || !literal.MatchString(value) {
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
		if name := entry.Name(); strings.HasSuffix(name, "_test.go") && name != own && !entry.IsDir() {
			others = append(others, name)
		}
	}
	known := checkpointCommandVocabulary(t, others)
	for part := range checkpointCommandVocabulary(t, []string{own}) {
		if !known[part] {
			t.Fatal("a literal of the released checkpoint command class is new to the package")
		}
	}
	for _, part := range slices.Concat(checkpointCommandGeneral, checkpointCommandOutcomes, checkpointCommandStatuses, checkpointCommandClasses, checkpointCommandShort, checkpointCommandReasons) {
		if !known[part] {
			t.Fatal("the released checkpoint command class line is not closed")
		}
	}
}

// TestCheckpointCommandVocabularyRule pins the collector against the checker's
// rule on a source written for it: what enrols a word and what does not.
func TestCheckpointCommandVocabularyRule(t *testing.T) {
	// The words of this fixture stand in a raw literal, so they are not
	// literals of this file for the checker.
	source := "package fixture\n" +
		"// \"commented\" is not a literal\n" +
		"var _ = []string{\"plain\", \"two words\", \"key=value,more\", \"with-hyphen and_underscore\",\n" +
		"\t\"\\u0075nicode_escape\", \"\\x68ex_escape\", \"\\150ctal_escape\", \"Upper\", \"digit9\", \"tab\\there\",\n" +
		"\t\"" + strings.Repeat("a", 40) + "\", \"" + strings.Repeat("b", 41) + "\", \"" + strings.Repeat("c ", 40) + "\", \"" + strings.Repeat("d ", 40) + "d\",\n" +
		"\t`raw_literal`, \"-leading\", \"_leading\", \"\",\n" +
		"\t\"A alpha_upper\", \"9 alpha_digit\", \"\\t alpha_tab\", \". alpha_period\", \"\\u0065" + strings.Repeat(" ", 79) + "\"}\n" +
		"var _ = 'r'\n"
	name := t.TempDir() + "/fixture_test.go"
	if os.WriteFile(name, []byte(source), 0o600) != nil {
		t.Fatal("cannot read the test sources of the package")
	}
	var got []string
	for part := range checkpointCommandVocabulary(t, []string{name}) {
		got = append(got, part)
	}
	slices.Sort(got)
	// Raw literals again: the expected words must not become literals of this file.
	want := []string{strings.Repeat(`a`, 40), `and_underscore`, `c`, `e`, `key`, `more`, `plain`, `two`, `unicode_escape`, `value`, `with-hyphen`, `words`}
	if !slices.Equal(got, want) {
		t.Fatal("the class vocabulary differs from the checker rule")
	}
}
