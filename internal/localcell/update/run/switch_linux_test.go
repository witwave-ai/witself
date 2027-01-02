package run

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

const (
	switchTestSource  = "stable-2-2222222222222222"
	switchTestTarget  = "stable-3-3333333333333333"
	switchTestBinding = "prepared-binding"
)

type switchRecorder struct {
	t               *testing.T
	work, operation context.Context
	endWork         context.CancelFunc
	before          trust.UpdateObservation
	intent, commit  trust.UpdateSwitchResult
	stopAt, failAt  string
	zeroAt          string
	stepErr         error
	refuse          func(*switchRecorder) error
	memberErr       error
	appendErr       error
	releaseErr      error
	shortage        port.Shortage
	calls           []string
	proofs          []update.SwitchMoment
	members         int
}

func newSwitchRecorder(t *testing.T) *switchRecorder {
	t.Helper()
	operation := t.Context()
	work, endWork := context.WithCancel(operation)
	t.Cleanup(endWork)
	before := trust.UpdateObservation{
		Activated: switchTestSource,
		Journal: trust.HandoffJournal{
			Revision: 9,
			Generations: map[string]trust.HandoffRecord{
				switchTestSource: {State: "activated", Revision: 7},
				switchTestTarget: {State: "staged", Revision: 9},
			},
		},
	}
	afterIntent := before
	afterIntent.Activating = switchTestTarget
	afterIntent.Journal.Revision++
	afterCommit := afterIntent
	afterCommit.Activated, afterCommit.Activating = switchTestTarget, ""
	afterCommit.Journal.Revision++
	return &switchRecorder{
		t: t, work: work, operation: operation, endWork: endWork, before: before,
		intent: trust.UpdateSwitchResult{Outcome: trust.UpdateSwitchReplaced, Before: before, After: afterIntent},
		commit: trust.UpdateSwitchResult{Outcome: trust.UpdateSwitchReplaced, Before: afterIntent, After: afterCommit},
	}
}

func (r *switchRecorder) record(call string) {
	r.calls = append(r.calls, call)
	if call == r.stopAt {
		r.endWork()
	}
}

func (r *switchRecorder) check(call string) error {
	r.record(call)
	if call == r.failAt {
		return r.stepErr
	}
	return nil
}

func (r *switchRecorder) publish(
	call string, moment update.SwitchMoment, got, want trust.UpdateObservation,
	predecessor trust.HandoffPredecessor, target, binding string, proof update.SwitchProof,
) {
	r.t.Helper()
	if !reflect.DeepEqual(got, want) {
		r.t.Errorf("%s did not receive the preceding observation", call)
	}
	if predecessor != (trust.HandoffPredecessor{Generation: switchTestSource, Revision: 7}) ||
		target != switchTestTarget || binding != switchTestBinding {
		r.t.Errorf("%s did not receive the source row, target and binding", call)
	}
	full, final := proof.SwitchChecks(switchTestBinding, moment)
	if full == nil || final == nil {
		r.t.Errorf("%s did not receive its proof", call)
	}
	r.record(call)
}

func (r *switchRecorder) session() trust.UpdateSession {
	return trust.UpdateSession{
		Observe: func() (trust.UpdateObservation, error) {
			return r.before, r.check("observe")
		},
		Revalidate: func(journal trust.HandoffJournal) error {
			if !reflect.DeepEqual(journal, r.before.Journal) {
				r.t.Error("revalidate did not receive the journal before intent")
			}
			return r.check("revalidate")
		},
		PublishActivationIntent: func(got trust.UpdateObservation, source trust.HandoffPredecessor, target, binding string, proof update.SwitchProof) trust.UpdateSwitchResult {
			r.publish("I", update.SwitchIntent, got, r.before, source, target, binding, proof)
			return r.intent
		},
		PublishActivationCommit: func(got trust.UpdateObservation, source trust.HandoffPredecessor, target, binding string, proof update.SwitchProof) trust.UpdateSwitchResult {
			r.publish("C", update.SwitchCommit, got, r.intent.After, source, target, binding, proof)
			return r.commit
		},
		SettleHandoff: func(got trust.UpdateObservation) trust.UpdateHandoffSettlement {
			if !reflect.DeepEqual(got, r.commit.After) {
				r.t.Error("settle did not receive the committed observation")
			}
			r.record("settle")
			return trust.UpdateHandoffSettlement{}
		},
	}
}

