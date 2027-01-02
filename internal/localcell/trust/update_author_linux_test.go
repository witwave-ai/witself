package trust

import (
	"context"
	"crypto/sha256"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

func requireAuthorHandoffSeal(t *testing.T, session UpdateSession, observation UpdateObservation) UpdateHandoffSettlement {
	t.Helper()
	seal := session.SettleHandoff(observation)
	want := UpdatePublicationEvidence{
		Record: UpdatePublicationHandoff, PriorPresent: true, Holds: true,
		Prior:  sha256.Sum256([]byte(observation.handoffRecord.bytes)),
		Stages: UpdatePublicationStages{FileSynced: true, ParentOpened: true, ParentSynced: true, Reopened: true},
	}
	if seal.UpdatePublicationEvidence != want || seal.record != observation.handoffRecord {
		t.Fatalf("settlement lost the exact handoff image or effects: stages %+v, error %v", seal.Stages, seal.FirstError)
	}
	journal, err := decodeInstalledHandoff([]byte(observation.handoffRecord.bytes))
	managedTestOK(t, err)
	if resolved, ok := observation.SettledHandoff(seal); !ok || !reflect.DeepEqual(resolved, journal) {
		t.Fatal("reader did not consume the settled private handoff bytes")
	}
	return seal
}

func requireAuthorRetainedHandoff(t *testing.T, session *updateSession, want updateObservedRecord) {
	t.Helper()
	if session.settledHandoff == nil || *session.settledHandoff != want {
		t.Fatal("session did not retain the exact settled handoff record")
	}
}

func requireAuthorReplacement(t *testing.T, result UpdateSwitchResult, prior UpdateObservation, name, state string) {
	t.Helper()
	requireSwitchOutcome(t, result, UpdateSwitchReplaced)
	if !completeUpdateReplacement(result.Publication.UpdatePublicationEvidence) ||
		!reflect.DeepEqual(result.Before, prior) || result.After.trustRecord != prior.trustRecord ||
		result.After.handoffRecord.identity != result.Publication.PublishedIdentity ||
		result.After.handoffRecord.identity == prior.handoffRecord.identity ||
		result.After.Journal.Generations[name].State != state {
		t.Fatalf("writer did not prove the %s image independently", state)
	}
}

// newAuthorStageAndSwitchFixture activates the predecessor before taking the
// command's holds and leaves the target exclusively to the staged writer.
func newAuthorStageAndSwitchFixture(t *testing.T) (*stageCutFixture, updateSwitchFixture) {
	t.Helper()
	installationHoldUser(t)
	t.Setenv("WITSELF_HOME", t.TempDir())
	input := payloadInput(t)
	source, err := StageGeneration(t.Context(), input.v, input.state, input.set, input.components, input.archives, input.root)
	managedTestOK(t, err)
	_, _, err = Activate(t.Context(), input.root, source.Name, input.clock)
	managedTestOK(t, err)
	journal, err := loadHandoff(input.root)
	managedTestOK(t, err)
	input = payloadNext(t, input, 2)
	target, err := checkStage(input.v, input.state, input.set, input.components, input.root)
	managedTestOK(t, err)
	archives := make(map[string]*os.File, len(input.archives))
	for role, name := range input.archives {
		file, err := os.Open(name)
		managedTestOK(t, err)
		t.Cleanup(func() { managedTestOK(t, file.Close()) })
		archives[role] = file
	}
	for _, operation := range []string{sweepOrigin, sweepIssuer} {
		managedTestOK(t, os.MkdirAll(filepath.Join(input.root, "journal", "updates", operation), 0700))
	}
	receipt := channelTestReceipt(filepath.Dir(input.root), "shell")
	managedTestOK(t, WriteChannelReceipt(t.Context(), input.root, receipt))
	marker, pair := updateSessionHolds(t, input.root)
	stage := &stageCutFixture{input: input, setDir: writeUpdateInput(t, input), next: target, marker: marker, pair: pair, records: map[string]update.StageMember{}}
	stage.request = UpdateStageRequest{
		Operation: sweepOrigin, Maintenance: 2, Set: input.set, Components: input.components,
		Archives: archives, Budget: DefaultPayloadBudget, CheckRoom: t.Context().Err,
		ReadMembers: func() (map[string]update.StageMember, error) { return maps.Clone(stage.records), nil },
		WriteClaim: func(claim update.StageClaim) error {
			if _, exists := stage.records[claim.Object()]; exists || !claim.Valid() {
				return ReasonStateInvalid
			}
			stage.records[claim.Object()] = update.StageMember{Claims: []update.StageClaim{claim}}
			return nil
		},
		StageRecord: stage.record,
	}
	binding := update.Binding{
		Installation: marker.ID(), Operation: "update-1", Generation: 2, CandidateData: "candidate",
		Intent: digestBytes([]byte("intent")), HealthLink: digestBytes([]byte("health link")),
		HealthRevision: 16, HealthProof: digestBytes([]byte("health proof")),
	}
	return stage, updateSwitchFixture{
		root: input.root, journal: filepath.Join(input.root, "payload", "handoff.json"),
		trust:  filepath.Join(input.root, "trust", "trust-state.json"),
		source: HandoffPredecessor{Generation: source.Name, Revision: journal.Generations[source.Name].Revision},
		target: target, binding: update.BindingCommitment(binding), proofBinding: binding, marker: marker, pair: pair,
	}
}

func TestUpdateAuthorSettlesTheProvedHandoff(t *testing.T) {
	for _, row := range []string{"commit", "corrected-intent", "fault", "builder-error", "post-stage-tree-error"} {
		t.Run(row, func(t *testing.T) {
			stage, f := newAuthorStageAndSwitchFixture(t)
			original := noncanonicalUpdateHostRecord(t, f.journal)
			err := f.run(t, func(s UpdateSession, private *updateSession) {
				first := f.ready(t, s, false)
				if first.handoffRecord.bytes != string(original) {
					t.Fatal("initial observation rewrote the noncanonical journal")
				}
				firstSeal := requireAuthorHandoffSeal(t, s, first)
				requireAuthorRetainedHandoff(t, private, first.handoffRecord)
				bundle, err := readUpdateInput(t, s, stage.setDir, stage.input)
				managedTestOK(t, err)
				request := stage.request
				request.Verifier = bundle.Verifier
				builderErr := errors.New("builder refused after advancing trust")
				if row == "builder-error" {
					private.stageProbe = func(effect string) error {
						if effect == "create builder" {
							return builderErr
						}
						return nil
					}
				}
				g, err := s.StageUpdate(request)
				if row == "builder-error" {
					if err != builderErr {
						t.Fatalf("staging returned %v, want builder error", err)
					}
				} else {
					managedTestOK(t, err)
				}
				afterTrust := f.ready(t, s, false)
				if afterTrust.handoffRecord != first.handoffRecord || afterTrust.trustRecord == first.trustRecord ||
					afterTrust.trustRecord.identity == first.trustRecord.identity ||
					afterTrust.Trust.Releases["stable"].Sequence != f.target.Sequence ||
					!f.pair.PublicationAttempted() || f.pair.PublicationUnproved() {
					t.Fatal("trust advance did not preserve the original handoff or publish the changed trust state")
				}
				requireAuthorRetainedHandoff(t, private, first.handoffRecord)
				if _, ok := first.SettledHandoff(firstSeal); !ok {
					t.Fatal("trust advance revoked a seal of the unchanged handoff")
				}
				requireAuthorHandoffSeal(t, s, afterTrust)
				if row == "builder-error" {
					return
				}
				if row == "post-stage-tree-error" {
					private.switchProbe.at = func(point managedPublicationPoint) error {
						if point == managedReopened {
							c := g.Components[0]
							file := filepath.Join(f.root, "payload", g.Name, c.Directory, c.Component.Inventory[0].Path)
							info := managedTestStat(t, file)
							raw, err := os.ReadFile(file)
							managedTestOK(t, err)
							raw[0] ^= 1
							managedTestOK(t, os.Chmod(file, info.Mode().Perm()|0200))
							managedTestOK(t, os.WriteFile(file, raw, 0600))
							managedTestOK(t, os.Chmod(file, info.Mode().Perm()))
						}
						return nil
					}
				}
				staged, err := s.PublishStage(afterTrust, stagePublishAnchor(g, afterTrust), request.ReadMembers)
				if row == "post-stage-tree-error" {
					if err != ExtractEntryDigest || staged.Publication.FirstError != nil {
						t.Fatalf("stage tree result replaced the publication result: %v (%v)", err, staged.Publication.FirstError)
					}
				} else {
					managedTestOK(t, err)
				}
				requireAuthorReplacement(t, staged, afterTrust, g.Name, "staged")
				requireAuthorRetainedHandoff(t, private, staged.After.handoffRecord)
				requireAuthorHandoffSeal(t, s, staged.After)
				if row == "post-stage-tree-error" {
					return
				}

				if row == "corrected-intent" {
					wrong := f.source
					wrong.Revision++
					proof := update.NewSwitchProof(f.binding, update.SwitchIntent, switchTestAccept, switchTestAccept)
					refusal := s.PublishActivationIntent(staged.After, wrong, f.target.Name, f.binding, proof)
					requireSwitchOutcome(t, refusal, UpdateSwitchNotReplaced)
					if refusal.Publication.Attempt != 0 || private.switchTried[0] || private.handoffPublicationRefused {
						t.Fatal("correctable intent consumed its step without a publication")
					}
				}
				intent := f.apply(s, false, staged.After, nil)
				requireAuthorReplacement(t, intent, staged.After, g.Name, "activating")
				requireAuthorRetainedHandoff(t, private, intent.After.handoffRecord)
				if row != "corrected-intent" {
					requireAuthorHandoffSeal(t, s, intent.After)
				}
				if row == "commit" || row == "corrected-intent" {
					commit := f.apply(s, true, intent.After, nil)
					requireAuthorReplacement(t, commit, intent.After, g.Name, "activated")
					requireAuthorRetainedHandoff(t, private, commit.After.handoffRecord)
					requireAuthorHandoffSeal(t, s, commit.After)
					return
				}

				fault, err := private.publishHandoff(intent.After, nil, nil, func(before UpdateObservation) (string, string, error) {
					journal, err := HandoffUpdateFault(before.Journal, f.source, f.target.Name, f.binding)
					if err != nil {
						return "", "", err
					}
					encoded, err := HandoffCanonical(journal)
					return encoded, "", err
				}, nil)
				managedTestOK(t, err)
				requireAuthorReplacement(t, fault, intent.After, g.Name, "faulted")
				requireAuthorRetainedHandoff(t, private, fault.After.handoffRecord)
				requireAuthorHandoffSeal(t, s, fault.After)
			})
			managedTestOK(t, err)
		})
	}
}

func TestUpdateAuthorFirstHandoffMustSettle(t *testing.T) {
	for _, row := range []string{"omitted", "file-sync", "parent-sync", "final-hold"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateSwitchFixture(t)
			pair := f.pair
			lost := errors.New("settlement final hold refused")
			deny := false
			f.pair = updatePairTestAdapter{pair, func(ctx context.Context, root string) error {
				if deny {
					deny = false
					return lost
				}
				return pair.RevalidatePair(ctx, root)
			}}
			err := f.run(t, func(s UpdateSession, private *updateSession) {
				before := f.ready(t, s, false)
				if private.settledHandoff != nil {
					t.Fatal("observation established a handoff image before settlement")
				}
				if row != "omitted" {
					want := ReasonStateIO
					switch row {
					case "file-sync":
						private.settlementProbe.syncFile = func(*os.File) error { return ReasonStateIO }
					case "parent-sync":
						private.settlementProbe.syncParent = func(*managedRecordTarget, *UpdatePublicationStages, *managedPublicationProbe) error {
							return ReasonStateIO
						}
					case "final-hold":
						private.settlementProbe.at = func(point managedPublicationPoint) error {
							deny = point == managedDirectorySynced
							return nil
						}
					}
					bad := s.SettleHandoff(before)
					if row == "final-hold" {
						if bad.FirstError != lost || bad.Holds || !bad.Stages.Reopened {
							t.Fatalf("final validation did not refuse the otherwise complete settlement: %v", bad.FirstError)
						}
					} else if bad.FirstError != want || !bad.Holds {
						t.Fatalf("failed sync did not refuse settlement under healthy holds: %v", bad.FirstError)
					}
					if private.settledHandoff != nil || bad.check != nil {
						t.Fatal("incomplete settlement established a handoff image or seal")
					}
					private.settlementProbe = updateSettlementProbe{}
				}
				if row == "final-hold" {
					return
				}
				before = f.ready(t, s, false)
				intent := f.apply(s, false, before, nil)
				requireSwitchOutcome(t, intent, UpdateSwitchReplaced)
				if private.settledHandoff != nil {
					t.Fatal("proved publication established a missing first settlement")
				}
				if after := s.SettleHandoff(intent.After); after.FirstError == nil || after.Stages.FileSynced || after.check != nil {
					t.Fatal("journal first settled after the author attempted publication")
				}
			})
			if row == "final-hold" {
				if err != lost {
					t.Fatalf("callback did not retain the final hold error: %v", err)
				}
			} else {
				managedTestOK(t, err)
			}
		})
	}
}

