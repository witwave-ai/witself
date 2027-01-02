package trust

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

type updatePairTestAdapter struct {
	UpdateOperationPair
	revalidate func(context.Context, string) error
}

func (pair updatePairTestAdapter) RevalidatePair(ctx context.Context, root string) error {
	if pair.revalidate != nil {
		return pair.revalidate(ctx, root)
	}
	return pair.UpdateOperationPair.RevalidatePair(ctx, root)
}

// updateWithdrawnPair is a real pair that a row can withdraw.
type updateWithdrawnPair struct {
	UpdateOperationPair
	withdrawn bool
}

func (pair *updateWithdrawnPair) PublicationWithdrawn() bool { return pair.withdrawn }

// requireWithdrawnRefusal checks the refused handoff and its later settlement.
func requireWithdrawnRefusal(t *testing.T, s UpdateSession, before UpdateObservation, result UpdateSwitchResult) {
	t.Helper()
	requireSwitchOutcome(t, result, UpdateSwitchNotReplaced)
	if p := result.Publication; p.FirstError != ReasonHandoffTransition || p.Attempt != 0 || p.Stages != (UpdatePublicationStages{}) {
		t.Fatalf("a withdrawn pair was refused at the wrong boundary: attempt %d, stages %+v, first error %v", p.Attempt, p.Stages, p.FirstError)
	}
	if switchNamedBytes(t, filepath.Join(before.Root, "payload", "handoff.json")) != before.handoffRecord.bytes {
		t.Fatal("a withdrawn pair changed the handoff bytes")
	}
	after, err := s.Observe()
	managedTestOK(t, err)
	if after.handoffRecord.identity != before.handoffRecord.identity {
		t.Fatal("a withdrawn pair replaced the handoff file")
	}
	authorRequireSettlement(t, s, after)
}

type permissiveNilUpdatePair struct{}

func (*permissiveNilUpdatePair) RevalidatePair(context.Context, string) error { return nil }
func (*permissiveNilUpdatePair) MarkPublicationAttempted()                    {}
func (*permissiveNilUpdatePair) PublicationAttempted() bool                   { return false }
func (*permissiveNilUpdatePair) MarkPublicationUnproved()                     {}
func (*permissiveNilUpdatePair) PublicationUnproved() bool                    { return false }
func (*permissiveNilUpdatePair) PublicationWithdrawn() bool                   { return false }

func updateSessionHolds(t *testing.T, root string) (*InstallationHold, *localcell.UpdateHold) {
	t.Helper()
	installationHoldUser(t)
	requireInstallationPublishFixture(t, os.Mkdir(filepath.Join(root, "run"), 0o700))
	for _, file := range []string{".owner.lock", "run/operation.lock"} {
		writeSessionFenceFile(t, filepath.Join(root, file))
	}
	cell, err := localcell.New(localcell.Config{Root: root})
	requireInstallationPublishFixture(t, err)
	marker, err := HoldInstallation(t.Context(), root)
	requireInstallationPublishFixture(t, err)
	t.Cleanup(func() { requireInstallationPublishFixture(t, marker.Close()) })
	pair, err := cell.HoldUpdate(t.Context())
	requireInstallationPublishFixture(t, err)
	t.Cleanup(func() { requireInstallationPublishFixture(t, pair.Close()) })
	return marker, pair
}

func TestUpdateSessionAdmission(t *testing.T) {
	root := installedRoot(t)
	marker, pair := updateSessionHolds(t, root)
	for _, row := range []struct {
		name   string
		marker *InstallationHold
		pair   UpdateOperationPair
		id     string
	}{
		{"no-marker-hold", nil, pair, marker.ID()},
		{"no-operation-proof", marker, nil, marker.ID()},
		{"typed-nil-operation-proof", marker, (*permissiveNilUpdatePair)(nil), marker.ID()},
		{"wrong-installation", marker, pair, "wrong installation"},
		{"wrong-operation-root", marker, updatePairTestAdapter{pair, func(_ context.Context, got string) error {
			if got == root {
				return ReasonInstallationInvalid
			}
			return nil
		}}, marker.ID()},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := WithUpdateSession(t.Context(), row.marker, row.pair, row.id, func(UpdateSession, TrustState) error {
				t.Fatal("callback entered without the expected outer holds")
				return nil
			})
			if err != ReasonInstallationInvalid {
				t.Fatalf("admission returned %v, want installation_invalid", err)
			}
		})
	}
}

