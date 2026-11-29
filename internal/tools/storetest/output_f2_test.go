package main

import (
	"crypto/sha256"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestOutputSourceFraming(t *testing.T) {
	for _, row := range []struct{ name, middle, want string }{
		{"two extra spaces", "      mapped:7: second\n", "second"},
		{"three extra spaces", "       mapped:7: third\n", "third"},
		{"space-only name", "     :7: second\n", "second"},
		{"carriage return in name", "    mapped\rname:19: NOT RUN carriage\n", "NOT RUN carriage"},
		{"carriage return is neither LF nor indentation", "    mapped\rname with no location\n", "before"},
		{"four extra spaces are raw", "        mapped:7: after\n", "before"},
		{"tab-leading filename is ambiguous", "    \tmapped:7: after\n", "before"},
	} {
		t.Run(row.name, func(t *testing.T) {
			ledger := outputLedger(t, output("TestA", "    mapped:6: before\n"), output("TestA", row.middle))
			if string(ledger.skip.prefix) != row.want {
				t.Fatalf("source-framed skip = %q, want %q", ledger.skip.prefix, row.want)
			}
		})
	}
}

func TestOutputFrameBoundaries(t *testing.T) {
	t.Run("fragments around frame stay separate", func(t *testing.T) {
		left := parityJSON(event("run", "TestA"), output("TestA", "NOT "), output("TestA", "RUN joined\n"),
			event("pass", "TestA"), event("pass", ""))
		right := parityJSON(event("run", "TestA"), output("TestA", "NOT "), frameOutput("TestA"),
			output("TestA", "RUN joined\n"), event("pass", "TestA"), event("pass", ""))
		_, err := Compare(left, right, nil, nil)
		assertParityError(t, err, "store-runner: compare: NOT RUN diagnostics differ: package output")
	})
}

func frameOutput(name string) Event {
	e := output(name, "=== PAUSE "+name+"\n")
	e.OutputType = "frame"
	return e
}

func TestOutputReadsBothLines(t *testing.T) {
	oneEvent := parityDiagnosticRun("NOT RUN first\nNOT RUN second\n")
	twoEvents := parityDiagnosticRun("NOT RUN first\n", "NOT RUN second\n")
	_, err := Compare(oneEvent, twoEvents, nil, nil)
	assertParityError(t, err, "")
}

func TestOutputDiagnosticWhitespace(t *testing.T) {
	t.Run("framed and raw messages trim", func(t *testing.T) {
		ledger := accountOutput(t, output("TestA", " \tNOT RUN raw \u2003\n    fixture.go:120:  \tNOT RUN exact \t\n"))
		r := ledger.Tests["TestA"]
		if !slices.Equal(r.notRun.prefixes, []string{"NOT RUN exact"}) ||
			ledger.rawNotRun.count != 1 || ledger.rawNotRun.sum != sha256.Sum256([]byte("NOT RUN raw")) {
			t.Fatalf("framed diagnostics = %q, want the trimmed log and one package diagnostic", r.notRun.prefixes)
		}
		if string(r.skip.prefix) != " \tNOT RUN exact \t" {
			t.Fatalf("trimmed bytes leaked into skip text")
		}
	})
	t.Run("only the whole marker matches", func(t *testing.T) {
		ledger := accountOutput(t, output("TestA", " NOT RUN\tmore \n    fixture.go:120: NOT RUNNING\t\n"))
		if ledger.Tests["TestA"].notRun.count != 0 || ledger.rawNotRun.count != 0 {
			t.Fatalf("inexact NOT RUN marker was accepted")
		}
	})
}

func TestOutputFlushBoundaries(t *testing.T) {
	t.Run("before skip", func(t *testing.T) {
		ledger := outputLedger(t, output("TestA", "    fixture.go:120: NOT RUN final"))
		if string(ledger.skip.prefix) != "NOT RUN final" {
			t.Fatalf("unterminated reason before skip was lost")
		}
	})
	t.Run("after result", func(t *testing.T) {
		rows := seeded(event("run", "TestA"), event("skip", "TestA"),
			output("TestA", "    fixture.go:120: NOT RUN after"), event("pass", ""))
		ledger, err := Account("fixture", []string{"TestA"}, rows, 0, fixtureSeed)
		if err != nil {
			t.Fatal(err)
		}
		r := ledger.Tests["TestA"]
		if r.notRun.count != 1 || !slices.Equal(r.notRun.prefixes, []string{"NOT RUN after"}) || r.skip.size != 0 {
			t.Fatalf("unterminated post-result diagnostic lost or replaced skip")
		}
		without := slices.Delete(slices.Clone(rows), 4, 5)
		_, err = Compare(parityJSON(rows...), parityJSON(without...), nil, nil)
		assertParityError(t, err, "store-runner: compare: NOT RUN diagnostics differ: TestA")
	})
	t.Run("before unfinished stream ends", func(t *testing.T) {
		rows := seeded(event("run", "TestA"), output("TestA", "NOT RUN incomplete"), event("fail", ""))
		ledger, err := Account("fixture", []string{"TestA"}, rows, 2, fixtureSeed)
		wantError(t, err, "store-runner: FAIL missing result: TestA (started, no result; worker exited 2)")
		if ledger.rawNotRun.count != 1 || ledger.rawNotRun.sum != sha256.Sum256([]byte("NOT RUN incomplete")) {
			t.Fatalf("pending diagnostic lost from incomplete ledger")
		}
	})
}

func outputLedger(t *testing.T, rows ...Event) *result {
	t.Helper()
	return accountOutput(t, rows...).Tests["TestA"]
}

func accountOutput(t *testing.T, rows ...Event) Ledger {
	t.Helper()
	events := append(seeded(event("run", "TestA")), rows...)
	events = append(events, event("skip", "TestA"), event("pass", ""))
	ledger, err := Account("fixture", []string{"TestA"}, events, 0, fixtureSeed)
	if err != nil {
		t.Fatal(err)
	}
	return ledger
}

func TestOutputComparisonsBeyondPrefixes(t *testing.T) {
	t.Run("skip tail", func(t *testing.T) {
		text := strings.Repeat("a", linePrefixLimit)
		left, right := paritySkipRun(nil, text+"A"), paritySkipRun(nil, text+"B")
		_, err := Compare(left, right, nil, nil)
		assertParityError(t, err, "store-runner: compare: skip text differs: TestA")
	})
	t.Run("diagnostic tail", func(t *testing.T) {
		text := "NOT RUN " + strings.Repeat("a", diagnosticPrefixLimit)
		_, err := Compare(parityDiagnosticRun(text+"A\n"), parityDiagnosticRun(text+"B\n"), nil, nil)
		assertParityError(t, err, "store-runner: compare: NOT RUN diagnostics differ: package output")
	})
	t.Run("diagnostic beyond count", func(t *testing.T) {
		const log = "    fixture.go:120: "
		text := strings.Repeat(log+"NOT RUN same\n", diagnosticLimit)
		a, b := parityDiagnosticRun(text+log+"NOT RUN A\n"), parityDiagnosticRun(text+log+"NOT RUN B\n")
		_, err := Compare(a, b, nil, nil)
		assertParityError(t, err, "store-runner: compare: NOT RUN diagnostics differ: TestA")
		run, err := readParityRun(a, "A")
		if err != nil {
			t.Fatal(err)
		}
		if got := run.results["TestA"].notRun; len(got.prefixes) != 1024 || got.count != 1025 {
			t.Fatalf("diagnostic sample and total count crossed their distinct bounds")
		}
	})
	t.Run("whole line and fragmented trim", func(t *testing.T) {
		space := strings.Repeat(" ", linePrefixLimit+1)
		left := parityDiagnosticRun("NOT RUN x\u2003y\n")
		const emSpace = "\u2003"
		// Compare Event bytes in the ledger for a synthetic split UTF-8 rune.
		ledger := accountOutput(t, output("TestA", space+"NOT RUN x"+emSpace[:1]),
			output("TestA", emSpace[1:]+"y"+space), output("TestA", "\n"))
		if ledger.rawNotRun.count != 1 || ledger.rawNotRun.sum != sha256.Sum256([]byte("NOT RUN x\u2003y")) {
			t.Fatalf("overflow diagnostic did not trim around the split UTF-8 rune")
		}
		right := parityDiagnosticRun(space, "NOT RUN x\u2003", "y"+space, "\n")
		_, err := Compare(left, right, nil, nil)
		assertParityError(t, err, "")
	})
	t.Run("location beyond prefix", func(t *testing.T) {
		file := strings.Repeat("x", linePrefixLimit+1)
		ledger := outputLedger(t, output("TestA", "    "+file+":"), output("TestA", "12: NOT RUN late_source\n"))
		if string(ledger.skip.prefix) != "NOT RUN late_source" || ledger.notRun.count != 1 {
			t.Fatalf("source location past the prefix was lost")
		}
	})
	t.Run("single-line skip digest", func(t *testing.T) {
		text := strings.Repeat("a", linePrefixLimit)
		r := outputLedger(t, output("TestA", "    fixture.go:120: "+text[:5]),
			output("TestA", text[5:]+"tail\n        raw output\n"))
		want := text + "tail"
		if r.skip.size != uint64(len(want)) || digestSum(r.skip.hash) != sha256.Sum256([]byte(want)) {
			t.Fatalf("skip summary does not hash all source-framed line bytes")
		}
		if got := publicSkipText(r.skip.prefix, r.skip.size, r.skipPresent); got != "(text withheld, 65540 bytes)" {
			t.Fatalf("public ledger did not report total skip bytes")
		}
	})
}

func TestOutputRetainedHeap(t *testing.T) {
	const million = 1_000_000
	for _, name := range []string{"64 MiB in 1 KiB fragments", "million diagnostics"} {
		t.Run(name, func(t *testing.T) {
			before := heapAlloc()
			a := NewAccounting("fixture", []string{"TestA"}, fixtureSeed)
			add := func(e Event) {
				if err := a.Add(e); err != nil {
					t.Fatal(err)
				}
			}
			add(output("", "-test.shuffle 42\n"))
			add(event("run", "TestA"))
			r := a.ledger.Tests["TestA"]
			switch name {
			case "64 MiB in 1 KiB fragments":
				const head = "    fixture.go:120: "
				fragment := output("TestA", strings.Repeat("x", 1024))
				add(output("TestA", head+fragment.Output[len(head):]))
				for range (64 << 10) - 1 {
					add(fragment)
				}
				if r.lines.pending.size != 64<<20 || len(r.lines.pending.prefix) != linePrefixLimit {
					t.Fatalf("64 MiB line did not retain exactly its capped prefix and total")
				}
				// SHA-256 of the source framing followed by 'x' through byte 64 MiB.
				want := [sha256.Size]byte{145, 125, 237, 157, 13, 74, 217, 130, 6, 121, 147, 9, 179, 75, 241, 138, 180, 129, 21, 172, 211, 121, 51, 161, 1, 54, 7, 43, 70, 10, 95, 63}
				if digestSum(r.lines.pending.hash) != want {
					t.Fatalf("64 MiB line did not hash all of its bytes")
				}
			case "million diagnostics":
				long := output("TestA", "    fixture.go:120: NOT RUN "+strings.Repeat("x", 1024)+"\n")
				for range 1024 {
					add(long)
				}
				short := output("TestA", "    fixture.go:120: NOT RUN short\n")
				for range million - 1024 {
					add(short)
				}
				if r.notRun.count != million || len(r.notRun.prefixes) > 1024 || r.notRun.bytes != 768<<10 {
					t.Fatalf("million diagnostics did not preserve the bounded summary and full count")
				}
				if len(r.notRun.prefixes[0]) != 1024 {
					t.Fatalf("diagnostic entry prefix exceeded 1 KiB")
				}
			}
			retained := int64(heapAlloc()) - int64(before)
			runtime.KeepAlive(a)
			if retained >= 1<<20 {
				t.Fatalf("retained heap = %d bytes, limit is 1 MiB", retained)
			}
			t.Logf("post-GC retained heap delta = %d bytes", retained)
			add(event("skip", "TestA"))
			add(event("pass", ""))
			ledger, err := a.Finish(0)
			if err != nil || ledger.Top != (counts{skip: 1}) {
				t.Fatalf("stress input did not finish as one skip: %v, %v", ledger.Top, err)
			}
		})
	}
}

func heapAlloc() uint64 {
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return stats.HeapAlloc
}

func TestAccountingFinality(t *testing.T) {
	for _, row := range []struct {
		name, want string
		rows       []Event
		exit       int
	}{
		{"success", "", seeded(event("run", "TestA"), event("pass", "TestA"), event("pass", "")), 0},
		{"add refusal", "store-runner: FAIL result without start: TestA", seeded(event("pass", "TestA")), 7},
		{"finish refusal", "store-runner: FAIL missing result: TestA (started, no result; worker exited 2)",
			seeded(event("run", "TestA"), event("fail", "")), 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			a := NewAccounting("fixture", []string{"TestA"}, fixtureSeed)
			var addErr error
			for _, e := range row.rows {
				addErr = a.Add(e)
			}
			first, firstErr := a.Finish(row.exit)
			if got := fmt.Sprint(firstErr); row.want == "" && firstErr != nil || row.want != "" && got != row.want {
				t.Fatalf("finish error = %q, want %q", got, row.want)
			}
			if addErr != nil && firstErr != addErr {
				t.Fatalf("finish lost the original Add refusal")
			}
			wantError(t, a.Add(event("future", "")), "store-runner: FAIL events: event after finish")
			second, secondErr := a.Finish(99)
			if firstErr != secondErr || first.ExitStatus != second.ExitStatus || first.Top != second.Top || first.Sub != second.Sub {
				t.Fatalf("second Finish changed the original return")
			}
		})
	}
}

