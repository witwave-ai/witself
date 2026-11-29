package main

import (
	"crypto/sha256"
	"testing"
)

func TestRecordedParallelIndentedOutput(t *testing.T) {
	const pkg = "example.test/storefixture"
	const diagnostic = "TestParallelIndentedDiagnostic"
	const skipped = "TestParallelIndentedSkip"

	t.Run("parity", func(t *testing.T) {
		_, err := Compare([]byte(recordedIndentedLeftLast), []byte(recordedIndentedRightLast), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
	})

	captures := []struct {
		last, stream string
	}{
		{"left", recordedIndentedLeftLast},
		{"right", recordedIndentedRightLast},
	}
	for _, capture := range captures {
		t.Run(capture.last+"_last", func(t *testing.T) {
			events, err := ParseEvents([]byte(capture.stream))
			if err != nil {
				t.Fatal(err)
			}
			var diagnosticOwner, skipOwner string
			for _, event := range events {
				switch event.Output {
				case "        NOT RUN x\n":
					diagnosticOwner = event.Test
				case "        unrelated raw text\n":
					skipOwner = event.Test
				}
			}
			if diagnosticOwner != diagnostic+"/"+capture.last || skipOwner != skipped+"/"+capture.last {
				t.Fatalf("raw output attributed to %q and %q, want both on %s", diagnosticOwner, skipOwner, capture.last)
			}

			ledger, err := Account(pkg, []string{diagnostic, skipped}, events, 0, recordedShuffleSeed)
			if err != nil {
				t.Fatal(err)
			}
			if ledger.Top != (counts{pass: 2}) || ledger.Sub != (counts{pass: 2, skip: 2}) {
				t.Fatalf("top/sub counts = %v/%v, want 2 passes / 2 passes and 2 skips", ledger.Top, ledger.Sub)
			}
			assertRecordedStatuses(t, ledger, map[string]string{
				diagnostic: "pass", diagnostic + "/left": "pass", diagnostic + "/right": "pass",
				skipped: "pass", skipped + "/left": "skip", skipped + "/right": "skip",
			})
			if ledger.rawNotRun.count != 1 || ledger.rawNotRun.sum != sha256.Sum256([]byte("NOT RUN x")) {
				t.Errorf("package NOT RUN count = %d, want one diagnostic with the digest of NOT RUN x", ledger.rawNotRun.count)
			}
			for _, side := range []string{"left", "right"} {
				result := ledger.Tests[skipped+"/"+side]
				want := "fixture log from " + side
				if got := string(result.skip.prefix); !result.skipPresent || got != want {
					t.Errorf("skip text for %s = %q (present %t), want %q", side, got, result.skipPresent, want)
				}
			}
		})
	}
}

// Go 1.27.4, go test -json -shuffle=281126 -count=1 -parallel=2.
// In each fixture test, both children call t.Parallel and one t.Log.
// Channels choose which logs last and let a separate goroutine print the raw
// line after both logs. Neither child can return or call SkipNow before the
// raw line is printed. The -right-last flag reverses the logging order.
// Only event timestamps were removed.
const recordedIndentedLeftLast = `{"Action":"start","Package":"example.test/storefixture"}
{"Action":"output","Package":"example.test/storefixture","Output":"-test.shuffle 281126\n"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic","Output":"=== RUN   TestParallelIndentedDiagnostic\n","OutputType":"frame"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/left"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/left","Output":"=== RUN   TestParallelIndentedDiagnostic/left\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/left","Output":"=== PAUSE TestParallelIndentedDiagnostic/left\n","OutputType":"frame"}
{"Action":"pause","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/left"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/right"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/right","Output":"=== RUN   TestParallelIndentedDiagnostic/right\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/right","Output":"=== PAUSE TestParallelIndentedDiagnostic/right\n","OutputType":"frame"}
{"Action":"pause","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/right"}
{"Action":"cont","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/left"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/left","Output":"=== CONT  TestParallelIndentedDiagnostic/left\n","OutputType":"frame"}
{"Action":"cont","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/right"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/right","Output":"=== CONT  TestParallelIndentedDiagnostic/right\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/right","Output":"    recording_test.go:35: fixture log from right\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/left","Output":"    recording_test.go:35: fixture log from left\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/left","Output":"        NOT RUN x\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/right","Output":"--- PASS: TestParallelIndentedDiagnostic/right (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/right","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/left","Output":"--- PASS: TestParallelIndentedDiagnostic/left (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/left","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic","Output":"--- PASS: TestParallelIndentedDiagnostic (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip","Output":"=== RUN   TestParallelIndentedSkip\n","OutputType":"frame"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/left"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/left","Output":"=== RUN   TestParallelIndentedSkip/left\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/left","Output":"=== PAUSE TestParallelIndentedSkip/left\n","OutputType":"frame"}
{"Action":"pause","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/left"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/right"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/right","Output":"=== RUN   TestParallelIndentedSkip/right\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/right","Output":"=== PAUSE TestParallelIndentedSkip/right\n","OutputType":"frame"}
{"Action":"pause","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/right"}
{"Action":"cont","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/left"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/left","Output":"=== CONT  TestParallelIndentedSkip/left\n","OutputType":"frame"}
{"Action":"cont","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/right"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/right","Output":"=== CONT  TestParallelIndentedSkip/right\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/right","Output":"    recording_test.go:35: fixture log from right\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/left","Output":"    recording_test.go:35: fixture log from left\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/left","Output":"        unrelated raw text\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/right","Output":"--- SKIP: TestParallelIndentedSkip/right (0.00s)\n","OutputType":"frame"}
{"Action":"skip","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/right","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/left","Output":"--- SKIP: TestParallelIndentedSkip/left (0.00s)\n","OutputType":"frame"}
{"Action":"skip","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/left","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip","Output":"--- PASS: TestParallelIndentedSkip (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Output":"PASS\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Output":"ok  \texample.test/storefixture\t0.001s\n"}
{"Action":"pass","Package":"example.test/storefixture","Elapsed":0.002}
`

const recordedIndentedRightLast = `{"Action":"start","Package":"example.test/storefixture"}
{"Action":"output","Package":"example.test/storefixture","Output":"-test.shuffle 281126\n"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic","Output":"=== RUN   TestParallelIndentedDiagnostic\n","OutputType":"frame"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/left"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/left","Output":"=== RUN   TestParallelIndentedDiagnostic/left\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/left","Output":"=== PAUSE TestParallelIndentedDiagnostic/left\n","OutputType":"frame"}
{"Action":"pause","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/left"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/right"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/right","Output":"=== RUN   TestParallelIndentedDiagnostic/right\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/right","Output":"=== PAUSE TestParallelIndentedDiagnostic/right\n","OutputType":"frame"}
{"Action":"pause","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/right"}
{"Action":"cont","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/left"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/left","Output":"=== CONT  TestParallelIndentedDiagnostic/left\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/left","Output":"    recording_test.go:35: fixture log from left\n"}
{"Action":"cont","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/right"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/right","Output":"=== CONT  TestParallelIndentedDiagnostic/right\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/right","Output":"    recording_test.go:35: fixture log from right\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/right","Output":"        NOT RUN x\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/left","Output":"--- PASS: TestParallelIndentedDiagnostic/left (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/left","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/right","Output":"--- PASS: TestParallelIndentedDiagnostic/right (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic/right","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic","Output":"--- PASS: TestParallelIndentedDiagnostic (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestParallelIndentedDiagnostic","Elapsed":0}
{"Action":"run","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip","Output":"=== RUN   TestParallelIndentedSkip\n","OutputType":"frame"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/left"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/left","Output":"=== RUN   TestParallelIndentedSkip/left\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/left","Output":"=== PAUSE TestParallelIndentedSkip/left\n","OutputType":"frame"}
{"Action":"pause","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/left"}
{"Action":"run","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/right"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/right","Output":"=== RUN   TestParallelIndentedSkip/right\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/right","Output":"=== PAUSE TestParallelIndentedSkip/right\n","OutputType":"frame"}
{"Action":"pause","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/right"}
{"Action":"cont","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/left"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/left","Output":"=== CONT  TestParallelIndentedSkip/left\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/left","Output":"    recording_test.go:35: fixture log from left\n"}
{"Action":"cont","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/right"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/right","Output":"=== CONT  TestParallelIndentedSkip/right\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/right","Output":"    recording_test.go:35: fixture log from right\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/right","Output":"        unrelated raw text\n"}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/left","Output":"--- SKIP: TestParallelIndentedSkip/left (0.00s)\n","OutputType":"frame"}
{"Action":"skip","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/left","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/right","Output":"--- SKIP: TestParallelIndentedSkip/right (0.00s)\n","OutputType":"frame"}
{"Action":"skip","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip/right","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip","Output":"--- PASS: TestParallelIndentedSkip (0.00s)\n","OutputType":"frame"}
{"Action":"pass","Package":"example.test/storefixture","Test":"TestParallelIndentedSkip","Elapsed":0}
{"Action":"output","Package":"example.test/storefixture","Output":"PASS\n","OutputType":"frame"}
{"Action":"output","Package":"example.test/storefixture","Output":"ok  \texample.test/storefixture\t0.001s\n"}
{"Action":"pass","Package":"example.test/storefixture","Elapsed":0.001}
`