func TestUpdateSessionMissingFenceAtAdmission(t *testing.T) {
	for _, name := range sessionFenceTestNames() {
		t.Run(filepath.Base(name), func(t *testing.T) {
			root := installedRoot(t)
			marker, pair := updateSessionHolds(t, root)
			path := filepath.Join(root, name)
			requireInstallationPublishFixture(t, os.Remove(path))
			before := installationSnapshot(t, root)
			err := WithUpdateSession(t.Context(), marker, pair, marker.ID(), func(UpdateSession, TrustState) error {
				t.Fatal("callback entered without every session fence")
				return nil
			})
			if err != ReasonInstallationInvalid {
				t.Fatalf("admission returned %v, want installation_invalid", err)
			}
			requireUnchangedInstallation(t, root, before)
		})
	}
}

func TestUpdateSessionGuardLoss(t *testing.T) {
	names := append([]string{installationMarker, ".owner.lock", "run/operation.lock"}, sessionFenceTestNames()...)
	for _, name := range names {
		for _, change := range []string{"missing", "exchanged"} {
			t.Run(filepath.Base(name)+"/"+change, func(t *testing.T) {
				root := installedRoot(t)
				marker, pair := updateSessionHolds(t, root)
				err := WithUpdateSession(t.Context(), marker, pair, marker.ID(), func(session UpdateSession, _ TrustState) error {
					prior, err := session.Observe()
					requireInstallationPublishFixture(t, err)
					path, saved := filepath.Join(root, name), filepath.Join(filepath.Dir(root), "saved")
					raw, err := os.ReadFile(path)
					requireInstallationPublishFixture(t, err)
					requireInstallationPublishFixture(t, os.Rename(path, saved))
					if change == "exchanged" {
						requireInstallationPublishFixture(t, os.WriteFile(path, raw, 0o600))
					}
					changed := session.Revalidate(prior.Journal)
					requireInstallationPublishFixture(t, os.Rename(saved, path))
					if changed == nil {
						t.Fatal("revalidation accepted the changed guard")
					}
					if _, err := session.Observe(); err != changed {
						t.Fatal("restoring the original guard revived the session")
					}
					return changed
				})
				if err == nil {
					t.Fatal("scope returned success after losing a guard")
				}
				requireWriterRoundTrip(t, root)
			})
		}
	}
}

func TestUpdateSessionHostFenceChecksOuterHolds(t *testing.T) {
	root := installedRoot(t)
	marker, pair := updateSessionHolds(t, root)
	err := WithUpdateSession(t.Context(), marker, pair, marker.ID(), func(s UpdateSession, _ TrustState) error {
		path := filepath.Join(root, "run", "operation.lock")
		saved := filepath.Join(root, "saved-operation")
		managedTestOK(t, os.Rename(path, saved))
		err := s.HostSession.RevalidateHostSession(t.Context(), root)
		managedTestOK(t, os.Rename(saved, path))
		if err == nil {
			t.Fatal("host fence accepted missing outer operation lock")
		}
		return err
	})
	if err == nil {
		t.Fatal("session survived loss of its operation lock")
	}
}

