package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

func parityEvent(action, name, output string) Event {
	return Event{Action: action, Test: name, Output: output, Package: "example.org/unit"}
}

func parityJSON(events ...Event) []byte {
	var stream bytes.Buffer
	encoder := json.NewEncoder(&stream)
	for _, event := range events {
		if err := encoder.Encode(event); err != nil {
			panic(err)
		}
	}
	return stream.Bytes()
}

func parityJSONResult(action string, events ...Event) []byte {
	return parityJSON(append(events, parityEvent(action, "", ""))...)
}

func parityTestRun(first, second string) []byte {
	return parityJSONResult("pass",
		parityEvent("run", first, ""),
		parityEvent("pass", first, ""),
		parityEvent("run", second, ""),
		parityEvent("pass", second, ""),
	)
}

func paritySubtestRun(name, status string) []byte {
	return parityJSONResult(status,
		parityEvent("run", "TestA", ""),
		parityEvent("run", name, ""),
		parityEvent(status, name, ""),
		parityEvent(status, "TestA", ""),
	)
}

func paritySkipRun(diagnostics []string, reason string) []byte {
	events := []Event{parityEvent("run", "TestA", "")}
	for _, diagnostic := range diagnostics {
		events = append(events, parityEvent("output", "TestA", "    parity_test.go:41: "+diagnostic+"\n"))
	}
	events = append(events,
		parityEvent("output", "TestA", "    parity_test.go:42: "+reason+"\n"),
		Event{Action: "output", Test: "TestA", Output: "--- SKIP: TestA (0.00s)\n", Package: "example.org/unit", OutputType: "frame"},
		parityEvent("skip", "TestA", ""),
	)
	return parityJSONResult("pass", events...)
}

func parityDiagnosticRun(chunks ...string) []byte {
	events := []Event{parityEvent("run", "TestA", "")}
	for _, chunk := range chunks {
		events = append(events, parityEvent("output", "TestA", chunk))
	}
	return parityJSONResult("pass", append(events, parityEvent("pass", "TestA", ""))...)
}

func assertParityError(t *testing.T, err error, want string) {
	t.Helper()
	got := ""
	if err != nil {
		got = err.Error()
	}
	if got != want {
		t.Fatalf("compare error = %q, want %q", got, want)
	}
}

