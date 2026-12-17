package standalonepolicy

import (
	"testing"
	"time"
)

func instant(offset time.Duration) Instant {
	return Instant{At: time.Unix(1_000_000, 0).UTC().Add(offset), Available: true}
}

func readyCounts() Counts {
	return Counts{Operators: 1, Realms: 1, AccountAgents: 1, RealmAgents: 1}
}

func verified(kind GrantKind) GrantUse {
	return GrantUse{Kind: kind, Verified: true}
}

func admitted(t *testing.T, expiry time.Duration) (State, Scope) {
	t.Helper()
	scope := testScope(t)
	state, reason := Admit(State{}, scope, instant(0), instant(expiry), readyCounts())
	if reason != Allowed || !state.Admitted {
		t.Fatal("fixture admission refused")
	}
	return state, scope
}

func reconstructed(t *testing.T, state State, scope Scope) State {
	t.Helper()
	restored, reason := Restore(state, scope)
	if reason != Allowed {
		t.Fatal("fixture reconstruction refused")
	}
	return restored
}

func assertBounds(t *testing.T, before, after State) {
	t.Helper()
	if before.Admitted != after.Admitted || !after.Window.Admission.Equal(before.Window.Admission) ||
		!after.Window.AuthorizationExpiry.Equal(before.Window.AuthorizationExpiry) ||
		!after.Window.Deadline.Equal(before.Window.Deadline) {
		t.Fatal("original admission or bound changed")
	}
}

func assertDistinctRefusals(t *testing.T) {
	t.Helper()
	reasons := map[Reason]bool{Unavailable: true, Disabled: true, Unsupported: true, Quota: true}
	if len(reasons) != 4 {
		t.Fatal("unavailable, disabled, unsupported and quota must be distinct")
	}
}

