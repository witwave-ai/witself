package trust

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

func (f *stageCutFixture) stageForPublication(t *testing.T, session UpdateSession) Generation {
	t.Helper()
	bundle, err := session.ReadUpdateInput(f.setDir, updateInputRoots(t), f.input.clock, f.next.Tag, f.next.OS, f.next.Arch)
	managedTestOK(t, err)
	request := f.request
	request.Verifier = bundle.Verifier
	g, err := session.StageUpdate(request)
	managedTestOK(t, err)
	return g
}

func (f *stageCutFixture) withStagePublication(t *testing.T, pair UpdateOperationPair, work func(UpdateSession, *updateSession, Generation, UpdateObservation, HandoffAnchor)) error {
	t.Helper()
	return WithUpdateSession(t.Context(), f.marker, pair, f.marker.ID(), func(session UpdateSession, state TrustState) error {
		g := f.stageForPublication(t, session)
		before := stagePublishObservation(t, session)
		work(session, state.(*updateSession), g, before, stagePublishAnchor(g, before))
		return nil
	})
}

func stagePublishObservation(t *testing.T, session UpdateSession) UpdateObservation {
	t.Helper()
	o, err := session.Observe()
	managedTestOK(t, err)
	return o
}

func stagePublishAnchor(g Generation, before UpdateObservation) HandoffAnchor {
	return HandoffAnchor{Document: g.ManifestDigest, Installed: installedCommitment(before.Trust.Installed[g.ManifestDigest])}
}

func stagePublishImage(t *testing.T, before UpdateObservation, g Generation, anchor HandoffAnchor) string {
	t.Helper()
	journal, err := HandoffUpdateStage(before.Journal, g.Name, anchor)
	managedTestOK(t, err)
	image, err := HandoffCanonical(journal)
	managedTestOK(t, err)
	return image
}

func requireStagePublishResult(t *testing.T, result UpdateSwitchResult, err, wantErr error, want UpdateSwitchOutcome, attempted bool) {
	t.Helper()
	requireSwitchOutcome(t, result, want)
	if err != wantErr || (result.Publication.Attempt != 0) != attempted || result.Publication.Record != UpdatePublicationHandoff {
		t.Fatalf("staged publication error = %v, want %v, attempted = %t, want %t", err, wantErr, result.Publication.Attempt != 0, attempted)
	}
}

func TestUpdateStagePublishSuccess(t *testing.T) {
	f := newStageCutFixtureAtSequence(t, 4)
	f.request.Budget = uint64(MaxPayloadGenerations) * f.next.InventoryBytes
	err := WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(session UpdateSession, _ TrustState) error {
		capacity, err := session.GenerationCapacity(f.next, f.request.Budget)
		managedTestOK(t, err)
		if capacity.Staged || !capacity.Fits || capacity.Generations != 3 || capacity.InventoryBytes != 3*f.next.InventoryBytes {
			t.Fatal("the fourth generation did not fit exactly before staging")
		}
		g := f.stageForPublication(t, session)
		before := stagePublishObservation(t, session)
		anchor := stagePublishAnchor(g, before)
		want := stagePublishImage(t, before, g, anchor)
		tree := filepath.Join(before.Root, "payload", g.Name)
		snapshot, claims := installationSnapshot(t, tree), maps.Clone(f.records)
		g.Document[0] ^= 1
		g.Envelope[0] ^= 1
		g.Roots[0].SPKI = "changed by caller"
		g.Components[0].Component.Inventory[0].Path = "changed-by-caller"
		g.Components[0].Component.Ownership.PrivatePayloadPaths[0] = "changed-by-caller"
		clear(g.Trust.Installed)
		clear(g.Trust.Releases)
		result, err := session.PublishStage(before, anchor, func() (map[string]update.StageMember, error) {
			managedTestOK(t, session.HostSession.RevalidateHostSession(t.Context(), before.Root))
			return f.request.ReadMembers()
		})
		requireStagePublishResult(t, result, err, nil, UpdateSwitchReplaced, true)
		if result.After.handoffRecord.bytes != want || switchNamedBytes(t, filepath.Join(before.Root, "payload", "handoff.json")) != want ||
			result.After.handoffRecord.identity != result.Publication.PublishedIdentity || result.After.handoffRecord.identity == before.handoffRecord.identity ||
			result.After.trustRecord != before.trustRecord || !reflect.DeepEqual(result.Before, before) {
			t.Fatal("staged publication lost the exact journal image, its identity or the prior trust record")
		}
		requireUnchangedInstallation(t, tree, snapshot)
		if !reflect.DeepEqual(f.records, claims) || len(f.records) != 2 {
			t.Fatal("staged publication changed the builder or introduced claim")
		}
		capacity, err = session.GenerationCapacity(f.next, f.request.Budget)
		managedTestOK(t, err)
		if !capacity.Staged || !capacity.Fits || capacity.Generations != 4 || capacity.InventoryBytes != f.request.Budget {
			t.Fatal("the published generation was not counted exactly once at both capacity boundaries")
		}
		result, err = session.PublishStage(result.After, anchor, stageReadMustNotRun(t))
		requireStagePublishResult(t, result, err, ReasonHandoffTransition, UpdateSwitchNotReplaced, false)
		return nil
	})
	managedTestOK(t, err)
}

