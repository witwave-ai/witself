package operationinventory

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"runtime"
	"testing"
)

type censusRecording struct {
	fatal []string
	value any
}

func (r censusRecording) matches(want censusRecording) bool {
	return reflect.DeepEqual(r.fatal, want.fatal) && reflect.DeepEqual(r.value, want.value)
}

func expectRecordingsDiffer(t censusReporter, first, second censusRecording, message string) {
	if first.matches(second) {
		t.Fatalf("%s", message)
	}
}

func (*censusRecording) Helper() {}

func (r *censusRecording) Fatalf(format string, args ...any) {
	r.fatal = append(r.fatal, fmt.Sprintf(format, args...))
	runtime.Goexit()
}

func recordCensus(call func(censusReporter) any) censusRecording {
	done := make(chan censusRecording)
	go func() {
		var r censusRecording
		defer func() { done <- r }()
		r.value = call(&r)
	}()
	return <-done
}

func TestCensusHelpers(t *testing.T) {
	assert := func(name string, call func(censusReporter) any, value any, fatal ...string) {
		t.Run(name, func(t *testing.T) {
			got := recordCensus(call)
			if !got.matches(censusRecording{fatal: fatal, value: value}) {
				t.Fatalf("recorded helper result = %+v, want value %v and fatal texts %q", got, value, fatal)
			}
		})
	}
	check := func(name string, call func(censusReporter), fatal ...string) {
		assert(name, func(r censusReporter) any { call(r); return nil }, nil, fatal...)
	}
	if (censusRecording{fatal: []string{"wrong"}}).matches(censusRecording{}) || (censusRecording{value: "wrong"}).matches(censusRecording{}) {
		t.Fatal("reporter comparison accepted a wrong fatal text or return value")
	}
	lineRecording := func(data []byte, line string) censusRecording {
		return recordCensus(func(r censusReporter) any { return lineOf(r, data, line) })
	}
	check("recording_equal", func(r censusReporter) {
		expectRecordingsDiffer(r, censusRecording{}, censusRecording{}, "equal recordings matched")
	}, "equal recordings matched")
	lineData := []byte("one\ntwo")
	t.Run("recording_messages", func(t *testing.T) {
		expectRecordingsDiffer(t, lineRecording(lineData, "red"), lineRecording(lineData, "tan"), "different fatal messages matched")
	})
	t.Run("recording_values", func(t *testing.T) {
		expectRecordingsDiffer(t, lineRecording(lineData, "one"), lineRecording(lineData, "two"), "line one matched line two")
	})
	assert("first_ordinary_group", func(censusReporter) any {
		return firstOrdinaryGroup([]byte("# heading\r\n[owner-question U08]\r\n[Example]\r\n[Other]"))
	}, "[Example]")
	assert("last_line_ordinary_group", func(censusReporter) any {
		return firstOrdinaryGroup([]byte("[owner-question U08]\n[Example]"))
	}, "[Example]")
	failure := &Error{Kind: "m", message: "middle"}
	check("failure_matches", func(r censusReporter) { expectFailure(r, "check", "middle", failure) })
	check("failure_wrong_type", func(r censusReporter) { expectFailure(r, "check", "middle", errors.New("middle")) }, `check: got middle, want "middle"`)
	check("failure_text_before", func(r censusReporter) { expectFailure(r, "check", "ziddle", failure) }, `check: got middle, want "ziddle"`)
	check("failure_text_after", func(r censusReporter) { expectFailure(r, "check", "aiddle", failure) }, `check: got middle, want "aiddle"`)
	check("kind_matches_wrapped", func(r censusReporter) { expectKind(r, "check", "m", "outer: middle", fmt.Errorf("outer: %w", failure)) })
	check("kind_text_wrong", func(r censusReporter) { expectKind(r, "check", "m", "different", failure) }, `check: got middle, want "different"`)
	check("kind_before", func(r censusReporter) { expectKind(r, "check", "z", "middle", failure) }, `check: got error kind "m", want "z"`)
	check("kind_after", func(r censusReporter) { expectKind(r, "check", "a", "middle", failure) }, `check: got error kind "m", want "a"`)
	data := []byte("first\r\nsecond\r\nthird\rpart\n")
	assert("line_first", func(r censusReporter) any { return lineOf(r, data, "first") }, 1)
	assert("line_mixed_endings", func(r censusReporter) any { return lineOf(r, data, "third\rpart") }, 3)
	assert("line_after_crlf", func(r censusReporter) any { return lineOf(r, data, "second") }, 2)
	assert("line_absent", func(r censusReporter) any { return lineOf(r, data, "missing") }, nil, `fixture needs exactly one line "missing"`)
	assert("line_repeated", func(r censusReporter) any { return lineOf(r, []byte("twice\ntwice"), "twice") }, nil, `fixture needs exactly one line "twice"`)
	assert("edit_unique", func(r censusReporter) any { return string(editLine(r, data, "second", "new")) }, "first\nnew\nthird\rpart\n")
	assert("edit_absent", func(r censusReporter) any { return editLine(r, data, "missing", "new") }, nil, `fixture needs exactly one line "missing"`)
	data = []byte("one\ntwo")
	assert("edit_first", func(r censusReporter) any { return string(editLineAt(r, data, 1, "one", "new")) }, "new\ntwo")
	assert("edit_last", func(r censusReporter) any { return string(editLineAt(r, data, 2, "two", "new")) }, "one\nnew")
	assert("edit_below_range", func(r censusReporter) any { return editLineAt(r, data, 0, "one", "new") }, nil, `fixture needs "one" at line 0`)
	assert("edit_above_range", func(r censusReporter) any { return editLineAt(r, data, 3, "two", "new") }, nil, `fixture needs "two" at line 3`)
	assert("edit_text_before", func(r censusReporter) any { return editLineAt(r, data, 1, "owe", "new") }, nil, `fixture needs "owe" at line 1`)
	assert("edit_text_after", func(r censusReporter) any { return editLineAt(r, data, 2, "ten", "new") }, nil, `fixture needs "ten" at line 2`)

	sites := []Site{{File: "one.go", Line: 2}, {File: "two.go", Line: 3}}
	const key = "GET /example"
	input := httpInput{operations: []Operation{{Key: key, Sites: sites}}}
	assert("copy_present", func(r censusReporter) any {
		ops, i := copyOperation(r, input, key)
		ops[i].Sites[0].Line++
		return input.operations[0].Sites[0].Line
	}, 2)
	assert("copy_absent", func(r censusReporter) any { _, i := copyOperation(r, input, "GET /missing"); return i }, nil, `fixture registration missing for "GET /missing"`)
	input.operations = append([]Operation{{Key: "GET /single", Sites: sites[:1]}}, input.operations...)
	assert("select_double", func(censusReporter) any { return exampleKey(t, input, 2) }, key)
	const countText = `operation inventory: HTTP "GET /example" has 2 registration sites, http.classes says 3: one.go:2, two.go:3`
	check("site_count_matches", func(r censusReporter) { expectSiteCount(r, "count", key, sites, 3, &Error{message: countText}) })
	check("site_count_wrong", func(r censusReporter) { expectSiteCount(r, "count", key, sites, 3, failure) }, "count: got middle, want "+fmt.Sprintf("%q", countText))
	check("listener_matches", func(r censusReporter) {
		expectListenerConflict(r, errors.New(`route: conflicting listeners "api" and "health"`))
	})
	check("listener_wrong", func(r censusReporter) { expectListenerConflict(r, errors.New("middle")) }, "listener conflict: middle")
	check("listener_absent", func(r censusReporter) { expectListenerConflict(r, nil) }, "listener conflict: <nil>")

	clause := Clause{Family: "Example", Disposition: "proposed supported", Line: 4}
	bindings := map[string]binding{key: {clause: clause}, "GET /question": {question: "U08"}}
	ordinary, open := Classification{Key: key, Clause: clause}, Classification{Key: "GET /question", OwnerQuestion: "U08"}
	ordinaryOnly := map[string]binding{key: bindings[key]}
	openOnly := map[string]binding{open.Key: bindings[open.Key]}
	assert("bindings_match", func(r censusReporter) any {
		checkBindings(r, 2, []Classification{ordinary, open}, bindings)
		return bindings
	}, maps.Clone(bindings))
	check("bindings_empty", func(r censusReporter) { checkBindings(r, 0, nil, nil) }, "census classified 0 operations, want 0 and at least one")
	check("bindings_wrong_count", func(r censusReporter) { checkBindings(r, 2, []Classification{ordinary}, ordinaryOnly) }, "census classified 1 operations, want 2 and at least one")
	check("bindings_foreign_key", func(r censusReporter) {
		checkBindings(r, 2, []Classification{ordinary, {Key: "GET /foreign", OwnerQuestion: "U08"}}, bindings)
	}, `unexpected result key "GET /foreign"`)
	check("bindings_extra_foreign_key", func(r censusReporter) {
		checkBindings(r, 3, []Classification{ordinary, open, {Key: "GET /foreign"}}, bindings)
	}, `unexpected result key "GET /foreign"`)
	check("bindings_missing_key", func(r censusReporter) {
		_, got, want := literalPolicyBindings(r)
		checkBindings(r, 2, got[1:], want)
	}, `missing result key "GET /b"`)
	check("bindings_repeated_key", func(r censusReporter) {
		checkBindings(r, 3, []Classification{ordinary, open, ordinary}, bindings)
	}, `repeated result key "GET /example"`)
	check("bindings_literal_substitution", func(r censusReporter) {
		count, got, want := literalPolicyBindings(r)
		got[0] = got[1]
		checkBindings(r, count, got, want)
	}, `repeated result key "GET /a"`)
	check("bindings_wrong_family", func(r censusReporter) { checkBindings(r, 1, []Classification{{Key: key}}, bindings) },
		`bound policy clause or owner question for "GET /example": got {Family: Disposition: Line:0} and "", want {Family:Example Disposition:proposed supported Line:4} and ""`)
	check("bindings_wrong_disposition", func(r censusReporter) {
		changed := ordinary
		changed.Clause.Disposition = ""
		checkBindings(r, 2, []Classification{changed, open}, bindings)
	}, `bound policy clause or owner question for "GET /example": got {Family:Example Disposition: Line:4} and "", want {Family:Example Disposition:proposed supported Line:4} and ""`)
	check("bindings_wrong_line", func(r censusReporter) {
		changed := ordinary
		changed.Clause.Line++
		checkBindings(r, 2, []Classification{changed, open}, bindings)
	}, `bound policy clause or owner question for "GET /example": got {Family:Example Disposition:proposed supported Line:5} and "", want {Family:Example Disposition:proposed supported Line:4} and ""`)
	check("bindings_wrong_question", func(r censusReporter) { checkBindings(r, 1, []Classification{{Key: open.Key}}, bindings) },
		`bound policy clause or owner question for "GET /question": got {Family: Disposition: Line:0} and "", want {Family: Disposition: Line:0} and "U08"`)
	check("bindings_other_question", func(r censusReporter) {
		count, got, want := literalPolicyBindings(r)
		got[2].OwnerQuestion = "U09"
		checkBindings(r, count, got, want)
	}, `bound policy clause or owner question for "GET /q": got {Family: Disposition: Line:0} and "U09", want {Family: Disposition: Line:0} and "U08"`)
	check("bindings_extra_result", func(r censusReporter) {
		_, got, want := literalPolicyBindings(r)
		checkBindings(r, 2, got, want)
	}, "census classified 3 operations, want 2 and at least one")
	check("bindings_repeated_key_count", func(r censusReporter) {
		count, got, want := literalPolicyBindings(r)
		checkBindings(r, count, append(got, got[0]), want)
	}, `repeated result key "GET /b"`)
	check("bindings_foreign_key_count", func(r censusReporter) {
		count, got, want := literalPolicyBindings(r)
		checkBindings(r, count, append(got, Classification{Key: "GET /foreign"}), want)
	}, `unexpected result key "GET /foreign"`)
	check("bindings_missing_key_count", func(r censusReporter) {
		count, got, want := literalPolicyBindings(r)
		checkBindings(r, count, got[1:], want)
	}, `missing result key "GET /b"`)
	check("bindings_no_question", func(r censusReporter) { checkBindings(r, 1, []Classification{ordinary}, ordinaryOnly) },
		"fixture needs assignments bound to a policy clause and an owner question")
	check("bindings_no_family", func(r censusReporter) { checkBindings(r, 1, []Classification{open}, openOnly) },
		"fixture needs assignments bound to a policy clause and an owner question")
}

func TestClassRows(t *testing.T) {
	clause := Clause{Family: "Example", Disposition: "proposed supported", Line: 4}
	data := "\n# comment\n[Example]\nGET /example\t2\n \t\n# owner-question U08 — pending\n[owner-question U08]\nGET /question\n"
	got, rows := readClassRows([]byte(data), Policy{Clauses: []Clause{clause}})
	want := map[string]binding{"GET /example": {clause: clause}, "GET /question": {question: "U08"}}
	wantRows := []string{"GET /example\t2", "GET /question"}
	if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(rows, wantRows) {
		t.Fatalf("assignment rows = %+v in %q, want %+v in %q", got, rows, want, wantRows)
	}
}