func changeAuthorHandoff(t *testing.T, name string, before UpdateObservation, change string) {
	t.Helper()
	switch change {
	case "inode":
		_ = changeUpdateHostName(t, name, true)
	case "whitespace":
		managedTestWrite(t, name, before.handoffRecord.bytes+"\n")
	case "revision":
		journal := before.Journal
		journal.Revision++
		image, err := HandoffCanonical(journal)
		managedTestOK(t, err)
		managedTestWrite(t, name, image)
	default:
		t.Fatalf("unknown journal change %q", change)
	}
}

func TestUpdateAuthorRejectsOtherHandoffImages(t *testing.T) {
	for _, write := range []string{"replaced", "not-replaced"} {
		for _, change := range []string{"inode", "whitespace", "revision"} {
			t.Run(write+"/"+change, func(t *testing.T) {
				f := newUpdateSwitchFixture(t)
				managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
					before := f.ready(t, s, false)
					requireAuthorHandoffSeal(t, s, before)
					want := UpdateSwitchReplaced
					var check func() error
					if write == "not-replaced" {
						check = func() error { return ReasonHandoffTransition }
						want = UpdateSwitchNotReplaced
					}
					result := f.apply(s, false, before, check)
					requireSwitchOutcome(t, result, want)
					if result.Publication.Attempt == 0 || !result.Publication.Holds {
						t.Fatal("test did not attempt publication under healthy holds")
					}
					changeAuthorHandoff(t, f.journal, result.After, change)
					current := f.ready(t, s, false)
					if current.handoffRecord == result.After.handoffRecord ||
						(current.handoffRecord.identity != result.After.handoffRecord.identity) != (change == "inode") ||
						(current.handoffRecord.bytes == result.After.handoffRecord.bytes) != (change == "inode") {
						t.Fatal("journal fixture did not isolate the named identity or byte change")
					}
					private.settlementProbe.syncFile = func(*os.File) error {
						t.Fatal("settlement synced a newly observed image after an attempt")
						return nil
					}
					refused := s.SettleHandoff(current)
					if refused.FirstError == nil || refused.Stages != (UpdatePublicationStages{}) || refused.check != nil {
						t.Fatal("settlement accepted a newly observed image after an attempt")
					}
					requireAuthorRetainedHandoff(t, private, result.After.handoffRecord)
				}))
			})
		}
	}

	t.Run("device", func(t *testing.T) {
		f := newUpdateSwitchFixture(t)
		managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
			before := f.ready(t, s, false)
			requireAuthorHandoffSeal(t, s, before)
			intent := f.apply(s, false, before, nil)
			requireSwitchOutcome(t, intent, UpdateSwitchReplaced)
			other := intent.After.handoffRecord
			other.identity.Device++
			managedTestOK(t, private.use(func() error {
				if private.checkSettledHandoff(other) == nil {
					t.Fatal("kept image comparison ignored the device")
				}
				return nil
			}))
		}))
	})

	t.Run("publisher-prior", func(t *testing.T) {
		f := newUpdateSwitchFixture(t)
		managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
			prior := f.ready(t, s, false)
			requireAuthorHandoffSeal(t, s, prior)
			defer changeUpdateHostName(t, f.journal, true)()
			current := f.ready(t, s, false)
			writes := 0
			private.switchProbe.at = func(managedPublicationPoint) error {
				writes++
				return nil
			}
			result := f.apply(s, false, current, nil)
			if result.Publication.Attempt != 0 || f.pair.PublicationAttempted() || writes != 0 {
				t.Fatal("a fresh observation of an exchanged prior reached the writer")
			}
			requireAuthorRetainedHandoff(t, private, prior.handoffRecord)
		}))
	})
}

func TestUpdateAuthorSettlementChecksTheNamedHandoff(t *testing.T) {
	for _, row := range []struct {
		name   string
		change string
		point  managedPublicationPoint
		want   UpdatePublicationStages
	}{
		{"stale-inode", "inode", 0, UpdatePublicationStages{Check: UpdatePublicationUnreadable}},
		{"stale-bytes", "whitespace", 0, UpdatePublicationStages{Check: UpdatePublicationOther}},
		{"exchange-after-open", "inode", managedSettlementBeforeFileSync, UpdatePublicationStages{Check: UpdatePublicationUnreadable}},
		{"exchange-after-parent-sync", "inode", managedDirectorySynced, UpdatePublicationStages{
			FileSynced: true, ParentOpened: true, ParentSynced: true, Check: UpdatePublicationUnreadable,
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateSwitchFixture(t)
			managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
				first := f.ready(t, s, false)
				requireAuthorHandoffSeal(t, s, first)
				result := f.apply(s, false, first, nil)
				requireSwitchOutcome(t, result, UpdateSwitchReplaced)
				before := result.After
				requireAuthorRetainedHandoff(t, private, before.handoffRecord)
				synced := 0
				private.settlementProbe.syncFile = func(file *os.File) error {
					synced++
					return file.Sync()
				}
				exchanged := false
				change := func() {
					exchanged = true
					changeAuthorHandoff(t, f.journal, before, row.change)
				}
				if row.point == 0 {
					change()
				} else {
					private.settlementProbe.at = func(point managedPublicationPoint) error {
						if point == row.point {
							change()
						}
						return nil
					}
				}
				refused := s.SettleHandoff(before)
				wantSync := 0
				if row.want.FileSynced {
					wantSync = 1
				}
				if !exchanged || synced != wantSync || refused.FirstError != ReasonStateIO || refused.Stages != row.want || refused.check != nil {
					t.Fatalf("named journal guard supplied stages %+v, error %v, and %d file syncs", refused.Stages, refused.FirstError, synced)
				}
				requireAuthorRetainedHandoff(t, private, before.handoffRecord)
			}))
		})
	}
}