func TestUpdateStageOrdinaryStagedAdmission(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*testing.T, updateSwitchFixture, *UpdateObservation, *Generation)
		want   error
	}{
		{"exact", func(*testing.T, updateSwitchFixture, *UpdateObservation, *Generation) {}, nil},
		{"wrong-anchor", func(_ *testing.T, _ updateSwitchFixture, _ *UpdateObservation, g *Generation) {
			clear(g.Trust.Installed)
		}, ReasonHandoffTransition},
		{"unread-predecessor", func(_ *testing.T, f updateSwitchFixture, o *UpdateObservation, _ *Generation) {
			row := o.Journal.Generations[f.target.Name]
			row.Predecessor = &f.source
			o.Journal.Generations[f.target.Name] = row
		}, ReasonHandoffTransition},
		{"exchanged-trust-record", func(t *testing.T, f updateSwitchFixture, _ *UpdateObservation, _ *Generation) {
			old := switchNamedBytes(t, f.trust)
			managedTestOK(t, os.Rename(f.trust, f.trust+".saved"))
			managedTestWrite(t, f.trust, old)
		}, ReasonHandoffTransition},
		{"wrong-inventory", func(_ *testing.T, _ updateSwitchFixture, _ *UpdateObservation, g *Generation) {
			g.InventoryDigest = digestBytes([]byte("other inventory"))
		}, ReasonPayloadIdentity},
		{"exchanged-anchor", func(t *testing.T, f updateSwitchFixture, _ *UpdateObservation, _ *Generation) {
			g := f.target
			g.Trust = cloneState(g.Trust)
			installed := g.Trust.Installed[g.ManifestDigest]
			installed.KeyID = digestBytes([]byte("other signer"))
			g.Trust.Installed[g.ManifestDigest] = installed
			raw, err := json.Marshal(g)
			managedTestOK(t, err)
			managedTestWrite(t, filepath.Join(f.root, "payload", g.Name, "generation.json"), string(raw))
		}, ReasonPayloadIdentity},
		{"altered-tree", func(t *testing.T, f updateSwitchFixture, _ *UpdateObservation, _ *Generation) {
			host := filepath.Join(f.root, "payload", f.target.Name, filepath.FromSlash(f.target.Host))
			prior, err := os.Stat(host)
			managedTestOK(t, err)
			managedTestOK(t, os.Chmod(host, 0o700))
			managedTestWrite(t, host, "evil")
			managedTestOK(t, os.Chmod(host, prior.Mode().Perm()))
		}, ExtractEntryDigest},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateSwitchFixture(t)
			managedTestOK(t, f.run(t, func(session UpdateSession, private *updateSession) {
				before, err := session.Observe()
				managedTestOK(t, err)
				want := f.target
				want.Trust = cloneState(want.Trust)
				check := func() error {
					return private.use(func() error {
						_, err := private.checkOrdinaryStaged(before, want)
						return err
					})
				}
				snapshot := installationSnapshot(t, f.root)
				managedTestOK(t, check())
				requireUnchangedInstallation(t, f.root, snapshot)
				row.change(t, f, &before, &want)
				snapshot = installationSnapshot(t, f.root)
				if err := check(); err != row.want {
					t.Fatalf("ordinary staged recheck = %v, want %v", err, row.want)
				}
				requireUnchangedInstallation(t, f.root, snapshot)
			}))
		})
	}
}

func TestUpdateSessionRootExchange(t *testing.T) {
	root := installedRoot(t)
	marker, pair := updateSessionHolds(t, root)
	err := WithUpdateSession(t.Context(), marker, pair, marker.ID(), func(session UpdateSession, _ TrustState) error {
		before, err := session.Observe()
		requireInstallationPublishFixture(t, err)
		old := root + "-old"
		requireInstallationPublishFixture(t, os.Rename(root, old))
		requireInstallationPublishFixture(t, CreateInstallation(t.Context(), root, marker.ID()))
		changed := session.Revalidate(before.Journal)
		requireInstallationPublishFixture(t, os.Rename(root, root+"-replacement"))
		requireInstallationPublishFixture(t, os.Rename(old, root))
		if changed != ReasonInstallationInvalid {
			t.Fatalf("revalidation returned %v for the exchanged physical root", changed)
		}
		if _, err := session.Observe(); err != changed {
			t.Fatal("restoring the physical root revived the session")
		}
		return changed
	})
	if err != ReasonInstallationInvalid {
		t.Fatalf("scope returned %v after exchanging the physical root", err)
	}
}

