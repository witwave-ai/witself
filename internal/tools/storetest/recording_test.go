package main

import (
	"crypto/sha256"
	"slices"
	"strings"
	"testing"
)

const recordedShuffleSeed = 281126

func TestRecordedGoTestJSON(t *testing.T) {
	events, err := ParseEvents([]byte(recordedOrdinary))
	if err != nil {
		t.Fatal(err)
	}
	listed := []string{"TestPass", "TestFail", "TestSkip", "TestDiagnostics", "TestNested", "TestSeedText"}
	ledger, err := Account("example.test/storefixture", listed, events, 1, recordedShuffleSeed)
	if err != nil {
		t.Fatal(err)
	}
	if ledger.Top != (counts{pass: 3, skip: 2, fail: 1}) ||
		ledger.Sub != (counts{pass: 5}) || ledger.ExitStatus != 1 {
		t.Fatalf("unexpected accounting: top %+v, sub %+v, exit %d", ledger.Top, ledger.Sub, ledger.ExitStatus)
	}
	assertRecordedStatuses(t, ledger, map[string]string{
		"TestPass":                   "pass",
		"TestFail":                   "fail",
		"TestSkip":                   "skip",
		"TestDiagnostics":            "skip",
		"TestNested":                 "pass",
		"TestNested/parent":          "pass",
		"TestNested/parent/child":    "pass",
		"TestNested/parent/parallel": "pass",
		"TestNested/literal/slash":   "pass",
		"TestNested/parent/literal":  "pass",
		"TestSeedText":               "pass",
	})
	if got := string(ledger.Tests["TestSkip"].skip.prefix); got != "fixture disabled" {
		t.Errorf("skip text = %q, want %q", got, "fixture disabled")
	}
	if got := string(ledger.Tests["TestDiagnostics"].skip.prefix); got != "separate skip reason" {
		t.Errorf("terminal skip text = %q, want %q", got, "separate skip reason")
	}
	wantDiagnostics := []string{"NOT RUN second prerequisite"}
	if got := ledger.Tests["TestDiagnostics"].notRun.prefixes; !slices.Equal(got, wantDiagnostics) {
		t.Errorf("NOT RUN diagnostics = %q, want %q", got, wantDiagnostics)
	}
	if ledger.rawNotRun.count != 1 || ledger.rawNotRun.sum != sha256.Sum256([]byte("NOT RUN first prerequisite")) {
		t.Error("package output lost the first prerequisite")
	}
}

func TestRecordedPanicGoTestJSON(t *testing.T) {
	events, err := ParseEvents([]byte(recordedPanic))
	if err != nil {
		t.Fatal(err)
	}
	listed := []string{"TestPass", "TestFail", "TestSkip", "TestDiagnostics", "TestNested", "TestSeedText", "TestPanic"}
	// The package command exits 1, and the converter records the test binary's exit of 2.
	ledger, err := Account("example.test/storefixture", listed, events, 2, recordedShuffleSeed)
	const want = "store-runner: FAIL missing result: TestFail (not started; worker exited 2)\n" +
		"store-runner: FAIL missing result: TestSkip (not started; worker exited 2)\n" +
		"store-runner: FAIL missing result: TestSeedText (not started; worker exited 2)"
	if err == nil || err.Error() != want {
		t.Fatalf("accounting error = %v, want %q", err, want)
	}
	if ledger.Top != (counts{pass: 2, skip: 1, fail: 1}) ||
		ledger.Sub != (counts{pass: 5}) || ledger.ExitStatus != 2 {
		t.Fatalf("unexpected panic accounting: top %+v, sub %+v, exit %d", ledger.Top, ledger.Sub, ledger.ExitStatus)
	}
	assertRecordedStatuses(t, ledger, map[string]string{
		"TestDiagnostics":            "skip",
		"TestPass":                   "pass",
		"TestNested":                 "pass",
		"TestNested/parent":          "pass",
		"TestNested/parent/child":    "pass",
		"TestNested/parent/parallel": "pass",
		"TestNested/literal/slash":   "pass",
		"TestNested/parent/literal":  "pass",
		"TestPanic":                  "fail",
	})
}