func TestStandaloneWindow(t *testing.T) {
	agent := verified(AgentGrant)
	t.Run("AtAdmission", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		after, reason := Authenticate(state, scope, agent, instant(0))
		if reason != Allowed || after != state || !after.Window.HighWater.Equal(instant(0).At) {
			t.Fatal("admission instant refused or initialization changed")
		}
	})
	for _, test := range []struct {
		name   string
		expiry time.Duration
		bound  time.Duration
		sample time.Duration
		want   Reason
	}{
		{"AuthorizationBefore", 6 * time.Hour, 6 * time.Hour, 6*time.Hour - time.Nanosecond, Allowed},
		{"AuthorizationAt", 6 * time.Hour, 6 * time.Hour, 6 * time.Hour, Expired},
		{"AuthorizationAfter", 6 * time.Hour, 6 * time.Hour, 6*time.Hour + time.Nanosecond, Expired},
		{"HorizonBefore", 30 * time.Hour, 24 * time.Hour, 24*time.Hour - time.Nanosecond, Allowed},
		{"HorizonAt", 30 * time.Hour, 24 * time.Hour, 24 * time.Hour, Expired},
		{"HorizonAfter", 30 * time.Hour, 24 * time.Hour, 24*time.Hour + time.Nanosecond, Expired},
	} {
		t.Run(test.name, func(t *testing.T) {
			state, scope := admitted(t, test.expiry)
			after, reason := Authenticate(state, scope, agent, instant(test.sample))
			if reason != test.want {
				t.Fatal("authentication returned the wrong decision at its boundary")
			}
			if after.Window.Deadline != instant(test.bound).At || after.Window.AuthorizationExpiry != instant(test.expiry).At ||
				after.Window.HighWater != instant(test.sample).At || after.Window.Closed {
				t.Fatal("incorrect bound, observation mark or latch at boundary")
			}
		})
	}
	t.Run("ExpiredAtAdmission", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		state = reconstructed(t, state, scope)
		for _, at := range []time.Duration{6 * time.Hour, 7 * time.Hour} {
			after, reason := Admit(state, scope, instant(at), instant(at+12*time.Hour), readyCounts())
			if reason != AlreadyAdmitted || after != state {
				t.Fatal("expired admission accepted a new window")
			}
			assertBounds(t, state, after)
		}
	})
	t.Run("UnavailableAtAdmission", func(t *testing.T) {
		scope := testScope(t)
		after, reason := Admit(State{}, scope, Instant{At: instant(time.Hour).At}, instant(6*time.Hour), readyCounts())
		if reason != Unavailable || after != (State{}) {
			t.Fatal("admission sampled unavailable time or issued state")
		}
		if delivered, reason := Deliver(after, scope, true); reason != Unavailable || delivered != after {
			t.Fatal("unavailable admission enabled delivery")
		}
	})
	t.Run("UnavailableOnRead", func(t *testing.T) {
		assertDistinctRefusals(t)
		state, scope := admitted(t, 6*time.Hour)
		after, reason := Authenticate(state, scope, agent, Instant{At: instant(7 * time.Hour).At})
		if reason != Unavailable || after != state {
			t.Fatal("unavailable read altered state or granted authentication")
		}
		if next, reason := Authenticate(after, scope, agent, instant(time.Hour)); reason != Allowed || next.Window.HighWater != instant(time.Hour).At {
			t.Fatal("unavailable read prevented a later valid read")
		}
	})
	t.Run("UnavailableOnWrite", func(t *testing.T) {
		assertDistinctRefusals(t)
		state, scope := admitted(t, 6*time.Hour)
		read, reason := Authenticate(state, scope, agent, instant(time.Hour))
		if reason != Allowed {
			t.Fatal("fixture read refused")
		}
		after, reason := RecheckWrite(read, scope, agent, Instant{At: instant(7 * time.Hour).At})
		if reason != Unavailable || after != read {
			t.Fatal("unavailable write changed the mark or latch")
		}
		if next, reason := RecheckWrite(after, scope, agent, instant(2*time.Hour)); reason != Allowed || next != read {
			t.Fatal("unavailable write prevented a later valid write")
		}
	})
	t.Run("AtHighWater", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		read, reason := Authenticate(state, scope, agent, instant(time.Hour))
		if reason != Allowed || read.Window.HighWater != instant(time.Hour).At {
			t.Fatal("first available sample did not advance the mark")
		}
		if after, reason := Authenticate(read, scope, agent, instant(time.Hour)); reason != Allowed || after != read {
			t.Fatal("equal in-window sample refused or changed state")
		}
	})
	t.Run("BelowAdmission", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		after, reason := Authenticate(state, scope, agent, instant(-time.Nanosecond))
		if reason != Regression || !after.Window.Closed || after.Window.HighWater != instant(0).At {
			t.Fatal("pre-admission sample failed to latch or lowered the mark")
		}
	})
	t.Run("BelowHighWater", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		read, reason := Authenticate(state, scope, agent, instant(2*time.Hour))
		if reason != Allowed {
			t.Fatal("fixture read refused")
		}
		after, reason := Authenticate(read, scope, agent, instant(time.Hour))
		if reason != Regression || !after.Window.Closed || after.Window.HighWater != instant(2*time.Hour).At {
			t.Fatal("in-window regression failed to latch or lowered the mark")
		}
		closed, reason := Authenticate(after, scope, agent, instant(3*time.Hour))
		if reason != Closed || !closed.Window.Closed || closed.Window.HighWater != instant(3*time.Hour).At {
			t.Fatal("an available sample on latched state did not advance the mark while refusing")
		}
		if unavailable, reason := Authenticate(closed, scope, agent, Instant{}); reason != Unavailable || unavailable != closed {
			t.Fatal("unavailable sample altered closed state")
		}
	})
	t.Run("BelowAdmissionRestart", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		latched, reason := Authenticate(state, scope, agent, instant(-time.Nanosecond))
		if reason != Regression || !latched.Window.Closed {
			t.Fatal("pre-admission regression failed to latch before reconstruction")
		}
		restored := reconstructed(t, latched, scope)
		if after, reason := Authenticate(restored, scope, agent, instant(0)); reason != Closed || after != restored || !after.Window.Closed {
			t.Fatal("reconstruction and correction reopened a pre-admission regression")
		}
	})
	t.Run("BelowHighWaterRestart", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		read, reason := Authenticate(state, scope, agent, instant(2*time.Hour))
		if reason != Allowed {
			t.Fatal("fixture read refused")
		}
		latched, reason := Authenticate(read, scope, agent, instant(time.Hour))
		if reason != Regression || !latched.Window.Closed {
			t.Fatal("in-window regression failed to latch before reconstruction")
		}
		restored := reconstructed(t, latched, scope)
		if !restored.Window.Closed {
			t.Fatal("reconstruction discarded permanent closure")
		}
		if after, reason := Authenticate(restored, scope, agent, instant(3*time.Hour)); reason != Closed || !after.Window.Closed {
			t.Fatal("reconstruction and correction reopened a regression")
		}
	})
	t.Run("BelowHighWaterAfterRestart", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		read, reason := Authenticate(state, scope, agent, instant(2*time.Hour))
		if reason != Allowed {
			t.Fatal("fixture read refused")
		}
		restored := reconstructed(t, read, scope)
		if restored.Window.HighWater != instant(2*time.Hour).At {
			t.Fatal("reconstruction discarded the authentication mark")
		}
		after, reason := Authenticate(restored, scope, agent, instant(time.Hour))
		if reason != Regression || !after.Window.Closed || after.Window.HighWater != instant(2*time.Hour).At {
			t.Fatal("restart permitted regression below the prior mark")
		}
	})
	t.Run("ResumeBeforeDeadline", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		read, reason := Authenticate(state, scope, agent, instant(time.Hour))
		if reason != Allowed {
			t.Fatal("fixture read refused")
		}
		restored := reconstructed(t, read, scope)
		after, reason := Authenticate(restored, scope, agent, instant(2*time.Hour))
		if reason != Allowed || after.Window.HighWater != instant(2*time.Hour).At || after.Window.Closed {
			t.Fatal("valid reconstruction could not resume")
		}
		assertBounds(t, state, after)
	})
	for _, test := range []struct {
		name    string
		expiry  time.Duration
		bound   time.Duration
		restore bool
	}{
		{"ReplayDoesNotExtendAuthorization", 6 * time.Hour, 6 * time.Hour, false},
		{"ReplayDoesNotExtendHorizon", 30 * time.Hour, 24 * time.Hour, false},
		{"RestartDoesNotExtendAuthorization", 6 * time.Hour, 6 * time.Hour, true},
		{"RestartDoesNotExtendHorizon", 30 * time.Hour, 24 * time.Hour, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			state, scope := admitted(t, test.expiry)
			var next State
			if test.restore {
				next = reconstructed(t, state, scope)
			} else {
				var reason Reason
				next, reason = Admit(state, scope, instant(time.Hour), instant(48*time.Hour), readyCounts())
				if reason != AlreadyAdmitted || next != state {
					t.Fatal("replay accepted or altered the admitted state")
				}
			}
			assertBounds(t, state, next)
			before, reason := Authenticate(next, scope, agent, instant(test.bound-time.Nanosecond))
			if reason != Allowed {
				t.Fatal("last in-window sample refused after replay or restart")
			}
			after, reason := Authenticate(before, scope, agent, instant(test.bound))
			if reason != Expired {
				t.Fatal("original deadline reopened")
			}
			assertBounds(t, state, after)
		})
	}
	t.Run("ExpiryThenRewind", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		expired, reason := Authenticate(state, scope, agent, instant(6*time.Hour))
		if reason != Expired || expired.Window.Closed {
			t.Fatal("expiry must refuse without requiring a latch")
		}
		if expired.Window.HighWater != instant(6*time.Hour).At {
			t.Fatal("refused expiry sample failed to advance the mark")
		}
		after, reason := Authenticate(expired, scope, agent, instant(6*time.Hour-time.Nanosecond))
		if reason != Regression || !after.Window.Closed || after.Window.HighWater != expired.Window.HighWater {
			t.Fatal("rewind after observed expiry reopened the window")
		}
	})
	t.Run("ExpiredRestart", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		expired, reason := Authenticate(state, scope, agent, instant(6*time.Hour))
		if reason != Expired || expired.Window.Closed || expired.Window.HighWater != instant(6*time.Hour).At {
			t.Fatal("deadline was not recorded as an expired authentication sample")
		}
		later, reason := Authenticate(expired, scope, agent, instant(7*time.Hour))
		if reason != Expired || later.Window.HighWater != instant(7*time.Hour).At || later.Window.Closed {
			t.Fatal("already expired authentication did not observe the later sample")
		}
		restored := reconstructed(t, later, scope)
		after, reason := Authenticate(restored, scope, agent, instant(6*time.Hour-time.Nanosecond))
		if reason != Regression || !after.Window.Closed || after.Window.HighWater != instant(7*time.Hour).At {
			t.Fatal("reconstructed expiry allowed a previously in-window instant")
		}
	})
	t.Run("WriteRecheck", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		read, reason := Authenticate(state, scope, agent, instant(2*time.Hour))
		if reason != Allowed || read.Window.HighWater != instant(2*time.Hour).At {
			t.Fatal("successful read failed to advance the mark")
		}
		expired, reason := RecheckWrite(read, scope, agent, instant(6*time.Hour))
		if reason != Expired || !expired.Window.Closed || expired.Window.HighWater != read.Window.HighWater {
			t.Fatal("write across the deadline failed to return closure alone")
		}
		restored := reconstructed(t, expired, scope)
		if after, reason := Authenticate(restored, scope, agent, instant(6*time.Hour-time.Nanosecond)); reason != Closed || !after.Window.Closed {
			t.Fatal("closure from refused write was lost after reconstruction")
		}
		regressed, reason := RecheckWrite(read, scope, agent, instant(time.Hour))
		if reason != Regression || !regressed.Window.Closed || regressed.Window.HighWater != read.Window.HighWater {
			t.Fatal("write behind a later read failed to return closure alone")
		}
		assertBounds(t, read, regressed)
	})
	for _, test := range []struct {
		name   string
		expiry Instant
	}{
		{"MissingExpiry", Instant{At: instant(6 * time.Hour).At}},
		{"ExpiryBeforeAdmission", instant(-time.Nanosecond)},
		{"ExpiryEqualAdmission", instant(0)},
	} {
		t.Run(test.name, func(t *testing.T) {
			scope := testScope(t)
			after, reason := Admit(State{}, scope, instant(0), test.expiry, readyCounts())
			if reason != InvalidExpiry || after != (State{}) {
				t.Fatal("invalid owner expiry granted admission or returned state")
			}
			if delivered, reason := Deliver(after, scope, true); reason != Unavailable || delivered != after {
				t.Fatal("invalid owner expiry enabled delivery")
			}
		})
	}
	t.Run("WriteKeepsHighWater", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		read, reason := Authenticate(state, scope, agent, instant(time.Hour))
		if reason != Allowed || read.Window.HighWater != instant(time.Hour).At {
			t.Fatal("read did not set the mark")
		}
		writeScopes := []struct {
			at     time.Duration
			reason Reason
			closed bool
		}{
			{2 * time.Hour, Allowed, false},
			{6 * time.Hour, Expired, true},
		}
		for _, sample := range writeScopes {
			after, reason := RecheckWrite(read, scope, agent, instant(sample.at))
			if after.Window.HighWater != instant(time.Hour).At {
				t.Fatal("write recheck advanced the authentication mark")
			}
			if reason != sample.reason || after.Window.Closed != sample.closed {
				t.Fatal("write recheck returned the wrong decision or closure")
			}
			assertBounds(t, read, after)
		}
	})
}

