// Package standalonepolicy makes deterministic decisions for the standalone profile.
package standalonepolicy

import (
	"maps"
	"slices"

	"github.com/witwave-ai/witself/internal/plans"
)

// The profile identity fields describe the compiled envelope.
const (
	ProfileID       = "witself.local.standalone.v1"
	ProfileSchema   = 1
	ProfileVersion  = 1
	ProfileRevision = 1
)

// Reason is a value-free decision category. Its zero value grants nothing.
type Reason uint8

// Decision categories cover all profile outcomes.
const (
	Unavailable Reason = iota
	Allowed
	InvalidProfile
	Unapplied
	AlreadyApplied
	Unauthorized
	InvalidReceipt
	IdentityMismatch
	InvalidExpiry
	Expired
	Regression
	Closed
	AlreadyAdmitted
	LiveGrantExists
	IncompleteSeed
	Conflict
	Revoked
	Disabled
	Unsupported
	Quota
	InvalidFact
	FactAbsent
)

// PolicyIdentity is the full policy binding, including fields outside the digest.
type PolicyIdentity struct {
	ID       string
	Schema   uint64
	Version  uint64
	Revision uint64
	Digest   string
}

// Snapshot is an input envelope. Applying it returns an independent copy.
type Snapshot struct {
	Identity PolicyIdentity
	Limits   map[string]int64
	Policies map[string]int64
	Features []string
	Applied  bool
}

// CompiledSnapshot returns a fresh envelope eligible for first application.
func CompiledSnapshot() Snapshot {
	snapshot := Snapshot{
		Identity: PolicyIdentity{
			ID: ProfileID, Schema: ProfileSchema, Version: ProfileVersion, Revision: ProfileRevision,
		},
		Limits: map[string]int64{
			plans.OperatorSeatsLimit: 1, plans.RealmLimit: 1, plans.AgentLimit: 1,
			plans.AgentPerRealmLimit: 1, plans.StoredFactLimit: 1, plans.StoredMemoryLimit: 1,
			plans.StoredSecretLimit: 1,
		},
		Policies: map[string]int64{
			plans.CollaborationEntitlementVersionPolicy: 1, plans.MessagingEntitlementVersionPolicy: 1,
			plans.AgentEmailEntitlementVersionPolicy: 1, plans.TranscriptRetentionDaysPolicy: 1,
			plans.MessageRetentionDaysPolicy: 1, plans.AgentEmailRetentionDaysPolicy: 1,
		},
		Features: []string{plans.FactsFeature},
	}
	digest, err := plans.SnapshotHash(snapshot.Identity.ID, snapshot.Limits, snapshot.Policies, snapshot.Features)
	if err != nil {
		panic("compiled profile has invalid features")
	}
	snapshot.Identity.Digest = digest
	return snapshot
}

func validateSnapshot(snapshot Snapshot) Reason {
	expected := CompiledSnapshot()
	if snapshot.Identity != expected.Identity ||
		!maps.Equal(snapshot.Limits, expected.Limits) ||
		!maps.Equal(snapshot.Policies, expected.Policies) ||
		!slices.Equal(snapshot.Features, expected.Features) {
		return InvalidProfile
	}
	return Allowed
}

// ValidateSnapshot requires the exact compiled envelope with an applied marker.
func ValidateSnapshot(snapshot Snapshot) Reason {
	if !snapshot.Applied {
		return Unapplied
	}
	return validateSnapshot(snapshot)
}

// ApplySnapshot permits one application into absent state.
func ApplySnapshot(previous *Snapshot, candidate Snapshot) (Snapshot, Reason) {
	if previous != nil {
		return copySnapshot(*previous), AlreadyApplied
	}
	if candidate.Applied {
		return Snapshot{}, AlreadyApplied
	}
	if reason := validateSnapshot(candidate); reason != Allowed {
		return Snapshot{}, reason
	}
	candidate.Applied = true
	return copySnapshot(candidate), Allowed
}

func copySnapshot(snapshot Snapshot) Snapshot {
	snapshot.Limits = maps.Clone(snapshot.Limits)
	snapshot.Policies = maps.Clone(snapshot.Policies)
	snapshot.Features = slices.Clone(snapshot.Features)
	return snapshot
}
