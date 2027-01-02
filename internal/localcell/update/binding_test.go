package update

import (
	"math"
	"strings"
	"testing"
)

func bindingVectorEvidence() Binding {
	return Binding{
		Intent: "intent-A", Installation: "installation-B", Operation: "operation-C", Generation: 258,
		HealthLink: "health-link-D", HealthRevision: 16, HealthProof: strings.Repeat("e", 64), CandidateData: "candidate-F",
	}
}

func TestBindingCommitmentVectors(t *testing.T) {
	// The vectors were calculated independently using Python's struct.pack(">Q")
	// and hashlib.sha256 over the documented frames.
	for _, row := range []struct {
		name    string
		binding Binding
		want    string
	}{
		{"ordered_tuple", bindingVectorEvidence(), "4f08a819d8d05739ba00934d43e580ad" + "9770806bedc43f00ff0c7f417702342e"},
		{"maximum_lengths", Binding{
			Intent: strings.Repeat("i", 128), Installation: strings.Repeat("J", 128),
			Operation: strings.Repeat("o", 128), Generation: math.MaxInt64,
			HealthLink: strings.Repeat("l", 128), HealthRevision: math.MaxUint64,
			HealthProof: strings.Repeat("p", 128), CandidateData: strings.Repeat("d", 128),
		}, "b65754a4ee6eda977bfea28afc26ff9c" + "7d04a0a5c362e9f4de11894db9c7373b"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if BindingCommitment(row.binding) != row.want {
				t.Fatal("binding commitment differs from the independent vector")
			}
		})
	}
}

func TestBindingValidHealth(t *testing.T) {
	if !bindingVectorEvidence().ValidHealth() {
		t.Fatal("valid health evidence was refused")
	}
	for _, row := range []struct {
		name   string
		change func(*Binding)
	}{
		{"wrong-event", func(b *Binding) { b.HealthRevision-- }},
		{"proof-is-not-a-digest", func(b *Binding) { b.HealthProof = "proof" }},
		{"intent-equals-link", func(b *Binding) { b.Intent = b.HealthLink }},
		{"intent-equals-proof", func(b *Binding) { b.Intent = b.HealthProof }},
		{"link-equals-proof", func(b *Binding) { b.HealthLink = b.HealthProof }},
	} {
		t.Run(row.name, func(t *testing.T) {
			binding := bindingVectorEvidence()
			row.change(&binding)
			if binding.ValidHealth() {
				t.Fatal("invalid health evidence was accepted")
			}
		})
	}
}

func TestBindingCommitsEachMember(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*Binding)
	}{
		{"intent", func(b *Binding) { b.Intent += "1" }},
		{"installation", func(b *Binding) { b.Installation += "1" }},
		{"operation", func(b *Binding) { b.Operation += "1" }},
		{"generation", func(b *Binding) { b.Generation++ }},
		{"health_link", func(b *Binding) { b.HealthLink += "1" }},
		{"health_revision", func(b *Binding) { b.HealthRevision++ }},
		{"health_proof", func(b *Binding) { b.HealthProof += "1" }},
		{"candidate_data", func(b *Binding) { b.CandidateData += "1" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			binding := bindingVectorEvidence()
			original := BindingCommitment(binding)
			row.change(&binding)
			if BindingCommitment(binding) == original {
				t.Fatal("changed binding member did not change the commitment")
			}
		})
	}
}

func TestFirstReferenceVectors(t *testing.T) {
	// Calculated like the vectors above.
	const installation, generation = "installation-B", "stable-7-0123456789abcdef"
	receipt := strings.Repeat("a", 64)
	lineage, data := FirstReference(installation, generation, receipt)
	if lineage != "b13c6b85780fb70f0b50390002639e8f"+"3bbd17d73a85ce752eaaff9cf733258c" ||
		data != "aeab11aceb4d6fa93eb81186edeb9e96"+"1785fe5ea86e6be204d6b81ec54e8c56" {
		t.Fatal("first reference differs from the independent vector")
	}
	for name, members := range map[string][3]string{
		"installation": {"installation-C", generation, receipt},
		"generation":   {installation, "stable-8-0123456789abcdef", receipt},
		"receipt":      {installation, generation, strings.Repeat("b", 64)},
	} {
		otherLineage, otherData := FirstReference(members[0], members[1], members[2])
		if otherLineage == lineage || otherData == data {
			t.Fatalf("a changed %s did not change both identities", name)
		}
	}
}

