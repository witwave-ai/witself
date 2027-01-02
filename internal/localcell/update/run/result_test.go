package run

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

const finalTestOperation = "Op-42"

// finalTest holds what the last readings return. errs is keyed by the name of the reading.
type finalTest struct {
	final      port.Final
	image      update.DiscardImage
	members    update.SettlementObservation
	activating bool
	errs       map[string]error
	lostIn     string // The hold ends inside this reading.
	ending     Ending
}

type finalTestWord struct {
	token   update.ResultToken
	reason  update.ResultReason
	success bool
}

func finalTestComplete() update.SettlementObservation {
	return update.SettlementObservation{
		NoPendingUpdateFenceOrActivatingRow: update.ResultPresent, Selection: update.ResultPresent,
		EntryAndApplicableBinding: update.ResultPresent, DatabaseAndManifest: update.ResultPresent,
		RetainedReferenceAndTerminalEvidence: update.ResultPresent,
	}
}

func finalTestOpen(image update.DiscardImage) finalTest {
	return finalTest{image: image, final: port.Final{Opening: port.Opening{
		Subject: port.Subject{ID: finalTestOperation, Generation: 7}, Mark: update.NextAbsent, Operation: update.NextOpen,
		Prefix: update.NextExact, Suffix: update.NextAbsent, Fence: update.NextFenceExact,
	}}, ending: Ending{Command: update.ResultApply, Operation: finalTestOperation}}
}

// A closed line has no generation. The switch of the same reading has it.
func finalTestClosed(direction update.NextOperation, image update.DiscardImage) finalTest {
	return finalTest{image: image, members: finalTestComplete(), final: port.Final{
		Opening:   port.Opening{Subject: port.Subject{ID: finalTestOperation}, Mark: update.NextAbsent, Fence: update.NextFenceAbsent, Closed: true},
		Direction: direction, Switch: port.Switch{Subject: port.Subject{ID: finalTestOperation, Generation: 7}},
	}, ending: Ending{Command: update.ResultApply, Operation: finalTestOperation}}
}

func finalTestIdle() finalTest {
	return finalTest{final: port.Final{Opening: port.Opening{
		Mark: update.NextAbsent, Operation: update.NextNoOperation, Fence: update.NextFenceAbsent,
	}}, ending: Ending{Command: update.ResultApply}}
}

func (f finalTest) with(change func(*finalTest)) finalTest {
	change(&f)
	return f
}

func finalTestRefusal(token update.ResultToken, reason update.ResultReason) *update.Refusal {
	return &update.Refusal{Token: token, Reason: reason, Cause: errors.New("private cause")}
}

var finalTestLockLost = finalTestRefusal(update.ResultUnfinished, update.ReasonLockLost)

type finalTestKey struct{}

