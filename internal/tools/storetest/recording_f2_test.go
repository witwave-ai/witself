package main

import (
	"strings"
	"testing"
)

// Go 1.27.4, go test -json -shuffle=281126 -count=1. Only timestamps were
// removed. The parallel skip logs with t.Log, calls t.Parallel, prints the
// indented post_cont line with fmt.Println, then calls t.SkipNow. The mapped
// skip uses "//line  one-space:12". The parallel parent calls t.Run after
// returning from t.Parallel.
const recordedParallelAndMapped = `{"Action":"start","Package":"example.test/storefixture"}
{"Action":"output","Package":"example.test/storefixture","Output":"-test.shuffle 281126\n"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestPausedSkip"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPausedSkip","Output":"=== RUN   TestPausedSkip\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPausedSkip","Output":"    recording_test.go:9: NOT RUN pre_pause\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPausedSkip","Output":"=== PAUSE TestPausedSkip\n","OutputType":"frame"}
{"Action":"pause","Package":"example.test/storefixture","Test":"TestPausedSkip"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestLeadingSpace"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestLeadingSpace","Output":"=== RUN   TestLeadingSpace\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestLeadingSpace","Output":"     one-space:12: NOT RUN leading_space\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestLeadingSpace","Output":"--- SKIP: TestLeadingSpace (0.00s)\n","OutputType":"frame"}
{"Action":"skip","Package":"example.test/storefixture","Test":"TestLeadingSpace","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"TestPausedParent"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPausedParent","Output":"=== RUN   TestPausedParent\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPausedParent","Output":"=== PAUSE TestPausedParent\n","OutputType":"frame"}
{"Action":"pause","Package":"example.test/storefixture","Test":"TestPausedParent"}
{"Action":"cont","Package":"example.test/storefixture","Test":"TestPausedSkip"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPausedSkip","Output":"=== CONT  TestPausedSkip\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPausedSkip","Output":"        NOT RUN post_cont\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPausedSkip","Output":"--- SKIP: TestPausedSkip (0.00s)\n","OutputType":"frame"}
{"Action":"skip","Package":"example.test/storefixture","Test":"TestPausedSkip","Elapsed":0}
{"Action":"cont","Package":"example.test/storefixture","Test":"TestPausedParent"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPausedParent","Output":"=== CONT  TestPausedParent\n","OutputType":"frame"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestPausedParent/child"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPausedParent/child","Output":"=== RUN   TestPausedParent/child\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPausedParent/child","Output":"--- PASS: TestPausedParent/child (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestPausedParent/child","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPausedParent","Output":"--- PASS: TestPausedParent (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestPausedParent","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Output":"PASS\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Output":"ok  \texample.test/storefixture\t0.001s\n"}
{"Action":"pass","Package":"example.test/storefixture","Elapsed":0.002}
`

func TestRecordedParallelAndMapped(t *testing.T) {
	const fixturePackage = "example.test/storefixture"
	raw := []byte(recordedParallelAndMapped)
	events, err := ParseEvents(raw)
	if err != nil {
		t.Fatal(err)
	}
	listed := []string{"TestPausedSkip", "TestLeadingSpace", "TestPausedParent"}
	ledger, err := Account(fixturePackage, listed, events, 0, recordedShuffleSeed)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("source_name_begins_with_space", func(t *testing.T) {
		if got := FormatLedger(ledger, recordedShuffleSeed, 0, 0, 0, 0); !strings.Contains(got, "TestLeadingSpace: NOT RUN leading_space\n") {
			t.Fatal("leading-space source name lost the recorded skip text")
		}
	})
	t.Run("indented_output_is_raw", func(t *testing.T) {
		if got := FormatLedger(ledger, recordedShuffleSeed, 0, 0, 0, 0); !strings.Contains(got, "TestPausedSkip: NOT RUN pre_pause\n") {
			t.Fatal("indented raw output changed the recorded skip text")
		}
		changed := strings.Replace(recordedParallelAndMapped, "NOT RUN post_cont", "NOT RUN changed", 1)
		_, err := Compare(raw, []byte(changed), nil, nil)
		wantError(t, err, "store-runner: compare: NOT RUN diagnostics differ: package output")
	})
	t.Run("owner_active_after_continue", func(t *testing.T) {
		if ledger.Top != (counts{pass: 1, skip: 2}) || ledger.Sub != (counts{pass: 1}) {
			t.Fatalf("top/sub counts = %v/%v, want 1 pass 2 skip / 1 pass", ledger.Top, ledger.Sub)
		}
		assertRecordedStatuses(t, ledger, map[string]string{
			"TestPausedSkip": "skip", "TestLeadingSpace": "skip",
			"TestPausedParent": "pass", "TestPausedParent/child": "pass",
		})
		_, err := Compare(raw, raw, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
	})
}
