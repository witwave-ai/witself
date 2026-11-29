package main

import (
	"strings"
	"testing"
)

// Go 1.27.4, go test -json -shuffle=281126 -count=1 -parallel=2.
// Only timestamps were removed. The printer calls t.Attr and t.Parallel,
// yields with runtime.Gosched, then prints with fmt.Println. Its peer calls
// t.Parallel and runtime.Gosched, then returns. The first of three runs
// attributed the raw line to the peer. The third attributed it to the printer.
const recordedRawOnPeer = `{"Action":"start","Package":"example.test/storefixture"}
{"Action":"output","Package":"example.test/storefixture","Output":"-test.shuffle 281126\n"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestParallelDiagnostics"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics","Output":"=== RUN   TestParallelDiagnostics\n","OutputType":"frame"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/printer"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/printer","Output":"=== RUN   TestParallelDiagnostics/printer\n","OutputType":"frame"}
{"Action":"attr","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/printer","Key":"fixture","Value":"raw-diagnostic"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/printer","Output":"=== ATTR  TestParallelDiagnostics/printer fixture raw-diagnostic\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/printer","Output":"=== PAUSE TestParallelDiagnostics/printer\n","OutputType":"frame"}
{"Action":"pause","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/printer"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/peer"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/peer","Output":"=== RUN   TestParallelDiagnostics/peer\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/peer","Output":"=== PAUSE TestParallelDiagnostics/peer\n","OutputType":"frame"}
{"Action":"pause","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/peer"}
{"Action":"cont","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/printer"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/printer","Output":"=== CONT  TestParallelDiagnostics/printer\n","OutputType":"frame"}
{"Action":"cont","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/peer"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/peer","Output":"=== CONT  TestParallelDiagnostics/peer\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/peer","Output":"--- PASS: TestParallelDiagnostics/peer (0.00s)\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/peer","Output":"NOT RUN raw_parallel\n"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/peer","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/printer","Output":"--- PASS: TestParallelDiagnostics/printer (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/printer","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics","Output":"--- PASS: TestParallelDiagnostics (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestParallelDiagnostics","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Output":"PASS\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Output":"ok  \texample.test/storefixture\t0.001s\n"}
{"Action":"pass","Package":"example.test/storefixture","Elapsed":0.002}
`

const recordedRawOnPrinter = `{"Action":"start","Package":"example.test/storefixture"}
{"Action":"output","Package":"example.test/storefixture","Output":"-test.shuffle 281126\n"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestParallelDiagnostics"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics","Output":"=== RUN   TestParallelDiagnostics\n","OutputType":"frame"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/printer"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/printer","Output":"=== RUN   TestParallelDiagnostics/printer\n","OutputType":"frame"}
{"Action":"attr","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/printer","Key":"fixture","Value":"raw-diagnostic"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/printer","Output":"=== ATTR  TestParallelDiagnostics/printer fixture raw-diagnostic\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/printer","Output":"=== PAUSE TestParallelDiagnostics/printer\n","OutputType":"frame"}
{"Action":"pause","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/printer"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/peer"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/peer","Output":"=== RUN   TestParallelDiagnostics/peer\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/peer","Output":"=== PAUSE TestParallelDiagnostics/peer\n","OutputType":"frame"}
{"Action":"pause","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/peer"}
{"Action":"cont","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/printer"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/printer","Output":"=== CONT  TestParallelDiagnostics/printer\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/printer","Output":"NOT RUN raw_parallel\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/printer","Output":"--- PASS: TestParallelDiagnostics/printer (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/printer","Elapsed":0}
{"Action":"cont","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/peer"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/peer","Output":"=== CONT  TestParallelDiagnostics/peer\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/peer","Output":"--- PASS: TestParallelDiagnostics/peer (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestParallelDiagnostics/peer","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelDiagnostics","Output":"--- PASS: TestParallelDiagnostics (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestParallelDiagnostics","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Output":"PASS\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Output":"ok  \texample.test/storefixture\t0.001s\n"}
{"Action":"pass","Package":"example.test/storefixture","Elapsed":0.002}
`

// Go 1.27.4 under the same shuffle seed, with a direct t.Skip("").
const recordedEmptySkip = `{"Action":"start","Package":"example.test/storefixture"}
{"Action":"output","Package":"example.test/storefixture","Output":"-test.shuffle 281126\n"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestEmptySkip"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestEmptySkip","Output":"=== RUN   TestEmptySkip\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestEmptySkip","Output":"    recording_test.go:23: \n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestEmptySkip","Output":"--- SKIP: TestEmptySkip (0.00s)\n","OutputType":"frame"}
{"Action":"skip","Package":"example.test/storefixture","Test":"TestEmptySkip","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Output":"PASS\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Output":"ok  \texample.test/storefixture\t0.001s\n"}
{"Action":"pass","Package":"example.test/storefixture","Elapsed":0.001}
`