func assertRecordedStatuses(t *testing.T, ledger Ledger, want map[string]string) {
	t.Helper()
	completed := 0
	for _, got := range ledger.Tests {
		if got.status != "" {
			completed++
		}
	}
	if completed != len(want) {
		t.Fatalf("got %d results, want %d", completed, len(want))
	}
	for name, status := range want {
		got, ok := ledger.Tests[name]
		if !ok {
			t.Fatalf("no result for %s", name)
		}
		if got.status != status {
			t.Fatalf("result for %s = %q, want %q", name, got.status, status)
		}
	}
}

// Go 1.27.4 recordings from go test -json -count=1 -shuffle=281126
// in a neutral module. Timestamps and panic stack addresses/paths were removed.
const recordedOrdinary = `{"Action":"start","Package":"example.test/storefixture"}
{"Action":"output","Package":"example.test/storefixture","Output":"-test.shuffle 281126\n"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestFail"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestFail","Output":"=== RUN   TestFail\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestFail","Output":"    recording_test.go:10: intentional failure\n","OutputType":"error"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestFail","Output":"--- FAIL: TestFail (0.00s)\n","OutputType":"frame"}
{"Action":"fail","Package":"example.test/storefixture","Test":"TestFail","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"TestDiagnostics"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestDiagnostics","Output":"=== RUN   TestDiagnostics\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestDiagnostics","Output":"NOT RUN first prerequisite\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestDiagnostics","Output":"    recording_test.go:17: NOT RUN second prerequisite\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestDiagnostics","Output":"    recording_test.go:18: separate skip reason\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestDiagnostics","Output":"--- SKIP: TestDiagnostics (0.00s)\n","OutputType":"frame"}
{"Action":"skip","Package":"example.test/storefixture","Test":"TestDiagnostics","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"TestPass"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPass","Output":"=== RUN   TestPass\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPass","Output":"--- PASS: TestPass (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestPass","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"TestNested"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested","Output":"=== RUN   TestNested\n","OutputType":"frame"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestNested/parent"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/parent","Output":"=== RUN   TestNested/parent\n","OutputType":"frame"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestNested/parent/child"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/parent/child","Output":"=== RUN   TestNested/parent/child\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/parent/child","Output":"--- PASS: TestNested/parent/child (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestNested/parent/child","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"TestNested/parent/parallel"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/parent/parallel","Output":"=== RUN   TestNested/parent/parallel\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/parent/parallel","Output":"=== PAUSE TestNested/parent/parallel\n","OutputType":"frame"}
{"Action":"pause","Package":"example.test/storefixture","Test":"TestNested/parent/parallel"}
{"Action":"cont","Package":"example.test/storefixture","Test":"TestNested/parent/parallel"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/parent/parallel","Output":"=== CONT  TestNested/parent/parallel\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/parent/parallel","Output":"--- PASS: TestNested/parent/parallel (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestNested/parent/parallel","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/parent","Output":"--- PASS: TestNested/parent (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestNested/parent","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"TestNested/literal/slash"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/literal/slash","Output":"=== RUN   TestNested/literal/slash\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/literal/slash","Output":"--- PASS: TestNested/literal/slash (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestNested/literal/slash","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"TestNested/parent/literal"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/parent/literal","Output":"=== RUN   TestNested/parent/literal\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/parent/literal","Output":"--- PASS: TestNested/parent/literal (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestNested/parent/literal","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested","Output":"--- PASS: TestNested (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestNested","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"TestSkip"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestSkip","Output":"=== RUN   TestSkip\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestSkip","Output":"    recording_test.go:13: fixture disabled\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestSkip","Output":"--- SKIP: TestSkip (0.00s)\n","OutputType":"frame"}
{"Action":"skip","Package":"example.test/storefixture","Test":"TestSkip","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"TestSeedText"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestSeedText","Output":"=== RUN   TestSeedText\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestSeedText","Output":"-test.shuffle 281126\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestSeedText","Output":"--- PASS: TestSeedText (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestSeedText","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Output":"FAIL\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Output":"FAIL\texample.test/storefixture\t0.001s\n","OutputType":"frame"}
{"Action":"fail","Package":"example.test/storefixture","Elapsed":0.001}
`

