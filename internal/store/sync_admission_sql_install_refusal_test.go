package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// A79: the admission draft adds the refusal row's own issuer locator and
// coordinate to sync_reuse_refusals, as plain statements after its
// installation block. The columns are the draft's until the Install cut makes
// the draft a sync migration: the migrated schema without the draft has the
// shape of sync_migrations/0001_sync_schema.sql:121-133, and the schema pins
// of the migrated schema (sync_schema_projection_test.go) do not change.

// syncDRefusalShapeV3 is the refusal table as the three sync migrations leave
// it: its columns in order with their types and nullability, then its
// primary key, unique, foreign key and check constraints sorted bytewise by
// definition.
const syncDRefusalShapeV3 = `account_id text NOT NULL, operation_id bytea NOT NULL, comparison_key_id text NOT NULL, ` +
	`conflicting_commitment bytea NOT NULL, canonical_body bytea NOT NULL, signed_bytes bytea NOT NULL, ` +
	`retain_until timestamp with time zone NOT NULL` +
	` | CHECK ((octet_length(canonical_body) > 0))` +
	` | CHECK ((octet_length(conflicting_commitment) = 32))` +
	` | CHECK ((octet_length(operation_id) = 16))` +
	` | CHECK ((octet_length(signed_bytes) = 64))` +
	` | FOREIGN KEY (account_id) REFERENCES accounts(id)` +
	` | FOREIGN KEY (account_id, operation_id, comparison_key_id) REFERENCES sync_operations(account_id, operation_id, comparison_key_id)` +
	` | PRIMARY KEY (account_id, operation_id, comparison_key_id, conflicting_commitment)`

// syncDRefusalShapeDraft is the refusal table after the draft: the seven
// columns appended in A79's order, each NOT NULL, the receipts' checks on the
// lifecycle epoch, the restore marker and the ordinal, the receipts' two
// foreign keys and the receipts' uniqueness of the coordinate (each
// definition equal to the receipts' own, sync_migrations/0001_sync_schema.sql:
// 84-89 and :96 for the columns, :85, :86 and :89 for the checks, :103 for the
// uniqueness, :110-113 for the foreign keys).
const syncDRefusalShapeDraft = `account_id text NOT NULL, operation_id bytea NOT NULL, comparison_key_id text NOT NULL, ` +
	`conflicting_commitment bytea NOT NULL, canonical_body bytea NOT NULL, signed_bytes bytea NOT NULL, ` +
	`retain_until timestamp with time zone NOT NULL, issuer_id text NOT NULL, issuer_lifecycle_epoch bigint NOT NULL, ` +
	`issuer_restore_marker bytea NOT NULL, authority_stream text NOT NULL, issuer_authority_epoch text NOT NULL, ` +
	`signing_key_id text NOT NULL, acceptance_ordinal bigint NOT NULL` +
	` | CHECK (((issuer_lifecycle_epoch >= 0) AND (issuer_lifecycle_epoch <= '9007199254740991'::bigint)))` +
	` | CHECK ((acceptance_ordinal >= 0))` +
	` | CHECK ((octet_length(canonical_body) > 0))` +
	` | CHECK ((octet_length(conflicting_commitment) = 32))` +
	` | CHECK ((octet_length(issuer_restore_marker) = 16))` +
	` | CHECK ((octet_length(operation_id) = 16))` +
	` | CHECK ((octet_length(signed_bytes) = 64))` +
	` | FOREIGN KEY (account_id) REFERENCES accounts(id)` +
	` | FOREIGN KEY (account_id, issuer_id, authority_stream, signing_key_id) REFERENCES sync_verifier_history(account_id, issuer_id, authority_stream, signing_key_id)` +
	` | FOREIGN KEY (account_id, issuer_lifecycle_epoch, issuer_restore_marker) REFERENCES sync_incarnations(account_id, lifecycle_epoch, restore_marker)` +
	` | FOREIGN KEY (account_id, operation_id, comparison_key_id) REFERENCES sync_operations(account_id, operation_id, comparison_key_id)` +
	` | PRIMARY KEY (account_id, operation_id, comparison_key_id, conflicting_commitment)` +
	` | UNIQUE (account_id, issuer_id, authority_stream, issuer_authority_epoch, acceptance_ordinal)`

