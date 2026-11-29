package main

import (
	"crypto/sha256"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"testing"
)

func TestRecordedLifecycleRefusalsAgree(t *testing.T) {
	edgesB := strings.NewReplacer(recordedEdgesALongFirst, recordedEdgesBLongFirst,
		recordedEdgesALongLast, recordedEdgesBLongLast).Replace(recordedEdgesA)
	edgesC := strings.Replace(edgesB, recordedEdgesBLongLast, recordedEdgesCLongLast, 1)
	edgeNames := []string{"TestÉclair", "TestLong", "TestSibling", "TestMapped", "Example"}
	for _, row := range []struct {
		name, stream string
		listed       []string
	}{
		{"ordinary", recordedOrdinary, []string{"TestPass", "TestFail", "TestSkip", "TestDiagnostics", "TestNested", "TestSeedText"}},
		{"panic", recordedPanic, []string{"TestDiagnostics", "TestPass", "TestNested", "TestPanic"}},
		{"edges A", recordedEdgesA, edgeNames},
		{"edges B", edgesB, edgeNames},
		{"edges C", edgesC, edgeNames},
		{"mapped names", recordedMappedNames, []string{"TestSpace", "TestColon"}},
		{"unconverted frame", recordedLongNamePrefix, []string{"TestLongName"}},
		{"parallel and mapped", recordedParallelAndMapped, []string{"TestPausedSkip", "TestLeadingSpace", "TestPausedParent"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			events, err := ParseEvents([]byte(row.stream))
			if err != nil {
				t.Fatal(err)
			}
			compareLifecycleRefusals(t, row.listed, events, []byte(row.stream), "unchanged")
			for i, e := range events {
				removed := slices.Delete(slices.Clone(events), i, i+1)
				compareLifecycleRefusals(t, row.listed, removed, parityJSON(removed...), fmt.Sprintf("remove event %d", i+1))
				duplicated := slices.Insert(slices.Clone(events), i, e)
				compareLifecycleRefusals(t, row.listed, duplicated, parityJSON(duplicated...), fmt.Sprintf("duplicate event %d", i+1))
			}
		})
	}
}

func compareLifecycleRefusals(t *testing.T, listed []string, events []Event, wire []byte, variant string) {
	t.Helper()
	// The ledger starts with the observed top-level roster. The comparator infers
	// it. Seed and exit verification need information supplied only to the ledger.
	a := NewAccounting("example.test/storefixture", listed, recordedShuffleSeed)
	a.seedText = ""
	for _, event := range events {
		if a.Add(event) != nil {
			break
		}
	}
	_, ledgerErr := a.Finish(0)
	for _, side := range []string{"A", "B"} {
		_, compareErr := readParityRun(wire, side)
		got := ""
		if compareErr != nil {
			got = compareErr.Error()
		}
		want := ""
		if ledgerErr != nil {
			want = "store-runner: compare: invalid event stream " + side
		}
		if got != want {
			t.Fatalf("%s, side %s: ledger error = %v, comparator error = %q, want %q", variant, side, ledgerErr, got, want)
		}
	}
}

func TestCompareLifecycleEvidence(t *testing.T) {
	t.Run("unobserved top-level results", func(t *testing.T) {
		// Go emitted a result for the panicking test. The three roster tests
		// that never ran have no events from which to infer their existence.
		_, err := Compare([]byte(recordedPanic), []byte(recordedPanic), nil, nil)
		assertParityError(t, err, "")
	})
	t.Run("shuffle seed", func(t *testing.T) {
		events := seeded(event("run", "TestA"), event("pass", "TestA"), event("pass", ""))
		events = slices.Delete(events, 1, 2)
		_, err := Account("fixture", []string{"TestA"}, events, 0, fixtureSeed)
		wantError(t, err, "store-runner: FAIL worker did not report -test.shuffle 42")
		wire := parityJSON(events...)
		_, err = Compare(wire, wire, nil, nil)
		assertParityError(t, err, "")
	})
}

