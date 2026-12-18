package plans

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

// TestLoadCanonicalCatalog validates the REAL embedded catalog — the same
// document the Cloudflare Worker serves. An invalid catalog edit fails here
// before it can ship anywhere.
func TestLoadCanonicalCatalog(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(c.Plans) != 4 {
		t.Fatalf("catalog has %d plans; want 4", len(c.Plans))
	}
	if c.Updated != "2026-10-10" {
		t.Fatalf("catalog updated = %q; want 2026-10-10", c.Updated)
	}
	if c.Currency != "USD" {
		t.Fatalf("catalog currency = %q; want USD", c.Currency)
	}

	free, ok := c.Get(Free)
	if !ok || free.Paid() || !free.Available || free.Purchasable() {
		t.Fatalf("free = %+v; want available, unpaid, not purchasable", free)
	}
	if free.Name != "Personal" || free.Policies[TranscriptRetentionDaysPolicy] != 30 {
		t.Fatalf("free = %+v; want Personal with 30-day transcript retention", free)
	}
	if free.Policies[MessageRetentionDaysPolicy] != 30 {
		t.Fatalf("free policies = %v; want 30-day disabled-mailbox cleanup retention", free.Policies)
	}
	if free.Policies[MessagingEntitlementVersionPolicy] != MessagingEntitlementVersion {
		t.Fatalf("free policies = %v; want messaging entitlement marker v%d",
			free.Policies, MessagingEntitlementVersion)
	}
	if free.Policies[AgentEmailRetentionDaysPolicy] != 30 ||
		free.Policies[AgentEmailEntitlementVersionPolicy] != AgentEmailEntitlementVersion ||
		free.HasFeature(AgentEmailReceiveFeature) ||
		free.HasFeature(AgentEmailSendFeature) {
		t.Fatalf("free = %+v; want disabled agent email with 30-day cleanup", free)
	}
	if !free.HasFeature("memory") || !free.HasFeature("facts") ||
		free.HasFeature("secrets") || free.HasFeature(MessagingFeature) {
		t.Fatalf("free features = %v; want memory+facts, no secrets or messaging", free.Features)
	}

	std, ok := c.Get("standard")
	if !ok || !std.Purchasable() || std.PriceCents() != 3000 {
		t.Fatalf("standard = %+v; want purchasable at 3000 cents", std)
	}
	if !std.HasFeature("secrets") || !std.HasFeature(MessagingFeature) ||
		!std.HasFeature("collaboration") || !std.HasFeature("support") {
		t.Fatalf("standard features = %v; want secrets+messaging+collaboration+support", std.Features)
	}
	if std.Name != "Professional" || std.Policies[TranscriptRetentionDaysPolicy] != 90 {
		t.Fatalf("standard = %+v; want Professional with 90-day transcript retention", std)
	}
	if std.Policies[MessageRetentionDaysPolicy] != 90 {
		t.Fatalf("standard policies = %v; want 90-day message retention", std.Policies)
	}
	if std.Policies[AgentEmailRetentionDaysPolicy] != 90 ||
		!std.HasFeature(AgentEmailReceiveFeature) ||
		std.HasFeature(AgentEmailSendFeature) {
		t.Fatalf("standard = %+v; want inbound-only email with 90-day retention", std)
	}

	team, ok := c.Get("team")
	if !ok || !team.Available || !team.Purchasable() || !team.Paid() || team.UsageBilled {
		t.Fatalf("team = %+v; want flat-priced, purchasable, and available", team)
	}
	if team.Policies[TranscriptRetentionDaysPolicy] != 365 {
		t.Fatalf("team policies = %v; want 365-day transcript retention", team.Policies)
	}
	if team.Policies[MessageRetentionDaysPolicy] != 365 ||
		!team.HasFeature(MessagingFeature) {
		t.Fatalf("team = %+v; want messaging with 365-day retention", team)
	}
	if team.Policies[AgentEmailRetentionDaysPolicy] != 365 ||
		!team.HasFeature(AgentEmailReceiveFeature) ||
		!team.HasFeature(AgentEmailSendFeature) {
		t.Fatalf("team = %+v; want send/receive email with 365-day retention", team)
	}
	enterprise, _ := c.Get("enterprise")
	if enterprise.Available || enterprise.Purchasable() || enterprise.Paid() || !enterprise.UsageBilled {
		t.Fatalf("enterprise = %+v; want custom/unpriced + usage-billed but not available", enterprise)
	}
	if _, capped := enterprise.Policies[TranscriptRetentionDaysPolicy]; capped {
		t.Fatalf("enterprise policies = %v; want indefinite transcript retention", enterprise.Policies)
	}
	if enterprise.Policies[MessageRetentionDaysPolicy] != 365 ||
		!enterprise.HasFeature(MessagingFeature) {
		t.Fatalf("enterprise = %+v; want messaging with 365-day default retention", enterprise)
	}
	if enterprise.Policies[AgentEmailRetentionDaysPolicy] != 365 ||
		!enterprise.HasFeature(AgentEmailReceiveFeature) ||
		!enterprise.HasFeature(AgentEmailSendFeature) {
		t.Fatalf("enterprise = %+v; want send/receive email with 365-day default retention", enterprise)
	}
	monthly := func(value int64) *int64 { return &value }
	type expectedPlan struct {
		name         string
		recommended  bool
		badge        string
		priceMonthly *int64
		available    bool
		usageBilled  bool
		limits       map[string]int64
		policies     map[string]int64
		features     []string
		summary      string
	}
	wantPlans := map[string]expectedPlan{
		Free: {
			name:         "Personal",
			priceMonthly: monthly(0),
			available:    true,
			limits: map[string]int64{
				AgentEmailAttachmentStorageBytesLimit:  0,
				AgentEmailCustomDomainsPerAccountLimit: 0,
				AgentEmailMaxRawBytesLimit:             0,
				AgentEmailRealmAliasesPerRealmLimit:    0,
				AgentLimit:                             10,
				AgentPerRealmLimit:                     10,
				OperatorSeatsLimit:                     1,
				RealmLimit:                             1,
				StoredFactLimit:                        1000,
				StoredMemoryLimit:                      1000,
				StoredSecretLimit:                      0,
			},
			policies: map[string]int64{
				AgentEmailEntitlementVersionPolicy:    AgentEmailEntitlementVersion,
				AgentEmailRetentionDaysPolicy:         30,
				CollaborationEntitlementVersionPolicy: CollaborationEntitlementVersion,
				MessageRetentionDaysPolicy:            30,
				MessagingEntitlementVersionPolicy:     MessagingEntitlementVersion,
				TranscriptRetentionDaysPolicy:         30,
			},
			features: []string{"memory", "facts"},
			summary:  "Limited and capped. Agent memory and facts for up to 10 agents in one realm. No support included.",
		},
		"standard": {
			name:         "Professional",
			recommended:  true,
			badge:        "Most popular",
			priceMonthly: monthly(30),
			available:    true,
			limits: map[string]int64{
				AgentEmailAttachmentStorageBytesLimit:   5 * 1024 * 1024 * 1024,
				AgentEmailCustomDomainsPerAccountLimit:  0,
				AgentEmailMaxRawBytesLimit:              10 * 1024 * 1024,
				AgentEmailRealmAliasesPerRealmLimit:     0,
				AgentLimit:                              100,
				AgentPerRealmLimit:                      100,
				MessageDeliveredPerRealmMinuteLimit:     500,
				MessageDeliveredPerRecipientMinuteLimit: 60,
				MessageSentPerAgentMinuteLimit:          30,
				OperatorSeatsLimit:                      3,
				RealmLimit:                              1,
				StoredFactLimit:                         10000,
				StoredMemoryLimit:                       10000,
				StoredSecretLimit:                       100,
			},
			policies: map[string]int64{
				AgentEmailEntitlementVersionPolicy:    AgentEmailEntitlementVersion,
				AgentEmailRetentionDaysPolicy:         90,
				CollaborationEntitlementVersionPolicy: CollaborationEntitlementVersion,
				MessageRetentionDaysPolicy:            90,
				MessagingEntitlementVersionPolicy:     MessagingEntitlementVersion,
				TranscriptRetentionDaysPolicy:         90,
			},
			features: []string{"memory", "facts", "secrets", MessagingFeature, AgentEmailReceiveFeature, "collaboration", "support"},
			summary:  "Capped. Memory, facts, secrets, and collaboration for up to 100 agents in one realm, support included.",
		},
		"team": {
			name:         "Team",
			priceMonthly: monthly(250),
			available:    true,
			usageBilled:  false,
			limits: map[string]int64{
				AgentEmailAttachmentStorageBytesLimit:   100 * 1024 * 1024 * 1024,
				AgentEmailCustomDomainsPerAccountLimit:  1,
				AgentEmailMaxRawBytesLimit:              25 * 1024 * 1024,
				AgentEmailRealmAliasesPerRealmLimit:     1,
				AgentLimit:                              2500,
				AgentPerRealmLimit:                      100,
				MessageDeliveredPerRealmMinuteLimit:     5000,
				MessageDeliveredPerRecipientMinuteLimit: 300,
				MessageSentPerAgentMinuteLimit:          120,
				OperatorSeatsLimit:                      25,
				RealmLimit:                              25,
				StoredFactLimit:                         50000,
				StoredMemoryLimit:                       50000,
				StoredSecretLimit:                       250,
			},
			policies: map[string]int64{
				AgentEmailEntitlementVersionPolicy:    AgentEmailEntitlementVersion,
				AgentEmailRetentionDaysPolicy:         365,
				CollaborationEntitlementVersionPolicy: CollaborationEntitlementVersion,
				MessageRetentionDaysPolicy:            365,
				MessagingEntitlementVersionPolicy:     MessagingEntitlementVersion,
				TranscriptRetentionDaysPolicy:         365,
			},
			features: []string{"memory", "facts", "secrets", MessagingFeature, AgentEmailReceiveFeature, AgentEmailSendFeature, AgentEmailRealmAliasFeature, AgentEmailCustomDomainFeature, "collaboration", "support"},
			summary:  "Everything in Professional for up to 100 agents per realm across 25 realms, at one flat monthly price.",
		},
		"enterprise": {
			name:        "Enterprise",
			usageBilled: true,
			limits: map[string]int64{
				AgentEmailAttachmentStorageBytesLimit:   100 * 1024 * 1024 * 1024,
				AgentEmailCustomDomainsPerAccountLimit:  0,
				AgentEmailMaxRawBytesLimit:              25 * 1024 * 1024,
				AgentEmailRealmAliasesPerRealmLimit:     3,
				MessageDeliveredPerRealmMinuteLimit:     25000,
				MessageDeliveredPerRecipientMinuteLimit: 1000,
				MessageSentPerAgentMinuteLimit:          600,
				StoredFactLimit:                         250000,
				StoredMemoryLimit:                       250000,
				StoredSecretLimit:                       1000,
			},
			policies: map[string]int64{
				AgentEmailEntitlementVersionPolicy:    AgentEmailEntitlementVersion,
				AgentEmailRetentionDaysPolicy:         365,
				CollaborationEntitlementVersionPolicy: CollaborationEntitlementVersion,
				MessageRetentionDaysPolicy:            365,
				MessagingEntitlementVersionPolicy:     MessagingEntitlementVersion,
			},
			features: []string{"memory", "facts", "secrets", MessagingFeature, AgentEmailReceiveFeature, AgentEmailSendFeature, AgentEmailRealmAliasFeature, AgentEmailCustomDomainFeature, "collaboration", "support"},
			summary:  "Coming soon. Everything in Team with custom pricing and support; details to follow.",
		},
	}
	equalOptionalInt64 := func(left, right *int64) bool {
		return left == nil && right == nil ||
			left != nil && right != nil && *left == *right
	}
	for planID, want := range wantPlans {
		plan, ok := c.Get(planID)
		if !ok {
			t.Fatalf("catalog missing plan %q", planID)
		}
		if plan.Name != want.name ||
			plan.Recommended != want.recommended ||
			plan.Badge != want.badge ||
			!equalOptionalInt64(plan.PriceMonthly, want.priceMonthly) ||
			plan.PriceMonthlyMin != nil ||
			plan.Available != want.available ||
			plan.UsageBilled != want.usageBilled ||
			!maps.Equal(plan.Limits, want.limits) ||
			!maps.Equal(plan.Policies, want.policies) ||
			!slices.Equal(plan.Features, want.features) ||
			plan.Summary != want.summary {
			t.Fatalf("%s catalog entry = %+v; want exactly %+v", planID, plan, want)
		}
	}
	for _, feature := range team.Features {
		if !enterprise.HasFeature(feature) {
			t.Fatalf("enterprise features = %v; missing Team feature %q", enterprise.Features, feature)
		}
	}
	prices := c.Prices()
	if len(prices) != 2 || prices["standard"] != 3000 || prices["team"] != 25000 {
		t.Fatalf("Prices() = %v; want exactly standard 3000 and team 25000 while enterprise is unavailable", prices)
	}
}

