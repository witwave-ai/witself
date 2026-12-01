//go:build !windows

package main

import (
	"bytes"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestExecFanoutWireBytes(t *testing.T) {
	f := newFanoutFixture(t)
	clocks := regexp.MustCompile(`(\(|worker-wall=)[0-9]+(?:\.[0-9]+)?(?:ms|µs|ns|s)\b`)
	for _, tc := range []struct {
		name, scenario, want string
		marked               bool
		status               int
	}{
		{name: "text_pass", scenario: "pass", want: textPassWire},
		{name: "text_fail", scenario: "fail-slot", status: 1, want: textFailWire},
		{name: "marked_pass", scenario: "pass", marked: true, want: markedPassWire},
		{name: "marked_fail", scenario: "fail-slot", marked: true, status: 1, want: markedFailWire},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newFanoutRun(t, f)
			r.scenario, r.json = tc.scenario, tc.marked
			cmd := r.fanoutCommand(t)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			raw, err := cmd.Output()
			if got := completedProcess(raw, err).status; got != tc.status {
				t.Fatalf("wire exit = %d, want %d", got, tc.status)
			}
			got := clocks.ReplaceAllString(string(raw), "${1}<clock>")
			if got != tc.want {
				t.Fatalf("wire bytes = %q; want %q", got, tc.want)
			}
			if stderr.Len() != 0 {
				t.Fatal("fan-out wire emitted stderr")
			}
			if !tc.marked {
				checkFanoutTextControls(t, raw)
			}
		})
	}
	t.Run("fixture_controls", func(t *testing.T) {
		r := newFanoutRun(t, f)
		r.scenario = "wire-controls"
		out := r.run(t, r.fanoutCommand(t), 0)
		const fixtureLine = "fixture controls: \x01\x0e\x0f\n"
		if strings.Count(out, fixtureLine) != 1 {
			t.Fatalf("plain wire lost or rewrote fixture controls: %q", out)
		}
		checkFanoutTextControls(t, []byte(strings.Replace(out, fixtureLine, "", 1)))
	})
}

func checkFanoutTextControls(t *testing.T, output []byte) {
	t.Helper()
	for i, b := range output {
		if b < 0x20 && b != '\t' && b != '\n' {
			t.Fatalf("plain wire added control byte %#02x at offset %d", b, i)
		}
	}
}

const plainPassWire = "PASS\ncoverage: 100.0% of statements\n"
const textPassWire = "-test.shuffle 573\n" + plainPassWire

const textFailWire = "-test.shuffle 573\n" +
	"=== NAME  TestFanoutA\n" +
	"=== RUN   TestFanoutA\n" +
	"    store_test.go:174: fixture output parallel-1\n" +
	"=== NAME  TestFanoutA/failing\n" +
	"=== RUN   TestFanoutA/failing\n" +
	"    store_test.go:187: fixture failure parallel-1\n" +
	"--- FAIL: TestFanoutA/failing (<clock>)\n" +
	"=== NAME  TestFanoutA\n" +
	"--- FAIL: TestFanoutA (<clock>)\n" +
	"=== NAME  \n" +
	"FAIL\n" +
	"coverage: 100.0% of statements\n" +
	"store-runner: listed=21 pass=19 skip=1 fail=1 subtests=3 subtest-pass=1 subtest-skip=1 subtest-fail=1 blocks=1 statements=1 covered-statements=1 seed=573 worker-wall=<clock>\n" +
	"TestFanoutSkip: NOT RUN fanout-top\n" +
	"a subtest of TestFanoutA (event 15): NOT RUN fanout-child\n"

