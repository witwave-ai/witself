//go:build linux || darwin

// A discard gives up a pending activation that would replace another generation
// (ruling M567 D). These rows pin what it asks before it writes, the one member
// of the one row that it changes, and what the installation can do afterwards.
// The steps of its write, a kill at the replacement and a lost installation are
// rows of the writer tables (writer_steps_unix_test.go,
// writer_process_unix_test.go).

package trust

import (
	"bytes"
	"context"
	"go/ast"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// discardFixture returns the input of A, then A (activated) and B, whose
// activation is pending and passes its check, with the claim that B recorded.
func discardFixture(t *testing.T) (payloadFixtureInput, Generation, Generation, HandoffPredecessor) {
	t.Helper()
	f, a, b := claimFixture(t)
	funnelRecordActivatingIntent(t, f.root, b.Name)
	claim := *claimJournal(t, f.root).Generations[b.Name].Predecessor
	if claim.Generation != a.Name || claim.Revision == 0 {
		t.Fatal("fixture claim is not the activated row's pair")
	}
	return f, a, b, claim
}

// firstDiscardFixture returns the root and the name of a first activation that
// is pending: its claim is the empty pair, and its check would pass.
func firstDiscardFixture(t *testing.T) (string, string) {
	t.Helper()
	root, g, _ := payloadFixture(t)
	funnelRecordActivatingIntent(t, root, g.Name)
	return root, g.Name
}

func editHandoffRow(t *testing.T, root, name string, edit func(*HandoffRecord)) {
	t.Helper()
	j := claimJournal(t, root)
	row := j.Generations[name]
	edit(&row)
	j.Generations[name] = row
	requireInstallationPublishFixture(t, fixtureSaveHandoff(t, root, &j))
}

// discardRefusedClaim gives the pending row a claim that the settlement refuses
// for good, so that only a discard ends it.
func discardRefusedClaim(t *testing.T, root, name string, claim HandoffPredecessor) {
	t.Helper()
	editHandoffRow(t, root, name, func(r *HandoffRecord) { r.Predecessor = &claim })
	if _, err := InspectHandoff(t.Context(), root); err != ReasonHandoffTransition {
		t.Fatalf("fixture claim settles: %s", reasonOf(err))
	}
}

// discardPendNext stages release 3 and leaves its activation pending.
func discardPendNext(t *testing.T, f payloadFixtureInput) Generation {
	t.Helper()
	n := payloadNext(t, f, 3)
	g, err := StageGeneration(t.Context(), n.v, n.state, n.set, n.components, n.archives, n.root)
	requireInstallationPublishFixture(t, err)
	funnelRecordActivatingIntent(t, f.root, g.Name)
	return g
}

func TestDiscardPendingActivation(t *testing.T) {
	// D.3: one save changes the state of one row. The claim and the anchor stay,
	// and so does every other row and every other file. B would pass its check,
	// and the check would replace the trust state, so it is not run. D.2: nothing
	// is left for a second call.
	t.Run("changes_one_state", func(t *testing.T) {
		f, _, b, claim := discardFixture(t)
		journal := filepath.Join("payload", "handoff.json")
		want, tree := claimJournal(t, f.root), installationSnapshot(t, f.root)
		if err := DiscardPendingActivation(t.Context(), f.root, b.Name, claim); err != nil {
			t.Fatalf("discard: %s", reasonOf(err))
		}
		want.Revision++
		row := want.Generations[b.Name]
		row.State = "faulted"
		want.Generations[b.Name] = row
		if got := claimJournal(t, f.root); !reflect.DeepEqual(got, want) {
			t.Fatalf("discard left another journal: %+v, want %+v", got, want)
		}
		after := installationSnapshot(t, f.root)
		tree[journal] = after[journal]
		requireUnchangedInstallation(t, f.root, tree)
		if err := DiscardPendingActivation(t.Context(), f.root, b.Name, claim); err != ReasonNothingToDiscard {
			t.Fatalf("second discard: %s", reasonOf(err))
		}
		requireUnchangedInstallation(t, f.root, after)
	})
	t.Run("earlier_generation_serves", func(t *testing.T) {
		f, a, b, claim := discardFixture(t)
		start := hostStartFixtureFor(f.root, a)
		if _, err := observeHostStart(t.Context(), f.root, a.Name, start.host); err != ReasonHandoffTransition {
			t.Fatalf("start beside a pending activation: %s", reasonOf(err))
		}
		if err := DiscardPendingActivation(t.Context(), f.root, b.Name, claim); err != nil {
			t.Fatalf("discard: %s", reasonOf(err))
		}
		if name, err := ReadActivatedGeneration(t.Context(), f.root); err != nil || name != a.Name {
			t.Fatalf("activated generation after a discard: %s (%s)", name, reasonOf(err))
		}
		got, err := observeHostStart(t.Context(), f.root, a.Name, start.host)
		assertHostStartAccepted(t, start, got, err)
		c := payloadNext(t, f, 3)
		g, err := StageGeneration(t.Context(), c.v, c.state, c.set, c.components, c.archives, c.root)
		if err != nil {
			t.Fatalf("staging after a discard: %s", reasonOf(err))
		}
		if _, _, err := Activate(t.Context(), f.root, g.Name, f.clock); err != nil {
			t.Fatalf("activation after a discard: %s", reasonOf(err))
		}
	})
	// D.5: the name stays taken, and the generation fills one of four places.
	t.Run("keeps_name_and_place", func(t *testing.T) {
		f, _, b, claim := discardFixture(t)
		if err := DiscardPendingActivation(t.Context(), f.root, b.Name, claim); err != nil {
			t.Fatalf("discard: %s", reasonOf(err))
		}
		for _, row := range []struct {
			sequence uint64
			want     error
		}{{2, ReasonGenerationExists}, {3, nil}, {4, nil}, {5, ReasonPayloadRetention}} {
			n := payloadNext(t, f, row.sequence)
			if _, err := StageGeneration(t.Context(), n.v, n.state, n.set, n.components, n.archives, n.root); err != row.want {
				t.Fatalf("staging of release %d after a discard: %s", row.sequence, reasonOf(err))
			}
		}
	})
	// D.2, D.3: none of these stops a discard. Most of them can be what keeps the
	// activation from completing. A row may leave another generation than B
	// pending; it then sets b.
	for _, row := range []struct {
		name string
		edit func(t *testing.T, f payloadFixtureInput, a Generation, b *Generation, claim *HandoffPredecessor)
	}{
		{"changed_generation", func(t *testing.T, f payloadFixtureInput, _ Generation, b *Generation, _ *HandoffPredecessor) {
			host := filepath.Join(f.root, "payload", b.Name, filepath.FromSlash(b.Host))
			requireInstallationPublishFixture(t, os.WriteFile(host, []byte("evil"), 0755))
		}},
		{"unreadable_generation", func(t *testing.T, f payloadFixtureInput, _ Generation, b *Generation, _ *HandoffPredecessor) {
			requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(f.root, "payload", b.Name, "generation.json"), []byte("{"), 0600))
		}},
		{"unreadable_activated_generation", func(t *testing.T, f payloadFixtureInput, a Generation, _ *Generation, _ *HandoffPredecessor) {
			requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(f.root, "payload", a.Name, "generation.json"), []byte("{"), 0600))
		}},
		{"declared_package_path", func(t *testing.T, f payloadFixtureInput, _ Generation, _ *Generation, _ *HandoffPredecessor) {
			requireInstallationPublishFixture(t, WriteChannelReceipt(t.Context(), f.root, channelTestReceipt(f.root, "shell")))
			if err := checkPayloadOwnership(f.root); err != ReasonOwnershipOverlap {
				t.Fatalf("fixture declares no overlap: %s", reasonOf(err))
			}
		}},
		// D.2 asks for the exact claim, not for one that settles. No writer leaves
		// one of the next four journals (M560 D.7(b)), and only a discard ends the
		// activation that is pending in it.
		{"claim_on_absent_row", func(t *testing.T, f payloadFixtureInput, _ Generation, b *Generation, claim *HandoffPredecessor) {
			claim.Generation = "stable-9-9999999999999999"
			discardRefusedClaim(t, f.root, b.Name, *claim)
		}},
		{"claim_on_another_revision", func(t *testing.T, f payloadFixtureInput, _ Generation, b *Generation, claim *HandoffPredecessor) {
			claim.Revision--
			discardRefusedClaim(t, f.root, b.Name, *claim)
		}},
		// B completes, and the next activation claims A: superseded, but with its
		// own revision.
		{"claim_on_superseded_row", func(t *testing.T, f payloadFixtureInput, a Generation, b *Generation, claim *HandoffPredecessor) {
			_, err := InspectHandoff(t.Context(), f.root)
			requireInstallationPublishFixture(t, err)
			*b = discardPendNext(t, f)
			discardRefusedClaim(t, f.root, b.Name, *claim)
			if r := claimJournal(t, f.root).Generations[a.Name]; r.State != "superseded" || r.Revision != claim.Revision {
				t.Fatalf("fixture claims a row that is %s at revision %d", r.State, r.Revision)
			}
		}},
		{"claim_without_activated_row", func(t *testing.T, f payloadFixtureInput, a Generation, b *Generation, claim *HandoffPredecessor) {
			editHandoffRow(t, f.root, a.Name, func(r *HandoffRecord) {
				*r = HandoffRecord{State: "staged", StagingAnchor: r.StagingAnchor}
			})
			discardRefusedClaim(t, f.root, b.Name, *claim)
		}},
		// B is discarded, and the next activation is interrupted too.
		{"earlier_discard", func(t *testing.T, f payloadFixtureInput, _ Generation, b *Generation, claim *HandoffPredecessor) {
			requireInstallationPublishFixture(t, DiscardPendingActivation(t.Context(), f.root, b.Name, *claim))
			*b = discardPendNext(t, f)
		}},
		// One save needs no more room than the save itself asks for.
		{"last_revision", func(t *testing.T, f payloadFixtureInput, _ Generation, _ *Generation, _ *HandoffPredecessor) {
			j := claimJournal(t, f.root)
			j.Revision = ^uint64(0) - 1
			writeJournalRevision(t, f.root, j)
		}},
	} {
		t.Run("not_stopped_by_"+row.name, func(t *testing.T) {
			f, a, b, claim := discardFixture(t)
			row.edit(t, f, a, &b, &claim)
			want := claimJournal(t, f.root)
			if err := DiscardPendingActivation(t.Context(), f.root, b.Name, claim); err != nil {
				t.Fatalf("%s stopped a discard: %s", row.name, reasonOf(err))
			}
			want.Revision++
			pending := want.Generations[b.Name]
			pending.State = "faulted"
			want.Generations[b.Name] = pending
			if !reflect.DeepEqual(claimJournal(t, f.root), want) {
				t.Fatalf("%s: discard left another journal", row.name)
			}
		})
	}
}

