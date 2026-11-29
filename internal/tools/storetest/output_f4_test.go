package main

import (
	"crypto/sha256"
	"strings"
	"testing"
)

func TestPackageOverflowLinesTrimIndependently(t *testing.T) {
	first := strings.Repeat("x", linePrefixLimit+1)
	second := strings.Repeat(" ", 65_537) + "NOT RUN x"
	events := seeded(output("", first+"\n"+second+"\n"), event("pass", ""))
	ledger, err := Account("fixture", nil, events, 0, fixtureSeed)
	if err != nil {
		t.Fatal(err)
	}
	if ledger.rawNotRun.count != 1 || ledger.rawNotRun.sum != sha256.Sum256([]byte("NOT RUN x")) {
		t.Fatal("second overflowing package line lost its diagnostic")
	}
}

func TestSourceDiagnosticTailsDiffer(t *testing.T) {
	line := "    fixture.go:1: NOT RUN " + strings.Repeat("x", diagnosticPrefixLimit)
	a := parityDiagnosticRun(line + "a\n")
	b := parityDiagnosticRun(line + "b\n")
	_, err := Compare(a, b, nil, nil)
	assertParityError(t, err, "store-runner: compare: NOT RUN diagnostics differ: TestA")
}

// A logical line of exactly one byte more than the kept prefix takes the overflow path. These rows pin what
// that path decides at its boundary: each sends 65,536 bytes to TestA, then one space, then the result.
func TestOverflowBoundaryLines(t *testing.T) {
	const firstEvent = linePrefixLimit
	account := func(t *testing.T, first, status string) Ledger {
		t.Helper()
		if len(first) != firstEvent {
			t.Fatalf("fixture is %d bytes, want %d", len(first), firstEvent)
		}
		events := seeded(event("run", "TestA"), output("TestA", first), output("TestA", " "),
			event(status, "TestA"), event("pass", ""))
		ledger, err := Account("fixture", []string{"TestA"}, events, 0, fixtureSeed)
		if err != nil {
			t.Fatal(err)
		}
		return ledger
	}
	pad := func(text string) string { return text + strings.Repeat(" ", firstEvent-len(text)) }
	t.Run("unfinished location is raw", func(t *testing.T) {
		ledger := account(t, pad("    NOT RUN"), "pass")
		if ledger.rawNotRun.count != 1 || ledger.Tests["TestA"].notRun.count != 0 {
			t.Fatalf("package and test diagnostics = %d and %d, want 1 and 0",
				ledger.rawNotRun.count, ledger.Tests["TestA"].notRun.count)
		}
	})
	t.Run("spaces alone are no skip log", func(t *testing.T) {
		r := account(t, pad(""), "skip").Tests["TestA"]
		if r.skipPresent || r.skip.size != 0 {
			t.Fatalf("skip log present=%v with %d bytes, want none", r.skipPresent, r.skip.size)
		}
	})
	t.Run("framed line keeps its leading payload spaces", func(t *testing.T) {
		const location = "    a:1: "
		r := account(t, pad(location), "skip").Tests["TestA"]
		if want := uint64(firstEvent + 1 - len(location)); !r.skipPresent || r.skip.size != want {
			t.Fatalf("skip log present=%v with %d bytes, want present with %d", r.skipPresent, r.skip.size, want)
		}
	})
}