func (r *switchRecorder) resolve(moment update.SwitchMoment, publication port.Published) port.Direction {
	switch moment {
	case update.SwitchIntent:
		r.record("resolve_I")
		switch publication {
		case port.Published{Replaced: true}:
			return port.Direction{Commit: r.zeroAt != "I"}
		case port.Published{NotReplaced: true}:
			return port.Direction{GiveUp: true}
		}
	case update.SwitchCommit:
		r.record("resolve_C")
		switch publication {
		case port.Published{Replaced: true}:
			return port.Direction{Forward: r.zeroAt != "C"}
		case port.Published{NotReplaced: true}:
			return port.Direction{Hold: true}
		}
	default:
		r.t.Error("resolve received an unknown moment")
	}
	return port.Direction{}
}

func (r *switchRecorder) round() port.Round {
	return port.Round{
		Binding: switchTestBinding,
		CheckSource: func(ctx context.Context) error {
			if ctx != r.work {
				r.t.Error("source did not receive WORK")
			}
			return r.check("source")
		},
		Proof: func(moment update.SwitchMoment) update.SwitchProof {
			r.proofs = append(r.proofs, moment)
			check := func() error { return nil }
			return update.NewSwitchProof(switchTestBinding, moment, check, check)
		},
		Resolve: r.resolve,
		Abandon: func() port.Direction {
			r.record("abandon")
			return port.Direction{GiveUp: true}
		},
		AppendCommit: func(ctx context.Context, judge func(port.Switch) (update.HandoffSelection, error)) (port.Shortage, error) {
			if ctx != r.operation || ctx.Err() != nil {
				r.t.Error("append did not receive live OPERATION")
			}
			if judge == nil {
				r.t.Error("append did not receive a judge")
			}
			r.record("append")
			return r.shortage, r.appendErr
		},
		Release: func(ctx context.Context) error {
			if ctx != r.operation || ctx.Err() != nil {
				r.t.Error("release did not receive live OPERATION")
			}
			r.record("release")
			return r.releaseErr
		},
	}
}

func (r *switchRecorder) run() (CommitTargetResult, error) {
	local := port.Local{ProveCandidate: func(ctx context.Context, programs port.Programs, use func(port.Round) error) error {
		r.members++
		if ctx != r.work || programs != candidatePrograms {
			r.t.Error("proof member did not receive WORK and the candidate programs")
		}
		if use == nil {
			r.t.Fatal("proof member did not receive a callback")
		}
		if r.refuse != nil {
			return r.refuse(r)
		}
		callbackErr := use(r.round())
		if r.memberErr != nil {
			return r.memberErr
		}
		if err := r.work.Err(); err != nil {
			return err
		}
		return callbackErr
	}}
	return commitTarget(r.work, r.operation, r.session(), local, switchTestTarget, candidatePrograms, trust.HandoffHostMember{Generation: switchTestSource})
}

func (r *switchRecorder) wantCalls(want ...string) {
	r.t.Helper()
	if !slices.Equal(r.calls, want) {
		r.t.Errorf("calls = %v, want %v", r.calls, want)
	}
}

func (r *switchRecorder) wantComplete(got CommitTargetResult, releaseErr error) {
	r.t.Helper()
	want := CommitTargetResult{
		Intent: r.intent, Commit: r.commit, Direction: port.Direction{Forward: true},
		Binding: switchTestBinding, Event17Complete: true, ReleaseError: releaseErr,
	}
	if !reflect.DeepEqual(got, want) {
		r.t.Error("result did not keep both publications, Forward, the binding and the completed event")
	}
}

func TestCommitTargetOrder(t *testing.T) {
	r := newSwitchRecorder(t)
	got, err := r.run()
	if err != nil {
		t.Fatalf("commit target: %v", err)
	}
	r.wantCalls("observe", "source", "revalidate", "I", "resolve_I", "C", "resolve_C", "settle", "append", "release")
	if r.members != 1 || !slices.Equal(r.proofs, []update.SwitchMoment{update.SwitchIntent, update.SwitchCommit}) {
		t.Errorf("proof member calls = %d, moments = %v", r.members, r.proofs)
	}
	r.wantComplete(got, nil)
}

