package standalonepolicy

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/plans"
)

func hashSnapshot(t *testing.T, snapshot Snapshot) Snapshot {
	t.Helper()
	digest, err := plans.SnapshotHash(snapshot.Identity.ID, snapshot.Limits, snapshot.Policies, snapshot.Features)
	if err != nil {
		t.Fatal("expected a hashable envelope")
	}
	snapshot.Identity.Digest = digest
	return snapshot
}

func testSnapshot(t *testing.T) Snapshot {
	t.Helper()
	return hashSnapshot(t, Snapshot{
		Identity: PolicyIdentity{ID: "witself.local.standalone.v1", Schema: 1, Version: 1, Revision: 1},
		Limits: map[string]int64{
			"operator_seats": 1, "realms": 1, "agents": 1, "agents_per_realm": 1,
			"stored_fact": 1, "stored_memory": 1, "stored_secret": 1,
		},
		Policies: map[string]int64{
			"collaboration_entitlement_version": 1, "messaging_entitlement_version": 1,
			"agent_email_entitlement_version": 1, "transcript_retention_days": 1,
			"message_retention_days": 1, "agent_email_retention_days": 1,
		},
		Features: []string{"facts"},
		Applied:  true,
	})
}

func sameSnapshot(a, b Snapshot) bool {
	return a.Identity == b.Identity && a.Applied == b.Applied &&
		maps.Equal(a.Limits, b.Limits) && maps.Equal(a.Policies, b.Policies) && slices.Equal(a.Features, b.Features)
}

func differentDigest(snapshot Snapshot) string {
	digest := strings.Repeat("0", 64)
	if digest == snapshot.Identity.Digest {
		return strings.Repeat("1", 64)
	}
	return digest
}

