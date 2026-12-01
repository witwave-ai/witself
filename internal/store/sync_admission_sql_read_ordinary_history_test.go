package store

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"strings"
)

// syncDReadHistoricalStream is the receipt's authority_stream used by the
// A66 historical-read tests; different from the fixture's open-issuer stream
// `syncDReadFixtureStream` ("fixture-stream") so sync_d_check_prefix's own
// stream guard refuses the first read UNLESS read_last was recorded first.
const syncDReadHistoricalStream = "fixture-history-stream"

// syncDReadOrdinaryHistoryPaths registers the A66 leaves under the Read
// parent; matched by the parent's visited-set assertion. Every short name
// appears in syncDReadOrdinaryHistoryNames below.
const syncDReadOrdinaryHistoryPaths = `
TestSyncDAdmissionSQL/Read/OrdinaryHistory/HistoricalOrdinal1
TestSyncDAdmissionSQL/Read/OrdinaryHistory/HistoricalOrdinal2
TestSyncDAdmissionSQL/Read/OrdinaryHistory/HistoricalOrdinal3
TestSyncDAdmissionSQL/Read/OrdinaryHistory/RefusedLeavesNoReadLast
TestSyncDAdmissionSQL/Read/OrdinaryHistory/CorrectChainBeforeIt`

const syncDReadOrdinaryHistoryNames = `HistoricalOrdinal1 HistoricalOrdinal2 HistoricalOrdinal3 RefusedLeavesNoReadLast CorrectChainBeforeIt`

// prefixMembersFor builds the 114-byte prefix_members for an outbox row at a
// given coordinate: previous is the previous-prefix bytes, op is the 16-byte
// operation_id, digest is the 32-byte member identifier (receipt
// input_commitment or refusal conflicting_commitment), body and sig are the
// raw bytes of the stored canonical body and signed bytes respectively.
func prefixMembersFor(previous, op, digest, body, sig []byte, reuse bool) []byte {
	var branch byte
	if reuse {
		branch = 1
	}
	wireEnvelope := append([]byte(`{"body":`), body...)
	wireEnvelope = append(wireEnvelope, []byte(`,"signature":"`)...)
	wireEnvelope = append(wireEnvelope, encodeBase64URL(sig)...)
	wireEnvelope = append(wireEnvelope, []byte(`"}`)...)
	wh := sha256.Sum256(wireEnvelope)
	out := []byte{1, branch}
	out = append(out, previous...)
	out = append(out, op...)
	out = append(out, digest...)
	out = append(out, wh[:]...)
	return out
}

