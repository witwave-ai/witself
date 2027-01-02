package trust

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/probe"
	"golang.org/x/sys/unix"
)

type updateSwitchFixture struct {
	root, journal, trust, channel string
	source                        HandoffPredecessor
	target                        Generation
	binding                       string
	proofBinding                  update.Binding
	marker                        *InstallationHold
	pair                          UpdateOperationPair
}

func newUpdateSwitchFixture(t *testing.T) updateSwitchFixture {
	t.Helper()
	return updateSwitchFixtureWithHostPath(t, nil)
}

func updateSwitchFixtureWithHostPath(t *testing.T, hostPath func(string) string) updateSwitchFixture {
	t.Helper()
	installationHoldUser(t)
	t.Setenv("WITSELF_HOME", t.TempDir())
	f := payloadInput(t)
	source, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
	managedTestOK(t, err)
	_, _, err = Activate(t.Context(), f.root, source.Name, f.clock)
	managedTestOK(t, err)
	if hostPath == nil {
		f = payloadNext(t, f, 2)
	} else {
		f = switchLongHostPayload(t, f, hostPath)
	}
	target, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
	managedTestOK(t, err)

	// Keep a row outside the switch available for independent readback changes.
	journal, err := loadHandoff(f.root)
	managedTestOK(t, err)
	funnelSetHandoffRow(&journal, updateReadRetired, "retired")
	state, err := loadTrustState(filepath.Join(f.root, "trust"), true)
	managedTestOK(t, err)
	retired := journal.Generations[updateReadRetired]
	retired.Revision = 1
	history := state.Installed[digestBytes(source.Document)]
	state.Installed[retired.StagingAnchor.Document] = history
	retired.StagingAnchor.Installed = installedCommitment(history)
	journal.Generations[updateReadRetired] = retired
	updateReadWriteState(t, f.root, state)
	managedTestOK(t, fixtureSaveHandoff(t, f.root, &journal))
	channel := channelTestReceipt(filepath.Dir(f.root), "shell")
	managedTestOK(t, WriteChannelReceipt(t.Context(), f.root, channel))

	marker, pair := updateSessionHolds(t, f.root)
	binding := update.Binding{
		Installation: marker.ID(), Operation: "update-1", Generation: 2, CandidateData: "candidate",
		Intent: digestBytes([]byte("intent")), HealthLink: digestBytes([]byte("health link")),
		HealthRevision: 16, HealthProof: digestBytes([]byte("health proof")),
	}
	return updateSwitchFixture{
		root: f.root, journal: filepath.Join(f.root, "payload", "handoff.json"),
		trust: filepath.Join(f.root, "trust", "trust-state.json"), channel: filepath.Join(f.root, "channel", "receipt.json"),
		source: HandoffPredecessor{Generation: source.Name, Revision: journal.Generations[source.Name].Revision},
		target: target, binding: update.BindingCommitment(binding), proofBinding: binding, marker: marker, pair: pair,
	}
}

func (f updateSwitchFixture) run(t *testing.T, work func(UpdateSession, *updateSession)) error {
	t.Helper()
	return WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, state TrustState) error {
		work(s, state.(*updateSession))
		return nil
	})
}

func switchLongHostPayload(t *testing.T, f payloadFixtureInput, hostPath func(string) string) payloadFixtureInput {
	t.Helper()
	set, err := ParseComponentSet(f.set.Document)
	managedTestOK(t, err)
	set.ReleaseSequence = 2
	for i := range set.Platforms[0].Components {
		component := &set.Platforms[0].Components[i]
		if component.Role != "service_host" {
			continue
		}
		// The final generation suffix is always 16 hex digits.
		member := hostPath("stable-2-" + strings.Repeat("0", 16))
		archive := extractZipBytes(t, []extractFixtureEntry{{name: member, body: []byte("data"), mode: 0755}})
		component.Inventory[0].Path = member
		component.Ownership.PrivatePayloadPaths[0] = member
		component.Archive.Name, component.Archive.Format = "service-host.zip", "zip"
		component.Archive.Size, component.Archive.SHA256 = uint64(len(archive)), digestBytes(archive)
		f.archives[component.Role] = filepath.Join(filepath.Dir(f.archives[component.Role]), component.Archive.Name)
		managedTestOK(t, os.WriteFile(f.archives[component.Role], archive, 0600))
	}
	release, _ := verifierFixtureKey(t, "release-1")
	f.set.Document, f.set.Envelope = verifierSign(t, set, "component_set", release)
	parsed, err := ParseComponentSet(f.set.Document)
	managedTestOK(t, err)
	f.components = parsed.Platforms[0].Components
	verifierAssertReason(t, f.v.AcceptSet(f.set.Document, f.set.Envelope, f.components), ReasonAccepted)
	return f
}

func (f updateSwitchFixture) apply(s UpdateSession, commit bool, o UpdateObservation, check func() error) UpdateSwitchResult {
	if check == nil {
		check = switchTestAccept
	}
	return f.applyChecks(s, commit, o, check, switchTestAccept)
}

func switchTestAccept() error { return nil }

func (f updateSwitchFixture) applyChecks(s UpdateSession, commit bool, o UpdateObservation, check, finalCheck func() error) UpdateSwitchResult {
	return f.applyProof(s, commit, o, update.NewSwitchProof(f.binding, switchTestProofMoment(commit), check, finalCheck))
}

func switchTestProofMoment(commit bool) update.SwitchMoment {
	if commit {
		return update.SwitchCommit
	}
	return update.SwitchIntent
}

func (f updateSwitchFixture) applyProof(s UpdateSession, commit bool, o UpdateObservation, proof update.SwitchProof) UpdateSwitchResult {
	if commit {
		return s.PublishActivationCommit(o, f.source, f.target.Name, f.binding, proof)
	}
	return s.PublishActivationIntent(o, f.source, f.target.Name, f.binding, proof)
}

func (f updateSwitchFixture) ready(t *testing.T, s UpdateSession, commit bool) UpdateObservation {
	t.Helper()
	o, err := s.Observe()
	managedTestOK(t, err)
	if !commit {
		return o
	}
	intent := f.apply(s, false, o, nil)
	requireSwitchOutcome(t, intent, UpdateSwitchReplaced)
	return intent.After
}

func requireSwitchOutcome(t *testing.T, r UpdateSwitchResult, want UpdateSwitchOutcome) {
	t.Helper()
	if r.Outcome != want {
		t.Fatalf("switch outcome = %d, want %d (publication error %v)", r.Outcome, want, r.Publication.FirstError)
	}
}

func switchNamedBytes(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	managedTestOK(t, err)
	return string(b)
}

func switchWriteJSON(t *testing.T, name string, value any) {
	t.Helper()
	b, err := json.Marshal(value)
	managedTestOK(t, err)
	managedTestWrite(t, name, string(b))
}

func TestUpdateSwitchReadsExactImages(t *testing.T) {
	f := newUpdateSwitchFixture(t)
	// A second encoding has the same decoded value and a different commitment.
	managedTestWrite(t, f.journal, " \t"+switchNamedBytes(t, f.journal)+"\r\n")
	err := f.run(t, func(s UpdateSession, _ *updateSession) {
		staged := f.ready(t, s, false)
		intent := f.apply(s, false, staged, nil)
		requireSwitchOutcome(t, intent, UpdateSwitchReplaced)
		wantIntent, err := HandoffUpdateIntent(staged.Journal, f.source, f.target.Name, f.binding)
		managedTestOK(t, err)
		checkSwitchImage(t, f, intent, staged, wantIntent)
		if intent.ReceiptIdentity != "" {
			t.Fatal("intent has a committed receipt identity")
		}

		committed := f.apply(s, true, intent.After, nil)
		requireSwitchOutcome(t, committed, UpdateSwitchReplaced)
		receipt := committed.After.Journal.Generations[f.target.Name].Receipt
		if receipt == nil {
			t.Fatal("committed row has no receipt")
		}
		host := filepath.Join(f.root, "payload", f.target.Name, filepath.FromSlash(f.target.Host))
		identity, err := readHostIdentity(host)
		managedTestOK(t, err)
		member, err := HandoffSignedHost(f.target)
		managedTestOK(t, err)
		if !HandoffReceiptMatches(f.root, receipt, member) || receipt.Host != host || receipt.Identity != identity {
			t.Fatal("committed receipt did not identify the signed host file")
		}
		wantCommit, err := HandoffUpdateCommit(intent.After.Journal, f.source, f.target.Name, f.binding, f.root, *receipt, member)
		managedTestOK(t, err)
		checkSwitchImage(t, f, committed, intent.After, wantCommit)
		if committed.ReceiptIdentity == "" || committed.ReceiptIdentity != HandoffReceiptIdentity(receipt) {
			t.Fatal("commit evidence lost the computed receipt identity")
		}
	})
	managedTestOK(t, err)
}

