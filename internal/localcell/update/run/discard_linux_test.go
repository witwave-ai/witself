package run

import (
	"encoding/binary"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

const (
	discardTestSource  = "stable-2-2222222222222222"
	discardTestTarget  = "stable-3-3333333333333333"
	discardTestForeign = "stable-1-1111111111111111"
)

func TestDiscardJournalImages(t *testing.T) {
	for _, row := range []struct {
		name, state string
		prestaged   bool
		count       uint64
		later       bool
		want        update.DiscardImage
	}{
		{"old", "", false, 9, false, update.DiscardImageNone},
		{"own_staged", "staged", false, 9, false, update.DiscardImagePrepared},
		{"pre_staged", "staged", true, 16, false, update.DiscardImagePrepared},
		{"bound", "activating", false, 16, false, update.DiscardImageBound},
		{"faulted", "faulted", false, 16, false, update.DiscardImageFaulted},
		{"commit_16", "activated", false, 16, false, update.DiscardImageCommitted},
		{"commit_17", "activated", false, 17, true, update.DiscardImageCommitted},
		{"commit_18", "activated", false, 18, true, update.DiscardImageCommitted},
		{"later_bound", "activating", true, 16, true, update.DiscardImageUnknown},
		{"later_faulted", "faulted", true, 16, true, update.DiscardImageFaulted},
	} {
		t.Run(row.name, func(t *testing.T) {
			seen, observation, source := discardJournalFixture(t, row.state, row.prestaged, row.count)
			seen.Later = row.later
			judged, predecessor := discardJournal(seen, observation.Journal, observation, source)
			if judged.Image != row.want {
				t.Fatalf("image = %d, want %d", judged.Image, row.want)
			}
			if judged.Image == update.DiscardImageBound && predecessor != (trust.HandoffPredecessor{Generation: discardTestSource, Revision: 7}) {
				t.Fatal("bound image did not keep the source row's own revision")
			}
			if seen.Binding == (update.Binding{}) && (judged.RowBinding != "" || judged.ExpectedBinding != "") {
				t.Fatal("an image without a binding acquired one")
			}
		})
	}
}

func TestDiscardJournalRefusesChangedEvidence(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*port.Switch, trust.HandoffJournal)
	}{
		{"foreign_row", func(_ *port.Switch, j trust.HandoffJournal) {
			receipt := j.Generations[discardTestForeign].Receipt
			receipt.ActivatedAt = receipt.ActivatedAt.Add(time.Second)
		}},
		{"binding", func(s *port.Switch, _ trust.HandoffJournal) { s.Binding.CandidateData = "other" }},
		{"predecessor", func(_ *port.Switch, j trust.HandoffJournal) { j.Generations[discardTestTarget].Predecessor.Revision-- }},
		{"anchor", func(_ *port.Switch, j trust.HandoffJournal) {
			row := j.Generations[discardTestTarget]
			row.StagingAnchor = j.Generations[discardTestForeign].StagingAnchor
			j.Generations[discardTestTarget] = row
		}},
		{"count_15", func(s *port.Switch, _ trust.HandoffJournal) { s.Count = 15 }},
		{"count_17", func(s *port.Switch, _ trust.HandoffJournal) { s.Count = 17 }},
		{"noncanonical_saved_image", func(s *port.Switch, _ trust.HandoffJournal) { s.Before += " " }},
	} {
		t.Run(row.name, func(t *testing.T) {
			seen, observation, source := discardJournalFixture(t, "activating", true, 16)
			row.change(&seen, observation.Journal)
			judged, _ := discardJournal(seen, observation.Journal, observation, source)
			if judged.Image != update.DiscardImageUnknown {
				t.Fatalf("changed evidence gave image %d, want unknown", judged.Image)
			}
		})
	}
}

func TestDiscardJournalChecksCommitReceipt(t *testing.T) {
	seen, observation, source := discardJournalFixture(t, "activated", true, 16)
	observation.Journal.Generations[discardTestTarget].Receipt.Identity.Size++
	judged, _ := discardJournal(seen, observation.Journal, observation, source)
	if judged.Image != update.DiscardImageUnknown {
		t.Fatalf("changed receipt gave image %d, want unknown", judged.Image)
	}
}

func TestDiscardJournalOperationComesFromSubject(t *testing.T) {
	seen, observation, source := discardJournalFixture(t, "activating", true, 16)
	seen.Binding.Generation = 8
	target := observation.Journal.Generations[discardTestTarget]
	target.UpdateBinding = new(update.BindingCommitment(seen.Binding))
	observation.Journal.Generations[discardTestTarget] = target
	judged, _ := discardJournal(seen, observation.Journal, observation, source)
	if judged.Image != update.DiscardImageBound || judged.Operation != (update.DiscardOperation{ID: "update", Generation: 7}) {
		t.Fatalf("judgment = image %d, operation %+v", judged.Image, judged.Operation)
	}
	if judged.RowBinding != *target.UpdateBinding || judged.ExpectedBinding != update.BindingCommitment(seen.Binding) {
		t.Fatal("judgment lost the row or expected binding")
	}
}