func TestRecordedParallelDiagnostics(t *testing.T) {
	const pkg = "example.test/storefixture"
	const parent = "TestParallelDiagnostics"
	const peer = parent + "/peer"
	const printer = parent + "/printer"

	captures := []struct {
		name, stream, attribution string
	}{
		{"peer", recordedRawOnPeer, peer},
		{"printer", recordedRawOnPrinter, printer},
	}
	for _, capture := range captures {
		t.Run(capture.name, func(t *testing.T) {
			events, err := ParseEvents([]byte(capture.stream))
			if err != nil {
				t.Fatal(err)
			}
			ledger, err := Account(pkg, []string{parent}, events, 0, recordedShuffleSeed)
			if err != nil {
				t.Fatal(err)
			}
			if ledger.Top != (counts{pass: 1}) || ledger.Sub != (counts{pass: 2}) {
				t.Fatalf("top/sub counts = %v/%v, want 1 pass / 2 passes", ledger.Top, ledger.Sub)
			}
			assertRecordedStatuses(t, ledger, map[string]string{parent: "pass", peer: "pass", printer: "pass"})
			attribution := ""
			for _, event := range events {
				if event.Output == "NOT RUN raw_parallel\n" {
					attribution = event.Test
				}
			}
			if attribution != capture.attribution {
				t.Fatalf("converter attributed raw diagnostic to %q, want %q", attribution, capture.attribution)
			}
		})
	}

	t.Run("raw_attribution_does_not_break_parity", func(t *testing.T) {
		_, err := Compare([]byte(recordedRawOnPeer), []byte(recordedRawOnPrinter), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		changed := strings.Replace(recordedRawOnPrinter, "NOT RUN raw_parallel", "NOT RUN changed", 1)
		_, err = Compare([]byte(recordedRawOnPeer), []byte(changed), nil, nil)
		wantError(t, err, "store-runner: compare: NOT RUN diagnostics differ: package output")
	})

	rows := []struct {
		action, test, want string
	}{
		{"attr", printer, "store-runner: FAIL subtest without result: a subtest of TestParallelDiagnostics (event 5) (not started; worker exited 0)"},
		{"pause", peer, "store-runner: FAIL subtest without result: a subtest of TestParallelDiagnostics (event 11) (not started; worker exited 0)"},
	}
	for _, row := range rows {
		t.Run(row.action+"_only_still_observes_child", func(t *testing.T) {
			events, err := ParseEvents([]byte(recordedRawOnPeer))
			if err != nil {
				t.Fatal(err)
			}
			var remaining []Event
			for _, event := range events {
				if event.Test != row.test || event.Action == row.action {
					remaining = append(remaining, event)
				}
			}
			_, err = Account(pkg, []string{parent}, remaining, 0, recordedShuffleSeed)
			wantError(t, err, row.want)
		})
	}
}

func TestRecordedEmptySkip(t *testing.T) {
	const pkg = "example.test/storefixture"
	events, err := ParseEvents([]byte(recordedEmptySkip))
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := Account(pkg, []string{"TestEmptySkip"}, events, 0, recordedShuffleSeed)
	if err != nil {
		t.Fatal(err)
	}
	if got := FormatLedger(ledger, recordedShuffleSeed, 0, 0, 0, 0); !strings.Contains(got, "TestEmptySkip: (text withheld, 0 bytes)\n") {
		t.Fatal("empty t.Skip log was not retained")
	}
	without := strings.Replace(recordedEmptySkip, `{"Action":"output","Package":"example.test/storefixture","Test":"TestEmptySkip","Output":"    recording_test.go:23: \n"}`+"\n", "", 1)
	events, err = ParseEvents([]byte(without))
	if err != nil {
		t.Fatal(err)
	}
	ledger, err = Account(pkg, []string{"TestEmptySkip"}, events, 0, recordedShuffleSeed)
	if err != nil {
		t.Fatal(err)
	}
	if got := FormatLedger(ledger, recordedShuffleSeed, 0, 0, 0, 0); !strings.Contains(got, "TestEmptySkip: (no reason)\n") {
		t.Fatal("absent skip log was reported as present")
	}
	_, err = Compare([]byte(recordedEmptySkip), []byte(without), nil, nil)
	wantError(t, err, "store-runner: compare: skip text differs: TestEmptySkip")
}
