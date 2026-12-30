package bridge

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

const (
	bridgeSource = "stable-2-2222222222222222"
	bridgeTarget = "stable-3-3333333333333333"
	bridgeOther  = "stable-1-1111111111111111"
)

// This fixture models stored acceptance records independently of the writer.
func bridgeAnchor(state trust.StateSnapshot, digit string, sequence uint64) trust.HandoffAnchor {
	record := trust.InstalledRecord{EnvelopeDigest: strings.Repeat(digit, 64), KeyID: "key",
		RootSequence: 5, DelegationSequence: 8, ReleaseSequence: sequence, ReleaseTag: fmt.Sprintf("v%d", sequence),
		OS: "linux", Arch: "amd64", IssuedAt: "2026-01-01T00:00:00Z", ExpiresAt: "2027-01-01T00:00:00Z"}
	var preimage []byte
	writeText := func(value string) {
		preimage = binary.BigEndian.AppendUint64(preimage, uint64(len(value)))
		preimage = append(preimage, value...)
	}
	for _, value := range []string{"witself.localcell.staging_anchor.installed.v1", record.EnvelopeDigest, record.KeyID} {
		writeText(value)
	}
	for _, value := range []uint64{record.RootSequence, record.DelegationSequence, record.ReleaseSequence} {
		preimage = binary.BigEndian.AppendUint64(preimage, value)
	}
	for _, value := range []string{record.ReleaseTag, record.OS, record.Arch, record.IssuedAt, record.ExpiresAt} {
		writeText(value)
	}
	digest := sha256.Sum256(preimage)
	document := strings.Repeat(digit, 64)
	state.Installed[document] = record
	return trust.HandoffAnchor{Document: document, Installed: hex.EncodeToString(digest[:])}
}

func bridgeMember(name string, anchor trust.HandoffAnchor) trust.HandoffHostMember {
	return trust.HandoffHostMember{Generation: name, Document: anchor.Document, Path: "bin/host",
		Role: "service_host", Digest: strings.Repeat("d", 64), Size: 20}
}