func TestUpdateAuthorHandoffObservationIssuer(t *testing.T) {
	f := newUpdateSwitchFixture(t)
	var foreign UpdateObservation
	managedTestOK(t, f.run(t, func(s UpdateSession, _ *updateSession) {
		foreign = f.ready(t, s, false)
	}))
	managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
		got := f.ready(t, s, false)
		if got.handoffRecord != foreign.handoffRecord || got.switchSeal.issuer == foreign.switchSeal.issuer {
			t.Fatal("test needs observations of the same record from two distinct issuers")
		}
		t.Run("foreign", func(t *testing.T) {
			private.settlementProbe.syncFile = func(*os.File) error {
				t.Fatal("foreign handoff observation reached file sync")
				return nil
			}
			if no := s.SettleHandoff(foreign); no.FirstError != ReasonStateInvalid || no.check != nil {
				t.Fatal("another callback's observation received a settlement")
			}
		})
		t.Run("missing", func(t *testing.T) {
			private.settlementProbe.syncFile = func(*os.File) error {
				t.Fatal("unsealed handoff observation reached file sync")
				return nil
			}
			missing := got
			missing.switchSeal = nil
			if no := s.SettleHandoff(missing); no.FirstError != ReasonStateInvalid || no.check != nil {
				t.Fatal("observation with no seal received a settlement")
			}
		})
		t.Run("caller-storage", func(t *testing.T) {
			private.settlementProbe = updateSettlementProbe{}
			got.Journal.Revision++
			row := got.Journal.Generations[f.source.Generation]
			row.Receipt.Args = append(row.Receipt.Args, "other argument")
			delete(got.Journal.Generations, f.target.Name)
			requireAuthorHandoffSeal(t, s, got)
		})
	}))
}

func TestUpdateAuthorOldSealDoesNotReturn(t *testing.T) {
	f := newUpdateSwitchFixture(t)
	managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
		before := f.ready(t, s, false)
		saved := requireAuthorHandoffSeal(t, s, before)
		const savedName = "previous-journal.json"
		private.switchProbe.rename = func(dir *os.Root, pending, name string) error {
			if err := dir.Rename(name, savedName); err != nil {
				return err
			}
			return dir.Rename(pending, name)
		}
		intent := f.apply(s, false, before, nil)
		requireSwitchOutcome(t, intent, UpdateSwitchReplaced)
		requireAuthorHandoffSeal(t, s, intent.After)
		managedTestOK(t, os.Rename(filepath.Join(filepath.Dir(f.journal), savedName), f.journal))
		restored := f.ready(t, s, false)
		if restored.handoffRecord != before.handoffRecord || saved.issuer != before.switchSeal.issuer {
			t.Fatal("fixture did not restore the original inode and bytes under the original issuer")
		}
		if _, ok := before.SettledHandoff(saved); ok {
			t.Fatal("restoring the actual old inode revived its old seal")
		}
	}))
}

func authorHoldNames() []string {
	return append([]string{installationMarker, ".owner.lock", "run/operation.lock"}, sessionFenceTestNames()...)
}

func TestUpdateAuthorCurrentSealChecksBothSidesOfLiveRead(t *testing.T) {
	for _, failAt := range []int{1, 2} {
		name := "before"
		if failAt == 2 {
			name = "after"
		}
		t.Run(name, func(t *testing.T) {
			f := newUpdateSwitchFixture(t)
			pair := f.pair
			lost := errors.New("one-time live hold refusal")
			armed, checks := false, 0
			f.pair = updatePairTestAdapter{pair, func(ctx context.Context, root string) error {
				if armed {
					checks++
					if checks == failAt {
						return lost
					}
				}
				return pair.RevalidatePair(ctx, root)
			}}
			err := f.run(t, func(s UpdateSession, _ *updateSession) {
				before := f.ready(t, s, false)
				requireAuthorHandoffSeal(t, s, before)
				intent := f.apply(s, false, before, nil)
				requireSwitchOutcome(t, intent, UpdateSwitchReplaced)
				current := requireAuthorHandoffSeal(t, s, intent.After)
				check := current.check
				var checked error
				current.check = func() error {
					checked = check()
					return checked
				}
				armed = true
				_, ok := intent.After.SettledHandoff(current)
				armed = false
				// The entry check returns the refusal directly. The exit
				// check joins it with the independent named-file read.
				if ok || checks != failAt || !errors.Is(checked, lost) || (checked == lost) != (failAt == 1) {
					t.Fatalf("live seal accepted=%t after %d hold checks, expected refusal at check %d", ok, checks, failAt)
				}
			})
			if err != lost {
				t.Fatalf("live hold refusal did not survive callback completion: %v", err)
			}
		})
	}
}

func TestUpdateAuthorCurrentSealScope(t *testing.T) {
	rows := append([]string{"exchanged", "closed", "closed-with-live-fences", "pair-unproved", "busy"}, authorHoldNames()...)
	for _, row := range rows {
		t.Run(row, func(t *testing.T) {
			f := newUpdateSwitchFixture(t)
			var escaped UpdateSession
			var observation UpdateObservation
			var seal UpdateHandoffSettlement
			err := f.run(t, func(s UpdateSession, private *updateSession) {
				first := f.ready(t, s, false)
				requireAuthorHandoffSeal(t, s, first)
				intent := f.apply(s, false, first, nil)
				requireSwitchOutcome(t, intent, UpdateSwitchReplaced)
				observation = intent.After
				seal = requireAuthorHandoffSeal(t, s, observation)
				switch row {
				case "closed":
					escaped = s
					return
				case "closed-with-live-fences":
					private.closed.Store(true)
					defer private.closed.Store(false)
				case "busy":
					private.mu.Lock()
					defer private.mu.Unlock()
				case "exchanged":
					defer changeUpdateHostName(t, f.journal, true)()
				case "pair-unproved":
					f.pair.MarkPublicationUnproved()
				default:
					defer changeUpdateHostName(t, filepath.Join(f.root, row), true)()
				}
				if _, ok := observation.SettledHandoff(seal); ok {
					t.Fatal("live seal was consumed after its disk or session guard changed")
				}
			})
			switch row {
			case "closed":
				managedTestOK(t, err)
				if _, ok := observation.SettledHandoff(seal); ok {
					t.Fatal("current seal escaped a writer callback")
				}
				if rejected := escaped.SettleHandoff(observation); rejected.FirstError != ReasonInstallationInvalid || rejected.check != nil {
					t.Fatal("escaped handoff capability settled a file")
				}
			case "busy", "closed-with-live-fences", "exchanged", "pair-unproved":
				managedTestOK(t, err)
			default:
				if err == nil {
					t.Fatal("callback lost the first hold failure after the live check")
				}
			}
		})
	}
}

func newAuthorTrustFixture(t *testing.T) updateSwitchFixture {
	t.Helper()
	installationHoldUser(t)
	t.Setenv("WITSELF_HOME", t.TempDir())
	root, _, _, _ := updateReadFixture(t)
	marker, pair := updateSessionHolds(t, root)
	return updateSwitchFixture{
		root: root, journal: filepath.Join(root, "payload", "handoff.json"),
		trust: filepath.Join(root, "trust", "trust-state.json"), marker: marker, pair: pair,
	}
}

func TestUpdateAuthorSettlesExactTrustObservation(t *testing.T) {
	f := newAuthorTrustFixture(t)
	original := noncanonicalUpdateHostRecord(t, f.trust)
	pending := filepath.Join(filepath.Dir(f.trust), ".trust-state.json.pending")
	managedTestWrite(t, pending, "existing pending trust")
	before := installationSnapshot(t, f.root)
	managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
		o := f.ready(t, s, false)
		if o.trustRecord.bytes != string(original) {
			t.Fatal("fixture lost the noncanonical trust bytes")
		}
		o.Trust.RootSequence++
		o.Trust.RootHistory[0] = "edited caller history"
		delete(o.Trust.Releases, "stable")
		fileSyncs, parentSyncs, rereads := 0, 0, 0
		originalInfo := managedTestStat(t, f.trust)
		private.settlementProbe.syncFile = func(file *os.File) error {
			fileSyncs++
			got, err := file.Stat()
			managedTestOK(t, err)
			if !os.SameFile(got, originalInfo) {
				t.Fatal("command trust entry did not sync the observed trust inode")
			}
			return file.Sync()
		}
		private.settlementProbe.syncParent = func(target *managedRecordTarget, stages *UpdatePublicationStages, probe *managedPublicationProbe) error {
			parentSyncs++
			if target.name != "trust-state.json" || target.relative != "trust" {
				t.Fatal("command trust entry chose an unexpected target")
			}
			return target.syncDirectory(stages, probe)
		}
		private.settlementProbe.at = func(point managedPublicationPoint) error {
			if point == managedDirectorySynced {
				rereads++
			}
			return nil
		}
		managedTestOK(t, s.SettleTrust(o))
		if fileSyncs != 1 || parentSyncs != 1 || rereads != 1 {
			t.Fatalf("trust settlement reached %d file syncs, %d parent syncs, and %d final rereads", fileSyncs, parentSyncs, rereads)
		}
		if private.settledHandoff != nil || f.pair.PublicationAttempted() || f.pair.PublicationUnproved() {
			t.Fatal("trust settlement initialized handoff authority or marked an attempt")
		}
		current := f.ready(t, s, false)
		if current.trustRecord != o.trustRecord || current.handoffRecord != o.handoffRecord {
			t.Fatal("trust settlement changed the observation's disk records")
		}
	}))
	requireUnchangedInstallation(t, f.root, before)
}

func TestUpdateAuthorRefusesChangedTrustObservation(t *testing.T) {
	for _, row := range []string{"inode", "bytes"} {
		t.Run(row, func(t *testing.T) {
			f := newAuthorTrustFixture(t)
			managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
				o := f.ready(t, s, false)
				if row == "inode" {
					defer changeUpdateHostName(t, f.trust, true)()
				} else {
					managedTestWrite(t, f.trust, o.trustRecord.bytes+"\n")
				}
				current := f.ready(t, s, false)
				if current.handoffRecord != o.handoffRecord || current.trustRecord == o.trustRecord ||
					(current.trustRecord.identity != o.trustRecord.identity) != (row == "inode") ||
					(current.trustRecord.bytes == o.trustRecord.bytes) != (row == "inode") {
					t.Fatal("fixture did not isolate only the named trust change")
				}
				private.settlementProbe.syncFile = func(*os.File) error {
					t.Fatal("command trust settlement synced an unobserved file")
					return nil
				}
				if err := s.SettleTrust(o); err != ReasonStateIO {
					t.Fatalf("trust settlement returned %v for the changed record", err)
				}
			}))
		})
	}
}