func TestStandaloneSnapshot(t *testing.T) {
	t.Run("Exact", func(t *testing.T) {
		want := testSnapshot(t)
		compiled := CompiledSnapshot()
		want.Applied = false
		if !sameSnapshot(compiled, want) {
			t.Fatal("compiled envelope differs from the required envelope")
		}
		want.Applied = true
		if ValidateSnapshot(want) != Allowed {
			t.Fatal("exact applied envelope refused")
		}
	})
	dimensions := []struct {
		key    string
		policy bool
	}{
		{key: "operator_seats"}, {key: "realms"}, {key: "agents"},
		{key: "agents_per_realm"}, {key: "stored_fact"}, {key: "stored_memory"}, {key: "stored_secret"},
		{key: "collaboration_entitlement_version", policy: true},
		{key: "messaging_entitlement_version", policy: true},
		{key: "agent_email_entitlement_version", policy: true},
		{key: "transcript_retention_days", policy: true},
		{key: "message_retention_days", policy: true},
		{key: "agent_email_retention_days", policy: true},
	}
	variants := []struct {
		name  string
		value int64
	}{
		{name: "Omit", value: -1}, {name: "Zero", value: 0}, {name: "Two", value: 2},
	}
	for _, dimension := range dimensions {
		for _, variant := range variants {
			t.Run(variant.name+"_"+dimension.key, func(t *testing.T) {
				snapshot := testSnapshot(t)
				values := snapshot.Limits
				if dimension.policy {
					values = snapshot.Policies
				}
				if variant.name == "Omit" {
					delete(values, dimension.key)
				} else {
					values[dimension.key] = variant.value
				}
				snapshot = hashSnapshot(t, snapshot)
				if ValidateSnapshot(snapshot) != InvalidProfile {
					t.Fatal("rehashed dimension variant accepted")
				}
			})
		}
	}
	for _, test := range []struct {
		name   string
		change func(*Snapshot)
	}{
		{"ExtraKnownLimit", func(s *Snapshot) { s.Limits["agent_email_max_raw_bytes"] = 1 }},
		{"ExtraUnknownLimit", func(s *Snapshot) { s.Limits["unknown_limit"] = 1 }},
		{"ExtraUnknownPolicy", func(s *Snapshot) { s.Policies["unknown_policy"] = 1 }},
		{"NoFacts", func(s *Snapshot) { s.Features = nil }},
		{"ExtraMessaging", func(s *Snapshot) { s.Features = append(s.Features, "messaging") }},
		{"WrongProfile", func(s *Snapshot) { s.Identity.ID = "other.profile" }},
		{"WrongSchema", func(s *Snapshot) { s.Identity.Schema = 2 }},
		{"WrongVersion", func(s *Snapshot) { s.Identity.Version = 2 }},
		{"RevisionZero", func(s *Snapshot) { s.Identity.Revision = 0 }},
		{"RevisionTwo", func(s *Snapshot) { s.Identity.Revision = 2 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			snapshot := testSnapshot(t)
			test.change(&snapshot)
			if ValidateSnapshot(hashSnapshot(t, snapshot)) != InvalidProfile {
				t.Fatal("rehashed envelope variant accepted")
			}
		})
	}
	for _, test := range []struct {
		name    string
		feature string
	}{
		{"UnknownFeature", "other_feature"}, {"DuplicateFacts", "facts"},
	} {
		t.Run(test.name, func(t *testing.T) {
			snapshot := testSnapshot(t)
			snapshot.Features = append(snapshot.Features, test.feature)
			if _, err := plans.SnapshotHash(snapshot.Identity.ID, snapshot.Limits, snapshot.Policies, snapshot.Features); err == nil {
				t.Fatal("invalid features were hashable")
			}
			if ValidateSnapshot(snapshot) != InvalidProfile {
				t.Fatal("invalid features accepted")
			}
		})
	}
	t.Run("WrongDigest", func(t *testing.T) {
		snapshot := testSnapshot(t)
		snapshot.Identity.Digest = differentDigest(snapshot)
		if ValidateSnapshot(snapshot) != InvalidProfile {
			t.Fatal("wrong digest accepted")
		}
	})
	t.Run("Unapplied", func(t *testing.T) {
		snapshot := testSnapshot(t)
		snapshot.Applied = false
		if ValidateSnapshot(snapshot) != Unapplied {
			t.Fatal("unapplied envelope usable")
		}
	})
	t.Run("ApplyFirst", func(t *testing.T) {
		want := testSnapshot(t)
		candidate := testSnapshot(t)
		candidate.Applied = false
		result, reason := ApplySnapshot(nil, candidate)
		if reason != Allowed || !sameSnapshot(result, want) || candidate.Applied {
			t.Fatal("first application did not produce independent applied state")
		}
		candidate.Identity.Schema = 2
		result, reason = ApplySnapshot(nil, candidate)
		if reason != InvalidProfile || result.Applied {
			t.Fatal("invalid envelope applied into absent state")
		}
	})
	t.Run("RejectEqualWrite", func(t *testing.T) {
		original := testSnapshot(t)
		candidate := testSnapshot(t)
		candidate.Applied = false
		if _, reason := ApplySnapshot(nil, candidate); reason != Allowed {
			t.Fatal("equal candidate must be independently eligible for first application")
		}
		result, reason := ApplySnapshot(&original, candidate)
		if reason != AlreadyApplied || !sameSnapshot(result, testSnapshot(t)) {
			t.Fatal("equal second application was not refused with original state")
		}
	})
	t.Run("RejectHigherWrite", func(t *testing.T) {
		original := testSnapshot(t)
		candidate := testSnapshot(t)
		candidate.Applied = false
		candidate.Identity.Revision = 2
		result, reason := ApplySnapshot(&original, candidate)
		if reason != AlreadyApplied || !sameSnapshot(result, testSnapshot(t)) || !sameSnapshot(original, testSnapshot(t)) {
			t.Fatal("higher second application did not preserve original state")
		}
	})
	t.Run("InputIndependence", func(t *testing.T) {
		input := CompiledSnapshot()
		applied, reason := ApplySnapshot(nil, input)
		if reason != Allowed {
			t.Fatal("fixture application refused")
		}
		input.Limits["agents"] = 2
		input.Policies["message_retention_days"] = 2
		input.Features[0] = "messaging"
		if !sameSnapshot(applied, testSnapshot(t)) {
			t.Fatal("input writes changed applied state")
		}
		refusal, reason := ApplySnapshot(&applied, CompiledSnapshot())
		if reason != AlreadyApplied {
			t.Fatal("applied snapshot accepted another write")
		}
		refusal.Limits["agents"] = 2
		refusal.Policies["message_retention_days"] = 2
		refusal.Features[0] = "messaging"
		want := testSnapshot(t)
		if !sameSnapshot(applied, want) {
			t.Fatal("refusal result aliases the original")
		}
		want.Applied = false
		if !sameSnapshot(CompiledSnapshot(), want) {
			t.Fatal("compiled envelopes share mutable state")
		}
	})
}
