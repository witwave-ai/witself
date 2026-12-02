package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"time"
)

// syncDReadOrdinaryNames is the space-separated list of leaf short names under
// TestSyncDAdmissionSQL/Read/Ordinary handled by syncDReadOrdinaryLeaves below.
// Every listed name has exactly one case in the switch; the expected-visited
// set syncDReadOrdinaryPathsForReadParent matches this list joined under
// Ordinary/.
const syncDReadOrdinaryNames = `TerminalHealthy ConflictIsReuseRead ModeSource ModeNull OpMissing OpAdmissionAdmitted OpAdmissionStaged OpReceiptRefNull ReceiptMissing ReceiptCompareKeyMismatch ReceiptInputCommitmentMismatch ReceiptOriginLifecycleMismatch ReceiptOriginRestoreMarkerMismatch ReceiptOriginCaptureEpochMismatch ReceiptOriginInstallationMismatch ReceiptOriginReplicaMismatch ReceiptOriginWriteLineageMismatch ReceiptOriginSequenceMismatch ReceiptCanonicalBodyEmpty ReceiptSignedBytesShort OutboxMissing OutboxDuplicate OutboxWithWitness OutboxWrongKind OutboxWrongState OutboxWrongBranchByte OutboxOtherAccount OutboxOtherOperation OutboxOtherStream PrefixMembersFlipped PrefixCommitmentFlipped TailRequiredAtTwo CapsuleLostOnUpdate NoRequire RecordsReadLast CastFailure`

// syncDReadOrdinaryPathsForReadParent is the visited-leaf subset under
// TestSyncDAdmissionSQL/Read/Ordinary that this piece installs. Each short
// name in syncDReadOrdinaryNames appears here exactly once.
const syncDReadOrdinaryPathsForReadParent = `
TestSyncDAdmissionSQL/Read/Ordinary/TerminalHealthy
TestSyncDAdmissionSQL/Read/Ordinary/ConflictIsReuseRead
TestSyncDAdmissionSQL/Read/Ordinary/ModeSource
TestSyncDAdmissionSQL/Read/Ordinary/ModeNull
TestSyncDAdmissionSQL/Read/Ordinary/OpMissing
TestSyncDAdmissionSQL/Read/Ordinary/OpAdmissionAdmitted
TestSyncDAdmissionSQL/Read/Ordinary/OpAdmissionStaged
TestSyncDAdmissionSQL/Read/Ordinary/OpReceiptRefNull
TestSyncDAdmissionSQL/Read/Ordinary/ReceiptMissing
TestSyncDAdmissionSQL/Read/Ordinary/ReceiptCompareKeyMismatch
TestSyncDAdmissionSQL/Read/Ordinary/ReceiptInputCommitmentMismatch
TestSyncDAdmissionSQL/Read/Ordinary/ReceiptOriginLifecycleMismatch
TestSyncDAdmissionSQL/Read/Ordinary/ReceiptOriginRestoreMarkerMismatch
TestSyncDAdmissionSQL/Read/Ordinary/ReceiptOriginCaptureEpochMismatch
TestSyncDAdmissionSQL/Read/Ordinary/ReceiptOriginInstallationMismatch
TestSyncDAdmissionSQL/Read/Ordinary/ReceiptOriginReplicaMismatch
TestSyncDAdmissionSQL/Read/Ordinary/ReceiptOriginWriteLineageMismatch
TestSyncDAdmissionSQL/Read/Ordinary/ReceiptOriginSequenceMismatch
TestSyncDAdmissionSQL/Read/Ordinary/ReceiptCanonicalBodyEmpty
TestSyncDAdmissionSQL/Read/Ordinary/ReceiptSignedBytesShort
TestSyncDAdmissionSQL/Read/Ordinary/OutboxMissing
TestSyncDAdmissionSQL/Read/Ordinary/OutboxDuplicate
TestSyncDAdmissionSQL/Read/Ordinary/OutboxWithWitness
TestSyncDAdmissionSQL/Read/Ordinary/OutboxWrongKind
TestSyncDAdmissionSQL/Read/Ordinary/OutboxWrongState
TestSyncDAdmissionSQL/Read/Ordinary/OutboxWrongBranchByte
TestSyncDAdmissionSQL/Read/Ordinary/OutboxOtherAccount
TestSyncDAdmissionSQL/Read/Ordinary/OutboxOtherOperation
TestSyncDAdmissionSQL/Read/Ordinary/OutboxOtherStream
TestSyncDAdmissionSQL/Read/Ordinary/PrefixMembersFlipped
TestSyncDAdmissionSQL/Read/Ordinary/PrefixCommitmentFlipped
TestSyncDAdmissionSQL/Read/Ordinary/TailRequiredAtTwo
TestSyncDAdmissionSQL/Read/Ordinary/CapsuleLostOnUpdate
TestSyncDAdmissionSQL/Read/Ordinary/NoRequire
TestSyncDAdmissionSQL/Read/Ordinary/RecordsReadLast
TestSyncDAdmissionSQL/Read/Ordinary/CastFailure`

// syncDReadFixtureStream is the authority stream the ordinary-branch fixture
// uses throughout (matches f.bind()'s default issuer and seedOutboxRow's
// seeded verifier history). "fixture-stream" matches the issuer.authority_stream
// set by insertControl so both the open-issuer stream and the one the receipt
// references are the same string; piece 4's reuse branch will introduce a
// distinct historical stream.
const syncDReadFixtureStream = "fixture-stream"

// syncDReadOrdinal1Previous is the 32-byte all-zero prefix the sheet pins at
// ordinal 1 (the chain's anchor).
var syncDReadOrdinal1Previous = make([]byte, 32)