func TestCompareEvents(t *testing.T) {
	a := paritySubtestRun("TestA/x", "pass")
	topOnly := parityDiagnosticRun()
	beforeSkip := []string{"NOT RUN first", "NOT RUN second"}
	skipped := paritySkipRun(beforeSkip, "terminal reason")
	start, child := parityEvent("run", "TestA", ""), parityEvent("run", "TestA/x", "")
	failTop, passChild := parityEvent("fail", "TestA", ""), parityEvent("pass", "TestA/x", "")
	lostTopStart := parityJSONResult("pass", start, parityEvent("pass", "TestA", ""), parityEvent("pass", "TestB", ""))
	longDiagnostic := "NOT RUN " + strings.Repeat("x", 1100)
	tests := []struct {
		name  string
		a, b  []byte
		error string
	}{
		{"equal", a, a, ""},
		{"renamed subtest", a, paritySubtestRun("TestA/private display text", "pass"), "store-runner: compare: only in A: a subtest of TestA (event 2); only in B: a subtest of TestA (event 2)"},
		{"name only in A", a, topOnly, "store-runner: compare: only in A: a subtest of TestA (event 2)"},
		{"name only in B", topOnly, a, "store-runner: compare: only in B: a subtest of TestA (event 2)"},
		{"changed status", a, paritySubtestRun("TestA/x", "fail"), "store-runner: compare: status differs: TestA pass→fail"},
		{"changed child status", parityJSONResult("fail", start, child, passChild, failTop), parityJSONResult("fail", start, child, parityEvent("fail", "TestA/x", ""), failTop), "store-runner: compare: status differs: a subtest of TestA (event 2) pass→fail"},
		{"missing terminal status", parityJSONResult("fail", start), parityJSONResult("fail", start, failTop), "store-runner: compare: invalid event stream A"},
		{"missing child result", a, parityJSONResult("fail", start, child, failTop), "store-runner: compare: invalid event stream B"},
		{"missing child start", a, parityJSONResult("fail", start, passChild, failTop), "store-runner: compare: invalid event stream B"},
		{"duplicate child start", a, parityJSONResult("fail", start, child, child, passChild, failTop), "store-runner: compare: invalid event stream B"},
		{"missing top-level owner", a, parityJSONResult("pass", child, passChild), "store-runner: compare: invalid event stream B"},
		{"moved top-level start", parityTestRun("TestA", "TestB"), parityTestRun("TestB", "TestA"), "store-runner: compare: order differs at 1"},
		{"lost top-level start", lostTopStart, parityTestRun("TestA", "TestB"), "store-runner: compare: invalid event stream A"},
		{"changed terminal skip text", skipped, paritySkipRun(beforeSkip, "changed reason"), "store-runner: compare: skip text differs: TestA"},
		{"changed NOT RUN content", skipped, paritySkipRun([]string{"NOT RUN first", "NOT RUN other"}, "terminal reason"), "store-runner: compare: NOT RUN diagnostics differ: TestA"},
		{"changed NOT RUN order", skipped, paritySkipRun([]string{"NOT RUN second", "NOT RUN first"}, "terminal reason"), "store-runner: compare: NOT RUN diagnostics differ: TestA"},
		{"lost NOT RUN", skipped, paritySkipRun(beforeSkip[:1], "terminal reason"), "store-runner: compare: NOT RUN diagnostics differ: TestA"},
		{"bare NOT RUN", parityDiagnosticRun("NOT RUN\n"), topOnly, "store-runner: compare: NOT RUN diagnostics differ: package output"},
		{"indented NOT RUN", parityDiagnosticRun("\t   NOT RUN indented\n"), topOnly, "store-runner: compare: NOT RUN diagnostics differ: package output"},
		{"identical split NOT RUN", parityDiagnosticRun(longDiagnostic + "\n"), parityDiagnosticRun(longDiagnostic[:3], longDiagnostic[3:1024], longDiagnostic[1024:]+"\n"), ""},
		{"changed NOT RUN tail", parityDiagnosticRun(longDiagnostic, "a\n"), parityDiagnosticRun(longDiagnostic, "b\n"), "store-runner: compare: NOT RUN diagnostics differ: package output"},
		{"unterminated NOT RUN after test result", parityJSONResult("pass", start, parityEvent("pass", "TestA", ""), parityEvent("output", "TestA", "NOT RUN late")), topOnly, "store-runner: compare: NOT RUN diagnostics differ: package output"},
		{"irrelevant output", skipped, paritySkipRun(append(slices.Clone(beforeSkip), "different output"), "terminal reason"), ""},
		{"changed package status", parityJSONResult("pass"), parityJSONResult("fail"), "store-runner: compare: package status differs: pass→fail"},
		{"invalid left", []byte("not JSON"), a, "store-runner: compare: invalid event stream A"},
		{"invalid right", a, parityJSON(parityEvent("run", "TestA", "")), "store-runner: compare: invalid event stream B"},
		{"duplicate test result", a, parityJSONResult("fail", start, failTop, failTop), "store-runner: compare: invalid event stream B"},
		{"unconverted frame", parityDiagnosticRun("\x16=== RUN   TestA/unconverted\n"), topOnly, "store-runner: compare: invalid event stream A"},
		{"event after package result", parityJSON(parityEvent("pass", "", ""), parityEvent("output", "", "")), a, "store-runner: compare: invalid event stream A"},
		{"duplicate package result", parityJSON(parityEvent("pass", "", ""), parityEvent("pass", "", "")), a, "store-runner: compare: invalid event stream A"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info, err := Compare(tt.a, tt.b, nil, nil)
			assertParityError(t, err, tt.error)
			if len(info) != 0 {
				t.Fatalf("event-only comparison reported coverage: %v", info)
			}
		})
	}
}

