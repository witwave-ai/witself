//go:build linux

package trust

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUpdateHandoffBudgetPublication(t *testing.T) {
	for _, staged := range []bool{false, true} {
		for index, name := range []string{"S", "I", "C", "X"} {
			t.Run(fmt.Sprintf("staged=%t/%s", staged, name), func(t *testing.T) {
				fixture := newUpdatePublicationFixture(t, UpdatePublicationHandoff)
				prior, err := loadHandoff(fixture.root)
				managedTestOK(t, err)
				delete(prior.Generations, updateReadActivating)
				target := updateReadStaged
				anchor := prior.Generations[target].StagingAnchor
				if !staged {
					delete(prior.Generations, target)
				}
				prior.Revision = 98 // Exercise the change in encoded revision width.
				managedTestOK(t, fixtureSaveHandoff(t, fixture.root, &prior))
				fixture.previous, err = os.ReadFile(fixture.named)
				managedTestOK(t, err)
				member := HandoffHostMember{Generation: target, Document: anchor.Document, Path: "bin/host", Role: "service_host", Digest: bridgeTestDigest("f"), Size: 17}
				binding := bridgeTestDigest("1")
				managedTestOK(t, fixture.session(t, nil, func(session *updateSession) error {
					observation, err := session.observe()
					managedTestOK(t, err)
					sizes, err := MeasureUpdateHandoff(observation, member, anchor, binding)
					managedTestOK(t, err)
					t.Run("revision", func(t *testing.T) {
						if sizes.Revision != prior.Revision {
							t.Fatalf("observed revision = %d, want %d", sizes.Revision, prior.Revision)
						}
					})
					t.Run("rows", func(t *testing.T) {
						if sizes.Rows != 5 {
							t.Fatalf("staged rows = %d, want 5", sizes.Rows)
						}
					})
					source := HandoffPredecessor{Generation: updateReadActivated, Revision: prior.Generations[updateReadActivated].Revision}
					previous := fixture.previous
					publish := func(journal HandoffJournal) {
						t.Helper()
						next, err := encodeHandoffJournal(journal)
						managedTestOK(t, err)
						evidence := session.publishUpdateRecord(UpdatePublicationHandoff, previous, next, managedPublicationProbe{})
						managedTestOK(t, evidence.FirstError)
						if evidence.Stages.Check != UpdatePublicationNew {
							t.Fatal("handoff publication did not reopen its new image")
						}
						previous = next
					}
					image := prior
					if !staged {
						image, err = HandoffUpdateStage(image, target, anchor)
						managedTestOK(t, err)
						publish(image)
					}
					if index >= 1 {
						image, err = HandoffUpdateIntent(image, source, target, binding)
						managedTestOK(t, err)
						publish(image)
					}
					switch name {
					case "C":
						// Supply a longest-form receipt independently of the budget.
						at, err := time.Parse(time.RFC3339Nano, "9999-12-31T23:59:59.999999999-23:59")
						managedTestOK(t, err)
						receipt := ActivationReceipt{Version: 1, Generation: target, ActivatedAt: at,
							Host:     filepath.Join(fixture.root, "payload", target, "service_host", "bin", "host"),
							Identity: HostIdentity{Device: math.MaxUint64, Inode: math.MaxUint64, Size: 17, Digest: member.Digest}}
						image, err = HandoffUpdateCommit(image, source, target, binding, fixture.root, receipt, member)
						managedTestOK(t, err)
						publish(image)
					case "X":
						image, err = HandoffUpdateFault(image, source, target, binding)
						managedTestOK(t, err)
						publish(image)
					}
					published, err := os.ReadFile(fixture.named)
					managedTestOK(t, err)
					if sizes.Images[index] != uint64(len(published)) {
						t.Fatalf("image %s budget = %d bytes, published %d", name, sizes.Images[index], len(published))
					}
					return nil
				}))
			})
		}
	}
}

func TestUpdateHandoffBudgetRefusals(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*switchTestInput)
		want   Reason
	}{
		{"member_size", func(x *switchTestInput) { x.member.Size = MaxArchiveBytes + 1 }, ReasonPayloadIdentity},
		{"member_path", func(x *switchTestInput) { x.member.Path = "bin/../host" }, ReasonPayloadIdentity},
		{"member_digest", func(x *switchTestInput) { x.member.Digest = "unobserved" }, ReasonPayloadIdentity},
		{"staged_anchor", func(x *switchTestInput) { x.anchor.Installed = bridgeTestDigest("9") }, ReasonHandoffTransition},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := switchTestFixture(t.TempDir(), "I")
			test.change(&input)
			observation := UpdateObservation{Root: input.root, Activated: input.source.Generation, Journal: input.prior}
			if got, err := MeasureUpdateHandoff(observation, input.member, input.anchor, input.binding); err != test.want || got != (UpdateHandoffSizes{}) {
				t.Fatalf("budget refusal gave sizes %v and reason %v, want %v", got, err, test.want)
			}
		})
	}
}