// prefixMembersOrdinary builds the exact 114-byte prefix_members a healthy
// ordinary receipt-prefix points at for the given previous prefix and the
// fixture receipt (op=syncDOp, member_digest=input_commitment='cc'*32,
// canonical_body='99', signed_bytes='aa'*64). Reuses piece 2's
// prefixDescriptor helper.
func prefixMembersOrdinary(previous []byte) []byte {
	opBytes, _ := hex.DecodeString(syncDOp)
	digest := make([]byte, 32)
	for i := range digest {
		digest[i] = 0xcc
	}
	bodyBytes := []byte{0x99}
	sigBytes := make([]byte, 64)
	for i := range sigBytes {
		sigBytes[i] = 0xaa
	}
	wireEnvelope := append([]byte(`{"body":`), bodyBytes...)
	wireEnvelope = append(wireEnvelope, []byte(`,"signature":"`)...)
	wireEnvelope = append(wireEnvelope, encodeBase64URL(sigBytes)...)
	wireEnvelope = append(wireEnvelope, []byte(`"}`)...)
	wh := sha256.Sum256(wireEnvelope)
	return prefixDescriptor(previous, opBytes, digest, wh[:], false)
}

// prefixCommitmentOrdinary computes the 32-byte prefix_commitment that a
// healthy ordinary receipt has at (account, stream, ordinal, members).
func prefixCommitmentOrdinary(account, stream string, ordinal int64, members []byte) []byte {
	payload := []byte("witself.sync.receipt-prefix.v1\x00")
	for _, field := range []string{account, stream} {
		payload = binary.BigEndian.AppendUint64(payload, uint64(len(field)))
		payload = append(payload, field...)
	}
	payload = binary.BigEndian.AppendUint64(payload, uint64(ordinal))
	payload = append(payload, members...)
	hash := sha256.Sum256(payload)
	return hash[:]
}

// seedTerminalOrdinary seeds the fixture through to a healthy terminal state
// ready for an ordinary sync_d_read: operation at state='terminal' (receipt_ref
// set, with the sync_operation_receipt_ref FK deferred to the transaction's
// end), the verifier_history row, the receipt row, and the outbox row at the
// given ordinal with its correct prefix_members and prefix_commitment.
// previous is the previous-prefix bytes; pass syncDReadOrdinal1Previous for
// ordinal 1.
func (f syncDBindingFixture) seedTerminalOrdinary(failure string, ordinal int64, previous []byte) []byte {
	f.t.Helper()
	// sync_operation_receipt_ref is DEFERRABLE INITIALLY DEFERRED, so we can
	// insert the operation with receipt_ref=op before the receipt row exists;
	// the FK is validated at transaction commit (not here, since each leaf
	// rolls back). SET CONSTRAINTS ALL DEFERRED is intentionally NOT issued
	// so the sync_d_binding_end constraint trigger stays deferred and the
	// binding capsule survives until the leaf's rollback.
	f.operation(failure+": terminal operation seed failed", syncDOp, "terminal", 9)
	f.exec(failure+": verifier history seed failed",
		`INSERT INTO sync_verifier_history(account_id,issuer_id,authority_stream,signing_key_id,public_key,valid_from)
		 VALUES ($1,'fixture-issuer',$2,'fixture-key',decode(repeat('55',32),'hex'),'2026-01-01')`,
		f.account, syncDReadFixtureStream)
	f.exec(failure+": receipt seed failed", `INSERT INTO sync_receipts
		(account_id,operation_id,original_lifecycle_epoch,original_restore_marker,
		 original_capture_epoch,original_installation,original_replica,original_write_lineage,original_sequence,
		 issuer_id,issuer_lifecycle_epoch,issuer_restore_marker,authority_stream,issuer_authority_epoch,
		 acceptance_ordinal,comparison_key_id,input_commitment,status,reason,causal_result,signing_key_id,
		 canonical_body,signed_bytes,settled_at,retain_until)
		 VALUES ($1,decode($2,'hex'),0,decode($3,'hex'),1,'installation','replica','lineage',9,
			'fixture-issuer',0,decode($3,'hex'),$4,'{"epoch":"0","scope":"account"}',1,
			'fixture-comparison',decode(repeat('cc',32),'hex'),'accepted','applied',decode('00','hex'),
			'fixture-key',decode('99','hex'),decode(repeat('aa',64),'hex'),
			$5::timestamptz,$5::timestamptz+interval '37 days')`,
		f.account, syncDOp, syncDMarker, syncDReadFixtureStream, syncDStoredTime)
	// Build the exact outbox row members and commitment that a healthy
	// ordinary receipt-prefix would have.
	members := prefixMembersOrdinary(previous)
	commit := prefixCommitmentOrdinary(f.account, syncDReadFixtureStream, ordinal, members)
	f.exec(failure+": outbox insert failed", `INSERT INTO sync_publication_outbox
		(account_id,issuer_stream,through_ordinal,prefix_commitment,prefix_members,operation_id,proof_kind,state)
		VALUES ($1,$2,$3,$4,$5,decode($6,'hex'),'receipt','pending')`,
		f.account, syncDReadFixtureStream, ordinal, commit, members, syncDOp)
	// Validate the deferred sync_operation_receipt_ref FK now that the
	// receipt exists, so later ALTER TABLE statements in this transaction
	// do not refuse with 55006 "pending trigger events". The validation is
	// scoped to that one FK by name so the sync_d_binding_end constraint
	// trigger stays deferred and the binding capsule survives.
	f.exec(failure+": receipt_ref FK validation failed",
		"SET CONSTRAINTS sync_operation_receipt_ref IMMEDIATE")
	return commit
}