func bridgeReceipt(root string, member trust.HandoffHostMember) *trust.ActivationReceipt {
	return &trust.ActivationReceipt{Version: 1, Generation: member.Generation,
		Host:        filepath.Join(root, "payload", member.Generation, member.Role, filepath.FromSlash(member.Path)),
		Identity:    trust.HostIdentity{Size: int64(member.Size), Digest: member.Digest},
		ActivatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}

func bridgeFixture(meaning update.HandoffMeaning, prestaged bool) (HandoffPlan, trust.HandoffJournal, HandoffEvidence) {
	root := "/install"
	if runtime.GOOS == "windows" {
		root = `C:\install`
	}
	return bridgeFixtureAt(meaning, prestaged, root)
}

func bridgeFixtureAt(meaning update.HandoffMeaning, prestaged bool, root string) (HandoffPlan, trust.HandoffJournal, HandoffEvidence) {
	evidence := HandoffEvidence{
		Root:  root,
		Trust: trust.StateSnapshot{RootSequence: 5, DelegationSequence: 8, Installed: make(map[string]trust.InstalledRecord)},
	}
	source := bridgeAnchor(evidence.Trust, "2", 2)
	target := bridgeAnchor(evidence.Trust, "3", 3)
	foreign := bridgeAnchor(evidence.Trust, "1", 1)
	evidence.Source, evidence.Target = bridgeMember(bridgeSource, source), bridgeMember(bridgeTarget, target)
	earlier := strings.Repeat("e", 64)
	old := trust.HandoffJournal{Version: 2, Revision: 12, Generations: map[string]trust.HandoffRecord{
		bridgeOther:  {State: "superseded", Revision: 3, Receipt: bridgeReceipt(evidence.Root, bridgeMember(bridgeOther, foreign)), Predecessor: &trust.HandoffPredecessor{}, StagingAnchor: foreign},
		bridgeSource: {State: "activated", Revision: 7, Receipt: bridgeReceipt(evidence.Root, evidence.Source), Predecessor: &trust.HandoffPredecessor{Generation: bridgeOther, Revision: 3}, UpdateBinding: &earlier, StagingAnchor: source},
	}}
	staged := trust.HandoffRecord{State: "staged", StagingAnchor: target}
	if prestaged {
		old.Generations[bridgeTarget] = staged
	}
	plan := HandoffPlan{Old: old, Source: bridgeSource, Target: bridgeTarget, TargetAnchor: target, Limit: 15}
	current := old
	current.Generations = maps.Clone(old.Generations)
	// Detach the independent observed row pointers for single-member mutations.
	for name, row := range current.Generations {
		if row.Receipt != nil {
			row.Receipt = new(*row.Receipt)
		}
		if row.Predecessor != nil {
			row.Predecessor = new(*row.Predecessor)
		}
		if row.UpdateBinding != nil {
			row.UpdateBinding = new(*row.UpdateBinding)
		}
		current.Generations[name] = row
	}
	if meaning >= update.HandoffOwnStaged && !prestaged {
		current.Revision++
		current.Generations[bridgeTarget] = staged
	}
	if meaning >= update.HandoffActivating {
		evidence.Count = 16
		evidence.Binding = update.Binding{Intent: "intent", Installation: "install", Operation: "update", Generation: 8,
			HealthLink: "health", HealthRevision: 16, HealthProof: strings.Repeat("f", 64), CandidateData: "data"}
		binding := update.BindingCommitment(evidence.Binding)
		staged.State, staged.UpdateBinding = "activating", &binding
		staged.Predecessor = &trust.HandoffPredecessor{Generation: bridgeSource, Revision: 7}
		current.Generations[bridgeTarget] = staged
		current.Revision++
	}
	if meaning == update.HandoffCommitted || meaning == update.HandoffFaulted {
		current.Revision++
		staged.State = "faulted"
		if meaning == update.HandoffCommitted {
			oldRow := current.Generations[bridgeSource]
			oldRow.State = "superseded"
			current.Generations[bridgeSource] = oldRow
			staged.State, staged.Revision = "activated", current.Revision
			staged.Receipt = bridgeReceipt(evidence.Root, evidence.Target)
			evidence.Receipt = new(*staged.Receipt)
		}
		current.Generations[bridgeTarget] = staged
	}
	return plan, current, evidence
}

func TestBridgeHandoffMeaningMatrix(t *testing.T) {
	for _, row := range []struct {
		name           string
		meaning        update.HandoffMeaning
		prestaged      bool
		minimum, limit uint64
	}{
		{"old", update.HandoffOld, false, 0, 9}, {"pre-staged", update.HandoffPreStaged, true, 0, 16},
		{"own-S", update.HandoffOwnStaged, false, 9, 16}, {"I", update.HandoffActivating, false, 16, 16},
		{"C", update.HandoffCommitted, false, 16, 18}, {"X", update.HandoffFaulted, false, 16, 16},
		{"pre-staged-I", update.HandoffActivating, true, 16, 16}, {"pre-staged-C", update.HandoffCommitted, true, 16, 18},
		{"pre-staged-X", update.HandoffFaulted, true, 16, 16},
	} {
		for count := range uint64(19) {
			t.Run(fmt.Sprintf("%s/%02d", row.name, count), func(t *testing.T) {
				plan, journal, evidence := bridgeFixture(row.meaning, row.prestaged)
				evidence.Count = count
				result, reason := Handoff(plan, journal, evidence)
				selection := result.Projection()
				if count < row.minimum || count > row.limit {
					if reason != RefusedProgress || selection != (update.HandoffSelection{}) {
						t.Fatalf("inadmissible journal/count accepted or wrong reason %q", reason)
					}
					return
				}
				if reason != "" || selection.Meaning != row.meaning || selection.Count != count || selection.Continuous {
					t.Fatalf("allowed journal/count got meaning %d, count %d, reason %q", selection.Meaning, selection.Count, reason)
				}
			})
		}
	}
}

func TestBridgeHandoffIndependentPrevious(t *testing.T) {
	for _, row := range []struct {
		name              string
		meaning, previous update.HandoffMeaning
		prestaged         bool
	}{
		{"O", update.HandoffOld, 0, false}, {"pre-staged-O", update.HandoffPreStaged, 0, true},
		{"S", update.HandoffOwnStaged, update.HandoffOld, false}, {"I", update.HandoffActivating, update.HandoffOwnStaged, false},
		{"pre-staged-I", update.HandoffActivating, update.HandoffPreStaged, true}, {"C", update.HandoffCommitted, update.HandoffActivating, false},
		{"X", update.HandoffFaulted, update.HandoffActivating, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			plan, observed, evidence := bridgeFixture(row.meaning, row.prestaged)
			evidence.Count = 16
			switch row.meaning {
			case update.HandoffOld, update.HandoffPreStaged:
				evidence.Count = 0
			case update.HandoffOwnStaged:
				evidence.Count = 9
			}
			var before trust.HandoffJournal
			var expected string
			if row.previous != 0 {
				_, before, _ = bridgeFixture(row.previous, row.prestaged)
				var err error
				expected, err = trust.HandoffCanonical(before)
				if err != nil {
					t.Fatal("invalid before fixture")
				}
			}
			evidence.Before = &before
			bridge, reason := Handoff(plan, observed, evidence)
			selection := bridge.Projection()
			_, gotBefore, foreign := bridge.Images()
			if reason != "" || !selection.Continuous || gotBefore != expected || selection.Previous.Revision != before.Revision ||
				!strings.Contains(foreign, bridgeOther) || strings.Contains(foreign, bridgeTarget) {
				t.Fatalf("wrong before-image: reason %q", reason)
			}
		})
	}
}