func TestComparePackageIdentity(t *testing.T) {
	start, pass := parityEvent("run", "TestA", ""), parityEvent("pass", "TestA", "")
	packagePass := parityEvent("pass", "", "")
	missingPackage := start
	missingPackage.Package = ""
	otherStart, otherPass, otherPackagePass := start, pass, packagePass
	otherStart.Package, otherPass.Package, otherPackagePass.Package = "example.org/other", "example.org/other", "example.org/other"
	plain := parityJSON(start, pass, packagePass)
	tests := []struct {
		name  string
		right []byte
		want  string
	}{
		{"anonymous build records", parityJSON(Event{Action: "build-output"}, start, pass, packagePass, Event{Action: "build-fail"}), ""},
		{"ignored actions", parityJSON(start, parityEvent("pause", "TestA", ""), parityEvent("cont", "TestA", ""), parityEvent("bench", "TestA", ""), parityEvent("future", "TestA", ""), pass, packagePass), ""},
		{"missing package", parityJSON(start, Event{Action: "output", Test: "TestA"}, pass, packagePass), "store-runner: compare: invalid event stream B"},
		{"initial missing package", parityJSON(missingPackage, pass, packagePass), "store-runner: compare: invalid event stream B"},
		{"cross package result", parityJSON(start, otherPass, packagePass), "store-runner: compare: invalid event stream B"},
		{"different packages", parityJSON(otherStart, otherPass, otherPackagePass), "store-runner: compare: package differs between streams"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Compare(plain, tt.right, nil, nil)
			assertParityError(t, err, tt.want)
		})
	}
	t.Run("both sides anonymous", func(t *testing.T) {
		anonymous := parityJSON(Event{Action: "pass"})
		_, err := Compare(anonymous, anonymous, nil, nil)
		assertParityError(t, err, "store-runner: compare: invalid event stream A")
	})
}

const (
	profileA = "mode: atomic\ngithub.com/witwave-ai/witself/a.go:1.2,3.4 1 2\ngithub.com/witwave-ai/witself/b.go:5.6,7.8 2 3\n"
	profileB = "mode: atomic\ngithub.com/witwave-ai/witself/a.go:1.2,3.4 1 5\ngithub.com/witwave-ai/witself/b.go:5.6,7.8 2 6\n"
)

func TestCompareCoverage(t *testing.T) {
	events := parityTestRun("TestA", "TestB")
	tests := []struct {
		name  string
		right string
		error string
		info  []string
	}{
		{"equal", profileA, "", nil},
		{"mode alone", "mode: count\ngithub.com/witwave-ai/witself/a.go:1.2,3.4 1 2\ngithub.com/witwave-ai/witself/b.go:5.6,7.8 2 3\n", "", nil},
		{"different counts only", profileB, "", []string{
			"store-runner: compare: coverage: count differs: github.com/witwave-ai/witself/a.go:1.2,3.4 2→5",
			"store-runner: compare: coverage: count differs: github.com/witwave-ai/witself/b.go:5.6,7.8 3→6",
		}},
		{"hit only in A", "mode: atomic\ngithub.com/witwave-ai/witself/a.go:1.2,3.4 1 0\ngithub.com/witwave-ai/witself/b.go:5.6,7.8 2 3\n", "", []string{
			"store-runner: compare: coverage: count differs: github.com/witwave-ai/witself/a.go:1.2,3.4 2→0",
			"store-runner: compare: coverage: hit only in A: github.com/witwave-ai/witself/a.go:1.2,3.4",
		}},
		{"missing block", "mode: atomic\ngithub.com/witwave-ai/witself/a.go:1.2,3.4 1 2\n", "store-runner: compare: coverage: block only in A: github.com/witwave-ai/witself/b.go:5.6,7.8", []string{
			"store-runner: compare: coverage: hit only in A: github.com/witwave-ai/witself/b.go:5.6,7.8",
		}},
		{"extra block", profileA + "github.com/witwave-ai/witself/c.go:1.2,3.4 1 2\n", "store-runner: compare: coverage: block only in B: github.com/witwave-ai/witself/c.go:1.2,3.4", []string{
			"store-runner: compare: coverage: hit only in B: github.com/witwave-ai/witself/c.go:1.2,3.4",
		}},
		{"replaced block", "mode: atomic\ngithub.com/witwave-ai/witself/a.go:1.2,3.4 1 2\ngithub.com/witwave-ai/witself/c.go:5.6,7.8 2 0\n", "store-runner: compare: coverage: block only in A: github.com/witwave-ai/witself/b.go:5.6,7.8; block only in B: github.com/witwave-ai/witself/c.go:5.6,7.8", []string{
			"store-runner: compare: coverage: hit only in A: github.com/witwave-ai/witself/b.go:5.6,7.8",
		}},
		{"different order", "mode: atomic\ngithub.com/witwave-ai/witself/b.go:5.6,7.8 2 3\ngithub.com/witwave-ai/witself/a.go:1.2,3.4 1 2\n", "store-runner: compare: coverage: block order differs", nil},
		{"different weight", "mode: atomic\ngithub.com/witwave-ai/witself/a.go:1.2,3.4 2 2\ngithub.com/witwave-ai/witself/b.go:5.6,7.8 2 3\n", "store-runner: compare: coverage: statement weight differs: github.com/witwave-ai/witself/a.go:1.2,3.4", nil},
		{"invalid profile", "invalid", "store-runner: compare: invalid coverage profile B", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Compare(events, events, []byte(profileA), []byte(tt.right))
			assertParityError(t, err, tt.error)
			if !slices.Equal(got, tt.info) {
				t.Fatalf("coverage diagnostics = %q, want %q", got, tt.info)
			}
		})
	}

	t.Run("hit only in B", func(t *testing.T) {
		left := []byte("mode: atomic\ngithub.com/witwave-ai/witself/a.go:1.2,3.4 1 0\ngithub.com/witwave-ai/witself/b.go:5.6,7.8 2 3\n")
		want := []string{
			"store-runner: compare: coverage: count differs: github.com/witwave-ai/witself/a.go:1.2,3.4 0→2",
			"store-runner: compare: coverage: hit only in B: github.com/witwave-ai/witself/a.go:1.2,3.4",
		}
		got, err := Compare(events, events, left, []byte(profileA))
		assertParityError(t, err, "")
		if !slices.Equal(got, want) {
			t.Fatalf("coverage diagnostics = %q, want %q", got, want)
		}
	})

	_, err := Compare(events, events, []byte("invalid"), []byte(profileA))
	assertParityError(t, err, "store-runner: compare: invalid coverage profile A")
	_, err = Compare(events, events, []byte(profileA), nil)
	assertParityError(t, err, "store-runner: compare: coverage profiles must be supplied as a pair")
}