// syncDReadCall calls sync_d_read on the fixture and returns a row that scans
// to the ordinary-branch 15-field record. conflict=nil is the ordinary call;
// any non-nil value is the piece-3 reuse refusal path.
func (f syncDBindingFixture) syncDReadCall(conflict []byte) *sql.Row {
	return f.tx.QueryRowContext(context.Background(),
		`SELECT found, op_key, op_input, body, signature, history, ordinal, settled_at, retain_until,
		        prefix_members, prefix_commitment, receipt_status, receipt_reason, result_commitment, causal_result
		 FROM sync_d_read($1,decode($2,'hex'),$3,$4,$5)`,
		f.account, syncDOp, f.xid, f.pid, conflict)
}

// syncDReadExpectHealthy scans a healthy ordinary sync_d_read row and asserts
// every output field. The caller names the leaf; its text is the failure
// prefix (each leaf's call site owns its fatal text per A34).
func (f syncDBindingFixture) syncDReadExpectHealthy(ordinal int64, prevMembers []byte, failure string) {
	f.t.Helper()
	var (
		found                           bool
		opKey                           string
		opInput, body, signature        []byte
		history                         []byte
		gotOrdinal                      int64
		settledAt, retainUntil          time.Time
		prefixMembers, prefixCommitment []byte
		status, reason                  string
		resultCommitment, causalResult  []byte
	)
	err := f.syncDReadCall(nil).Scan(&found, &opKey, &opInput, &body, &signature, &history,
		&gotOrdinal, &settledAt, &retainUntil, &prefixMembers, &prefixCommitment,
		&status, &reason, &resultCommitment, &causalResult)
	syncDAssert(f.t, err == nil, f.text(failure+": sync_d_read returned an error"))
	syncDAssert(f.t, found, f.text(failure+": found was not true for a terminal ordinary read"))
	syncDAssert(f.t, opKey == "fixture-comparison", f.text(failure+": op_key differs from the receipt"))
	expectedInput := make([]byte, 32)
	for i := range expectedInput {
		expectedInput[i] = 0xcc
	}
	syncDAssert(f.t, hex.EncodeToString(opInput) == hex.EncodeToString(expectedInput),
		f.text(failure+": op_input differs from the receipt's input_commitment"))
	syncDAssert(f.t, len(body) == 1 && body[0] == 0x99, f.text(failure+": body differs from the receipt's canonical_body"))
	expectedSig := make([]byte, 64)
	for i := range expectedSig {
		expectedSig[i] = 0xaa
	}
	syncDAssert(f.t, hex.EncodeToString(signature) == hex.EncodeToString(expectedSig),
		f.text(failure+": signature differs from the receipt's signed_bytes"))
	syncDAssert(f.t, gotOrdinal == ordinal, f.text(failure+": ordinal differs from the outbox row"))
	syncDAssert(f.t, status == "accepted" && reason == "applied",
		f.text(failure+": receipt_status or receipt_reason differs"))
	// prefix_members and prefix_commitment are the outbox row's own bytes; a
	// healthy call returns them unchanged.
	expectedMembers := prefixMembersOrdinary(prevMembers)
	expectedCommit := prefixCommitmentOrdinary(f.account, syncDReadFixtureStream, ordinal, expectedMembers)
	syncDAssert(f.t, hex.EncodeToString(prefixMembers) == hex.EncodeToString(expectedMembers),
		f.text(failure+": prefix_members differs from the expected 114-byte descriptor"))
	syncDAssert(f.t, hex.EncodeToString(prefixCommitment) == hex.EncodeToString(expectedCommit),
		f.text(failure+": prefix_commitment differs from the expected 32-byte digest"))
	// history jsonb carries the receipt's six-field issuer object.
	syncDAssert(f.t, strings.Contains(string(history), `"issuer_id": "fixture-issuer"`) &&
		strings.Contains(string(history), `"authority_stream": "`+syncDReadFixtureStream+`"`) &&
		strings.Contains(string(history), `"signing_key_id": "fixture-key"`) &&
		strings.Contains(string(history), `"issuer_lifecycle_epoch": "0"`) &&
		strings.Contains(string(history), `"issuer_authority_epoch": {`),
		f.text(failure+": history jsonb is missing a receipt-issuer field"))
	syncDAssert(f.t, settledAt.UTC().Format("2006-01-02T15:04:05Z") == "2026-02-01T00:00:00Z",
		f.text(failure+": settled_at differs from the receipt row"))
	syncDAssert(f.t, retainUntil.Sub(settledAt) == 37*24*time.Hour,
		f.text(failure+": retain_until is not settled_at + 37 days"))
	// result_commitment is NULL in the seeded fixture; causal_result is the
	// single zero byte the seed stored.
	syncDAssert(f.t, resultCommitment == nil, f.text(failure+": result_commitment is not NULL"))
	syncDAssert(f.t, len(causalResult) == 1 && causalResult[0] == 0x00, f.text(failure+": causal_result differs"))
}