func TestBridgeHandoffBuiltSwitchImages(t *testing.T) {
	for _, row := range []struct {
		name              string
		meaning, previous update.HandoffMeaning
		prestaged         bool
	}{
		{"absent/S", update.HandoffOwnStaged, update.HandoffOld, false},
		{"absent/I", update.HandoffActivating, update.HandoffOwnStaged, false},
		{"absent/C", update.HandoffCommitted, update.HandoffActivating, false},
		{"absent/X", update.HandoffFaulted, update.HandoffActivating, false},
		{"pre-staged/I", update.HandoffActivating, update.HandoffPreStaged, true},
		{"pre-staged/C", update.HandoffCommitted, update.HandoffActivating, true},
		{"pre-staged/X", update.HandoffFaulted, update.HandoffActivating, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			plan, _, evidence := bridgeFixture(row.meaning, row.prestaged)
			_, prior, _ := bridgeFixture(row.previous, row.prestaged)
			wantPrevious, err := trust.HandoffCanonical(prior)
			if err != nil {
				t.Fatal("invalid prior fixture")
			}
			source := trust.HandoffPredecessor{Generation: plan.Source, Revision: prior.Generations[plan.Source].Revision}
			binding := update.BindingCommitment(evidence.Binding)
			var built trust.HandoffJournal
			switch row.meaning {
			case update.HandoffOwnStaged:
				evidence.Count = 9
				built, err = trust.HandoffUpdateStage(prior, plan.Target, plan.TargetAnchor)
			case update.HandoffActivating:
				built, err = trust.HandoffUpdateIntent(prior, source, plan.Target, binding)
			case update.HandoffCommitted:
				built, err = trust.HandoffUpdateCommit(prior, source, plan.Target, binding, evidence.Root, *evidence.Receipt, evidence.Target)
			case update.HandoffFaulted:
				built, err = trust.HandoffUpdateFault(prior, source, plan.Target, binding)
			}
			if err != nil {
				t.Fatal("builder refused its prior fixture", err)
			}
			result, reason := Handoff(plan, built, evidence)
			selection := result.Projection()
			if reason != "" || selection.Meaning != row.meaning || selection.Continuous {
				t.Fatalf("fresh bridge got meaning %d and reason %q, want meaning %d", selection.Meaning, reason, row.meaning)
			}
			_, previous, _ := result.Images()
			if previous != wantPrevious {
				t.Fatal("fresh bridge rebuilt a different prior journal")
			}
		})
	}
}