func TestSubtestStartWithinOwner(t *testing.T) {
	parentStart, childStart := event("run", "TestA"), event("run", "TestA/child")
	parentPass, childPass := event("pass", "TestA"), event("pass", "TestA/child")
	packagePass := event("pass", "")
	valid := seeded(parentStart, event("pause", "TestA"), event("cont", "TestA"), childStart, childPass, parentPass, packagePass)
	for _, row := range []struct {
		name string
		rows []Event
		want string
	}{
		{"live owner", valid, ""},
		{"owner has not started", seeded(Event{Action: "build-output"}, childStart, parentStart, childPass, parentPass, packagePass),
			"store-runner: FAIL subtest started outside parent: a subtest of TestA (event 4)"},
		{"owner already ended", seeded(parentStart, parentPass, childStart, childPass, packagePass),
			"store-runner: FAIL subtest started outside parent: a subtest of TestA (event 5)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			ledger, err := Account("fixture", []string{"TestA"}, row.rows, 0, fixtureSeed)
			if row.want == "" {
				if err != nil || ledger.Top != (counts{pass: 1}) || ledger.Sub != (counts{pass: 1}) || ledger.ExitStatus != 0 {
					t.Fatalf("live owner: top %v, sub %v, exit %d, error %v", ledger.Top, ledger.Sub, ledger.ExitStatus, err)
				}
			} else {
				wantError(t, err, row.want)
			}
			_, err = Compare(parityJSON(valid...), parityJSON(row.rows...), nil, nil)
			want := ""
			if row.want != "" {
				want = "store-runner: compare: invalid event stream B"
			}
			assertParityError(t, err, want)
		})
	}
}

func TestCompareSharedLifecycle(t *testing.T) {
	start, child := event("run", "TestA"), event("run", "TestA/child")
	parentFail, childFail := event("fail", "TestA"), event("fail", "TestA/child")
	packageFail := event("fail", "")
	valid := parityJSON(start, child, childFail, parentFail, packageFail)
	rows := []struct {
		name  string
		input []byte
		want  string
	}{
		{"failed owner", valid, ""},
		{"failed child under passing owner", parityJSON(start, child, childFail, event("pass", "TestA"), packageFail),
			"store-runner: compare: invalid event stream A"},
		{"late child result", parityJSON(start, child, parentFail, childFail, packageFail),
			"store-runner: compare: invalid event stream A"},
		{"unfinished child", parityJSON(start, child, parentFail, packageFail),
			"store-runner: compare: invalid event stream A"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			_, err := Compare(row.input, valid, nil, nil)
			assertParityError(t, err, row.want)
		})
	}
}

func TestCompareInfersOwnerFromEarlyChildOutput(t *testing.T) {
	normal := seeded(event("run", "TestA"), event("run", "TestA/child"), event("pass", "TestA/child"), event("pass", "TestA"), event("pass", ""))
	early := slices.Insert(slices.Clone(normal), 2, output("TestA/child", "early child output\n"))
	ledger, err := Account("fixture", []string{"TestA"}, early, 0, fixtureSeed)
	if err != nil || ledger.Top != (counts{pass: 1}) || ledger.Sub != (counts{pass: 1}) {
		t.Fatalf("early child output: top %v, sub %v, error %v", ledger.Top, ledger.Sub, err)
	}
	_, err = Compare(parityJSON(normal...), parityJSON(early...), nil, nil)
	assertParityError(t, err, "")
}

func TestLedgerKeepsCountsAfterRefusal(t *testing.T) {
	a := NewAccounting("fixture", []string{"TestA", "TestB"}, fixtureSeed)
	for _, e := range seeded(event("run", "TestA"), event("run", "TestA/child"), event("skip", "TestA/child"),
		event("pass", "TestA"), event("run", "TestB")) {
		if err := a.Add(e); err != nil {
			t.Fatal(err)
		}
	}
	const want = "store-runner: FAIL duplicate start: TestB"
	wantError(t, a.Add(event("run", "TestB")), want)
	ledger, err := a.Finish(7)
	wantError(t, err, want)
	if ledger.Top != (counts{pass: 1}) || ledger.Sub != (counts{skip: 1}) || ledger.ExitStatus != 7 {
		t.Fatalf("preserved top/sub/exit = %v/%v/%d, want {1 0 0}/{0 1 0}/7", ledger.Top, ledger.Sub, ledger.ExitStatus)
	}
}