// run requires the exact calls, and that the closed table knows the printed pair.
func (f finalTest) run(t *testing.T, trace string, want finalTestWord) Answer {
	t.Helper()
	caller := context.WithValue(t.Context(), finalTestKey{}, "operation")
	var calls []string
	lost := f.errs["hold"]
	call := func(ctx context.Context, name string) error {
		t.Helper()
		if ctx != caller {
			t.Errorf("%s did not receive the context of the caller", name)
		}
		calls = append(calls, name)
		if name == f.lostIn {
			lost = errors.New("hold ended")
		}
		return f.errs[name]
	}
	seen := port.Switch{Subject: port.Subject{ID: f.final.Opening.Subject.ID, Generation: 7}}
	check := func(got port.Switch) {
		t.Helper()
		if got != seen {
			t.Errorf("a reading received the switch of %+v, want %+v", got.Subject, seen.Subject)
		}
	}
	answer := finish(caller, finalReadings{
		final: func(ctx context.Context) (port.Final, error) {
			if err := call(ctx, "final"); err != nil {
				return port.Final{}, err
			}
			return f.final, nil
		},
		readSwitch: func(ctx context.Context, subject port.Subject) (port.Switch, error) {
			if subject != f.final.Opening.Subject {
				t.Errorf("ReadSwitch received %+v", subject)
			}
			if err := call(ctx, "switch"); err != nil {
				return port.Switch{}, err
			}
			return seen, nil
		},
		journal: func(ctx context.Context, got port.Switch) (update.DiscardImage, error) {
			check(got)
			return f.image, call(ctx, "journal")
		},
		settled: func(ctx context.Context, got port.Switch, closed update.NextOperation) (update.SettlementObservation, error) {
			check(got)
			members := f.members
			members.Direction = map[update.NextOperation]update.ResultDirection{
				update.NextClosedForward: update.ResultDirectionForward, update.NextClosedAbort: update.ResultDirectionAbort,
			}[closed]
			return members, call(ctx, "settled")
		},
		activating: func(ctx context.Context) (bool, error) { return f.activating, call(ctx, "activating") },
		tags: func(ctx context.Context, got port.Switch) (string, string) {
			check(got)
			_ = call(ctx, "tags")
			return "v1.2.3", "v1.2.4"
		},
		hold: func(ctx context.Context) error {
			_ = call(ctx, "hold")
			return lost
		},
	}, f.ending)
	if got := strings.Join(calls, " "); got != trace {
		t.Errorf("last readings = %q, want %q", got, trace)
	}
	if got := (finalTestWord{answer.Token, answer.Reason, answer.Success}); got != want {
		t.Errorf("answer = %+v, want %+v", got, want)
	}
	if !update.ResultReasonFits(answer.Token, answer.Reason) {
		t.Errorf("the closed table has no pair %s, %q", answer.Token, answer.Reason)
	}
	return answer
}

const (
	finalTestOpenTrace    = "final switch journal tags hold"
	finalTestClosedTrace  = "final journal settled tags hold"
	finalTestForeignTrace = "final activating tags hold" // A closed update that this run did not open.
	finalTestStrangeTrace = "final switch activating tags hold"
	finalTestNoneTrace    = "final activating hold"
)

var (
	finalTestUnclear    = finalTestWord{update.ResultUnfinished, update.ReasonStateUnclear, false}
	finalTestUnreadable = finalTestWord{update.ResultUnfinished, update.ReasonRecordsNotReadable, false}
	finalTestLost       = finalTestWord{update.ResultUnfinished, update.ReasonLockLost, false}
)