// The same catalog is embedded by Go and imported by the public plans Worker.
// Pin both sides of adoption using the production snapshot hasher: every plan
// now carries the collaboration marker (Free included so a paid-to-Free
// downgrade can apply cleanly), and each plan's legacy pre-adoption digest is
// preserved.
func TestCanonicalCollaborationAdoptionSnapshotHashes(t *testing.T) {
	catalog, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	wantHashes := map[string]struct {
		legacy  string
		adopted string
	}{
		Free: {
			legacy:  "766fe9140c87c45f4352f22dd77ac846603998e54f3b60d0da442cbc6b61e992",
			adopted: "270875a0b903a5c558524029ed478d4f99b42684015119133338c685428185e3",
		},
		"standard": {
			legacy:  "1cc42daf8f24e867dceb25ad357f127e71a0f21dc54e3c086573b24175028fe7",
			adopted: "c4ffba632edcd400f076a034db6a23f247c2dcb474cb8efec48a53de1b712021",
		},
		"team": {
			legacy:  "fb100be7c00429447f273d593a31013ce7bdb2632b9d7df9e153e2920fc40eeb",
			adopted: "c2fd4f1acf627b66b5e7dfbc207ab1e3c70527e7b59d4a78c2681cf4b899a1c8",
		},
		"enterprise": {
			legacy:  "8a8cc6968656a13622082a2a7b2cb3b6306cce55f7e03b8cd8951bffdfb4065f",
			adopted: "f659ee8b5ddfb989817ebd81604c2b27a72919c0890670baca595ad28abf2392",
		},
	}
	if len(catalog.Plans) != len(wantHashes) {
		t.Fatalf("catalog has %d plans; want %d pinned snapshot vectors", len(catalog.Plans), len(wantHashes))
	}
	for _, plan := range catalog.Plans {
		t.Run(plan.ID, func(t *testing.T) {
			want, ok := wantHashes[plan.ID]
			if !ok {
				t.Fatalf("catalog plan %q lacks pinned snapshot vectors", plan.ID)
			}
			version, adopted := plan.Policies[CollaborationEntitlementVersionPolicy]
			if !adopted || version != CollaborationEntitlementVersion {
				t.Fatalf("catalog plan %q must carry collaboration marker=%d (adopted=%t)", plan.ID, version, adopted)
			}
			if plan.HasFeature(CollaborationFeature) != plan.HasFeature(MessagingFeature) {
				t.Fatalf("collaboration must remain granted iff messaging is granted: %v", plan.Features)
			}
			hash, err := SnapshotHash(plan.ID, plan.Limits, plan.Policies, plan.Features)
			if err != nil || hash != want.adopted {
				t.Fatalf("adopted snapshot hash=%s error=%v want=%s", hash, err, want.adopted)
			}
			legacyPolicies := maps.Clone(plan.Policies)
			delete(legacyPolicies, CollaborationEntitlementVersionPolicy)
			legacyHash, err := SnapshotHash(plan.ID, plan.Limits, legacyPolicies, plan.Features)
			if err != nil || legacyHash != want.legacy {
				t.Fatalf("legacy snapshot hash=%s error=%v want=%s", legacyHash, err, want.legacy)
			}
			if hash == legacyHash {
				t.Fatalf("marker adoption must move the snapshot hash: current=%s legacy=%s", hash, legacyHash)
			}
		})
	}
}

