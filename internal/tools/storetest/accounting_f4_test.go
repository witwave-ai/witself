package main

import "testing"

func TestF4LedgerFailures(t *testing.T) {
	for _, row := range []struct {
		name   string
		listed []string
		events []Event
		exit   int
		want   string
	}{
		{"first observation of unfinished subtest", []string{"TestA"}, seeded(
			event("run", "TestA"), output("TestA/child", "early output\n"),
			event("run", "TestA/child"), event("pass", "TestA"), event("pass", "")), 0,
			"subtest without result: a subtest of TestA (event 4) (started, no result; worker exited 0)"},
		{"package failure with only skipped tests", []string{"TestA"}, seeded(
			event("run", "TestA"), event("skip", "TestA"), event("fail", "")), 1,
			"worker exited 1 after every test passed"},
		{"missing listed test with nonzero exit", []string{"TestA", "TestB"}, seeded(
			event("run", "TestA"), event("pass", "TestA"), event("fail", "")), 1,
			"missing result: TestB (not started; worker exited 1)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := Account("fixture", row.listed, row.events, row.exit, fixtureSeed)
			wantError(t, err, "store-runner: FAIL "+row.want)
		})
	}
}

func TestF4PackagePassWithTwoFailedTests(t *testing.T) {
	events := seeded(event("run", "TestA"), event("fail", "TestA"),
		event("run", "TestB"), event("fail", "TestB"), event("pass", ""))
	_, err := Account("fixture", []string{"TestA", "TestB"}, events, 0, fixtureSeed)
	wantError(t, err, "store-runner: FAIL package passed with failed tests")
	stream := parityJSON(events...)
	_, err = Compare(stream, stream, nil, nil)
	assertParityError(t, err, "store-runner: compare: invalid event stream A")
}
