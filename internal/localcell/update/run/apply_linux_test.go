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

var errHeldSettlement = errors.New("fixture settlement")

// heldStepInputs gives a port and a session that differ from empty ones.
func heldStepInputs() (local port.Local, session trust.UpdateSession) {
	local.Normalize = func(context.Context, port.Subject) (port.Opening, error) { return port.Opening{}, nil }
	session.Observe = func() (trust.UpdateObservation, error) { return trust.UpdateObservation{}, nil }
	session.SettleHandoff = func(trust.UpdateObservation) trust.UpdateHandoffSettlement {
		return trust.UpdateHandoffSettlement{UpdatePublicationEvidence: trust.UpdatePublicationEvidence{FirstError: errHeldSettlement}}
	}
	return local, session
}

func checkHeldStepInputs(t *testing.T, local port.Local, session trust.UpdateSession) {
	t.Helper()
	if local.Normalize == nil || session.Observe == nil {
		t.Errorf("step lost an input of its caller: port=%t, session=%t", local.Normalize != nil, session.Observe != nil)
	}
}

func TestApplyAdmission(t *testing.T) {
	refusal := &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonCellDiffers}
	admissionErr := errors.New("fixture admission error")
	recoveryErr := errors.New("fixture recovery error")
	driveErr := errors.New("fixture driver error")
	for _, row := range []struct {
		name                               string
		answer, want                       admissionKind
		admissionErr, recoverErr, driveErr error
		cancelWork, wantRecovery           bool
	}{
		{name: "open", answer: admissionUpdateOpen, want: ApplyUpdateOpen, wantRecovery: true},
		{name: "names_due", answer: admissionNamesDue, want: ApplyNamesDue, wantRecovery: true},
		{name: "may_start", answer: admissionMayStart, want: ApplyMayStart},
		{name: "driver_error", answer: admissionMayStart, want: ApplyMayStart, driveErr: driveErr},
		{name: "refusal", answer: admissionUpdateOpen, admissionErr: refusal},
		{name: "error", answer: admissionNamesDue, admissionErr: admissionErr},
		{name: "canceled_open", answer: admissionUpdateOpen, want: ApplyUpdateOpen, cancelWork: true, wantRecovery: true},
		{name: "recovery_error", answer: admissionUpdateOpen, want: ApplyUpdateOpen, recoverErr: recoveryErr, wantRecovery: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			operation := t.Context()
			work, cancel := context.WithCancel(operation)
			defer cancel()
			request := ApplyRequest{
				Directory: "fixture-set", Tag: "v1.2.3", Roots: []trust.PublicKey{{}}, Clock: trust.Clock{Trusted: true},
				ReadRegistration: func(ctx context.Context) (string, string, error) {
					if ctx != work {
						t.Error("registration reader did not receive WORK")
					}
					return "fixture-unit", "fixture-registration", nil
				},
			}
			var calls []string
			local, session := heldStepInputs()
			local.Normalize = func(context.Context, port.Subject) (port.Opening, error) {
				calls = append(calls, "normalize")
				return port.Opening{}, nil
			}
			admit := func(ctx context.Context, local port.Local, session trust.UpdateSession, given admissionRequest) (admissionAnswer, error) {
				calls = append(calls, "admit")
				checkHeldStepInputs(t, local, session)
				if ctx != work {
					t.Error("admission did not receive WORK")
				}
				if given.directory != request.Directory || given.tag != request.Tag || !reflect.DeepEqual(given.roots, request.Roots) ||
					given.clock != request.Clock || given.admitPair != nil || given.room == nil || given.readRegistration == nil {
					t.Fatal("admission received different input, a supplied pair function or no room function")
				}
				unit, registration, err := given.readRegistration(ctx)
				if unit != "fixture-unit" || registration != "fixture-registration" || err != nil {
					t.Fatal("admission received a different registration reader")
				}
				if row.cancelWork {
					cancel()
				}
				return admissionAnswer{kind: row.answer, target: trust.Generation{Name: "fixture-target"}}, row.admissionErr
			}
			driven := ApplyResult{Kind: ApplyMayStart, Operation: "fixture-operation", Reconciled: Reconciled{Selection: update.NextCommit}}
			drive := func(w, op context.Context, given ApplyRequest, answer admissionAnswer, steps driverSteps) (ApplyResult, error) {
				calls = append(calls, "drive")
				if w != work || op != operation {
					t.Error("driver did not receive WORK and OPERATION")
				}
				if given.Directory != request.Directory || given.Tag != request.Tag || answer.kind != row.answer || answer.target.Name != "fixture-target" {
					t.Error("driver did not receive the request and the answer of the admission")
				}
				if steps.settle(trust.UpdateObservation{}).FirstError != errHeldSettlement {
					t.Error("driver did not receive the steps of the held session")
				}
				return driven, row.driveErr
			}
			settled := Reconciled{NamesMoved: true}
			recovery := func(ctx context.Context, local port.Local, session trust.UpdateSession) (Reconciled, error) {
				calls = append(calls, "reconcile")
				checkHeldStepInputs(t, local, session)
				if ctx != operation || ctx.Err() != nil {
					t.Error("reconciliation did not receive live OPERATION")
				}
				return settled, row.recoverErr
			}
			got, err := apply(work, operation, local, session, request, admit, drive, recovery)
			wantCalls := []string{"admit"}
			want := ApplyResult{Kind: row.want}
			wantErr := row.admissionErr
			switch {
			case row.wantRecovery:
				wantCalls = append(wantCalls, "reconcile")
				want.Reconciled, wantErr = settled, row.recoverErr
			case row.want == ApplyMayStart:
				wantCalls = append(wantCalls, "drive")
				want.Operation, want.Reconciled, wantErr = "fixture-operation", Reconciled{Selection: update.NextCommit}, row.driveErr
			}
			if !slices.Equal(calls, wantCalls) {
				t.Errorf("apply calls = %v, want %v", calls, wantCalls)
			}
			if got != want || err != wantErr {
				t.Errorf("apply result = %+v, %v, want %+v, %v", got, err, want, wantErr)
			}
		})
	}
}