func TestBridgeHandoffCommitAndDiscardRevision(t *testing.T) {
	for _, row := range []struct {
		name      string
		prestaged bool
	}{{"staged-by-update", false}, {"already-staged", true}} {
		t.Run(row.name, func(t *testing.T) {
			plan, intent, evidence := bridgeFixture(update.HandoffActivating, row.prestaged)
			claim := *intent.Generations[plan.Target].Predecessor
			binding := *intent.Generations[plan.Target].UpdateBinding
			receipt := bridgeReceipt(evidence.Root, evidence.Target)
			committed, err := trust.HandoffUpdateCommit(intent, claim, plan.Target, binding, evidence.Root, *receipt, evidence.Target)
			if err != nil {
				t.Fatal("could not build commit", err)
			}
			discarded, err := trust.HandoffUpdateFault(intent, claim, plan.Target, binding)
			if err != nil {
				t.Fatal("could not build discard", err)
			}
			evidence.Receipt, evidence.Before = receipt, &intent
			if _, reason := Handoff(plan, committed, evidence); reason != "" {
				t.Fatalf("commit refused: %q", reason)
			}
			evidence.Receipt = nil
			if _, reason := Handoff(plan, discarded, evidence); reason != "" {
				t.Fatalf("discard refused: %q", reason)
			}
			if committed.Generations[plan.Target].Revision != discarded.Revision || discarded.Generations[plan.Target].Revision != 0 {
				t.Fatal("discard revision must match the lost activation with no activation of its own")
			}
		})
	}
}

func TestBridgeHandoffReceiptIdentity(t *testing.T) {
	plan, journal, evidence := bridgeFixture(update.HandoffCommitted, false)
	result, reason := Handoff(plan, journal, evidence)
	if reason != "" {
		t.Fatalf("commit fixture refused: %q", reason)
	}
	selection := result.Projection()
	if want := trust.HandoffReceiptIdentity(evidence.Receipt); want == "" || selection.Current.Target.Receipt != want {
		t.Fatal("committed target does not carry the shared receipt identity")
	}
	if selection.Receipt != trust.HandoffReceiptIdentity(evidence.Receipt) {
		t.Fatal("selection omitted the independently read receipt identity")
	}
	if selection.Revision != journal.Revision || selection.Current.Revision != journal.Revision {
		t.Fatal("selection does not carry the observed journal revision")
	}
	if selection.Previous.Target.Receipt != "" {
		t.Fatal("activating target has a receipt identity")
	}
}

type bridgeMutation func(*HandoffPlan, *trust.HandoffJournal, *HandoffEvidence)

func bridgeChangeRow(name string, mutate func(*trust.HandoffRecord)) bridgeMutation {
	return func(_ *HandoffPlan, journal *trust.HandoffJournal, _ *HandoffEvidence) {
		row := journal.Generations[name]
		mutate(&row)
		journal.Generations[name] = row
	}
}