func TestUpdateAuthorTrustSettlementScope(t *testing.T) {
	for _, row := range []string{"missing-issuer", "foreign-issuer", "busy", "closed", "failed", "blocked", "unproved"} {
		t.Run(row, func(t *testing.T) {
			f := newAuthorTrustFixture(t)
			var foreign, current UpdateObservation
			var escaped UpdateSession
			if row == "foreign-issuer" {
				managedTestOK(t, f.run(t, func(s UpdateSession, _ *updateSession) {
					foreign = f.ready(t, s, false)
				}))
			}
			failed := errors.New("previous command hold failure")
			err := f.run(t, func(s UpdateSession, private *updateSession) {
				current = f.ready(t, s, false)
				private.settlementProbe.syncFile = func(*os.File) error {
					t.Fatal("unusable trust capability reached file sync")
					return nil
				}
				want := error(ReasonInstallationInvalid)
				switch row {
				case "missing-issuer":
					current.switchSeal = nil
					want = ReasonStateInvalid
				case "foreign-issuer":
					if current.trustRecord != foreign.trustRecord || current.switchSeal.issuer == foreign.switchSeal.issuer {
						t.Fatal("foreign observation did not come from another real callback of the same file")
					}
					current, want = foreign, ReasonStateInvalid
				case "busy":
					private.mu.Lock()
					defer private.mu.Unlock()
				case "closed":
					escaped = s
					return
				case "failed":
					private.failed = failed
					want = failed
				case "blocked":
					private.switchBlocked.Store(true)
				case "unproved":
					f.pair.MarkPublicationUnproved()
				}
				if got := s.SettleTrust(current); got != want {
					t.Fatalf("unusable command trust settlement returned %v, want %v", got, want)
				}
			})
			if row == "failed" {
				if err != failed {
					t.Fatalf("command callback did not preserve its earlier failure: %v", err)
				}
			} else {
				managedTestOK(t, err)
			}
			if row == "closed" {
				if got := escaped.SettleTrust(current); got != ReasonInstallationInvalid {
					t.Fatalf("escaped command trust settlement returned %v", got)
				}
			}
		})
	}
}

func TestUpdateAuthorTrustRefusesAfterAttempt(t *testing.T) {
	f := newUpdateSwitchFixture(t)
	managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
		before := f.ready(t, s, false)
		requireAuthorHandoffSeal(t, s, before)
		intent := f.apply(s, false, before, nil)
		requireSwitchOutcome(t, intent, UpdateSwitchReplaced)
		requireAuthorHandoffSeal(t, s, intent.After)
		if !f.pair.PublicationAttempted() || f.pair.PublicationUnproved() {
			t.Fatal("trust settlement fixture needs a proved attempt")
		}
		private.settlementProbe.syncFile = func(*os.File) error {
			t.Fatal("command trust settlement synced after a proved attempt")
			return nil
		}
		if err := s.SettleTrust(intent.After); err != ReasonStateInvalid {
			t.Fatalf("trust settlement returned %v after a proved attempt", err)
		}

		called := false
		probe := managedPublicationProbe{at: func(managedPublicationPoint) error {
			called = true
			return nil
		}}
		prior := []byte(intent.After.trustRecord.bytes)
		other := append(append([]byte(nil), prior...), '\n')
		independent := private.settleUpdateRecord(UpdatePublicationTrustState, prior, other, probe)
		if independent.FirstError != ReasonStateInvalid || independent.Stages != (UpdatePublicationStages{}) || called {
			t.Fatal("independent two-image settlement took the command's author exception")
		}
	}))
	managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
		before := f.ready(t, s, false)
		private.settlementProbe.syncFile = func(*os.File) error {
			t.Fatal("a later callback synced trust on the already attempted pair")
			return nil
		}
		if err := s.SettleTrust(before); err != ReasonStateInvalid {
			t.Fatalf("later command trust settlement returned %v on the attempted pair", err)
		}
	}))

	t.Run("starting-host", func(t *testing.T) {
		installationHoldUser(t)
		t.Setenv("WITSELF_HOME", t.TempDir())
		root, _, _, _ := updateReadFixture(t)
		host, pair := updateHostFixture(t, root)
		pair.MarkPublicationAttempted()
		synced := false
		probe := updateSettlementProbe{syncFile: func(file *os.File) error {
			synced = true
			return file.Sync()
		}}
		err := withUpdateHost(t.Context(), host, pair, root, testInstallationID,
			func(_ UpdateObservation, _ func(HandoffJournal) error, settle func(UpdatePublicationRecord) UpdatePublicationEvidence) error {
				evidence := settle(UpdatePublicationTrustState)
				if evidence.FirstError != ReasonStateInvalid || evidence.Stages != (UpdatePublicationStages{}) || synced {
					t.Fatal("starting host took the command's author exception")
				}
				return nil
			}, probe)
		if err != ReasonStateInvalid {
			t.Fatalf("starting host did not keep its settlement refusal: %v", err)
		}
	})
}

func TestUpdateAuthorTrustSettlementCuts(t *testing.T) {
	for _, row := range []string{"file-sync", "parent-sync", "final-reread"} {
		t.Run(row, func(t *testing.T) {
			f := newAuthorTrustFixture(t)
			managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
				o := f.ready(t, s, false)
				fileSyncs, parentSyncs, afterParent := 0, 0, 0
				private.settlementProbe.syncFile = func(file *os.File) error {
					fileSyncs++
					if row == "file-sync" {
						managedTestOK(t, file.Close())
					}
					return file.Sync()
				}
				private.settlementProbe.syncParent = func(target *managedRecordTarget, stages *UpdatePublicationStages, probe *managedPublicationProbe) error {
					parentSyncs++
					if row == "parent-sync" {
						dir, err := target.dir.Open(".")
						managedTestOK(t, err)
						stages.ParentOpened = true
						managedTestOK(t, probe.revalidateHolds())
						managedTestOK(t, dir.Close())
						if dir.Sync() != nil {
							return ReasonStateIO
						}
					}
					return target.syncDirectory(stages, probe)
				}
				var restore func()
				defer func() {
					if restore != nil {
						restore()
					}
				}()
				private.settlementProbe.at = func(point managedPublicationPoint) error {
					if point == managedDirectorySynced {
						afterParent++
						restore = changeUpdateHostName(t, f.trust, true)
					}
					return nil
				}
				err := s.SettleTrust(o)
				wantParent, wantAfter := 1, 0
				if row == "file-sync" {
					wantParent = 0
				}
				if row == "final-reread" {
					wantAfter = 1
				}
				if err != ReasonStateIO || fileSyncs != 1 || parentSyncs != wantParent || afterParent != wantAfter {
					t.Fatalf("cut returned %v after sync calls %d/%d and %d final rereads", err, fileSyncs, parentSyncs, afterParent)
				}
				if private.settledHandoff != nil || f.pair.PublicationAttempted() {
					t.Fatal("failed trust settlement established handoff authority or authorship")
				}
			}))
		})
	}
}

func TestUpdateAuthorTrustSettlementChecksHolds(t *testing.T) {
	for _, phase := range []struct {
		name                    string
		point                   managedPublicationPoint
		fileSyncs, parentSynced int
	}{
		{"before-file-sync", managedSettlementBeforeFileSync, 0, 0},
		{"before-parent-sync", managedDirectoryOpened, 1, 0},
		{"final", managedDirectorySynced, 1, 1},
	} {
		for _, hold := range append(authorHoldNames(), "one-time-pair") {
			t.Run(phase.name+"/"+hold, func(t *testing.T) {
				f := newAuthorTrustFixture(t)
				pair := f.pair
				lost := errors.New("operation pair refused settlement once")
				deny, denied := false, false
				healthyAfterLoss := 0
				f.pair = updatePairTestAdapter{pair, func(ctx context.Context, root string) error {
					if deny && !denied {
						denied = true
						return lost
					}
					err := pair.RevalidatePair(ctx, root)
					if denied && err == nil {
						healthyAfterLoss++
					}
					return err
				}}
				var firstErr error
				err := f.run(t, func(s UpdateSession, private *updateSession) {
					o := f.ready(t, s, false)
					pairProbes, fileSyncs, parentSynced := 0, 0, 0
					var restore func()
					defer func() {
						if restore != nil {
							restore()
						}
					}()
					private.settlementProbe.syncFile = func(file *os.File) error {
						fileSyncs++
						return file.Sync()
					}
					private.settlementProbe.syncParent = func(target *managedRecordTarget, stages *UpdatePublicationStages, probe *managedPublicationProbe) error {
						err := target.syncDirectory(stages, probe)
						if stages.ParentSynced {
							parentSynced++
						}
						return err
					}
					private.settlementProbe.at = func(point managedPublicationPoint) error {
						if point == phase.point {
							pairProbes++
							if hold == "one-time-pair" {
								deny = true
							} else {
								restore = changeUpdateHostName(t, filepath.Join(f.root, hold), true)
							}
						}
						return nil
					}
					firstErr = s.SettleTrust(o)
					if pairProbes != 1 || fileSyncs != phase.fileSyncs || parentSynced != phase.parentSynced {
						t.Fatalf("trust crossed the lost hold: probes %d, file syncs %d, parent syncs %d", pairProbes, fileSyncs, parentSynced)
					}
					if firstErr == nil || hold == "one-time-pair" && (!denied || firstErr != lost) || private.failed != firstErr {
						t.Fatalf("trust did not retain the first hold refusal: returned %v, saved %v", firstErr, private.failed)
					}
					if restore != nil {
						restore()
						restore = nil
					}
					if hold == "one-time-pair" {
						if phase.name != "final" && healthyAfterLoss != 1 {
							t.Fatalf("final validation did not check the healthy hold after a one-time refusal: %d checks", healthyAfterLoss)
						}
						// The injected failure is gone. Consult the underlying
						// holds directly before demanding the sticky refusal.
						managedTestOK(t, private.check(t.Context()))
					}
					if again := s.SettleTrust(o); again != firstErr {
						t.Fatalf("trust ignored the first hold refusal on retry: %v", again)
					}
					if again := s.SettleHandoff(o); again.FirstError != firstErr {
						t.Fatalf("handoff ignored the first hold refusal on retry: %v", again.FirstError)
					}
					if fileSyncs != phase.fileSyncs || parentSynced != phase.parentSynced {
						t.Fatal("settlement retried an effect after the first hold refusal")
					}
				})
				if err != firstErr {
					t.Fatalf("callback returned %v, want its first settlement hold refusal %v", err, firstErr)
				}
			})
		}
	}
}