func stageReadMustNotRun(t *testing.T) func() (map[string]update.StageMember, error) {
	return func() (map[string]update.StageMember, error) {
		t.Fatal("stage member read ran without a usable tree and session")
		return nil, nil
	}
}

func TestUpdateStagePublishCuts(t *testing.T) {
	cut := errors.New("staged publication cut")
	for _, row := range []struct {
		name    string
		point   managedPublicationPoint
		pending bool
		new     bool
	}{
		{"pending", managedPendingObserved, false, false},
		{"create", managedCreated, true, false},
		{"write", managedWritten, true, false},
		{"file-sync", managedSourceSynced, true, false},
		{"close", managedClosed, true, false},
		{"before-rename", managedBeforeRename, true, false},
		{"ready-rename", managedRenameReady, true, false},
		{"rename", managedRenamed, false, true},
		{"parent-open", managedDirectoryOpened, false, true},
		{"parent-sync", managedDirectorySynced, false, true},
		{"reopen", managedReopened, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newStageCutFixture(t)
			payload := filepath.Join(f.input.root, "payload")
			pending, journal := filepath.Join(payload, ".handoff.json.pending"), filepath.Join(payload, "handoff.json")
			var surviving updateObservedRecord
			err := f.withStagePublication(t, f.pair, func(session UpdateSession, private *updateSession, g Generation, before UpdateObservation, anchor HandoffAnchor) {
				wantImage := stagePublishImage(t, before, g, anchor)
				tree := filepath.Join(payload, g.Name)
				snapshot, claims := installationSnapshot(t, tree), maps.Clone(f.records)
				var pendingAtCut []byte
				var reached bool
				private.switchProbe.at = func(point managedPublicationPoint) error {
					if point != row.point {
						return nil
					}
					reached = true
					var err error
					pendingAtCut, err = os.ReadFile(pending)
					if row.pending {
						managedTestOK(t, err)
						if point == managedCreated && len(pendingAtCut) != 0 || point != managedCreated && string(pendingAtCut) != wantImage {
							t.Fatal("the pending image at the cut did not match the stage")
						}
					} else if !errors.Is(err, os.ErrNotExist) {
						t.Fatal("pending name exists outside the pre-rename cut interval")
					}
					return cut
				}
				result, err := session.PublishStage(before, anchor, f.request.ReadMembers)
				outcome, retryErr, wantDisk := UpdateSwitchNotReplaced, ReasonHandoffTransition, before.handoffRecord.bytes
				retryOutcome := UpdateSwitchNotReplaced
				if row.new {
					outcome, retryOutcome, retryErr, wantDisk = UpdateSwitchUnproved, UpdateSwitchUnproved, ReasonInstallationInvalid, wantImage
				}
				requireStagePublishResult(t, result, err, cut, outcome, true)
				if !reached || result.Publication.FirstError != cut || !result.Publication.Holds ||
					result.Publication.Stages.RenameTried != row.new || f.pair.PublicationUnproved() != row.new ||
					result.Before.handoffRecord != before.handoffRecord || result.After.handoffRecord.bytes != wantDisk ||
					result.After.trustRecord != before.trustRecord || switchNamedBytes(t, journal) != wantDisk {
					t.Fatal("cut lost the first error, hold status or exact surviving journal and trust")
				}
				requireUnchangedInstallation(t, tree, snapshot)
				if !reflect.DeepEqual(f.records, claims) {
					t.Fatal("cut changed a staging claim")
				}
				surviving = stagePublishObservation(t, session).handoffRecord
				result, err = session.PublishStage(result.After, anchor, stageReadMustNotRun(t))
				requireStagePublishResult(t, result, err, retryErr, retryOutcome, false)
				if row.pending {
					// A probe returning an error may clean up where a real cut would not.
					if _, err := os.Lstat(pending); errors.Is(err, os.ErrNotExist) {
						managedTestOK(t, os.WriteFile(pending, pendingAtCut, 0600))
					}
					managedTestFile(t, pending, string(pendingAtCut), nil)
				}
			})
			managedTestOK(t, err)
			f.resetHolds(t)
			f.request.Operation = sweepIssuer
			err = WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(session UpdateSession, state TrustState) error {
				if stagePublishObservation(t, session).handoffRecord != surviving {
					t.Fatal("the fresh holder could not observe the exact old or staged journal")
				}
				built := false
				state.(*updateSession).stageProbe = func(string) error { built = true; return nil }
				g := f.stageForPublication(t, session)
				before := stagePublishObservation(t, session)
				anchor := stagePublishAnchor(g, before)
				if built == row.new {
					t.Fatal("fresh holder did not choose rebuild or reuse from the surviving row")
				}
				if row.new {
					result, err := session.PublishStage(before, anchor, stageReadMustNotRun(t))
					requireStagePublishResult(t, result, err, ReasonHandoffTransition, UpdateSwitchNotReplaced, false)
					if before.handoffRecord != surviving {
						t.Fatal("reusing the staged row rewrote it")
					}
				} else {
					result, err := session.PublishStage(before, anchor, f.request.ReadMembers)
					requireStagePublishResult(t, result, err, nil, UpdateSwitchReplaced, true)
					if result.After.handoffRecord.bytes != stagePublishImage(t, before, g, anchor) {
						t.Fatal("rebuilt generation did not publish its row")
					}
				}
				managedTestMissing(t, pending)
				return nil
			})
			managedTestOK(t, err)
		})
	}
}