func checkSwitchImage(t *testing.T, f updateSwitchFixture, result UpdateSwitchResult, before UpdateObservation, want HandoffJournal) {
	t.Helper()
	encoded, err := HandoffCanonical(want)
	managedTestOK(t, err)
	requireUpdatePublicationImages(t, result.Publication.UpdatePublicationEvidence, UpdatePublicationHandoff, []byte(before.handoffRecord.bytes), []byte(encoded))
	if !reflect.DeepEqual(result.Before, before) || result.After.handoffRecord.bytes != encoded ||
		switchNamedBytes(t, f.journal) != encoded || !reflect.DeepEqual(result.After.Journal, want) ||
		result.After.handoffRecord.identity == result.Before.handoffRecord.identity ||
		result.After.handoffRecord.identity != result.Publication.PublishedIdentity {
		t.Fatal("switch evidence lost the independently read before or after image")
	}
	if result.After.trustRecord != before.trustRecord || !reflect.DeepEqual(result.After.Trust, before.Trust) ||
		!reflect.DeepEqual(result.After.Channel, before.Channel) || result.After.Root != before.Root ||
		result.After.InstallationID != before.InstallationID || result.After.UID != before.UID ||
		result.After.RootIdentity != before.RootIdentity || result.After.MarkerIdentity != before.MarkerIdentity {
		t.Fatal("switch did not preserve the rest of the observation")
	}
	stages := UpdatePublicationStages{
		Attempted: true, FullWrite: true, FileSynced: true, Closed: true, RenameTried: true, Renamed: true,
		ParentOpened: true, ParentSynced: true, Reopened: true, Check: UpdatePublicationNew,
	}
	if result.Publication.Attempt == 0 || result.Publication.FirstError != nil || !result.Publication.Holds || result.Publication.Stages != stages {
		t.Fatal("switch lost successful publication evidence")
	}
}

func TestUpdateSwitchCuts(t *testing.T) {
	cut := errors.New("switch publication cut")
	for _, step := range []struct {
		name   string
		commit bool
	}{{"intent", false}, {"commit", true}} {
		for _, row := range []struct {
			name  string
			point managedPublicationPoint
			new   bool
		}{
			{"pending", managedPendingObserved, false},
			{"create", managedCreated, false},
			{"write", managedWritten, false},
			{"file-sync", managedSourceSynced, false},
			{"close", managedClosed, false},
			{"before-rename", managedBeforeRename, false},
			{"ready-rename", managedRenameReady, false},
			{"rename", managedRenamed, true},
			{"parent-open", managedDirectoryOpened, true},
			{"parent-sync", managedDirectorySynced, true},
			{"reopen", managedReopened, true},
		} {
			t.Run(step.name+"/"+row.name, func(t *testing.T) {
				f := newUpdateSwitchFixture(t)
				err := f.run(t, func(s UpdateSession, private *updateSession) {
					before := f.ready(t, s, step.commit)
					private.switchProbe.at = func(point managedPublicationPoint) error {
						if point == row.point {
							return cut
						}
						return nil
					}
					result := f.apply(s, step.commit, before, nil)
					want := UpdateSwitchNotReplaced
					if row.new {
						want = UpdateSwitchUnproved
					}
					requireSwitchOutcome(t, result, want)
					evidence := result.Publication
					if evidence.FirstError != cut || evidence.Attempt == 0 || !f.pair.PublicationAttempted() ||
						!evidence.Holds || evidence.Stages.RenameTried != row.new || evidence.Stages.Renamed != row.new {
						t.Fatal("cut lost the first error, attempt, holds or rename evidence")
					}
					if result.Before.handoffRecord != before.handoffRecord ||
						result.After.handoffRecord.bytes != switchNamedBytes(t, f.journal) ||
						(result.After.handoffRecord.bytes == before.handoffRecord.bytes) == row.new {
						t.Fatal("cut lost or misclassified the independently readable image")
					}
					private.switchProbe = managedPublicationProbe{}
					if !row.new {
						again := f.apply(s, step.commit, result.After, nil)
						if again.Publication.Attempt != 0 || again.Outcome == UpdateSwitchReplaced {
							t.Fatal("a marked attempt was retried")
						}
					}
				})
				managedTestOK(t, err)
			})
		}
	}
}

func TestUpdateSwitchRenameAnswers(t *testing.T) {
	for _, step := range []struct {
		name   string
		commit bool
	}{{"intent", false}, {"commit", true}} {
		for _, bad := range []string{"rename-error", "lying-rename", "lying-publisher"} {
			t.Run(step.name+"/"+bad, func(t *testing.T) {
				f := newUpdateSwitchFixture(t)
				err := f.run(t, func(s UpdateSession, private *updateSession) {
					before := f.ready(t, s, step.commit)
					switch bad {
					case "rename-error":
						private.switchProbe.rename = func(*os.Root, string, string) error { return errors.New("rename failure") }
					case "lying-rename":
						private.switchProbe.rename = func(*os.Root, string, string) error { return nil }
					case "lying-publisher":
						private.switchProbe.at = func(point managedPublicationPoint) error {
							if point == managedReopened {
								managedTestWrite(t, f.journal, before.handoffRecord.bytes)
							}
							return nil
						}
					}
					result := f.apply(s, step.commit, before, nil)
					requireSwitchOutcome(t, result, UpdateSwitchUnproved)
					if !result.Publication.Stages.RenameTried || result.After.handoffRecord.bytes != before.handoffRecord.bytes {
						t.Fatal("rename result erased the old image or the attempted replacement")
					}
					if bad == "lying-publisher" {
						if result.Publication.FirstError != nil || result.Publication.Stages.Check != UpdatePublicationNew ||
							!result.Publication.Stages.Reopened || !result.Publication.Holds {
							t.Fatal("fixture did not model a successful publisher and a discrepant independent read")
						}
					} else if result.Publication.FirstError == nil || result.Publication.Stages.Renamed != (bad == "lying-rename") {
						t.Fatal("rename error or claimed success was lost")
					}
				})
				managedTestOK(t, err)
			})
		}
	}
}

func TestUpdateSwitchCallerCheck(t *testing.T) {
	refused := errors.New("caller refused the switch")
	for _, step := range []struct {
		name   string
		commit bool
	}{{"intent", false}, {"commit", true}} {
		t.Run(step.name, func(t *testing.T) {
			f := newUpdateSwitchFixture(t)
			err := f.run(t, func(s UpdateSession, private *updateSession) {
				before := f.ready(t, s, step.commit)
				var last managedPublicationPoint
				private.switchProbe.at = func(point managedPublicationPoint) error {
					last = point
					return nil
				}
				private.switchProbe.rename = func(*os.Root, string, string) error {
					t.Fatal("caller refusal reached rename")
					return nil
				}
				var calls int
				result := f.applyChecks(s, step.commit, before, func() error {
					calls++
					if last != managedRenameReady || switchNamedBytes(t, f.journal) != before.handoffRecord.bytes {
						t.Fatal("caller was checked outside the last pre-rename point")
					}
					return refused
				}, func() error {
					t.Fatal("full check refusal reached the final check")
					return nil
				})
				requireSwitchOutcome(t, result, UpdateSwitchNotReplaced)
				if calls != 1 || result.Publication.FirstError != refused || result.Publication.Stages.RenameTried ||
					result.After.handoffRecord.bytes != before.handoffRecord.bytes {
					t.Fatal("caller refusal was ignored or lost")
				}
			})
			managedTestOK(t, err)
		})
	}
}