func TestStandaloneGrants(t *testing.T) {
	t.Run("FirstAdmission", func(t *testing.T) {
		state, scope := admitted(t, 30*time.Hour)
		want := Grant{Status: LiveGrant, Deadline: instant(24 * time.Hour).At}
		if state.Operator != want || state.Agent != want || state.Curator != (Grant{}) ||
			state.Window.Admission != instant(0).At || state.Window.Deadline != want.Deadline ||
			state.Window.HighWater != instant(0).At || state.Window.AuthorizationExpiry != instant(30*time.Hour).At ||
			state.Delivered || state.BootstrapConsumed || state.Seed != readyCounts() || state.Binding != scope.Expected.Identity {
			t.Fatal("first admission did not establish exactly the initial bound pair and seed")
		}
		if after, reason := Authenticate(state, scope, GrantUse{Kind: AgentGrant}, instant(time.Hour)); reason != Unauthorized || after != state {
			t.Fatal("unverified grant sampled time or authenticated")
		}
	})
	for _, test := range []struct {
		name   string
		grant  GrantKind
		sample time.Duration
		want   Reason
	}{
		{"OperatorBefore", OperatorGrant, 6*time.Hour - time.Nanosecond, Allowed},
		{"AgentBefore", AgentGrant, 6*time.Hour - time.Nanosecond, Allowed},
		{"OperatorAt", OperatorGrant, 6 * time.Hour, Expired},
		{"AgentAt", AgentGrant, 6 * time.Hour, Expired},
	} {
		t.Run(test.name, func(t *testing.T) {
			state, scope := admitted(t, 6*time.Hour)
			after, reason := Authenticate(state, scope, verified(test.grant), instant(test.sample))
			if reason != test.want || after.Operator != state.Operator || after.Agent != state.Agent {
				t.Fatal("initial grant decision or grant bound differs")
			}
			assertBounds(t, state, after)
		})
	}
	t.Run("SameBootstrap", func(t *testing.T) {
		scope := testScope(t)
		adopted, reason := AdoptBootstrap(State{}, scope, InitialBootstrap)
		if reason != Allowed || adopted.Bootstrap != InitialBootstrap || adopted.BootstrapConsumed {
			t.Fatal("first inert adoption failed")
		}
		restored := reconstructed(t, adopted, scope)
		if after, reason := AdoptBootstrap(restored, scope, InitialBootstrap); reason != Allowed || after != adopted {
			t.Fatal("identical adoption was not a no-op")
		}
		committed, reason := Admit(adopted, scope, instant(0), instant(6*time.Hour), readyCounts())
		if reason != Allowed {
			t.Fatal("fixture admission refused")
		}
		restored = reconstructed(t, committed, scope)
		after, reason := AdoptBootstrap(restored, scope, InitialBootstrap)
		if reason != Allowed || after != committed {
			t.Fatal("identical consumed adoption changed state after restart")
		}
		assertBounds(t, committed, after)
	})
	t.Run("DifferentBootstrap", func(t *testing.T) {
		scope := testScope(t)
		adopted, reason := AdoptBootstrap(State{}, scope, InitialBootstrap)
		if reason != Allowed {
			t.Fatal("fixture adoption refused")
		}
		if after, reason := AdoptBootstrap(adopted, scope, OtherBootstrap); reason != Conflict || after != adopted {
			t.Fatal("different adoption replaced the original before admission")
		}
		committed, reason := Admit(adopted, scope, instant(0), instant(6*time.Hour), readyCounts())
		if reason != Allowed {
			t.Fatal("fixture admission refused")
		}
		after, reason := AdoptBootstrap(reconstructed(t, committed, scope), scope, OtherBootstrap)
		if reason != Conflict || after != committed {
			t.Fatal("different adoption reopened committed admission")
		}
		assertBounds(t, committed, after)
	})
	t.Run("LoginAfterCommit", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		before := state
		if Login(state, scope) != Unsupported || state != before {
			t.Fatal("bootstrap Login changed or reopened admission")
		}
		assertBounds(t, before, state)
	})
	t.Run("RecoveryLogin", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		recovered := reconstructed(t, state, scope)
		if Login(recovered, scope) != Unsupported || recovered != state {
			t.Fatal("independent recovery context enabled bootstrap Login")
		}
		assertBounds(t, state, recovered)
	})
	for _, test := range []struct {
		name string
		kind GrantKind
	}{
		{"MintOperator", OperatorGrant},
		{"MintAgent", AgentGrant},
		{"MintCurator", CuratorGrant},
		{"MintUnknown", GrantKind(99)},
	} {
		t.Run(test.name, func(t *testing.T) {
			state, scope := admitted(t, 6*time.Hour)
			before := state
			if Mint(state, scope, test.kind) != Unsupported || state != before {
				t.Fatal("later mint returned an authorization or changed state")
			}
			assertBounds(t, before, state)
		})
	}
	t.Run("DuplicateAdmission", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		after, reason := Admit(state, scope, instant(0), instant(6*time.Hour), readyCounts())
		if reason != AlreadyAdmitted || after != state {
			t.Fatal("duplicate admission changed the initial state")
		}
		assertBounds(t, state, after)
	})
	t.Run("LostDelivery", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		committed, reason := Deliver(state, scope, true)
		if reason != Allowed || !committed.Delivered {
			t.Fatal("initial delivery did not commit its once-only marker")
		}
		restored := reconstructed(t, committed, scope)
		after, reason := Deliver(restored, scope, true)
		if reason != Unavailable || after != committed {
			t.Fatal("lost response enabled a later delivery")
		}
		assertBounds(t, state, after)
	})
	t.Run("Redelivery", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		delivered, reason := Deliver(state, scope, true)
		if reason != Allowed || !delivered.Delivered {
			t.Fatal("first completed delivery refused")
		}
		after, reason := Deliver(delivered, scope, true)
		if reason != Unavailable || after != delivered || after.Operator != state.Operator || after.Agent != state.Agent {
			t.Fatal("replay repeated delivery or changed grants")
		}
		assertBounds(t, state, after)
	})
	for _, test := range []struct {
		name    string
		revoke  GrantKind
		remains GrantKind
	}{
		{"RevokeOperator", OperatorGrant, AgentGrant},
		{"RevokeAgent", AgentGrant, OperatorGrant},
	} {
		t.Run(test.name, func(t *testing.T) {
			state, scope := admitted(t, 6*time.Hour)
			after, reason := Revoke(state, scope, test.revoke, true)
			want := state
			if test.revoke == OperatorGrant {
				want.Operator.Status = RevokedGrant
			} else {
				want.Agent.Status = RevokedGrant
			}
			if reason != Allowed || after != want {
				t.Fatal("revocation did not affect exactly the requested grant")
			}
			restored := reconstructed(t, after, scope)
			if decision, reason := Authenticate(restored, scope, verified(test.revoke), instant(time.Hour)); reason != Revoked || decision != restored {
				t.Fatal("reconstructed revoked grant authenticated or sampled time")
			}
			if decision, reason := Authenticate(restored, scope, verified(test.remains), instant(6*time.Hour-time.Nanosecond)); reason != Allowed || decision.Operator != want.Operator || decision.Agent != want.Agent {
				t.Fatal("unaffected grant lost its original bound")
			}
			if _, reason := Authenticate(restored, scope, verified(test.remains), instant(6*time.Hour)); reason != Expired {
				t.Fatal("unaffected grant exceeded its original bound")
			}
			if decision, reason := Revoke(restored, scope, test.revoke, true); reason != Revoked || decision != restored {
				t.Fatal("repeated revocation changed a terminal grant")
			}
			closed := state
			closed.Window.Closed = true
			if decision, reason := Revoke(closed, scope, test.revoke, true); reason != Allowed || !decision.Window.Closed {
				t.Fatal("closure prevented revocation")
			}
			assertBounds(t, state, restored)
		})
	}
	t.Run("RevokeThenMint", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		revoked, reason := Revoke(state, scope, AgentGrant, true)
		if reason != Allowed || revoked.Agent.Status != RevokedGrant {
			t.Fatal("fixture revocation refused")
		}
		restored := reconstructed(t, revoked, scope)
		if Mint(restored, scope, AgentGrant) != Unsupported {
			t.Fatal("mint authorized a replacement for a revoked grant")
		}
		if after, reason := Authenticate(restored, scope, verified(AgentGrant), instant(time.Hour)); reason != Revoked || after != restored {
			t.Fatal("revoked grant reopened after mint attempt")
		}
		assertBounds(t, state, restored)
	})
	for _, test := range []struct {
		name   string
		sample time.Duration
		reason Reason
	}{
		{"ReopenBefore", time.Hour, Allowed},
		{"ReopenAfter", 6*time.Hour + time.Nanosecond, Expired},
	} {
		t.Run(test.name, func(t *testing.T) {
			state, scope := admitted(t, 6*time.Hour)
			restored := reconstructed(t, state, scope)
			after, reason := Authenticate(restored, scope, verified(OperatorGrant), instant(test.sample))
			if reason != test.reason || after.Operator != state.Operator || after.Agent != state.Agent {
				t.Fatal("reopen changed a grant or its original boundary")
			}
			assertBounds(t, state, after)
		})
	}
	t.Run("LoginBeforeAdmission", func(t *testing.T) {
		scope := testScope(t)
		if Login(State{}, scope) != Unsupported {
			t.Fatal("bootstrap Login enabled before admission")
		}
		adopted, reason := AdoptBootstrap(State{}, scope, InitialBootstrap)
		if reason != Allowed || Login(adopted, scope) != Unsupported || adopted.Admitted || adopted.BootstrapConsumed {
			t.Fatal("adoption enabled bootstrap Login before admission")
		}
	})
	for _, test := range []struct {
		name string
		base State
	}{
		{"LiveOperator", State{Operator: Grant{Status: LiveGrant}}},
		{"LiveAgent", State{Agent: Grant{Status: LiveGrant}}},
		{"LiveCurator", State{Curator: Grant{Status: LiveGrant}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			scope := testScope(t)
			after, reason := Admit(test.base, scope, instant(0), instant(6*time.Hour), readyCounts())
			if reason != LiveGrantExists || after != test.base {
				t.Fatal("single live grant did not block admission")
			}
		})
	}
	t.Run("ConsumeAdopted", func(t *testing.T) {
		scope := testScope(t)
		adopted, reason := AdoptBootstrap(State{}, scope, InitialBootstrap)
		if reason != Allowed || adopted.BootstrapConsumed {
			t.Fatal("adoption consumed bootstrap before admission")
		}
		after, reason := Admit(adopted, scope, instant(0), instant(6*time.Hour), readyCounts())
		if reason != Allowed || !after.BootstrapConsumed || adopted.BootstrapConsumed || after.Bootstrap != InitialBootstrap {
			t.Fatal("successful admission did not consume adopted bootstrap exactly once")
		}
	})
	t.Run("NoConsumeOnRefusal", func(t *testing.T) {
		scope := testScope(t)
		adopted, reason := AdoptBootstrap(State{}, scope, InitialBootstrap)
		if reason != Allowed {
			t.Fatal("fixture adoption refused")
		}
		after, reason := Admit(adopted, scope, instant(0), instant(0), readyCounts())
		if reason != InvalidExpiry || after != adopted || after.BootstrapConsumed {
			t.Fatal("refused admission consumed bootstrap or changed original state")
		}
		assertBounds(t, adopted, after)
	})
	t.Run("AwaitCompletion", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		after, reason := Deliver(state, scope, false)
		if reason != Unavailable || after != state {
			t.Fatal("delivery before completion was possible")
		}
		after, reason = Deliver(after, scope, true)
		if reason != Allowed || !after.Delivered {
			t.Fatal("confirmed completion did not enable first delivery")
		}
		assertBounds(t, state, after)
	})
	t.Run("ReadbackNoDelivery", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		status := Readback(state, scope)
		if status != Allowed {
			t.Fatal("readback did not give value-free ready status")
		}
		unreadable := scope
		unreadable.Observed.Readable = false
		if Readback(state, unreadable) != InvalidReceipt {
			t.Fatal("readback leaked ready status without a readable receipt")
		}
		committed, reason := Deliver(state, scope, true)
		if reason != Allowed || !committed.Delivered || Readback(committed, scope) != status {
			t.Fatal("status observation affected first delivery or exposed delivery state")
		}
		if after, reason := Deliver(committed, scope, true); reason != Unavailable || after != committed {
			t.Fatal("readback allowed redelivery")
		}
		assertBounds(t, state, committed)
	})
	for _, test := range []struct {
		name  string
		usage Counts
	}{
		{"CreateOperatorEmpty", Counts{}},
		{"CreateOperatorFull", readyCounts()},
	} {
		t.Run(test.name, func(t *testing.T) {
			state, scope := admitted(t, 6*time.Hour)
			decision := Decide(state, Request{
				Operation: CreateOperator, Scope: scope, Grant: verified(OperatorGrant),
				ReadAt: instant(0), Usage: Usage{Memberships: test.usage},
			})
			if decision.Reason != Unsupported || decision.Capacity != (Capacity{}) || decision.State != state {
				t.Fatal("operator creation was not refused ahead of quota")
			}
			assertBounds(t, state, decision.State)
		})
	}
}

