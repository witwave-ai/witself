package main

import (
	"bufio"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

const fixtureSeed = 42

func event(action, name string) Event {
	return Event{Action: action, Package: "fixture", Test: name}
}

func output(name, text string) Event {
	e := event("output", name)
	e.Output = text
	return e
}

func seeded(events ...Event) []Event {
	return append([]Event{event("start", ""), output("", "-test.shuffle 42\n")}, events...)
}

func TestParseEventsFailures(t *testing.T) {
	for _, tc := range []struct{ name, input string }{
		{"invalid-json", `{"Action":"start"}` + "\nnot JSON\n"},
		{"null", `{"Action":"start"}` + "\nnull\n"},
		{"blank", `{"Action":"start"}` + "\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseEvents([]byte(tc.input))
			wantError(t, err, "store-runner: FAIL events: invalid event on line 2")
		})
	}
}

func TestLedgerFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		listed []string
		events []Event
		exit   int
		want   string
	}{
		{"omitted", []string{"TestA", "TestB"}, seeded(event("run", "TestA"), event("pass", "TestA"), event("pass", "")), 0,
			"missing result: TestB (not started; worker exited 0)"},
		{"started-no-result", []string{"TestA"}, seeded(event("run", "TestA"), output("TestA", "panic: a log is not proof\n"), event("fail", "")), 2,
			"missing result: TestA (started, no result; worker exited 2)"},
		{"duplicate", []string{"TestA"}, seeded(event("run", "TestA"), event("pass", "TestA"), event("pass", "TestA"), event("pass", "")), 0,
			"duplicate result: TestA"},
		{"duplicate-start", []string{"TestA"}, seeded(event("run", "TestA"), event("run", "TestA"), event("pass", "TestA"), event("pass", "")), 0,
			"duplicate start: TestA"},
		{"result-without-start", []string{"TestA"}, seeded(event("pass", "TestA"), event("pass", "")), 0,
			"result without start: TestA"},
		{"unlisted", []string{"TestA"}, seeded(event("pass", "TestZ"), event("pass", "")), 0,
			"unlisted result: <name> (event 3)"},
		{"unlisted-event", []string{"TestA"}, seeded(event("run", "TestZ"), event("pass", "")), 0,
			"unlisted event: <name> (event 3)"},
		{"unknown-parent", []string{"TestA"}, seeded(event("pass", "TestZ/x"), event("pass", "")), 0,
			"subtest has unknown parent: a subtest of <name> (event 3)"},
		{"external-name", []string{"TestA"}, seeded(event("fail", "TestZ//fixture/external.go"), event("pass", "")), 0,
			"subtest has unknown parent: a subtest of <name> (event 3)"},
		{"failed-child", []string{"TestA"}, seeded(event("run", "TestA"), event("run", "TestA/x"), event("fail", "TestA/x"), event("pass", "TestA"), event("fail", "")), 1,
			"parent of failed subtest did not fail: a subtest of TestA (event 5)"},
		{"failed-grandchild", []string{"TestA"}, seeded(event("run", "TestA"), event("run", "TestA/x"), event("run", "TestA/x/y"), event("fail", "TestA/x/y"), event("pass", "TestA/x"), event("pass", "TestA"), event("fail", "")), 1,
			"parent of failed subtest did not fail: a subtest of TestA (event 6)"},
		{"grandchild-late", []string{"TestA"}, seeded(event("run", "TestA"), event("run", "TestA/x"), event("run", "TestA/x/y"), event("pass", "TestA/x"), event("pass", "TestA"), event("pass", "TestA/x/y"), event("pass", "")), 0,
			"subtest ended after parent: a subtest of TestA (event 8)"},
		{"subtest-missing", []string{"TestA"}, seeded(event("run", "TestA"), event("run", "TestA/x"), event("pass", "TestA"), event("pass", "")), 0,
			"subtest without result: a subtest of TestA (event 4) (started, no result; worker exited 0)"},
		{"subtest-output-only", []string{"TestA"}, seeded(event("run", "TestA"), output("TestA/x", "some output\n"), event("pass", "TestA"), event("pass", "")), 0,
			"subtest without result: a subtest of TestA (event 4) (not started; worker exited 0)"},
		{"subtest-duplicate", []string{"TestA"}, seeded(event("run", "TestA"), event("run", "TestA/x"), event("pass", "TestA/x"), event("skip", "TestA/x"), event("pass", "TestA"), event("pass", "")), 0,
			"duplicate result: a subtest of TestA (event 6)"},
		{"subtest-duplicate-start", []string{"TestA"}, seeded(event("run", "TestA"), event("run", "TestA/x"), event("run", "TestA/x"), event("pass", "")), 0,
			"duplicate start: a subtest of TestA (event 5)"},
		{"subtest-result-without-start", []string{"TestA"}, seeded(event("run", "TestA"), event("skip", "TestA/x"), event("pass", "")), 0,
			"result without start: a subtest of TestA (event 4)"},
		{"subtest-late", []string{"TestA"}, seeded(event("run", "TestA"), event("run", "TestA/x"), event("pass", "TestA"), event("pass", "TestA/x"), event("pass", "")), 0,
			"subtest ended after parent: a subtest of TestA (event 6)"},
		{"no-package", []string{"TestA"}, seeded(event("run", "TestA"), event("pass", "TestA")), 0,
			"package results 0, want 1"},
		{"two-packages", []string{"TestA"}, seeded(event("run", "TestA"), event("pass", "TestA"), event("pass", ""), event("fail", "")), 0,
			"package results 2, want 1"},
		{"trailing-event", []string{"TestA"}, seeded(event("run", "TestA"), event("pass", "TestA"), event("pass", ""), output("", "trailing data")), 0,
			"events: event after package result"},
		{"mixed-packages", []string{"TestA"}, seeded(event("run", "TestA"), Event{Action: "pass", Package: "other", Test: "TestA"}, event("pass", "")), 0,
			"events: multiple packages"},
		{"foreign-first", []string{"TestA"}, []Event{{Action: "start", Package: "other"}}, 0,
			"events: unexpected package"},
		{"missing-package-id", []string{"TestA"}, []Event{{Action: "start"}}, 0,
			"events: unexpected package"},
		{"exit-one", []string{"TestA"}, seeded(event("run", "TestA"), event("pass", "TestA"), event("fail", "")), 1,
			"worker exited 1 after every test passed"},
		{"exit-zero", []string{"TestA"}, seeded(event("run", "TestA"), event("fail", "TestA"), event("fail", "")), 0,
			"worker exited 0 with failed tests"},
		{"false-fail", []string{"TestA"}, seeded(event("run", "TestA"), event("pass", "TestA"), event("fail", "")), 0,
			"worker exited 0 without package pass"},
		{"nonfailure-package", []string{"TestA"}, seeded(event("run", "TestA"), event("fail", "TestA"), event("skip", "")), 2,
			"worker exited 2 without package failure"},
		{"outside-race", []string{"TestA"}, seeded(event("run", "TestA"), event("pass", "TestA"), output("", "testing: race detected outside of test execution\n"), event("fail", "")), 66,
			"worker detected race outside test execution"},
		{"outside-race-exit-one", []string{"TestA"}, seeded(event("run", "TestA"), event("pass", "TestA"), output("", "testing: race detected outside of test execution\n"), event("fail", "")), 1,
			"worker detected race outside test execution"},
		{"unconverted-frame", []string{"TestA"}, seeded(event("run", "TestA"), output("TestA", "before \x16=== RUN a child\n"), event("pass", "TestA"), event("pass", "")), 0,
			"events: unconverted frame at event 4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ledger, err := Account("fixture", tc.listed, tc.events, tc.exit, fixtureSeed)
			wantError(t, err, "store-runner: FAIL "+tc.want)
			if want := max(1, tc.exit); ledger.ExitStatus != want {
				t.Fatalf("accounting failure exit = %d, want %d", ledger.ExitStatus, want)
			}
		})
	}
}