func TestUpdateSwitchRequiresBothChecks(t *testing.T) {
	for _, step := range []struct {
		name   string
		commit bool
	}{{"intent", false}, {"commit", true}} {
		for _, missing := range []string{"full", "final"} {
			t.Run(step.name+"/"+missing, func(t *testing.T) {
				f := newUpdateSwitchFixture(t)
				err := f.run(t, func(s UpdateSession, private *updateSession) {
					before := f.ready(t, s, step.commit)
					private.switchProbe.at = func(managedPublicationPoint) error {
						t.Fatal("missing check reached the pending file")
						return nil
					}
					full, final := switchTestAccept, switchTestAccept
					if missing == "full" {
						full = nil
					} else {
						final = nil
					}
					result := f.applyChecks(s, step.commit, before, full, final)
					requireSwitchOutcome(t, result, UpdateSwitchNotReplaced)
					if result.Publication.Attempt != 0 || result.Publication.FirstError != ReasonStateInvalid ||
						result.Before.Root != "" || result.After.Root != "" ||
						switchNamedBytes(t, f.journal) != before.handoffRecord.bytes {
						t.Fatal("missing check counted as a publication attempt or changed the old journal")
					}
				})
				managedTestOK(t, err)
			})
		}
	}
}

func TestUpdateSwitchRejectsForeignProof(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*update.Binding)
	}{
		{"installation", func(b *update.Binding) { b.Installation = "another-installation" }},
		{"operation", func(b *update.Binding) { b.Operation = "update-2" }},
		{"generation", func(b *update.Binding) { b.Generation++ }},
		{"candidate", func(b *update.Binding) { b.CandidateData = "other-candidate" }},
		{"commit_with_intent_proof", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateSwitchFixture(t)
			binding := f.proofBinding
			if row.change != nil {
				row.change(&binding)
			}
			gate, _, _ := switchPublisherGate(t, binding, func(context.Context) error { return nil }, false)
			commit := row.change == nil
			managedTestOK(t, f.run(t, func(s UpdateSession, _ *updateSession) {
				before := f.ready(t, s, commit)
				proof := gate.SwitchProof(probe.BeforeIntent)
				result := f.applyProof(s, commit, before, proof)
				requireSwitchOutcome(t, result, UpdateSwitchNotReplaced)
				if result.Publication.FirstError != ReasonStateInvalid || result.Publication.Attempt != 0 ||
					result.Before.Root != "" || result.After.Root != "" ||
					switchNamedBytes(t, f.journal) != before.handoffRecord.bytes {
					t.Fatal("foreign proof reached observation or publication")
				}
				requireSwitchOutcome(t, f.apply(s, commit, before, nil), UpdateSwitchReplaced)
			}))
		})
	}
}

func TestUpdateSwitchBeforeObservation(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*testing.T, updateSwitchFixture, *UpdateObservation)
	}{
		{"handoff-bytes", func(t *testing.T, f updateSwitchFixture, o *UpdateObservation) {
			managedTestWrite(t, f.journal, o.handoffRecord.bytes+"\n")
		}},
		{"handoff-identity", func(t *testing.T, f updateSwitchFixture, _ *UpdateObservation) {
			t.Cleanup(changeUpdateHostName(t, f.journal, true))
		}},
		{"trust-bytes", func(t *testing.T, f updateSwitchFixture, o *UpdateObservation) {
			managedTestWrite(t, f.trust, o.trustRecord.bytes+"\n")
		}},
		{"trust-identity", func(t *testing.T, f updateSwitchFixture, _ *UpdateObservation) {
			t.Cleanup(changeUpdateHostName(t, f.trust, true))
		}},
		{"journal-row", func(_ *testing.T, _ updateSwitchFixture, o *UpdateObservation) {
			o.Journal.Generations[updateReadRetired].Receipt.Args = []string{"changed historical row"}
		}},
		{"trust-state", func(_ *testing.T, _ updateSwitchFixture, o *UpdateObservation) {
			o.Trust.RootSequence++
		}},
		{"channel", func(_ *testing.T, _ updateSwitchFixture, o *UpdateObservation) {
			o.Channel.ComponentSet.Sequence++
		}},
		{"root", func(_ *testing.T, _ updateSwitchFixture, o *UpdateObservation) { o.Root += "-other" }},
		{"root-identity", func(_ *testing.T, _ updateSwitchFixture, o *UpdateObservation) { o.RootIdentity.Inode++ }},
		{"marker-identity", func(_ *testing.T, _ updateSwitchFixture, o *UpdateObservation) { o.MarkerIdentity.Inode++ }},
		{"installation-id", func(_ *testing.T, _ updateSwitchFixture, o *UpdateObservation) { o.InstallationID += "-other" }},
		{"uid", func(_ *testing.T, _ updateSwitchFixture, o *UpdateObservation) { o.UID++ }},
		{"activated", func(_ *testing.T, _ updateSwitchFixture, o *UpdateObservation) { o.Activated = "" }},
		{"activating", func(_ *testing.T, _ updateSwitchFixture, o *UpdateObservation) { o.Activating = o.Activated }},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateSwitchFixture(t)
			err := f.run(t, func(s UpdateSession, _ *updateSession) {
				before := f.ready(t, s, false)
				row.change(t, f, &before)
				snapshot := installationSnapshot(t, f.root)
				result := f.apply(s, false, before, nil)
				requireSwitchOutcome(t, result, UpdateSwitchUnproved)
				if result.Publication.FirstError == nil || result.Publication.Attempt != 0 || f.pair.PublicationAttempted() {
					t.Fatal("modified observation reached an effect")
				}
				requireUnchangedInstallation(t, f.root, snapshot)
			})
			managedTestOK(t, err)
		})
	}
}

func TestUpdateSwitchForeignObservation(t *testing.T) {
	f := newUpdateSwitchFixture(t)
	var foreign UpdateObservation
	err := f.run(t, func(s UpdateSession, _ *updateSession) { foreign = f.ready(t, s, false) })
	managedTestOK(t, err)
	snapshot := installationSnapshot(t, f.root)
	err = f.run(t, func(s UpdateSession, _ *updateSession) {
		o := f.ready(t, s, false)
		if o.handoffRecord != foreign.handoffRecord || o.trustRecord != foreign.trustRecord {
			t.Fatal("fixture changed the foreign record before the comparison")
		}
		result := f.apply(s, false, foreign, nil)
		requireSwitchOutcome(t, result, UpdateSwitchUnproved)
		if result.Publication.Attempt != 0 || f.pair.PublicationAttempted() {
			t.Fatal("another session's observation exercised publication authority")
		}
	})
	managedTestOK(t, err)
	requireUnchangedInstallation(t, f.root, snapshot)
}