func TestStandaloneCapacity(t *testing.T) {
	for _, test := range []struct {
		name      string
		operation Operation
		counts    Counts
		want      Capacity
	}{
		{"BelowOperator", CreateOperator, Counts{}, Capacity{Probed: OperatorSeats}},
		{"AtSeedOperator", CreateOperator, Counts{Operators: 1}, Capacity{Probed: OperatorSeats, Blocked: OperatorSeats}},
		{"BelowRealm", CreateRealm, Counts{}, Capacity{Probed: Realms}},
		{"AtSeedRealm", CreateRealm, Counts{Realms: 1}, Capacity{Probed: Realms, Blocked: Realms}},
		{"BelowAccountAgent", CreateAgent, Counts{}, Capacity{Probed: AccountAgents | RealmAgents}},
		{"AtSeedAccountAgent", CreateAgent, Counts{AccountAgents: 1}, Capacity{Probed: AccountAgents | RealmAgents, Blocked: AccountAgents}},
		{"BelowRealmAgent", CreateAgent, Counts{AccountAgents: 1}, Capacity{Probed: AccountAgents | RealmAgents, Blocked: AccountAgents}},
		{"AtSeedRealmAgent", CreateAgent, Counts{RealmAgents: 1}, Capacity{Probed: AccountAgents | RealmAgents, Blocked: RealmAgents}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if membershipCapacity(test.operation, test.counts) != test.want {
				t.Fatal("numeric capacity check evaluated or blocked the wrong dimension")
			}
		})
	}
	t.Run("AgentOtherRealm", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		decision := Decide(state, Request{
			Operation: CreateAgent, Scope: scope, Grant: verified(OperatorGrant), ReadAt: instant(0),
			TargetRealm: "realm-b", Usage: Usage{Memberships: Counts{Operators: 1, Realms: 1, AccountAgents: 1}},
		})
		if decision.Reason != Quota || decision.Capacity != (Capacity{Probed: AccountAgents | RealmAgents, Blocked: AccountAgents}) {
			t.Fatal("agent in another realm did not encounter only the account cap")
		}
		if decision.State != state {
			t.Fatal("refused membership altered original data")
		}
	})
	t.Run("SeededAgent", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		decision := Decide(state, Request{
			Operation: CreateAgent, Scope: scope, Grant: verified(OperatorGrant), ReadAt: instant(0),
			TargetRealm: scope.Expected.Realm,
		})
		if decision.Reason != Quota || decision.Capacity != (Capacity{Probed: AccountAgents | RealmAgents, Blocked: AccountAgents | RealmAgents}) ||
			decision.State != state {
			t.Fatal("seeded agent did not block both dimensions with unchanged state")
		}
	})
	t.Run("SecondMembership", func(t *testing.T) {
		if room := membershipCapacity(CreateRealm, Counts{}); room != (Capacity{Probed: Realms}) {
			t.Fatal("first numeric contender lacked room")
		}
		state, scope := admitted(t, 6*time.Hour)
		if state.Seed != readyCounts() {
			t.Fatal("first admission did not supply updated membership counts")
		}
		second := Decide(state, Request{
			Operation: CreateRealm, Scope: scope, Grant: verified(OperatorGrant), ReadAt: instant(0),
			Usage: Usage{Memberships: state.Seed},
		})
		if second.Reason != Quota || second.Capacity != (Capacity{Probed: Realms, Blocked: Realms}) || second.State != state {
			t.Fatal("second contender did not observe the first membership")
		}
	})
	t.Run("IncompleteSeed", func(t *testing.T) {
		scope := testScope(t)
		for _, counts := range []Counts{
			{},
			{Realms: 1, AccountAgents: 1, RealmAgents: 1},
			{Operators: 1, AccountAgents: 1, RealmAgents: 1},
			{Operators: 1, Realms: 1, RealmAgents: 1},
			{Operators: 1, Realms: 1, AccountAgents: 1},
		} {
			after, reason := Admit(State{}, scope, instant(0), instant(6*time.Hour), counts)
			if reason != IncompleteSeed || after != (State{}) {
				t.Fatal("incomplete seed admitted")
			}
		}
		state, scope := admitted(t, 6*time.Hour)
		state.Seed = Counts{}
		if after, reason := Restore(state, scope); reason != IncompleteSeed || after != state {
			t.Fatal("zero counts were accepted as a reconstructed ready seed")
		}
		if after, reason := Authenticate(state, scope, verified(AgentGrant), instant(time.Hour)); reason != IncompleteSeed || after != state {
			t.Fatal("incomplete admitted state sampled time or authenticated")
		}
	})
}

