package main

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func wantError(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

func TestParseList(t *testing.T) {
	names, benchmarks, err := ParseList([]byte("TestB\r\nBenchmarkA\r\nFuzzA\r\nExampleA\r\nTestA"), 0)
	if err != nil || !slices.Equal(names, []string{"TestB", "FuzzA", "ExampleA", "TestA"}) ||
		!slices.Equal(benchmarks, []string{"BenchmarkA"}) {
		t.Fatalf("list = %v, benchmarks = %v, error = %v", names, benchmarks, err)
	}
}

func TestParseListUnicode(t *testing.T) {
	// go1.27.4 fixture test binary, -test.list .*
	const recorded = "TestÉclair\n"
	names, benchmarks, err := ParseList([]byte(recorded+"Fuzz漢字\nExample_Ω٣\nBenchmarkÉclair\n"), 0)
	if err != nil || !slices.Equal(names, []string{"TestÉclair", "Fuzz漢字", "Example_Ω٣"}) ||
		!slices.Equal(benchmarks, []string{"BenchmarkÉclair"}) {
		t.Fatalf("Unicode list = %v, benchmarks = %v, error = %v", names, benchmarks, err)
	}
}

func TestParseListFailures(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		exit       int
		want       string
	}{
		{"non-name", "TestA\nfixture diagnostic\n", 0, "list: unexpected line"},
		{"blank-line", "TestA\n\n", 0, "list: unexpected line"},
		{"subtest", "TestA/sub\n", 0, "list: unexpected line"},
		{"nondecimal-number", "Test²\n", 0, "list: unexpected line"},
		{"combining-mark", "TestE\u0301\n", 0, "list: unexpected line"},
		{"carriage-return-in-name", "TestA\rB\n", 0, "list: unexpected line"},
		{"doubled-carriage-return", "TestA\r\r\n", 0, "list: unexpected line"},
		{"bare-trailing-carriage-return", "TestA\r", 0, "list: unexpected line"},
		{"duplicate", "TestA\nTestA\n", 0, "list: duplicate name TestA"},
		{"duplicate-benchmark", "TestA\nBenchmarkA\nBenchmarkA\n", 0, "list: duplicate name BenchmarkA"},
		{"empty", "", 0, "list: no tests"},
		{"only-benchmark", "BenchmarkA\n", 0, "list: no tests"},
		{"exit", "TestA\n", 1, "list: test binary exited 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := ParseList([]byte(tc.data), tc.exit)
			wantError(t, err, "store-runner: FAIL "+tc.want)
		})
	}
}

func TestSafeName(t *testing.T) {
	for _, tc := range []struct {
		row, name, want string
	}{
		{"top", "TestÉclair", "TestÉclair"},
		{"subtest", "TestÉclair/custom", "<name>"},
		{"carriage-return", "TestA\rB", "<name>"},
		{"hex-like", "Test" + strings.Repeat("a", 64), "<name>"},
	} {
		t.Run(tc.row, func(t *testing.T) {
			if safeName(tc.name) != tc.want {
				t.Fatalf("displayed name did not match %q", tc.want)
			}
		})
	}
}

func TestParseListRedactsHexLikeDuplicate(t *testing.T) {
	line := "Test" + strings.Repeat("a", 64) + "\n"
	_, _, err := ParseList([]byte(line+line), 0)
	if err == nil || err.Error() != "store-runner: FAIL list: duplicate name <name>" {
		t.Fatal("duplicate list name was not redacted")
	}
}

func TestParseFlags(t *testing.T) {
	got, err := ParseFlags([]string{
		"-test.paniconexit0", "-test.timeout=60m0s", "-test.shuffle", "-123",
		"-test.v=test2json", "-test.coverprofile=worker.out", "-test.gocoverdir=coverage", "-test.count=1",
	})
	want := TestFlags{true, time.Hour, "-123", true, "worker.out", "coverage", 1}
	if err != nil || got != want {
		t.Fatalf("flags = %+v, error = %v, want %+v", got, err, want)
	}
	plain, err := ParseFlags([]string{"-test.shuffle=on"})
	if err != nil || plain.Shuffle != "on" || plain.Test2JSON {
		t.Fatalf("plain flags = %+v, error = %v", plain, err)
	}
}

func TestParseFlagsTimeoutZero(t *testing.T) {
	got, err := ParseFlags([]string{"-test.timeout=0"})
	if err != nil || got.Timeout != 0 {
		t.Fatalf("zero timeout = %v, error = %v", got.Timeout, err)
	}
}

func TestParseFlagFailures(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"run", []string{"-test.run=TestA"}, "-test.run"},
		{"count", []string{"-test.count=2"}, "-test.count"},
		{"verbose", []string{"-test.v=true"}, "-test.v"},
		{"failfast", []string{"-test.failfast"}, "-test.failfast"},
		{"testing-artifacts", []string{"-test.artifacts=fixture/input"}, "-test.artifacts"},
		{"known-double-dash", []string{"--test.run=TestA"}, "--test.run"},
		{"duplicate", []string{"-test.count=1", "-test.count=1"}, "-test.count"},
		{"unknown", []string{"-test.extra=fixture/input"}, "<unknown>"},
		{"missing-dash", []string{"test.run"}, "<unknown>"},
		{"malformed", []string{"-test.fixture/input"}, "<unknown>"},
		{"timeout", []string{"-test.timeout=bogus"}, "-test.timeout"},
		{"shuffle", []string{"-test.shuffle=off"}, "-test.shuffle"},
		{"nondecimal-shuffle", []string{"-test.shuffle=0x1bb"}, "-test.shuffle"},
		{"path", []string{"-test.coverprofile", "-test.count=1"}, "-test.coverprofile"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseFlags(tc.args)
			wantError(t, err, "store-runner: FAIL unsupported test flag "+tc.want)
			var refusal *UnsupportedFlagError
			if !errors.As(err, &refusal) || refusal.Flag != tc.want {
				t.Fatalf("want typed refusal for %s", tc.want)
			}
		})
	}
}

func TestUnsupportedFlagErrorRedactsDirectValue(t *testing.T) {
	wantError(t, &UnsupportedFlagError{"-test.extra"}, "store-runner: FAIL unsupported test flag <unknown>")
}

func TestRunPatternAndPlan(t *testing.T) {
	names := []string{"TestA", "Fuzz.x+[v]$"}
	workers := plan(names, 1, map[string]time.Duration{"TestA": time.Second})
	if len(workers) != 1 || !slices.Equal(workers[0], names) {
		t.Fatalf("single-worker plan = %v, want original ordering", workers)
	}
	pattern := RunPattern(workers[0])
	const want = `^(TestA|Fuzz\.x\+\[v\]\$)$`
	if pattern != want {
		t.Fatalf("run pattern = %q, want %q", pattern, want)
	}
	matcher := regexp.MustCompile(pattern)
	if !matcher.MatchString(names[1]) || matcher.MatchString("prefixTestA") || matcher.MatchString("TestAExtra") {
		t.Fatal("run pattern did not select exactly the listed names")
	}
	workers[0][0] = "TestOther"
	if !strings.HasPrefix(names[0], "TestA") {
		t.Fatal("worker plan mutated its input")
	}
	if plan(names, 2, nil) != nil {
		t.Fatal("multi-worker planning is not implemented")
	}
	if plan(names, 0, nil) != nil {
		t.Fatal("zero-worker planning must refuse")
	}
}