func TestUpdateSwitchAfterObservation(t *testing.T) {
	for _, step := range []struct {
		name   string
		commit bool
	}{{"intent", false}, {"commit", true}} {
		for _, row := range []struct {
			name   string
			held   bool
			change func(*testing.T, updateSwitchFixture) func()
		}{
			{"handoff-identity", true, func(t *testing.T, f updateSwitchFixture) func() {
				return changeUpdateHostName(t, f.journal, true)
			}},
			{"other-row", true, func(t *testing.T, f updateSwitchFixture) func() {
				j, err := loadHandoff(f.root)
				managedTestOK(t, err)
				j.Generations[updateReadRetired].Receipt.Args = []string{"changed historical row"}
				updateProjectionPutJournal(t, f.root, j)
				return nil
			}},
			{"trust-state", true, func(t *testing.T, f updateSwitchFixture) func() {
				state, err := loadTrustState(filepath.Dir(f.trust), true)
				managedTestOK(t, err)
				state.RootSequence++
				switchWriteJSON(t, f.trust, state)
				return nil
			}},
			{"trust-bytes", true, func(t *testing.T, f updateSwitchFixture) func() {
				managedTestWrite(t, f.trust, switchNamedBytes(t, f.trust)+"\n")
				return nil
			}},
			{"trust-identity", true, func(t *testing.T, f updateSwitchFixture) func() {
				return changeUpdateHostName(t, f.trust, true)
			}},
			{"channel", true, func(t *testing.T, f updateSwitchFixture) func() {
				channel, err := ReadChannelReceipt(f.root)
				managedTestOK(t, err)
				channel.Revision++
				switchWriteJSON(t, f.channel, channel)
				return nil
			}},
			{"root", false, func(t *testing.T, f updateSwitchFixture) func() {
				old := f.root + "-saved"
				managedTestOK(t, os.Rename(f.root, old))
				managedTestOK(t, os.Mkdir(f.root, 0700))
				return func() {
					managedTestOK(t, os.Remove(f.root))
					managedTestOK(t, os.Rename(old, f.root))
				}
			}},
			{"marker", false, func(t *testing.T, f updateSwitchFixture) func() {
				return changeUpdateHostName(t, filepath.Join(f.root, installationMarker), true)
			}},
		} {
			t.Run(step.name+"/"+row.name, func(t *testing.T) {
				f := newUpdateSwitchFixture(t)
				err := f.run(t, func(s UpdateSession, private *updateSession) {
					before := f.ready(t, s, step.commit)
					var restore func()
					defer func() {
						if restore != nil {
							restore()
						}
					}()
					private.switchProbe.at = func(point managedPublicationPoint) error {
						if point == managedReopened {
							restore = row.change(t, f)
						}
						return nil
					}
					result := f.apply(s, step.commit, before, nil)
					requireSwitchOutcome(t, result, UpdateSwitchUnproved)
					if row.name == "handoff-identity" && (result.Publication.PublishedIdentity == (UpdateFileIdentity{}) ||
						result.After.handoffRecord.identity == result.Publication.PublishedIdentity ||
						sha256.Sum256([]byte(result.After.handoffRecord.bytes)) != result.Publication.Next) {
						t.Fatal("readback did not distinguish the same-byte replacement from the published inode")
					}
					if !result.Publication.Stages.Reopened || result.Publication.Stages.Check != UpdatePublicationNew ||
						result.Publication.Holds != row.held {
						t.Fatal("fixture did not interrupt after the publisher's new-image proof")
					}
					if row.held && (result.After.Root == "" || result.Publication.FirstError != nil) {
						t.Fatal("discrepant independent observation was discarded or recast as a writer error")
					}
				})
				if (err == nil) != row.held {
					t.Fatalf("session end did not preserve hold status: %v", err)
				}
			})
		}
	}
}

func TestUpdateSwitchHoldsBeforeEachEffect(t *testing.T) {
	for _, hold := range []struct {
		name, nameOnDisk string
	}{{"host", ".service-host.lock"}, {"pair", "run/operation.lock"}} {
		for _, row := range []struct {
			name  string
			point managedPublicationPoint
		}{
			{"remove-pending", managedPendingObserved}, {"create-pending", managedPendingObserved}, {"write", managedCreated},
			{"cleanup-pending", managedCreated},
			{"file-sync", managedWritten}, {"rename", managedRenameReady},
			{"parent-sync", managedDirectoryOpened},
		} {
			t.Run(hold.name+"/"+row.name, func(t *testing.T) {
				f := newUpdateSwitchFixture(t)
				err := f.run(t, func(s UpdateSession, private *updateSession) {
					before := f.ready(t, s, false)
					pending := filepath.Join(f.root, "payload", ".handoff.json.pending")
					if row.name == "remove-pending" {
						managedTestWrite(t, pending, managedTestAbandoned)
					}
					var restore func()
					defer func() {
						if restore != nil {
							restore()
						}
					}()
					private.switchProbe.at = func(point managedPublicationPoint) error {
						if point == row.point {
							restore = changeUpdateHostName(t, filepath.Join(f.root, hold.nameOnDisk), true)
							if row.name == "cleanup-pending" {
								return ReasonStateIO
							}
						}
						return nil
					}
					result := f.apply(s, false, before, nil)
					requireSwitchOutcome(t, result, UpdateSwitchUnproved)
					stages := result.Publication.Stages
					if result.Publication.FirstError == nil || result.Publication.Holds || restore == nil {
						t.Fatal("losing a hold failed to refuse the next effect")
					}
					switch row.name {
					case "remove-pending":
						managedTestFile(t, pending, managedTestAbandoned, nil)
					case "create-pending":
						managedTestMissing(t, pending)
					case "cleanup-pending":
						managedTestFile(t, pending, "", nil)
					case "write":
						if stages.FullWrite || stages.PartialWrite {
							t.Fatal("pending record was written after hold loss")
						}
					case "file-sync":
						if stages.FileSynced {
							t.Fatal("pending record was synced after hold loss")
						}
					case "rename":
						if stages.RenameTried {
							t.Fatal("replacement was attempted after hold loss")
						}
					case "parent-sync":
						if stages.ParentSynced {
							t.Fatal("parent was synced after hold loss")
						}
					}
				})
				if err == nil {
					t.Fatal("session forgot the lost hold")
				}
			})
		}
	}
}

func TestUpdateSwitchSequence(t *testing.T) {
	t.Run("second-I", func(t *testing.T) {
		f := newUpdateSwitchFixture(t)
		err := f.run(t, func(s UpdateSession, _ *updateSession) {
			staged := f.ready(t, s, false)
			requireSwitchOutcome(t, f.apply(s, false, staged, nil), UpdateSwitchReplaced)
			managedTestWrite(t, f.journal, staged.handoffRecord.bytes)
			current := f.ready(t, s, false)
			result := f.apply(s, false, current, nil)
			requireSwitchOutcome(t, result, UpdateSwitchNotReplaced)
			if result.Publication.Attempt != 0 {
				t.Fatal("second intent reached publication")
			}
		})
		managedTestOK(t, err)
	})
	t.Run("C-without-own-I", func(t *testing.T) {
		f := newUpdateSwitchFixture(t)
		staged, err := loadHandoff(f.root)
		managedTestOK(t, err)
		intent, err := HandoffUpdateIntent(staged, f.source, f.target.Name, f.binding)
		managedTestOK(t, err)
		updateProjectionPutJournal(t, f.root, intent)
		err = f.run(t, func(s UpdateSession, _ *updateSession) {
			current := f.ready(t, s, false)
			result := f.apply(s, true, current, nil)
			requireSwitchOutcome(t, result, UpdateSwitchNotReplaced)
			if result.Publication.Attempt != 0 || result.After.handoffRecord != current.handoffRecord {
				t.Fatal("foreign intent became authority to publish commit")
			}
		})
		managedTestOK(t, err)
	})
	t.Run("C-with-other-I", func(t *testing.T) {
		f := newUpdateSwitchFixture(t)
		err := f.run(t, func(s UpdateSession, _ *updateSession) {
			intent := f.ready(t, s, true)
			// Whitespace alone changes the installed image without changing any row.
			managedTestWrite(t, f.journal, intent.handoffRecord.bytes+"\n")
			other := f.ready(t, s, false)
			result := f.apply(s, true, other, nil)
			requireSwitchOutcome(t, result, UpdateSwitchNotReplaced)
			if result.Publication.Attempt != 0 || result.After.handoffRecord != other.handoffRecord {
				t.Fatal("a different image became authority to publish commit")
			}
		})
		managedTestOK(t, err)
	})
	t.Run("second-C", func(t *testing.T) {
		f := newUpdateSwitchFixture(t)
		err := f.run(t, func(s UpdateSession, private *updateSession) {
			intent := f.ready(t, s, true)
			const savedIntent = "saved-intent.json"
			private.switchProbe.rename = func(dir *os.Root, pending, name string) error {
				if err := dir.Rename(name, savedIntent); err != nil {
					return err
				}
				return dir.Rename(pending, name)
			}
			requireSwitchOutcome(t, f.apply(s, true, intent, nil), UpdateSwitchReplaced)
			private.switchProbe = managedPublicationProbe{}
			managedTestOK(t, os.Rename(filepath.Join(filepath.Dir(f.journal), savedIntent), f.journal))
			current := f.ready(t, s, false)
			if current.handoffRecord != intent.handoffRecord {
				t.Fatal("fixture did not restore the exact intent read back on the first publication")
			}
			result := f.apply(s, true, current, nil)
			requireSwitchOutcome(t, result, UpdateSwitchNotReplaced)
			if result.Publication.Attempt != 0 {
				t.Fatal("second commit reached publication")
			}
		})
		managedTestOK(t, err)
	})
	t.Run("retry-unmarked", func(t *testing.T) {
		f := newUpdateSwitchFixture(t)
		err := f.run(t, func(s UpdateSession, _ *updateSession) {
			current := f.ready(t, s, false)
			wrong := f.source
			wrong.Revision++
			proof := update.NewSwitchProof(f.binding, update.SwitchIntent, switchTestAccept, switchTestAccept)
			result := s.PublishActivationIntent(current, wrong, f.target.Name, f.binding, proof)
			requireSwitchOutcome(t, result, UpdateSwitchNotReplaced)
			if result.Publication.Attempt != 0 || f.pair.PublicationAttempted() {
				t.Fatal("invalid intent marked an attempt")
			}
			requireSwitchOutcome(t, f.apply(s, false, result.After, nil), UpdateSwitchReplaced)
		})
		managedTestOK(t, err)
	})
}