const recordedPanic = `{"Action":"start","Package":"example.test/storefixture"}
{"Action":"output","Package":"example.test/storefixture","Output":"-test.shuffle 281126\n"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestDiagnostics"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestDiagnostics","Output":"=== RUN   TestDiagnostics\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestDiagnostics","Output":"NOT RUN first prerequisite\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestDiagnostics","Output":"    recording_test.go:17: NOT RUN second prerequisite\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestDiagnostics","Output":"    recording_test.go:18: separate skip reason\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestDiagnostics","Output":"--- SKIP: TestDiagnostics (0.00s)\n","OutputType":"frame"}
{"Action":"skip","Package":"example.test/storefixture","Test":"TestDiagnostics","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"TestPass"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPass","Output":"=== RUN   TestPass\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPass","Output":"--- PASS: TestPass (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestPass","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"TestNested"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested","Output":"=== RUN   TestNested\n","OutputType":"frame"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestNested/parent"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/parent","Output":"=== RUN   TestNested/parent\n","OutputType":"frame"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestNested/parent/child"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/parent/child","Output":"=== RUN   TestNested/parent/child\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/parent/child","Output":"--- PASS: TestNested/parent/child (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestNested/parent/child","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"TestNested/parent/parallel"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/parent/parallel","Output":"=== RUN   TestNested/parent/parallel\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/parent/parallel","Output":"=== PAUSE TestNested/parent/parallel\n","OutputType":"frame"}
{"Action":"pause","Package":"example.test/storefixture","Test":"TestNested/parent/parallel"}
{"Action":"cont","Package":"example.test/storefixture","Test":"TestNested/parent/parallel"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/parent/parallel","Output":"=== CONT  TestNested/parent/parallel\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/parent/parallel","Output":"--- PASS: TestNested/parent/parallel (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestNested/parent/parallel","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/parent","Output":"--- PASS: TestNested/parent (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestNested/parent","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"TestNested/literal/slash"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/literal/slash","Output":"=== RUN   TestNested/literal/slash\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/literal/slash","Output":"--- PASS: TestNested/literal/slash (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestNested/literal/slash","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"TestNested/parent/literal"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/parent/literal","Output":"=== RUN   TestNested/parent/literal\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested/parent/literal","Output":"--- PASS: TestNested/parent/literal (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestNested/parent/literal","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Test":"TestNested","Output":"--- PASS: TestNested (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestNested","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"TestPanic"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPanic","Output":"=== RUN   TestPanic\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPanic","Output":"--- FAIL: TestPanic (0.00s)\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPanic","Output":"panic: fixture panic [recovered, repanicked]\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPanic","Output":"\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPanic","Output":"goroutine 15 [running]:\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPanic","Output":"testing.tRunner.func1.2({0x0, 0x0})\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPanic","Output":"\t/fixture/src/testing/testing.go:2125 +0x0\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPanic","Output":"testing.tRunner.func1()\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPanic","Output":"\t/fixture/src/testing/testing.go:2128 +0x0\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPanic","Output":"panic({0x0?, 0x0?})\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPanic","Output":"\t/fixture/src/runtime/panic.go:859 +0x0\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPanic","Output":"example.test/storefixture.TestPanic(0x0?)\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPanic","Output":"\t/fixture/panic_test.go:6 +0x0\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPanic","Output":"testing.tRunner(0x0, 0x0)\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPanic","Output":"\t/fixture/src/testing/testing.go:2195 +0x0\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPanic","Output":"created by testing.(*T).Run in goroutine 1\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestPanic","Output":"\t/fixture/src/testing/testing.go:2260 +0x0\n"}
{"Action":"fail","Package":"example.test/storefixture","Test":"TestPanic","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Output":"FAIL\texample.test/storefixture\t0.003s\n","OutputType":"frame"}
{"Action":"fail","Package":"example.test/storefixture","Elapsed":0.004}
`