// The room question of the admission measures with the session of this run and
// the budget that the staging gets.
func TestApplyRoom(t *testing.T) {
	marked := errors.New("fixture measurement")
	local, session := heldStepInputs()
	local.Room = func(ctx context.Context, _ port.Preparation, measure func(context.Context, uint64, map[string]update.StageMember) (port.StageRoom, error)) (port.Room, error) {
		_, err := measure(ctx, 4096, nil)
		return port.Room{}, err
	}
	session.MeasureUpdateStage = func(_ context.Context, _ trust.UpdateObservation, given trust.UpdateStageMeasurementRequest) (trust.UpdateStageMeasurement, error) {
		if given.Unit != 4096 || given.Budget != 2<<30 {
			t.Errorf("measurement received unit %d and budget %d, want 4096 and 2 GiB", given.Unit, given.Budget)
		}
		return trust.UpdateStageMeasurement{}, marked
	}
	admit := func(ctx context.Context, _ port.Local, _ trust.UpdateSession, given admissionRequest) (admissionAnswer, error) {
		if given.room == nil {
			t.Fatal("admission received no room function")
		}
		host := trust.Component{Role: "service_host", Inventory: []trust.InventoryEntry{{Path: "bin/program", Size: 4, Mode: "0755", Executable: true}}}
		_, err := given.room(ctx, admissionAnswer{
			selection: trust.UpdateSelectionInput{TargetAnchor: &trust.HandoffAnchor{}, Canonical: `{"generations":{}}`},
			target:    trust.Generation{Name: "fixture-target", Host: "service_host/bin/program", Components: []trust.GenerationComponent{{Directory: "service_host", Component: host}}},
		})
		return admissionAnswer{}, err
	}
	if _, err := apply(t.Context(), t.Context(), local, session, ApplyRequest{}, admit, nil, nil); err != marked {
		t.Fatalf("room question = %v, want that of the session's measurement", err)
	}
}

func TestApplyDevelopmentBuild(t *testing.T) {
	got, err := Apply(t.Context(), t.Context(), port.Local{}, trust.UpdateSession{}, ApplyRequest{})
	var refusal *update.Refusal
	if got != (ApplyResult{}) || !errors.As(err, &refusal) ||
		refusal.Token != update.ResultRefused || refusal.Reason != update.ReasonDevelopmentBuild {
		t.Fatalf("development apply = %+v, %v, want development-build refusal", got, err)
	}
}

