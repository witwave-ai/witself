//go:build linux

package localcell

import (
	"os"
	"testing"
)

func TestCommandSwitchSource(t *testing.T) {
	for _, row := range []struct {
		name, changeFile string
		added            byte
		want             updateColdSwitchState
	}{
		{name: "unchanged", want: updateColdSwitchUnchanged},
		{name: "source_relation", changeFile: "pg/base/100", added: 'x', want: updateColdSwitchLost},
		{name: "source_manifest", changeFile: "manifest.json", added: ' ', want: updateColdSwitchChanged},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
				ctx := t.Context()
				f := commandSwitchSourceFixture(t, c, scope)
				if row.changeFile != "" {
					path := c.path(row.changeFile)
					raw, err := os.ReadFile(path)
					updateHoldCheck(t, err)
					updateHoldCheck(t, os.WriteFile(path, append(raw, row.added), 0o600))
				}
				cold := scope.sourceAdmission.cold
				if got := scope.store.checkUpdateColdBeforeSwitch(ctx, f.subject.key, &cold.witness, cold.priorDescriptor); got != row.want {
					t.Fatalf("fixture cold switch state = %d, want %d", got, row.want)
				}
				var want error
				if row.want != updateColdSwitchUnchanged {
					want = errUpdateColdChanged
				}
				if err := scope.checkCommandSwitchSource(ctx, f.subject.key); err != want {
					t.Fatalf("command cold source check = %v, want %v", err, want)
				}
			})
		})
	}
}

func TestCommandSwitchSourceAdmittedDescriptor(t *testing.T) {
	withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
		f := commandSwitchSourceFixture(t, c, scope)
		scope.sourceAdmission.cold.priorDescriptor = "different-descriptor"
		if err := scope.checkCommandSwitchSource(t.Context(), f.subject.key); err != errUpdateColdChanged {
			t.Fatalf("command cold source accepted the wrong admitted descriptor: %v", err)
		}
	})
}

func commandSwitchSourceFixture(t *testing.T, c *Cell, scope *updateCommandScope) commandCopyFixture {
	t.Helper()
	f := prepareCommandCopyFixture(t, c, scope, func(input *updatePreparationInput) {
		input.plan.PriorDescriptor = updatePlanNoPriorDescriptor
	})
	ctx := t.Context()
	updateHoldCheck(t, scope.startCommandCopy(ctx))
	updateHoldCheck(t, scope.copyCommandCold(ctx))
	updateHoldCheck(t, scope.finishCommandCopy(ctx, f.input.Generation))
	return f
}
