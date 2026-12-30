package update

import (
	"math"
	"strings"
	"testing"
)

func TestConsentToDiscard(t *testing.T) {
	longest := strings.Repeat("a", 128)
	tooLong := longest + "a"
	for _, tc := range []struct {
		name, operation, confirmation string
		observed                      DiscardOperation
		want                          DiscardConsentReason
	}{
		{"exact", "Op-42", "discard-pending-update", DiscardOperation{"Op-42", 7}, DiscardConsentGranted},
		{"smallest", "_", "discard-pending-update", DiscardOperation{"_", 2}, DiscardConsentGranted},
		{"largest", longest, "discard-pending-update", DiscardOperation{longest, math.MaxInt}, DiscardConsentGranted},
		{"confirm_missing", "Op-42", "", DiscardOperation{"Op-42", 7}, DiscardConfirmRequired},
		{"confirm_case", "Op-42", "Discard-pending-update", DiscardOperation{"Op-42", 7}, DiscardConfirmRequired},
		{"confirm_space", "Op-42", "discard-pending-update ", DiscardOperation{"Op-42", 7}, DiscardConfirmRequired},
		{"confirm_prefix", "Op-42", "discard-pending", DiscardOperation{"Op-42", 7}, DiscardConfirmRequired},
		{"operation_missing", "", "discard-pending-update", DiscardOperation{"Op-42", 7}, DiscardOperationRequired},
		{"both_operations_missing", "", "discard-pending-update", DiscardOperation{"", 7}, DiscardOperationRequired},
		{"operation_case", "op-42", "discard-pending-update", DiscardOperation{"Op-42", 7}, DiscardOperationRequired},
		{"operation_space", " Op-42", "discard-pending-update", DiscardOperation{"Op-42", 7}, DiscardOperationRequired},
		{"operation_prefix", "Op-4", "discard-pending-update", DiscardOperation{"Op-42", 7}, DiscardOperationRequired},
		{"operation_too_long", tooLong, "discard-pending-update", DiscardOperation{tooLong, 7}, DiscardOperationRequired},
		{"operation_punctuation", "bad.op", "discard-pending-update", DiscardOperation{"bad.op", 7}, DiscardOperationRequired},
		{"operation_non_ascii", "opé", "discard-pending-update", DiscardOperation{"opé", 7}, DiscardOperationRequired},
		{"generation_negative", "Op-42", "discard-pending-update", DiscardOperation{"Op-42", -1}, DiscardOperationRequired},
		{"generation_missing", "Op-42", "discard-pending-update", DiscardOperation{"Op-42", 0}, DiscardOperationRequired},
		{"generation_reserved", "Op-42", "discard-pending-update", DiscardOperation{"Op-42", 1}, DiscardOperationRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var wantOperation DiscardOperation
			if tc.want == DiscardConsentGranted {
				wantOperation = tc.observed
			}
			got, reason := ConsentToDiscard(tc.operation, tc.confirmation, tc.observed)
			if reason != tc.want || got.OperationForDiscard() != wantOperation {
				t.Fatalf("consent reason and operation = %d, %+v, want %d, %+v", reason, got.OperationForDiscard(), tc.want, wantOperation)
			}
		})
	}
}

