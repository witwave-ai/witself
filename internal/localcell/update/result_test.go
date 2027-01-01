package update

import (
	"errors"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"testing"
)

func TestResultReasons(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "result.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var config types.Config
	pkg, err := config.Check("update", fset, []*ast.File{file}, nil)
	if err != nil {
		t.Fatal(err)
	}
	scope := pkg.Scope()
	reasonType := scope.Lookup("ResultReason")
	if reasonType == nil || reasonType.Type().Underlying() != types.Typ[types.String] {
		t.Fatal("ResultReason must be a string type")
	}
	declared := map[string]string{}
	for _, name := range scope.Names() {
		if c, ok := scope.Lookup(name).(*types.Const); ok && types.Identical(c.Type(), reasonType.Type()) {
			declared[name] = constant.StringVal(c.Val())
		}
	}
	for name, want := range map[string]ResultReason{
		"ReasonDevelopmentBuild":        "development_build",
		"ReasonSetNotAccepted":          "set_not_accepted",
		"ReasonAlreadyInstalled":        "already_installed",
		"ReasonTargetNotNewer":          "target_not_newer",
		"ReasonReleasePairNotSupported": "release_pair_not_supported",
		"ReasonNamesNotOurs":            "names_not_ours",
		"ReasonNotEnoughSpace":          "not_enough_space",
		"ReasonFileSystemNotSupported":  "file_system_not_supported",
		"ReasonCellNeverStarted":        "cell_never_started",
		"ReasonCellDiffers":             "cell_differs",
		"ReasonHistoryMissing":          "history_missing",
		"ReasonLeftoverUnexplained":     "leftover_unexplained",
		"ReasonProcessesNotVisible":     "processes_not_visible",
		"ReasonBusy":                    "busy",
		"ReasonStopped":                 "stopped",
		"ReasonLockLost":                "lock_lost",
		"ReasonRecordsNotReadable":      "records_not_readable",
		"ReasonStateUnclear":            "state_unclear",
		"ReasonStepFailed":              "step_failed",
	} {
		t.Run(name, func(t *testing.T) {
			if got := declared[name]; got != string(want) {
				t.Errorf("reason = %q, want %q", got, want)
			}
		})
		delete(declared, name)
	}
	for name := range declared {
		t.Errorf("unexpected result reason %s", name)
	}
}

func TestRefusal(t *testing.T) {
	cause := errors.New("private cause")
	t.Run("object", func(t *testing.T) {
		err := &Refusal{Token: ResultRefused, Reason: "leftover_unexplained", Object: "private/object"}
		if got := err.Error(); got != "refused: leftover_unexplained" {
			t.Errorf("refusal = %q, want only the token and reason", got)
		}
	})
	t.Run("cause", func(t *testing.T) {
		err := &Refusal{Token: ResultUnfinished, Reason: "records_not_readable", Cause: cause}
		if got := err.Error(); got != "unfinished: records_not_readable" {
			t.Errorf("refusal = %q, want only the token and reason", got)
		}
	})
	t.Run("unwrap", func(t *testing.T) {
		err := &Refusal{Token: ResultUnfinished, Reason: "records_not_readable", Cause: cause}
		if !errors.Is(err, cause) {
			t.Error("refusal does not unwrap its cause")
		}
	})
}