func TestDiscardAndAbort(t *testing.T) {
	discardErr := errors.New("fixture discard error")
	recoverErr := errors.New("fixture recovery error")
	nothing := discardRefusal{update.DiscardConsentGranted, update.DiscardNothingToDiscard}
	open := port.Opening{Operation: update.NextOpen}
	absent := port.Opening{Operation: update.NextNoOperation}
	closed := port.Opening{Operation: update.NextClosedAbort, Closed: true}
	for _, row := range []struct {
		name        string
		opening     port.Opening
		read        update.DiscardReadback
		discardErr  error
		recoverErr  error
		wantErr     error
		wantRecover bool
	}{
		{"happened", open, update.DiscardReadHappened, nil, nil, nil, true},
		{"discard_error", open, update.DiscardReadHappened, discardErr, nil, discardErr, false},
		{"still_bound", open, update.DiscardReadStillBound, nil, nil, errDiscardUnproved, false},
		{"unknown", open, update.DiscardReadUnknown, nil, nil, errDiscardUnproved, false},
		{"abort_error", open, update.DiscardReadHappened, nil, recoverErr, recoverErr, true},
		{"nothing_open", open, update.DiscardReadUnknown, nothing, nil, nothing, true},
		{"nothing_open_abort_error", open, update.DiscardReadUnknown, nothing, recoverErr, nothing, true},
		{"nothing_absent", absent, update.DiscardReadUnknown, nothing, nil, nothing, false},
		{"nothing_closed", closed, update.DiscardReadUnknown, nothing, nil, nothing, false},
		{name: "operation_required", opening: open, discardErr: discardRefusal{update.DiscardOperationRequired, update.DiscardAdmissionNoConsent}},
		{name: "committed", opening: open, discardErr: discardRefusal{update.DiscardConsentGranted, update.DiscardAlreadyCommitted}},
		{name: "admission_unknown", opening: open, discardErr: discardRefusal{update.DiscardConsentGranted, update.DiscardAdmissionUnknown}},
	} {
		t.Run(row.name, func(t *testing.T) {
			operation := t.Context()
			work, cancel := context.WithCancel(operation)
			defer cancel()
			request := DiscardRequest{Operation: "operation", Confirmation: "discard-pending-update"}
			var calls []string
			discarded := DiscardResult{Opening: row.opening, Read: row.read}
			discard := func(w, op context.Context, local port.Local, session trust.UpdateSession, given DiscardRequest) (DiscardResult, error) {
				calls = append(calls, "discard")
				checkHeldStepInputs(t, local, session)
				if w != work || op != operation || given != request {
					t.Error("discard received different contexts or consent words")
				}
				cancel()
				return discarded, row.discardErr
			}
			reconciled := Reconciled{Selection: update.NextDiscarded}
			recovery := func(ctx context.Context, local port.Local, session trust.UpdateSession) (Reconciled, error) {
				calls = append(calls, "reconcile")
				checkHeldStepInputs(t, local, session)
				if ctx != operation || ctx.Err() != nil {
					t.Error("abort recovery did not receive live OPERATION")
				}
				return reconciled, row.recoverErr
			}
			local, session := heldStepInputs()
			got, after, err := discardAndAbort(work, operation, local, session, request, discard, recovery)
			wantCalls := []string{"discard"}
			want := Reconciled{}
			if row.wantRecover {
				wantCalls = append(wantCalls, "reconcile")
				want = reconciled
			}
			if !slices.Equal(calls, wantCalls) {
				t.Errorf("discard calls = %v, want %v", calls, wantCalls)
			}
			if !reflect.DeepEqual(got, discarded) || after != want {
				t.Error("discard lost the readback or reconciliation answer")
			}
			if expected, refused := row.discardErr.(discardRefusal); refused {
				var refusal discardRefusal
				if !errors.As(err, &refusal) || refusal != expected {
					t.Fatalf("discard lost its refusal: %v", err)
				}
				if row.recoverErr != nil && !errors.Is(err, row.recoverErr) {
					t.Fatalf("refused discard lost the abort error: %v", err)
				}
				if row.recoverErr == nil && err != expected {
					t.Fatalf("refused discard changed its only error: %v", err)
				}
			} else if err != row.wantErr {
				t.Fatalf("discard error = %v, want %v", err, row.wantErr)
			}
		})
	}
}