func TestCommitTargetBeforeIntent(t *testing.T) {
	for _, step := range []struct {
		name  string
		calls []string
	}{
		{"observe", []string{"observe", "abandon"}},
		{"source", []string{"observe", "source", "abandon"}},
		{"revalidate", []string{"observe", "source", "revalidate", "abandon"}},
	} {
		t.Run(step.name+"_error", func(t *testing.T) {
			r := newSwitchRecorder(t)
			marked := errors.New("prepublication step failed")
			r.failAt, r.stepErr = step.name, marked
			got, err := r.run()
			if err != marked || got.Direction != (port.Direction{GiveUp: true}) {
				t.Errorf("prepublication failure: direction = %+v, error = %v", got.Direction, err)
			}
			r.wantCalls(step.calls...)
		})
		t.Run(step.name+"_work_ended", func(t *testing.T) {
			r := newSwitchRecorder(t)
			r.stopAt = step.name
			got, err := r.run()
			if err != context.Canceled || got.Direction != (port.Direction{GiveUp: true}) {
				t.Errorf("prepublication cancellation: direction = %+v, error = %v", got.Direction, err)
			}
			r.wantCalls("observe", "source", "revalidate", "abandon")
		})
	}
	t.Run("source_error_with_ended_work", func(t *testing.T) {
		r := newSwitchRecorder(t)
		r.stopAt, r.failAt, r.stepErr = "source", "source", errors.New("cold source changed")
		got, err := r.run()
		if err != context.Canceled || got.Direction != (port.Direction{GiveUp: true}) {
			t.Errorf("source interruption: direction = %+v, error = %v", got.Direction, err)
		}
		r.wantCalls("observe", "source", "abandon")
	})
	t.Run("pre_member_work_ended", func(t *testing.T) {
		r := newSwitchRecorder(t)
		r.endWork()
		got, err := r.run()
		if err != context.Canceled || r.members != 0 || !reflect.DeepEqual(got, CommitTargetResult{}) {
			t.Errorf("ended WORK called the member or returned a switch result, error = %v", err)
		}
		r.wantCalls()
	})
}

func TestCommitTargetMemberRefusesBeforeCallback(t *testing.T) {
	marked := errors.New("health proof failed")
	for _, row := range []struct {
		name   string
		refuse func(*switchRecorder) error
		want   error
	}{
		{"work_ended", func(r *switchRecorder) error { r.endWork(); return r.work.Err() }, context.Canceled},
		{"member_error", func(*switchRecorder) error { return marked }, marked},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newSwitchRecorder(t)
			r.refuse = row.refuse
			got, err := r.run()
			if err != row.want || !reflect.DeepEqual(got, CommitTargetResult{}) {
				t.Errorf("refusal before the callback returned %v and direction %+v, want %v and an empty result", err, got.Direction, row.want)
			}
			if r.members != 1 {
				t.Errorf("the refusing proof member was called %d times, want one", r.members)
			}
			r.wantCalls()
		})
	}
}

func TestCommitTargetWorkEndsAfterIntent(t *testing.T) {
	for _, step := range []string{"I", "resolve_I", "C", "append"} {
		t.Run(step, func(t *testing.T) {
			r := newSwitchRecorder(t)
			r.stopAt = step
			got, err := r.run()
			if err != nil || r.work.Err() != context.Canceled {
				t.Errorf("commit after WORK ended: %v", err)
			}
			r.wantCalls("observe", "source", "revalidate", "I", "resolve_I", "C", "resolve_C", "settle", "append", "release")
			r.wantComplete(got, nil)
		})
	}
	t.Run("marked_member_error", func(t *testing.T) {
		r := newSwitchRecorder(t)
		r.stopAt, r.memberErr = "append", errors.New("member lost its scope")
		got, err := r.run()
		if err != r.memberErr {
			t.Errorf("member error = %v, want %v", err, r.memberErr)
		}
		r.wantCalls("observe", "source", "revalidate", "I", "resolve_I", "C", "resolve_C", "settle", "append", "release")
		r.wantComplete(got, nil)
	})
}