func TestUpdateHostSessionBoundToFences(t *testing.T) {
	for _, mode := range []string{"wrong-root", "replaced-host-fence", "lost-installation-lock", "lost-operation-pair"} {
		t.Run(mode, func(t *testing.T) {
			root := installedRoot(t)
			foreign := installedRoot(t)
			marker, pair := updateSessionHolds(t, root)
			want := error(ReasonInstallationInvalid)
			err := WithUpdateSession(t.Context(), marker, pair, marker.ID(), func(session UpdateSession, _ TrustState) error {
				requireInstallationPublishFixture(t, session.HostSession.RevalidateHostSession(t.Context(), root))
				switch mode {
				case "replaced-host-fence":
					restore := changeUpdateHostName(t, filepath.Join(root, ".service-host.lock"), true)
					defer restore()
					foreign = root
				case "lost-installation-lock":
					path := filepath.Join(root, installationMarker)
					raw := switchNamedBytes(t, path)
					info := managedTestStat(t, path)
					requireInstallationPublishFixture(t, marker.Close())
					if raw != switchNamedBytes(t, path) || !os.SameFile(info, managedTestStat(t, path)) {
						t.Fatal("fixture changed the marker along with the installation lock")
					}
					foreign = root
				case "lost-operation-pair":
					requireInstallationPublishFixture(t, pair.Close())
					foreign = root
				}
				if mode == "lost-operation-pair" {
					want = pair.RevalidatePair(t.Context(), root)
					if want == nil {
						t.Fatal("operation pair remained valid after closing")
					}
				}
				if err := session.HostSession.RevalidateHostSession(t.Context(), foreign); err != want {
					t.Fatalf("host session accepted %s: %v", mode, err)
				}
				return nil
			})
			if err != want {
				t.Fatalf("session lost the host proof failure: %v", err)
			}
		})
	}
}

func TestUpdateSessionJournalImage(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*HandoffJournal)
	}{
		{"revision", func(j *HandoffJournal) { j.Revision++ }},
		{"membership", func(j *HandoffJournal) { delete(j.Generations, updateReadStaged) }},
		{"unrelated-row", func(j *HandoffJournal) {
			j.Generations[updateReadRetired].Receipt.Args = []string{"changed historical row"}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, _, _, _ := updateReadFixture(t)
			marker, pair := updateSessionHolds(t, root)
			err := WithUpdateSession(t.Context(), marker, pair, marker.ID(), func(session UpdateSession, verify TrustState) error {
				before, err := session.Observe()
				requireInstallationPublishFixture(t, err)
				requireInstallationPublishFixture(t, session.Revalidate(before.Journal))
				actual, err := loadHandoff(root)
				requireInstallationPublishFixture(t, err)
				row.change(&actual)
				data, err := encodeHandoffJournal(actual)
				requireInstallationPublishFixture(t, err)
				requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, "payload", "handoff.json"), data, 0o600))
				if err := session.Revalidate(before.Journal); err != ReasonStateInvalid {
					t.Fatalf("revalidation returned %v for the changed journal image", err)
				}
				if _, err := session.Observe(); err != ReasonStateInvalid {
					t.Fatal("observation remained usable after exact-image refusal")
				}
				if _, err := verify.Load(); err != ReasonStateInvalid {
					t.Fatal("verification remained usable after exact-image refusal")
				}
				return nil
			})
			if err != ReasonStateInvalid {
				t.Fatalf("scope did not preserve the failed comparison: %v", err)
			}
		})
	}
}