func TestUpdateAuthorTrustAdvanceRefusal(t *testing.T) {
	f := newAuthorTrustFixture(t)
	managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
		before := f.ready(t, s, false)
		requireAuthorHandoffSeal(t, s, before)
		managedTestOK(t, private.use(func() error {
			return private.advanceStageTrust(before, Generation{Trust: cloneState(before.Trust)})
		}))
		rejected := cloneState(before.Trust)
		rejected.RootHistory = nil
		err := private.use(func() error {
			return private.advanceStageTrust(before, Generation{Trust: rejected})
		})
		if err != ReasonReplay || f.pair.PublicationAttempted() || f.pair.PublicationUnproved() {
			t.Fatalf("unmodified trust or a replay rejection marked publication: %v", err)
		}
		requireAuthorRetainedHandoff(t, private, before.handoffRecord)
		requireAuthorHandoffSeal(t, s, before)
	}))
}

func TestUpdateAuthorFailedTrustAdvanceRevokesHandoff(t *testing.T) {
	for _, row := range []string{"obstructed-pending", "before-target-attempt"} {
		t.Run(row, func(t *testing.T) {
			stage, f := newAuthorStageAndSwitchFixture(t)
			pair := f.pair
			var restore func()
			var armed bool
			checks := 0
			if row == "before-target-attempt" {
				f.pair = updatePairTestAdapter{pair, func(ctx context.Context, root string) error {
					if armed && pair.PublicationAttempted() {
						checks++
						if checks == 1 {
							restore = changeUpdateHostName(t, f.trust, true)
						}
						if checks == 2 {
							restore()
							restore = nil
						}
					}
					return pair.RevalidatePair(ctx, root)
				}}
			}
			var exactTrust, exactHandoff updateObservedRecord
			managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
				before := f.ready(t, s, false)
				exactTrust, exactHandoff = before.trustRecord, before.handoffRecord
				requireAuthorHandoffSeal(t, s, before)
				pending := filepath.Join(filepath.Dir(f.trust), ".trust-state.json.pending")
				if row == "obstructed-pending" {
					managedTestOK(t, os.Mkdir(pending, 0700))
				}
				defer func() {
					if restore != nil {
						restore()
					}
				}()
				armed = true
				err := private.use(func() error {
					return private.advanceStageTrust(before, stage.next)
				})
				armed = false
				want := ReasonStateIO
				if row == "before-target-attempt" {
					want = ReasonStateInvalid
				}
				if err != want || !pair.PublicationAttempted() {
					t.Fatalf("changed trust did not fail after an attempt: %v", err)
				}
				if row == "before-target-attempt" && checks != 2 {
					t.Fatalf("trust prior exchange did not cross only attempt entry and exit, got %d checks", checks)
				}
				if private.settledHandoff != nil {
					t.Fatal("a failed trust publication retained the handoff image")
				}
				if !private.switchBlocked.Load() {
					t.Fatal("a failed trust publication left the session writable")
				}
				if !pair.PublicationUnproved() {
					t.Fatal("an attempted trust failure left the operation pair proved")
				}
				read := f.ready(t, s, false)
				if read.trustRecord != exactTrust || read.handoffRecord != exactHandoff {
					t.Fatal("failed trust publication changed the original records")
				}
				if got := s.SettleTrust(read); got == nil {
					t.Fatal("failed trust publication permitted command trust settlement")
				}
				if got := s.SettleHandoff(read); got.FirstError == nil || got.check != nil {
					t.Fatal("failed trust publication permitted command handoff settlement")
				}
			}))
			managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
				before := f.ready(t, s, false)
				called := false
				result, _ := private.publishHandoff(before, nil, nil, func(UpdateObservation) (string, string, error) {
					called = true
					journal := before.Journal
					journal.Revision++
					image, err := HandoffCanonical(journal)
					return image, "", err
				}, nil)
				if called || result.Outcome != UpdateSwitchUnproved || result.Publication.Attempt != 0 {
					t.Fatal("a later callback authored under the publication-unproved pair")
				}
			}))

			stage.resetHolds(t)
			managedTestOK(t, WithUpdateSession(t.Context(), stage.marker, stage.pair, stage.marker.ID(), func(s UpdateSession, _ TrustState) error {
				before := stagePublishObservation(t, s)
				if before.trustRecord != exactTrust || before.handoffRecord != exactHandoff {
					t.Fatal("independent holder did not see the surviving exact records")
				}
				managedTestOK(t, s.SettleTrust(before))
				requireAuthorHandoffSeal(t, s, before)
				return nil
			}))
		})
	}
}

func TestUpdateAuthorTrustSettlementFirstError(t *testing.T) {
	for _, row := range []string{"entry", "sync-error-before-lost-hold"} {
		t.Run(row, func(t *testing.T) {
			f := newAuthorTrustFixture(t)
			pair := f.pair
			lost := errors.New("one-time trust hold refusal")
			armed, denied := false, false
			f.pair = updatePairTestAdapter{pair, func(ctx context.Context, root string) error {
				if armed && !denied {
					denied = true
					return lost
				}
				return pair.RevalidatePair(ctx, root)
			}}
			err := f.run(t, func(s UpdateSession, private *updateSession) {
				o := f.ready(t, s, false)
				opened, synced := 0, 0
				private.settlementProbe.at = func(point managedPublicationPoint) error {
					if point == managedSettlementBeforeFileSync {
						opened++
					}
					return nil
				}
				private.settlementProbe.syncFile = func(file *os.File) error {
					synced++
					managedTestOK(t, file.Close())
					armed = true
					return file.Sync()
				}
				if row == "entry" {
					armed = true
					if got := s.SettleTrust(o); got != lost || opened != 0 || synced != 0 {
						t.Fatalf("trust settlement crossed its entry check: error %v, opens %d, syncs %d", got, opened, synced)
					}
				} else if got := s.SettleTrust(o); got != ReasonStateIO || opened != 1 || synced != 1 {
					t.Fatalf("the final hold check replaced the first sync error: %v", got)
				}
				if !denied || private.failed != lost {
					t.Fatal("the trust session forgot its first hold refusal")
				}
			})
			if err != lost {
				t.Fatalf("callback returned %v, want its first hold error", err)
			}
		})
	}
}

type authorPublication func(func() error) (UpdateSwitchResult, error)

type authorPublicationFixture struct {
	root   string
	marker *InstallationHold
	pair   UpdateOperationPair
	ready  func(UpdateSession, *updateSession) (UpdateObservation, authorPublication)
}

func newAuthorPublicationFixture(t *testing.T, step string) authorPublicationFixture {
	t.Helper()
	if step == "S" {
		f := newStageCutFixture(t)
		return authorPublicationFixture{root: f.input.root, marker: f.marker, pair: f.pair,
			ready: func(s UpdateSession, private *updateSession) (UpdateObservation, authorPublication) {
				authorRequireSettlement(t, s, stagePublishObservation(t, s))
				g := f.stageForPublication(t, s)
				before := stagePublishObservation(t, s)
				return before, func(check func() error) (UpdateSwitchResult, error) {
					authorProbeRenameReady(private, check)
					return s.PublishStage(before, stagePublishAnchor(g, before), f.request.ReadMembers)
				}
			},
		}
	}

	f := newUpdateSwitchFixture(t)
	return authorPublicationFixture{root: f.root, marker: f.marker, pair: f.pair,
		ready: func(s UpdateSession, private *updateSession) (UpdateObservation, authorPublication) {
			before := f.ready(t, s, false)
			authorRequireSettlement(t, s, before)
			if step == "C" || step == "X" {
				intent := f.apply(s, false, before, nil)
				requireSwitchOutcome(t, intent, UpdateSwitchReplaced)
				before = intent.After
			}
			return before, func(check func() error) (UpdateSwitchResult, error) {
				if step == "X" {
					authorProbeRenameReady(private, check)
					result, readErr := f.fault(t, s, before)
					if readErr != nil {
						t.Fatalf("bound fault did not preserve the nil independent reading error: %v", readErr)
					}
					return result, result.Publication.FirstError
				}
				if check == nil {
					check = switchTestAccept
				}
				result := f.applyChecks(s, step == "C", before, switchTestAccept, check)
				return result, result.Publication.FirstError
			}
		},
	}
}

func authorProbeRenameReady(private *updateSession, check func() error) {
	if check != nil {
		private.switchProbe.at = func(point managedPublicationPoint) error {
			if point == managedRenameReady {
				return check()
			}
			return nil
		}
	}
}