func TestCompareSubtestStartOrder(t *testing.T) {
	start := event("run", "TestA")
	left, right := event("run", "TestA/left"), event("run", "TestA/right")
	remaining := []Event{event("pass", "TestA/left"), event("pass", "TestA/right"), event("pass", "TestA"), event("pass", "")}
	a := parityJSON(append([]Event{start, left, right}, remaining...)...)
	b := parityJSON(append([]Event{start, right, left}, remaining...)...)
	_, err := Compare(a, b, nil, nil)
	assertParityError(t, err, "")
}

func TestCompareEventDifferenceWithProfiles(t *testing.T) {
	const different = "mode: atomic\ngithub.com/witwave-ai/witself/a.go:1.2,3.4 1 5\n"
	got, err := Compare(parityTestRun("TestA", "TestB"), parityTestRun("TestB", "TestA"), []byte(profileA), []byte(different))
	assertParityError(t, err, "store-runner: compare: order differs at 1")
	want := []string{
		"store-runner: compare: coverage: count differs: github.com/witwave-ai/witself/a.go:1.2,3.4 2→5",
		"store-runner: compare: coverage: hit only in A: github.com/witwave-ai/witself/b.go:5.6,7.8",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("coverage diagnostics = %q, want %q", got, want)
	}
}

func TestCompareReportsFirstMissingNameByByteOrder(t *testing.T) {
	a := parityTestRun("TestÉclair", "TestZ")
	b := parityTestRun("TestÅngström", "TestA")
	_, err := Compare(a, b, nil, nil)
	assertParityError(t, err, "store-runner: compare: only in A: TestZ; only in B: TestA")
}

func TestSupportedRosterAndFuzzNames(t *testing.T) {
	names, _, err := ParseList([]byte("TestTwin\nFuzzCollision\nFuzzSpelling\n"), 0)
	if err != nil || !slices.Equal(names, []string{"TestTwin", "FuzzCollision", "FuzzSpelling"}) {
		t.Fatalf("unique roster = %v, error = %v", names, err)
	}
	_, _, err = ParseList([]byte("TestTwin\nTestTwin\n"), 0)
	wantError(t, err, "store-runner: FAIL list: duplicate name TestTwin")

	for _, row := range []struct {
		name, top, child, result string
		duplicate                bool
		want                     string
	}{
		{"unique corpus entry", "FuzzCollision", "seed#0", "seed#0", false, ""},
		{"colliding corpus entries", "FuzzCollision", "seed#0", "seed#0", true,
			"store-runner: FAIL duplicate start: a subtest of FuzzCollision (event 6)"},
		{"split corpus spelling", "FuzzSpelling", "trailing", "trailing ", false,
			"store-runner: FAIL result without start: a subtest of FuzzSpelling (event 5)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			events := seeded(event("run", row.top), event("run", row.top+"/"+row.child), event("pass", row.top+"/"+row.result))
			if row.duplicate {
				events = append(events, event("run", row.top+"/"+row.child), event("pass", row.top+"/"+row.result))
			}
			events = append(events, event("pass", row.top), event("pass", ""))
			ledger, err := Account("fixture", []string{row.top}, events, 0, fixtureSeed)
			wire := parityJSON(events...)
			_, parityErr := Compare(wire, wire, nil, nil)
			if row.want == "" {
				if err != nil || ledger.Top.pass != 1 || ledger.Sub.pass != 1 {
					t.Fatalf("valid corpus counts = %v/%v, error = %v", ledger.Top, ledger.Sub, err)
				}
				assertParityError(t, parityErr, "")
			} else {
				wantError(t, err, row.want)
				assertParityError(t, parityErr, "store-runner: compare: invalid event stream A")
			}
		})
	}
}

