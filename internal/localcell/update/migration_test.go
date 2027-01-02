package update

import (
	"math"
	"strings"
	"testing"
)

func TestMigrationRangeValidation(t *testing.T) {
	digest := strings.Repeat("a", 64)
	base := Schemas{Core: 51, Sync: 1}
	for _, row := range []struct {
		name     string
		interval MigrationRange
		valid    bool
	}{
		{"none", MigrationRange{base, base, MigrationNone}, true},
		{"repair_only", MigrationRange{base, base, digest}, true},
		{"core_only", MigrationRange{base, Schemas{52, 1}, digest}, true},
		{"sync_only", MigrationRange{base, Schemas{51, 2}, digest}, true},
		{"negative_core", MigrationRange{Schemas{-1, 1}, base, digest}, false},
		{"negative_sync", MigrationRange{Schemas{51, -1}, base, digest}, false},
		{"core_downgrade", MigrationRange{base, Schemas{50, 2}, digest}, false},
		{"sync_downgrade", MigrationRange{base, Schemas{52, 0}, digest}, false},
		{"none_core_change", MigrationRange{base, Schemas{52, 1}, MigrationNone}, false},
		{"none_sync_change", MigrationRange{base, Schemas{51, 2}, MigrationNone}, false},
		{"unknown_disposition", MigrationRange{base, base, ""}, false},
		{"invalid_digest", MigrationRange{base, base, strings.Repeat("A", 64)}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := row.interval.Valid(); got != row.valid {
				t.Fatalf("migration range validity = %t, want %t", got, row.valid)
			}
		})
	}
}

func migrationFixture(none bool) (Pair, MigrationOrder, MigrationAnswer) {
	pair := pairFixture()
	if none {
		pair.EligibleSourceSchemas = []Schemas{pair.TargetSchemas}
		pair.MigrationDigest = ""
	}
	approved := pair.MigrationDigest
	if none {
		approved = MigrationNone
	}
	order := MigrationOrder{MigrationRange: MigrationRange{pair.EligibleSourceSchemas[0], pair.TargetSchemas, approved},
		Account: "fixture-account-id", Marker: "fixture-marker", PostmasterStart: 17, Binding: [32]byte{5}}
	answer := MigrationAnswer{MigrationRange: order.MigrationRange, Account: MigrationAccountFingerprint(order.Account),
		BackendPID: 19, PostmasterStart: 17, Binding: order.Binding}
	return pair, order, answer
}

func TestMeasureMigrationCanonical(t *testing.T) {
	pair, order, answer := migrationFixture(true)
	want := `{"version":1,"From":{"Core":24,"Sync":34},"To":{"Core":24,"Sync":34},"Approval":"none","Account":"` +
		MigrationAccountFingerprint(order.Account) + `","Repaired":0,"BackendPID":19,"PostmasterStart":17,"Binding":[5` + strings.Repeat(",0", 31) + `]}`
	evidence, reason := MeasureMigration(pair, order, answer, MigrationFirstAttemptDeparted)
	if reason != "measured_as_approved" || string(evidence) != want {
		t.Fatalf("canonical evidence differs, reason = %q", reason)
	}
	if strings.Contains(string(evidence), order.Account) || strings.Contains(string(evidence), order.Marker) {
		t.Fatal("canonical evidence carries private order text")
	}
}

func TestMeasureMigrationPermittedRange(t *testing.T) {
	for _, row := range []struct {
		name string
		from Schemas
	}{
		{"core_and_sync", Schemas{21, 31}},
		{"core_only", Schemas{21, 34}},
		{"sync_only", Schemas{24, 33}},
		{"repair_only", Schemas{24, 34}},
	} {
		t.Run(row.name, func(t *testing.T) {
			pair, order, answer := migrationFixture(false)
			pair.EligibleSourceSchemas = []Schemas{row.from}
			order.From, answer.From = row.from, row.from
			answer.Repaired = 3
			evidence, reason := MeasureMigration(pair, order, answer, MigrationFirstAttemptDeparted)
			if reason != "measured_as_approved" || !strings.Contains(string(evidence), `"Repaired":3`) {
				t.Fatalf("measurement with a repair disagrees, reason = %q", reason)
			}
		})
	}
}

func TestMeasureMigrationRefusals(t *testing.T) {
	type input struct {
		pair     Pair
		order    MigrationOrder
		answer   MigrationAnswer
		progress MigrationProgress
	}
	for _, row := range []struct {
		name, reason string
		none         bool
		mutate       func(*input)
	}{
		{"progress_unknown", "migration_progress", false, func(in *input) { in.progress = 0 }},
		{"copy_interrupted_or_repeated", "migration_progress", true, func(in *input) { in.progress = MigrationInterruptedOrRepeated }},
		{"invalid_pair", "migration_approval", false, func(in *input) { in.pair.Platform.OS = "darwin" }},
		{"unapproved_source", "migration_approval", false, func(in *input) { in.order.From.Core++; in.answer.From = in.order.From }},
		{"unapproved_target", "migration_approval", false, func(in *input) { in.order.To.Sync++; in.answer.To = in.order.To }},
		{"unapproved_digest", "migration_approval", false, func(in *input) {
			in.order.Approval = strings.Repeat("d", 64)
			in.answer.Approval = in.order.Approval
		}},
		{"missing_binding", "migration_binding", false, func(in *input) { in.order.Binding, in.answer.Binding = [32]byte{}, [32]byte{} }},
		{"foreign_binding", "migration_binding", false, func(in *input) { in.answer.Binding[1]++ }},
		{"wrong_core_before", "migration_range", false, func(in *input) { in.answer.From.Core++ }},
		{"wrong_sync_before", "migration_range", false, func(in *input) { in.answer.From.Sync++ }},
		{"wrong_core_after", "migration_range", false, func(in *input) { in.answer.To.Core++ }},
		{"wrong_sync_after", "migration_range", false, func(in *input) { in.answer.To.Sync++ }},
		{"wrong_disposition", "migration_range", false, func(in *input) { in.answer.Approval = MigrationNone }},
		{"missing_account", "migration_account", false, func(in *input) { in.order.Account, in.answer.Account = "", MigrationAccountFingerprint("") }},
		{"foreign_account", "migration_account", false, func(in *input) { in.answer.Account = MigrationAccountFingerprint("foreign") }},
		{"invalid_backend", "migration_backend", false, func(in *input) { in.answer.BackendPID = math.MaxInt32 + 1 }},
		{"missing_postmaster_start", "migration_backend", false, func(in *input) { in.order.PostmasterStart, in.answer.PostmasterStart = 0, 0 }},
		{"wrong_postmaster_start", "migration_backend", false, func(in *input) { in.answer.PostmasterStart++ }},
		{"negative_repair_count", "migration_repair", false, func(in *input) { in.answer.Repaired = -1 }},
		{"repair_under_none", "migration_repair", true, func(in *input) { in.answer.Repaired = 1 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			pair, order, answer := migrationFixture(row.none)
			in := input{pair, order, answer, MigrationFirstAttemptDeparted}
			row.mutate(&in)
			evidence, reason := MeasureMigration(in.pair, in.order, in.answer, in.progress)
			if evidence != nil || string(reason) != row.reason {
				t.Fatalf("refusal = %q, evidence present = %t, want %q with no evidence", reason, evidence != nil, row.reason)
			}
		})
	}
}