func TestFinishWords(t *testing.T) {
	prepared, faulted := update.DiscardImagePrepared, update.DiscardImageFaulted
	canceled := func(f *finalTest) { f.ending.Canceled = true }
	discard := func(reason update.DiscardConsentReason, admission update.DiscardAdmission) func(*finalTest) {
		return func(f *finalTest) {
			f.ending.Command, f.ending.Cause = update.ResultDiscard, discardRefusal{reason, admission}
		}
	}
	for _, row := range []struct {
		name, trace string
		state       finalTest
		want        finalTestWord
	}{
		{"updated", finalTestClosedTrace, finalTestClosed(update.NextClosedForward, update.DiscardImageCommitted),
			finalTestWord{update.ResultUpdated, "", true}},
		{"settlement_unfinished", finalTestOpenTrace, finalTestOpen(update.DiscardImageCommitted),
			finalTestWord{update.ResultUpdatedNotReady, update.ReasonSettlementUnfinished, false}},
		{"data_held", finalTestOpenTrace, finalTestOpen(update.DiscardImageCommitted).with(func(f *finalTest) { f.ending.Held = true }),
			finalTestWord{update.ResultUpdatedNotReady, update.ReasonDataHeld, false}},
		{"not_updated_step_failed", finalTestClosedTrace, finalTestClosed(update.NextClosedAbort, prepared),
			finalTestWord{update.ResultNotUpdated, update.ReasonStepFailed, false}},
		{"not_updated_no_row", finalTestClosedTrace, finalTestClosed(update.NextClosedAbort, update.DiscardImageNone),
			finalTestWord{update.ResultNotUpdated, update.ReasonStepFailed, false}},
		{"not_updated_stopped", finalTestClosedTrace, finalTestClosed(update.NextClosedAbort, prepared).with(canceled),
			finalTestWord{update.ResultNotUpdated, update.ReasonStopped, false}},
		{"not_updated_discarded", finalTestClosedTrace, finalTestClosed(update.NextClosedAbort, faulted),
			finalTestWord{update.ResultNotUpdated, update.ReasonDiscarded, false}},
		{"not_ready_step_failed", finalTestOpenTrace, finalTestOpen(prepared),
			finalTestWord{update.ResultNotUpdatedNotReady, update.ReasonStepFailed, false}},
		{"not_ready_stopped", finalTestOpenTrace, finalTestOpen(prepared).with(canceled),
			finalTestWord{update.ResultNotUpdatedNotReady, update.ReasonStopped, false}},
		{"not_ready_discarded", finalTestOpenTrace, finalTestOpen(faulted),
			finalTestWord{update.ResultNotUpdatedNotReady, update.ReasonDiscarded, false}},
		{"held", finalTestOpenTrace, finalTestOpen(update.DiscardImageBound),
			finalTestWord{update.ResultHeld, update.ReasonActivationPending, false}},
		{"busy", finalTestNoneTrace, finalTestIdle().with(func(f *finalTest) {
			f.ending.Cause = finalTestRefusal(update.ResultUnfinished, update.ReasonBusy)
		}), finalTestWord{update.ResultUnfinished, update.ReasonBusy, false}},
		{"lock_lost", finalTestOpenTrace, finalTestOpen(prepared).with(func(f *finalTest) { f.lostIn = "tags" }), finalTestLost},
		{"records_not_readable", "final", finalTestOpen(prepared).with(func(f *finalTest) {
			f.errs = map[string]error{"final": errors.New("damaged")}
		}), finalTestUnreadable},
		{"process_alive", finalTestOpenTrace, finalTestOpen(update.DiscardImageUnknown).with(func(f *finalTest) {
			f.final.Stopped = finalTestRefusal(update.ResultUnfinished, update.ReasonProcessAlive)
		}), finalTestWord{update.ResultUnfinished, update.ReasonProcessAlive, false}},
		{"state_unclear", finalTestOpenTrace, finalTestOpen(update.DiscardImageUnknown).with(func(f *finalTest) {
			f.final.Stopped = errors.New("process record unproved")
		}), finalTestUnclear},
		{"nothing_to_discard", finalTestNoneTrace, finalTestIdle().with(discard(update.DiscardOperationRequired, update.DiscardNothingToDiscard)),
			finalTestWord{update.ResultRefused, update.ReasonNothingToDiscard, false}},
		{"operation_mismatch", finalTestStrangeTrace, finalTestOpen(update.DiscardImageBound).with(func(f *finalTest) {
			discard(update.DiscardOperationRequired, update.DiscardAdmissionNoConsent)(f)
			f.ending.Operation = ""
		}), finalTestWord{update.ResultRefused, update.ReasonOperationMismatch, false}},
		{"update_committed", finalTestOpenTrace, finalTestOpen(update.DiscardImageCommitted).with(discard(update.DiscardConsentGranted, update.DiscardAlreadyCommitted)),
			finalTestWord{update.ResultRefused, update.ReasonUpdateCommitted, false}},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := row.state.run(t, row.trace, row.want)
			tags := strings.Contains(row.trace, "tags")
			if tags != (answer.Installed == "v1.2.3" && answer.Target == "v1.2.4") || !tags && answer.Installed+answer.Target != "" {
				t.Errorf("tags = %q, %q", answer.Installed, answer.Target)
			}
			want := row.state.final.Opening.Subject.ID
			if row.trace == "final" {
				want = ""
			}
			if answer.Operation != want || answer.Object != "" {
				t.Errorf("operation, object = %q, %q, want the ID that was read and no object", answer.Operation, answer.Object)
			}
		})
	}
	t.Run("admission_with_object", func(t *testing.T) {
		state := finalTestIdle()
		refusal := finalTestRefusal(update.ResultRefused, update.ReasonNamesNotOurs)
		refusal.Object, state.ending.Cause = "bin/witself", errors.Join(errors.New("preparation"), refusal)
		answer := state.run(t, finalTestNoneTrace, finalTestWord{update.ResultRefused, update.ReasonNamesNotOurs, false})
		if answer != (Answer{Token: update.ResultRefused, Reason: update.ReasonNamesNotOurs, Object: "bin/witself"}) {
			t.Errorf("answer = %+v, want the handed refusal and its object alone", answer)
		}
	})
}