func TestDiscardPendingActivationRefusals(t *testing.T) {
	refused := func(t *testing.T, root, generation string, claim HandoffPredecessor, want Reason) {
		t.Helper()
		before := installationSnapshot(t, root)
		if err := DiscardPendingActivation(t.Context(), root, generation, claim); err != want {
			t.Fatalf("discard returned %s, want %s", reasonOf(err), want)
		}
		requireUnchangedInstallation(t, root, before)
	}
	// D.2: consent names the pending row and the pair it would replace. One of
	// the two wrong, or an update's binding on the row, refuses.
	for _, row := range []struct {
		name string
		edit func(t *testing.T, root string, a Generation, generation *string, claim *HandoffPredecessor)
		want Reason
	}{
		{"activated_generation", func(_ *testing.T, _ string, a Generation, generation *string, _ *HandoffPredecessor) {
			*generation = a.Name
		}, ReasonHandoffTransition},
		{"unknown_generation", func(_ *testing.T, _ string, _ Generation, generation *string, _ *HandoffPredecessor) {
			*generation = "stable-9-9999999999999999"
		}, ReasonHandoffTransition},
		{"claim_name", func(_ *testing.T, _ string, _ Generation, _ *string, claim *HandoffPredecessor) {
			claim.Generation = "stable-9-9999999999999999"
		}, ReasonHandoffTransition},
		{"claim_revision_above", func(_ *testing.T, _ string, _ Generation, _ *string, claim *HandoffPredecessor) {
			claim.Revision++
		}, ReasonHandoffTransition},
		{"claim_revision_below", func(_ *testing.T, _ string, _ Generation, _ *string, claim *HandoffPredecessor) {
			claim.Revision--
		}, ReasonHandoffTransition},
		{"claim_empty", func(_ *testing.T, _ string, _ Generation, _ *string, claim *HandoffPredecessor) {
			*claim = HandoffPredecessor{}
		}, ReasonHandoffTransition},
		{"update_binding", func(t *testing.T, root string, _ Generation, generation *string, _ *HandoffPredecessor) {
			seedUpdateBinding(t, root, *generation)
		}, ReasonHandoffTransition},
		// The admission comes first, so consent does not help a regressed
		// installation (M227.4).
		{"regressed_installation", func(t *testing.T, root string, a Generation, _ *string, _ *HandoffPredecessor) {
			writeTrustState(t, root, a.Trust)
		}, ReasonInstallationRegressed},
	} {
		t.Run(row.name, func(t *testing.T) {
			f, a, b, claim := discardFixture(t)
			generation := b.Name
			row.edit(t, f.root, a, &generation, &claim)
			refused(t, f.root, generation, claim, row.want)
		})
	}
	// D.2: a first activation has no version to keep. Exact consent gets the
	// answer that says so; anything else is wrong consent as above.
	pair := HandoffPredecessor{Generation: "stable-9-9999999999999999", Revision: 1}
	for _, row := range []struct {
		name  string
		bound bool
		other bool
		claim HandoffPredecessor
		want  Reason
	}{
		{"first_activation", false, false, HandoffPredecessor{}, ReasonActivationPendingReinstall},
		{"first_activation_other_generation", false, true, HandoffPredecessor{}, ReasonHandoffTransition},
		{"first_activation_claim", false, false, pair, ReasonHandoffTransition},
		{"first_activation_update_binding", true, false, HandoffPredecessor{}, ReasonHandoffTransition},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, generation := firstDiscardFixture(t)
			if row.bound {
				seedUpdateBinding(t, root, generation)
			}
			if row.other {
				generation = pair.Generation
			}
			refused(t, root, generation, row.claim, row.want)
		})
	}
	// D.2: without a pending row there is nothing to discard, whatever is named.
	t.Run("nothing_pending", func(t *testing.T) {
		f, a, b := claimFixture(t)
		claim := HandoffPredecessor{Generation: a.Name, Revision: claimJournal(t, f.root).Generations[a.Name].Revision}
		for _, name := range []string{a.Name, b.Name, pair.Generation} {
			refused(t, f.root, name, claim, ReasonNothingToDiscard)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		f, _, b, claim := discardFixture(t)
		before := installationSnapshot(t, f.root)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := DiscardPendingActivation(ctx, f.root, b.Name, claim); err != ReasonStateIO {
			t.Fatalf("cancelled discard: %s", reasonOf(err))
		}
		requireUnchangedInstallation(t, f.root, before)
	})
	t.Run("reasons", func(t *testing.T) {
		if ReasonNothingToDiscard != "nothing_to_discard" || ReasonActivationPendingReinstall != "activation_pending_reinstall" {
			t.Fatal("a discard's reason changed its text")
		}
	})
}