func TestNamedIgnoredActions(t *testing.T) {
	for _, action := range []string{"pause", "cont", "attr", "future"} {
		t.Run(action, func(t *testing.T) {
			start := event("run", "TestA")
			hint := event(action, "TestA/child")
			end, pkg := event("pass", "TestA"), event("pass", "")
			valid := seeded(start, hint, event("run", hint.Test), event("pass", hint.Test), end, pkg)
			ledger, err := Account("fixture", []string{"TestA"}, valid, 0, fixtureSeed)
			if err != nil || ledger.Sub.pass != 1 {
				t.Fatalf("observed child counts = %v, error = %v", ledger.Sub, err)
			}
			lost := seeded(start, hint, end, pkg)
			_, err = Account("fixture", []string{"TestA"}, lost, 0, fixtureSeed)
			wantError(t, err, "store-runner: FAIL subtest without result: a subtest of TestA (event 4) (not started; worker exited 0)")
			_, err = Compare(parityJSON(valid...), parityJSON(lost...), nil, nil)
			assertParityError(t, err, "store-runner: compare: invalid event stream B")

			foreign := seeded(Event{Action: "build-output"}, start, event(action, "TestUnlisted"), end, pkg)
			_, err = Account("fixture", []string{"TestA"}, foreign, 0, fixtureSeed)
			wantError(t, err, "store-runner: FAIL unlisted event: <name> (event 5)")
			_, err = Compare(parityJSON(valid...), parityJSON(foreign...), nil, nil)
			assertParityError(t, err, "store-runner: compare: invalid event stream B")
		})
	}
}

func TestPausedResultExchange(t *testing.T) {
	left, right := "TestA/left", "TestA/right"
	run := func(pass, fail string) []Event {
		return seeded(event("run", "TestA"), event("run", left), event("pause", left),
			event("run", right), event("pause", right), event("cont", right), event("pass", pass),
			event("cont", left), event("fail", fail), event("fail", "TestA"), event("fail", ""))
	}
	intact, exchanged := run(right, left), run(left, right)
	for _, events := range [][]Event{intact, exchanged} {
		ledger, err := Account("fixture", []string{"TestA"}, events, 1, fixtureSeed)
		if err != nil || ledger.Top != (counts{fail: 1}) || ledger.Sub != (counts{pass: 1, fail: 1}) {
			t.Fatalf("paused result exchange changed counts or validity: %v/%v, %v", ledger.Top, ledger.Sub, err)
		}
	}
	_, err := Compare(parityJSON(intact...), parityJSON(exchanged...), nil, nil)
	assertParityError(t, err, "store-runner: compare: status differs: a subtest of TestA (event 4) fail→pass")
}

func TestComparePackageDiagnostics(t *testing.T) {
	const alpha, beta = "NOT RUN alpha", "NOT RUN beta"
	start, pass, pkg := event("run", "TestA"), event("pass", "TestA"), event("pass", "")
	a := parityJSON(start, output("", alpha+"\n"), output("TestA", beta+"\n"), pass, pkg)
	for _, row := range []struct {
		name string
		b    []byte
		want string
	}{
		{"reordered and reassigned", parityJSON(start, output("", beta+"\n"), output("TestA", alpha+"\n"), pass, pkg), ""},
		{"changed at equal count", parityJSON(start, output("", beta+"\n"), output("TestA", "NOT RUN gamma\n"), pass, pkg),
			"store-runner: compare: NOT RUN diagnostics differ: package output"},
		{"repeated line", parityJSON(start, output("", alpha+"\n"+beta+"\n"+beta+"\n"), pass, pkg),
			"store-runner: compare: NOT RUN diagnostics differ: package output"},
		{"long package fragment", parityJSON(start, output("", strings.Repeat(" ", linePrefixLimit+1)),
			output("", alpha+" \t\n"), output("TestA", beta+"\n"), pass, pkg), ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := Compare(a, row.b, nil, nil)
			assertParityError(t, err, row.want)
		})
	}

	run, err := readParityRun(a, "A")
	if err != nil {
		t.Fatal(err)
	}
	x, y := sha256.Sum256([]byte(alpha)), sha256.Sum256([]byte(beta))
	sum := new(big.Int).Add(new(big.Int).SetBytes(x[:]), new(big.Int).SetBytes(y[:]))
	sum.Mod(sum, new(big.Int).Lsh(big.NewInt(1), sha256.Size*8))
	var want [sha256.Size]byte
	sum.FillBytes(want[:])
	if run.rawNotRun.count != 2 || run.rawNotRun.sum != want {
		t.Fatal("package diagnostics did not sum the two full SHA-256 digests")
	}
}