func switchEntryLimitPath(generation, role string, extra int) string {
	prefix := strings.Repeat(strings.Repeat("a", 199)+"/", 4)
	length := 1024 + extra - len(installationEntryText(generation, role+"/"))
	return prefix + strings.Repeat("b", length-len(prefix))
}

func TestUpdateHandoffBudgetEntryShape(t *testing.T) {
	for _, extra := range []int{0, 1} {
		t.Run(fmt.Sprintf("entry_bytes_%d", 1024+extra), func(t *testing.T) {
			input := switchTestFixture(t.TempDir(), "I")
			member := input.member
			member.Path = switchEntryLimitPath(member.Generation, member.Role, extra)
			if !ValidPath(member.Path) || len(installationEntryText(member.Generation, member.Role+"/"+member.Path)) != 1024+extra {
				t.Fatal("fixture did not supply a valid member at the requested entry length")
			}
			observation := UpdateObservation{Root: input.root, Activated: input.source.Generation, Journal: input.prior}
			sizes, err := MeasureUpdateHandoff(observation, member, input.anchor, input.binding)
			if extra == 0 {
				managedTestOK(t, err)
				return
			}
			if sizes != (UpdateHandoffSizes{}) || err != ReasonPayloadIdentity {
				t.Fatalf("budget admitted an unpublishable entry: %v", err)
			}
		})
	}
}

func budgetTrustFixture(t *testing.T) (prior, next StateSnapshot, root PublicKey, anchor HandoffAnchor) {
	t.Helper()
	rootKey, root := verifierFixtureKey(t, "root-a")
	releaseKey, release := verifierFixtureKey(t, "release-1")
	state := NewMemoryState()
	verifier := NewVerifier(verifierOptions(root, state))
	verifierDelegate(t, verifier, rootKey, release, nil)
	set := verifierFixtureSet()
	accept := func() []byte {
		document, envelope := verifierSign(t, set, "component_set", releaseKey)
		parsed, err := ParseComponentSet(document)
		managedTestOK(t, err)
		verifierAssertReason(t, verifier.AcceptSet(document, envelope, parsed.Platforms[0].Components), ReasonAccepted)
		return document
	}
	accept()
	prior, err := state.Load()
	managedTestOK(t, err)
	set.ReleaseSequence, set.ReleaseTag, set.Rollback.AllowedTargets = 2, "v2.0.0", []uint64{1}
	document := accept()
	next, err = state.Load()
	managedTestOK(t, err)
	digest := digestBytes(document)
	return prior, next, root, HandoffAnchor{Document: digest, Installed: installedCommitment(next.Installed[digest])}
}

func TestUpdateTrustBudgetPublication(t *testing.T) {
	prior, next, root, anchor := budgetTrustFixture(t)
	fixture := newUpdatePublicationFixture(t, UpdatePublicationTrustState)
	journal := HandoffJournal{Generations: map[string]HandoffRecord{}}
	managedTestOK(t, fixtureSaveHandoff(t, fixture.root, &journal))
	updateReadWriteState(t, fixture.root, prior)
	var err error
	fixture.previous, err = os.ReadFile(fixture.named)
	managedTestOK(t, err)
	managedTestOK(t, fixture.session(t, nil, func(session *updateSession) error {
		observation, err := session.observe()
		managedTestOK(t, err)
		got, err := MeasureUpdateTrust(observation, next, []PublicKey{root}, anchor)
		managedTestOK(t, err)
		encoded, err := json.Marshal(next)
		managedTestOK(t, err)
		evidence := session.publishUpdateRecord(UpdatePublicationTrustState, fixture.previous, encoded, managedPublicationProbe{})
		managedTestOK(t, evidence.FirstError)
		if evidence.Stages.Check != UpdatePublicationNew {
			t.Fatal("trust publication did not reopen its new image")
		}
		published, err := os.ReadFile(fixture.named)
		managedTestOK(t, err)
		if got != uint64(len(published)) {
			t.Fatalf("trust budget = %d bytes, published %d", got, len(published))
		}
		return nil
	}))
}

