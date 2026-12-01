package main

import (
	"strings"
	"testing"
)

func TestLedgerAccountingSources(t *testing.T) {
	listed := []string{"TestZulu", "TestAlpha", "TestMiddle"}
	serial, err := plan(listed, 1)
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	err = writeAccounting(&text, listed, serial, nil, true)
	want := "listed TestZulu\nlisted TestAlpha\nlisted TestMiddle\n" +
		"assigned parallel 0 TestZulu\nassigned parallel 0 TestAlpha\nassigned parallel 0 TestMiddle\n"
	if err == nil || err.Error() != "store-runner: FAIL accounting: missing observation" || text.String() != want {
		t.Fatalf("serial plan without a stream: %v\n%s", err, text.String())
	}

	changed, err := buildStorePlan(listed, 2, []inventoryEntry{{"TestAlpha", "fixture"}}, inventoryEntry{"TestZulu", "fixture"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	workers := []workerObservations{
		{workerLocation{"exclusive", 0}, observations{"TestAlpha": {1, 1, "skip"}}},
		{workerLocation{"parallel", 0}, observations{"TestZulu": {1, 1, "pass"}}},
		{workerLocation{"parallel", 1}, observations{"TestMiddle": {1, 1, "fail"}}},
	}
	text.Reset()
	err = writeAccounting(&text, listed, changed, workers, true)
	want = "listed TestZulu\nlisted TestAlpha\nlisted TestMiddle\n" +
		"assigned exclusive 0 TestAlpha\nassigned parallel 0 TestZulu\nassigned parallel 1 TestMiddle\n" +
		"observed exclusive 0 TestAlpha 1 1 skip\nobserved parallel 0 TestZulu 1 1 pass\nobserved parallel 1 TestMiddle 1 1 fail\n" +
		"store-runner-accounting: listed=3 started=3 completed=3 duplicate=0 missing=0 unexpected=0 wrong-worker=0 parallel-workers=2 exclusive-workers=1\n"
	if err != nil || text.String() != want {
		t.Fatalf("changed plan and independent streams: %v\n%s", err, text.String())
	}
}

func TestLedgerAccountingEmpty(t *testing.T) {
	var text strings.Builder
	if err := writeAccounting(&text, nil, storePlan{}, nil, true); err != nil || text.Len() != 0 {
		t.Fatalf("unavailable listing produced rows: %v\n%s", err, text.String())
	}
}

func TestLedgerAccountingRefusals(t *testing.T) {
	hidden := "Test" + strings.Repeat("a", 64)
	otherHidden := "Test" + strings.Repeat("b", 64)
	one := []string{"TestOne"}
	worker := workerObservations{workerLocation{"parallel", 0}, observations{"TestOne": {1, 1, "pass"}}}
	for _, test := range []struct {
		name, want string
		listed     []string
		slots      []testSlot
		workers    []workerObservations
	}{
		{"alias", "duplicate listed name", []string{hidden, otherHidden}, []testSlot{{assigned: []string{hidden, otherHidden}}},
			[]workerObservations{{workerLocation{"parallel", 0}, observations{hidden: {1, 1, "pass"}, otherHidden: {1, 1, "pass"}}}}},
		{"unlisted assignment", "unlisted assignment", one, []testSlot{{assigned: []string{"TestOne", "TestExtra"}}}, []workerObservations{worker}},
		{"duplicate assignment", "duplicate assignment", one, []testSlot{{assigned: one}, {assigned: one}}, []workerObservations{worker}},
		{"missing assignment", "missing assignment", one, nil, nil},
		{"duplicate observation", "duplicate observation", one, []testSlot{{assigned: one}}, []workerObservations{worker, worker}},
		{"wrong phase", "wrong worker", one, []testSlot{{assigned: one}}, []workerObservations{{workerLocation{"exclusive", 0}, worker.tests}}},
		{"wrong slot", "wrong worker", one, []testSlot{{assigned: one}}, []workerObservations{{workerLocation{"parallel", 1}, worker.tests}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var text strings.Builder
			err := writeAccounting(&text, test.listed, storePlan{slots: test.slots}, test.workers, true)
			if err == nil || err.Error() != "store-runner: FAIL accounting: "+test.want {
				t.Fatalf("got %v, want store-runner: FAIL accounting: %s", err, test.want)
			}
			if strings.Contains(text.String(), "store-runner-accounting:") {
				t.Fatal("receipt published despite rejected accounting")
			}
			if test.name == "alias" && !strings.HasPrefix(text.String(), "listed <name>\nlisted <name>\n"+
				"assigned parallel 0 <name>\nassigned parallel 0 <name>\n"+
				"observed parallel 0 <name> 1 1 pass\nobserved parallel 0 <name> 1 1 pass\n") {
				t.Fatal("ledger did not redact names in all three row types")
			}
		})
	}
}

func TestLedgerAccountingJoinsRawNames(t *testing.T) {
	listed := "Test" + strings.Repeat("A", 64)
	observed := "Test" + strings.Repeat("B", 64)
	plan := storePlan{slots: []testSlot{{assigned: []string{listed}}}}
	workers := []workerObservations{{workerLocation{"parallel", 0}, observations{observed: {1, 1, "pass"}}}}
	var text strings.Builder
	err := writeAccounting(&text, []string{listed}, plan, workers, true)
	const diagnostic = "store-runner: FAIL accounting: unexpected observation"
	if err == nil || err.Error() != diagnostic {
		t.Errorf("got %v, want %q", err, diagnostic)
	}
	const rows = "listed <name>\nassigned parallel 0 <name>\nobserved parallel 0 <name> 1 1 pass\n"
	if text.String() != rows {
		t.Errorf("ledger must contain %q and no receipt", rows)
	}
}

func TestLedgerAccountingWrongWorkerRows(t *testing.T) {
	plan := storePlan{slots: []testSlot{{assigned: []string{"TestOne"}}}}
	workers := []workerObservations{{workerLocation{"exclusive", 0}, observations{"TestOne": {1, 1, "pass"}}}}
	var text strings.Builder
	err := writeAccounting(&text, []string{"TestOne"}, plan, workers, true)
	const diagnostic = "store-runner: FAIL accounting: wrong worker"
	if err == nil || err.Error() != diagnostic {
		t.Fatalf("got %v, want %q", err, diagnostic)
	}
	for _, row := range []string{"assigned parallel 0 TestOne\n", "observed exclusive 0 TestOne 1 1 pass\n"} {
		if !strings.Contains(text.String(), "\n"+row) {
			t.Errorf("ledger missing %q, got %q", row, text.String())
		}
	}
}

func TestLedgerObservationsIncludeNamedOutput(t *testing.T) {
	var recorded observations
	recorded.add(Event{Action: "output", Test: "TestOne"})
	recorded.add(Event{Action: "output", Test: "TestParent/child"})
	recorded.add(Event{Action: "pass"})
	recorded.add(Event{Action: "build-output", Test: "TestBuild"})
	var text strings.Builder
	err := writeAccounting(&text, []string{"TestOne"}, storePlan{slots: []testSlot{{assigned: []string{"TestOne"}}}},
		[]workerObservations{{workerLocation{"parallel", 0}, recorded}}, true)
	const want = "listed TestOne\nassigned parallel 0 TestOne\nobserved parallel 0 TestOne 0 0 -\n"
	if err == nil || err.Error() != "store-runner: FAIL accounting: start count is not one" || text.String() != want {
		t.Fatalf("named output without lifecycle events: %v\n%s", err, text.String())
	}
}