// discardReferences lists where a file names the discard: the function that does
// it, or the package level, and the name. A function's own name does not count.
func discardReferences(file *ast.File) []string {
	var references []string
	for _, declaration := range file.Decls {
		where := "package level"
		fn, _ := declaration.(*ast.FuncDecl)
		if fn != nil {
			where = fn.Name.Name
		}
		ast.Inspect(declaration, func(node ast.Node) bool {
			name, ok := node.(*ast.Ident)
			if ok && (fn == nil || name != fn.Name) && (name.Name == "DiscardPendingActivation" || name.Name == "discardPendingActivation") {
				references = append(references, where+": "+name.Name)
			}
			return true
		})
	}
	return references
}

// Nothing discards on its own (M227.3): only the exported entry names the
// discard, and only the development harness names the entry. A new caller is
// added here on purpose, together with the consent that it asks for.
//
// The walk reads every non-test Go file of the repository, whatever its build
// constraint is, and so every file that imports this package. A dot directory
// can hold another checkout, and no package is imported from one.
func TestDiscardIsNeverAutomatic(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	got := map[string][]string{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil || !bytes.Contains(source, []byte("iscardPendingActivation")) {
			return err
		}
		name, err := filepath.Rel(root, path)
		if references := discardReferences(entrySourceParse(t, path, source)); references != nil {
			got[filepath.ToSlash(name)] = references
		}
		return err
	})
	if err != nil {
		t.Fatalf("could not read the repository's sources: %v", err)
	}
	want := map[string][]string{
		"internal/localcell/trust/handoff.go":      {"DiscardPendingActivation: discardPendingActivation"},
		"internal/tools/localcellharness/trust.go": {"runPayloadTrustCommand: DiscardPendingActivation"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("callers of the discard: %v, want %v", got, want)
	}
}