func factRequest(scope Scope) Request {
	return Request{
		Operation: SetFact, Scope: scope, Grant: verified(AgentGrant), ReadAt: instant(time.Hour),
		WriteScope: scope, WriteAt: instant(2 * time.Hour),
		Fact: FactInput{
			Address:  FactAddress{Subject: "subject-a", Predicate: "predicate-a"},
			Resolved: true, Nonsensitive: true, Value: "value-a", IdempotencyKey: "request-a",
		},
	}
}

func otherFactRequest(scope Scope) Request {
	request := factRequest(scope)
	request.Fact.Address = FactAddress{Subject: "subject-b", Predicate: "predicate-b"}
	request.Fact.Value = "value-b"
	request.Fact.IdempotencyKey = "request-b"
	return request
}

func requireFirstFact(t *testing.T, state State, request Request) State {
	t.Helper()
	decision := Decide(state, request)
	want := FactRecord{
		Present: true, Head: FactHead{Address: request.Fact.Address, Value: request.Fact.Value}, Assertion: request.Fact,
	}
	if decision.Reason != Allowed || !decision.FactWritten || decision.Fact != want || decision.State.Fact != want ||
		decision.Capacity != (Capacity{Probed: StoredFacts}) || decision.HostedDispatch != NoOperation {
		t.Fatal("first fact did not create exactly its head and assertion")
	}
	if decision.State.Window.HighWater != request.ReadAt.At || decision.State.Window != decision.AuthenticatedWindow ||
		decision.State.Seed != state.Seed {
		t.Fatal("fact write advanced the mark or altered membership")
	}
	return decision.State
}