func TestUpdateSessionRevalidatesBothSides(t *testing.T) {
	for _, row := range []struct {
		name string
		fail int
	}{
		{"before", 1}, {"after", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := installedRoot(t)
			marker, pair := updateSessionHolds(t, root)
			armed, checks := false, 0
			lost := errors.New("operation proof expired")
			proof := func(ctx context.Context, physical string) error {
				if armed {
					checks++
					if checks == row.fail {
						return lost
					}
				}
				return pair.RevalidatePair(ctx, physical)
			}
			err := WithUpdateSession(t.Context(), marker, updatePairTestAdapter{pair, proof}, marker.ID(), func(session UpdateSession, _ TrustState) error {
				before, err := session.Observe()
				requireInstallationPublishFixture(t, err)
				if row.fail == 1 {
					path := filepath.Join(root, "payload", "handoff.json")
					requireInstallationPublishFixture(t, os.WriteFile(path, []byte("invalid journal"), 0o600))
				}
				armed = true
				if err := session.Revalidate(before.Journal); err != lost {
					t.Fatalf("journal check returned %v instead of the operation proof failure", err)
				}
				return nil
			})
			if err != lost {
				t.Fatalf("scope returned %v instead of the operation proof failure", err)
			}
		})
	}
}

func TestUpdateSessionScopeAndVerification(t *testing.T) {
	root, journal, state, _ := updateReadFixture(t)
	marker, pair := updateSessionHolds(t, root)
	before := installationSnapshot(t, root)
	var escaped UpdateSession
	var verifier TrustState
	checks := 0
	checkPair := func(ctx context.Context, physical string) error {
		checks++
		return pair.RevalidatePair(ctx, physical)
	}
	workErr := errors.New("callback result")
	err := WithUpdateSession(t.Context(), marker, updatePairTestAdapter{pair, checkPair}, marker.ID(), func(session UpdateSession, verify TrustState) error {
		escaped, verifier = session, verify
		requireInstallationPublishFixture(t, session.HostSession.RevalidateHostSession(t.Context(), root))
		got, err := verify.Load()
		requireInstallationPublishFixture(t, err)
		if !reflect.DeepEqual(got, state) {
			t.Fatal("verification state was not seeded from admitted trust")
		}
		requireInstallationPublishFixture(t, verify.Update(func(next *StateSnapshot) error {
			next.RootSequence++
			clear(next.Installed)
			return nil
		}))
		installed, err := loadTrustState(filepath.Join(root, "trust"), true)
		requireInstallationPublishFixture(t, err)
		if !reflect.DeepEqual(installed, state) {
			t.Fatal("verification transaction persisted installed trust")
		}
		updated, err := verify.Load()
		requireInstallationPublishFixture(t, err)
		if updated.RootSequence != state.RootSequence+1 || len(updated.Installed) != 0 {
			t.Fatal("isolated verification transaction did not keep its result")
		}
		observed, err := session.Observe()
		requireInstallationPublishFixture(t, err)
		if !reflect.DeepEqual(observed.Trust, state) {
			t.Fatal("verification state changed the committed trust observation")
		}
		return workErr
	})
	if err != workErr {
		t.Fatalf("scope returned %v instead of its callback's result", err)
	}
	checksAtReturn := checks
	if _, err := escaped.Observe(); err != ReasonInstallationInvalid {
		t.Errorf("escaped Observe returned %v", err)
	}
	if err := escaped.Revalidate(journal); err != ReasonInstallationInvalid {
		t.Errorf("escaped Revalidate returned %v", err)
	}
	if err := escaped.HostSession.RevalidateHostSession(t.Context(), root); err != ReasonInstallationInvalid {
		t.Errorf("escaped host session revalidation returned %v", err)
	}
	if _, err := escaped.StageUpdate(UpdateStageRequest{}); err != ReasonInstallationInvalid {
		t.Errorf("escaped staging returned %v", err)
	}
	stage, stageErr := escaped.PublishStage(UpdateObservation{}, HandoffAnchor{}, func() (map[string]update.StageMember, error) {
		t.Fatal("escaped staged publication read a claim")
		return nil, nil
	})
	if stageErr != ReasonInstallationInvalid || stage.Outcome != UpdateSwitchUnproved || stage.Publication.Attempt != 0 {
		t.Error("escaped staged publication acquired authority")
	}
	if _, err := verifier.Load(); err != ReasonInstallationInvalid {
		t.Errorf("escaped verifier Load returned %v", err)
	}
	if err := verifier.Update(func(*StateSnapshot) error {
		t.Error("escaped verifier entered its transaction")
		return nil
	}); err != ReasonInstallationInvalid {
		t.Errorf("escaped verifier Update returned %v", err)
	}
	if checks != checksAtReturn {
		t.Error("escaped capabilities reached the caller's operation proof")
	}
	requireUnchangedInstallation(t, root, before)
	requireInstallationPublishFixture(t, marker.RevalidateInstallation(t.Context(), root))
	requireInstallationPublishFixture(t, pair.RevalidatePair(t.Context(), root))
	requireWriterRoundTrip(t, root)
}