// Phase B publishes the commercial defaults only after Phase A binaries and
// the Founder explicit-unlimited override have converged. Enterprise keeps the
// feature but defaults to zero so every non-Founder allowance is contracted.
func TestCanonicalAgentEmailCustomDomainDefaultsPhaseB(t *testing.T) {
	catalog, err := Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	wants := map[string]struct {
		limit   int64
		feature bool
	}{
		Free:         {limit: 0},
		"standard":   {limit: 0},
		"team":       {limit: 1, feature: true},
		"enterprise": {limit: 0, feature: true},
	}
	for planID, want := range wants {
		plan, ok := catalog.Get(planID)
		if !ok {
			t.Fatalf("catalog missing plan %q", planID)
		}
		if got, present := plan.Limits[AgentEmailCustomDomainsPerAccountLimit]; !present || got != want.limit {
			t.Errorf("%s %s = %d, present=%t; want %d",
				planID, AgentEmailCustomDomainsPerAccountLimit,
				got, present, want.limit)
		}
		if got := plan.HasFeature(AgentEmailCustomDomainFeature); got != want.feature {
			t.Errorf("%s %s feature = %t; want %t",
				planID, AgentEmailCustomDomainFeature, got, want.feature)
		}
	}
}

func TestCanonicalStoredFactDefaultsPhaseB(t *testing.T) {
	catalog, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for planID, want := range map[string]int64{
		Free:         1000,
		"standard":   10000,
		"team":       50000,
		"enterprise": 250000,
	} {
		plan, ok := catalog.Get(planID)
		if !ok {
			t.Fatalf("catalog missing plan %q", planID)
		}
		if got, present := plan.Limits[StoredFactLimit]; !present || got != want {
			t.Errorf("%s stored_fact = %d, present=%t; want %d",
				planID, got, present, want)
		}
	}
}