func (f authorPublicationFixture) run(t *testing.T, work func(UpdateSession, *updateSession)) error {
	t.Helper()
	return WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, state TrustState) error {
		work(s, state.(*updateSession))
		return nil
	})
}

func (f authorPublicationFixture) reacquire(t *testing.T) authorPublicationFixture {
	t.Helper()
	managedTestOK(t, f.pair.(*localcell.UpdateHold).Close())
	managedTestOK(t, f.marker.Close())
	cell, err := localcell.New(localcell.Config{Root: f.root})
	managedTestOK(t, err)
	f.marker, err = HoldInstallation(t.Context(), f.root)
	managedTestOK(t, err)
	pair, err := cell.HoldUpdate(t.Context())
	managedTestOK(t, err)
	f.pair = pair
	t.Cleanup(func() {
		managedTestOK(t, pair.Close())
		managedTestOK(t, f.marker.Close())
	})
	return f
}

func authorRequireSettlement(t *testing.T, s UpdateSession, o UpdateObservation) {
	t.Helper()
	evidence := s.SettleHandoff(o)
	if evidence.FirstError != nil || evidence.record != o.handoffRecord ||
		evidence.Stages != (UpdatePublicationStages{FileSynced: true, ParentOpened: true, ParentSynced: true, Reopened: true}) {
		t.Fatalf("settlement did not certify the exact observed file: error %v, stages %+v", evidence.FirstError, evidence.Stages)
	}
	journal, ok := o.SettledHandoff(evidence)
	if !ok || !reflect.DeepEqual(journal, o.Journal) {
		t.Fatal("the certified journal could not be consumed")
	}
}

func authorRequireNoSettlement(t *testing.T, s UpdateSession, o UpdateObservation) {
	t.Helper()
	evidence := s.SettleHandoff(o)
	if evidence.FirstError == nil || evidence.check != nil || evidence.Stages != (UpdatePublicationStages{}) {
		t.Fatal("refused settlement obtained a seal or reached a file effect")
	}
}

func authorPublishRevision(o UpdateObservation) (string, string, error) {
	next := o.Journal
	next.Revision++
	raw, err := HandoffCanonical(next)
	return raw, "", err
}

func authorRequireNoRetry(t *testing.T, private *updateSession, before UpdateObservation, provedOld bool) {
	t.Helper()
	calls := 0
	private.switchProbe = managedPublicationProbe{at: func(managedPublicationPoint) error { calls++; return nil }}
	again, err := private.publishHandoff(before, nil, nil, authorPublishRevision, nil)
	want, why := UpdateSwitchUnproved, ReasonInstallationInvalid
	if provedOld {
		want, why = UpdateSwitchNotReplaced, ReasonHandoffTransition
	}
	if again.Outcome != want || again.Publication.FirstError != why || err != nil || again.Publication.Attempt != 0 || calls != 0 {
		t.Fatalf("later author reached publication or got the wrong answer: outcome %d, first error %v, later error %v, attempted %t, calls %d",
			again.Outcome, again.Publication.FirstError, err, again.Publication.Attempt != 0, calls)
	}
}

func TestUpdateAuthorUntouchedPendingFailures(t *testing.T) {
	refused := errors.New("final rename check refused")
	for _, step := range []string{"S", "I", "C", "X"} {
		for _, row := range []struct {
			name                  string
			partial, full, synced bool
			closed                bool
			wantErr               error
		}{
			{"short-write", true, false, false, false, ReasonStateIO},
			{"no-room", false, false, false, false, ReasonStateIO},
			{"file-sync", false, true, false, false, ReasonStateIO},
			{"close", false, true, true, false, ReasonStateIO},
			{"final-check", false, true, true, true, refused},
		} {
			t.Run(step+"/"+row.name, func(t *testing.T) {
				f := newAuthorPublicationFixture(t, step)
				var surviving updateObservedRecord
				managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
					before, publish := f.ready(s, private)
					var original UpdateHandoffSettlement
					if step == "X" {
						original = requireAuthorHandoffSeal(t, s, before)
					}
					var source *os.File
					var check func() error
					calls := 0
					switch row.name {
					case "short-write":
						private.switchProbe.write = func(file *os.File, raw []byte) (int, error) {
							calls++
							return file.Write(raw[:1])
						}
					case "no-room":
						private.switchProbe.write = func(*os.File, []byte) (int, error) {
							calls++
							return 0, unix.ENOSPC
						}
					case "file-sync", "close":
						private.switchProbe.write = func(file *os.File, raw []byte) (int, error) {
							source = file
							return file.Write(raw)
						}
						failAt := managedWritten
						if row.name == "close" {
							failAt = managedSourceSynced
						}
						private.switchProbe.at = func(point managedPublicationPoint) error {
							if point == failAt {
								calls++
								managedTestOK(t, source.Close())
							}
							return nil
						}
					case "final-check":
						check = func() error { calls++; return refused }
					}
					result, err := publish(check)
					stages := UpdatePublicationStages{Attempted: true, PartialWrite: row.partial, FullWrite: row.full,
						FileSynced: row.synced, Closed: row.closed, Reopened: true, Check: UpdatePublicationOld}
					e := result.Publication
					if calls != 1 || err != row.wantErr || e.FirstError != row.wantErr || e.Attempt == 0 || !e.Holds || e.Stages != stages {
						t.Fatalf("pending failure evidence = %+v, error %v, calls %d", e.Stages, err, calls)
					}
					requireSwitchOutcome(t, result, UpdateSwitchNotReplaced)
					if !reflect.DeepEqual(result.Before, before) || !reflect.DeepEqual(result.After, before) || f.pair.PublicationUnproved() ||
						!f.pair.PublicationAttempted() || private.switchBlocked.Load() {
						t.Fatal("untouched target lost the exact prior observation or was blocked")
					}
					surviving = before.handoffRecord
					authorRequireNoRetry(t, private, result.After, true)
					if step == "X" {
						if _, ok := before.SettledHandoff(original); !ok {
							t.Fatal("a proved untouched X failure invalidated the original I seal")
						}
					}
					authorRequireSettlement(t, s, result.After)
				}))
				managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
					current := stagePublishObservation(t, s)
					if current.handoffRecord != surviving {
						t.Fatal("next callback could not observe the exact surviving target")
					}
					authorRequireNoSettlement(t, s, current)
					authorRequireNoRetry(t, private, current, true)
				}))
			})
		}
	}
}

func TestUpdateAuthorRenameUncertainty(t *testing.T) {
	for _, step := range []string{"S", "I", "C", "X"} {
		for _, row := range []struct {
			name           string
			moved, claimed bool
			check          UpdatePublicationCheck
		}{
			{"old-with-error", false, false, UpdatePublicationOld},
			{"new-with-error", true, false, UpdatePublicationNew},
			{"old-with-success", false, true, UpdatePublicationOld},
		} {
			t.Run(step+"/"+row.name, func(t *testing.T) {
				f := newAuthorPublicationFixture(t, step)
				var surviving updateObservedRecord
				managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
					before, publish := f.ready(s, private)
					calls := 0
					private.switchProbe.rename = func(dir *os.Root, old, next string) error {
						calls++
						if row.moved {
							managedTestOK(t, dir.Rename(old, next))
						}
						if row.claimed {
							return nil
						}
						return unix.EIO
					}
					result, err := publish(nil)
					e := result.Publication
					stages := UpdatePublicationStages{Attempted: true, FullWrite: true, FileSynced: true, Closed: true,
						RenameTried: true, Renamed: row.claimed, Reopened: !row.moved && !row.claimed, Check: row.check}
					if err != ReasonStateIO || e.FirstError != ReasonStateIO || !e.Holds || e.Attempt == 0 || e.Stages != stages || calls != 1 {
						t.Fatalf("uncertain rename evidence = %+v, error %v, calls %d", e.Stages, err, calls)
					}
					requireSwitchOutcome(t, result, UpdateSwitchUnproved)
					if !private.switchBlocked.Load() {
						t.Fatal("uncertain rename did not block the original callback")
					}
					if private.settledHandoff != nil {
						t.Fatal("uncertain rename retained a handoff image")
					}
					if !f.pair.PublicationUnproved() {
						t.Fatal("uncertain rename did not mark the pair unproved")
					}
					current := stagePublishObservation(t, s)
					surviving = current.handoffRecord
					if !reflect.DeepEqual(result.After, current) || !reflect.DeepEqual(result.Before, before) {
						t.Fatal("the uncertain result lost an independent complete observation")
					}
					if row.moved {
						if surviving.identity != e.PublishedIdentity || sha256.Sum256([]byte(surviving.bytes)) != e.Next {
							t.Fatal("the independently readable target is not the attempted new file")
						}
					} else if !reflect.DeepEqual(current, before) {
						t.Fatal("the independently readable target is not the exact old file")
					}
					authorRequireNoSettlement(t, s, current)
					authorRequireNoSettlement(t, s, current)
					authorRequireNoRetry(t, private, current, false)
				}))
				managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
					current := stagePublishObservation(t, s)
					if !f.pair.PublicationUnproved() || current.handoffRecord != surviving {
						t.Fatal("next callback lost the unproved pair or the independently readable file")
					}
					authorRequireNoSettlement(t, s, current)
					authorRequireNoRetry(t, private, current, false)
				}))
				f = f.reacquire(t)
				managedTestOK(t, f.run(t, func(s UpdateSession, _ *updateSession) {
					current := stagePublishObservation(t, s)
					if current.handoffRecord != surviving {
						t.Fatal("independent holder did not see the exact surviving file")
					}
					authorRequireSettlement(t, s, current)
				}))
			})
		}
	}
}