// prefixCommitFor computes the 32-byte prefix_commitment that a healthy row
// has at (account, stream, ordinal, members), matching the SQL's
// `pg_catalog.sha256(domain || len(account) || account || len(stream) ||
// stream || int8send(ordinal) || members)` formula.
func prefixCommitFor(account, stream string, ordinal int64, members []byte) []byte {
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

// seedHistoricalChain seeds a receipt+outbox chain on a historical stream up
// to ordinalCount, with the receipt for syncDOp at the terminal ordinal and
// a placeholder receipt for a prior op at every earlier ordinal; the outbox
// FK is dropped so a prior row without a matching receipt is permitted. Each
// ordinal's prefix_commitment is computed to chain correctly, so a call to
// sync_d_read at the terminal ordinal walks every link successfully.
func (f syncDBindingFixture) seedHistoricalChain(failure string, ordinalCount int64) []byte {
	f.t.Helper()
	// Verifier history on the historical stream; the FK from sync_receipts
	// needs this row.
	f.exec(failure+": verifier history seed failed",
		`INSERT INTO sync_verifier_history(account_id,issuer_id,authority_stream,signing_key_id,public_key,valid_from)
		 VALUES ($1,'fixture-issuer',$2,'fixture-key',decode(repeat('55',32),'hex'),'2026-01-01')`,
		f.account, syncDReadHistoricalStream)
	// Operation + receipt for syncDOp at the terminal ordinal; receipt
	// points at the historical stream.
	f.operation(failure+": terminal operation seed failed", syncDOp, "terminal", 9)
	f.exec(failure+": receipt seed failed", `INSERT INTO sync_receipts
		(account_id,operation_id,original_lifecycle_epoch,original_restore_marker,
		 original_capture_epoch,original_installation,original_replica,original_write_lineage,original_sequence,
		 issuer_id,issuer_lifecycle_epoch,issuer_restore_marker,authority_stream,issuer_authority_epoch,
		 acceptance_ordinal,comparison_key_id,input_commitment,status,reason,causal_result,signing_key_id,
		 canonical_body,signed_bytes,settled_at,retain_until)
		 VALUES ($1,decode($2,'hex'),0,decode($3,'hex'),1,'installation','replica','lineage',9,
			'fixture-issuer',0,decode($3,'hex'),$4,'{"epoch":"0","scope":"account"}',$5,
			'fixture-comparison',decode(repeat('cc',32),'hex'),'accepted','applied',decode('00','hex'),
			'fixture-key',decode('99','hex'),decode(repeat('aa',64),'hex'),
			$6::timestamptz,$6::timestamptz+interval '37 days')`,
		f.account, syncDOp, syncDMarker, syncDReadHistoricalStream, ordinalCount, syncDStoredTime)
	f.exec(failure+": receipt_ref FK validation failed",
		"SET CONSTRAINTS sync_operation_receipt_ref IMMEDIATE")
	// Drop the outbox->receipts FK so prior-ordinal outbox rows for a
	// placeholder operation don't need their own receipt rows; evidence
	// trigger stays as is (INSERT is permitted).
	f.exec(failure+": outbox FK drop failed",
		"ALTER TABLE sync_publication_outbox DROP CONSTRAINT sync_publication_outbox_account_id_operation_id_fkey")
	opBytes, err := hex.DecodeString(syncDOp)
	syncDAssert(f.t, err == nil, f.text(failure+": op decode failed"))
	// Build the chain from ordinal 1 through ordinalCount. Earlier ordinals
	// carry a placeholder operation (syncDPeerOp) but same body/sig/digest
	// so prefixMembersFor yields a deterministic chain; the real receipt
	// above is at the terminal ordinal and uses syncDOp.
	digest := make([]byte, 32)
	for i := range digest {
		digest[i] = 0xcc
	}
	body := []byte{0x99}
	sig := make([]byte, 64)
	for i := range sig {
		sig[i] = 0xaa
	}
	previous := make([]byte, 32)
	priorOp, err := hex.DecodeString(syncDPeerOp)
	syncDAssert(f.t, err == nil, f.text(failure+": peer op decode failed"))
	var terminalCommit []byte
	for n := int64(1); n <= ordinalCount; n++ {
		useOp := priorOp
		useOperationHex := syncDPeerOp
		if n == ordinalCount {
			useOp = opBytes
			useOperationHex = syncDOp
		}
		members := prefixMembersFor(previous, useOp, digest, body, sig, false)
		commit := prefixCommitFor(f.account, syncDReadHistoricalStream, n, members)
		f.exec(failure+": outbox insert failed at ordinal",
			`INSERT INTO sync_publication_outbox
			 (account_id,issuer_stream,through_ordinal,prefix_commitment,prefix_members,operation_id,proof_kind,state)
			 VALUES ($1,$2,$3,$4,$5,decode($6,'hex'),'receipt','pending')`,
			f.account, syncDReadHistoricalStream, n, commit, members, useOperationHex)
		previous = commit
		if n == ordinalCount {
			terminalCommit = commit
		}
	}
	return terminalCommit
}

// syncDReadOrdinaryHistoryLeaves drives the A66 historical-stream leaves. A
// receipt whose authority_stream is NOT the open issuer's is read for the
// first time at an ordinal >= 1; before this fix sync_d_read's call into
// sync_d_check_prefix would refuse D0001 at the helper's stream guard
// because read_last was not yet recorded. With A66's move (record read_last
// as soon as the routine has the receipt, the verifier pin and the outbox
// member; walk the chain only after), the first historical read succeeds.
func syncDReadOrdinaryHistoryLeaves(f syncDBindingFixture, name string) string {
	switch name {
	case "HistoricalOrdinal1":
		f.bind("inbound")
		f.seedHistoricalChain("HistoricalOrdinal1", 1)
		// At ordinal 1, sync_d_check_prefix is called with at_ordinal=0
		// (outbox.through_ordinal - 1 = 0); its stream guard runs first
		// and must accept the historical stream through the just-recorded
		// read_last.
		var found bool
		var opKey string
		var opInput, body, signature []byte
		var history []byte
		var gotOrdinal int64
		var settledAt, retainUntil interface{}
		var prefixMembers, prefixCommitment []byte
		var status, reason string
		var resultCommitment, causalResult []byte
		err := f.syncDReadCall(nil).Scan(&found, &opKey, &opInput, &body, &signature, &history,
			&gotOrdinal, &settledAt, &retainUntil, &prefixMembers, &prefixCommitment,
			&status, &reason, &resultCommitment, &causalResult)
		syncDAssert(f.t, err == nil, "HistoricalOrdinal1: sync_d_read returned an error")
		syncDAssert(f.t, found && gotOrdinal == 1,
			"HistoricalOrdinal1: historical read at ordinal 1 did not succeed")
		// Confirm read_last recorded the historical stream.
		var manifest string
		err = f.tx.QueryRowContext(context.Background(),
			`SELECT manifest_version FROM sync_writer_capabilities
			 WHERE account_id=$1 AND principal=session_user AND NOT enabled
			   AND capability LIKE '$d/open/%'`, f.account).Scan(&manifest)
		syncDAssert(f.t, err == nil, "HistoricalOrdinal1: capsule manifest read failed")
		syncDAssert(f.t, strings.Contains(manifest, `"authority_stream": "`+syncDReadHistoricalStream+`"`),
			"HistoricalOrdinal1: read_last did not record the historical stream")
		// The whole recorded value, as a literal: every key an ordinary read
		// writes, with this fixture's values (owner's addition; it is what
		// tells the ordinary branch's record from any other).
		var exact bool
		err = f.tx.QueryRowContext(context.Background(),
			`SELECT (manifest_version::jsonb -> 'read_last') = $2::jsonb FROM sync_writer_capabilities
			 WHERE account_id=$1 AND principal=session_user AND NOT enabled
			   AND capability LIKE '$d/open/%'`, f.account,
			`{"branch":"ordinary","issuer_id":"fixture-issuer","authority_stream":"fixture-history-stream",`+
				`"signing_key_id":"fixture-key","issuer_lifecycle_epoch":"0",`+
				`"issuer_restore_marker":"22222222222222222222222222222222",`+
				`"issuer_authority_epoch":{"epoch":"0","scope":"account"},`+
				`"comparison_key_id":"fixture-comparison","ordinal":"1"}`).Scan(&exact)
		syncDAssert(f.t, err == nil, "HistoricalOrdinal1: recorded read_last comparison failed")
		syncDAssert(f.t, exact, "HistoricalOrdinal1: read_last is not exactly what an ordinary read of this receipt records")
	case "HistoricalOrdinal2":
		f.bind("inbound")
		f.seedHistoricalChain("HistoricalOrdinal2", 2)
		var found bool
		var dummy1 string
		var dummy2, dummy3, dummy4 []byte
		var history []byte
		var gotOrdinal int64
		var dummy5, dummy6 interface{}
		var prefixMembers, prefixCommitment []byte
		var dummy7, dummy8 string
		var dummy9, dummy10 []byte
		err := f.syncDReadCall(nil).Scan(&found, &dummy1, &dummy2, &dummy3, &dummy4, &history,
			&gotOrdinal, &dummy5, &dummy6, &prefixMembers, &prefixCommitment,
			&dummy7, &dummy8, &dummy9, &dummy10)
		syncDAssert(f.t, err == nil, "HistoricalOrdinal2: sync_d_read returned an error")
		syncDAssert(f.t, found && gotOrdinal == 2,
			"HistoricalOrdinal2: historical read at ordinal 2 did not succeed")
	case "HistoricalOrdinal3":
		f.bind("inbound")
		f.seedHistoricalChain("HistoricalOrdinal3", 3)
		var found bool
		var dummy1 string
		var dummy2, dummy3, dummy4 []byte
		var history []byte
		var gotOrdinal int64
		var dummy5, dummy6 interface{}
		var prefixMembers, prefixCommitment []byte
		var dummy7, dummy8 string
		var dummy9, dummy10 []byte
		err := f.syncDReadCall(nil).Scan(&found, &dummy1, &dummy2, &dummy3, &dummy4, &history,
			&gotOrdinal, &dummy5, &dummy6, &prefixMembers, &prefixCommitment,
			&dummy7, &dummy8, &dummy9, &dummy10)
		syncDAssert(f.t, err == nil, "HistoricalOrdinal3: sync_d_read returned an error")
		syncDAssert(f.t, found && gotOrdinal == 3,
			"HistoricalOrdinal3: historical read at ordinal 3 did not succeed")
	case "RefusedLeavesNoReadLast":
		// A66 soundness: a refusal after the record aborts the statement, so
		// the recorded locator never outlives a read that failed. The flow:
		// seed a historical chain whose terminal row has a FLIPPED
		// prefix_commitment, take a SAVEPOINT, call sync_d_read (refused
		// D0002 at the descriptor/commitment comparison), roll back to the
		// SAVEPOINT, confirm the capsule has no `read_last` key.
		f.bind("inbound")
		f.seedHistoricalChain("RefusedLeavesNoReadLast", 1)
		// Flip the terminal prefix_commitment with the publication trigger
		// disabled so the pre-seed chain is complete but the final check
		// will refuse.
		f.exec("RefusedLeavesNoReadLast: outbox trigger disable failed",
			"ALTER TABLE sync_publication_outbox DISABLE TRIGGER sync_evidence_immutable")
		flipped := make([]byte, 32)
		for i := range flipped {
			flipped[i] = 0x55
		}
		f.exec("RefusedLeavesNoReadLast: commitment flip failed",
			`UPDATE sync_publication_outbox SET prefix_commitment=$3
			 WHERE account_id=$1 AND issuer_stream=$2 AND through_ordinal=1`,
			f.account, syncDReadHistoricalStream, flipped)
		f.exec("RefusedLeavesNoReadLast: savepoint failed", "SAVEPOINT sync_d_read_probe")
		var scrap bool
		err := f.syncDReadCall(nil).Scan(&scrap, new(string), new([]byte), new([]byte), new([]byte),
			new([]byte), new(int64), new(interface{}), new(interface{}), new([]byte), new([]byte),
			new(string), new(string), new([]byte), new([]byte))
		syncDAssert(f.t, syncTestSQLState(err) == "D0002",
			"RefusedLeavesNoReadLast: flipped descriptor did not refuse D0002")
		f.exec("RefusedLeavesNoReadLast: savepoint rollback failed",
			"ROLLBACK TO SAVEPOINT sync_d_read_probe")
		var hasReadLast bool
		err = f.tx.QueryRowContext(context.Background(),
			`SELECT (manifest_version::jsonb) ? 'read_last' FROM sync_writer_capabilities
			 WHERE account_id=$1 AND principal=session_user AND NOT enabled
			   AND capability LIKE '$d/open/%'`, f.account).Scan(&hasReadLast)
		syncDAssert(f.t, err == nil, "RefusedLeavesNoReadLast: capsule read_last lookup failed")
		syncDAssert(f.t, !hasReadLast,
			"RefusedLeavesNoReadLast: refused read left a read_last key in the binding")
		f.exec("RefusedLeavesNoReadLast: savepoint release failed",
			"RELEASE SAVEPOINT sync_d_read_probe")
	case "CorrectChainBeforeIt":
		// A66 proof: with a correct chain of 2 outbox rows before the
		// terminal (ordinal 3) ordinary read on the historical stream,
		// sync_d_check_prefix walks ordinals 1 and 2 using the recorded
		// read_last.authority_stream and the chain validates fully.
		f.bind("inbound")
		f.seedHistoricalChain("CorrectChainBeforeIt", 3)
		var found bool
		var dummy1 string
		var dummy2, dummy3, dummy4 []byte
		var history []byte
		var gotOrdinal int64
		var dummy5, dummy6 interface{}
		var prefixMembers, prefixCommitment []byte
		var dummy7, dummy8 string
		var dummy9, dummy10 []byte
		err := f.syncDReadCall(nil).Scan(&found, &dummy1, &dummy2, &dummy3, &dummy4, &history,
			&gotOrdinal, &dummy5, &dummy6, &prefixMembers, &prefixCommitment,
			&dummy7, &dummy8, &dummy9, &dummy10)
		syncDAssert(f.t, err == nil && found && gotOrdinal == 3,
			"CorrectChainBeforeIt: correct chain did not validate to the terminal ordinal")
	}
	return ""
}
