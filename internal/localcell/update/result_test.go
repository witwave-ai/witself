package update

import (
	"errors"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"regexp"
	"testing"
)

// resultConstants reads every typed constant of result.go, so that a word that
// no list here has is seen.
func resultConstants(t *testing.T, typeName string) map[string]string {
	t.Helper()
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
	wordType := scope.Lookup(typeName)
	if wordType == nil || wordType.Type().Underlying() != types.Typ[types.String] {
		t.Fatalf("%s must be a string type", typeName)
	}
	declared := map[string]string{}
	for _, name := range scope.Names() {
		if c, ok := scope.Lookup(name).(*types.Const); ok && types.Identical(c.Type(), wordType.Type()) {
			declared[name] = constant.StringVal(c.Val())
		}
	}
	return declared
}

func TestResultWords(t *testing.T) {
	for _, table := range []struct {
		typeName string
		count    int
		words    map[string]string
	}{
		{"ResultToken", 7, map[string]string{
			"ResultUpdated":            "updated",
			"ResultUpdatedNotReady":    "updated_not_ready",
			"ResultNotUpdated":         "not_updated",
			"ResultNotUpdatedNotReady": "not_updated_not_ready",
			"ResultHeld":               "held",
			"ResultRefused":            "refused",
			"ResultUnfinished":         "unfinished",
		}},
		{"ResultReason", 28, map[string]string{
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
			"ReasonNothingPending":          "nothing_pending",
			"ReasonNothingToDiscard":        "nothing_to_discard",
			"ReasonOperationMismatch":       "operation_mismatch",
			"ReasonUpdateCommitted":         "update_committed",
			"ReasonDiscarded":               "discarded",
			"ReasonActivationPending":       "activation_pending",
			"ReasonSettlementUnfinished":    "settlement_unfinished",
			"ReasonDataHeld":                "data_held",
			"ReasonProcessAlive":            "process_alive",
		}},
	} {
		t.Run(table.typeName, func(t *testing.T) {
			if len(table.words) != table.count {
				t.Fatalf("the list has %d words, want %d", len(table.words), table.count)
			}
			declared := resultConstants(t, table.typeName)
			for name, want := range table.words {
				if got := declared[name]; got != want {
					t.Errorf("%s = %q, want %q", name, got, want)
				}
				delete(declared, name)
			}
			for name := range declared {
				t.Errorf("unexpected result word %s", name)
			}
		})
	}
}

func TestResultWordSpelling(t *testing.T) {
	spelling := regexp.MustCompile(`^[a-z]+(_[a-z]+)*$`)
	for _, typeName := range []string{"ResultToken", "ResultReason"} {
		for name, word := range resultConstants(t, typeName) {
			t.Run(name, func(t *testing.T) {
				if !spelling.MatchString(word) {
					t.Errorf("%q is not lowercase words with single underscores", word)
				}
			})
		}
	}
}