// A slash can occur inside one t.Run name, so "TestA/a/b" may be a sibling of "TestA/a" and not its
// child. The ledger must not fail a correct run on an ancestry it cannot know.
func TestLedgerSlashNamedSiblings(t *testing.T) {
	for _, tc := range []struct {
		name               string
		events             []Event
		exit               int
		pass, skip, failed int
	}{
		{"sibling-ends-first", seeded(event("run", "TestA"), event("run", "TestA/a"), event("run", "TestA/a/b"),
			event("pass", "TestA/a"), event("pass", "TestA/a/b"), event("pass", "TestA"), event("pass", "")), 0, 2, 0, 0},
		{"sibling-fails-alone", seeded(event("run", "TestA"), event("run", "TestA/a"), event("run", "TestA/a/b"),
			event("fail", "TestA/a/b"), event("pass", "TestA/a"), event("fail", "TestA"), event("fail", "")), 1, 1, 0, 1},
		{"sibling-after-finished-prefix", seeded(event("run", "TestA"), event("run", "TestA/a"), event("skip", "TestA/a"),
			event("run", "TestA/a/b"), event("pass", "TestA/a/b"), event("pass", "TestA"), event("pass", "")), 0, 1, 1, 0},
		{"nested-child-fails-with-parent", seeded(event("run", "TestA"), event("run", "TestA/a"), event("run", "TestA/a/b"),
			event("fail", "TestA/a/b"), event("fail", "TestA/a"), event("fail", "TestA"), event("fail", "")), 1, 0, 0, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ledger, err := Account("fixture", []string{"TestA"}, tc.events, tc.exit, fixtureSeed)
			if err != nil {
				t.Fatalf("accounting refused a correct run: %v", err)
			}
			if got := ledger.Sub; got.pass != tc.pass || got.skip != tc.skip || got.fail != tc.failed {
				t.Fatalf("subtest counts = %+v, want pass %d skip %d fail %d", got, tc.pass, tc.skip, tc.failed)
			}
			if ledger.ExitStatus != tc.exit {
				t.Fatalf("exit status = %d, want %d", ledger.ExitStatus, tc.exit)
			}
		})
	}
}