func TestCanonicalAgentEmailLimitDefaultsPhaseB(t *testing.T) {
	catalog, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for planID, want := range map[string]struct {
		rawBytes        int64
		attachmentBytes int64
		realmAliases    int64
		aliasFeature    bool
	}{
		Free: {
			rawBytes: 0, attachmentBytes: 0, realmAliases: 0,
		},
		"standard": {
			rawBytes: 10 * 1024 * 1024, attachmentBytes: 5 * 1024 * 1024 * 1024,
			realmAliases: 0,
		},
		"team": {
			rawBytes: 25 * 1024 * 1024, attachmentBytes: 100 * 1024 * 1024 * 1024,
			realmAliases: 1, aliasFeature: true,
		},
		"enterprise": {
			rawBytes: 25 * 1024 * 1024, attachmentBytes: 100 * 1024 * 1024 * 1024,
			realmAliases: 3, aliasFeature: true,
		},
	} {
		plan, ok := catalog.Get(planID)
		if !ok {
			t.Fatalf("catalog missing plan %q", planID)
		}
		if got, present := plan.Limits[AgentEmailMaxRawBytesLimit]; !present || got != want.rawBytes {
			t.Errorf("%s %s = %d, present=%t; want %d",
				planID, AgentEmailMaxRawBytesLimit, got, present, want.rawBytes)
		}
		if got, present := plan.Limits[AgentEmailAttachmentStorageBytesLimit]; !present || got != want.attachmentBytes {
			t.Errorf("%s %s = %d, present=%t; want %d",
				planID, AgentEmailAttachmentStorageBytesLimit, got, present,
				want.attachmentBytes)
		}
		if got, present := plan.Limits[AgentEmailRealmAliasesPerRealmLimit]; !present || got != want.realmAliases {
			t.Errorf("%s %s = %d, present=%t; want %d",
				planID, AgentEmailRealmAliasesPerRealmLimit, got, present,
				want.realmAliases)
		}
		if got := plan.HasFeature(AgentEmailRealmAliasFeature); got != want.aliasFeature {
			t.Errorf("%s %s feature = %t; want %t",
				planID, AgentEmailRealmAliasFeature, got, want.aliasFeature)
		}
	}
}

func TestCanonicalMessageRateLimitDefaultsPhaseB(t *testing.T) {
	catalog, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	wantByPlan := map[string]map[string]int64{
		Free: {},
		"standard": {
			MessageSentPerAgentMinuteLimit:          30,
			MessageDeliveredPerRealmMinuteLimit:     500,
			MessageDeliveredPerRecipientMinuteLimit: 60,
		},
		"team": {
			MessageSentPerAgentMinuteLimit:          120,
			MessageDeliveredPerRealmMinuteLimit:     5000,
			MessageDeliveredPerRecipientMinuteLimit: 300,
		},
		"enterprise": {
			MessageSentPerAgentMinuteLimit:          600,
			MessageDeliveredPerRealmMinuteLimit:     25000,
			MessageDeliveredPerRecipientMinuteLimit: 1000,
		},
	}
	for planID, want := range wantByPlan {
		plan, ok := catalog.Get(planID)
		if !ok {
			t.Fatalf("catalog missing plan %q", planID)
		}
		for _, dimension := range []string{
			MessageSentPerAgentMinuteLimit,
			MessageDeliveredPerRealmMinuteLimit,
			MessageDeliveredPerRecipientMinuteLimit,
		} {
			got, present := plan.Limits[dimension]
			wantValue, wantPresent := want[dimension]
			if present != wantPresent || (present && got != wantValue) {
				t.Errorf("%s %s = %d, present=%t; want %d, present=%t",
					planID, dimension, got, present, wantValue, wantPresent)
			}
		}
	}
}