const markedWireStart = "-test.shuffle 573\n" +
	"\x16=== RUN   TestImportPeakMemoryGateIsWired\n" +
	"    store_test.go:174: fixture output exclusive\n" +
	"\x16--- PASS: TestImportPeakMemoryGateIsWired (<clock>)\n" +
	"\x16=== RUN   TestSyncCaptureFixtureProbeDeadline\n" +
	"\x16--- PASS: TestSyncCaptureFixtureProbeDeadline (<clock>)\n" +
	"\x16=== RUN   TestSyncCaptureStaleSnapshots\n" +
	"\x16--- PASS: TestSyncCaptureStaleSnapshots (<clock>)\n" +
	"\x16=== RUN   TestSyncPrincipalDProcedureContract\n" +
	"\x16--- PASS: TestSyncPrincipalDProcedureContract (<clock>)\n" +
	"\x16=== RUN   TestFounderMemoryBounds\n" +
	"\x16--- PASS: TestFounderMemoryBounds (<clock>)\n" +
	"\x16=== RUN   TestSyncPrincipalFixtureProvisioningPostgres\n" +
	"\x16--- PASS: TestSyncPrincipalFixtureProvisioningPostgres (<clock>)\n" +
	"\x16=== RUN   TestSyncCaptureInheritedHorizonSnapshot\n" +
	"\x16--- PASS: TestSyncCaptureInheritedHorizonSnapshot (<clock>)\n" +
	"\x16=== RUN   TestImportPeakMemory\n" +
	"\x16--- PASS: TestImportPeakMemory (<clock>)\n" +
	"\x16=== RUN   TestSyncCaptureRawMissingControlSnapshots\n" +
	"\x16--- PASS: TestSyncCaptureRawMissingControlSnapshots (<clock>)\n" +
	"\x16=== RUN   TestSyncCaptureTruncateStaleSnapshot\n" +
	"\x16--- PASS: TestSyncCaptureTruncateStaleSnapshot (<clock>)\n" +
	"\x16=== RUN   TestSyncCaptureCapabilityEnableFencesOldSnapshots\n" +
	"\x16--- PASS: TestSyncCaptureCapabilityEnableFencesOldSnapshots (<clock>)\n" +
	"\x16=== NAME  \n" +
	"\x16=== RUN   TestCaptureMixMatrix\n" +
	"    store_test.go:174: fixture output parallel-0\n" +
	"\x16--- PASS: TestCaptureMixMatrix (<clock>)\n" +
	"\x16=== RUN   TestFanoutD\n" +
	"\x16--- PASS: TestFanoutD (<clock>)\n" +
	"\x16=== RUN   TestFanoutH\n" +
	"\x16--- PASS: TestFanoutH (<clock>)\n" +
	"\x16=== RUN   TestFanoutB\n" +
	"\x16--- PASS: TestFanoutB (<clock>)\n" +
	"\x16=== RUN   TestFanoutF\n" +
	"\x16--- PASS: TestFanoutF (<clock>)\n" +
	"\x16=== NAME  \n" +
	"\x16=== RUN   TestFanoutA\n" +
	"    store_test.go:174: fixture output parallel-1\n"

const markedPassWire = markedWireStart +
	"\x16=== RUN   TestFanoutA/child\n" +
	"\x16--- PASS: TestFanoutA/child (<clock>)\n" +
	"\x16=== RUN   TestFanoutA/skipped\n" +
	"    store_test.go:194: NOT RUN fanout-child\n" +
	"\x16--- SKIP: TestFanoutA/skipped (<clock>)\n" +
	"\x16--- PASS: TestFanoutA (<clock>)\n" +
	"\x16=== RUN   TestFanoutSkip\n" +
	"    store_test.go:197: NOT RUN fanout-top\n" +
	"\x16--- SKIP: TestFanoutSkip (<clock>)\n" +
	"\x16=== RUN   TestFanoutC\n" +
	"\x16--- PASS: TestFanoutC (<clock>)\n" +
	"\x16=== RUN   TestFanoutE\n" +
	"\x16--- PASS: TestFanoutE (<clock>)\n" +
	"\x16=== RUN   TestFanoutG\n" +
	"\x16--- PASS: TestFanoutG (<clock>)\n" +
	"\x16=== NAME  \n" +
	"\x16PASS\n" +
	"coverage: 100.0% of statements\n" +
	"store-runner: listed=21 pass=20 skip=1 fail=0 subtests=2 subtest-pass=1 subtest-skip=1 subtest-fail=0 blocks=1 statements=1 covered-statements=1 seed=573 worker-wall=<clock>\n" +
	"TestFanoutSkip: NOT RUN fanout-top\n" +
	"a subtest of TestFanoutA (event 10): NOT RUN fanout-child\n"