func TestOverlongPackageSeed(t *testing.T) {
	events := seeded(output("", "-test.shuffle 42"+strings.Repeat(" ", linePrefixLimit)+"\n"), event("pass", ""))
	_, err := Account("fixture", nil, events, 0, fixtureSeed)
	wantError(t, err, "store-runner: FAIL worker did not report -test.shuffle 42")
}

func TestPackagePassWithFailedTest(t *testing.T) {
	for _, row := range []struct {
		name, status, packageStatus string
		exit                        int
		want                        string
	}{
		{"passing top and package", "pass", "pass", 0, ""},
		{"failing top and package", "fail", "fail", 1, ""},
		{"passing package with zero exit", "fail", "pass", 0, "store-runner: FAIL package passed with failed tests"},
		{"passing package with nonzero exit", "fail", "pass", 2, "store-runner: FAIL package passed with failed tests"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rows := seeded(event("run", "TestA"), event(row.status, "TestA"), event(row.packageStatus, ""))
			ledger, err := Account("fixture", []string{"TestA"}, rows, row.exit, fixtureSeed)
			_, parityErr := Compare(parityJSON(rows...), parityJSON(rows...), nil, nil)
			if row.want == "" {
				if err != nil || ledger.ExitStatus != row.exit {
					t.Fatalf("matched result and package exit = %d, error = %v", ledger.ExitStatus, err)
				}
				assertParityError(t, parityErr, "")
			} else {
				wantError(t, err, row.want)
				assertParityError(t, parityErr, "store-runner: compare: invalid event stream A")
			}
		})
	}
}

func TestCompareEventDifferenceWithInvalidCoverage(t *testing.T) {
	left, right := parityTestRun("TestA", "TestB"), parityTestRun("TestB", "TestA")
	for _, row := range []struct {
		name, want string
		a, b       []byte
	}{
		{"missing B", "coverage profiles must be supplied as a pair", []byte(profileA), nil},
		{"invalid A", "invalid coverage profile A", []byte("broken"), []byte(profileB)},
		{"invalid B", "invalid coverage profile B", []byte(profileA), []byte("broken")},
	} {
		t.Run(row.name, func(t *testing.T) {
			info, err := Compare(left, right, row.a, row.b)
			assertParityError(t, err, "store-runner: compare: order differs at 1")
			if len(info) != 0 {
				t.Fatalf("invalid profiles produced diagnostics: %q", info)
			}
			_, err = Compare(left, left, row.a, row.b)
			assertParityError(t, err, comparePrefix+row.want)
		})
	}
}

func TestCompareFramingRefusals(t *testing.T) {
	plain := parityJSON(event("run", "TestA"), event("pass", "TestA"), event("pass", ""))
	t.Run("blank record", func(t *testing.T) {
		broken := append(slices.Clone(plain), '\n')
		_, err := Compare(plain, broken, nil, nil)
		assertParityError(t, err, "store-runner: compare: invalid event stream B")
	})
	t.Run("unknown without package", func(t *testing.T) {
		rows := []Event{event("run", "TestA"), {Action: "future", Test: "TestA"}, event("pass", "TestA"), event("pass", "")}
		_, err := Compare(plain, parityJSON(rows...), nil, nil)
		assertParityError(t, err, "store-runner: compare: invalid event stream B")
		rows[1].Package = "fixture"
		_, err = Compare(plain, parityJSON(rows...), nil, nil)
		assertParityError(t, err, "")
	})
}
