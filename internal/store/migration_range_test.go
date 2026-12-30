package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
)

func TestMigrationRangeGolden(t *testing.T) {
	core := fstest.MapFS{
		"migrations/0001_old.sql":   {Data: []byte("old")},
		"migrations/0050_last.sql":  {Data: []byte("half-open")},
		"migrations/0051_first.sql": {Data: []byte("one\n")},
		"migrations/0100_later.sql": {Data: []byte("later")},
	}
	sync := fstest.MapFS{
		"sync_migrations/0001_old.sql":   {Data: []byte("sync old")},
		"sync_migrations/0002_guard.sql": {Data: []byte("guard\x00")},
		"sync_migrations/0010_later.sql": {Data: []byte("sync later")},
	}
	before, after := MigrationVersions{50, 1}, MigrationVersions{51, 2}
	canonical := `witself-migration-range-v1
migrations 51 "0051_first.sql" "one\n"
sync_migrations 2 "0002_guard.sql" "guard\x00"
repair 51 "finalize avatar locked-layer digests"
`
	want := fmt.Sprintf("%x", sha256.Sum256([]byte(canonical)))
	desc, err := describeMigration(core, sync, before, after)
	if err != nil || desc.Highest != (MigrationVersions{100, 10}) || desc.Digest != want {
		t.Fatal("made-up range does not match the canonical encoding and highest coordinates")
	}
	core["migrations/0050_last.sql"].Data = []byte("changed but excluded")
	desc, err = describeMigration(core, sync, before, after)
	if err != nil || desc.Digest != want {
		t.Fatal("excluded data changed the range digest")
	}
	sync["sync_migrations/0002_guard.sql"].Data = []byte("changed and selected")
	desc, err = describeMigration(core, sync, before, after)
	if err != nil || desc.Digest == want {
		t.Fatal("selected data failed to change the range digest")
	}
	syncOnly := `witself-migration-range-v1
sync_migrations 2 "0002_guard.sql" "changed and selected"
repair 51 "finalize avatar locked-layer digests"
`
	desc, err = describeMigration(core, sync, MigrationVersions{51, 1}, after)
	if err != nil || desc.Digest != fmt.Sprintf("%x", sha256.Sum256([]byte(syncOnly))) {
		t.Fatal("sync-only range did not bind the repair due at the target core")
	}
}

func TestMigrationRangeWrongCoordinates(t *testing.T) {
	target := MigrationVersions{SchemaVersion(), SyncSchemaVersion()}
	for _, row := range []struct {
		name          string
		before, after MigrationVersions
	}{
		{"core downgrade", MigrationVersions{target.Core + 1, target.Sync}, target},
		{"sync downgrade", MigrationVersions{target.Core, target.Sync + 1}, target},
		{"negative source", MigrationVersions{-1, target.Sync}, target},
		{"target out of range", target, MigrationVersions{target.Core + 1, target.Sync}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := DescribeMigration(row.before, row.after); !errors.Is(err, errCandidateMigration) {
				t.Fatal("invalid coordinates did not refuse")
			}
		})
	}
}

func TestCandidateMigrationRejectsBeforeDial(t *testing.T) {
	target := MigrationVersions{SchemaVersion(), SyncSchemaVersion()}
	before := MigrationVersions{target.Core - 1, target.Sync - 1}
	desc, err := DescribeMigration(before, target)
	if err != nil {
		t.Fatal("could not describe the embedded range")
	}
	lower := MigrationVersions{target.Core, target.Sync - 1}
	lowerDesc, err := DescribeMigration(before, lower)
	if err != nil {
		t.Fatal("could not describe the lower target fixture")
	}
	for _, row := range []struct {
		name   string
		change func(*CandidateMigration, *pgx.ConnConfig)
	}{
		{"wrong digest", func(o *CandidateMigration, _ *pgx.ConnConfig) { o.Digest += "!" }},
		{"wrong range", func(o *CandidateMigration, _ *pgx.ConnConfig) { o.Before.Core-- }},
		{"wrong target", func(o *CandidateMigration, _ *pgx.ConnConfig) { o.After, o.Digest = lower, lowerDesc.Digest }},
		{"none with change", func(o *CandidateMigration, _ *pgx.ConnConfig) { o.Digest = "none" }},
		{"foreign login", func(_ *CandidateMigration, c *pgx.ConnConfig) { c.User = string(SyncPrincipalServer) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			config, err := pgx.ParseConfig("host=/tmp user=witself_sync_migrator dbname=unused password=unused sslmode=disable")
			if err != nil {
				t.Fatal("could not create inert fixture config")
			}
			config.DialFunc = func(context.Context, string, string) (net.Conn, error) {
				t.Error("refused order reached the dialer")
				return nil, errCandidateMigration
			}
			order := CandidateMigration{Before: before, After: target, Digest: desc.Digest}
			row.change(&order, config)
			err = RunCandidateMigration(t.Context(), config, order, func(CandidateMigrationResult) error {
				t.Error("refused order sent an answer")
				return nil
			})
			if !errors.Is(err, errCandidateMigration) {
				t.Fatal("expected the fixed refusal")
			}
		})
	}
}

type migrationLedgerFixture struct {
	core, sync int
	hasSync    bool
}

func (f migrationLedgerFixture) QueryRow(_ context.Context, _ string, _ ...any) pgx.Row {
	return managedPrincipalRow(func(dest ...any) error {
		if len(dest) == 2 {
			*dest[0].(*int), *dest[1].(*bool) = f.core, f.hasSync
		} else {
			*dest[0].(*int) = f.sync
		}
		return nil
	})
}

func TestCandidateMigrationLedgerMatches(t *testing.T) {
	for _, row := range []struct {
		name    string
		ledger  migrationLedgerFixture
		version MigrationVersions
		want    bool
	}{
		{"exact", migrationLedgerFixture{7, 2, true}, MigrationVersions{7, 2}, true},
		{"core rollback above measured", migrationLedgerFixture{8, 2, true}, MigrationVersions{7, 2}, false},
		{"sync rollback above measured", migrationLedgerFixture{7, 3, true}, MigrationVersions{7, 2}, false},
		{"absent sync ledger", migrationLedgerFixture{7, 0, false}, MigrationVersions{7, 0}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if candidateMigrationLedgersMatch(t.Context(), row.ledger, row.version) != row.want {
				t.Fatal("raw Goose ledger coordinate did not corroborate the measured version")
			}
		})
	}
}