func TestFinishContradictoryDirection(t *testing.T) {
	finalTestClosed(update.NextClosedAbort, update.DiscardImageCommitted).run(t, finalTestClosedTrace, finalTestUnclear)
	finalTestClosed(update.NextClosedForward, update.DiscardImagePrepared).run(t, finalTestClosedTrace, finalTestUnclear)
}

func TestFinishStaleSuccess(t *testing.T) {
	good := finalTestClosed(update.NextClosedAbort, update.DiscardImageFaulted)
	for _, row := range []struct {
		name, trace string
		state       finalTest
		want        finalTestWord
	}{
		{"open_line", finalTestOpenTrace, finalTestOpen(update.DiscardImageFaulted),
			finalTestWord{update.ResultNotUpdatedNotReady, update.ReasonDiscarded, false}},
		{"other_operation", finalTestForeignTrace, good.with(func(f *finalTest) {
			f.final.Opening.Subject.ID, f.final.Switch.Subject.ID = "Op-43", "Op-43"
		}), finalTestUnclear},
		{"closed_line_beside_fence", "final", good.with(func(f *finalTest) {
			f.final.Opening.Fence, f.final.Direction, f.final.Switch = update.NextFenceForeign, "", port.Switch{}
		}), finalTestUnclear},
		{"no_update", finalTestNoneTrace, finalTestIdle().with(func(f *finalTest) { f.ending.Operation = finalTestOperation }), finalTestUnclear},
		{"bound_image", finalTestOpenTrace, finalTestOpen(update.DiscardImageBound),
			finalTestWord{update.ResultHeld, update.ReasonActivationPending, false}},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.state.ending.Command, row.state.ending.Discarded = update.ResultDiscard, true
			if answer := row.state.run(t, row.trace, row.want); answer.Operation != row.state.final.Opening.Subject.ID {
				t.Errorf("operation = %q, want the ID that was read", answer.Operation)
			}
		})
	}
	t.Run("closed_without_direction", func(t *testing.T) {
		good.with(func(f *finalTest) { f.final.Direction, f.final.Switch = "", port.Switch{} }).run(t, "final", finalTestUnreadable)
	})
}

func TestFinishDiscarded(t *testing.T) {
	for _, command := range []update.ResultCommand{update.ResultDiscard, update.ResultApply} {
		name := map[update.ResultCommand]string{update.ResultDiscard: "discard", update.ResultApply: "apply"}[command]
		own := func(f *finalTest) { f.ending.Command, f.ending.Discarded = command, true }
		closed := finalTestClosed(update.NextClosedAbort, update.DiscardImageFaulted).with(own)
		notReady := finalTestWord{update.ResultNotUpdatedNotReady, update.ReasonDiscarded, false}
		t.Run(name+"_open", func(t *testing.T) {
			finalTestOpen(update.DiscardImageFaulted).with(own).run(t, finalTestOpenTrace, notReady)
		})
		t.Run(name+"_names_not_exact", func(t *testing.T) {
			closed.with(func(f *finalTest) { f.members.EntryAndApplicableBinding = update.ResultUnknown }).run(t, finalTestClosedTrace, notReady)
		})
		t.Run(name+"_complete", func(t *testing.T) {
			closed.run(t, finalTestClosedTrace, finalTestWord{update.ResultNotUpdated, update.ReasonDiscarded, command == update.ResultDiscard})
		})
	}
	t.Run("not_by_this_run", func(t *testing.T) {
		finalTestClosed(update.NextClosedAbort, update.DiscardImageFaulted).with(func(f *finalTest) { f.ending.Command = update.ResultDiscard }).
			run(t, finalTestClosedTrace, finalTestWord{update.ResultNotUpdated, update.ReasonDiscarded, false})
	})
}

