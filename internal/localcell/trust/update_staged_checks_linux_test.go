package trust

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

// Flip one signed component byte without changing its size or executable mode.
func changeStagedComponentByte(t *testing.T, root string, g Generation) func() {
	t.Helper()
	name := filepath.Join(root, "payload", g.Name, filepath.FromSlash(g.Host))
	info := managedTestStat(t, name)
	original, err := os.ReadFile(name)
	managedTestOK(t, err)
	changed := append([]byte(nil), original...)
	changed[0] ^= 1
	write := func(data []byte) {
		t.Helper()
		managedTestOK(t, os.Chmod(name, info.Mode().Perm()|0200))
		managedTestOK(t, os.WriteFile(name, data, info.Mode().Perm()))
		managedTestOK(t, os.Chmod(name, info.Mode().Perm()))
	}
	write(changed)
	return func() {
		t.Helper()
		write(original)
	}
}

func TestUpdateOrdinaryStageChecks(t *testing.T) {
	lost := errors.New("staged reuse lost the final hold")
	for _, row := range []struct {
		name       string
		changeAt   int
		loseHold   bool
		wantChecks int
		wantErr    error
	}{
		{name: "clean", wantChecks: 4},
		{name: "first-tree-check", changeAt: 2, wantChecks: 2, wantErr: ExtractEntryDigest},
		{name: "second-tree-check", changeAt: 4, wantChecks: 4, wantErr: ExtractEntryDigest},
		{name: "final-hold-check", loseHold: true, wantChecks: 4, wantErr: lost},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newStageCutFixture(t)
			f.useStagedTarget(t)
			var checks, finalChecks int
			var restore func()
			defer func() {
				if restore != nil {
					restore()
				}
			}()
			pair := updatePairTestAdapter{f.pair, func(ctx context.Context, root string) error {
				if stageStackContains("checkOrdinaryStaged") {
					checks++
					if checks == 3 && restore != nil {
						// A mutant that ignores the first visit's digest error must
						// find a good tree at the second visit.
						restore()
						restore = nil
					}
					if checks == row.changeAt {
						restore = changeStagedComponentByte(t, root, f.next)
					}
				} else if checks == 4 && stageStackContains("stageUpdate") && stageStackContains("checkPublicationEffect") {
					finalChecks++
					if row.loseHold && finalChecks == 1 {
						return lost
					}
				}
				return f.pair.RevalidatePair(ctx, root)
			}}
			err := WithUpdateSession(t.Context(), f.marker, pair, f.marker.ID(), func(s UpdateSession, state TrustState) error {
				bundle, err := s.ReadUpdateInput(f.setDir, updateInputRoots(t), f.input.clock, f.next.Tag, f.next.OS, f.next.Arch)
				managedTestOK(t, err)
				request := f.request
				request.Verifier = bundle.Verifier
				got, stageErr := s.StageUpdate(request)
				if checks != row.wantChecks {
					t.Fatalf("ordinary tree check revalidations = %d, want %d (StageUpdate error %v)", checks, row.wantChecks, stageErr)
				}
				if row.loseHold && finalChecks != 1 {
					t.Fatalf("final staged-reuse hold checks inside StageUpdate = %d, want 1", finalChecks)
				}
				if stageErr != row.wantErr {
					t.Fatalf("StageUpdate error = %v, want %v", stageErr, row.wantErr)
				}
				want := Generation{}
				if row.wantErr == nil {
					want = f.next
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatal("StageUpdate did not return the checked generation on success or a zero generation on refusal")
				}
				if f.pair.PublicationAttempted() || state.(*updateSession).stagePublication != nil {
					t.Fatal("prestaged checks prepared or attempted a publication")
				}
				return nil
			})
			if row.loseHold {
				if err != lost {
					t.Fatalf("session exit error = %v, want the hold failure already returned by StageUpdate", err)
				}
			} else {
				managedTestOK(t, err)
			}
		})
	}
}