func TestUpdateStagePublishClaimRefusals(t *testing.T) {
	readErr := errors.New("read staging claims")
	for _, row := range []struct {
		name string
		edit func(*update.StageMember)
		err  error
	}{
		{"missing-read", nil, ReasonStateInvalid},
		{"read-error", nil, readErr},
		{"missing-claim", func(m *update.StageMember) { m.Claims = nil }, ReasonStateInvalid},
		{"duplicate", func(m *update.StageMember) { m.Claims = append(m.Claims, m.Claims[0]) }, ReasonStateInvalid},
		{"invalid", func(m *update.StageMember) { m.Invalid = true }, ReasonStateInvalid},
		{"temporary", func(m *update.StageMember) { m.Temporary = true }, ReasonStateInvalid},
		{"other-operation", func(m *update.StageMember) { m.Claims[0].Operation = sweepIssuer }, ReasonStateInvalid},
		{"ticket", func(m *update.StageMember) { m.Ticket = &update.StageTicket{} }, ReasonStateInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newStageCutFixture(t)
			err := f.withStagePublication(t, f.pair, func(session UpdateSession, private *updateSession, _ Generation, before UpdateObservation, anchor HandoffAnchor) {
				var read func() (map[string]update.StageMember, error)
				if row.edit != nil {
					read = func() (map[string]update.StageMember, error) {
						records := maps.Clone(f.records)
						key := private.stagePublication.claim.Object()
						member := records[key]
						member.Claims = append([]update.StageClaim(nil), member.Claims...)
						row.edit(&member)
						records[key] = member
						return records, nil
					}
				} else if row.err == readErr {
					read = func() (map[string]update.StageMember, error) { return nil, readErr }
				}
				snapshot, claims := installationSnapshot(t, before.Root), maps.Clone(f.records)
				result, err := session.PublishStage(before, anchor, read)
				requireStagePublishResult(t, result, err, row.err, UpdateSwitchNotReplaced, false)
				if !reflect.DeepEqual(result.After, before) || f.pair.PublicationUnproved() || !reflect.DeepEqual(claims, f.records) {
					t.Fatal("claim refusal changed the observation, the records or the pair's proof")
				}
				requireUnchangedInstallation(t, before.Root, snapshot)
				result, err = session.PublishStage(before, anchor, f.request.ReadMembers)
				requireStagePublishResult(t, result, err, nil, UpdateSwitchReplaced, true)
			})
			managedTestOK(t, err)
		})
	}
}

func TestUpdateStagePublishAuthorityRefusals(t *testing.T) {
	sessionErr := errors.New("session failed")
	for _, row := range []struct {
		name string
		err  error
	}{
		{"closed", ReasonInstallationInvalid}, {"blocked", ReasonInstallationInvalid},
		{"busy", ReasonInstallationInvalid}, {"failed", sessionErr}, {"unproved-pair", ReasonInstallationInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newStageCutFixture(t)
			err := f.withStagePublication(t, f.pair, func(session UpdateSession, private *updateSession, _ Generation, before UpdateObservation, anchor HandoffAnchor) {
				snapshot := installationSnapshot(t, before.Root)
				switch row.name {
				case "closed":
					private.closed.Store(true)
					defer private.closed.Store(false)
				case "blocked":
					private.switchBlocked.Store(true)
				case "busy":
					private.mu.Lock()
					defer private.mu.Unlock()
				case "failed":
					private.failed = sessionErr
					defer func() { private.failed = nil }()
				case "unproved-pair":
					f.pair.MarkPublicationUnproved()
				}
				result, err := session.PublishStage(before, anchor, stageReadMustNotRun(t))
				requireStagePublishResult(t, result, err, row.err, UpdateSwitchUnproved, false)
				if !private.switchBlocked.Load() || f.pair.PublicationUnproved() != (row.name == "unproved-pair") {
					t.Fatal("refusal blocked the wrong owner")
				}
				requireUnchangedInstallation(t, before.Root, snapshot)
			})
			managedTestOK(t, err)
		})
	}
}

