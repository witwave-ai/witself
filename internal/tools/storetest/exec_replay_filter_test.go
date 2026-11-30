//go:build !windows

package main

import (
	"context"
	"strings"
	"testing"
)

func TestExecReplayLineClasses(t *testing.T) {
	const test = "TestReplay"
	line := func(text string) Event {
		return Event{Action: "output", Test: test, Output: text}
	}
	frame := Event{Action: "output", Test: test, OutputType: "frame", Output: "=== CONT  TestReplay\n"}
	const source = "    mapped: local.go:12: first log line\n"
	const continuation = "        second log line\n        third log line\n"
	for _, row := range []struct {
		name, status, want, fatal string
		events                    []Event
	}{
		{"passing_raw", "pass", "plain output\n", "raw output attributed to a passing test was suppressed", []Event{line("plain output\n")}},
		{"passing_source", "pass", "", "a passing test's source-located line was replayed", []Event{line(source)}},
		{"passing_continuation", "pass", "", "a passing test's log continuation was replayed", []Event{line(source), line(continuation)}},
		{"passing_frame", "pass", "", "a passing test's frame was replayed", []Event{frame}},
		{"skipped_raw", "skip", "skipped raw output\n", "raw output attributed to a skipped test was suppressed", []Event{line("skipped raw output\n")}},
		{"skipped_log_and_frame", "skip", "", "a skipped test's log or frame was replayed", []Event{frame, line(source), line(continuation)}},
		{"failing_log_and_frame", "fail", "=== NAME  TestReplay\n" + frame.Output + source + continuation,
			"a failing test's log or frame was suppressed", []Event{frame, line(source), line(continuation)}},
		{"raw_indentation", "pass", "        indented raw output\n", "standalone indented raw output was treated as a log continuation",
			[]Event{line("        indented raw output\n")}},
		{"raw_breaks_continuation", "pass", "plain output\n        indented raw output\n", "a log continuation extended past raw output",
			[]Event{line(source + "plain output\n        indented raw output\n")}},
		{"frame_breaks_continuation", "pass", "        indented raw output\n", "a log continuation crossed a converter frame",
			[]Event{line(source), frame, line("        indented raw output\n")}},
		{"attribution_breaks_continuation", "pass", "package output\n        indented raw output\n", "a log continuation crossed a change in converter attribution",
			[]Event{line(source), {Action: "output", Output: "package output\n"}, line("        indented raw output\n")}},
		{"fragmented_log", "pass", "first raw line\nlast raw line\n", "a fragmented source location or continuation leaked or reordered raw output",
			[]Event{line("first raw line\n    " + strings.Repeat("mapped", linePrefixLimit)), line(":12:"), line(" message\n   "), line("     continuation\nlast raw line\n")}},
		{"fragmented_raw", "pass", "    not a source location\n        still raw\n", "a fragmented raw line was treated as a source location or continuation",
			[]Event{line("    not a source"), line(" location\n        still raw\n")}},
		{"cross_test_fragment", "pass", "    file:12: hello\n", "a fragment from another test hid a raw line prefix",
			[]Event{line("    file"), {Action: "output", Test: "TestOther", Output: ":12: hello\n"}, {Action: "pass", Test: "TestOther"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			renderer, err := newFailureRenderer(t.TempDir())
			if err != nil {
				t.Fatal(row.fatal)
			}
			t.Cleanup(func() { _ = renderer.file.Close() })
			for _, event := range row.events {
				renderer.observe(event)
			}
			renderer.observe(Event{Action: row.status, Test: test})
			var out strings.Builder
			if err := renderer.render(context.Background(), &out, ""); err != nil || out.String() != row.want {
				t.Fatal(row.fatal)
			}
		})
	}
}