func TestUpdateAuthorFaultEarlyPublication(t *testing.T) {
	f := newAuthorPublicationFixture(t, "X")
	pair := f.pair
	armed, checks := false, 0
	var restore func()
	f.pair = updatePairTestAdapter{pair, func(ctx context.Context, root string) error {
		if armed {
			checks++
			switch checks {
			case 3:
				// Exchange only the old inode between the prior read and the writer's open.
				restore = changeUpdateHostName(t, filepath.Join(root, "payload", "handoff.json"), true)
			case 4:
				// Restore the old inode before the independent readback.
				restore()
				restore = nil
			}
		}
		return pair.RevalidatePair(ctx, root)
	}}
	defer func() {
		if restore != nil {
			restore()
		}
	}()
	managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
		before, fault := f.ready(s, private)
		seal := requireAuthorHandoffSeal(t, s, before)
		writes := 0
		private.switchProbe.at = func(managedPublicationPoint) error { writes++; return nil }
		armed = true
		result, err := fault(nil)
		armed = false
		evidence := result.Publication
		if checks != 6 || writes != 0 || evidence.Attempt == 0 || evidence.Stages != (UpdatePublicationStages{}) ||
			evidence.FirstError != ReasonStateInvalid || err != ReasonStateInvalid || !evidence.Holds {
			t.Fatal("early fault did not record a spent attempt before the first publisher stage")
		}
		requireSwitchOutcome(t, result, UpdateSwitchNotReplaced)
		if !reflect.DeepEqual(result.Before, before) || !reflect.DeepEqual(result.After, before) ||
			!pair.PublicationAttempted() || pair.PublicationUnproved() {
			t.Fatal("early fault did not preserve the exact settled intent and pair evidence")
		}
		if _, ok := before.SettledHandoff(seal); !ok {
			t.Fatal("early fault revoked the original intent seal")
		}
		authorRequireNoRetry(t, private, before, true)
	}))
}

func TestUpdateAuthorCorrectablePreparationAfterTrust(t *testing.T) {
	f := newStageCutFixture(t)
	run := authorPublicationFixture{root: f.input.root, marker: f.marker, pair: f.pair}
	managedTestOK(t, run.run(t, func(s UpdateSession, private *updateSession) {
		original := stagePublishObservation(t, s)
		authorRequireSettlement(t, s, original)
		g := f.stageForPublication(t, s)
		before := stagePublishObservation(t, s)
		if !f.pair.PublicationAttempted() || before.trustRecord == original.trustRecord || before.handoffRecord != original.handoffRecord {
			t.Fatal("fixture did not advance trust alone")
		}
		calls := 0
		private.switchProbe.at = func(point managedPublicationPoint) error {
			if point == managedPendingObserved {
				calls++
			}
			return nil
		}
		refusal, err := s.PublishStage(before, HandoffAnchor{}, f.request.ReadMembers)
		requireStagePublishResult(t, refusal, err, ReasonPayloadIdentity, UpdateSwitchNotReplaced, false)
		if private.handoffPublicationRefused || calls != 0 || f.pair.PublicationUnproved() {
			t.Fatal("preparation refusal spent handoff author rights or reached the publisher")
		}
		result, err := s.PublishStage(before, stagePublishAnchor(g, before), f.request.ReadMembers)
		requireStagePublishResult(t, result, err, nil, UpdateSwitchReplaced, true)
		if calls != 1 {
			t.Fatal("corrected preparation did not use the publisher exactly once")
		}
		authorRequireSettlement(t, s, result.After)
	}))
}

func TestUpdateAuthorPriorExchangeBeforeTargetOpen(t *testing.T) {
	for _, row := range []struct {
		name    string
		restore bool
	}{{"restored", true}, {"different", false}} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateSwitchFixture(t)
			pair := f.pair
			armed, checks := false, 0
			var restore func()
			defer func() {
				if restore != nil {
					restore()
				}
			}()
			f.pair = updatePairTestAdapter{pair, func(ctx context.Context, root string) error {
				if armed {
					checks++
					switch checks {
					case 3:
						if !pair.PublicationAttempted() {
							t.Fatal("exchange arrived before authorship was marked")
						}
						restore = changeUpdateHostName(t, f.journal, true)
					case 4:
						if row.restore {
							restore()
							restore = nil
						}
					}
				}
				return pair.RevalidatePair(ctx, root)
			}}
			managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
				before := f.ready(t, s, false)
				authorRequireSettlement(t, s, before)
				pendingCalls := 0
				private.switchProbe.at = func(managedPublicationPoint) error { pendingCalls++; return nil }
				armed = true
				result := f.apply(s, false, before, nil)
				armed = false
				e := result.Publication
				if checks != 6 || pendingCalls != 0 || e.Attempt == 0 || e.FirstError != ReasonStateInvalid || !e.Holds ||
					e.Stages != (UpdatePublicationStages{}) {
					t.Fatalf("prior exchange lost the attempt before pending open: checks %d, pending calls %d, stages %+v, error %v",
						checks, pendingCalls, e.Stages, e.FirstError)
				}
				if row.restore {
					requireSwitchOutcome(t, result, UpdateSwitchNotReplaced)
					if !reflect.DeepEqual(before, result.After) || private.switchBlocked.Load() ||
						!private.handoffPublicationRefused || pair.PublicationUnproved() {
						t.Fatal("restored target did not spend handoff authorship alone")
					}
					authorRequireNoRetry(t, private, result.After, true)
					authorRequireSettlement(t, s, result.After)
					return
				}
				requireSwitchOutcome(t, result, UpdateSwitchUnproved)
				if before.handoffRecord.bytes != result.After.handoffRecord.bytes ||
					before.handoffRecord.identity == result.After.handoffRecord.identity {
					t.Fatal("the surviving target did not exchange identity alone")
				}
				if private.settledHandoff != nil || !private.switchBlocked.Load() || !pair.PublicationUnproved() {
					t.Fatal("early unresolved attempt did not invalidate the image and mark the pair")
				}
				authorRequireNoSettlement(t, s, result.After)
			}))
		})
	}
}

func TestUpdateAuthorReadbackLostHold(t *testing.T) {
	for _, row := range []struct {
		name  string
		check int
	}{{"before", 2}, {"after", 3}} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateSwitchFixture(t)
			pair := f.pair
			writerErr, readErr := errors.New("writer interrupted"), errors.New("readback hold lost")
			armed, checks := false, 0
			f.pair = updatePairTestAdapter{pair, func(ctx context.Context, root string) error {
				if armed {
					checks++
					if checks == 1 && row.check == 2 {
						// A skipped entry guard must not be hidden by the exit guard.
						managedTestWrite(t, f.trust, "{")
					}
					if checks == row.check {
						return readErr
					}
				}
				return pair.RevalidatePair(ctx, root)
			}}
			managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
				before := f.ready(t, s, false)
				authorRequireSettlement(t, s, before)
				private.switchProbe.at = func(point managedPublicationPoint) error {
					if point == managedReopened {
						armed = true
						return writerErr
					}
					return nil
				}
				result, err := private.publishHandoff(before, nil, nil, authorPublishRevision, nil)
				armed = false
				if row.check == 2 {
					managedTestWrite(t, f.trust, before.trustRecord.bytes)
				}
				if err != readErr || checks != row.check || result.Publication.FirstError != writerErr ||
					!result.Publication.Holds || !result.Publication.Stages.Reopened || result.After.Root != "" {
					t.Fatal("independent hold refusal did not preserve the writer and reading errors separately")
				}
				requireSwitchOutcome(t, result, UpdateSwitchUnproved)
				authorRequireNoSettlement(t, s, stagePublishObservation(t, s))
			}))
		})
	}
}

func TestUpdateAuthorIndependentReadback(t *testing.T) {
	for _, row := range []string{"unreadable", "journal-inode", "journal-bytes", "trust-inode", "trust-bytes", "channel"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateSwitchFixture(t)
			writerErr := errors.New("writer stopped before rename")
			managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
				before := f.ready(t, s, false)
				authorRequireSettlement(t, s, before)
				var restore func()
				defer func() {
					if restore != nil {
						restore()
					}
				}()
				private.switchProbe.at = func(point managedPublicationPoint) error {
					if point != managedRenameReady {
						return nil
					}
					switch row {
					case "unreadable":
						managedTestWrite(t, f.trust, "{")
						restore = func() { managedTestWrite(t, f.trust, before.trustRecord.bytes) }
					case "journal-inode":
						restore = changeUpdateHostName(t, f.journal, true)
					case "journal-bytes":
						managedTestWrite(t, f.journal, before.handoffRecord.bytes+"\n")
					case "trust-inode":
						restore = changeUpdateHostName(t, f.trust, true)
					case "trust-bytes":
						managedTestWrite(t, f.trust, before.trustRecord.bytes+"\n")
					case "channel":
						channel, err := ReadChannelReceipt(f.root)
						managedTestOK(t, err)
						channel.Revision++
						switchWriteJSON(t, f.channel, channel)
					}
					return writerErr
				}
				result, err := private.publishHandoff(before, nil, nil, authorPublishRevision, nil)
				if result.Publication.FirstError != writerErr || !result.Publication.Holds || result.Publication.Stages.RenameTried ||
					result.Publication.Attempt == 0 || (err != nil) != (row == "unreadable") {
					t.Fatal("readback fixture did not isolate the independent observation")
				}
				requireSwitchOutcome(t, result, UpdateSwitchUnproved)
				if row == "unreadable" {
					if result.After.Root != "" {
						t.Fatal("unreadable second observation returned an image")
					}
					return
				}
				after := result.After
				// Mask the one changed member in both representations.
				seal := *after.switchSeal
				after.switchSeal = &seal
				switch row {
				case "journal-inode":
					if after.handoffRecord.identity == before.handoffRecord.identity {
						t.Fatal("journal identity did not change")
					}
					after.switchSeal.handoff.identity, after.handoffRecord.identity = before.handoffRecord.identity, before.handoffRecord.identity
				case "journal-bytes":
					if after.handoffRecord.bytes == before.handoffRecord.bytes {
						t.Fatal("journal bytes did not change")
					}
					after.switchSeal.handoff.bytes, after.handoffRecord.bytes = before.handoffRecord.bytes, before.handoffRecord.bytes
				case "trust-inode":
					if after.trustRecord.identity == before.trustRecord.identity {
						t.Fatal("trust identity did not change")
					}
					after.switchSeal.trust.identity, after.trustRecord.identity = before.trustRecord.identity, before.trustRecord.identity
				case "trust-bytes":
					if after.trustRecord.bytes == before.trustRecord.bytes {
						t.Fatal("trust bytes did not change")
					}
					after.switchSeal.trust.bytes, after.trustRecord.bytes = before.trustRecord.bytes, before.trustRecord.bytes
				case "channel":
					if after.Channel.Revision != before.Channel.Revision+1 {
						t.Fatal("channel revision did not change")
					}
					after.Channel, after.switchSeal.fields = before.Channel, before.switchSeal.fields
				}
				if !reflect.DeepEqual(before, after) {
					t.Fatal("independent reading changed an unrelated observation field")
				}
			}))
		})
	}
	t.Run("equal-with-reading-error", func(t *testing.T) {
		var s updateSession
		result := UpdateSwitchResult{
			Before: UpdateObservation{Root: "same"}, After: UpdateObservation{Root: "same"},
			Publication: UpdateSwitchPublicationEvidence{UpdatePublicationEvidence: UpdatePublicationEvidence{Attempt: 1, Holds: true}},
		}
		if s.classifyHandoffPublication(result, "", ReasonStateIO) != UpdateSwitchUnproved {
			t.Fatal("equal observations masked the independent reading error")
		}
	})
}