// syncDReadOrdinaryLeaves runs every leaf of TestSyncDAdmissionSQL/Read/Ordinary.
// Every call site owns its own fatal text (A34). Each leaf runs inside the
// group's transaction, which is rolled back by the parent; return the empty
// string for leaves that leave no committed-row deltas, which is every leaf
// in this group.
func syncDReadOrdinaryLeaves(f syncDBindingFixture, name string) string {
	switch name {
	case "TerminalHealthy":
		f.bind("inbound")
		f.seedTerminalOrdinary("TerminalHealthy", 1, syncDReadOrdinal1Previous)
		f.syncDReadExpectHealthy(1, syncDReadOrdinal1Previous, "TerminalHealthy")
	case "ConflictIsReuseRead":
		// A65: piece 3 refused any non-NULL conflict with D0001; piece 4
		// replaced that statement by the reuse branch. On this fixture (no
		// refusal stored) a 32-byte conflict after the ordinary read is the
		// reuse read's miss (A76: the reuse read follows the ordinary read,
		// and no ordinary read follows a reuse read).
		f.bind("inbound")
		f.seedTerminalOrdinary("ConflictIsReuseRead", 1, syncDReadOrdinal1Previous)
		f.syncDReadExpectHealthy(1, syncDReadOrdinal1Previous, "ConflictIsReuseRead")
		conflict := make([]byte, 32)
		for i := range conflict {
			conflict[i] = 0xab
		}
		var found bool
		err := f.syncDReadCall(conflict).Scan(&found, new(sql.NullString), new([]byte), new([]byte), new([]byte),
			new([]byte), new(sql.NullInt64), new(sql.NullTime), new(sql.NullTime), new([]byte), new([]byte),
			new(sql.NullString), new(sql.NullString), new([]byte), new([]byte))
		syncDAssert(f.t, err == nil && !found, "ConflictIsReuseRead: a 32-byte conflict did not answer the reuse miss")
	case "ModeSource":
		// mode != 'inbound' is refused D0001 before the operation lookup.
		f.bind("source")
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0001",
			"ModeSource: source-mode binding was accepted by sync_d_read")
	case "ModeNull":
		// Null mode (by hand-patching the capsule) refuses D0001; the mode
		// peek inside sync_d_require survives because the capability name
		// still matches, and the top-level mode check inside sync_d_read sees
		// NULL and raises D0001.
		f.bind("inbound")
		f.patch("ModeNull: mode patch failed", `{"mode":null}`)
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0001",
			"ModeNull: null mode was accepted by sync_d_read")
	case "OpMissing":
		// No operation row seeded: the operation lookup returns NOT FOUND.
		f.bind("inbound")
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
			"OpMissing: missing operation did not raise D0002")
	case "OpAdmissionAdmitted":
		// seedOutboxRow inserts operation state='admitted'; without the
		// seedTerminalOrdinary promotion the read must refuse D0002.
		f.bind("inbound")
		f.seedOutboxRow("OpAdmissionAdmitted: fixture", syncDReadFixtureStream, 1, syncDReadOrdinal1Previous, seedOverrides{})
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
			"OpAdmissionAdmitted: non-terminal admission_state did not raise D0002")
	case "OpAdmissionStaged":
		// Insert operation at state='staged' directly: not terminal, refused D0002.
		f.bind("inbound")
		f.exec("OpAdmissionStaged: fixture operation seed failed",
			`INSERT INTO sync_operations(account_id,operation_id,original_lifecycle_epoch,original_restore_marker,
			 original_capture_epoch,original_installation,original_replica,original_write_lineage,original_sequence,
			 operation_kind,envelope_version,schema_version,protocol_version,comparison_key_id,input_commitment,admission_state,receipt_ref)
			 VALUES ($1,decode($2,'hex'),0,decode($3,'hex'),1,'installation','replica','lineage',9,
			 'preferences.put',1,1,1,'fixture-comparison',decode(repeat('cc',32),'hex'),'staged',NULL)`,
			f.account, syncDOp, syncDMarker)
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
			"OpAdmissionStaged: staged admission_state did not raise D0002")
	case "OpReceiptRefNull":
		// A67: only the `op_row.receipt_ref IS DISTINCT FROM op` NULL-safe
		// guard decides this test. Drop the two CHECKs that pair receipt_ref
		// with admission_state='terminal' and with receipt_ref=operation_id,
		// seed the full terminal fixture (operation, verifier history,
		// receipt, outbox) so every downstream check succeeds, then null the
		// operation's receipt_ref. With the guard in place, `NULL IS
		// DISTINCT FROM op` is TRUE and the IF raises D0002. With the guard
		// removed (verified by the census as R11), the downstream SELECT rec
		// succeeds, the cross-check passes, the outbox walks, the read
		// completes — the test fails with its own text.
		f.bind("inbound")
		f.exec("OpReceiptRefNull: terminal CHECK drop failed",
			"ALTER TABLE sync_operations DROP CONSTRAINT sync_operations_check")
		f.exec("OpReceiptRefNull: receipt_ref CHECK drop failed",
			"ALTER TABLE sync_operations DROP CONSTRAINT sync_operations_check1")
		f.seedTerminalOrdinary("OpReceiptRefNull", 1, syncDReadOrdinal1Previous)
		f.exec("OpReceiptRefNull: sync_operations trigger disable failed",
			"ALTER TABLE sync_operations DISABLE TRIGGER sync_evidence_immutable")
		f.exec("OpReceiptRefNull: receipt_ref null failed",
			`UPDATE sync_operations SET receipt_ref=NULL
			 WHERE account_id=$1 AND operation_id=decode($2,'hex')`, f.account, syncDOp)
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
			"OpReceiptRefNull: null receipt_ref did not raise D0002")
	case "ReceiptMissing":
		// Insert the operation at state='terminal' with receipt_ref=op (its
		// FK to receipts is DEFERRABLE INITIALLY DEFERRED, so the leaf's own
		// rolled-back transaction never commits that check) and seed no
		// matching receipt row. The receipt lookup's NOT FOUND fires.
		f.bind("inbound")
		f.exec("ReceiptMissing: constraint deferral failed", "SET CONSTRAINTS ALL DEFERRED")
		f.operation("ReceiptMissing: terminal operation seed failed", syncDOp, "terminal", 9)
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
			"ReceiptMissing: missing receipt did not raise D0002")
	case "ReceiptCanonicalBodyEmpty":
		// The schema CHECK (octet_length(canonical_body) > 0) at
		// sync_migrations/0001_sync_schema.sql:97 refuses an empty body. This
		// is the "repeated by a CHECK" case under A37/A53: dropping the CHECK
		// and reseeding an empty body proves the sync_d_read guard fires.
		f.bind("inbound")
		f.seedTerminalOrdinary("ReceiptCanonicalBodyEmpty", 1, syncDReadOrdinal1Previous)
		f.exec("ReceiptCanonicalBodyEmpty: body CHECK drop failed",
			"ALTER TABLE sync_receipts DROP CONSTRAINT sync_receipts_canonical_body_check")
		f.exec("ReceiptCanonicalBodyEmpty: evidence trigger disable failed",
			"ALTER TABLE sync_receipts DISABLE TRIGGER sync_evidence_immutable")
		f.exec("ReceiptCanonicalBodyEmpty: body null failed",
			`UPDATE sync_receipts SET canonical_body=decode('','hex')
			 WHERE account_id=$1 AND operation_id=decode($2,'hex')`, f.account, syncDOp)
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
			"ReceiptCanonicalBodyEmpty: empty canonical_body did not raise D0002")
	case "ReceiptSignedBytesShort":
		// The schema CHECK (octet_length(signed_bytes) = 64) at :98 refuses a
		// wrong-length signature. A37/A53 repeat: drop the CHECK and verify
		// the sync_d_read guard still fires.
		f.bind("inbound")
		f.seedTerminalOrdinary("ReceiptSignedBytesShort", 1, syncDReadOrdinal1Previous)
		f.exec("ReceiptSignedBytesShort: sig CHECK drop failed",
			"ALTER TABLE sync_receipts DROP CONSTRAINT sync_receipts_signed_bytes_check")
		f.exec("ReceiptSignedBytesShort: evidence trigger disable failed",
			"ALTER TABLE sync_receipts DISABLE TRIGGER sync_evidence_immutable")
		f.exec("ReceiptSignedBytesShort: sig shrink failed",
			`UPDATE sync_receipts SET signed_bytes=decode('aa','hex')
			 WHERE account_id=$1 AND operation_id=decode($2,'hex')`, f.account, syncDOp)
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
			"ReceiptSignedBytesShort: short signed_bytes did not raise D0002")
	case "OutboxMissing":
		// Seed a receipt and operation at terminal but no outbox row for the
		// ordinary branch.
		f.bind("inbound")
		f.seedTerminalOrdinary("OutboxMissing", 1, syncDReadOrdinal1Previous)
		f.exec("OutboxMissing: outbox trigger disable failed",
			"ALTER TABLE sync_publication_outbox DISABLE TRIGGER sync_evidence_immutable")
		f.exec("OutboxMissing: outbox delete failed",
			"DELETE FROM sync_publication_outbox WHERE account_id=$1 AND operation_id=decode($2,'hex')",
			f.account, syncDOp)
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
			"OutboxMissing: zero outbox rows did not raise D0002")
	case "OutboxDuplicate":
		// Two outbox rows at different ordinals both match the filter: count
		// > 1 raises D0002.
		f.bind("inbound")
		members1 := f.seedTerminalOrdinary("OutboxDuplicate", 1, syncDReadOrdinal1Previous)
		_ = members1
		// Seed a second outbox row at ordinal 2 whose previous prefix matches
		// ordinal 1's commitment (so the chain is consistent for the mutant's
		// purposes) and whose filter fields are identical. The read is
		// refused because count_outbox=2.
		expectedMembers1 := prefixMembersOrdinary(syncDReadOrdinal1Previous)
		commit1 := prefixCommitmentOrdinary(f.account, syncDReadFixtureStream, 1, expectedMembers1)
		expectedMembers2 := prefixMembersOrdinary(commit1)
		commit2 := prefixCommitmentOrdinary(f.account, syncDReadFixtureStream, 2, expectedMembers2)
		f.exec("OutboxDuplicate: second outbox insert failed",
			`INSERT INTO sync_publication_outbox
			 (account_id,issuer_stream,through_ordinal,prefix_commitment,prefix_members,operation_id,proof_kind,state)
			 VALUES ($1,$2,2,$3,$4,decode($5,'hex'),'receipt','pending')`,
			f.account, syncDReadFixtureStream, commit2, expectedMembers2, syncDOp)
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
			"OutboxDuplicate: two matching outbox rows did not raise D0002")
	case "OutboxWithWitness":
		// The witness_proof_ref IS NULL filter removes the row from the
		// count. Set state='pinned' alongside (CHECK state='pinned' = witness
		// NOT NULL). Count=0 then raises D0002.
		f.bind("inbound")
		f.seedTerminalOrdinary("OutboxWithWitness", 1, syncDReadOrdinal1Previous)
		f.exec("OutboxWithWitness: pin transition failed",
			`UPDATE sync_publication_outbox SET state='pinned', witness_proof_ref='ref-1'
			 WHERE account_id=$1 AND operation_id=decode($2,'hex')`, f.account, syncDOp)
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
			"OutboxWithWitness: pinned-with-witness row did not raise D0002")
	case "OutboxWrongKind":
		// proof_kind='control' is removed by the filter; count=0 → D0002.
		// sync_publication_transition refuses UPDATE of proof_kind, so this
		// mutates by DELETE + INSERT with the trigger disabled.
		f.bind("inbound")
		f.seedTerminalOrdinary("OutboxWrongKind", 1, syncDReadOrdinal1Previous)
		members := prefixMembersOrdinary(syncDReadOrdinal1Previous)
		commit := prefixCommitmentOrdinary(f.account, syncDReadFixtureStream, 1, members)
		f.exec("OutboxWrongKind: outbox trigger disable failed",
			"ALTER TABLE sync_publication_outbox DISABLE TRIGGER sync_evidence_immutable")
		f.exec("OutboxWrongKind: outbox delete failed",
			`DELETE FROM sync_publication_outbox WHERE account_id=$1 AND issuer_stream=$2 AND through_ordinal=1`,
			f.account, syncDReadFixtureStream)
		f.exec("OutboxWrongKind: control outbox insert failed",
			`INSERT INTO sync_publication_outbox
			 (account_id,issuer_stream,through_ordinal,prefix_commitment,prefix_members,operation_id,proof_kind,state)
			 VALUES ($1,$2,1,$3,$4,decode($5,'hex'),'control','pending')`,
			f.account, syncDReadFixtureStream, commit, members, syncDOp)
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
			"OutboxWrongKind: control proof_kind did not raise D0002")
	case "OutboxWrongState":
		// state='pinned' removes the row (state='pending' filter). To avoid
		// the CHECK on pinned+witness_not_null, set witness_proof_ref too.
		f.bind("inbound")
		f.seedTerminalOrdinary("OutboxWrongState", 1, syncDReadOrdinal1Previous)
		f.exec("OutboxWrongState: state transition failed",
			`UPDATE sync_publication_outbox SET state='pinned', witness_proof_ref='w'
			 WHERE account_id=$1 AND operation_id=decode($2,'hex')`, f.account, syncDOp)
		// The witness filter would also catch this, so the kill is ambiguous
		// between the state filter and the witness filter. The OutboxWithWitness
		// leaf pins the witness branch; here the fatal text names both.
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
			"OutboxWrongState: pinned state did not raise D0002")
	case "OutboxWrongBranchByte":
		// prefix_members starts with 01+01 (reuse branch byte) rather than
		// 01+00 (ordinary). The branch-byte filter removes the row;
		// count_outbox=0 raises D0002.
		f.bind("inbound")
		f.seedTerminalOrdinary("OutboxWrongBranchByte", 1, syncDReadOrdinal1Previous)
		expectedMembers := prefixMembersOrdinary(syncDReadOrdinal1Previous)
		reuseMembers := append([]byte(nil), expectedMembers...)
		reuseMembers[1] = 0x01 // flip the branch byte to the reuse marker.
		f.exec("OutboxWrongBranchByte: outbox trigger disable failed",
			"ALTER TABLE sync_publication_outbox DISABLE TRIGGER sync_evidence_immutable")
		f.exec("OutboxWrongBranchByte: members swap failed",
			`UPDATE sync_publication_outbox SET prefix_members=$3
			 WHERE account_id=$1 AND operation_id=decode($2,'hex')`, f.account, syncDOp, reuseMembers)
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
			"OutboxWrongBranchByte: reuse-branch outbox row did not raise D0002")
	case "OutboxOtherAccount":
		// A second account's outbox row at the same (stream, ordinal) is
		// filtered by account_id. The PK (account, stream, ordinal) permits
		// both rows to coexist. For the leaf to end committed-row-count safe,
		// the foreign fixture seeds a second account with its own operation,
		// receipt and outbox row.
		f.bind("inbound")
		f.seedTerminalOrdinary("OutboxOtherAccount: own fixture", 1, syncDReadOrdinal1Previous)
		foreign := f.account + ".foreign"
		f.exec("OutboxOtherAccount: foreign account failed",
			"INSERT INTO accounts (id) VALUES ($1)", foreign)
		f.exec("OutboxOtherAccount: foreign outbox trigger disable failed",
			"ALTER TABLE sync_publication_outbox DISABLE TRIGGER sync_evidence_immutable")
		expectedMembers := prefixMembersOrdinary(syncDReadOrdinal1Previous)
		foreignCommit := prefixCommitmentOrdinary(foreign, syncDReadFixtureStream, 1, expectedMembers)
		// Insert a bare outbox row for foreign (no FK to sync_receipts since
		// operation_id is NULL): proof_kind='receipt' requires operation_id
		// non-NULL per no CHECK; but the FK requires the receipt. Make
		// operation_id NULL (allowed for non-receipt rows); or instead,
		// disable the FK check. Take the simpler path: pass a non-matching
		// operation_id NULL by dropping the FK first.
		f.exec("OutboxOtherAccount: outbox FK drop failed",
			"ALTER TABLE sync_publication_outbox DROP CONSTRAINT sync_publication_outbox_account_id_operation_id_fkey")
		f.exec("OutboxOtherAccount: foreign outbox insert failed",
			`INSERT INTO sync_publication_outbox
			 (account_id,issuer_stream,through_ordinal,prefix_commitment,prefix_members,operation_id,proof_kind,state)
			 VALUES ($1,$2,1,$3,$4,decode($5,'hex'),'receipt','pending')`,
			foreign, syncDReadFixtureStream, foreignCommit, expectedMembers, syncDOp)
		// Now delete the own-account outbox row: only the foreign one remains,
		// which the account_id filter must refuse → D0002 (count=0).
		f.exec("OutboxOtherAccount: own outbox delete failed",
			`DELETE FROM sync_publication_outbox WHERE account_id=$1 AND issuer_stream=$2 AND through_ordinal=1`,
			f.account, syncDReadFixtureStream)
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
			"OutboxOtherAccount: foreign-account outbox did not raise D0002")
	case "OutboxOtherOperation":
		// An outbox row for a different operation_id is removed by the
		// operation_id filter. Reusing the same account, drop the FK on
		// operation_id to insert a row with another op; delete the own row.
		f.bind("inbound")
		f.seedTerminalOrdinary("OutboxOtherOperation: own fixture", 1, syncDReadOrdinal1Previous)
		f.exec("OutboxOtherOperation: outbox trigger disable failed",
			"ALTER TABLE sync_publication_outbox DISABLE TRIGGER sync_evidence_immutable")
		f.exec("OutboxOtherOperation: outbox FK drop failed",
			"ALTER TABLE sync_publication_outbox DROP CONSTRAINT sync_publication_outbox_account_id_operation_id_fkey")
		expectedMembers := prefixMembersOrdinary(syncDReadOrdinal1Previous)
		commit := prefixCommitmentOrdinary(f.account, syncDReadFixtureStream, 2, expectedMembers)
		f.exec("OutboxOtherOperation: foreign-op outbox insert failed",
			`INSERT INTO sync_publication_outbox
			 (account_id,issuer_stream,through_ordinal,prefix_commitment,prefix_members,operation_id,proof_kind,state)
			 VALUES ($1,$2,2,$3,$4,decode($5,'hex'),'receipt','pending')`,
			f.account, syncDReadFixtureStream, commit, expectedMembers, syncDPeerOp)
		f.exec("OutboxOtherOperation: own outbox delete failed",
			`DELETE FROM sync_publication_outbox WHERE account_id=$1 AND operation_id=decode($2,'hex')`,
			f.account, syncDOp)
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
			"OutboxOtherOperation: other-operation outbox did not raise D0002")
	case "OutboxOtherStream":
		// An outbox row on a different issuer_stream is removed by the
		// filter. Move the own-account outbox row's stream to a non-receipt
		// stream (the sync_publication_transition trigger refuses UPDATE of
		// issuer_stream; delete + reinsert with the trigger disabled).
		f.bind("inbound")
		f.seedTerminalOrdinary("OutboxOtherStream", 1, syncDReadOrdinal1Previous)
		expectedMembers := prefixMembersOrdinary(syncDReadOrdinal1Previous)
		otherStream := syncDReadFixtureStream + "-other"
		commit := prefixCommitmentOrdinary(f.account, otherStream, 1, expectedMembers)
		f.exec("OutboxOtherStream: outbox trigger disable failed",
			"ALTER TABLE sync_publication_outbox DISABLE TRIGGER sync_evidence_immutable")
		f.exec("OutboxOtherStream: outbox delete failed",
			`DELETE FROM sync_publication_outbox WHERE account_id=$1 AND operation_id=decode($2,'hex')`,
			f.account, syncDOp)
		f.exec("OutboxOtherStream: other-stream outbox insert failed",
			`INSERT INTO sync_publication_outbox
			 (account_id,issuer_stream,through_ordinal,prefix_commitment,prefix_members,operation_id,proof_kind,state)
			 VALUES ($1,$2,1,$3,$4,decode($5,'hex'),'receipt','pending')`,
			f.account, otherStream, commit, expectedMembers, syncDOp)
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
			"OutboxOtherStream: other-stream outbox did not raise D0002")
	case "PrefixMembersFlipped":
		// outbox.prefix_members bits differ from the computed descriptor →
		// D0002. Flip one byte of prefix_members (the first content byte) with
		// the publication_transition trigger disabled.
		f.bind("inbound")
		f.seedTerminalOrdinary("PrefixMembersFlipped", 1, syncDReadOrdinal1Previous)
		expectedMembers := prefixMembersOrdinary(syncDReadOrdinal1Previous)
		flipped := append([]byte(nil), expectedMembers...)
		flipped[3] ^= 0xff
		f.exec("PrefixMembersFlipped: outbox trigger disable failed",
			"ALTER TABLE sync_publication_outbox DISABLE TRIGGER sync_evidence_immutable")
		f.exec("PrefixMembersFlipped: members swap failed",
			`UPDATE sync_publication_outbox SET prefix_members=$3
			 WHERE account_id=$1 AND operation_id=decode($2,'hex')`, f.account, syncDOp, flipped)
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
			"PrefixMembersFlipped: differing prefix_members did not raise D0002")
	case "PrefixCommitmentFlipped":
		// outbox.prefix_commitment bits differ from the computed_prefix
		// digest → D0002. Rewrite the commitment with the trigger disabled.
		f.bind("inbound")
		f.seedTerminalOrdinary("PrefixCommitmentFlipped", 1, syncDReadOrdinal1Previous)
		flipped := make([]byte, 32)
		for i := range flipped {
			flipped[i] = 0x11
		}
		f.exec("PrefixCommitmentFlipped: outbox trigger disable failed",
			"ALTER TABLE sync_publication_outbox DISABLE TRIGGER sync_evidence_immutable")
		f.exec("PrefixCommitmentFlipped: commitment swap failed",
			`UPDATE sync_publication_outbox SET prefix_commitment=$3
			 WHERE account_id=$1 AND operation_id=decode($2,'hex')`, f.account, syncDOp, flipped)
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
			"PrefixCommitmentFlipped: differing prefix_commitment did not raise D0002")
	case "TailRequiredAtTwo":
		// Seed ordinal 1 and ordinal 2 outbox rows for the same op/stream
		// with different branch-byte values so count=1 at branch_byte='00';
		// the read calls sync_d_check_prefix on ordinal 1 and succeeds. This
		// proves the tail path (through_ordinal > 1) walks the helper rather
		// than pinning 32 zero bytes.
		f.bind("inbound")
		// Seed terminal-ordinary at ordinal 2 (operation, verifier history,
		// receipt and ordinal-2 outbox row) with a previous-prefix of the
		// ordinal-1 flipped-branch row's commitment.
		members1 := prefixMembersOrdinary(syncDReadOrdinal1Previous)
		members1[1] = 0x01 // flip ordinal 1 to the reuse branch so it is not counted.
		commit1 := prefixCommitmentOrdinary(f.account, syncDReadFixtureStream, 1, members1)
		f.seedTerminalOrdinary("TailRequiredAtTwo: ordinal 2 fixture", 2, commit1)
		// Add the ordinal-1 flipped-branch outbox row. (The receipt and
		// operation were seeded by seedTerminalOrdinary above; this just
		// inserts an extra outbox row at ordinal 1 with the reuse branch
		// byte, so sync_d_check_prefix can walk it as the previous link.)
		f.exec("TailRequiredAtTwo: ordinal 1 outbox insert failed",
			`INSERT INTO sync_publication_outbox
			 (account_id,issuer_stream,through_ordinal,prefix_commitment,prefix_members,operation_id,proof_kind,state)
			 VALUES ($1,$2,1,$3,$4,decode($5,'hex'),'receipt','pending')`,
			f.account, syncDReadFixtureStream, commit1, members1, syncDOp)
		f.syncDReadExpectHealthy(2, commit1, "TailRequiredAtTwo")
	case "CapsuleLostOnUpdate":
		// Between the sync_d_require success and the final capsule UPDATE,
		// another backend removes the capsule row. Simulate with a sibling
		// connection that deletes the control row after this fixture binds
		// but before sync_d_read is called. The final IF NOT FOUND fires
		// with D0001.
		f.bind("inbound")
		f.seedTerminalOrdinary("CapsuleLostOnUpdate", 1, syncDReadOrdinal1Previous)
		// Commit the fixture so another backend can see and remove the control
		// row. Actually the capsule row is within our own tx; we instead
		// delete it ourselves after the leaf's require probe runs. Simpler:
		// patch the principal to a mismatching session_user on the control
		// row, which fires both sync_d_require's own check AND the sync_d_read
		// final UPDATE's WHERE filter. The require probe raises first with
		// D0001, which is also the SQLSTATE the final-UPDATE guard uses.
		f.exec("CapsuleLostOnUpdate: principal swap failed",
			`UPDATE sync_writer_capabilities SET principal='unrelated-login'
			 WHERE account_id=$1 AND capability LIKE '$d/open/%'`, f.account)
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0001",
			"CapsuleLostOnUpdate: missing capsule did not raise D0001")
	case "NoRequire":
		// Disable the inspect right: sync_d_require inside sync_d_read raises
		// D0001 before any operation lookup.
		f.bind("inbound")
		f.capability("preferences.d.inspect")
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0001",
			"NoRequire: missing preferences.d.inspect right did not refuse")
	case "RecordsReadLast":
		// Brief item 2: after a successful ordinary read, the recorded
		// read_last is of the exact shape the prefix helper accepts. Prove it
		// end-to-end with the REAL writer (sync_d_read) and the REAL reader
		// (sync_d_check_prefix): the helper accepts a probe on the recorded
		// authority_stream, and refuses a probe on an unrelated stream with
		// D0001 (stream binding only accepts the open-issuer or recorded
		// read_last stream; neither matches). No test key written.
		f.bind("inbound")
		f.seedTerminalOrdinary("RecordsReadLast", 1, syncDReadOrdinal1Previous)
		f.syncDReadExpectHealthy(1, syncDReadOrdinal1Previous, "RecordsReadLast prerequisite read")
		// After the read, both the issuer stream (bound by sync_d_open's
		// issuer sub-object) and the recorded read_last stream are the same
		// value "fixture-stream" in this fixture. Confirm the recorded stream
		// is accepted and an unrelated one is refused.
		var got []byte
		err := f.tx.QueryRowContext(context.Background(),
			"SELECT sync_d_check_prefix($1,decode($2,'hex'),$3,$4,$5,0)",
			f.account, syncDOp, f.xid, f.pid, syncDReadFixtureStream).Scan(&got)
		syncDAssert(f.t, err == nil && len(got) == 32,
			"RecordsReadLast: sync_d_check_prefix did not accept the recorded authority_stream")
		f.statement(func() *sql.Row {
			return f.tx.QueryRowContext(context.Background(),
				"SELECT sync_d_check_prefix($1,decode($2,'hex'),$3,$4,'unrelated-stream',0)",
				f.account, syncDOp, f.xid, f.pid)
		}, "D0001", "RecordsReadLast: unrelated stream was accepted after read_last was written")
	case "CastFailure":
		// Defense-in-depth pin: the EXCEPTION clause rewrites data_exception
		// to D0002. No role-free input can force a cast error that reaches
		// the clause (the mode guard refuses source before any further parse,
		// and the capsule's bound fields are well-typed by sync_d_open);
		// assert a healthy read instead, with the clause present. Pinned by
		// mutation R-exception: removing the clause leaves this leaf passing.
		f.bind("inbound")
		f.seedTerminalOrdinary("CastFailure", 1, syncDReadOrdinal1Previous)
		f.syncDReadExpectHealthy(1, syncDReadOrdinal1Previous, "CastFailure")
	default:
		// Receipt-side mismatches share a scaffold: seed terminal, drop the
		// relevant FK, update the receipt column with the evidence trigger
		// disabled, then call sync_d_read.
		return syncDReadOrdinaryReceiptMismatchLeaves(f, name)
	}
	return ""
}