func discardJournalFixture(t *testing.T, state string, prestaged bool, count uint64) (port.Switch, trust.UpdateObservation, trust.HandoffHostMember) {
	t.Helper()
	observation := trust.UpdateObservation{Root: "/install", Trust: trust.StateSnapshot{
		RootSequence: 5, DelegationSequence: 8, Installed: make(map[string]trust.InstalledRecord),
	}}
	foreignAnchor := discardFixtureAnchor(observation.Trust, "1", 1)
	sourceAnchor := discardFixtureAnchor(observation.Trust, "2", 2)
	targetAnchor := discardFixtureAnchor(observation.Trust, "3", 3)
	member := trust.HandoffHostMember{Path: "bin/host", Role: "service_host", Size: 20, Digest: strings.Repeat("d", 64)}
	journal := trust.HandoffJournal{Version: 2, Revision: 12, Generations: map[string]trust.HandoffRecord{
		discardTestForeign: {State: "superseded", Revision: 3, StagingAnchor: foreignAnchor,
			Receipt: discardFixtureReceipt(observation.Root, discardTestForeign, member), Predecessor: &trust.HandoffPredecessor{}},
		discardTestSource: {State: "activated", Revision: 7, StagingAnchor: sourceAnchor,
			Receipt:     discardFixtureReceipt(observation.Root, discardTestSource, member),
			Predecessor: &trust.HandoffPredecessor{Generation: discardTestForeign, Revision: 3}},
	}}
	target := trust.HandoffRecord{State: "staged", StagingAnchor: targetAnchor}
	if prestaged {
		journal.Generations[discardTestTarget] = target
	}
	saved, err := trust.HandoffCanonical(journal)
	if err != nil {
		t.Fatal("cannot encode saved journal", err)
	}
	seen := port.Switch{Subject: port.Subject{ID: "update", Generation: 7}, Before: saved, Source: discardTestSource,
		Target: discardTestTarget, Document: targetAnchor.Document, Installed: targetAnchor.Installed,
		Limit: 15, Count: count,
	}
	seen.Member.Path, seen.Member.Role = member.Path, member.Role
	seen.Member.Size, seen.Member.Digest = member.Size, member.Digest
	if count >= 16 {
		seen.Binding = update.Binding{Intent: "intent", Installation: "install", Operation: "update", Generation: 7,
			HealthLink: "health", HealthRevision: 16, HealthProof: strings.Repeat("f", 64), CandidateData: "data"}
	}
	if state != "" {
		target.State = state
		if !prestaged {
			journal.Revision++
		}
		if state != "staged" {
			journal.Revision++
			target.Predecessor = &trust.HandoffPredecessor{Generation: discardTestSource, Revision: 7}
			target.UpdateBinding = new(update.BindingCommitment(seen.Binding))
		}
		if state == "faulted" || state == "activated" {
			journal.Revision++
		}
		if state == "activated" {
			source := journal.Generations[discardTestSource]
			source.State = "superseded"
			journal.Generations[discardTestSource] = source
			target.Revision = journal.Revision
			target.Receipt = discardFixtureReceipt(observation.Root, discardTestTarget, member)
		}
		journal.Generations[discardTestTarget] = target
	}
	observation.Journal = journal
	member.Generation, member.Document = discardTestSource, sourceAnchor.Document
	return seen, observation, member
}

func discardFixtureAnchor(state trust.StateSnapshot, digit string, sequence uint64) trust.HandoffAnchor {
	document := strings.Repeat(digit, 64)
	record := trust.InstalledRecord{EnvelopeDigest: document, KeyID: "key", RootSequence: 5, DelegationSequence: 8,
		ReleaseSequence: sequence, ReleaseTag: "v1", OS: "linux", Arch: "amd64", IssuedAt: "2026-01-01T00:00:00Z", ExpiresAt: "2027-01-01T00:00:00Z"}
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
	state.Installed[document] = record
	return trust.HandoffAnchor{Document: document, Installed: update.Digest(preimage)}
}

func discardFixtureReceipt(root, generation string, member trust.HandoffHostMember) *trust.ActivationReceipt {
	return &trust.ActivationReceipt{Version: 1, Generation: generation,
		Host:        filepath.Join(root, "payload", generation, member.Role, member.Path),
		Identity:    trust.HostIdentity{Size: int64(member.Size), Digest: member.Digest},
		ActivatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
}