func TestFinalUpdateResultProduct(t *testing.T) {
	type tableCell struct{ open, settled string }
	// CUTBOOK2 §11.1, expanded by the journal direction and the direction
	// seen during settlement. Unlisted combinations are unfinished.
	table := map[ResultDirection]map[ResultDirection]tableCell{
		ResultDirectionAbort: {
			ResultDirectionUnknown: {"not updated, not ready", "not updated, not ready"},
			ResultDirectionAbort:   {"not updated, not ready", "not updated"},
		},
		ResultDirectionHeld: {
			ResultDirectionUnknown: {"held", "held"},
			ResultDirectionHeld:    {"held", "held"},
		},
		ResultDirectionForward: {
			ResultDirectionUnknown: {"updated, not ready", "updated, not ready"},
			ResultDirectionForward: {"updated, not ready", "updated"},
		},
		ResultDirectionRefused: {
			ResultDirectionUnknown: {"refused", "refused"},
		},
	}
	directions := [...]ResultDirection{
		ResultDirectionUnknown, ResultDirectionAbort, ResultDirectionHeld,
		ResultDirectionForward, ResultDirectionRefused,
	}
	predicates := [...]ResultPredicate{ResultPresent, ResultAbsent, ResultUnknown}
	commands := [...]ResultCommand{ResultApply, ResultDiscard, ResultStatus}
	discards := [...]bool{false, true}
	const predicatesPerObservation = 7
	const combinations = 3 * 3 * 3 * 3 * 3 * 3 * 3
	rows := 0
	for _, journalDirection := range directions {
		for _, comparison := range predicates {
			journal := JournalResultObservation{Direction: journalDirection, Comparison: comparison}
			for _, settlementDirection := range directions {
				cell := table[journalDirection][settlementDirection]
				for combination := range combinations {
					var predicate [predicatesPerObservation]ResultPredicate
					digits := combination
					for i := range predicate {
						predicate[i] = predicates[digits%len(predicates)]
						digits /= len(predicates)
					}
					settlement := SettlementObservation{
						Direction:                            settlementDirection,
						NoPendingUpdateFenceOrActivatingRow:  predicate[0],
						Selection:                            predicate[1],
						EntryAndApplicableBinding:            predicate[2],
						DatabaseAndManifest:                  predicate[3],
						RetainedReferenceAndTerminalEvidence: predicate[4],
						CandidateDeparture:                   predicate[5],
						Stopped:                              predicate[6],
					}
					want := cell.open
					// Only the first tuple consists entirely of positive proofs.
					if combination == 0 {
						want = cell.settled
					}
					if want == "" || (want != "refused" && comparison != ResultPresent) {
						want = "unfinished"
					}
					for _, command := range commands {
						for _, ownDiscard := range discards {
							wantSuccess := want == "updated" && command == ResultApply ||
								want == "not updated" && command == ResultDiscard && ownDiscard
							got, success := FinalUpdateResult(command, journal, settlement, ownDiscard)
							if string(got) != want || success != wantSuccess {
								t.Fatalf("row %d, command %d, own discard %t, journal %v, settlement %v: got (%q, %t), want (%q, %t)",
									rows, command, ownDiscard, journal, settlement, got, success, want, wantSuccess)
							}
							rows++
						}
					}
				}
			}
		}
	}
	if rows != 984150 {
		t.Fatalf("evaluated %d rows, want 984150", rows)
	}
}