func TestBridgeHandoffRejections(t *testing.T) {
	for _, row := range []struct {
		name   string
		reason Reason
		change bridgeMutation
	}{
		{"anchor-document-shape", RefusedAnchorPresence, bridgeChangeRow(bridgeOther, func(r *trust.HandoffRecord) { r.StagingAnchor.Document = "" })},
		{"anchor-installed-shape", RefusedAnchorPresence, bridgeChangeRow(bridgeOther, func(r *trust.HandoffRecord) { r.StagingAnchor.Installed = "" })},
		{"anchor-document-match", RefusedAnchorAdmission, bridgeChangeRow(bridgeOther, func(r *trust.HandoffRecord) { r.StagingAnchor.Document = strings.Repeat("a", 64) })},
		{"anchor-installed-match", RefusedAnchorAdmission, bridgeChangeRow(bridgeOther, func(r *trust.HandoffRecord) { r.StagingAnchor.Installed = strings.Repeat("a", 64) })},
		{"root-floor", RefusedAnchorAdmission, func(_ *HandoffPlan, _ *trust.HandoffJournal, e *HandoffEvidence) { e.Trust.RootSequence-- }},
		{"delegation-floor", RefusedAnchorAdmission, func(_ *HandoffPlan, _ *trust.HandoffJournal, e *HandoffEvidence) { e.Trust.DelegationSequence-- }},
		{"current-own-revision", RefusedOwnRevision, bridgeChangeRow(bridgeTarget, func(r *trust.HandoffRecord) { r.Revision-- })},
		{"history-own-revision", RefusedOwnRevision, bridgeChangeRow(bridgeOther, func(r *trust.HandoffRecord) { r.Revision = 15 })},
		{"absent-predecessor", RefusedPredecessor, bridgeChangeRow(bridgeOther, func(r *trust.HandoffRecord) { r.Predecessor = nil })},
		{"wrong-predecessor", RefusedPredecessor, bridgeChangeRow(bridgeTarget, func(r *trust.HandoffRecord) { r.Predecessor.Revision-- })},
		{"candidate-data", RefusedBinding, func(_ *HandoffPlan, _ *trust.HandoffJournal, e *HandoffEvidence) {
			e.Binding.CandidateData = "different"
		}},
		{"empty-binding-proof", RefusedBinding, func(_ *HandoffPlan, j *trust.HandoffJournal, e *HandoffEvidence) {
			e.Binding.HealthProof = ""
			*j.Generations[bridgeTarget].UpdateBinding = update.BindingCommitment(e.Binding)
		}},
		{"actual-history-state", RefusedPreservation, bridgeChangeRow(bridgeOther, func(r *trust.HandoffRecord) { r.State = "retired" })},
		{"actual-history-receipt", RefusedPreservation, bridgeChangeRow(bridgeOther, func(r *trust.HandoffRecord) { r.Receipt.Args = []string{} })},
		{"source-receipt", RefusedPreservation, bridgeChangeRow(bridgeSource, func(r *trust.HandoffRecord) { r.Receipt.Identity.Inode++ })},
		{"target-receipt", RefusedPreservation, bridgeChangeRow(bridgeTarget, func(r *trust.HandoffRecord) { r.Receipt.Args = []string{} })},
		{"earlier-binding", RefusedPreservation, bridgeChangeRow(bridgeSource, func(r *trust.HandoffRecord) { *r.UpdateBinding = strings.Repeat("a", 64) })},
		{"signed-entry", RefusedAnchorAdmission, func(_ *HandoffPlan, _ *trust.HandoffJournal, e *HandoffEvidence) {
			e.Target.Document = strings.Repeat("a", 64)
		}},
		{"continuous-before", RefusedPreservation, func(_ *HandoffPlan, _ *trust.HandoffJournal, e *HandoffEvidence) { e.Before = &trust.HandoffJournal{} }},
		{"extra-refresh", RefusedOwnRevision, func(_ *HandoffPlan, j *trust.HandoffJournal, e *HandoffEvidence) {
			j.Revision++
			r := j.Generations[bridgeTarget]
			r.Receipt.ActivatedAt = r.Receipt.ActivatedAt.Add(time.Second)
			e.Receipt = new(*r.Receipt)
		}},
		{"rewritten-commit-revision", RefusedPreservation, func(_ *HandoffPlan, j *trust.HandoffJournal, _ *HandoffEvidence) {
			j.Revision++
			r := j.Generations[bridgeTarget]
			r.Revision++
			j.Generations[bridgeTarget] = r
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			plan, journal, evidence := bridgeFixture(update.HandoffCommitted, false)
			row.change(&plan, &journal, &evidence)
			bridge, reason := Handoff(plan, journal, evidence)
			if reason != row.reason || bridge.Projection() != (update.HandoffSelection{}) {
				t.Fatalf("got reason %q and selection meaning %d, want reason %q and no evidence", reason, bridge.Projection().Meaning, row.reason)
			}
		})
	}
}