// syncDRefusalShape reads the refusal table's shape in the schema, in the form
// of the two constants above. Definitions are read with the schema on the
// search path, so they name the referenced tables unqualified.
func syncDRefusalShape(ctx context.Context, conn syncDAdmissionQueryer, schema string) (string, error) {
	var shape sql.NullString
	err := conn.QueryRowContext(ctx, `
SELECT (SELECT string_agg(a.attname || ' ' || format_type(a.atttypid, a.atttypmod)
                          || CASE WHEN a.attnotnull THEN ' NOT NULL' ELSE '' END, ', ' ORDER BY a.attnum)
          FROM pg_attribute a WHERE a.attrelid = r.oid AND a.attnum > 0 AND NOT a.attisdropped)
    || (SELECT string_agg(' | ' || regexp_replace(pg_get_constraintdef(k.oid), '(REFERENCES )[^ ]*\.', '\1'),
                          '' ORDER BY regexp_replace(pg_get_constraintdef(k.oid), '(REFERENCES )[^ ]*\.', '\1') COLLATE "C")
          FROM pg_constraint k WHERE k.conrelid = r.oid AND k.contype IN ('c', 'f', 'p', 'u'))
FROM pg_class r JOIN pg_namespace n ON n.oid = r.relnamespace
WHERE n.nspname = $1 AND r.relname = 'sync_reuse_refusals' AND r.relkind = 'r'`, schema).Scan(&shape)
	return shape.String, err
}

// assertSyncDRefusalShape is the installer test's pin of the seven columns:
// absent without the draft, present exactly with it.
func assertSyncDRefusalShape(ctx context.Context, conn syncDAdmissionQueryer, schema string, installed bool) bool {
	shape, err := syncDRefusalShape(ctx, conn, schema)
	want := syncDRefusalShapeV3
	if installed {
		want = syncDRefusalShapeDraft
	}
	return err == nil && shape == want
}

// syncDInstallRefusalRowLeaf: on a refusal table that holds a row, the draft's
// first A79 statement fails (NOT NULL without a default) and the whole
// installation with it, leaving the routines, the trigger, the table's shape
// and the row as they were. The row is written as the migrated table takes it,
// by the fixture owner (no migrated routine writes the table).
func syncDInstallRefusalRowLeaf(t *testing.T, db *sql.DB, schema, draft string, run func(*testing.T, string, func(*testing.T))) {
	t.Helper()
	run(t, "RefusalRowPresent", func(t *testing.T) {
		ctx := t.Context()
		tx := syncDInstallTx(t, db, schema)
		f := syncDBindingFixture{t: t, tx: tx, db: db, account: "fixture.install.refusal", realm: "fixture.install.refusal.realm",
			agent: "fixture.install.refusal.agent"}
		syncDSeed(t, tx, "refusal row present", f.account, f.realm, f.agent, "")
		f.operation("refusal row present: operation seed failed", syncDOp, "admitted", 9)
		f.exec("refusal row present: refusal seed failed", `INSERT INTO sync_reuse_refusals
			(account_id,operation_id,comparison_key_id,conflicting_commitment,canonical_body,signed_bytes,retain_until)
			VALUES ($1,decode($2,'hex'),'fixture-comparison',decode(repeat('dd',32),'hex'),decode('77','hex'),
				decode(repeat('bb',64),'hex'),'2026-06-01')`, f.account, syncDOp)
		const rows = `SELECT jsonb_agg(to_jsonb(r) ORDER BY to_jsonb(r))::text FROM sync_reuse_refusals r`
		var before, after string
		syncDAssert(t, tx.QueryRowContext(ctx, rows).Scan(&before) == nil, "refusal row present: rows before the attempt unavailable")
		syncDAssert(t, assertSyncDRefusalShape(ctx, tx, schema, false), "refusal row present: the table did not have the migrated shape before the attempt")
		_, err := tx.ExecContext(ctx, "SAVEPOINT bind_install_refusal_row")
		syncDAssert(t, err == nil, "refusal row present: savepoint failed")
		_, err = tx.ExecContext(ctx, draft)
		var pgErr *pgconn.PgError
		syncDAssert(t, errors.As(err, &pgErr) && pgErr.Code == "23502" && pgErr.TableName == "sync_reuse_refusals" &&
			pgErr.ColumnName == "issuer_id", "refusal row present: the installation did not fail at the first added column")
		_, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT bind_install_refusal_row")
		syncDAssert(t, err == nil, "refusal row present: savepoint rollback failed")
		syncDAssert(t, syncDInstallCensus(t, tx, schema, "refusal row present: catalog census after the attempt failed") == "[[], []]",
			"refusal row present: the failed installation left a routine or the trigger")
		syncDAssert(t, assertSyncDRefusalShape(ctx, tx, schema, false), "refusal row present: the failed installation changed the table's shape")
		syncDAssert(t, tx.QueryRowContext(ctx, rows).Scan(&after) == nil && after == before,
			"refusal row present: the failed installation changed the stored row")
	})
}