func TestFinalUpdateResultRules(t *testing.T) {
	type observed struct {
		command    ResultCommand
		journal    JournalResultObservation
		settlement SettlementObservation
		ownDiscard bool
	}
	committed := observed{
		command: ResultApply,
		journal: JournalResultObservation{Direction: ResultDirectionForward, Comparison: ResultPresent},
		settlement: SettlementObservation{
			Direction:                            ResultDirectionForward,
			NoPendingUpdateFenceOrActivatingRow:  ResultPresent,
			Selection:                            ResultPresent,
			EntryAndApplicableBinding:            ResultPresent,
			DatabaseAndManifest:                  ResultPresent,
			RetainedReferenceAndTerminalEvidence: ResultPresent,
			CandidateDeparture:                   ResultPresent,
			Stopped:                              ResultPresent,
		},
	}
	aborted := committed
	aborted.journal.Direction = ResultDirectionAbort
	aborted.settlement.Direction = ResultDirectionAbort
	aborted.command, aborted.ownDiscard = ResultDiscard, true
	tests := []struct {
		name    string
		input   observed
		change  func(*observed)
		want    string
		success bool
	}{
		{"invalid-command-unset", committed, func(o *observed) { o.command = 0 }, "unfinished", false},
		{"invalid-command-outside", committed, func(o *observed) { o.command = 255 }, "unfinished", false},
		{"invalid-settlement-direction", committed, func(o *observed) { o.settlement.Direction = 255 }, "unfinished", false},
		{"directions-disagree", committed, func(o *observed) { o.settlement.Direction = ResultDirectionAbort }, "unfinished", false},
		{"refused-before-effect", committed, func(o *observed) {
			o.journal = JournalResultObservation{Direction: ResultDirectionRefused}
			o.settlement = SettlementObservation{}
		}, "refused", false},
		{"refusal-as-settlement-direction", committed, func(o *observed) {
			o.journal = JournalResultObservation{Direction: ResultDirectionRefused}
			o.settlement = SettlementObservation{Direction: ResultDirectionRefused}
		}, "unfinished", false},
		{"journal-comparison-unknown", committed, func(o *observed) { o.journal.Comparison = ResultUnknown }, "unfinished", false},
		{"journal-comparison-absent", committed, func(o *observed) { o.journal.Comparison = ResultAbsent }, "unfinished", false},
		{"settlement-direction-unknown", committed, func(o *observed) { o.settlement.Direction = ResultDirectionUnknown }, "updated, not ready", false},
		{"pending-unknown", committed, func(o *observed) { o.settlement.NoPendingUpdateFenceOrActivatingRow = ResultUnknown }, "updated, not ready", false},
		{"selection-unknown", committed, func(o *observed) { o.settlement.Selection = ResultUnknown }, "updated, not ready", false},
		{"entry-and-binding-unknown", committed, func(o *observed) { o.settlement.EntryAndApplicableBinding = ResultUnknown }, "updated, not ready", false},
		{"database-and-manifest-unknown", committed, func(o *observed) { o.settlement.DatabaseAndManifest = ResultUnknown }, "updated, not ready", false},
		{"reference-and-terminal-unknown", committed, func(o *observed) { o.settlement.RetainedReferenceAndTerminalEvidence = ResultUnknown }, "updated, not ready", false},
		{"candidate-departure-unknown", committed, func(o *observed) { o.settlement.CandidateDeparture = ResultUnknown }, "updated, not ready", false},
		{"stopped-unknown", committed, func(o *observed) { o.settlement.Stopped = ResultUnknown }, "updated, not ready", false},
		{"stopped-outside", committed, func(o *observed) { o.settlement.Stopped = 255 }, "updated, not ready", false},
		{"open-forward", committed, func(o *observed) { o.settlement.Stopped = ResultAbsent }, "updated, not ready", false},
		{"committed-apply", committed, nil, "updated", true},
		{"committed-status", committed, func(o *observed) { o.command = ResultStatus }, "updated", false},
		{"committed-discard", committed, func(o *observed) { o.command = ResultDiscard }, "updated", false},
		{"own-completed-discard", aborted, nil, "not updated", true},
		{"completed-abort-apply", aborted, func(o *observed) { o.command = ResultApply }, "not updated", false},
		{"other-discard", aborted, func(o *observed) { o.ownDiscard = false }, "not updated", false},
		{"open-abort", aborted, func(o *observed) { o.settlement.Stopped = ResultAbsent }, "not updated, not ready", false},
		{"exact-hold", committed, func(o *observed) {
			o.journal.Direction = ResultDirectionHeld
			o.settlement = SettlementObservation{}
		}, "held", false},
		{"held-agreement", committed, func(o *observed) {
			o.journal.Direction = ResultDirectionHeld
			o.settlement.Direction = ResultDirectionHeld
		}, "held", false},
		{"unclassifiable", committed, func(o *observed) {
			o.journal.Direction = ResultDirectionUnknown
			o.settlement = SettlementObservation{}
		}, "unfinished", false},
		{"invalid-journal-direction", committed, func(o *observed) {
			o.journal.Direction = 255
			o.settlement = SettlementObservation{}
		}, "unfinished", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			o := tc.input
			if tc.change != nil {
				tc.change(&o)
			}
			got, success := FinalUpdateResult(o.command, o.journal, o.settlement, o.ownDiscard)
			if string(got) != tc.want || success != tc.success {
				t.Fatalf("result = (%q, %t), want (%q, %t)", got, success, tc.want, tc.success)
			}
		})
	}
}

func TestUpdateStatusAdviceReasons(t *testing.T) {
	reasons := [...]StatusAdvice{
		UpdateAdviceNone,
		UpdateAdviceRunningOrBusyHost,
		UpdateAdviceUncleanSource,
		UpdateAdviceUnknownSourceCensus,
		UpdateAdviceOldHostPendingUpdate,
		UpdateAdviceHeldIntent,
		UpdateAdviceForwardSettlement,
		UpdateAdviceStoppedSettlement,
		UpdateAdviceUnclassifiable,
		UpdateAdviceMarkedRemoval,
	}
	if len(reasons) != 10 {
		t.Fatalf("status advice has %d reasons, want 10 including no advice", len(reasons))
	}
	for i, reason := range reasons {
		if reason != StatusAdvice(i) {
			t.Fatalf("status advice row %d has reason %d", i, reason)
		}
	}
}