func refuseFact(t *testing.T, state State, request Request, wantReason Reason, wantCapacity Capacity) {
	t.Helper()
	decision := Decide(state, request)
	if decision.Reason != wantReason || decision.Capacity != wantCapacity || decision.HostedDispatch != NoOperation ||
		decision.FactWritten || decision.Fact != (FactRecord{}) || decision.State != state {
		t.Fatal("refused fact operation returned an outcome, changed state or used the wrong stage")
	}
}

func TestStandaloneFacts(t *testing.T) {
	t.Run("FirstSet", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		request := factRequest(scope)
		requireFirstFact(t, state, request)

		request.WriteAt = instant(6 * time.Hour)
		denied := Decide(state, request)
		if denied.Reason != Expired || denied.FactWritten || denied.State.Fact != state.Fact || denied.State.Seed != state.Seed ||
			denied.AuthenticatedWindow.Closed || !denied.State.Window.Closed ||
			denied.AuthenticatedWindow.HighWater != request.ReadAt.At || denied.State.Window.HighWater != request.ReadAt.At {
			t.Fatal("refused first write did not separate authentication and write closure")
		}
		assertBounds(t, state, denied.State)

		request.WriteAt = instant(2 * time.Hour)
		request.WriteScope = testScope(t)
		request.WriteScope.Observed.Readable = false
		denied = Decide(state, request)
		if denied.Reason != InvalidReceipt || denied.FactWritten || denied.State.Fact != state.Fact ||
			denied.State.Window.Closed || denied.State.Window.HighWater != request.ReadAt.At {
			t.Fatal("fact write did not recheck its own receipt observation")
		}

		for _, input := range []FactInput{
			{Address: request.Fact.Address, Nonsensitive: true, Value: "value-a", IdempotencyKey: "request-a"},
			{Address: request.Fact.Address, Resolved: true, Value: "value-a", IdempotencyKey: "request-a"},
		} {
			request.ReadAt = instant(0)
			request.Fact = input
			refuseFact(t, state, request, InvalidFact, Capacity{})
		}
	})
	t.Run("Replay", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		request := factRequest(scope)
		committed := requireFirstFact(t, state, request)
		request.Usage.Stored = 1
		request.WriteAt = Instant{}
		decision := Decide(committed, request)
		if decision.Reason != Allowed || decision.Fact != committed.Fact {
			t.Fatal("identical same-key replay did not recover the committed outcome")
		}
		if decision.FactWritten || decision.Capacity != (Capacity{}) || decision.State != committed {
			t.Fatal("replay probed quota or repeated a write")
		}
	})
	t.Run("KeylessEmpty", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		request := factRequest(scope)
		request.ReadAt = instant(0)
		request.Fact.IdempotencyKey = ""
		refuseFact(t, state, request, InvalidFact, Capacity{})
	})
	t.Run("KeylessFull", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		request := factRequest(scope)
		state = requireFirstFact(t, state, request)
		request.Usage.Stored = 1
		request.Fact.IdempotencyKey = ""
		refuseFact(t, state, request, InvalidFact, Capacity{})
	})
	t.Run("ChangedValue", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		request := factRequest(scope)
		committed := requireFirstFact(t, state, request)
		request.Fact.Value = "value-b"
		decision := Decide(committed, request)
		if decision.Reason != Conflict || decision.FactWritten || decision.Fact != (FactRecord{}) {
			t.Fatal("same key with changed payload was not refused")
		}
		if decision.State != committed || decision.Capacity != (Capacity{}) {
			t.Fatal("changed payload altered committed data or probed quota")
		}
	})
	t.Run("DifferentKey", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		request := factRequest(scope)
		committed := requireFirstFact(t, state, request)
		request.Fact.IdempotencyKey = "request-b"
		refuseFact(t, committed, request, Conflict, Capacity{})
	})
	t.Run("ChangedAddressSameKey", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		request := factRequest(scope)
		committed := requireFirstFact(t, state, request)
		request.Fact.Address = otherFactRequest(scope).Fact.Address
		refuseFact(t, committed, request, Conflict, Capacity{})
	})
	t.Run("CorrectionFreshKey", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		request := factRequest(scope)
		committed := requireFirstFact(t, state, request)
		request.Fact.Value = "value-b"
		request.Fact.IdempotencyKey = "request-b"
		refuseFact(t, committed, request, Conflict, Capacity{})
	})
	t.Run("NewAddressFreshKey", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		committed := requireFirstFact(t, state, factRequest(scope))
		refuseFact(t, committed, otherFactRequest(scope), Quota, Capacity{Probed: StoredFacts, Blocked: StoredFacts})
	})
	t.Run("ExactRead", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		request := factRequest(scope)
		committed := requireFirstFact(t, state, request)
		request.Operation = ReadFact
		request.Usage.Stored = 1
		request.Fact = FactInput{Address: request.Fact.Address, Resolved: true}
		request.WriteAt = Instant{}
		decision := Decide(committed, request)
		if decision.Reason != Allowed || decision.Fact != committed.Fact || decision.FactWritten ||
			decision.Capacity != (Capacity{}) || decision.State != committed {
			t.Fatal("exact read at capacity failed or tried to write")
		}
	})
	t.Run("OtherRead", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		committed := requireFirstFact(t, state, factRequest(scope))
		request := otherFactRequest(scope)
		request.Operation = ReadFact
		request.Usage.Stored = 1
		refuseFact(t, committed, request, FactAbsent, Capacity{})
	})
	for _, test := range []struct {
		name    string
		reverse bool
	}{
		{"RaceAB", false},
		{"RaceBA", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			state, scope := admitted(t, 6*time.Hour)
			a := factRequest(scope)
			b := otherFactRequest(scope)
			if a.Fact.Address == b.Fact.Address || a.Fact.IdempotencyKey == b.Fact.IdempotencyKey {
				t.Fatal("fixture contenders must be independent")
			}
			first, second := a, b
			if test.reverse {
				first, second = b, a
			}
			requireFirstFact(t, state, second)
			winner := requireFirstFact(t, state, first)
			refuseFact(t, winner, second, Quota, Capacity{Probed: StoredFacts, Blocked: StoredFacts})

			closed, reason := RecheckWrite(winner, scope, verified(AgentGrant), instant(6*time.Hour))
			if reason != Expired || !closed.Window.Closed || closed.Window.HighWater != winner.Window.HighWater {
				t.Fatal("refused write recheck did not return just the closure")
			}
			restored := reconstructed(t, closed, scope)
			if restored.Fact.Head != winner.Fact.Head || restored.Fact.Assertion != winner.Fact.Assertion ||
				!restored.Fact.Present || restored.Fact.Head.Address.Subject != first.Fact.Address.Subject || restored.Seed != winner.Seed {
				t.Fatal("write closure or reconstruction lost the existing head, assertion, subject or membership")
			}
			refuseFact(t, restored, second, Closed, Capacity{})
		})
	}
	for _, test := range []struct {
		name      string
		operation Operation
	}{
		{"Alias", AliasFact},
		{"Supersede", SupersedeFact},
		{"Delete", DeleteFact},
		{"Recreate", RecreateFact},
		{"Trim", TrimFacts},
	} {
		t.Run(test.name, func(t *testing.T) {
			state, scope := admitted(t, 6*time.Hour)
			request := factRequest(scope)
			committed := requireFirstFact(t, state, request)
			request.Operation = test.operation
			refuseFact(t, committed, request, Unsupported, Capacity{})
		})
	}
}