func TestFinishEachMemberAlone(t *testing.T) {
	members := map[string]func(*update.SettlementObservation) *update.ResultPredicate{
		"no_pending_row": func(o *update.SettlementObservation) *update.ResultPredicate {
			return &o.NoPendingUpdateFenceOrActivatingRow
		},
		"selection": func(o *update.SettlementObservation) *update.ResultPredicate { return &o.Selection },
		"entry":     func(o *update.SettlementObservation) *update.ResultPredicate { return &o.EntryAndApplicableBinding },
		"database":  func(o *update.SettlementObservation) *update.ResultPredicate { return &o.DatabaseAndManifest },
		"retained": func(o *update.SettlementObservation) *update.ResultPredicate {
			return &o.RetainedReferenceAndTerminalEvidence
		},
	}
	for _, row := range []struct {
		name  string
		state finalTest
		want  finalTestWord
	}{
		{"forward", finalTestClosed(update.NextClosedForward, update.DiscardImageCommitted),
			finalTestWord{update.ResultUpdatedNotReady, update.ReasonSettlementUnfinished, false}},
		{"abort", finalTestClosed(update.NextClosedAbort, update.DiscardImagePrepared),
			finalTestWord{update.ResultNotUpdatedNotReady, update.ReasonStepFailed, false}},
	} {
		for name, member := range members {
			for value, predicate := range map[string]update.ResultPredicate{"absent": update.ResultAbsent, "unknown": update.ResultUnknown} {
				t.Run(row.name+"_"+name+"_"+value, func(t *testing.T) {
					row.state.with(func(f *finalTest) { *member(&f.members) = predicate }).run(t, finalTestClosedTrace, row.want)
				})
			}
		}
		t.Run(row.name+"_programs", func(t *testing.T) {
			row.state.with(func(f *finalTest) { f.final.Stopped = errors.New("process record unproved") }).run(t, finalTestClosedTrace, row.want)
		})
	}
}

func TestFinishAfterCancel(t *testing.T) {
	canceled := func(f *finalTest) { f.ending.Canceled = true }
	for _, row := range []struct {
		name  string
		state finalTest
		want  finalTestWord
	}{
		{"commit", finalTestClosed(update.NextClosedForward, update.DiscardImageCommitted), finalTestWord{update.ResultUpdated, "", true}},
		{"abort", finalTestClosed(update.NextClosedAbort, update.DiscardImagePrepared),
			finalTestWord{update.ResultNotUpdated, update.ReasonStopped, false}},
		{"faulted", finalTestClosed(update.NextClosedAbort, update.DiscardImageFaulted),
			finalTestWord{update.ResultNotUpdated, update.ReasonDiscarded, false}},
	} {
		t.Run(row.name, func(t *testing.T) { row.state.with(canceled).run(t, finalTestClosedTrace, row.want) })
	}
}

func finalTestFails(name string, err error) func(*finalTest) {
	return func(f *finalTest) { f.errs = map[string]error{name: err} }
}