func TestResultReasonFits(t *testing.T) {
	outcomes := [...]ResultToken{
		"updated", "updated_not_ready", "not_updated", "not_updated_not_ready", "held", "refused", "unfinished",
		"", "not updated",
	}
	reasons := [...]ResultReason{
		"already_installed", "target_not_newer", "nothing_pending", "nothing_to_discard", "operation_mismatch",
		"update_committed", "release_pair_not_supported", "development_build", "set_not_accepted",
		"cell_never_started", "cell_differs", "history_missing", "names_not_ours", "leftover_unexplained",
		"not_enough_space", "file_system_not_supported", "processes_not_visible", "busy", "stopped",
		"step_failed", "discarded", "activation_pending", "settlement_unfinished", "data_held",
		"lock_lost", "records_not_readable", "process_alive", "state_unclear",
		"", "other",
	}
	type pair struct {
		outcome ResultToken
		reason  ResultReason
	}
	// M640 point 10.
	pairs := map[pair]bool{
		{"refused", "already_installed"}:               true,
		{"refused", "target_not_newer"}:                true,
		{"refused", "nothing_pending"}:                 true,
		{"refused", "nothing_to_discard"}:              true,
		{"refused", "operation_mismatch"}:              true,
		{"refused", "update_committed"}:                true,
		{"refused", "release_pair_not_supported"}:      true,
		{"refused", "development_build"}:               true,
		{"refused", "set_not_accepted"}:                true,
		{"refused", "cell_never_started"}:              true,
		{"refused", "cell_differs"}:                    true,
		{"refused", "history_missing"}:                 true,
		{"refused", "names_not_ours"}:                  true,
		{"refused", "leftover_unexplained"}:            true,
		{"refused", "not_enough_space"}:                true,
		{"refused", "file_system_not_supported"}:       true,
		{"refused", "processes_not_visible"}:           true,
		{"refused", "busy"}:                            true,
		{"refused", "stopped"}:                         true,
		{"not_updated", "step_failed"}:                 true,
		{"not_updated", "stopped"}:                     true,
		{"not_updated", "discarded"}:                   true,
		{"not_updated_not_ready", "step_failed"}:       true,
		{"not_updated_not_ready", "stopped"}:           true,
		{"not_updated_not_ready", "discarded"}:         true,
		{"held", "activation_pending"}:                 true,
		{"updated", ""}:                                true,
		{"updated_not_ready", "settlement_unfinished"}: true,
		{"updated_not_ready", "data_held"}:             true,
		{"unfinished", "busy"}:                         true,
		{"unfinished", "lock_lost"}:                    true,
		{"unfinished", "records_not_readable"}:         true,
		{"unfinished", "process_alive"}:                true,
		{"unfinished", "state_unclear"}:                true,
	}
	asked, found := 0, 0
	for _, outcome := range outcomes {
		for _, reason := range reasons {
			asked++
			if pairs[pair{outcome, reason}] {
				found++
			}
			if got, want := ResultReasonFits(outcome, reason), pairs[pair{outcome, reason}]; got != want {
				t.Errorf("outcome %q with reason %q fits = %t, want %t", outcome, reason, got, want)
			}
		}
	}
	if asked != 9*30 || found != 34 || len(pairs) != 34 {
		t.Fatalf("asked %d pairs and found %d of %d, want 270 and 34 of 34", asked, found, len(pairs))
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
			ResultDirectionUnknown: {"not_updated_not_ready", "not_updated_not_ready"},
			ResultDirectionAbort:   {"not_updated_not_ready", "not_updated"},
		},
		ResultDirectionHeld: {
			ResultDirectionUnknown: {"held", "held"},
			ResultDirectionHeld:    {"held", "held"},
		},
		ResultDirectionForward: {
			ResultDirectionUnknown: {"updated_not_ready", "updated_not_ready"},
			ResultDirectionForward: {"updated_not_ready", "updated"},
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
								want == "not_updated" && command == ResultDiscard && ownDiscard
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
		{"settlement-direction-unknown", committed, func(o *observed) { o.settlement.Direction = ResultDirectionUnknown }, "updated_not_ready", false},
		{"pending-unknown", committed, func(o *observed) { o.settlement.NoPendingUpdateFenceOrActivatingRow = ResultUnknown }, "updated_not_ready", false},
		{"selection-unknown", committed, func(o *observed) { o.settlement.Selection = ResultUnknown }, "updated_not_ready", false},
		{"entry-and-binding-unknown", committed, func(o *observed) { o.settlement.EntryAndApplicableBinding = ResultUnknown }, "updated_not_ready", false},
		{"database-and-manifest-unknown", committed, func(o *observed) { o.settlement.DatabaseAndManifest = ResultUnknown }, "updated_not_ready", false},
		{"reference-and-terminal-unknown", committed, func(o *observed) { o.settlement.RetainedReferenceAndTerminalEvidence = ResultUnknown }, "updated_not_ready", false},
		{"candidate-departure-unknown", committed, func(o *observed) { o.settlement.CandidateDeparture = ResultUnknown }, "updated_not_ready", false},
		{"stopped-unknown", committed, func(o *observed) { o.settlement.Stopped = ResultUnknown }, "updated_not_ready", false},
		{"stopped-outside", committed, func(o *observed) { o.settlement.Stopped = 255 }, "updated_not_ready", false},
		{"open-forward", committed, func(o *observed) { o.settlement.Stopped = ResultAbsent }, "updated_not_ready", false},
		{"committed-apply", committed, nil, "updated", true},
		{"committed-status", committed, func(o *observed) { o.command = ResultStatus }, "updated", false},
		{"committed-discard", committed, func(o *observed) { o.command = ResultDiscard }, "updated", false},
		{"own-completed-discard", aborted, nil, "not_updated", true},
		{"completed-abort-apply", aborted, func(o *observed) { o.command = ResultApply }, "not_updated", false},
		{"other-discard", aborted, func(o *observed) { o.ownDiscard = false }, "not_updated", false},
		{"open-abort", aborted, func(o *observed) { o.settlement.Stopped = ResultAbsent }, "not_updated_not_ready", false},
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