func TestCommitTargetNoRepeatedPublication(t *testing.T) {
	marked := errors.New("publication was not proved")
	for _, row := range []struct {
		name        string
		publication trust.UpdateSwitchResult
		give, hold  port.Direction
		wantErr     error
	}{
		{
			name: "not_replaced",
			publication: trust.UpdateSwitchResult{Outcome: trust.UpdateSwitchNotReplaced,
				Publication: trust.UpdateSwitchPublicationEvidence{UpdatePublicationEvidence: trust.UpdatePublicationEvidence{Attempt: 1, FirstError: marked}}},
			give: port.Direction{GiveUp: true}, hold: port.Direction{Hold: true}, wantErr: marked,
		},
		{
			name: "unproved",
			publication: trust.UpdateSwitchResult{Outcome: trust.UpdateSwitchUnproved,
				Publication: trust.UpdateSwitchPublicationEvidence{UpdatePublicationEvidence: trust.UpdatePublicationEvidence{Attempt: 1, FirstError: marked}}},
			wantErr: marked,
		},
		{name: "zero", wantErr: errUpdateSwitchUnproved},
	} {
		t.Run("I_"+row.name, func(t *testing.T) {
			r := newSwitchRecorder(t)
			r.intent = row.publication
			got, err := r.run()
			if err != row.wantErr || got.Direction != row.give ||
				!reflect.DeepEqual(got.Intent, r.intent) || !reflect.DeepEqual(got.Commit, trust.UpdateSwitchResult{}) {
				t.Errorf("intent refusal: direction = %+v, error = %v", got.Direction, err)
			}
			r.wantCalls("observe", "source", "revalidate", "I", "resolve_I")
		})
		t.Run("C_"+row.name, func(t *testing.T) {
			r := newSwitchRecorder(t)
			r.commit = row.publication
			got, err := r.run()
			if err != row.wantErr || got.Direction != row.hold ||
				!reflect.DeepEqual(got.Intent, r.intent) || !reflect.DeepEqual(got.Commit, r.commit) {
				t.Errorf("commit refusal: direction = %+v, error = %v", got.Direction, err)
			}
			r.wantCalls("observe", "source", "revalidate", "I", "resolve_I", "C", "resolve_C")
		})
	}
}

func TestCommitTargetZeroAfterReplacement(t *testing.T) {
	for _, row := range []struct {
		moment string
		calls  []string
	}{
		{"I", []string{"observe", "source", "revalidate", "I", "resolve_I"}},
		{"C", []string{"observe", "source", "revalidate", "I", "resolve_I", "C", "resolve_C"}},
	} {
		t.Run(row.moment, func(t *testing.T) {
			r := newSwitchRecorder(t)
			r.zeroAt = row.moment
			got, err := r.run()
			if err != errUpdateSwitchUnproved || got.Direction != (port.Direction{}) {
				t.Errorf("zero answer for a replaced publication gave direction %+v and error %v", got.Direction, err)
			}
			r.wantCalls(row.calls...)
		})
	}
}

func TestCommitTargetUnsettledCommit(t *testing.T) {
	marked := errors.New("settlement was not proved")
	for _, row := range []struct {
		name        string
		first, want error
	}{
		{"marked", marked, marked},
		{"empty", nil, errUpdateSwitchUnproved},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newSwitchRecorder(t)
			settled := trust.UpdateHandoffSettlement{UpdatePublicationEvidence: trust.UpdatePublicationEvidence{FirstError: row.first}}
			got, err := judgeSwitchCommit(r.commit.After, settled, trust.HandoffHostMember{Generation: switchTestSource}, port.Switch{})
			if err != row.want || got != (update.HandoffSelection{}) {
				t.Errorf("judge of an unsettled commit returned %v, want %v and no selection", err, row.want)
			}
		})
	}
}

func TestCommitTargetEvent17AndRelease(t *testing.T) {
	appendErr := errors.New("event append was not proved")
	shortage := port.Shortage{Bytes: 123, Inodes: 4}
	for _, row := range []struct {
		name      string
		appendErr error
		memberErr error
		shortage  port.Shortage
	}{
		{name: "append_error", appendErr: appendErr},
		{name: "shortage", shortage: shortage},
		{name: "callback_error_first", appendErr: appendErr, memberErr: errors.New("member lost its scope")},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newSwitchRecorder(t)
			r.appendErr, r.memberErr, r.shortage = row.appendErr, row.memberErr, row.shortage
			got, err := r.run()
			if err != row.appendErr || got.Event17Complete || got.Shortage != row.shortage || got.ReleaseError != nil ||
				got.Direction != (port.Direction{Forward: true}) {
				t.Errorf("event 17 unproved: complete = %t, shortage = %+v, direction = %+v, error = %v",
					got.Event17Complete, got.Shortage, got.Direction, err)
			}
			r.wantCalls("observe", "source", "revalidate", "I", "resolve_I", "C", "resolve_C", "settle", "append")
		})
	}
	t.Run("release_error", func(t *testing.T) {
		r := newSwitchRecorder(t)
		r.releaseErr = errors.New("release failed")
		got, err := r.run()
		if err != nil {
			t.Fatalf("release failure changed the command error: %v", err)
		}
		r.wantComplete(got, r.releaseErr)
		r.wantCalls("observe", "source", "revalidate", "I", "resolve_I", "C", "resolve_C", "settle", "append", "release")
	})
}