func TestBridgeHandoffOperationIdentifier(t *testing.T) {
	for _, row := range []struct {
		name, operation string
		generation      uint64
		reason          Reason
	}{
		{"minimum", "a", 2, ""},
		{"maximum", strings.Repeat("aZ0-_", 25) + "z9_", math.MaxInt, ""},
		{"empty", "", 2, RefusedBinding},
		{"too-long", strings.Repeat("a", 129), 2, RefusedBinding},
		{"invalid-character", "op.1", 2, RefusedBinding},
		{"generation-zero", "op", 0, RefusedBinding},
		{"reserved-generation", "op", 1, RefusedBinding},
		{"generation-above-max-int", "op", uint64(math.MaxInt) + 1, RefusedBinding},
	} {
		t.Run(row.name, func(t *testing.T) {
			plan, journal, evidence := bridgeFixture(update.HandoffCommitted, false)
			evidence.Binding.Operation, evidence.Binding.Generation = row.operation, row.generation
			*journal.Generations[bridgeTarget].UpdateBinding = update.BindingCommitment(evidence.Binding)
			bridge, reason := Handoff(plan, journal, evidence)
			meaning := bridge.Projection().Meaning
			wantMeaning := update.HandoffCommitted
			if row.reason != "" {
				wantMeaning = 0
			}
			if reason != row.reason || meaning != wantMeaning {
				t.Fatalf("got reason %q and meaning %d, want reason %q and meaning %d", reason, meaning, row.reason, wantMeaning)
			}
		})
	}
}

func TestBridgeHandoffBindingHealth(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*update.Binding)
	}{
		{"proof-is-not-a-digest", func(b *update.Binding) { b.HealthProof = "proof" }},
		{"intent-equals-link", func(b *update.Binding) { b.Intent = b.HealthLink }},
	} {
		t.Run(row.name, func(t *testing.T) {
			plan, journal, evidence := bridgeFixture(update.HandoffCommitted, false)
			row.change(&evidence.Binding)
			*journal.Generations[bridgeTarget].UpdateBinding = update.BindingCommitment(evidence.Binding)
			result, reason := Handoff(plan, journal, evidence)
			meaning := result.Projection().Meaning
			if reason != RefusedBinding || meaning != 0 {
				t.Fatalf("got reason %q and meaning %d, want binding refusal", reason, meaning)
			}
		})
	}
}

func TestBridgeHandoffReasonOrder(t *testing.T) {
	plan, journal, evidence := bridgeFixture(update.HandoffCommitted, false)
	bridgeChangeRow(bridgeOther, func(row *trust.HandoffRecord) { row.StagingAnchor.Document = "" })(&plan, &journal, &evidence)
	bridgeChangeRow(bridgeSource, func(row *trust.HandoffRecord) { row.Receipt = nil })(&plan, &journal, &evidence)
	for range 100 {
		if _, reason := Handoff(plan, journal, evidence); reason != RefusedAnchorPresence {
			t.Fatalf("first row's reason changed to %q", reason)
		}
	}
}