func TestUpdateStagePublishAfterWithdrawal(t *testing.T) {
	f := newStageCutFixture(t)
	pair := &updateWithdrawnPair{UpdateOperationPair: f.pair}
	managedTestOK(t, WithUpdateSession(t.Context(), f.marker, pair, f.marker.ID(), func(session UpdateSession, _ TrustState) error {
		authorRequireSettlement(t, session, stagePublishObservation(t, session))
		g := f.stageForPublication(t, session)
		before := stagePublishObservation(t, session)
		pair.withdrawn = true
		result, err := session.PublishStage(before, stagePublishAnchor(g, before), f.request.ReadMembers)
		if err != ReasonHandoffTransition {
			t.Fatalf("staged publication after a withdrawal returned %v", err)
		}
		requireWithdrawnRefusal(t, session, before, result)
		return nil
	}))
}

func TestUpdateStagePublishMissingTree(t *testing.T) {
	for _, doStage := range []bool{false, true} {
		name := "never-staged"
		if doStage {
			name = "failed-stage"
		}
		t.Run(name, func(t *testing.T) {
			f := newStageCutFixture(t)
			err := WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(session UpdateSession, _ TrustState) error {
				if doStage {
					if _, err := session.StageUpdate(f.request); err != ReasonNotInstalled {
						t.Fatal("staging fixture did not refuse the unaccepted set")
					}
				}
				before := stagePublishObservation(t, session)
				result, err := session.PublishStage(before, HandoffAnchor{}, stageReadMustNotRun(t))
				requireStagePublishResult(t, result, err, ReasonHandoffTransition, UpdateSwitchNotReplaced, false)
				if !reflect.DeepEqual(before, result.After) || f.pair.PublicationAttempted() {
					t.Fatal("missing staged tree led to publication")
				}
				return nil
			})
			managedTestOK(t, err)
		})
	}
}

func TestUpdateStagePublishObserveAfterRead(t *testing.T) {
	readErr := errors.New("read failed after hold loss")
	for _, first := range []error{nil, readErr} {
		name := "successful-read"
		if first != nil {
			name = "failed-read"
		}
		t.Run(name, func(t *testing.T) {
			f := newStageCutFixture(t)
			err := f.withStagePublication(t, f.pair, func(session UpdateSession, private *updateSession, _ Generation, before UpdateObservation, anchor HandoffAnchor) {
				var restore func()
				defer func() {
					if restore != nil {
						restore()
					}
				}()
				result, err := session.PublishStage(before, anchor, func() (map[string]update.StageMember, error) {
					restore = changeUpdateHostName(t, filepath.Join(before.Root, "run", "operation.lock"), true)
					return maps.Clone(f.records), first
				})
				requireSwitchOutcome(t, result, UpdateSwitchUnproved)
				if restore == nil || err == nil || first != nil && (err != first || result.Publication.FirstError != first) ||
					result.Publication.Attempt != 0 || !private.switchBlocked.Load() || f.pair.PublicationUnproved() {
					t.Fatal("claim read hold loss did not block the session while preserving the first error")
				}
			})
			if err == nil {
				t.Fatal("session ended without the lost hold error")
			}
		})
	}
	t.Run("recursive-cut", func(t *testing.T) {
		f := newStageCutFixture(t)
		cut := errors.New("recursive attempt cut")
		err := f.withStagePublication(t, f.pair, func(session UpdateSession, private *updateSession, _ Generation, before UpdateObservation, anchor HandoffAnchor) {
			private.switchProbe.at = func(point managedPublicationPoint) error {
				if point == managedBeforeRename {
					return cut
				}
				return nil
			}
			result, err := session.PublishStage(before, anchor, func() (map[string]update.StageMember, error) {
				inner, err := session.PublishStage(before, anchor, f.request.ReadMembers)
				requireStagePublishResult(t, inner, err, cut, UpdateSwitchNotReplaced, true)
				return f.request.ReadMembers()
			})
			requireStagePublishResult(t, result, err, ReasonHandoffTransition, UpdateSwitchNotReplaced, false)
		})
		managedTestOK(t, err)
	})
}

func TestUpdateStagePublishRecordExchange(t *testing.T) {
	for _, name := range []string{"payload/handoff.json", "trust/trust-state.json"} {
		for _, fresh := range []bool{false, true} {
			suffix := "/expected-before-exchange"
			if fresh {
				suffix = "/expected-after-exchange"
			}
			t.Run(name+suffix, func(t *testing.T) {
				f := newStageCutFixture(t)
				err := f.withStagePublication(t, f.pair, func(session UpdateSession, private *updateSession, _ Generation, before UpdateObservation, anchor HandoffAnchor) {
					restore := changeUpdateHostName(t, filepath.Join(before.Root, name), true)
					defer restore()
					now := stagePublishObservation(t, session)
					expected, outcome := before, UpdateSwitchUnproved
					if fresh {
						expected, outcome = now, UpdateSwitchNotReplaced
					}
					snapshot := installationSnapshot(t, before.Root)
					result, err := session.PublishStage(expected, anchor, f.request.ReadMembers)
					requireStagePublishResult(t, result, err, ReasonStateInvalid, outcome, false)
					if fresh && !reflect.DeepEqual(result.After, now) || private.switchBlocked.Load() == fresh || f.pair.PublicationUnproved() {
						t.Fatal("the exchange changed the record, the wrong owner was blocked, or the new record was not reobserved")
					}
					requireUnchangedInstallation(t, before.Root, snapshot)
				})
				managedTestOK(t, err)
			})
		}
	}
}