type decisionCounter struct {
	quota     int
	transport int
}

func (counter *decisionCounter) observe(decision Decision) {
	if decision.Capacity.Probed != 0 {
		counter.quota++
	}
	if decision.HostedDispatch != NoOperation {
		counter.transport++
	}
}

func TestStandaloneDisabled(t *testing.T) {
	for _, test := range []struct {
		name      string
		operation Operation
	}{
		{"Memory", Memory},
		{"Vault", Vault},
		{"Messaging", Messaging},
		{"Requests", Requests},
		{"AgentEmailSend", AgentEmailSend},
		{"AgentEmailReceive", AgentEmailReceive},
		{"Collaboration", Collaboration},
		{"Transcript", Transcript},
		{"Capture", Capture},
		{"Curation", Curation},
		{"Avatar", Avatar},
		{"Preference", Preference},
		{"Support", Support},
		{"Sync", Sync},
	} {
		for _, usage := range []struct {
			suffix string
			value  Usage
		}{
			{"Full", Usage{Memberships: readyCounts(), Stored: 1}},
			{"Empty", Usage{}},
		} {
			t.Run(test.name+usage.suffix, func(t *testing.T) {
				state, scope := admitted(t, 6*time.Hour)
				request := factRequest(scope)
				request.Operation = test.operation
				request.Usage = usage.value
				var counter decisionCounter
				decision := Decide(state, request)
				counter.observe(decision)
				if decision.Reason != Disabled || decision.State != state || decision.FactWritten || counter.quota != 0 || counter.transport != 0 {
					t.Fatal("disabled surface did not refuse before quota and hosted work")
				}
				counter.observe(Decision{HostedDispatch: test.operation})
				if counter.transport != 1 || counter.quota != 0 {
					t.Fatal("test dispatch failed to exercise the same transport counter")
				}
				permitted := Decide(state, factRequest(scope))
				counter.observe(permitted)
				if permitted.Reason != Allowed || !permitted.FactWritten || counter.quota != 1 || counter.transport != 1 {
					t.Fatal("permitted fact did not exercise the same quota counter")
				}
			})
		}
	}
}