func TestUpdateSwitchUnprovedBlocksEffects(t *testing.T) {
	f := newUpdateSwitchFixture(t)
	err := f.run(t, func(s UpdateSession, private *updateSession) {
		staged := f.ready(t, s, false)
		cut := errors.New("cut after intent rename")
		private.switchProbe.at = func(point managedPublicationPoint) error {
			if point == managedReopened {
				return cut
			}
			return nil
		}
		intent := f.apply(s, false, staged, nil)
		requireSwitchOutcome(t, intent, UpdateSwitchUnproved)
		current, err := s.Observe()
		managedTestOK(t, err)
		if current.Activating != f.target.Name {
			t.Fatal("fixture did not leave the inconclusive intent visible")
		}
		private.switchProbe = managedPublicationProbe{}
		result := f.apply(s, true, current, nil)
		if result.Outcome == UpdateSwitchReplaced || result.Publication.Attempt != 0 {
			t.Fatal("readable unproved intent reached commit")
		}

		// Bring back an image whose source projection would ordinarily apply.
		managedTestWrite(t, f.journal, staged.handoffRecord.bytes)
		snapshot := installationSnapshot(t, f.root)
		if err := s.ProjectEntry(staged.Journal, f.source.Generation, f.target.Name, update.ProjectionSource); err == nil {
			t.Fatal("entry projection remained available after an unproved switch")
		}
		requireUnchangedInstallation(t, f.root, snapshot)
		entry := staged.Journal.Generations[f.source.Generation].Receipt.Host
		entryTestLink(t, f.root, installationEntryName, strings.TrimPrefix(entry, f.root+"/"))
		snapshot = installationSnapshot(t, f.root)
		if err := s.ProjectBinding(staged.Journal, f.source.Generation, f.target.Name, update.ProjectionSource); err == nil {
			t.Fatal("binding projection remained available after an unproved switch")
		}
		requireUnchangedInstallation(t, f.root, snapshot)
	})
	managedTestOK(t, err)
}

func TestUpdateSwitchRenameErrorBlocksNextCallback(t *testing.T) {
	f := newUpdateSwitchFixture(t)
	managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
		staged := f.ready(t, s, false)
		private.switchProbe.rename = func(*os.Root, string, string) error { return errors.New("rename failure") }
		result := f.apply(s, false, staged, nil)
		requireSwitchOutcome(t, result, UpdateSwitchUnproved)
		if !result.Publication.Stages.RenameTried || result.Publication.Stages.Renamed ||
			result.After.handoffRecord != staged.handoffRecord {
			t.Fatal("fixture did not leave the old image after a failed rename")
		}
	}))
	snapshot := installationSnapshot(t, f.root)
	managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) {
		staged := f.ready(t, s, false)
		result := f.apply(s, false, staged, nil)
		if result.Publication.Attempt != 0 || result.Outcome == UpdateSwitchReplaced {
			t.Fatal("new callback exercised authorship after the unproved rename")
		}
		if private.checkPublicationEffect() != ReasonInstallationInvalid {
			t.Fatal("effect check permitted authorship after the unproved rename")
		}
		evidence := private.publishUpdateRecord(UpdatePublicationTrustState,
			[]byte(staged.trustRecord.bytes), []byte(staged.trustRecord.bytes+"\n"), managedPublicationProbe{})
		if evidence.FirstError == nil || evidence.Attempt != 0 {
			t.Fatal("new callback exercised trust-state authorship after the unproved rename")
		}
		evidence = private.settleUpdateRecord(UpdatePublicationHandoff,
			[]byte(staged.handoffRecord.bytes), []byte(staged.handoffRecord.bytes+"\n"), managedPublicationProbe{})
		if evidence.FirstError == nil || evidence.Stages != (UpdatePublicationStages{}) {
			t.Fatal("new callback independently settled after the unproved rename")
		}
	}))
	host := updateHostGuard(t, f.root)
	err := WithUpdateHost(t.Context(), host, f.pair, f.root, f.marker.ID(),
		func(_ UpdateObservation, _ func(HandoffJournal) error, settle func(UpdatePublicationRecord) UpdatePublicationEvidence) error {
			requireUpdateHostSettlementRefusal(t, settle(UpdatePublicationHandoff), ReasonStateInvalid)
			return nil
		})
	if err != ReasonStateInvalid {
		t.Fatalf("starting host did not retain the settlement refusal: %v", err)
	}
	requireUnchangedInstallation(t, f.root, snapshot)
}

func TestUpdateSwitchEscaped(t *testing.T) {
	f := newUpdateSwitchFixture(t)
	held := f.pair
	checks := 0
	f.pair = updatePairTestAdapter{held, func(ctx context.Context, root string) error {
		checks++
		return held.RevalidatePair(ctx, root)
	}}
	var escaped UpdateSession
	var staged UpdateObservation
	err := f.run(t, func(s UpdateSession, _ *updateSession) {
		escaped, staged = s, f.ready(t, s, false)
	})
	managedTestOK(t, err)
	snapshot := installationSnapshot(t, f.root)
	checks = 0
	for _, commit := range []bool{false, true} {
		result := f.apply(escaped, commit, staged, nil)
		if result.Outcome == UpdateSwitchReplaced || result.Publication.Attempt != 0 || result.Publication.FirstError == nil {
			t.Fatal("escaped switch reached an effect")
		}
	}
	if checks != 0 {
		t.Fatal("escaped switch tried to use the caller's remaining holds")
	}
	requireUnchangedInstallation(t, f.root, snapshot)
}

func TestUpdateSwitchConcurrent(t *testing.T) {
	f := newUpdateSwitchFixture(t)
	err := f.run(t, func(s UpdateSession, _ *updateSession) {
		staged := f.ready(t, s, false)
		entered, release := make(chan struct{}), make(chan struct{})
		first, other := make(chan UpdateSwitchResult, 1), make(chan UpdateSwitchResult, 1)
		go func() {
			first <- f.apply(s, false, staged, func() error {
				close(entered)
				<-release
				return nil
			})
		}()
		select {
		case <-entered:
		case result := <-first:
			t.Fatalf("first switch never reached its callback: %v", result.Publication.FirstError)
		}
		go func() { other <- f.apply(s, false, staged, nil) }()
		select {
		case result := <-other:
			if result.Outcome == UpdateSwitchReplaced || result.Publication.Attempt != 0 || result.Publication.FirstError == nil {
				t.Error("concurrent switch reached an effect")
			}
		case <-time.After(2 * time.Second):
			t.Error("concurrent switch waited instead of refusing")
		}
		close(release)
		if result := <-first; result.Outcome == UpdateSwitchReplaced || result.Publication.Stages.RenameTried {
			t.Fatal("first switch retained the right to rename after concurrent refusal")
		}
	})
	managedTestOK(t, err)
}