func TestFinishLostHold(t *testing.T) {
	lost := errors.New("hold ended")
	refused := func(f *finalTest) {
		f.ending.Command, f.ending.Cause = update.ResultDiscard, discardRefusal{update.DiscardConsentGranted, update.DiscardAlreadyCommitted}
	}
	for _, row := range []struct {
		name, trace string
		state       finalTest
	}{
		{"updated", finalTestClosedTrace, finalTestClosed(update.NextClosedForward, update.DiscardImageCommitted)},
		{"updated_not_ready", finalTestOpenTrace, finalTestOpen(update.DiscardImageCommitted)},
		{"not_updated", finalTestClosedTrace, finalTestClosed(update.NextClosedAbort, update.DiscardImageFaulted)},
		{"not_updated_not_ready", finalTestOpenTrace, finalTestOpen(update.DiscardImagePrepared)},
		{"held", finalTestOpenTrace, finalTestOpen(update.DiscardImageBound)},
		{"unfinished", finalTestOpenTrace, finalTestOpen(update.DiscardImageUnknown)},
		{"refused_discard", finalTestOpenTrace, finalTestOpen(update.DiscardImageCommitted).with(refused)},
		{"refused_admission", finalTestNoneTrace, finalTestIdle().with(func(f *finalTest) {
			f.ending.Cause = finalTestRefusal(update.ResultRefused, update.ReasonNotEnoughSpace)
		})},
	} {
		t.Run(row.name, func(t *testing.T) { row.state.with(finalTestFails("hold", lost)).run(t, row.trace, finalTestLost) })
	}
	open := finalTestOpen(update.DiscardImageCommitted)
	for name, change := range map[string]func(*finalTest){"plain": func(*finalTest) {}, "refused_discard": refused} {
		t.Run("final_"+name, func(t *testing.T) {
			open.with(change).with(finalTestFails("final", finalTestLockLost)).run(t, "final", finalTestLost)
		})
		t.Run("switch_"+name, func(t *testing.T) {
			open.with(change).with(finalTestFails("switch", finalTestLockLost)).run(t, "final switch", finalTestLost)
		})
	}
	t.Run("inside_settled", func(t *testing.T) {
		finalTestClosed(update.NextClosedForward, update.DiscardImageCommitted).with(func(f *finalTest) { f.lostIn = "settled" }).
			run(t, finalTestClosedTrace, finalTestLost)
	})
	t.Run("observation_failed", func(t *testing.T) {
		open.with(func(f *finalTest) {
			f.errs = map[string]error{"journal": errors.Join(errFinalObservation, lost), "hold": lost}
		}).run(t, "final switch journal", finalTestUnreadable)
	})
	t.Run("journal_failed_beside_lost_hold", func(t *testing.T) {
		open.with(func(f *finalTest) {
			f.errs = map[string]error{"journal": errors.New("settlement unproved"), "hold": lost}
		}).run(t, finalTestOpenTrace, finalTestLost)
	})
}

func TestFinishRefusalBeforeUpdate(t *testing.T) {
	closed := finalTestClosed(update.NextClosedForward, update.DiscardImageCommitted)
	closed.ending.Operation = ""
	absent := finalTestIdle()
	absent.final.Opening = port.Opening{Mark: update.NextAbsent}
	open := finalTestOpen(update.DiscardImagePrepared)
	open.ending.Operation, open.final.Opening.Fence = "", update.NextFenceAbsent // Before the fence exists.
	activating, fenced := finalTestIdle(), finalTestIdle()
	activating.activating, fenced.final.Opening.Fence = true, update.NextFenceForeign
	refusal := finalTestWord{update.ResultRefused, update.ReasonTargetNotNewer, false}
	for _, row := range []struct {
		name, trace string
		state       finalTest
		want        finalTestWord
	}{
		{"idle_log", finalTestNoneTrace, finalTestIdle(), refusal},
		{"closed_log", finalTestForeignTrace, closed, refusal},
		{"absent_log", finalTestNoneTrace, absent, refusal},
		{"open_update", finalTestStrangeTrace, open, finalTestUnclear},
		{"activating_row", finalTestNoneTrace, activating, finalTestUnclear},
		{"fence_beside_idle_log", finalTestNoneTrace, fenced, finalTestUnclear},
	} {
		t.Run(row.name, func(t *testing.T) {
			state := row.state
			state.ending.Cause = finalTestRefusal(update.ResultRefused, update.ReasonTargetNotNewer)
			answer := state.run(t, row.trace, row.want)
			if row.want == refusal && answer != (Answer{Token: refusal.token, Reason: refusal.reason}) {
				t.Errorf("answer = %+v, want no update named beside the refusal", answer)
			}
			state.ending.Cause = errors.New("the run failed")
			state.run(t, row.trace, finalTestUnclear)
		})
	}
}