func TestCompareCoverageOccurrences(t *testing.T) {
	const (
		mode     = "mode: atomic\n"
		span     = "github.com/witwave-ai/witself/a.go:1.2,3.4"
		external = "elsewhere/local-file.go:1.2,3.4"
	)
	events := parityTestRun("TestA", "TestB")
	tests := []struct {
		name, left, right, failure string
		diagnostics                []string
	}{
		{"wide count difference", mode + span + " 1 2\n", mode + span + " 1 4294967298\n", "", []string{
			"store-runner: compare: coverage: count differs: " + span + " 2→4294967298",
		}},
		{"duplicate occurrences", mode + span + " 1 0\n" + span + " 2 4\n", mode + span + " 1 3\n" + span + " 2 0\n", "", []string{
			"store-runner: compare: coverage: count differs: " + span + " 4→3",
		}},
		{"reordered span weights", mode + span + " 1 0\n" + span + " 2 4\n", mode + span + " 2 1\n" + span + " 1 3\n", "", nil},
		{"same total different weights", mode + span + " 2 0\n" + span + " 2 4\n", mode + span + " 3 1\n" + span + " 1 3\n", "store-runner: compare: coverage: statement weight differs: " + span, nil},
		{"different middle weights",
			mode + span + " 1 0\n" + span + " 2 0\n" + span + " 4 0\n" + span + " 5 0\n",
			mode + span + " 1 0\n" + span + " 3 0\n" + span + " 3 0\n" + span + " 5 0\n",
			"store-runner: compare: coverage: statement weight differs: " + span, nil},
		{"hit in later row", mode + span + " 1 0\n" + span + " 2 1\n", mode + span + " 1 0\n" + span + " 2 0\n", "", []string{
			"store-runner: compare: coverage: count differs: " + span + " 1→0",
			"store-runner: compare: coverage: hit only in A: " + span,
		}},
		{"hit in zero weight row", mode + span + " 1 0\n" + span + " 0 5\n", mode + span + " 1 0\n" + span + " 0 0\n", "", []string{
			"store-runner: compare: coverage: count differs: " + span + " 5→0",
			"store-runner: compare: coverage: hit only in A: " + span,
		}},
		{"sum above unsigned limit", mode + strings.Repeat(span+" 1 9223372036854775807\n", 3), mode + strings.Repeat(span+" 1 0\n", 3), "", []string{
			"store-runner: compare: coverage: count differs: " + span + " 27670116110564327421→0",
			"store-runner: compare: coverage: hit only in A: " + span,
		}},
		{"surplus duplicate occurrence", mode + span + " 1 0\n", mode + span + " 1 0\n" + span + " 1 3\n", "store-runner: compare: coverage: block only in B: " + span, []string{
			"store-runner: compare: coverage: count differs: " + span + " 0→3",
			"store-runner: compare: coverage: hit only in B: " + span,
		}},
		{"external span withheld", mode + external + " 1 8\n", mode, "store-runner: compare: coverage: block only in A: <external>:1.2,3.4", []string{
			"store-runner: compare: coverage: hit only in A: <external>:1.2,3.4",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Compare(events, events, []byte(tt.left), []byte(tt.right))
			assertParityError(t, err, tt.failure)
			if !slices.Equal(got, tt.diagnostics) {
				t.Fatalf("coverage diagnostics = %q, want %q", got, tt.diagnostics)
			}
		})
	}
}

