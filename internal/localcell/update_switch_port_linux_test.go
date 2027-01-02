//go:build linux

package localcell

import (
	"go/ast"
	"os"
	"testing"
)

func TestCommandSwitchReleaseRequiresEvent17(t *testing.T) {
	f := newUpdateProgressFixture(t)
	for _, event := range f.events[:16] {
		updateHoldCheck(t, f.append(t, event, progressTestLine(event)))
	}
	scope := updateCommandScope{store: &f.updateStore, ctx: t.Context()}
	subject := f.events[0].subject
	t.Run("event_16", func(t *testing.T) {
		if err := scope.permitCommandSwitchRelease(t.Context(), subject); err != errUpdateProgress {
			t.Fatalf("release with sixteen complete events returned %v, want %v", err, errUpdateProgress)
		}
	})
	event := f.events[16]
	updateHoldCheck(t, f.append(t, event, progressTestLine(event)))
	t.Run("event_17", func(t *testing.T) {
		if err := scope.permitCommandSwitchRelease(t.Context(), subject); err != nil {
			t.Fatalf("release with seventeen complete events returned %v", err)
		}
	})
}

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

func TestCommandSwitchSourceAdmittedWitness(t *testing.T) {
	withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
		f := commandSwitchSourceFixture(t, c, scope)
		scope.sourceAdmission.cold.witness.barrier.Version++
		if err := scope.checkCommandSwitchSource(t.Context(), f.subject.key); err != errUpdateColdChanged {
			t.Fatalf("command cold source accepted a changed admitted witness: %v", err)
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

func TestCommandSwitchHealthLimits(t *testing.T) {
	var parses sourceParses
	defer parses.close()
	file, err := parses.parseDisk("update_switch_port_linux.go", 0)
	updateHoldCheck(t, err)
	var calls int
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "proveCommandCandidate" {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			method, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || method.Sel.Name != "withUpdateHealth" {
				return true
			}
			calls++
			limits, ok := call.Args[2].(*ast.CompositeLit)
			if !ok || len(limits.Elts) != 3 {
				t.Fatal("candidate proof must pass all three production health limits")
			}
			want := map[string]string{"delivery": "updateHealthDelivery", "hold": "updateHealthHold", "exchange": "updateHealthExchange"}
			for _, elem := range limits.Elts {
				pair, ok := elem.(*ast.KeyValueExpr)
				if !ok {
					t.Fatal("candidate proof must name each production health limit")
				}
				key, keyOK := pair.Key.(*ast.Ident)
				value, valueOK := pair.Value.(*ast.Ident)
				if !keyOK || !valueOK || want[key.Name] != value.Name {
					t.Errorf("candidate proof uses a changed production health limit at %v", sourceFileSet.PositionFor(pair.Pos(), false))
				}
			}
			return true
		})
	}
	if calls != 1 {
		t.Fatalf("candidate proof called the health operation %d times, want one", calls)
	}
}