func TestUpdateStagePublishForeignExpected(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		name := "before-trust-advance"
		if foreign {
			name = "foreign-session"
		}
		t.Run(name, func(t *testing.T) {
			f := newStageCutFixture(t)
			var expected UpdateObservation
			if foreign {
				managedTestOK(t, WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(session UpdateSession, _ TrustState) error {
					expected = stagePublishObservation(t, session)
					return nil
				}))
			}
			managedTestOK(t, WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(session UpdateSession, state TrustState) error {
				if !foreign {
					expected = stagePublishObservation(t, session)
				}
				g := f.stageForPublication(t, session)
				before := stagePublishObservation(t, session)
				if foreign {
					issuer := expected.switchSeal.issuer
					expected = before
					seal := *before.switchSeal
					seal.issuer = issuer
					expected.switchSeal = &seal
				}
				result, err := session.PublishStage(expected, stagePublishAnchor(g, before), f.request.ReadMembers)
				requireStagePublishResult(t, result, err, ReasonStateInvalid, UpdateSwitchUnproved, false)
				if !state.(*updateSession).switchBlocked.Load() || f.pair.PublicationUnproved() {
					t.Fatal("invalid expected observation did not quarantine only the session")
				}
				return nil
			}))
		})
	}
}

func TestUpdateStagePublishPreparationRefusals(t *testing.T) {
	for _, name := range []string{"wrong-document", "wrong-commitment", "changed-byte", "foreign-name", "budget"} {
		t.Run(name, func(t *testing.T) {
			f := newStageCutFixture(t)
			err := f.withStagePublication(t, f.pair, func(session UpdateSession, private *updateSession, g Generation, before UpdateObservation, anchor HandoffAnchor) {
				want := ReasonPayloadIdentity
				writerCalls := 0
				private.switchProbe.at = func(managedPublicationPoint) error {
					writerCalls++
					return nil
				}
				switch name {
				case "wrong-document":
					for _, row := range before.Journal.Generations {
						anchor = row.StagingAnchor
						break
					}
					if anchor.Document == g.ManifestDigest || !HandoffAnchorAdmitted(anchor, before.Trust) {
						t.Fatal("the other document must have an admissible anchor of its own")
					}
				case "wrong-commitment":
					anchor.Installed = digestBytes([]byte("other installed commitment"))
				case "changed-byte":
					defer changeStagedComponentByte(t, before.Root, g)()
					want = ExtractEntryDigest
				case "foreign-name":
					managedTestWrite(t, filepath.Join(before.Root, "payload", "unexplained"), "foreign")
					want = ReasonGenerationInvalid
				case "budget":
					private.stagePublication.budget = 2*g.InventoryBytes - 1
					want = ReasonPayloadBudget
				}
				snapshot, claims := installationSnapshot(t, before.Root), maps.Clone(f.records)
				result, err := session.PublishStage(before, anchor, f.request.ReadMembers)
				if result.Publication.Attempt != 0 || writerCalls != 0 {
					t.Fatal("refused staging preparation reached the handoff writer")
				}
				requireSwitchOutcome(t, result, UpdateSwitchNotReplaced)
				if reasonOf(err) != want || result.Publication.FirstError != err ||
					!reflect.DeepEqual(result.After, before) || private.stagePublication == nil ||
					private.switchBlocked.Load() || f.pair.PublicationUnproved() || !reflect.DeepEqual(f.records, claims) {
					t.Fatalf("preparation refusal = %v, want %v with no write or lost authority", err, want)
				}
				requireUnchangedInstallation(t, before.Root, snapshot)
			})
			managedTestOK(t, err)
		})
	}
}