func TestUpdateProjectionSelection(t *testing.T) {
	const source, target = updateReadActivated, updateReadActivating
	binding := "update binding"
	for _, row := range []struct {
		name, targetState string
		side              update.ProjectionSide
		want              error
	}{
		{"old", "", update.ProjectionSource, nil},
		{"staged", "staged", update.ProjectionSource, nil},
		{"faulted", "faulted", update.ProjectionSource, nil},
		{"committed", "activated", update.ProjectionTarget, nil},
		{"old-wrong-side", "", update.ProjectionTarget, ReasonHandoffTransition},
		{"committed-wrong-side", "activated", update.ProjectionSource, ReasonHandoffTransition},
		{"activating-source", "activating", update.ProjectionSource, ReasonHandoffTransition},
		{"activating-target", "activating", update.ProjectionTarget, ReasonHandoffTransition},
		{"unrelated-activating", "staged", update.ProjectionSource, ReasonHandoffTransition},
		{"foreign-commit", "activated", update.ProjectionTarget, ReasonHandoffTransition},
		{"later-journal", "activated", update.ProjectionTarget, ReasonHandoffTransition},
	} {
		t.Run(row.name, func(t *testing.T) {
			j := HandoffJournal{Revision: 5, Generations: map[string]HandoffRecord{source: {State: "activated", Revision: 2}}}
			if row.targetState != "" {
				next := HandoffRecord{State: row.targetState}
				switch row.targetState {
				case "faulted", "activated":
					next.Predecessor = &HandoffPredecessor{Generation: source, Revision: 2}
					next.UpdateBinding = &binding
				}
				if row.targetState == "activated" {
					next.Revision = j.Revision
					j.Generations[source] = HandoffRecord{State: "superseded", Revision: 2}
				}
				if row.name == "foreign-commit" {
					next.UpdateBinding = nil
				}
				j.Generations[target] = next
			}
			if row.name == "unrelated-activating" {
				j.Generations[updateReadStaged] = HandoffRecord{State: "activating"}
			}
			if row.name == "later-journal" {
				j.Revision++
			}
			if _, err := projectionPair(j, source, target, row.side); err != row.want {
				t.Fatalf("projection selection returned %v, want %v", err, row.want)
			}
		})
	}
}