func TestCustodyIdentifierVector(t *testing.T) {
	source := strings.Repeat("b", 64)
	want := CustodyIdentifier("installation-B", "operation-C", 258, source)
	if want != "3af051b9bda631ab7c6585340e14308d"+"7f4f2ccf4e58d39bd633a0864797d57b" {
		t.Fatal("custody identifier differs from the independent vector")
	}
	for name, got := range map[string]string{
		"installation": CustodyIdentifier("installation-C", "operation-C", 258, source),
		"operation":    CustodyIdentifier("installation-B", "operation-D", 258, source),
		"generation":   CustodyIdentifier("installation-B", "operation-C", 259, source),
		"source":       CustodyIdentifier("installation-B", "operation-C", 258, strings.Repeat("c", 64)),
	} {
		if got == want {
			t.Fatalf("a changed %s did not change the identifier", name)
		}
	}
}

func TestBindingCommitmentFraming(t *testing.T) {
	left := bindingVectorEvidence()
	right := left
	left.Intent, left.Installation = "a", "bc"
	right.Intent, right.Installation = "ab", "c"
	if BindingCommitment(left) == BindingCommitment(right) {
		t.Fatal("different member boundaries produced the same commitment")
	}
}

type entryVectorEvidence struct {
	generation, anchor string
	HostMember
}

func (e entryVectorEvidence) commitment() string {
	return e.EntryIdentity(e.generation, e.anchor)
}

func signedEntryVector() entryVectorEvidence {
	return entryVectorEvidence{
		generation: "stable-23-0123456789abcdef", anchor: strings.Repeat("a", 64),
		HostMember: HostMember{Path: "bin/café", Role: "service_host", Size: 4097, Digest: strings.Repeat("b", 64)},
	}
}

func TestEntryIdentityVectors(t *testing.T) {
	// These expected values use the same independent encoder as the binding
	// vectors. The first path distinguishes byte and rune lengths.
	for _, row := range []struct {
		name  string
		entry entryVectorEvidence
		want  string
	}{
		{"signed_member", signedEntryVector(), "66d20490ef32aec4acf13021c0193d83" + "9313550a3a3d3461ff06dc03e6391afc"},
		{"maximum_lengths", entryVectorEvidence{
			generation: "stable-18446744073709551615-0123456789abcdef", anchor: strings.Repeat("c", 64),
			HostMember: HostMember{Path: strings.Repeat("x/", 510) + "host", Role: "service_host", Size: 2 << 30, Digest: strings.Repeat("d", 64)},
		}, "b5f157642ce40c07cfbf9a3122a53212" + "e11352e2cbbc92e7d4a7623e8d6ca3ba"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.entry.commitment() != row.want {
				t.Fatal("entry identity differs from the independent vector")
			}
		})
	}
}

func TestHostMemberEntryText(t *testing.T) {
	entry := signedEntryVector()
	if got := entry.EntryText(entry.generation); got != "payload/stable-23-0123456789abcdef/service_host/bin/café" {
		t.Fatal("entry text differs from the exact projected link")
	}
}

func TestEntryIdentityCommitsEachMember(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*entryVectorEvidence)
	}{
		{"generation", func(e *entryVectorEvidence) { e.generation = "stable-24-0123456789abcdef" }},
		{"document_anchor", func(e *entryVectorEvidence) { e.anchor = strings.Repeat("c", 64) }},
		{"signed_path", func(e *entryVectorEvidence) { e.Path = "sbin/café" }},
		{"role", func(e *entryVectorEvidence) { e.Role = "worker" }},
		{"size", func(e *entryVectorEvidence) { e.Size++ }},
		{"digest", func(e *entryVectorEvidence) { e.Digest = strings.Repeat("d", 64) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			entry := signedEntryVector()
			original := entry.commitment()
			row.change(&entry)
			if entry.commitment() == original {
				t.Fatal("changed signed member evidence did not change the entry identity")
			}
		})
	}
}