func TestUpdateStageCapacityBeforeTrustAdvance(t *testing.T) {
	for _, row := range []struct {
		name     string
		sequence uint64
		reason   Reason
	}{
		{"budget", 2, ReasonPayloadBudget},
		{"too-many", 5, ReasonPayloadBudget},
		{"foreign", 2, ReasonStateInvalid},
		{"changed-observation-after-sweep", 2, ReasonStateInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newStageCutFixtureAtSequence(t, row.sequence)
			managedTestOK(t, WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(session UpdateSession, _ TrustState) error {
				bundle, err := session.ReadUpdateInput(f.setDir, updateInputRoots(t), f.input.clock, f.next.Tag, f.next.OS, f.next.Arch)
				managedTestOK(t, err)
				before := stagePublishObservation(t, session)
				payload := filepath.Join(before.Root, "payload")
				pending := filepath.Join(payload, ".handoff.json.pending")
				managedTestWrite(t, pending, "cut pending file")
				request := f.request
				request.Verifier = bundle.Verifier
				var restore func()
				switch row.name {
				case "budget":
					request.Budget = 2*f.next.InventoryBytes - 1
				case "foreign":
					managedTestWrite(t, filepath.Join(payload, "unexplained"), "foreign")
				case "changed-observation-after-sweep":
					request.ReadMembers = func() (map[string]update.StageMember, error) {
						restore = changeUpdateHostName(t, filepath.Join(before.Root, "trust", "trust-state.json"), true)
						return f.request.ReadMembers()
					}
				}
				request.WriteClaim = func(update.StageClaim) error {
					t.Fatal("capacity or stale observation refusal reached the first claim")
					return nil
				}
				_, err = session.StageUpdate(request)
				after := stagePublishObservation(t, session)
				if restore != nil {
					restore()
				}
				wantTrust := before.trustRecord == after.trustRecord
				if reasonOf(err) != row.reason || after.handoffRecord != before.handoffRecord || before.trustRecord.bytes != after.trustRecord.bytes ||
					wantTrust == (row.name == "changed-observation-after-sweep") || f.pair.PublicationAttempted() || len(f.records) != 0 {
					t.Fatalf("staging returned %v, want the pre-trust refusal %v", err, row.reason)
				}
				if row.name == "foreign" {
					managedTestFile(t, pending, "cut pending file", nil)
				} else {
					managedTestMissing(t, pending)
				}
				return nil
			}))
		})
	}
}

func TestUpdateStagePublishHoldsBeforeEachEffect(t *testing.T) {
	for _, hold := range []struct {
		name, lock string
	}{{"host", ".service-host.lock"}, {"pair", "run/operation.lock"}} {
		for _, row := range []struct {
			name  string
			point managedPublicationPoint
		}{
			{"remove-pending", managedPendingObserved},
			{"create-pending", managedPendingObserved},
			{"write", managedCreated},
			{"cleanup-pending", managedCreated},
			{"file-sync", managedWritten},
			{"rename", managedRenameReady},
			{"parent-sync", managedDirectoryOpened},
		} {
			t.Run(hold.name+"/"+row.name, func(t *testing.T) {
				f := newStageCutFixture(t)
				payload := filepath.Join(f.input.root, "payload")
				pending, journal := filepath.Join(payload, ".handoff.json.pending"), filepath.Join(payload, "handoff.json")
				err := f.withStagePublication(t, f.pair, func(session UpdateSession, private *updateSession, g Generation, before UpdateObservation, anchor HandoffAnchor) {
					want := stagePublishImage(t, before, g, anchor)
					tree := filepath.Join(payload, g.Name)
					snapshot, claims := installationSnapshot(t, tree), maps.Clone(f.records)
					if row.name == "remove-pending" {
						// Leave the capacity census clear and seed the old pending file in the publisher.
						private.switchProbe.pendingStat = func(string) (os.FileInfo, error) {
							managedTestWrite(t, pending, managedTestAbandoned)
							return os.Lstat(pending)
						}
					}
					var restore func()
					defer func() {
						if restore != nil {
							restore()
						}
					}()
					cut := errors.New("cut before pending cleanup")
					private.switchProbe.at = func(point managedPublicationPoint) error {
						if point == row.point {
							restore = changeUpdateHostName(t, filepath.Join(f.input.root, hold.lock), true)
							if row.name == "cleanup-pending" {
								return cut
							}
						}
						return nil
					}
					result, err := session.PublishStage(before, anchor, f.request.ReadMembers)
					requireSwitchOutcome(t, result, UpdateSwitchUnproved)
					if restore == nil || err == nil || result.Publication.FirstError != err ||
						result.Publication.Attempt == 0 || result.Publication.Holds || !f.pair.PublicationUnproved() {
						t.Fatal("losing a hold did not report an attempted, unproved publication")
					}
					stages := result.Publication.Stages
					expected := before.handoffRecord.bytes
					switch row.name {
					case "remove-pending":
						managedTestFile(t, pending, managedTestAbandoned, nil)
					case "create-pending":
						managedTestMissing(t, pending)
					case "write":
						managedTestFile(t, pending, "", nil)
						if stages.FullWrite || stages.PartialWrite {
							t.Fatal("the pending file was written after loss of a hold")
						}
					case "cleanup-pending":
						managedTestFile(t, pending, "", nil)
						if err != cut {
							t.Fatal("the cleanup hold error displaced the original cut")
						}
					case "file-sync":
						managedTestFile(t, pending, want, nil)
						if stages.FileSynced {
							t.Fatal("the pending file was synced after loss of a hold")
						}
					case "rename":
						managedTestFile(t, pending, want, nil)
						if stages.RenameTried {
							t.Fatal("replacement was tried after loss of a hold")
						}
					case "parent-sync":
						expected = want
						managedTestMissing(t, pending)
						if !stages.Renamed || !stages.ParentOpened || stages.ParentSynced {
							t.Fatal("the parent was synced after loss of a hold")
						}
					}
					if switchNamedBytes(t, journal) != expected || result.After.Root != "" {
						t.Fatal("loss of a hold changed the expected row or produced a held observation")
					}
					requireUnchangedInstallation(t, tree, snapshot)
					if !reflect.DeepEqual(f.records, claims) {
						t.Fatal("loss of a hold changed a staging claim")
					}
					restore()
					restore = nil
					if hold.name == "host" {
						// The restored host fence admits a look. The unproved pair still bars authorship.
						observed := stagePublishObservation(t, session)
						if observed.handoffRecord.bytes != expected || observed.trustRecord != before.trustRecord {
							t.Fatal("restored holds did not admit the surviving observation")
						}
					}
					result, err = session.PublishStage(before, anchor, stageReadMustNotRun(t))
					requireStagePublishResult(t, result, err, ReasonInstallationInvalid, UpdateSwitchUnproved, false)
				})
				if err == nil {
					t.Fatal("the session forgot the lost hold")
				}
				next := false
				err = WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(session UpdateSession, _ TrustState) error {
					next = true
					observed := stagePublishObservation(t, session)
					result, err := session.PublishStage(observed, HandoffAnchor{}, stageReadMustNotRun(t))
					requireStagePublishResult(t, result, err, ReasonInstallationInvalid, UpdateSwitchUnproved, false)
					return nil
				})
				if hold.name == "host" {
					managedTestOK(t, err)
					if !next {
						t.Fatal("the unproved pair barred a next session from looking")
					}
				} else if next || err == nil {
					t.Fatal("the exchanged pair admitted a later author")
				}
			})
		}
	}
}

