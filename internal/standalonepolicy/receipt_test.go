package standalonepolicy

import (
	"testing"
	"time"
)

func testScope(t *testing.T) Scope {
	t.Helper()
	snapshot := testSnapshot(t)
	expected := Identity{
		Owner: "owner-a", Machine: "machine-a", PhysicalInstallation: "physical-a",
		InstallationID: "installation-a", Release: "release-a", Generation: 1,
		Account: "account-a", Realm: "realm-a", Operator: "operator-a", Agent: "agent-a",
		Policy: snapshot.Identity,
	}
	return Scope{
		Snapshot: snapshot,
		Expected: ExpectedIdentity{Identity: expected, Authorized: true},
		Observed: ReceiptObservation{Readable: true, Receipts: []Identity{expected}},
	}
}

func TestStandaloneReceipt(t *testing.T) {
	t.Run("Exact", func(t *testing.T) {
		scope := testScope(t)
		if ValidateReceipt(scope) != Allowed {
			t.Fatal("independently bound exact receipt refused")
		}
		scope.Expected.Authorized = false
		if ValidateReceipt(scope) != Unauthorized {
			t.Fatal("self-asserted authority accepted")
		}
		scope.Expected.Authorized = true
		scope.Expected.Owner = ""
		if ValidateReceipt(scope) != Unauthorized {
			t.Fatal("incomplete expected identity accepted")
		}
	})
	for _, test := range []struct {
		name   string
		change func(*ReceiptObservation)
	}{
		{"Missing", func(r *ReceiptObservation) { r.Receipts = nil }},
		{"Duplicate", func(r *ReceiptObservation) { r.Receipts = append(r.Receipts, r.Receipts[0]) }},
		{"Unreadable", func(r *ReceiptObservation) { r.Readable = false }},
	} {
		t.Run(test.name, func(t *testing.T) {
			scope := testScope(t)
			test.change(&scope.Observed)
			if ValidateReceipt(scope) != InvalidReceipt {
				t.Fatal("invalid receipt observation accepted")
			}
			if after, reason := Admit(State{}, scope, instant(0), instant(6*time.Hour), readyCounts()); reason != InvalidReceipt || after != (State{}) {
				t.Fatal("invalid receipt observation granted admission or returned state")
			}
		})
	}

	type replacement struct {
		name   string
		change func(*Identity)
		clear  func(*Identity)
	}
	replacements := []replacement{
		{"WrongOwner", func(r *Identity) { r.Owner = "owner-b" }, func(r *Identity) { r.Owner = "" }},
		{"WrongMachine", func(r *Identity) { r.Machine = "machine-b" }, func(r *Identity) { r.Machine = "" }},
		{"WrongPhysicalInstallation", func(r *Identity) { r.PhysicalInstallation = "physical-b" }, func(r *Identity) { r.PhysicalInstallation = "" }},
		{"WrongInstallationID", func(r *Identity) { r.InstallationID = "installation-b" }, func(r *Identity) { r.InstallationID = "" }},
		{"WrongRelease", func(r *Identity) { r.Release = "release-b" }, func(r *Identity) { r.Release = "" }},
		{"WrongGeneration", func(r *Identity) { r.Generation = 2 }, func(r *Identity) { r.Generation = 0 }},
		{"WrongAccount", func(r *Identity) { r.Account = "account-b" }, func(r *Identity) { r.Account = "" }},
		{"WrongRealm", func(r *Identity) { r.Realm = "realm-b" }, func(r *Identity) { r.Realm = "" }},
		{"WrongOperator", func(r *Identity) { r.Operator = "operator-b" }, func(r *Identity) { r.Operator = "" }},
		{"WrongAgent", func(r *Identity) { r.Agent = "agent-b" }, func(r *Identity) { r.Agent = "" }},
		{"WrongPolicyID", func(r *Identity) { r.Policy.ID = "other.profile" }, func(r *Identity) { r.Policy.ID = "" }},
		{"WrongRevision", func(r *Identity) { r.Policy.Revision = 2 }, func(r *Identity) { r.Policy.Revision = 0 }},
		{"WrongDigest", func(r *Identity) { r.Policy.Digest = differentDigest(Snapshot{Identity: r.Policy}) }, func(r *Identity) { r.Policy.Digest = "" }},
		{"WrongSchema", func(r *Identity) { r.Policy.Schema = 2 }, func(r *Identity) { r.Policy.Schema = 0 }},
		{"WrongPolicyVersion", func(r *Identity) { r.Policy.Version = 2 }, func(r *Identity) { r.Policy.Version = 0 }},
	}
	t.Run("Partial", func(t *testing.T) {
		for _, field := range replacements {
			scope := testScope(t)
			field.clear(&scope.Observed.Receipts[0])
			if ValidateReceipt(scope) != InvalidReceipt {
				t.Fatalf("partial receipt accepted for %s", field.name)
			}
		}
	})
	for _, field := range replacements {
		t.Run(field.name, func(t *testing.T) {
			scope := testScope(t)
			field.change(&scope.Observed.Receipts[0])
			if ValidateReceipt(scope) != IdentityMismatch {
				t.Fatal("single-field receipt substitution accepted")
			}
		})
	}
	for _, test := range []struct {
		name   string
		change func(*PolicyIdentity, Snapshot)
	}{
		{"RecheckRevision", func(p *PolicyIdentity, _ Snapshot) { p.Revision = 2 }},
		{"RecheckDigest", func(p *PolicyIdentity, s Snapshot) { p.Digest = differentDigest(s) }},
		{"RecheckSchema", func(p *PolicyIdentity, _ Snapshot) { p.Schema = 2 }},
		{"RecheckPolicyVersion", func(p *PolicyIdentity, _ Snapshot) { p.Version = 2 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			state, scope := admitted(t, 6*time.Hour)
			state = reconstructed(t, state, scope)
			grant := verified(AgentGrant)
			read, reason := Authenticate(state, scope, grant, instant(time.Hour))
			if reason != Allowed {
				t.Fatal("exact receipt refused before substitution")
			}
			writeScope := testScope(t)
			test.change(&writeScope.Observed.Receipts[0].Policy, writeScope.Snapshot)
			if after, reason := Restore(read, writeScope); reason != IdentityMismatch || after != read {
				t.Fatal("reconstruction accepted substituted policy binding")
			}
			if after, reason := Authenticate(read, writeScope, grant, instant(2*time.Hour)); reason != IdentityMismatch || after != read {
				t.Fatal("authentication accepted substituted policy binding or sampled time")
			}
			if after, reason := RecheckWrite(read, writeScope, grant, instant(2*time.Hour)); reason != IdentityMismatch || after != read {
				t.Fatal("write recheck accepted substituted policy binding")
			}
		})
	}
}