func TestUpdateSwitchTarget(t *testing.T) {
	for _, step := range []struct {
		name   string
		commit bool
	}{{"intent", false}, {"commit", true}} {
		for _, row := range []struct {
			name   string
			change func(*testing.T, updateSwitchFixture)
		}{
			{"folder", func(t *testing.T, f updateSwitchFixture) {
				managedTestOK(t, os.Chmod(filepath.Join(f.root, "payload", f.target.Name), 0700))
			}},
			{"unsigned-inventory-member", func(t *testing.T, f updateSwitchFixture) {
				dir := filepath.Join(f.root, "payload", f.target.Name)
				managedTestOK(t, os.Chmod(dir, 0700))
				managedTestWrite(t, filepath.Join(dir, "unexpected"), "unexpected member")
				managedTestOK(t, os.Chmod(dir, 0500))
			}},
			{"unsigned-receipt-member", func(t *testing.T, f updateSwitchFixture) {
				target := f.target
				target.Host = "app/bin/app"
				if target.Host == f.target.Host {
					t.Fatal("fixture did not substitute the host member")
				}
				switchWriteJSON(t, filepath.Join(f.root, "payload", f.target.Name, "generation.json"), target)
			}},
			{"signed-member-bytes", func(t *testing.T, f updateSwitchFixture) {
				host := filepath.Join(f.root, "payload", f.target.Name, filepath.FromSlash(f.target.Host))
				info := managedTestStat(t, host)
				managedTestOK(t, os.Chmod(host, 0700))
				managedTestWrite(t, host, strings.Repeat("x", int(info.Size())))
				managedTestOK(t, os.Chmod(host, info.Mode().Perm()))
			}},
		} {
			t.Run(step.name+"/"+row.name, func(t *testing.T) {
				f := newUpdateSwitchFixture(t)
				err := f.run(t, func(s UpdateSession, _ *updateSession) {
					before := f.ready(t, s, step.commit)
					row.change(t, f)
					result := f.apply(s, step.commit, before, nil)
					requireSwitchOutcome(t, result, UpdateSwitchNotReplaced)
					if result.Publication.FirstError == nil || result.Publication.Attempt != 0 || result.After.handoffRecord != before.handoffRecord {
						t.Fatal("unsound target reached publication or changed the journal")
					}
				})
				managedTestOK(t, err)
			})
		}
	}

	t.Run("intent/historical-anchor", func(t *testing.T) {
		f := newUpdateSwitchFixture(t)
		j, err := loadHandoff(f.root)
		managedTestOK(t, err)
		state, err := loadTrustState(filepath.Dir(f.trust), true)
		managedTestOK(t, err)
		target := j.Generations[f.target.Name]
		installed := state.Installed[target.StagingAnchor.Document]
		installed.ReleaseTag = "changed tag"
		state.Installed[target.StagingAnchor.Document] = installed
		target.StagingAnchor.Installed = installedCommitment(installed)
		j.Generations[f.target.Name] = target
		switchWriteJSON(t, f.trust, state)
		updateProjectionPutJournal(t, f.root, j)
		err = f.run(t, func(s UpdateSession, _ *updateSession) {
			before := f.ready(t, s, false)
			result := f.apply(s, false, before, nil)
			requireSwitchOutcome(t, result, UpdateSwitchNotReplaced)
			if result.Publication.Attempt != 0 || result.After.handoffRecord != before.handoffRecord {
				t.Fatal("a different historical anchor reached publication")
			}
		})
		managedTestOK(t, err)
	})
	t.Run("intent/foreign-anchor", func(t *testing.T) {
		f := newUpdateSwitchFixture(t)
		j, err := loadHandoff(f.root)
		managedTestOK(t, err)
		target := j.Generations[f.target.Name]
		target.StagingAnchor = j.Generations[f.source.Generation].StagingAnchor
		j.Generations[f.target.Name] = target
		updateProjectionPutJournal(t, f.root, j)
		err = f.run(t, func(s UpdateSession, _ *updateSession) {
			before := f.ready(t, s, false)
			result := f.apply(s, false, before, nil)
			requireSwitchOutcome(t, result, UpdateSwitchNotReplaced)
			if result.Publication.Attempt != 0 || result.After.handoffRecord != before.handoffRecord {
				t.Fatal("target with another row's otherwise admitted anchor reached publication")
			}
		})
		managedTestOK(t, err)
	})
}

func TestUpdateSwitchEntryShape(t *testing.T) {
	for _, extra := range []int{0, 1} {
		t.Run(fmt.Sprintf("entry_bytes_%d", 1024+extra), func(t *testing.T) {
			f := updateSwitchFixtureWithHostPath(t, func(generation string) string {
				return switchEntryLimitPath(generation, "service_host", extra)
			})
			member, err := HandoffSignedHost(f.target)
			managedTestOK(t, err)
			if !ValidPath(member.Path) || len(installationEntryText(f.target.Name, f.target.Host)) != 1024+extra {
				t.Fatal("fixture did not stage a valid member with the requested entry length")
			}
			managedTestOK(t, f.run(t, func(s UpdateSession, _ *updateSession) {
				before := f.ready(t, s, false)
				result := f.apply(s, false, before, nil)
				if extra == 0 {
					requireSwitchOutcome(t, result, UpdateSwitchReplaced)
					return
				}
				requireSwitchOutcome(t, result, UpdateSwitchNotReplaced)
				if result.Publication.FirstError != ReasonPayloadIdentity || result.Publication.Attempt != 0 ||
					switchNamedBytes(t, f.journal) != before.handoffRecord.bytes {
					t.Fatal("unpublishable entry reached the intent's first effect")
				}
			}))
		})
	}
}

func TestUpdateSwitchPriorIdentityRace(t *testing.T) {
	f := newUpdateSwitchFixture(t)
	pair := f.pair
	armed, checks := false, 0
	var restore func()
	f.pair = updatePairTestAdapter{pair, func(ctx context.Context, root string) error {
		if armed {
			checks++
			// The complete before-read takes two checks. Exchange the named
			// record after those checks and before opening the publication target.
			if checks == 3 {
				restore = changeUpdateHostName(t, f.journal, true)
			}
		}
		return pair.RevalidatePair(ctx, root)
	}}
	err := f.run(t, func(s UpdateSession, _ *updateSession) {
		before := f.ready(t, s, false)
		armed = true
		result := f.apply(s, false, before, nil)
		armed = false
		if restore != nil {
			defer restore()
		}
		requireSwitchOutcome(t, result, UpdateSwitchUnproved)
		if restore == nil || result.Publication.Stages.Attempted || result.Publication.Stages.RenameTried ||
			result.After.handoffRecord.bytes != before.handoffRecord.bytes ||
			result.After.handoffRecord.identity == before.handoffRecord.identity {
			t.Fatal("publication accepted a same-byte exchange of the observation's old inode")
		}
	})
	managedTestOK(t, err)
}

func TestUpdateSwitchReadbackHoldLoss(t *testing.T) {
	for _, failAt := range []struct {
		name  string
		check int
	}{{"before-independent-read", 2}, {"after-independent-read", 3}} {
		t.Run(failAt.name, func(t *testing.T) {
			f := newUpdateSwitchFixture(t)
			pair := f.pair
			lost := errors.New("pair refused observation")
			armed, checks := false, 0
			f.pair = updatePairTestAdapter{pair, func(ctx context.Context, root string) error {
				if armed {
					checks++
					if checks == 1 && failAt.check == 2 {
						// The writer has reopened successfully. A read without
						// its entry guard now stops at the invalid named image
						// before it can exercise the intended refusal.
						managedTestWrite(t, f.journal, "invalid handoff")
					}
					if checks == failAt.check {
						return lost
					}
				}
				return pair.RevalidatePair(ctx, root)
			}}
			err := f.run(t, func(s UpdateSession, private *updateSession) {
				before := f.ready(t, s, false)
				private.switchProbe.at = func(point managedPublicationPoint) error {
					if point == managedReopened {
						armed = true
					}
					return nil
				}
				result := f.apply(s, false, before, nil)
				armed = false
				requireSwitchOutcome(t, result, UpdateSwitchUnproved)
				if checks != failAt.check {
					t.Fatal("independent read did not reach the hold check at the specified side")
				}
				if !result.Publication.Holds || !result.Publication.Stages.Reopened || result.Publication.FirstError != nil ||
					result.After.Root != "" {
					t.Fatal("loss at independent read changed writer evidence or supplied an admitted observation")
				}
			})
			managedTestOK(t, err)
		})
	}
}