const markedFailWire = markedWireStart +
	"\x16=== RUN   TestFanoutA/failing\n" +
	"\x0f    store_test.go:187: fixture failure parallel-1\x0e\n" +
	"\x16--- FAIL: TestFanoutA/failing (<clock>)\n" +
	"\x16=== RUN   TestFanoutA/child\n" +
	"\x16--- PASS: TestFanoutA/child (<clock>)\n" +
	"\x16=== RUN   TestFanoutA/skipped\n" +
	"    store_test.go:194: NOT RUN fanout-child\n" +
	"\x16--- SKIP: TestFanoutA/skipped (<clock>)\n" +
	"\x16--- FAIL: TestFanoutA (<clock>)\n" +
	"\x16=== RUN   TestFanoutSkip\n" +
	"    store_test.go:197: NOT RUN fanout-top\n" +
	"\x16--- SKIP: TestFanoutSkip (<clock>)\n" +
	"\x16=== RUN   TestFanoutC\n" +
	"\x16--- PASS: TestFanoutC (<clock>)\n" +
	"\x16=== RUN   TestFanoutE\n" +
	"\x16--- PASS: TestFanoutE (<clock>)\n" +
	"\x16=== RUN   TestFanoutG\n" +
	"\x16--- PASS: TestFanoutG (<clock>)\n" +
	"\x16=== NAME  \n" +
	"\x16FAIL\n" +
	"coverage: 100.0% of statements\n" +
	"store-runner: listed=21 pass=19 skip=1 fail=1 subtests=3 subtest-pass=1 subtest-skip=1 subtest-fail=1 blocks=1 statements=1 covered-statements=1 seed=573 worker-wall=<clock>\n" +
	"TestFanoutSkip: NOT RUN fanout-top\n" +
	"a subtest of TestFanoutA (event 15): NOT RUN fanout-child\n"

func TestExecFanoutShuffleOrder(t *testing.T) {
	f := newFanoutFixture(t)
	for _, tc := range []struct {
		name, shuffle, wantFlag, wantOutput string
		order                               [3]string
	}{
		{
			name: "absent", wantFlag: "off", wantOutput: plainPassWire,
			order: [3]string{
				"TestSyncCaptureStaleSnapshots TestSyncCaptureCapabilityEnableFencesOldSnapshots TestSyncCaptureInheritedHorizonSnapshot " +
					"TestSyncCaptureRawMissingControlSnapshots TestSyncCaptureTruncateStaleSnapshot TestImportPeakMemory " +
					"TestSyncCaptureFixtureProbeDeadline TestFounderMemoryBounds TestImportPeakMemoryGateIsWired " +
					"TestSyncPrincipalFixtureProvisioningPostgres TestSyncPrincipalDProcedureContract",
				"TestCaptureMixMatrix TestFanoutB TestFanoutD TestFanoutF TestFanoutH",
				"TestFanoutA TestFanoutC TestFanoutE TestFanoutG TestFanoutSkip",
			},
		},
		{
			name: "requested", shuffle: "573", wantFlag: "573", wantOutput: textPassWire,
			order: [3]string{
				"TestImportPeakMemoryGateIsWired TestSyncCaptureFixtureProbeDeadline TestSyncCaptureStaleSnapshots " +
					"TestSyncPrincipalDProcedureContract TestFounderMemoryBounds TestSyncPrincipalFixtureProvisioningPostgres " +
					"TestSyncCaptureInheritedHorizonSnapshot TestImportPeakMemory TestSyncCaptureRawMissingControlSnapshots " +
					"TestSyncCaptureTruncateStaleSnapshot TestSyncCaptureCapabilityEnableFencesOldSnapshots",
				"TestCaptureMixMatrix TestFanoutD TestFanoutH TestFanoutB TestFanoutF",
				"TestFanoutA TestFanoutSkip TestFanoutC TestFanoutE TestFanoutG",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newFanoutRun(t, f)
			r.scenario, r.shuffle = "shuffle-order", tc.shuffle
			out := r.run(t, r.fanoutCommand(t), 0)
			for i, role := range []string{"exclusive", "parallel-0", "parallel-1"} {
				raw := readProcessFile(t, filepath.Join(r.dir, "receipts", role+".order"), "missing fixture test order")
				want := strings.ReplaceAll(tc.order[i], " ", "\n") + "\n"
				if string(raw) != want {
					t.Fatalf("%s executed in order %q, want %q", role, raw, want)
				}
				if got := r.receipt(t, role)["seed"]; got != tc.wantFlag {
					t.Fatalf("%s saw shuffle flag %q, want %q", role, got, tc.wantFlag)
				}
			}
			if out != tc.wantOutput {
				t.Fatalf("shuffle wire = %q, want %q", out, tc.wantOutput)
			}
			r.checkLedger(t, "store-ledger: PASS\n")
		})
	}
}