func TestUpdateStageAfterSettledTrustAdvance(t *testing.T) {
	for _, name := range []string{"publish-fresh-S", "refuse-pre-trust-observation"} {
		t.Run(name, func(t *testing.T) {
			stage, f := newAuthorStageAndSwitchFixture(t)
			err := f.run(t, func(s UpdateSession, private *updateSession) {
				first := f.ready(t, s, false)
				_, targetHasRow := first.Journal.Generations[f.target.Name]
				if first.Activated != f.source.Generation || first.Journal.Generations[f.source.Generation].State != "activated" ||
					targetHasRow {
					t.Fatal("staging must start with an activated source and a target without a row")
				}
				firstSeal := requireAuthorHandoffSeal(t, s, first)
				bundle, err := readUpdateInput(t, s, stage.setDir, stage.input)
				managedTestOK(t, err)
				selection, err := s.ReadUpdateSelection(first)
				managedTestOK(t, err)
				if selection.TargetAnchor == nil {
					t.Fatal("accepted set supplied no prospective anchor")
				}
				anchor := *selection.TargetAnchor
				request := stage.request
				request.Verifier = bundle.Verifier
				g, err := s.StageUpdate(request)
				managedTestOK(t, err)
				afterTrust := f.ready(t, s, false)
				unchanged := first
				unchanged.Trust, unchanged.trustRecord, unchanged.switchSeal = afterTrust.Trust, afterTrust.trustRecord, afterTrust.switchSeal
				if !reflect.DeepEqual(unchanged, afterTrust) || reflect.DeepEqual(first.Trust, afterTrust.Trust) ||
					first.trustRecord.identity == afterTrust.trustRecord.identity || afterTrust.Trust.Releases[g.Channel].Sequence != g.Sequence ||
					!HandoffAnchorAdmitted(anchor, afterTrust.Trust) || HandoffAnchorAdmitted(anchor, first.Trust) {
					t.Fatal("staging did not advance only trust and admit the prospective target anchor")
				}
				requireAuthorRetainedHandoff(t, private, first.handoffRecord)
				if _, ok := first.SettledHandoff(firstSeal); !ok {
					t.Fatal("the trust advance displaced the original handoff seal")
				}
				loaded, err := LoadGeneration(f.root, f.target.Name)
				managedTestOK(t, err)
				managedTestOK(t, RecheckGeneration(f.root, loaded))
				if !reflect.DeepEqual(loaded, g) || managedTestStat(t, filepath.Join(f.root, "payload", g.Name)).Mode().Perm() != 0500 {
					t.Fatal("staging did not return the exact sealed generation")
				}
				var writes int
				private.switchProbe.at = func(point managedPublicationPoint) error {
					if point == managedPendingObserved {
						writes++
					}
					return nil
				}
				if name == "refuse-pre-trust-observation" {
					result, err := s.PublishStage(first, anchor, request.ReadMembers)
					if result.Publication.Attempt != 0 || writes != 0 {
						t.Fatal("the pre-trust observation reached the handoff writer")
					}
					requireStagePublishResult(t, result, err, ReasonStateInvalid, UpdateSwitchUnproved, false)
					if result.Publication.FirstError != ReasonStateInvalid || f.ready(t, s, false).handoffRecord != first.handoffRecord {
						t.Fatal("the stale observation did not preserve the publication error and original handoff")
					}
					return
				}

				staged, err := s.PublishStage(afterTrust, anchor, request.ReadMembers)
				requireStagePublishResult(t, staged, err, nil, UpdateSwitchReplaced, true)
				requireAuthorReplacement(t, staged, afterTrust, g.Name, "staged")
				expected := first.Journal
				expected.Revision++
				expected.Generations = map[string]HandoffRecord{
					f.source.Generation: first.Journal.Generations[f.source.Generation],
					g.Name:              {State: "staged", StagingAnchor: anchor},
				}
				want, err := HandoffCanonical(expected)
				managedTestOK(t, err)
				if writes != 1 || !reflect.DeepEqual(staged.After.Journal, expected) ||
					staged.After.handoffRecord.bytes != want || switchNamedBytes(t, f.journal) != want {
					t.Fatal("one S did not preserve the source and introduce the exact target row and revision")
				}
				requireAuthorRetainedHandoff(t, private, staged.After.handoffRecord)
				requireAuthorHandoffSeal(t, s, staged.After)
				if _, ok := first.SettledHandoff(firstSeal); ok {
					t.Fatal("the original handoff still settled after S")
				}
				claimReads := 0
				repeated, err := s.PublishStage(staged.After, anchor, func() (map[string]update.StageMember, error) {
					claimReads++
					return request.ReadMembers()
				})
				if repeated.Publication.Attempt != 0 || writes != 1 {
					t.Fatal("a second S reached the handoff writer")
				}
				if claimReads != 0 {
					t.Fatal("a second S reused the consumed stage evidence")
				}
				requireStagePublishResult(t, repeated, err, ReasonHandoffTransition, UpdateSwitchNotReplaced, false)
				if repeated.Publication.FirstError != ReasonHandoffTransition || repeated.After.handoffRecord != staged.After.handoffRecord {
					t.Fatal("the repeated S did not preserve the exact first publication")
				}
			})
			managedTestOK(t, err)
		})
	}
}