func TestLedgerSeed(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stream []Event
		ok     bool
	}{
		{"absent", nil, false},
		{"different", []Event{output("", "-test.shuffle 41\n")}, false},
		{"twice", []Event{output("", "-test.shuffle 42\n"), output("", "-test.shuffle 42\n")}, true},
		{"also-different", []Event{output("", "-test.shuffle 41\n"), output("", "-test.shuffle 42\n")}, false},
		{"not-an-output-event", []Event{{Action: "start", Package: "fixture", Output: "-test.shuffle 42\n"}}, false},
		{"split-package-line", []Event{output("", "-test.shuf"), output("TestA", "interleaved\n"), output("", "fle 42\n")}, true},
		{"seed-is-whole-line", []Event{output("", "prefix -test.shuffle 42\n")}, false},
		{"wrong-alternate-spelling", []Event{output("", "-test.shuffle 042\n")}, false},
		{"test-output-only", []Event{output("TestA", "-test.shuffle 42\n")}, false},
		{"test-output-ignored", []Event{output("TestA", "-test.shuffle 41\n"), output("", "-test.shuffle 42\n")}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := append([]Event{event("start", "")}, tc.stream...)
			stream = append(stream, event("run", "TestA"), event("pass", "TestA"), event("pass", ""))
			_, err := Account("fixture", []string{"TestA"}, stream, 0, fixtureSeed)
			if !tc.ok {
				wantError(t, err, "store-runner: FAIL worker did not report -test.shuffle 42")
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLedgerSkippedReasons(t *testing.T) {
	events := seeded(
		event("run", "TestA"),
		output("TestA", "NOT RUN first diagnostic\n"),
		output("TestA", "    fixture_test.go:13: NOT RUN second diagnostic\n"),
		output("TestA", "    fixture_test.go:14: terminal message\n"),
		output("TestA", "        fixture.go:4: second line\n"),
		event("skip", "TestA"),
		event("run", "TestB"),
		output("TestB", "NOT RUN diagnostic only\n"),
		event("skip", "TestB"),
		event("run", "TestC"), event("run", "TestC/x"),
		output("TestC/x", "    fixture_test.go:20: NOT RUN fixture_2\n"),
		event("skip", "TestC/x"), event("pass", "TestC"), event("pass", ""),
	)
	ledger, err := Account("fixture", []string{"TestA", "TestB", "TestC"}, events, 0, fixtureSeed)
	if err != nil {
		t.Fatal(err)
	}
	got := FormatLedger(ledger, fixtureSeed, 5*time.Millisecond, 2, 3, 1)
	const want = "store-runner: listed=3 pass=1 skip=2 fail=0 subtests=1 subtest-pass=0 subtest-skip=1 subtest-fail=0 blocks=2 statements=3 covered-statements=1 seed=42 worker-wall=5ms\n" +
		"TestA: (text withheld, 16 bytes)\nTestB: (no reason)\na subtest of TestC (event 13): NOT RUN fixture_2\n"
	if got != want {
		t.Fatalf("ledger = %q, want %q", got, want)
	}
}

func TestLedgerWorkerFailureStatus(t *testing.T) {
	ledger, err := Account("fixture", []string{"TestA"}, seeded(event("run", "TestA"), event("run", "TestA/x"), event("fail", "TestA/x"), event("fail", "TestA"), event("fail", "")), 66, fixtureSeed)
	if err != nil || ledger.ExitStatus != 66 || ledger.Top.fail != 1 || ledger.Sub.fail != 1 {
		t.Fatalf("ledger counts %v/%v, exit %d, error %v, want the worker status and both failures", ledger.Top, ledger.Sub, ledger.ExitStatus, err)
	}
}

func TestTenThousandNames(t *testing.T) {
	// The fixture and the implementations each make passes over the input: one pattern write
	// per name and a map lookup per top-level event, with no scan of previously seen names.
	const total = 10_000
	var list strings.Builder
	var stream strings.Builder
	stream.WriteString("{\"Action\":\"output\",\"Package\":\"fixture\",\"Output\":\"-test.shuffle 42\\n\"}\n")
	for i := range total {
		fmt.Fprintf(&list, "Test%05d\n", i)
		fmt.Fprintf(&stream, "{\"Action\":\"run\",\"Package\":\"fixture\",\"Test\":\"Test%05d\"}\n", i)
		fmt.Fprintf(&stream, "{\"Action\":\"pass\",\"Package\":\"fixture\",\"Test\":\"Test%05d\"}\n", i)
	}
	stream.WriteString("{\"Action\":\"pass\",\"Package\":\"fixture\"}\n")
	names, _, err := ParseList([]byte(list.String()), 0)
	if err != nil {
		t.Fatal(err)
	}
	pattern := RunPattern(plan(names, 1, nil)[0])
	if len(pattern) != total*10+3 {
		t.Fatalf("one alternative per name: pattern length = %d", len(pattern))
	}
	matcher, err := regexp.Compile(pattern)
	if err != nil || !matcher.MatchString("Test09999") || matcher.MatchString("Test10000") {
		t.Fatalf("pattern did not preserve the boundary of the list: %v", err)
	}
	events, err := ParseEvents([]byte(stream.String()))
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := Account("fixture", names, events, 0, fixtureSeed)
	if err != nil || ledger.Top.pass != total || len(ledger.Tests) != total {
		t.Fatalf("ledger accounted for %d/%d tests, error = %v", ledger.Top.pass, len(ledger.Tests), err)
	}
}

func TestLedgerLogicalOutput(t *testing.T) {
	events := seeded(
		event("run", "TestA"),
		event("run", "TestB"),
		output("TestA", "    non_go_file:8: NOT "), output("TestB", "    x.go:1: NOT RUN code-b\n"),
		output("TestA", "RUN code_a\n"), output("TestA", "        one more line\n"),
		event("skip", "TestA"), event("skip", "TestB"),
		output("TestA", "    x.go:9: later output is not the skip text\n"),
		event("pass", ""),
	)
	ledger, err := Account("fixture", []string{"TestA", "TestB"}, events, 0, fixtureSeed)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(ledger.Tests["TestA"].skip.prefix); got != "NOT RUN code_a" {
		t.Fatalf("reassembled skip = %q", got)
	}
	if got := string(ledger.Tests["TestB"].skip.prefix); got != "NOT RUN code-b" {
		t.Fatalf("interleaved skip = %q", got)
	}
}

func TestLedgerErrorLog(t *testing.T) {
	errorStart := output("TestA", "    x.go:20: untrusted")
	errorStart.OutputType = "error"
	ledger, err := Account("fixture", []string{"TestA"}, seeded(
		event("run", "TestA"),
		output("TestA", "    x.go:19: NOT RUN keep_this\n"),
		errorStart,
		output("TestA", " error line\n"),
		output("TestA", "        independent raw output\n"),
		event("skip", "TestA"),
		event("pass", ""),
	), 0, fixtureSeed)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(ledger.Tests["TestA"].skip.prefix); got != "NOT RUN keep_this" {
		t.Fatalf("error output replaced the recorded skip: %q", got)
	}
}

func TestLedgerPublicSkipText(t *testing.T) {
	for _, tc := range []struct {
		name, text, want string
		present          bool
	}{
		{"absent", "", "(no reason)", false},
		{"present empty", "", "(text withheld, 0 bytes)", true},
		{"code", "NOT RUN A_2-b", "NOT RUN A_2-b", true},
		{"unicode-code", "NOT RUN É٢", "NOT RUN É٢", true},
		{"bare", "NOT RUN", "(text withheld, 7 bytes)", true},
		{"spaces", "NOT RUN two words", "(text withheld, 17 bytes)", true},
		{"punctuation", "NOT RUN foo/bar", "(text withheld, 15 bytes)", true},
		{"multiline", "NOT RUN A\nNOT RUN B", "(text withheld, 19 bytes)", true},
		{"bytes", "é", "(text withheld, 2 bytes)", true},
		{"hex-code", "NOT RUN " + strings.Repeat("a", 64), "(text withheld, 72 bytes)", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := publicSkipText([]byte(tc.text), uint64(len(tc.text)), tc.present); got != tc.want {
				t.Fatalf("unexpected public skip text for %s", tc.name)
			}
		})
	}
}

func TestLedgerPackageAndIgnoredActions(t *testing.T) {
	events := []Event{
		{Action: "build-output", Output: "-test.shuffle 99\n"},
		{Action: "build-fail"},
		event("pause", "TestA"),
		event("cont", "TestA"),
		event("start", "TestA"),
		event("bench", "TestA"),
		event("future", "TestA"),
		output("", "-test.shuffle 42\n"),
		event("run", "TestA"),
		event("pass", "TestA"),
		event("pass", ""),
		event("future", ""),
		{Action: "build-output", Output: "later build output"},
	}
	ledger, err := Account("fixture", []string{"TestA"}, events, 0, fixtureSeed)
	if err != nil || ledger.Top != (counts{pass: 1}) || len(ledger.Tests) != 1 {
		t.Fatalf("ignored events affected ledger: %v, %v", ledger.Top, err)
	}
	events[6].Package = ""
	_, err = Account("fixture", []string{"TestA"}, events, 0, fixtureSeed)
	wantError(t, err, "store-runner: FAIL events: unexpected package")
	_, err = Account("", []string{"TestA"}, []Event{{Action: "start"}}, 0, fixtureSeed)
	wantError(t, err, "store-runner: FAIL events: unexpected package")
}

func TestLedgerIncremental(t *testing.T) {
	const stream = `{"Action":"build-output"}
{"Action":"run","Package":"fixture","Test":"TestA"}
{"Action":"output","Package":"fixture","Output":"-test.shuffle 42\n"}
{"Action":"pass","Package":"fixture","Test":"TestA"}
{"Action":"pass","Package":"fixture"}`
	t.Run("reader", func(t *testing.T) {
		scan := bufio.NewScanner(strings.NewReader(stream))
		a := NewAccounting("fixture", []string{"TestA"}, fixtureSeed)
		for line := 1; scan.Scan(); line++ {
			e, err := ParseEvent(scan.Bytes(), line)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Add(e); err != nil {
				t.Fatal(err)
			}
		}
		ledger, err := a.Finish(0)
		if scan.Err() != nil || err != nil || ledger.Top != (counts{pass: 1}) || ledger.ExitStatus != 0 {
			t.Fatalf("streamed results = %v, exit %d, accounting %v, read %v", ledger.Top, ledger.ExitStatus, err, scan.Err())
		}
	})
	t.Run("first-refusal", func(t *testing.T) {
		a := NewAccounting("fixture", []string{"TestA"}, fixtureSeed)
		if err := a.Add(Event{Action: "build-output"}); err != nil {
			t.Fatal(err)
		}
		const want = "store-runner: FAIL result without start: a subtest of TestA (event 2)"
		wantError(t, a.Add(event("pass", "TestA/unpublished")), want)
		wantError(t, a.Add(event("run", "TestA")), want)
		ledger, err := a.Finish(7)
		wantError(t, err, want)
		if ledger.Top != (counts{}) || ledger.ExitStatus != 7 {
			t.Fatalf("partial results = %v, exit %d, accounting %v", ledger.Top, ledger.ExitStatus, err)
		}
	})
	t.Run("remaining", func(t *testing.T) {
		a := NewAccounting("fixture", []string{"TestA", "TestB"}, fixtureSeed)
		if err := a.Add(event("run", "TestA")); err != nil {
			t.Fatal(err)
		}
		ledger, err := a.Finish(5)
		wantError(t, err, "store-runner: FAIL package results 0, want 1\n"+
			"store-runner: FAIL missing result: TestA (started, no result; worker exited 5)\n"+
			"store-runner: FAIL missing result: TestB (not started; worker exited 5)\n"+
			"store-runner: FAIL worker did not report -test.shuffle 42")
		if ledger.ExitStatus != 5 {
			t.Fatalf("partial exit = %d, want 5", ledger.ExitStatus)
		}
	})
	t.Run("bad-seed-refused-at-line-end", func(t *testing.T) {
		a := NewAccounting("fixture", []string{"TestA"}, fixtureSeed)
		if err := a.Add(output("", "-test.shuf")); err != nil {
			t.Fatal(err)
		}
		wantError(t, a.Add(output("", "fle 99\n")), "store-runner: FAIL worker did not report -test.shuffle 42")
	})
}

func TestStoretestOutputRedaction(t *testing.T) {
	const (
		subtest = "unpublished child label"
		flag    = "-test.unpublished-flag"
		file    = "/outside/debugging-file.go"
		reason  = "free form skip details"
	)
	name := "TestA/" + subtest
	events := seeded(event("run", "TestA"), event("run", name),
		output(name, "    x.go:1: "+reason+"\n"), event("skip", name),
		event("pass", "TestA"), event("pass", ""))
	ledger, err := Account("fixture", []string{"TestA"}, events, 0, fixtureSeed)
	if err != nil {
		t.Fatal(err)
	}
	_, childErr := Account("fixture", []string{"TestA"}, seeded(event("run", "TestA"), event("pass", name)), 0, fixtureSeed)
	_, flagErr := ParseFlags([]string{flag})
	worker, err := ParseProfile([]byte("mode: atomic\n" + file + ":1.1,1.2 1 1\n"))
	if err != nil {
		t.Fatal(err)
	}
	coverageErr := CheckCoverage(worker, Profile{Mode: "atomic"}, "atomic", "100.0")
	stream := `{"Action":"pass","Package":"fixture"}`
	diagnostics, compareErr := Compare([]byte(stream), []byte(stream),
		[]byte("mode: atomic\n"+file+":1.1,1.2 1 1\n"),
		[]byte("mode: atomic\n"+file+":1.1,1.2 1 0\n"))
	if compareErr != nil || len(diagnostics) != 2 {
		t.Fatalf("compare returned %d diagnostics, error %v", len(diagnostics), compareErr)
	}
	wantError(t, childErr, "store-runner: FAIL result without start: a subtest of TestA (event 4)")
	wantError(t, flagErr, "store-runner: FAIL unsupported test flag <unknown>")
	wantError(t, coverageErr, "store-runner: FAIL coverage: block not in test binary: <external>:1.1,1.2")
	formatted := FormatLedger(ledger, fixtureSeed, 0, 0, 0, 0)
	if !strings.HasSuffix(formatted, "a subtest of TestA (event 4): (text withheld, 22 bytes)\n") {
		t.Fatal("ledger did not render the redacted skip")
	}
	texts := formatted + fmt.Sprint(childErr, flagErr, coverageErr) + strings.Join(diagnostics, "\n")
	for _, hidden := range []string{subtest, flag, file, reason} {
		if strings.Contains(texts, hidden) {
			t.Fatal("runner output exposed protected input")
		}
	}
}