func TestUpdateSwitchReceiptEvidence(t *testing.T) {
	f := newUpdateSwitchFixture(t)
	err := f.run(t, func(s UpdateSession, private *updateSession) {
		before := f.ready(t, s, true)
		var original, substituted string
		private.switchProbe.at = func(point managedPublicationPoint) error {
			if point != managedReopened {
				return nil
			}
			journal, err := loadHandoff(f.root)
			managedTestOK(t, err)
			receipt := journal.Generations[f.target.Name].Receipt
			original = HandoffReceiptIdentity(receipt)
			receipt.Host = filepath.Join(f.root, "payload", f.target.Name, "app", "bin", "app")
			substituted = HandoffReceiptIdentity(receipt)
			updateProjectionPutJournal(t, f.root, journal)
			return nil
		}
		result := f.apply(s, true, before, nil)
		requireSwitchOutcome(t, result, UpdateSwitchUnproved)
		row := result.After.Journal.Generations[f.target.Name]
		if original == "" || original == substituted || result.ReceiptIdentity != original ||
			HandoffReceiptIdentity(row.Receipt) != substituted {
			t.Fatal("commit evidence used the independently read substituted receipt")
		}
	})
	managedTestOK(t, err)
}

func TestUpdateSwitchCallerCheckKeepsHolds(t *testing.T) {
	f := newUpdateSwitchFixture(t)
	err := f.run(t, func(s UpdateSession, _ *updateSession) {
		before := f.ready(t, s, false)
		var restore func()
		defer func() {
			if restore != nil {
				restore()
			}
		}()
		result := f.applyChecks(s, false, before, func() error {
			restore = changeUpdateHostName(t, filepath.Join(f.root, ".service-host.lock"), true)
			return nil
		}, func() error {
			t.Fatal("lost hold reached the final check")
			return nil
		})
		requireSwitchOutcome(t, result, UpdateSwitchUnproved)
		if restore == nil || result.Publication.Stages.RenameTried || result.Publication.Holds {
			t.Fatal("caller check lost the host hold and publication nevertheless attempted rename")
		}
	})
	if err == nil {
		t.Fatal("session forgot the host hold lost during the caller check")
	}
}

func TestUpdateSwitchPartialWrite(t *testing.T) {
	f := newUpdateSwitchFixture(t)
	err := f.run(t, func(s UpdateSession, private *updateSession) {
		staged := f.ready(t, s, false)
		private.switchProbe.write = func(file *os.File, b []byte) (int, error) { return file.Write(b[:1]) }
		result := f.apply(s, false, staged, nil)
		requireSwitchOutcome(t, result, UpdateSwitchNotReplaced)
		if result.Publication.FirstError == nil || !result.Publication.Stages.PartialWrite ||
			result.Publication.Stages.FullWrite || result.Publication.Stages.RenameTried ||
			result.After.handoffRecord != staged.handoffRecord {
			t.Fatal("partially written pending bytes were lost or counted as replaced")
		}
	})
	managedTestOK(t, err)
}

func TestUpdateSwitchCompleteEvidence(t *testing.T) {
	full := UpdatePublicationEvidence{
		Record: UpdatePublicationHandoff, Attempt: 1, Holds: true,
		Stages: UpdatePublicationStages{
			Attempted: true, FullWrite: true, FileSynced: true, Closed: true, RenameTried: true,
			Renamed: true, ParentOpened: true, ParentSynced: true, Reopened: true, Check: UpdatePublicationNew,
		},
	}
	if !completeUpdateReplacement(full) {
		t.Fatal("complete publication evidence was refused")
	}
	for _, row := range []struct {
		name   string
		remove func(*UpdatePublicationEvidence)
	}{
		{"author", func(e *UpdatePublicationEvidence) { e.Attempt = 0 }},
		{"holds", func(e *UpdatePublicationEvidence) { e.Holds = false }},
		{"pending-attempt", func(e *UpdatePublicationEvidence) { e.Stages.Attempted = false }},
		{"partial-write", func(e *UpdatePublicationEvidence) { e.Stages.PartialWrite = true }},
		{"full-write", func(e *UpdatePublicationEvidence) { e.Stages.FullWrite = false }},
		{"file-sync", func(e *UpdatePublicationEvidence) { e.Stages.FileSynced = false }},
		{"close", func(e *UpdatePublicationEvidence) { e.Stages.Closed = false }},
		{"rename-attempt", func(e *UpdatePublicationEvidence) { e.Stages.RenameTried = false }},
		{"rename", func(e *UpdatePublicationEvidence) { e.Stages.Renamed = false }},
		{"parent-open", func(e *UpdatePublicationEvidence) { e.Stages.ParentOpened = false }},
		{"parent-sync", func(e *UpdatePublicationEvidence) { e.Stages.ParentSynced = false }},
		{"reopen", func(e *UpdatePublicationEvidence) { e.Stages.Reopened = false }},
		{"exact-comparison", func(e *UpdatePublicationEvidence) { e.Stages.Check = UpdatePublicationOld }},
		{"first-error", func(e *UpdatePublicationEvidence) { e.FirstError = ReasonStateIO }},
	} {
		t.Run(row.name, func(t *testing.T) {
			partial := full
			row.remove(&partial)
			if completeUpdateReplacement(partial) {
				t.Fatal("incomplete publication evidence certified replacement")
			}
		})
	}
}

func TestUpdateSwitchCallerCheckKeepsPrior(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*testing.T, updateSwitchFixture) func()
	}{
		{"same-bytes-new-inode", func(t *testing.T, f updateSwitchFixture) func() {
			return changeUpdateHostName(t, f.journal, true)
		}},
		{"same-inode-new-bytes", func(t *testing.T, f updateSwitchFixture) func() {
			managedTestWrite(t, f.journal, switchNamedBytes(t, f.journal)+"\n")
			return func() {}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateSwitchFixture(t)
			err := f.run(t, func(s UpdateSession, _ *updateSession) {
				before := f.ready(t, s, false)
				var restore func()
				defer func() {
					if restore != nil {
						restore()
					}
				}()
				result := f.applyChecks(s, false, before, func() error {
					restore = row.change(t, f)
					return nil
				}, func() error {
					t.Fatal("changed prior reached the final check")
					return nil
				})
				requireSwitchOutcome(t, result, UpdateSwitchUnproved)
				if restore == nil || result.Publication.Stages.RenameTried || result.Publication.FirstError == nil ||
					result.After.handoffRecord == before.handoffRecord {
					t.Fatal("caller check changed the prior journal and publication nevertheless attempted rename")
				}
			})
			managedTestOK(t, err)
		})
	}
}

func TestUpdateSwitchWithLiveGate(t *testing.T) {
	for _, moment := range []struct {
		name string
		step probe.LiveMoment
		next probe.SwitchNext
	}{
		{"intent", probe.BeforeIntent, probe.SwitchGiveUp},
		{"commit", probe.BeforeCommit, probe.SwitchHold},
	} {
		t.Run(moment.name, func(t *testing.T) {
			for _, loss := range []string{"full_refusal", "process_ended", "line_closed", "round_expired", "after_commit"} {
				if loss == "after_commit" && moment.step != probe.BeforeCommit {
					continue
				}
				t.Run(loss, func(t *testing.T) {
					f := newUpdateSwitchFixture(t)
					var refuseFull bool
					var deadline time.Time
					refused := errors.New("recorded process changed")
					var afterRound func()
					var checkAfterRound func()
					gate, programs, kill := switchPublisherGate(t, f.proofBinding, func(ctx context.Context) error {
						deadline, _ = ctx.Deadline()
						if refuseFull {
							return refused
						}
						afterRound = checkAfterRound
						return nil
					}, loss == "process_ended" || loss == "after_commit")
					pair := f.pair
					f.pair = updatePairTestAdapter{pair, func(ctx context.Context, root string) error {
						if afterRound != nil {
							step := afterRound
							afterRound = nil
							step()
						}
						return pair.RevalidatePair(ctx, root)
					}}
					err := f.run(t, func(s UpdateSession, private *updateSession) {
						before := f.ready(t, s, false)
						if moment.step == probe.BeforeCommit {
							intent := f.applyProof(s, false, before, gate.SwitchProof(probe.BeforeIntent))
							requireSwitchOutcome(t, intent, UpdateSwitchReplaced)
							if next := gate.Resolve(probe.BeforeIntent, switchGatePublication(intent.Outcome)); next != probe.SwitchCommit {
								t.Fatalf("intent next step = %v, want commit", next)
							}
							before = intent.After
						}
						old := switchNamedBytes(t, f.journal)
						refuseFull = loss == "full_refusal"
						switch loss {
						case "process_ended":
							checkAfterRound = kill
						case "line_closed":
							checkAfterRound = func() { managedTestOK(t, programs[1].Close()) }
						case "round_expired":
							checkAfterRound = func() { time.Sleep(time.Until(deadline)) }
						}
						if loss == "after_commit" {
							private.switchProbe.at = func(point managedPublicationPoint) error {
								if point == managedRenamed {
									kill()
								}
								return nil
							}
						}
						result := f.applyProof(s, moment.step == probe.BeforeCommit, before, gate.SwitchProof(moment.step))
						next := gate.Resolve(moment.step, switchGatePublication(result.Outcome))
						if loss == "after_commit" {
							requireSwitchOutcome(t, result, UpdateSwitchReplaced)
							if next != probe.SwitchForward {
								t.Fatalf("read-back commit next step = %v, want forward", next)
							}
							return
						}
						requireSwitchOutcome(t, result, UpdateSwitchNotReplaced)
						if result.Publication.Stages.RenameTried || switchNamedBytes(t, f.journal) != old {
							t.Fatal("a refused gate changed the old journal bytes")
						}
						if next != moment.next {
							t.Fatalf("refused switch next step = %v, want %v", next, moment.next)
						}
					})
					managedTestOK(t, err)
				})
			}
		})
	}
}