func TestUpdateStagePublishPostPublicationChecks(t *testing.T) {
	for _, row := range []struct {
		name              string
		badTree, loseHold bool
	}{
		{"tree-after-readback", true, false},
		{"hold-at-final-check", false, true},
		{"tree-error-precedes-hold-error", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newStageCutFixture(t)
			var armed bool
			var checks int
			var lost error
			var restore func()
			var restoreTree func()
			defer func() {
				if restoreTree != nil {
					restoreTree()
				}
				if restore != nil {
					restore()
				}
			}()
			pair := updatePairTestAdapter{f.pair, func(ctx context.Context, root string) error {
				if armed {
					checks++
					// After reopening, the publisher checks once, and the two
					// observations each check twice. The sixth check follows
					// the full tree verification.
					if checks == 6 && row.loseHold {
						restore = changeUpdateHostName(t, filepath.Join(root, "run/operation.lock"), true)
						lost = f.pair.RevalidatePair(ctx, root)
						return lost
					}
				}
				return f.pair.RevalidatePair(ctx, root)
			}}
			err := WithUpdateSession(t.Context(), f.marker, pair, f.marker.ID(), func(session UpdateSession, state TrustState) error {
				private := state.(*updateSession)
				requireAuthorHandoffSeal(t, session, stagePublishObservation(t, session))
				g := f.stageForPublication(t, session)
				before := stagePublishObservation(t, session)
				anchor := stagePublishAnchor(g, before)
				image := stagePublishImage(t, before, g, anchor)
				claims := maps.Clone(f.records)
				private.switchProbe.at = func(point managedPublicationPoint) error {
					if point != managedReopened {
						return nil
					}
					armed = true
					if row.badTree {
						restoreTree = changeStagedComponentByte(t, before.Root, g)
					}
					return nil
				}
				result, err := session.PublishStage(before, anchor, f.request.ReadMembers)
				armed = false
				if row.loseHold && (checks != 6 || lost == nil) {
					t.Fatal("the final hold check after the staged tree did not run")
				}
				wantErr := lost
				if row.badTree {
					wantErr = ExtractEntryDigest
				}
				requireStagePublishResult(t, result, err, wantErr, UpdateSwitchReplaced, true)
				if result.Publication.FirstError != nil {
					t.Fatal("the post-publication refusal was attributed to the handoff publication")
				}
				if err == nil || !completeUpdateReplacement(result.Publication.UpdatePublicationEvidence) ||
					result.After.handoffRecord.bytes != image || result.After.trustRecord != before.trustRecord ||
					switchNamedBytes(t, filepath.Join(before.Root, "payload", "handoff.json")) != image ||
					f.pair.PublicationUnproved() || !reflect.DeepEqual(f.records, claims) {
					t.Fatal("the post-publication refusal lost the proved row or changed its claims")
				}
				if !row.loseHold {
					requireAuthorHandoffSeal(t, session, result.After)
				}
				if restore != nil {
					restore()
					restore = nil
				}
				return nil
			})
			if err != lost {
				t.Fatalf("session end error = %v, want %v", err, lost)
			}
		})
	}
}