func TestFinishDiscardRefusals(t *testing.T) {
	for _, refusal := range []struct {
		name  string
		cause discardRefusal
		want  update.ResultReason
	}{
		{"nothing_to_discard", discardRefusal{update.DiscardConsentGranted, update.DiscardNothingToDiscard}, update.ReasonNothingToDiscard},
		{"nothing_and_no_id", discardRefusal{update.DiscardOperationRequired, update.DiscardNothingToDiscard}, update.ReasonNothingToDiscard},
		{"already_committed", discardRefusal{update.DiscardConsentGranted, update.DiscardAlreadyCommitted}, update.ReasonUpdateCommitted},
		{"operation_mismatch", discardRefusal{update.DiscardOperationRequired, update.DiscardAdmissionNoConsent}, update.ReasonOperationMismatch},
	} {
		want := finalTestWord{update.ResultRefused, refusal.want, false}
		for _, row := range []struct {
			name, trace string
			state       finalTest
			want        finalTestWord
		}{
			{"open_update", finalTestOpenTrace, finalTestOpen(update.DiscardImagePrepared), want},
			{"closed_abort_of_this_run", finalTestClosedTrace, finalTestClosed(update.NextClosedAbort, update.DiscardImagePrepared), want},
			{"lost_hold", finalTestOpenTrace, finalTestOpen(update.DiscardImagePrepared).with(finalTestFails("hold", errors.New("hold ended"))), finalTestLost},
			{"failed_reading", finalTestOpenTrace, finalTestOpen(update.DiscardImagePrepared).with(finalTestFails("journal", errors.New("damaged"))), finalTestUnreadable},
		} {
			t.Run(refusal.name+"_"+row.name, func(t *testing.T) {
				row.state.ending.Command, row.state.ending.Cause = update.ResultDiscard, errors.Join(errors.New("discard"), refusal.cause)
				if answer := row.state.run(t, row.trace, row.want); answer.Operation != finalTestOperation {
					t.Errorf("operation = %q, want the ID that was read", answer.Operation)
				}
			})
		}
	}
	for name, cause := range map[string]discardRefusal{
		"confirmation_missing": {update.DiscardConfirmRequired, update.DiscardAdmissionNoConsent},
		"opening_unproved":     {update.DiscardOperationRequired, update.DiscardAdmissionUnknown},
		"journal_unproved":     {update.DiscardConsentGranted, update.DiscardAdmissionUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			finalTestOpen(update.DiscardImageBound).with(func(f *finalTest) {
				f.ending.Command, f.ending.Cause = update.ResultDiscard, cause
			}).run(t, finalTestOpenTrace, finalTestUnclear)
		})
	}
}

func TestFinishEachFailure(t *testing.T) {
	states := map[string]struct {
		state finalTest
		trace string
	}{
		"open":   {finalTestOpen(update.DiscardImageBound), finalTestOpenTrace},
		"closed": {finalTestClosed(update.NextClosedForward, update.DiscardImageCommitted), finalTestClosedTrace},
		"idle":   {finalTestIdle(), finalTestNoneTrace},
	}
	for name, row := range states {
		readings := strings.Fields(strings.TrimSuffix(strings.TrimSuffix(row.trace, " hold"), " tags"))
		for i, reading := range readings {
			before := strings.Join(readings[:i+1], " ")
			rest := before + " tags hold"
			if name == "idle" {
				rest = before + " hold"
			}
			cell := reading == "final" || reading == "switch" // These ask the holds themselves.
			if cell {
				rest = before
			}
			for kind, failure := range map[string]struct {
				err   error
				trace string
				want  finalTestWord
			}{
				"plain":       {errors.New("damaged"), rest, finalTestUnreadable},
				"lock_lost":   {finalTestLockLost, rest, finalTestLost},
				"observation": {errors.Join(errFinalObservation, errors.New("ended")), before, finalTestUnreadable},
			} {
				t.Run(name+"_"+reading+"_"+kind, func(t *testing.T) {
					row.state.with(finalTestFails(reading, failure.err)).run(t, failure.trace, failure.want)
				})
			}
		}
	}
}