func TestBridgeHandoffForeignActivation(t *testing.T) {
	const name = "stable-4-4444444444444444"
	for _, row := range []struct {
		name      string
		meaning   update.HandoffMeaning
		prestaged bool
	}{
		{"old", update.HandoffOld, false},
		{"pre-staged", update.HandoffPreStaged, true},
		{"own-S", update.HandoffOwnStaged, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			plan, observed, evidence := bridgeFixture(row.meaning, row.prestaged)
			evidence.Count = 9
			pending := trust.HandoffRecord{
				State: "activating", StagingAnchor: bridgeAnchor(evidence.Trust, "4", 4),
				Predecessor: &trust.HandoffPredecessor{Generation: bridgeSource, Revision: 7},
			}
			plan.Old.Generations[name], observed.Generations[name] = pending, pending
			if _, err := trust.HandoffCanonical(observed); err != nil {
				t.Fatal("foreign activation fixture should satisfy the v2 codec")
			}
			if _, reason := Handoff(plan, observed, evidence); reason != RefusedPreservation {
				t.Fatalf("foreign activation reason = %q, want %q", reason, RefusedPreservation)
			}
		})
	}
}

func TestBridgeHandoffHeadroom(t *testing.T) {
	for _, row := range []struct {
		name            string
		revision, limit uint64
		want            Reason
	}{
		{"boundary", math.MaxUint64 - 3, math.MaxUint64, ""},
		{"overflow", math.MaxUint64 - 2, math.MaxUint64, RefusedPreservation},
		{"reserve-three-even-pre-staged", 12, 14, RefusedPreservation},
	} {
		t.Run(row.name, func(t *testing.T) {
			plan, current, evidence := bridgeFixture(update.HandoffPreStaged, true)
			plan.Old.Revision, current.Revision, plan.Limit = row.revision, row.revision, row.limit
			if _, reason := Handoff(plan, current, evidence); reason != row.want {
				t.Fatalf("got reason %q, want %q", reason, row.want)
			}
		})
	}
}

func TestBridgeHandoffStagedHistoryAndCopy(t *testing.T) {
	plan, current, evidence := bridgeFixture(update.HandoffOwnStaged, false)
	evidence.Count = 9
	r := current.Generations[bridgeTarget]
	r.Predecessor = &trust.HandoffPredecessor{}
	current.Generations[bridgeTarget] = r
	if _, reason := Handoff(plan, current, evidence); reason != RefusedPredecessor {
		t.Fatalf("explicit empty staged predecessor yielded %q", reason)
	}
	r.Predecessor = nil
	binding := strings.Repeat("d", 64)
	r.UpdateBinding = &binding
	current.Generations[bridgeTarget] = r
	if _, reason := Handoff(plan, current, evidence); reason != RefusedBinding {
		t.Fatalf("non-null staged binding yielded %q", reason)
	}
	r.UpdateBinding = nil
	current.Generations[bridgeTarget] = r
	bridge, reason := Handoff(plan, current, evidence)
	if reason != "" {
		t.Fatalf("absent staged predecessor yielded %q", reason)
	}
	gotCurrent, gotBefore, gotRows := bridge.Images()
	current.Generations[bridgeSource].Receipt.Args = []string{"changed"}
	current.Generations[bridgeSource].Predecessor.Revision++
	*current.Generations[bridgeSource].UpdateBinding = ""
	delete(current.Generations, bridgeOther)
	plan.Old.Generations[bridgeSource].Receipt.Args = []string{"changed"}
	delete(plan.Old.Generations, bridgeSource)
	afterCurrent, afterBefore, afterRows := bridge.Images()
	if gotCurrent != afterCurrent || gotBefore != afterBefore || gotRows != afterRows {
		t.Fatal("returned evidence shares input storage")
	}
}

func TestClaimsCensusCoverage(t *testing.T) {
	members := map[string]update.StageMember{"one": {}}
	if got := Claims("update", members, nil); got != 0 {
		t.Fatalf("unread census = %d, want unread", got)
	}
	if got := Claims("update", nil, map[string]update.StageObservation{}); got != update.NextExact {
		t.Fatalf("empty census = %d, want exact", got)
	}
	if got := Claims("update", members, map[string]update.StageObservation{}); got != update.NextOther {
		t.Fatalf("unread named member = %d, want other", got)
	}
}