func TestStandaloneEffects(t *testing.T) {
	for _, test := range []struct {
		name      string
		operation Operation
		closed    bool
		reason    Reason
	}{
		{"Billing", Billing, false, Unsupported},
		{"Subscription", Subscription, false, Unsupported},
		{"ManagedSupport", ManagedSupport, false, Unsupported},
		{"DirectoryForward", DirectoryForward, false, Unsupported},
		{"Reporting", Reporting, false, Unsupported},
		{"PolicyUpload", PolicyUpload, false, Unsupported},
		{"Unknown", Operation(99), false, Unsupported},
		{"ClosedWithoutFallback", SetFact, true, Closed},
		{"Jobs", Jobs, false, Unsupported},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, usage := range []Usage{{}, {Memberships: readyCounts(), Stored: 1}} {
				state, scope := admitted(t, 6*time.Hour)
				if test.closed {
					var reason Reason
					state, reason = Authenticate(state, scope, verified(AgentGrant), instant(-time.Nanosecond))
					if reason != Regression || !state.Window.Closed {
						t.Fatal("fixture closure failed")
					}
				}
				request := factRequest(scope)
				request.Operation = test.operation
				request.ReadAt = instant(0)
				request.Usage = usage
				var counter decisionCounter
				decision := Decide(state, request)
				counter.observe(decision)
				if decision.Reason != test.reason || decision.State != state || decision.FactWritten || counter.quota != 0 || counter.transport != 0 {
					t.Fatal("surface refusal did not suppress quota and hosted work")
				}
				counter.observe(Decision{HostedDispatch: test.operation})
				if counter.transport != 1 || counter.quota != 0 {
					t.Fatal("test dispatch failed to exercise the same transport counter")
				}
			}
		})
	}
	t.Run("CounterControl", func(t *testing.T) {
		var counter decisionCounter
		counter.observe(Decision{})
		if counter != (decisionCounter{}) {
			t.Fatal("empty decision triggered a counter")
		}
		counter.observe(Decision{Capacity: Capacity{Probed: StoredFacts}, HostedDispatch: PolicyUpload})
		if counter.quota != 1 || counter.transport != 1 {
			t.Fatal("fixture did not exercise both counters")
		}
	})
	t.Run("Self", func(t *testing.T) {
		state, scope := admitted(t, 6*time.Hour)
		want := SelfStatus{Facts: Allowed, Transcript: Disabled, Messaging: Disabled, AgentEmail: Disabled}
		inWindow, status := Self(state, scope, verified(AgentGrant), instant(time.Hour))
		if status != want || inWindow.Window.HighWater != instant(time.Hour).At {
			t.Fatal("self projection failed to enable only facts with no retention or pruning")
		}
		expired, status := Self(inWindow, scope, verified(AgentGrant), instant(6*time.Hour))
		want.Facts = Expired
		if status != want || expired.Window.HighWater != instant(6*time.Hour).At {
			t.Fatal("expired facts lost their window reason or changed disabled retention surfaces")
		}
		latched, reason := Authenticate(expired, scope, verified(AgentGrant), instant(time.Hour))
		if reason != Regression || !latched.Window.Closed {
			t.Fatal("fixture closure failed")
		}
		_, status = Self(latched, scope, verified(AgentGrant), instant(6*time.Hour))
		want.Facts = Closed
		if status != want {
			t.Fatal("latched facts lost their window reason or changed disabled retention surfaces")
		}
	})
}