func TestCanonicalAgentEmailRateLimitsRemainPlatformOnly(t *testing.T) {
	catalog, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	dimensions := []string{
		AgentEmailSentPerAgentMinuteLimit,
		AgentEmailSentPerRealmMinuteLimit,
		AgentEmailReceivedPerSenderMinuteLimit,
		AgentEmailReceivedPerRecipientMinuteLimit,
		AgentEmailReceivedPerRealmMinuteLimit,
		AgentEmailReceivedBytesPerSenderMinuteLimit,
		AgentEmailReceivedBytesPerRecipientMinuteLimit,
		AgentEmailReceivedBytesPerRealmMinuteLimit,
	}
	for _, plan := range catalog.Plans {
		for _, dimension := range dimensions {
			if got, present := plan.Limits[dimension]; present {
				t.Errorf("%s %s = %d, present=true; want key omitted so the platform breaker applies",
					plan.ID, dimension, got)
			}
		}
	}
}

func TestParseValidation(t *testing.T) {
	cases := []struct {
		name string
		doc  string
		want string // substring of the expected error
	}{
		{"bad schema", `{"schema_version":"witself.plans.v1","plans":[{"id":"free","available":true}]}`, "schema_version"},
		{"no plans", `{"schema_version":"witself.plans.v0","plans":[]}`, "no plans"},
		{"empty id", `{"schema_version":"witself.plans.v0","plans":[{"id":""}]}`, "empty id"},
		{"duplicate id", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true},{"id":"free"}]}`, "duplicate"},
		{"both prices", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true},{"id":"x","price_monthly":1,"price_monthly_min":2}]}`, "both"},
		// Each price field is whole dollars between 0 and MaxPlanPriceMonthly so
		// the price in cents stays exact and a negative price cannot pass for free.
		{"negative price_monthly", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true},{"id":"paid","available":true,"price_monthly":-1}]}`, `plan catalog: plan "paid" price_monthly must be between 0 and 90071992547409`},
		{"smallest int64 price_monthly", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true},{"id":"paid","available":true,"price_monthly":-9223372036854775808}]}`, `plan catalog: plan "paid" price_monthly must be between 0 and 90071992547409`},
		{"price_monthly one above maximum", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true},{"id":"paid","available":true,"price_monthly":90071992547410}]}`, `plan catalog: plan "paid" price_monthly must be between 0 and 90071992547409`},
		{"largest int64 price_monthly", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true},{"id":"paid","available":true,"price_monthly":9223372036854775807}]}`, `plan catalog: plan "paid" price_monthly must be between 0 and 90071992547409`},
		{"negative price_monthly_min", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true},{"id":"paid","available":true,"price_monthly_min":-1}]}`, `plan catalog: plan "paid" price_monthly_min must be between 0 and 90071992547409`},
		{"smallest int64 price_monthly_min", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true},{"id":"paid","available":true,"price_monthly_min":-9223372036854775808}]}`, `plan catalog: plan "paid" price_monthly_min must be between 0 and 90071992547409`},
		{"price_monthly_min one above maximum", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true},{"id":"paid","available":true,"price_monthly_min":90071992547410}]}`, `plan catalog: plan "paid" price_monthly_min must be between 0 and 90071992547409`},
		{"largest int64 price_monthly_min", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true},{"id":"paid","available":true,"price_monthly_min":9223372036854775807}]}`, `plan catalog: plan "paid" price_monthly_min must be between 0 and 90071992547409`},
		{"negative free price_monthly", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true,"price_monthly":-1}]}`, `plan catalog: plan "free" price_monthly must be between 0 and 90071992547409`},
		// Setting both fields is refused before either value is range-checked.
		{"both prices with negative price_monthly", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true},{"id":"x","price_monthly":-1,"price_monthly_min":2}]}`, `plan catalog: plan "x" sets both price_monthly and price_monthly_min`},
		{"both prices with negative price_monthly_min", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true},{"id":"x","price_monthly":1,"price_monthly_min":-2}]}`, `plan catalog: plan "x" sets both price_monthly and price_monthly_min`},
		// A price is range-checked before the plan's limits.
		{"price_monthly refused before limits", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true},{"id":"paid","available":true,"price_monthly":-1,"limits":{"message_sent_per_agent_minute":2001}}]}`, `plan catalog: plan "paid" price_monthly must be between 0 and 90071992547409`},
		{"price_monthly_min refused before limits", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true},{"id":"paid","available":true,"price_monthly_min":90071992547410,"limits":{"message_sent_per_agent_minute":2001}}]}`, `plan catalog: plan "paid" price_monthly_min must be between 0 and 90071992547409`},
		// Prices that are not whole int64 dollars never reach the range check.
		// The expected text stops at the number: the rest is the decoder's wording.
		{"fractional price_monthly", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true},{"id":"paid","available":true,"price_monthly":1.5}]}`, `plan catalog: json: cannot unmarshal number 1.5 `},
		{"fractional price_monthly_min", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true},{"id":"paid","available":true,"price_monthly_min":1.5}]}`, `plan catalog: json: cannot unmarshal number 1.5 `},
		{"price_monthly above int64", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true},{"id":"paid","available":true,"price_monthly":9223372036854775808}]}`, `plan catalog: json: cannot unmarshal number 9223372036854775808 `},
		{"price_monthly_min above int64", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true},{"id":"paid","available":true,"price_monthly_min":9223372036854775808}]}`, `plan catalog: json: cannot unmarshal number 9223372036854775808 `},
		{"badge without recommendation", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","name":"Personal","available":true,"badge":"Popular"}]}`, "not recommended"},
		{"recommendation without badge", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","name":"Personal","available":true},{"id":"standard","name":"Professional","price_monthly":30,"available":true,"recommended":true}]}`, "requires a badge"},
		{"unavailable recommendation", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","name":"Personal","available":true},{"id":"standard","name":"Professional","price_monthly":30,"available":false,"recommended":true,"badge":"Popular"}]}`, "available and priced"},
		{"multiple recommendations", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","name":"Personal","available":true},{"id":"standard","name":"Professional","price_monthly":30,"available":true,"recommended":true,"badge":"Popular"},{"id":"team","name":"Team","price_monthly":250,"available":true,"recommended":true,"badge":"Scale"}]}`, "both recommended"},
		{"oversized badge", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","name":"Personal","available":true},{"id":"standard","name":"Professional","price_monthly":30,"available":true,"recommended":true,"badge":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}]}`, "exceeds 64"},
		{"missing free", `{"schema_version":"witself.plans.v0","plans":[{"id":"standard","price_monthly":30,"available":true}]}`, `missing the "free" plan`},
		{"paid free", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","price_monthly":5,"available":true}]}`, "must cost 0"},
		{"unavailable free", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":false}]}`, "must be available"},
		{"negative limit", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true,"limits":{"stored_secret":-1}}]}`, "between 0"},
		{"unknown limit", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true,"limits":{"stored_secrets":1}}]}`, "unknown limit"},
		{"unsafe integer limit", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true,"limits":{"stored_secret":9007199254740992}}]}`, "between 0"},
		{"raw email above service ceiling", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true,"limits":{"agent_email_max_raw_bytes":26214401}}]}`, "between 0 and 26214400"},
		{"agent send rate above platform maximum", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true,"limits":{"message_sent_per_agent_minute":2001}}]}`, "between 0 and 2000"},
		{"realm delivery rate above platform maximum", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true,"limits":{"message_delivered_per_realm_minute":100001}}]}`, "between 0 and 100000"},
		{"recipient delivery rate above platform maximum", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true,"limits":{"message_delivered_per_recipient_minute":5001}}]}`, "between 0 and 5000"},
		{"agent email send rate above platform maximum", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true,"limits":{"agent_email_sent_per_agent_minute":31}}]}`, "between 0 and 30"},
		{"realm email send rate above platform maximum", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true,"limits":{"agent_email_sent_per_realm_minute":301}}]}`, "between 0 and 300"},
		{"unknown agent email rate limit", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true,"limits":{"agent_email_received_per_source_minute":1}}]}`, "unknown limit"},
		{"zero retention", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true,"policies":{"transcript_retention_days":0}}]}`, "between 1"},
		{"zero message retention", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true,"policies":{"message_retention_days":0}}]}`, "between 1"},
		{"bad messaging entitlement marker", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true,"policies":{"messaging_entitlement_version":2}}]}`, "must be 1"},
		{"zero agent email retention", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true,"policies":{"agent_email_retention_days":0}}]}`, "between 1"},
		{"bad agent email entitlement marker", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true,"policies":{"agent_email_entitlement_version":2}}]}`, "must be 1"},
		{"unknown policy", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true,"policies":{"transcript_retention_dayz":30}}]}`, "unknown policy"},
		{"unknown feature", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true,"features":["memories"]}]}`, "unknown feature"},
		{"duplicate feature", `{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true,"features":["memory","memory"]}]}`, "duplicate feature"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.doc))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Parse error = %v; want substring %q", err, tc.want)
			}
		})
	}
}

// TestParseAcceptsPriceBounds pins both ends of the inclusive price range on
// an available paid plan: zero parses and is simply not purchasable, and the
// largest accepted price converts to cents exactly, within MaxPlanLimit.
func TestParseAcceptsPriceBounds(t *testing.T) {
	if MaxPlanPriceMonthly != 90_071_992_547_409 {
		t.Fatalf("MaxPlanPriceMonthly = %d; want 90071992547409", MaxPlanPriceMonthly)
	}
	if MaxPlanPriceMonthly*100 > MaxPlanLimit || (MaxPlanPriceMonthly+1)*100 <= MaxPlanLimit {
		t.Fatalf("MaxPlanPriceMonthly = %d; want the largest whole-dollar price whose cents are at most %d",
			MaxPlanPriceMonthly, MaxPlanLimit)
	}
	cases := []struct {
		field     string
		dollars   int64
		wantCents int64
	}{
		{"price_monthly", 0, 0},
		{"price_monthly", 90_071_992_547_409, 9_007_199_254_740_900},
		{"price_monthly_min", 0, 0},
		{"price_monthly_min", 90_071_992_547_409, 9_007_199_254_740_900},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%s %d", tc.field, tc.dollars), func(t *testing.T) {
			doc := fmt.Sprintf(`{"schema_version":"witself.plans.v0","plans":[{"id":"free","available":true},{"id":"paid","available":true,%q:%d}]}`,
				tc.field, tc.dollars)
			c, err := Parse([]byte(doc))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			plan, ok := c.Get("paid")
			if !ok {
				t.Fatal("paid plan missing")
			}
			set, unset := plan.PriceMonthly, plan.PriceMonthlyMin
			if tc.field == "price_monthly_min" {
				set, unset = plan.PriceMonthlyMin, plan.PriceMonthly
			}
			if set == nil || *set != tc.dollars || unset != nil {
				show := func(v *int64) string {
					if v == nil {
						return "unset"
					}
					return fmt.Sprint(*v)
				}
				t.Fatalf("price_monthly = %s, price_monthly_min = %s; want only %s = %d",
					show(plan.PriceMonthly), show(plan.PriceMonthlyMin), tc.field, tc.dollars)
			}
			cents := plan.PriceCents()
			if cents != tc.wantCents || cents/100 != tc.dollars || cents > MaxPlanLimit {
				t.Fatalf("PriceCents = %d; want %d, exactly %d dollars and at most %d",
					cents, tc.wantCents, tc.dollars, MaxPlanLimit)
			}
			wantPurchasable := tc.dollars > 0
			if plan.Paid() != wantPurchasable || plan.Purchasable() != wantPurchasable {
				t.Fatalf("Paid, Purchasable = %t, %t; want %t", plan.Paid(), plan.Purchasable(), wantPurchasable)
			}
			wantPrices := map[string]int64{}
			if wantPurchasable {
				wantPrices["paid"] = tc.wantCents
			}
			if got := c.Prices(); !maps.Equal(got, wantPrices) {
				t.Fatalf("Prices = %v; want %v", got, wantPrices)
			}
		})
	}
}

func TestValidateAgentEmailLimitBounds(t *testing.T) {
	if err := ValidateLimits(map[string]int64{
		AgentEmailMaxRawBytesLimit:             MaxAgentEmailRawBytes,
		AgentEmailAttachmentStorageBytesLimit:  107_374_182_400,
		AgentEmailRealmAliasesPerRealmLimit:    1,
		AgentEmailCustomDomainsPerAccountLimit: 1,
	}); err != nil {
		t.Fatalf("valid agent-email limits: %v", err)
	}
	if err := ValidateLimits(map[string]int64{
		AgentEmailMaxRawBytesLimit: MaxAgentEmailRawBytes + 1,
	}); err == nil || !strings.Contains(err.Error(), "between 0 and 26214400") {
		t.Fatalf("above-ceiling raw limit error = %v", err)
	}
}

func TestValidateMessageRateLimitBounds(t *testing.T) {
	limits := map[string]int64{
		MessageSentPerAgentMinuteLimit:          MaxMessageSentPerAgentMinute,
		MessageDeliveredPerRealmMinuteLimit:     MaxMessageDeliveredPerRealmMinute,
		MessageDeliveredPerRecipientMinuteLimit: MaxMessageDeliveredPerRecipientMinute,
	}
	if err := ValidateLimits(limits); err != nil {
		t.Fatalf("valid message-rate limits: %v", err)
	}
	for _, tc := range []struct {
		dimension string
		maximum   int64
	}{
		{MessageSentPerAgentMinuteLimit, MaxMessageSentPerAgentMinute},
		{MessageDeliveredPerRealmMinuteLimit, MaxMessageDeliveredPerRealmMinute},
		{MessageDeliveredPerRecipientMinuteLimit, MaxMessageDeliveredPerRecipientMinute},
	} {
		t.Run(tc.dimension, func(t *testing.T) {
			err := ValidateLimits(map[string]int64{tc.dimension: tc.maximum + 1})
			want := fmt.Sprintf("between 0 and %d", tc.maximum)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("above-maximum rate error = %v; want substring %q", err, want)
			}
		})
	}
}

func TestValidateAgentEmailRateLimitBounds(t *testing.T) {
	limits := map[string]int64{
		AgentEmailSentPerAgentMinuteLimit:              MaxAgentEmailSentPerAgentMinute,
		AgentEmailSentPerRealmMinuteLimit:              MaxAgentEmailSentPerRealmMinute,
		AgentEmailReceivedPerSenderMinuteLimit:         MaxAgentEmailReceivedPerSenderMinute,
		AgentEmailReceivedPerRecipientMinuteLimit:      MaxAgentEmailReceivedPerRecipientMinute,
		AgentEmailReceivedPerRealmMinuteLimit:          MaxAgentEmailReceivedPerRealmMinute,
		AgentEmailReceivedBytesPerSenderMinuteLimit:    MaxAgentEmailReceivedBytesPerSenderMinute,
		AgentEmailReceivedBytesPerRecipientMinuteLimit: MaxAgentEmailReceivedBytesPerRecipientMinute,
		AgentEmailReceivedBytesPerRealmMinuteLimit:     MaxAgentEmailReceivedBytesPerRealmMinute,
	}
	if err := ValidateLimits(limits); err != nil {
		t.Fatalf("valid agent-email rate limits: %v", err)
	}
	for dimension, maximum := range limits {
		t.Run(dimension, func(t *testing.T) {
			err := ValidateLimits(map[string]int64{dimension: maximum + 1})
			want := fmt.Sprintf("between 0 and %d", maximum)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("above-maximum rate error = %v; want substring %q", err, want)
			}
		})
	}
}

func TestValidateLimitsZeroAndMissingUnlimited(t *testing.T) {
	for _, limits := range []map[string]int64{
		nil,
		{},
		{StoredSecretLimit: 0},
		{AgentEmailCustomDomainsPerAccountLimit: 0},
		{
			MessageSentPerAgentMinuteLimit:          0,
			MessageDeliveredPerRealmMinuteLimit:     0,
			MessageDeliveredPerRecipientMinuteLimit: 0,
		},
		{
			AgentEmailSentPerAgentMinuteLimit:              0,
			AgentEmailSentPerRealmMinuteLimit:              0,
			AgentEmailReceivedPerSenderMinuteLimit:         0,
			AgentEmailReceivedPerRecipientMinuteLimit:      0,
			AgentEmailReceivedPerRealmMinuteLimit:          0,
			AgentEmailReceivedBytesPerSenderMinuteLimit:    0,
			AgentEmailReceivedBytesPerRecipientMinuteLimit: 0,
			AgentEmailReceivedBytesPerRealmMinuteLimit:     0,
		},
		{
			StoredSecretLimit:                       100,
			StoredMemoryLimit:                       1000,
			StoredFactLimit:                         1000,
			AgentLimit:                              25,
			AgentPerRealmLimit:                      10,
			RealmLimit:                              1,
			AgentEmailMaxRawBytesLimit:              10_485_760,
			AgentEmailAttachmentStorageBytesLimit:   5_368_709_120,
			MessageSentPerAgentMinuteLimit:          30,
			MessageDeliveredPerRealmMinuteLimit:     500,
			MessageDeliveredPerRecipientMinuteLimit: 60,
		},
	} {
		if err := ValidateLimits(limits); err != nil {
			t.Fatalf("ValidateLimits(%v): %v", limits, err)
		}
	}
}

func TestSnapshotHashRejectsInvalidFeatures(t *testing.T) {
	for _, features := range [][]string{
		{"unknown"},
		{MemoryFeature, MemoryFeature},
	} {
		if _, err := SnapshotHash(Free, nil, nil, features); err == nil {
			t.Errorf("SnapshotHash accepted invalid features %v", features)
		}
	}
}

func TestSupportedPlanContractKeyVocabularies(t *testing.T) {
	featureKeys := SupportedFeatureKeys()
	if len(featureKeys) == 0 || !slices.IsSorted(featureKeys) {
		t.Fatalf("SupportedFeatureKeys() = %v; want nonempty sorted vocabulary", featureKeys)
	}
	assertUniqueStrings(t, "feature", featureKeys)
	firstFeature := featureKeys[0]
	featureKeys[0] = "mutated"
	if got := SupportedFeatureKeys(); got[0] != firstFeature {
		t.Fatalf("SupportedFeatureKeys() returned shared storage: first = %q; want %q", got[0], firstFeature)
	}
	if err := ValidateFeatures(SupportedFeatureKeys()); err != nil {
		t.Fatalf("supported feature vocabulary rejected: %v", err)
	}
	if err := ValidateFeatures([]string{MemoryFeature, MemoryFeature}); err == nil ||
		!strings.Contains(err.Error(), "duplicate feature") {
		t.Fatalf("duplicate feature error = %v", err)
	}

	limitKeys := SupportedLimitKeys()
	if len(limitKeys) == 0 || !slices.IsSorted(limitKeys) {
		t.Fatalf("SupportedLimitKeys() = %v; want nonempty sorted vocabulary", limitKeys)
	}
	assertUniqueStrings(t, "limit", limitKeys)
	firstLimit := limitKeys[0]
	limitKeys[0] = "mutated"
	if got := SupportedLimitKeys(); got[0] != firstLimit {
		t.Fatalf("SupportedLimitKeys() returned shared storage: first = %q; want %q", got[0], firstLimit)
	}
	for _, key := range SupportedLimitKeys() {
		if err := ValidateLimits(map[string]int64{key: 0}); err != nil {
			t.Errorf("supported limit %q rejected neutral value: %v", key, err)
		}
	}

	policyKeys := SupportedPolicyKeys()
	if len(policyKeys) == 0 || !slices.IsSorted(policyKeys) {
		t.Fatalf("SupportedPolicyKeys() = %v; want nonempty sorted vocabulary", policyKeys)
	}
	assertUniqueStrings(t, "policy", policyKeys)
	firstPolicy := policyKeys[0]
	policyKeys[0] = "mutated"
	if got := SupportedPolicyKeys(); got[0] != firstPolicy {
		t.Fatalf("SupportedPolicyKeys() returned shared storage: first = %q; want %q", got[0], firstPolicy)
	}
	for _, key := range SupportedPolicyKeys() {
		if err := ValidatePolicies(map[string]int64{key: 1}); err != nil {
			t.Errorf("supported policy %q rejected neutral value: %v", key, err)
		}
	}
}

func TestSnapshotHashCloudflareBridgeVector(t *testing.T) {
	got, err := SnapshotHash(
		"personal<\u2028&\u2029>",
		map[string]int64{
			AgentEmailCustomDomainsPerAccountLimit: 1,
			AgentEmailRealmAliasesPerRealmLimit:    1,
			AgentLimit:                             10,
		},
		map[string]int64{AgentEmailRetentionDaysPolicy: 30},
		[]string{AgentEmailRealmAliasFeature},
	)
	if err != nil {
		t.Fatalf("SnapshotHash: %v", err)
	}
	const want = "a24f5d7725ddfe4836252dbbde8f9761983c78805bee265b74c20a9be5785a62"
	if got != want {
		t.Fatalf("SnapshotHash bridge vector = %s; want %s", got, want)
	}
}

func assertUniqueStrings(t *testing.T, kind string, values []string) {
	t.Helper()
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		if seen[value] {
			t.Errorf("supported %s vocabulary contains duplicate %q", kind, value)
		}
		seen[value] = true
	}
}

func TestCollaborationPolicyAndSnapshotHashCompatibility(t *testing.T) {
	for _, value := range []int64{-1, 0, 2} {
		if err := ValidatePolicies(map[string]int64{CollaborationEntitlementVersionPolicy: value}); err == nil {
			t.Fatalf("accepted unsupported collaboration authority %d", value)
		}
	}
	for _, tc := range []struct {
		name     string
		policies map[string]int64
		hash     string
	}{
		{"legacy", nil, "6e54922240022011253c05d8f9778b65a6f276d2cba4f56061a6d06ace208ad2"},
		{"governed denial", map[string]int64{CollaborationEntitlementVersionPolicy: 1}, "76e4f2918cac8abdc24c257985e1509d283fd57bdb33f8d914a08000918b3bb9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidatePolicies(tc.policies); err != nil {
				t.Fatal(err)
			}
			got, err := SnapshotHash("test", nil, tc.policies, []string{MessagingFeature})
			if err != nil || got != tc.hash {
				t.Fatalf("snapshot hash=%s error=%v want=%s", got, err, tc.hash)
			}
		})
	}
}