func TestSkipLogSelection(t *testing.T) {
	t.Run("error after ordinary log", func(t *testing.T) {
		earlier := output("TestA", "    example.go:1: ordinary\n")
		later := output("TestA", "    example.go:2: NOT RUN error\n        NOT RUN raw error output\n")
		later.OutputType = "error"
		ledger := accountOutput(t, earlier, later)
		r := ledger.Tests["TestA"]
		if string(r.skip.prefix) != "ordinary" {
			t.Fatalf("error output replaced the last ordinary skip log")
		}
		if !slices.Equal(r.notRun.prefixes, []string{"NOT RUN error"}) {
			t.Fatalf("wrong source-framed error diagnostics")
		}
		if ledger.rawNotRun.count != 1 || ledger.rawNotRun.sum != sha256.Sum256([]byte("NOT RUN raw error output")) {
			t.Fatalf("indented error output did not count at package scope")
		}
	})
	t.Run("previous logs are excluded", func(t *testing.T) {
		a := paritySkipRun([]string{"    example.go:1: earlier"}, "same")
		b := paritySkipRun(nil, "same")
		_, err := Compare(a, b, nil, nil)
		assertParityError(t, err, "")
	})
}

func TestLateDiagnosticTrailingSpace(t *testing.T) {
	const location = "    example.go:1: "
	late := strings.Repeat(" ", linePrefixLimit+1) + "NOT RUN late"
	a := parityDiagnosticRun(location + late + "\n")
	b := parityDiagnosticRun(location+late, " \t\u2003", "\n")
	_, err := Compare(a, b, nil, nil)
	assertParityError(t, err, "")
	r := outputLedger(t, output("TestA", location+late+" \n"))
	if !slices.Equal(r.notRun.prefixes, []string{"NOT RUN late"}) {
		t.Fatalf("diagnostic beyond the retained prefix was lost")
	}
}

func TestOutputPendingReset(t *testing.T) {
	r := outputLedger(t, output("TestA", "    example.go:1: NOT RUN first"), frameOutput("TestA"),
		output("TestA", "    example.go:2: NOT RUN second\n"))
	if !slices.Equal(r.notRun.prefixes, []string{"NOT RUN first", "NOT RUN second"}) {
		t.Fatalf("flushed line was reused in the next output")
	}
}

func TestSourceLocationRestarts(t *testing.T) {
	for _, row := range []struct{ name, location, want string }{
		{"doubled colon", "example::12: ", "after"},
		{"colon digit restart", "example:1:12: ", "after"},
		{"colon colon restart", "example:1::12: ", "after"},
		{"mixed digits and letters", "example:12x: ", "before"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := outputLedger(t, output("TestA", "    example.go:1: before\n"),
				output("TestA", "    "+row.location+"after\n"))
			if string(r.skip.prefix) != row.want {
				t.Fatalf("location restart kept the wrong skip log")
			}
		})
	}
}