func TestUpdateProjectionCapabilityScope(t *testing.T) {
	root, journal, _, _ := updateReadFixture(t)
	marker, pair := updateSessionHolds(t, root)
	var escaped UpdateSession
	checks := 0
	proof := func(ctx context.Context, physical string) error {
		checks++
		return pair.RevalidatePair(ctx, physical)
	}
	requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), marker, updatePairTestAdapter{pair, proof}, marker.ID(), func(s UpdateSession, _ TrustState) error {
		escaped = s
		return nil
	}))
	for name, step := range map[string]func(HandoffJournal, string, string, update.ProjectionSide, ...update.HostMember) error{
		"entry":   escaped.ProjectEntry,
		"binding": escaped.ProjectBinding,
	} {
		t.Run(name, func(t *testing.T) {
			before := checks
			if err := step(journal, updateReadActivated, updateReadActivating, update.ProjectionSource); err != ReasonInstallationInvalid {
				t.Fatalf("escaped projection returned %v, want installation_invalid", err)
			}
			if checks != before {
				t.Fatal("escaped projection reached the operation proof")
			}
		})
	}
	t.Run("idle-names", func(t *testing.T) {
		before := checks
		if exact, err := escaped.LookIdleNames(journal); exact || err != ReasonInstallationInvalid {
			t.Fatalf("escaped idle look returned exact %t and %v, want installation_invalid", exact, err)
		}
		if err := escaped.RestoreIdleNames(journal); err != ReasonInstallationInvalid {
			t.Fatalf("escaped idle restore returned %v, want installation_invalid", err)
		}
		if checks != before {
			t.Fatal("escaped idle names reached the operation proof")
		}
	})
}

func TestUpdateSessionHandoffSettlementScope(t *testing.T) {
	root, _, _, _ := updateReadFixture(t)
	marker, pair := updateSessionHolds(t, root)
	path := filepath.Join(root, "payload", "handoff.json")
	var first UpdateObservation
	var firstSettlement UpdateHandoffSettlement
	err := WithUpdateSession(t.Context(), marker, pair, marker.ID(), func(session UpdateSession, _ TrustState) error {
		var err error
		first, err = session.Observe()
		requireInstallationPublishFixture(t, err)
		firstSettlement = session.SettleHandoff(first)
		requireInstallationPublishFixture(t, firstSettlement.FirstError)
		edited := first
		edited.Journal.Revision++
		if journal, ok := edited.SettledHandoff(firstSettlement); !ok || journal.Revision != first.Journal.Revision {
			t.Fatal("settlement did not identify the exact decoded bytes")
		}
		raw, err := os.ReadFile(path)
		requireInstallationPublishFixture(t, err)
		temp, old := path+".replacement", path+".old"
		requireInstallationPublishFixture(t, os.WriteFile(temp, raw, 0o600))
		requireInstallationPublishFixture(t, os.Rename(path, old))
		requireInstallationPublishFixture(t, os.Rename(temp, path))

		second, err := session.Observe()
		requireInstallationPublishFixture(t, err)
		secondSettlement := session.SettleHandoff(second)
		requireInstallationPublishFixture(t, secondSettlement.FirstError)
		if _, ok := second.SettledHandoff(secondSettlement); !ok {
			t.Fatal("replacement did not settle under its own observation")
		}
		t.Run("replaced_after_settlement", func(t *testing.T) {
			if _, ok := first.SettledHandoff(firstSettlement); ok {
				t.Fatal("the first settlement survived exchange of the file")
			}
		})
		t.Run("other_file_evidence", func(t *testing.T) {
			requireInstallationPublishFixture(t, os.Rename(path, temp))
			requireInstallationPublishFixture(t, os.Rename(old, path))
			if _, ok := second.SettledHandoff(firstSettlement); ok {
				t.Fatal("observation of a different inode accepted the first settlement")
			}
			requireInstallationPublishFixture(t, os.Rename(temp, path))
		})
		t.Run("publication_unproved", func(t *testing.T) {
			pair.MarkPublicationUnproved()
			if _, ok := second.SettledHandoff(secondSettlement); ok {
				t.Fatal("settlement gave a reading under a publication-unproved hold")
			}
		})
		return nil
	})
	requireInstallationPublishFixture(t, err)
	t.Run("closed_callback", func(t *testing.T) {
		if _, ok := first.SettledHandoff(firstSettlement); ok {
			t.Fatal("command settlement survived the end of the callback")
		}
	})
}