func TestUpdateAuthorProvedWriterMismatches(t *testing.T) {
	for _, step := range []string{"I", "X"} {
		for _, row := range []string{"published-inode", "prepared-bytes", "remaining-context"} {
			name := row
			if step == "X" {
				name = step + "/" + row
			}
			t.Run(name, func(t *testing.T) {
				f := newUpdateSwitchFixture(t)
				managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
					before := f.ready(t, s, false)
					authorRequireSettlement(t, s, before)
					if step == "X" {
						intent := f.apply(s, false, before, nil)
						requireSwitchOutcome(t, intent, UpdateSwitchReplaced)
						before = intent.After
					}
					var restore func()
					defer func() {
						if restore != nil {
							restore()
						}
					}()
					private.switchProbe.at = func(point managedPublicationPoint) error {
						if point != managedReopened {
							return nil
						}
						switch row {
						case "published-inode":
							restore = changeUpdateHostName(t, f.journal, true)
						case "prepared-bytes":
							managedTestWrite(t, f.journal, switchNamedBytes(t, f.journal)+"\n")
						case "remaining-context":
							if step == "X" {
								managedTestWrite(t, f.trust, before.trustRecord.bytes+"\n")
							} else {
								channel, err := ReadChannelReceipt(f.root)
								managedTestOK(t, err)
								channel.Revision++
								switchWriteJSON(t, f.channel, channel)
							}
						}
						return nil
					}
					var result UpdateSwitchResult
					if step == "X" {
						var readErr error
						result, readErr = f.fault(t, s, before)
						managedTestOK(t, readErr)
					} else {
						result = f.apply(s, false, before, nil)
					}
					e := result.Publication
					if !completeUpdateReplacement(e.UpdatePublicationEvidence) || result.After.Root == "" {
						t.Fatal("fixture did not preserve full publisher proof and an independent observation")
					}
					observed := result.After.handoffRecord
					if (observed.identity != e.PublishedIdentity) != (row == "published-inode") ||
						(sha256.Sum256([]byte(observed.bytes)) != e.Next) != (row == "prepared-bytes") ||
						(!sameUpdateSwitchContext(before, result.After)) != (row == "remaining-context") {
						t.Fatal("fixture did not isolate the designated independent proof")
					}
					requireSwitchOutcome(t, result, UpdateSwitchUnproved)
					if private.settledHandoff != nil || !private.switchBlocked.Load() || !f.pair.PublicationUnproved() {
						t.Fatal("discrepant independent read retained the image, session, or pair")
					}
					authorRequireNoSettlement(t, s, result.After)
				}))
			})
		}
	}
}

func TestUpdateAuthorCleanupAfterLostHold(t *testing.T) {
	for _, next := range []string{"publisher", "staging"} {
		t.Run(next, func(t *testing.T) {
			f := newStageCutFixture(t)
			run := authorPublicationFixture{root: f.input.root, marker: f.marker, pair: f.pair}
			interrupted, lost := errors.New("writer interrupted after write"), errors.New("cleanup hold refused")
			armed, losses := false, 0
			run.pair = updatePairTestAdapter{f.pair, func(ctx context.Context, root string) error {
				if armed {
					armed = false
					losses++
					return lost
				}
				return f.pair.RevalidatePair(ctx, root)
			}}
			pending := filepath.Join(f.input.root, "payload", ".handoff.json.pending")
			var surviving updateObservedRecord
			err := run.run(t, func(s UpdateSession, private *updateSession) {
				before := stagePublishObservation(t, s)
				authorRequireSettlement(t, s, before)
				private.switchProbe.at = func(point managedPublicationPoint) error {
					if point == managedWritten {
						armed = true
						return interrupted
					}
					return nil
				}
				result, readErr := private.publishHandoff(before, nil, nil, authorPublishRevision, nil)
				e := result.Publication
				if losses != 1 || readErr != nil || e.FirstError != interrupted || e.Holds || e.Attempt == 0 ||
					e.Stages != (UpdatePublicationStages{Attempted: true, FullWrite: true, Reopened: true, Check: UpdatePublicationOld}) ||
					!reflect.DeepEqual(result.Before, result.After) {
					t.Fatal("one-time cleanup refusal did not leave equal independent observations and a lost publisher hold")
				}
				requireSwitchOutcome(t, result, UpdateSwitchUnproved)
				surviving = before.handoffRecord
				authorRequireNoSettlement(t, s, result.After)
			})
			if err != lost {
				t.Fatalf("scope returned %v after cleanup refusal", err)
			}
			leftover := switchNamedBytes(t, pending)
			if leftover == "" || leftover == surviving.bytes {
				t.Fatal("failed attempt did not leave the pending bytes at the cut")
			}
			f.resetHolds(t)
			run.marker, run.pair = f.marker, f.pair
			managedTestOK(t, run.run(t, func(s UpdateSession, private *updateSession) {
				before := stagePublishObservation(t, s)
				if before.handoffRecord != surviving {
					t.Fatal("next holder did not see the exact surviving target")
				}
				authorRequireSettlement(t, s, before)
				managedTestFile(t, pending, leftover, nil)
				if next == "staging" {
					bundle, err := s.ReadUpdateInput(f.setDir, updateInputRoots(t), f.input.clock, f.next.Tag, f.next.OS, f.next.Arch)
					managedTestOK(t, err)
					request := f.request
					request.Verifier = bundle.Verifier
					_, stageErr := s.StageUpdate(request)
					if _, err := os.Lstat(pending); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("next staging run did not remove the pending handoff")
					}
					managedTestOK(t, stageErr)
					if stagePublishObservation(t, s).handoffRecord != surviving {
						t.Fatal("staging cleanup changed the surviving target")
					}
					return
				}
				// The fresh pending inode must be distinct from the retained
				// failed source, even if the new preparation has the same bytes.
				oldPending, err := os.Open(pending)
				managedTestOK(t, err)
				defer func() { managedTestOK(t, oldPending.Close()) }()
				oldInfo, err := oldPending.Stat()
				managedTestOK(t, err)
				result, err := private.publishHandoff(before, nil, nil, authorPublishRevision, nil)
				if _, err := os.Lstat(pending); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("next publisher did not remove the pending handoff")
				}
				managedTestOK(t, err)
				requireSwitchOutcome(t, result, UpdateSwitchReplaced)
				nextBytes, _, err := authorPublishRevision(before)
				managedTestOK(t, err)
				if result.After.handoffRecord.bytes != nextBytes || result.After.handoffRecord.identity != result.Publication.PublishedIdentity ||
					os.SameFile(oldInfo, managedTestStat(t, filepath.Join(f.input.root, "payload", "handoff.json"))) {
					t.Fatal("next publisher did not replace the stale pending file with its exact prepared file")
				}
				authorRequireSettlement(t, s, result.After)
			}))
		})
	}
}

func TestUpdateAuthorReplacementRequiresLiveSession(t *testing.T) {
	for _, row := range []string{"closed", "blocked", "unproved-pair"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateSwitchFixture(t)
			managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
				before := f.ready(t, s, false)
				authorRequireSettlement(t, s, before)
				result := f.apply(s, false, before, nil)
				requireSwitchOutcome(t, result, UpdateSwitchReplaced)
				next := result.After.handoffRecord.bytes
				if private.classifyHandoffPublication(result, next, nil) != UpdateSwitchReplaced {
					t.Fatal("live session refused a complete replacement")
				}
				switch row {
				case "closed":
					private.closed.Store(true)
				case "blocked":
					private.switchBlocked.Store(true)
				case "unproved-pair":
					private.pair.MarkPublicationUnproved()
				}
				if private.classifyHandoffPublication(result, next, nil) != UpdateSwitchUnproved {
					t.Fatal("complete writer proof masked the session's live refusal")
				}
			}))
		})
	}
}