func TestAdmitDiscardProduct(t *testing.T) {
	exact := DiscardOperation{"Op-42", 7}
	consent, reason := ConsentToDiscard(exact.ID, "discard-pending-update", exact)
	if reason != DiscardConsentGranted {
		t.Fatal("fixture consent was refused")
	}
	consents := []struct {
		name  string
		value DiscardConsent
	}{{"consent", consent}, {"no_consent", DiscardConsent{}}}
	operations := []struct {
		name  string
		value DiscardOperation
	}{
		{"exact", exact},
		{"foreign_id", DiscardOperation{"Other-42", 7}},
		{"foreign_generation", DiscardOperation{"Op-42", 8}},
		{"foreign_both", DiscardOperation{"Other-42", 8}},
		{"unknown", DiscardOperation{}},
	}
	bindings := []struct{ name, value string }{
		{"missing", ""}, {"invalid", "bad"}, {"a", strings.Repeat("a", 64)}, {"b", strings.Repeat("b", 64)},
	}
	// CUTBOOK2 cuts 24–26a and 39–46 define the class rows. The columns
	// represent no consent, consent with unproved identity, and exact consent
	// with the journal and recomputation identifying the same binding.
	images := []struct {
		name                string
		class               DiscardImage
		noConsent, unproved DiscardAdmission
		proved              DiscardAdmission
	}{
		{"unknown", DiscardImageUnknown, DiscardAdmissionNoConsent, DiscardAdmissionUnknown, DiscardAdmissionUnknown},
		{"none", DiscardImageNone, DiscardAdmissionNoConsent, DiscardNothingToDiscard, DiscardNothingToDiscard},
		{"prepared", DiscardImagePrepared, DiscardAdmissionNoConsent, DiscardNothingToDiscard, DiscardNothingToDiscard},
		{"bound", DiscardImageBound, DiscardAdmissionNoConsent, DiscardAdmissionUnknown, DiscardAdmissionGranted},
		{"faulted", DiscardImageFaulted, DiscardAdmissionNoConsent, DiscardNothingToDiscard, DiscardNothingToDiscard},
		{"committed", DiscardImageCommitted, DiscardAdmissionNoConsent, DiscardAlreadyCommitted, DiscardAlreadyCommitted},
	}
	var rows int
	for _, person := range consents {
		for _, image := range images {
			for _, operation := range operations {
				for _, row := range bindings {
					for _, expected := range bindings {
						rows++
						name := strings.Join([]string{person.name, image.name, operation.name, row.name, expected.name}, "/")
						t.Run(name, func(t *testing.T) {
							want := image.unproved
							switch {
							case person.name == "no_consent":
								want = image.noConsent
							case operation.name == "exact" && ((row.name == "a" && expected.name == "a") || (row.name == "b" && expected.name == "b")):
								want = image.proved
							}
							journal := DiscardJournal{image.class, operation.value, row.value, expected.value}
							if got := AdmitDiscard(person.value, journal); got != want {
								t.Fatalf("discard admission = %d, want %d", got, want)
							}
						})
					}
				}
			}
		}
	}
	if rows != 960 {
		t.Fatalf("discard admission product has %d rows, want 960", rows)
	}
}

func TestReadDiscard(t *testing.T) {
	op := DiscardOperation{"Op-42", 7}
	consent, reason := ConsentToDiscard(op.ID, "discard-pending-update", op)
	if reason != DiscardConsentGranted {
		t.Fatal("fixture consent was refused")
	}
	binding := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name       string
		image      DiscardImage
		definitive bool
		change     func(*DiscardConsent, *DiscardJournal)
		want       DiscardReadback
	}{
		{"independently_proved_faulted", DiscardImageFaulted, true, nil, DiscardReadHappened},
		{"definitively_still_bound", DiscardImageBound, true, nil, DiscardReadStillBound},
		{"inconclusive_writer_saw_faulted", DiscardImageFaulted, false, nil, DiscardReadUnknown},
		{"inconclusive_writer_saw_bound", DiscardImageBound, false, nil, DiscardReadUnknown},
		{"none", DiscardImageNone, true, nil, DiscardReadUnknown},
		{"prepared", DiscardImagePrepared, true, nil, DiscardReadUnknown},
		{"committed", DiscardImageCommitted, true, nil, DiscardReadUnknown},
		{"unknown", DiscardImageUnknown, true, nil, DiscardReadUnknown},
		{"invalid_class", DiscardImage(255), true, nil, DiscardReadUnknown},
		{"no_consent", DiscardImageFaulted, true, func(c *DiscardConsent, j *DiscardJournal) {
			*c, j.Operation = DiscardConsent{}, DiscardOperation{}
		}, DiscardReadUnknown},
		{"different_operation", DiscardImageFaulted, true, func(_ *DiscardConsent, j *DiscardJournal) {
			j.Operation.ID = "Other-42"
		}, DiscardReadUnknown},
		{"different_generation", DiscardImageBound, true, func(_ *DiscardConsent, j *DiscardJournal) {
			j.Operation.Generation++
		}, DiscardReadUnknown},
		{"wrong_binding", DiscardImageFaulted, true, func(_ *DiscardConsent, j *DiscardJournal) {
			j.ExpectedBinding = strings.Repeat("b", 64)
		}, DiscardReadUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			journal := DiscardJournal{tc.image, op, binding, binding}
			trial := consent
			if tc.change != nil {
				tc.change(&trial, &journal)
			}
			if got := ReadDiscard(trial, journal, tc.definitive); got != tc.want {
				t.Fatalf("discard readback = %d, want %d", got, tc.want)
			}
		})
	}
}
