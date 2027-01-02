package update

import (
	"errors"
	"testing"
)

func TestSwitchProofScope(t *testing.T) {
	binding := BindingCommitment(Binding{Operation: "update-1"})
	other := BindingCommitment(Binding{Operation: "update-2"})
	fullErr, finalErr := errors.New("full"), errors.New("final")
	full := func() error { return fullErr }
	final := func() error { return finalErr }
	intent := NewSwitchProof(binding, SwitchIntent, full, final)
	commit := NewSwitchProof(binding, SwitchCommit, full, final)

	for _, row := range []struct {
		name    string
		proof   SwitchProof
		binding string
		moment  SwitchMoment
	}{
		{"zero_value", SwitchProof{}, binding, SwitchIntent},
		{"other_binding", intent, other, SwitchIntent},
		{"other_moment", intent, binding, SwitchCommit},
		{"missing_binding", NewSwitchProof("", SwitchIntent, full, final), "", SwitchIntent},
		{"unknown_moment", NewSwitchProof(binding, 3, full, final), binding, 3},
		{"missing_full", NewSwitchProof(binding, SwitchIntent, nil, final), binding, SwitchIntent},
		{"missing_final", NewSwitchProof(binding, SwitchCommit, full, nil), binding, SwitchCommit},
	} {
		t.Run(row.name, func(t *testing.T) {
			full, final := row.proof.SwitchChecks(row.binding, row.moment)
			if full != nil || final != nil {
				t.Fatal("refused scope returned a check")
			}
		})
	}

	for _, row := range []struct {
		name   string
		proof  SwitchProof
		moment SwitchMoment
	}{
		{"intent", intent, SwitchIntent},
		{"commit", commit, SwitchCommit},
	} {
		t.Run(row.name, func(t *testing.T) {
			full, final := row.proof.SwitchChecks(binding, row.moment)
			if full == nil || final == nil || !errors.Is(full(), fullErr) || !errors.Is(final(), finalErr) {
				t.Fatal("matching scope did not return both original checks")
			}
		})
	}
}