// syncDRefusalLocatorBindPaths are the Bind leaves of A79.
const syncDRefusalLocatorBindPaths = `
TestSyncDAdmissionSQL/Bind/Install/RefusalRowPresent
TestSyncDAdmissionSQL/Bind/Closure/ReuseRefusalStream
TestSyncDAdmissionSQL/Bind/Closure/ReuseRefusalOrdinal
TestSyncDAdmissionSQL/Bind/Closure/ReuseRefusalIssuerID
TestSyncDAdmissionSQL/Bind/Closure/ReuseRefusalIssuerLifecycle
TestSyncDAdmissionSQL/Bind/Closure/ReuseRefusalIssuerRestore
TestSyncDAdmissionSQL/Bind/Closure/ReuseRefusalIssuerAuthorityEpoch
TestSyncDAdmissionSQL/Bind/Closure/ReuseRefusalSigningKey
TestSyncDAdmissionSQL/Bind/Closure/ReuseRefusalIssuerAuthorityEpochRespelled
TestSyncDAdmissionSQL/Bind/Closure/InboundReceiptIssuerAuthorityEpochRespelled
`

// syncDRefusalClosureAdditions are the completion leaves of A79: a refusal row
// written in the binding whose stream or ordinal is not the reservation's, or
// whose locator is not the bound issuer, leaves the binding incomplete. The
// issuer leaves change the bound issuer (closureIssuerOverride), as their
// receipt counterparts do; the stream and ordinal leaves change the row.
const syncDRefusalClosureAdditions = "ReuseRefusalStream ReuseRefusalOrdinal ReuseRefusalIssuerID ReuseRefusalIssuerLifecycle " +
	"ReuseRefusalIssuerRestore ReuseRefusalIssuerAuthorityEpoch ReuseRefusalSigningKey " + syncDEpochClosureAdditions

// syncDEpochClosureAdditions are the completion leaves of A80 (the look's
// N-trigger-json): a refusal row, and a receipt, written in the binding whose
// authority epoch is the bound issuer's object respelled (its keys in the
// other order) leave the binding incomplete, because the trigger compares the
// epoch as text, the text sync_d_open admits.
const syncDEpochClosureAdditions = "ReuseRefusalIssuerAuthorityEpochRespelled InboundReceiptIssuerAuthorityEpochRespelled"

// closureRefusalAt is the locator the closure fixture's refusal row stores: the
// bound issuer of the default binding at the reserved coordinate
// (fixture-stream, 2), or the leaf's changed stream or ordinal.
func (f syncDBindingFixture) closureRefusalAt(name string) syncDRefusalAt {
	f.t.Helper()
	at := syncDRefusalAtReceipt("fixture-stream", 2)
	switch name {
	case "ReuseRefusalStream":
		at.stream = "fixture-other-stream"
		f.exec("reuse refusal stream verifier history insert failed", `INSERT INTO sync_verifier_history
			(account_id,issuer_id,authority_stream,signing_key_id,public_key,valid_from)
			VALUES ($1,'fixture-issuer','fixture-other-stream','fixture-key',decode(repeat('55',32),'hex'),'2026-01-01')`, f.account)
	case "ReuseRefusalOrdinal":
		at.ordinal = 3
	case "ReuseRefusalIssuerAuthorityEpochRespelled":
		// A80 (N-trigger-json): the bound issuer's object with its keys in
		// the other order; equal as JSON, not as text.
		at.epoch = `{"scope":"account","epoch":"0"}`
	}
	return at
}