func TestUpdateStagePublishPublisherErrors(t *testing.T) {
	refused := errors.New("pre-rename check refused")
	for _, row := range []struct {
		name          string
		outcome       UpdateSwitchOutcome
		firstErr, err error
	}{
		{"short-write", UpdateSwitchNotReplaced, ReasonStateIO, ReasonStateIO},
		{"no-room", UpdateSwitchNotReplaced, ReasonStateIO, ReasonStateIO},
		{"sync-failed", UpdateSwitchNotReplaced, ReasonStateIO, ReasonStateIO},
		{"close-failed", UpdateSwitchNotReplaced, ReasonStateIO, ReasonStateIO},
		{"pre-rename-refused", UpdateSwitchNotReplaced, refused, refused},
		{"pre-rename-exchanged-old", UpdateSwitchUnproved, refused, refused},
		{"rename-error", UpdateSwitchUnproved, ReasonStateIO, ReasonStateIO},
		{"lying-rename", UpdateSwitchUnproved, ReasonStateIO, ReasonStateIO},
		{"lying-publisher", UpdateSwitchUnproved, nil, ReasonStateIO},
		{"new-bytes-with-other-identity", UpdateSwitchUnproved, nil, ReasonStateIO},
		{"trust-identity-changed-after-readback", UpdateSwitchUnproved, nil, ReasonStateIO},
		{"second-observation-unreadable", UpdateSwitchUnproved, nil, ReasonStateInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newStageCutFixture(t)
			err := f.withStagePublication(t, f.pair, func(session UpdateSession, private *updateSession, _ Generation, before UpdateObservation, anchor HandoffAnchor) {
				journal := filepath.Join(before.Root, "payload", "handoff.json")
				trustFile := filepath.Join(before.Root, "trust", "trust-state.json")
				var source *os.File
				var restore func()
				defer func() {
					if restore != nil {
						restore()
					}
				}()
				switch row.name {
				case "short-write":
					private.switchProbe.write = func(file *os.File, b []byte) (int, error) { return file.Write(b[:1]) }
				case "no-room":
					private.switchProbe.write = func(*os.File, []byte) (int, error) { return 0, unix.ENOSPC }
				case "sync-failed", "close-failed":
					failAt := managedWritten
					if row.name == "close-failed" {
						failAt = managedSourceSynced
					}
					private.switchProbe.write = func(file *os.File, data []byte) (int, error) {
						source = file
						return file.Write(data)
					}
					private.switchProbe.at = func(point managedPublicationPoint) error {
						if point == failAt {
							managedTestOK(t, source.Close())
						}
						return nil
					}
				case "pre-rename-refused", "pre-rename-exchanged-old":
					private.switchProbe.at = func(point managedPublicationPoint) error {
						if point == managedRenameReady {
							if row.name == "pre-rename-exchanged-old" {
								restore = changeUpdateHostName(t, journal, true)
							}
							return refused
						}
						return nil
					}
				case "rename-error":
					private.switchProbe.rename = func(*os.Root, string, string) error { return unix.EIO }
				case "lying-rename":
					private.switchProbe.rename = func(*os.Root, string, string) error { return nil }
				default:
					private.switchProbe.at = func(point managedPublicationPoint) error {
						if point != managedReopened {
							return nil
						}
						switch row.name {
						case "lying-publisher":
							managedTestWrite(t, journal, before.handoffRecord.bytes)
						case "new-bytes-with-other-identity":
							restore = changeUpdateHostName(t, journal, true)
						case "trust-identity-changed-after-readback":
							restore = changeUpdateHostName(t, trustFile, true)
						case "second-observation-unreadable":
							managedTestWrite(t, trustFile, "{")
							restore = func() { managedTestWrite(t, trustFile, before.trustRecord.bytes) }
						}
						return nil
					}
				}
				result, err := session.PublishStage(before, anchor, f.request.ReadMembers)
				requireStagePublishResult(t, result, err, row.err, row.outcome, true)
				if result.Publication.FirstError != row.firstErr {
					t.Fatalf("staged publication first error = %v, want %v", result.Publication.FirstError, row.firstErr)
				}
				blocked := row.outcome == UpdateSwitchUnproved
				if private.switchBlocked.Load() != blocked || f.pair.PublicationUnproved() != blocked {
					t.Fatal("publisher error blocked the wrong owner")
				}
				stages := result.Publication.Stages
				switch row.name {
				case "short-write":
					if !stages.PartialWrite || stages.FullWrite {
						t.Fatal("short write did not reach the partial-write decision")
					}
				case "sync-failed", "close-failed":
					if !stages.FullWrite || stages.Closed || stages.FileSynced != (row.name == "close-failed") {
						t.Fatal("file sync or close fault did not reach its designated stage")
					}
				case "rename-error", "lying-rename":
					if !stages.RenameTried || stages.Renamed != (row.name == "lying-rename") {
						t.Fatal("rename fault lost the attempted rename")
					}
				case "second-observation-unreadable":
					if result.After.Root != "" {
						t.Fatal("unreadable second observation returned a root")
					}
				}
				if !blocked && (stages.RenameTried || result.After.handoffRecord != before.handoffRecord) {
					t.Fatal("proved pre-rename failure changed the prior handoff")
				}
				if restore != nil {
					restore()
					restore = nil
				}
				later := stagePublishObservation(t, session)
				if !blocked && later.handoffRecord != before.handoffRecord {
					t.Fatal("the surviving journal lost its exact prior identity")
				}
			})
			managedTestOK(t, err)
		})
	}
}