func TestCompareCLI(t *testing.T) {
	files := map[string][]byte{
		"A.json":   parityTestRun("TestA", "TestB"),
		"B.json":   parityTestRun("TestA", "TestB"),
		"C.json":   parityTestRun("TestB", "TestA"),
		"A.cover":  []byte(profileA),
		"B.cover":  []byte(profileB),
		"C.cover":  []byte("mode: atomic\ngithub.com/witwave-ai/witself/a.go:1.2,3.4 1 0\ngithub.com/witwave-ai/witself/b.go:5.6,7.8 2 3\n"),
		"lost.cov": []byte("mode: atomic\ngithub.com/witwave-ai/witself/b.go:5.6,7.8 2 3\n"),
	}
	readFile := func(path string) ([]byte, error) {
		if data, ok := files[path]; ok {
			return data, nil
		}
		return nil, errors.New("untrusted read error")
	}
	tests := []struct {
		name string
		args []string
		exit int
		text string
	}{
		{"no args", nil, 2, "store-runner: -exec mode is not built yet\n"},
		{"another command", []string{"unknown"}, 2, "store-runner: -exec mode is not built yet\n"},
		{"wrong arity", []string{"compare", "A.json"}, 2, "store-runner: compare: usage: compare <A.json> <B.json> [<A.profile> <B.profile>]\n" +
			"An event stream with an unfinished test is not comparable.\n" +
			"Capture inputs with go test -json without -v so unconverted frame markers are preserved.\n"},
		{"unreadable input", []string{"compare", "A.json", "missing"}, 1, "store-runner: compare: cannot read comparison input\n"},
		{"event equality", []string{"compare", "A.json", "B.json"}, 0, ""},
		{"event mismatch", []string{"compare", "A.json", "C.json"}, 1, "store-runner: compare: order differs at 1\n"},
		{"count only", []string{"compare", "A.json", "B.json", "A.cover", "B.cover"}, 0,
			"store-runner: compare: coverage: count differs: github.com/witwave-ai/witself/a.go:1.2,3.4 2→5\nstore-runner: compare: coverage: count differs: github.com/witwave-ai/witself/b.go:5.6,7.8 3→6\n"},
		{"hit only on one side", []string{"compare", "A.json", "B.json", "A.cover", "C.cover"}, 0,
			"store-runner: compare: coverage: count differs: github.com/witwave-ai/witself/a.go:1.2,3.4 2→0\nstore-runner: compare: coverage: hit only in A: github.com/witwave-ai/witself/a.go:1.2,3.4\n"},
		{"missing block", []string{"compare", "A.json", "B.json", "A.cover", "lost.cov"}, 1,
			"store-runner: compare: coverage: hit only in A: github.com/witwave-ai/witself/a.go:1.2,3.4\nstore-runner: compare: coverage: block only in A: github.com/witwave-ai/witself/a.go:1.2,3.4\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var output bytes.Buffer
			if status := runCLI(tt.args, &output, readFile); status != tt.exit || output.String() != tt.text {
				t.Fatalf("exit %d and output %q, want exit %d and %q", status, output.String(), tt.exit, tt.text)
			}
		})
	}
}