// Three edge runs also have elapsed times normalized. B differs from A only
// at the skip's source line, and C differs from B only at the skip's last byte.
// Keep the changed recorded fragments separately to avoid repeating the stream.
const recordedEdgesA = `{"Action":"start","Package":"example.test/storefixture"}
{"Action":"output","Package":"example.test/storefixture","Output":"-test.shuffle 281126\n"}
{"Action":"output","Package":"example.test/storefixture","Output":"-test.shuffle 281126\n"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestÉclair"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestÉclair","Output":"=== RUN   TestÉclair\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestÉclair","Output":"--- PASS: TestÉclair (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestÉclair","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"TestLong"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestLong","Output":"=== RUN   TestLong\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestLong","Output":"    edge_test.go:30: xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestLong","Output":"xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxa\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestLong","Output":"--- SKIP: TestLong (0.00s)\n","OutputType":"frame"}
{"Action":"skip","Package":"example.test/storefixture","Test":"TestLong","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"TestSibling"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestSibling","Output":"=== RUN   TestSibling\n","OutputType":"frame"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestSibling/a"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestSibling/a","Output":"=== RUN   TestSibling/a\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestSibling/a","Output":"=== PAUSE TestSibling/a\n","OutputType":"frame"}
{"Action":"pause","Package":"example.test/storefixture","Test":"TestSibling/a"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestSibling/a/b"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestSibling/a/b","Output":"=== RUN   TestSibling/a/b\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestSibling/a/b","Output":"=== PAUSE TestSibling/a/b\n","OutputType":"frame"}
{"Action":"pause","Package":"example.test/storefixture","Test":"TestSibling/a/b"}
{"Action":"cont","Package":"example.test/storefixture","Test":"TestSibling/a"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestSibling/a","Output":"=== CONT  TestSibling/a\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestSibling/a","Output":"--- PASS: TestSibling/a (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestSibling/a","Elapsed":0}
{"Action":"cont","Package":"example.test/storefixture","Test":"TestSibling/a/b"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestSibling/a/b","Output":"=== CONT  TestSibling/a/b\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestSibling/a/b","Output":"--- PASS: TestSibling/a/b (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestSibling/a/b","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Test":"TestSibling","Output":"--- PASS: TestSibling (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestSibling","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"TestMapped"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestMapped","Output":"=== RUN   TestMapped\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestMapped","Output":"    renamed:52: NOT RUN check_2\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestMapped","Output":"--- SKIP: TestMapped (0.00s)\n","OutputType":"frame"}
{"Action":"skip","Package":"example.test/storefixture","Test":"TestMapped","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"Example"}
{"Action":"output","Package":"example.test/storefixture","Test":"Example","Output":"=== RUN   Example\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"Example","Output":"--- PASS: Example (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"Example","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Output":"PASS\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Output":"ok  \texample.test/storefixture\t0.001s\n"}
{"Action":"pass","Package":"example.test/storefixture","Elapsed":0}
`

const recordedEdgesALongFirst = `{"Action":"output","Package":"example.test/storefixture","Test":"TestLong","Output":"    edge_test.go:30: xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"}
`

const recordedEdgesALongLast = `{"Action":"output","Package":"example.test/storefixture","Test":"TestLong","Output":"xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxa\n"}
`

const recordedEdgesBLongFirst = `{"Action":"output","Package":"example.test/storefixture","Test":"TestLong","Output":"    edge_test.go:130: xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"}
`

const recordedEdgesBLongLast = `{"Action":"output","Package":"example.test/storefixture","Test":"TestLong","Output":"xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxa\n"}
`

const recordedEdgesCLongLast = `{"Action":"output","Package":"example.test/storefixture","Test":"TestLong","Output":"xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxz\n"}
`

const recordedMappedNames = `{"Action":"start","Package":"example.test/storefixture"}
{"Action":"output","Package":"example.test/storefixture","Output":"-test.shuffle 281126\n"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestSpace"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestSpace","Output":"=== RUN   TestSpace\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestSpace","Output":"    spaced name:12: fixture reason\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestSpace","Output":"--- SKIP: TestSpace (0.00s)\n","OutputType":"frame"}
{"Action":"skip","Package":"example.test/storefixture","Test":"TestSpace","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"TestColon"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestColon","Output":"=== RUN   TestColon\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestColon","Output":"    odd:name:12: another fixture reason\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestColon","Output":"--- SKIP: TestColon (0.00s)\n","OutputType":"frame"}
{"Action":"skip","Package":"example.test/storefixture","Test":"TestColon","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Output":"PASS\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Output":"ok  \texample.test/storefixture\t0.001s\n"}
{"Action":"pass","Package":"example.test/storefixture","Elapsed":0.002}
`