func TestUpdateSwitchAfterWithdrawal(t *testing.T) {
	for _, row := range []struct {
		name   string
		moment probe.LiveMoment
		next   probe.SwitchNext
	}{
		{"intent", probe.BeforeIntent, probe.SwitchGiveUp},
		{"commit", probe.BeforeCommit, probe.SwitchHold},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateSwitchFixture(t)
			rounds, commit := 0, row.moment == probe.BeforeCommit
			gate, _, _ := switchPublisherGate(t, f.proofBinding, func(context.Context) error {
				rounds++
				return nil
			}, false)
			pair := &updateWithdrawnPair{UpdateOperationPair: f.pair}
			f.pair = pair
			managedTestOK(t, f.run(t, func(s UpdateSession, _ *updateSession) {
				before := f.ready(t, s, false)
				authorRequireSettlement(t, s, before)
				if commit {
					intent := f.applyProof(s, false, before, gate.SwitchProof(probe.BeforeIntent))
					requireSwitchOutcome(t, intent, UpdateSwitchReplaced)
					if next := gate.Resolve(probe.BeforeIntent, switchGatePublication(intent.Outcome)); next != probe.SwitchCommit {
						t.Fatalf("intent before the withdrawal has next step %v, want commit", next)
					}
					before = intent.After
				}
				pair.withdrawn, rounds = true, 0
				result := f.applyProof(s, commit, before, gate.SwitchProof(row.moment))
				next := gate.Resolve(row.moment, switchGatePublication(result.Outcome))
				requireWithdrawnRefusal(t, s, before, result)
				if rounds != 0 {
					t.Fatal("a withdrawn pair still asked the live programs")
				}
				if next != row.next {
					t.Fatalf("switch after a withdrawal has next step %v, want %v", next, row.next)
				}
			}))
		})
	}
}

func switchGatePublication(outcome UpdateSwitchOutcome) probe.SwitchPublication {
	switch outcome {
	case UpdateSwitchNotReplaced:
		return probe.SwitchNotReplaced
	case UpdateSwitchReplaced:
		return probe.SwitchReplaced
	default:
		return probe.SwitchUnproved
	}
}

func switchPublisherGate(t *testing.T, binding update.Binding, checkProcesses func(context.Context) error, child bool) (*probe.SwitchGate, [2]*probe.ProgramLink, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	now := time.Now()
	peer := probe.Peer{Network: "unix", Address: "/candidate/socket"}
	role := probe.LiveRole{Image: "program", Instance: "instance", Attempt: "attempt_abcdefghijklmnop",
		Peer: probe.Peer{Network: peer.Network, Address: probe.AddressFingerprint(peer.Address)}}
	plan := probe.LivePlan{
		Installation: binding.Installation, Operation: binding.Operation, Generation: binding.Generation,
		Candidate: probe.Candidate{Identity: binding.CandidateData, Database: "private_db", Role: "proof_reader",
			DefaultAccount: "99d3d288-9be3-4d78-88ef-e8160d3aaf59", Marker: "update-ABCDEFGHIJKLMNOPQRSTUVWXYZ"},
		Core: 18, Sync: 9, PostmasterStart: 1730000000000000,
		Server: role, Worker: role, DeliveryDeadline: now.Add(3 * time.Second), HoldDeadline: now.Add(9 * time.Second),
		SampleLimit: time.Second,
	}
	plan.Worker.Instance, plan.Worker.Attempt = "worker-instance", "attempt_bcdefghijklmnopq"
	judge, reason := probe.NewLiveJudge(plan, rand.Reader)
	if reason != probe.LiveOK {
		t.Fatalf("live plan refused: %v", reason)
	}
	var lines [2]*probe.UpdateLink
	var programs [2]*probe.ProgramLink
	for i, role := range [...]string{probe.ServerRole, probe.WorkerRole} {
		grant, _ := judge.Grant(role)
		line, file, err := probe.NewLink()
		managedTestOK(t, err)
		t.Cleanup(func() { _ = line.Close() })
		program, err := probe.OpenProgramLink(file, grant.Binding)
		managedTestOK(t, err)
		t.Cleanup(func() { _ = program.Close() })
		channel := program.Channel()
		managedTestOK(t, line.SendGrant(ctx, grant, func(_, _ uint64) bool { return true }))
		_, err = channel.TakeGrant(ctx)
		managedTestOK(t, err)
		proof := probe.Proof{Candidate: plan.Candidate.Identity, Marker: plan.Candidate.Marker, Peer: peer,
			Database: plan.Candidate.Database, Role: plan.Candidate.Role, SessionRole: plan.Candidate.Role, ReadOnly: true,
			BackendPID: 123 + int64(i), PostmasterStart: plan.PostmasterStart, Core: plan.Core, Sync: plan.Sync,
			DefaultAccount: plan.Candidate.DefaultAccount}
		answer := probe.Answer{Version: probe.Version, Binding: grant.Binding, Process: grant.Binding.Process, Proof: proof}
		managedTestOK(t, channel.SendAnswer(ctx, answer))
		accepted, err := line.ReceiveAnswer(ctx)
		managedTestOK(t, err)
		if reason := judge.AcceptAnswer(role, accepted, time.Now()); reason != probe.LiveOK {
			t.Fatalf("proof answer refused: %v", reason)
		}
		lines[i], programs[i] = line, program
		go switchPublisherProgram(ctx, channel, answer)
	}
	pid, kill := os.Getpid(), func() {}
	if child {
		command := exec.CommandContext(ctx, "/bin/cat")
		stdin, err := command.StdinPipe()
		managedTestOK(t, err)
		managedTestOK(t, command.Start())
		pid = command.Process.Pid
		kill = func() {
			if command.ProcessState == nil {
				_ = command.Process.Kill()
				_ = stdin.Close()
				_ = command.Wait()
			}
		}
		t.Cleanup(kill)
	}
	var handles [3]*os.File
	for i, process := range [...]int{pid, os.Getpid(), os.Getpid()} {
		fd, err := unix.PidfdOpen(process, 0)
		managedTestOK(t, err)
		handle := os.NewFile(uintptr(fd), "switch process")
		t.Cleanup(func() { _ = handle.Close() })
		handles[i] = handle
	}
	gate, err := probe.NewSwitchGate(ctx, judge, binding, lines[0], lines[1], handles, checkProcesses)
	managedTestOK(t, err)
	t.Cleanup(func() { gate.Abandon() })
	return gate, programs, kill
}

func switchPublisherProgram(ctx context.Context, channel probe.Channel, answer probe.Answer) {
	p := answer.Proof
	for seq := uint64(1); ; seq++ {
		request, err := channel.NextRequest(ctx)
		if err != nil || request.Kind != probe.RequestSample {
			return
		}
		sample := probe.Sample{Version: answer.Version, Binding: answer.Binding, Round: request.Round, Sequence: seq,
			BackendPID: p.BackendPID, PostmasterStart: p.PostmasterStart, Marker: p.Marker, Database: p.Database,
			Role: p.Role, SessionRole: p.SessionRole, ReadOnly: p.ReadOnly}
		if channel.SendSample(ctx, sample) != nil {
			return
		}
	}
}