func TestUpdateTrustBudgetRefusals(t *testing.T) {
	prior, next, root, anchor := budgetTrustFixture(t)
	rotated := ProductionRoots()[0]
	useRotatedRoot := func(state *StateSnapshot, previous string) {
		state.Root = rotated
		state.RootHistory = append(state.RootHistory, previous, rotated.KeyID)
		state.RootSequence, state.Delegation.RootSequence = 3, 3
	}
	for _, test := range []struct {
		name   string
		change func(*StateSnapshot, *StateSnapshot)
	}{
		{"missing_observation", func(p, _ *StateSnapshot) { *p = StateSnapshot{} }},
		{"missing_projection", func(_, n *StateSnapshot) { n.FormatVersion = 0 }},
		{"missing_target", func(_, n *StateSnapshot) { delete(n.Installed, anchor.Document) }},
		{"short_root_history", func(p, n *StateSnapshot) {
			useRotatedRoot(p, bridgeTestDigest("1"))
			n.DelegationSequence, n.Delegation.DelegationSequence = 2, 2
		}},
		{"replaced_root_history", func(p, n *StateSnapshot) {
			useRotatedRoot(p, bridgeTestDigest("1"))
			useRotatedRoot(n, bridgeTestDigest("2"))
		}},
		{"lower_delegation", func(p, _ *StateSnapshot) { p.DelegationSequence, p.Delegation.DelegationSequence = 2, 2 }},
		{"changed_delegation_digest", func(p, _ *StateSnapshot) { p.DelegationDigest = bridgeTestDigest("1") }},
		{"changed_delegation_record", func(p, _ *StateSnapshot) { p.Delegation.ExpiresAt = "2028-01-01T00:00:00Z" }},
		{"missing_retained", func(p, n *StateSnapshot) {
			for document := range p.Installed {
				delete(n.Installed, document)
			}
		}},
		{"changed_retained_release", func(p, n *StateSnapshot) {
			release := n.Releases["stable"]
			release.AllowedTargets = nil
			p.Releases["stable"] = release
		}},
		{"lower_release", func(p, n *StateSnapshot) {
			release := n.Releases["stable"]
			release.Sequence++
			p.Releases["stable"] = release
		}},
		{"profile_limit", func(_, n *StateSnapshot) {
			release := n.Releases["stable"]
			release.Tag = "v" + strings.Repeat("1", MaxAuthorityBytes) + ".0.0"
			n.Releases["stable"] = release
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			p, n := cloneState(prior), cloneState(next)
			test.change(&p, &n)
			got, err := MeasureUpdateTrust(UpdateObservation{Trust: p}, n, []PublicKey{root}, anchor)
			if err != ReasonStateInvalid || got != 0 {
				t.Fatalf("trust refusal returned %d bytes, reason %v", got, err)
			}
		})
	}
}

func TestUpdateTrustBudgetByteLimit(t *testing.T) {
	prior, next, root, anchor := budgetTrustFixture(t)
	encodedSize := func() int {
		t.Helper()
		data, err := json.Marshal(next)
		managedTestOK(t, err)
		return len(data)
	}
	adjust := digestBytes([]byte("trust byte boundary adjustment"))
	record := next.Installed[anchor.Document]
	next.Installed[adjust] = record
	base := encodedSize()
	filler := record
	filler.ReleaseTag = "v" + strings.Repeat("1", 3000) + ".0.0"
	next.Installed[digestBytes([]byte("trust byte boundary first"))] = filler
	increment := encodedSize() - base
	fillers, slack := (maxStateBytes-base)/increment, (maxStateBytes-base)%increment
	for index := 1; index < fillers; index++ {
		next.Installed[digestBytes(fmt.Appendf(nil, "trust byte boundary %d", index))] = filler
	}
	for _, row := range []struct {
		name string
		add  int
		err  error
	}{
		{"at_limit", 0, nil},
		{"past_limit", 1, ReasonStateInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			record.ReleaseTag = "v" + strings.Repeat("1", 1+slack+row.add) + ".0.0"
			next.Installed[adjust] = record
			if wire := encodedSize(); wire != maxStateBytes+row.add {
				t.Fatalf("byte limit fixture = %d bytes, want %d", wire, maxStateBytes+row.add)
			}
			got, err := MeasureUpdateTrust(UpdateObservation{Trust: prior}, next, []PublicKey{root}, anchor)
			if err != row.err || (err == nil && got != maxStateBytes) || (err != nil && got != 0) {
				t.Fatalf("byte limit returned %d bytes and reason %v, want reason %v", got, err, row.err)
			}
		})
	}
}