// First five events of a passing Go run with a 4,075-byte child name.
const recordedLongNamePrefix = `{"Action":"start","Package":"example.test/storefixture"}
{"Action":"output","Package":"example.test/storefixture","Output":"-test.shuffle 281126\n"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestLongName"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestLongName","Output":"=== RUN   TestLongName\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestLongName","Output":"\u0016=== RUN   TestLongName/xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"}
`

func TestRecordedGoEdges(t *testing.T) {
	const fixturePackage = "example.test/storefixture"
	listed := []string{"TestÉclair", "TestLong", "TestSibling", "TestMapped", "Example"}
	events, err := ParseEvents([]byte(recordedEdgesA))
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := Account(fixturePackage, listed, events, 0, recordedShuffleSeed)
	if err != nil {
		t.Fatal(err)
	}
	if ledger.Top != (counts{pass: 3, skip: 2}) || ledger.Sub != (counts{pass: 2}) {
		t.Fatalf("top/sub counts = %v/%v, want 3 pass 2 skip / 2 pass", ledger.Top, ledger.Sub)
	}
	assertRecordedStatuses(t, ledger, map[string]string{
		"TestÉclair": "pass", "TestLong": "skip", "TestMapped": "skip", "Example": "pass",
		"TestSibling": "pass", "TestSibling/a": "pass", "TestSibling/a/b": "pass",
	})
	if got := string(ledger.Tests["TestLong"].skip.prefix); got != strings.Repeat("x", 1120)+"a" {
		t.Fatalf("recorded long skip length %d or content wrong", len(got))
	}
	if got := string(ledger.Tests["TestMapped"].skip.prefix); got != "NOT RUN check_2" {
		t.Fatalf("mapped skip = %q", got)
	}
}

func TestRecordedGoLongSkipComparison(t *testing.T) {
	b := strings.NewReplacer(recordedEdgesALongFirst, recordedEdgesBLongFirst,
		recordedEdgesALongLast, recordedEdgesBLongLast).Replace(recordedEdgesA)
	c := strings.Replace(b, recordedEdgesBLongLast, recordedEdgesCLongLast, 1)
	if b == recordedEdgesA || c == b {
		t.Fatal("recorded event replacement did not take effect")
	}
	t.Run("different-line-same-text", func(t *testing.T) {
		diagnostics, err := Compare([]byte(recordedEdgesA), []byte(b), nil, nil)
		if len(diagnostics) != 0 || err != nil {
			t.Fatalf("equal reassembled skips differed: %v, %v", diagnostics, err)
		}
	})
	t.Run("last-byte-differs", func(t *testing.T) {
		_, err := Compare([]byte(b), []byte(c), nil, nil)
		wantError(t, err, "store-runner: compare: skip text differs: TestLong")
	})
}

func TestRecordedGoMappedNames(t *testing.T) {
	events, err := ParseEvents([]byte(recordedMappedNames))
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := Account("example.test/storefixture", []string{"TestSpace", "TestColon"}, events, 0, recordedShuffleSeed)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(ledger.Tests["TestSpace"].skip.prefix); got != "fixture reason" {
		t.Fatalf("space in filename lost skip text: %q", got)
	}
	if got := string(ledger.Tests["TestColon"].skip.prefix); got != "another fixture reason" {
		t.Fatalf("colon in filename lost skip text: %q", got)
	}
}

func TestRecordedGoUnconvertedFrame(t *testing.T) {
	events, err := ParseEvents([]byte(recordedLongNamePrefix))
	if err != nil {
		t.Fatal(err)
	}
	_, err = Account("example.test/storefixture", []string{"TestLongName"}, events, 0, recordedShuffleSeed)
	wantError(t, err, "store-runner: FAIL events: unconverted frame at event 5")
}
