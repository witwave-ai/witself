package store

import (
	"context"
	"database/sql"
)

// fkRefColumns returns the human-readable column list of the sync_operations
// FK that the mismatch leaves want to drop (used to look up the real
// constraint name by its defining SQL). Each name maps to its own FK's
// column list so the lookup is unambiguous.
func fkRefColumns(fk string) string {
	switch fk {
	case "sync_receipts_account_id_operation_id_comparison_key_id_in_fkey":
		return "account_id, operation_id, comparison_key_id, input_commitment"
	case "sync_receipts_account_id_operation_id_original_lifecycle_e_fkey":
		return "account_id, operation_id, original_lifecycle_epoch, original_restore_marker, original_capture_epoch, original_installation, original_replica, original_write_lineage, original_sequence"
	}
	return ""
}

// syncDReadOrdinaryReceiptMismatchLeaves handles the ReceiptCompareKeyMismatch,
// ReceiptInputCommitmentMismatch and seven ReceiptOrigin* leaves. Each drops
// the relevant FK from sync_receipts and mutates the one column; the call
// then raises D0002 at the nine-field cross-check. The 9+ leaves share this
// helper because each leaf is a single-row pattern on different SQL columns
// and keeping the switch in one place keeps the scaffolding in sync with the
// SQL. These leaves live in a file of their own so the main leaves file
// stays under about 700 lines per A29.
func syncDReadOrdinaryReceiptMismatchLeaves(f syncDBindingFixture, name string) string {
	f.bind("inbound")
	f.seedTerminalOrdinary(name, 1, syncDReadOrdinal1Previous)
	f.exec(name+": evidence trigger disable failed",
		"ALTER TABLE sync_receipts DISABLE TRIGGER sync_evidence_immutable")
	// The nine-field FK that pins receipt.original_* = operation.original_*.
	// The exact truncation of the constraint name is what PostgreSQL emits
	// at migration time (sync_migrations/0001_sync_schema.sql:106-109).
	const originFK = "sync_receipts_account_id_operation_id_original_lifecycle_e_fkey"
	// The composite FK that pins receipt.(comparison_key_id, input_commitment)
	// = operation.(comparison_key_id, input_commitment).
	const compareFK = "sync_receipts_account_id_operation_id_comparison_key_id_in_fkey"
	var column, newValue, fk string
	switch name {
	case "ReceiptCompareKeyMismatch":
		fk, column, newValue = compareFK, "comparison_key_id", "'other-ck'"
	case "ReceiptInputCommitmentMismatch":
		fk, column, newValue = compareFK, "input_commitment", "decode(repeat('ee',32),'hex')"
	case "ReceiptOriginLifecycleMismatch":
		fk, column, newValue = originFK, "original_lifecycle_epoch", "7"
	case "ReceiptOriginRestoreMarkerMismatch":
		fk, column, newValue = originFK, "original_restore_marker", "decode(repeat('ee',16),'hex')"
	case "ReceiptOriginCaptureEpochMismatch":
		fk, column, newValue = originFK, "original_capture_epoch", "7"
	case "ReceiptOriginInstallationMismatch":
		fk, column, newValue = originFK, "original_installation", "'other'"
	case "ReceiptOriginReplicaMismatch":
		fk, column, newValue = originFK, "original_replica", "'other'"
	case "ReceiptOriginWriteLineageMismatch":
		fk, column, newValue = originFK, "original_write_lineage", "'other'"
	case "ReceiptOriginSequenceMismatch":
		fk, column, newValue = originFK, "original_sequence", "99"
	default:
		f.t.Fatalf("unknown receipt mismatch leaf: %s", name)
	}
	// Look up the exact constraint name in the fixture's schema: PostgreSQL
	// truncates names to NAMEDATALEN-1 (63), and goose-rooted test fixtures
	// may yield a different truncation than the shared cell's own.
	var realFK string
	err := f.tx.QueryRowContext(context.Background(),
		`SELECT c.conname FROM pg_constraint c JOIN pg_class r ON r.oid=c.conrelid
		  WHERE r.relname='sync_receipts' AND c.contype='f'
		    AND pg_get_constraintdef(c.oid) LIKE $1 LIMIT 1`,
		"%REFERENCES sync_operations("+fkRefColumns(fk)+")").Scan(&realFK)
	syncDAssert(f.t, err == nil && realFK != "",
		f.text(name+": FK lookup failed"))
	_, dropErr := f.tx.ExecContext(context.Background(), "ALTER TABLE sync_receipts DROP CONSTRAINT "+realFK)
	if dropErr != nil {
		f.t.Fatalf("%s: FK drop failed for %s: %v", name, realFK, dropErr)
	}
	f.exec(name+": receipt column swap failed",
		`UPDATE sync_receipts SET `+column+`=`+newValue+`
		 WHERE account_id=$1 AND operation_id=decode($2,'hex')`, f.account, syncDOp)
	f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
		name+": receipt-vs-operation mismatch did not raise D0002")
	return ""
}
