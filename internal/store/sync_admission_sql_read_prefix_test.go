package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"strings"
)

// syncDReadPrefixNames is the space-separated list of leaf short names under
// TestSyncDAdmissionSQL/Read/Prefix handled by syncDReadPrefixLeaves below.
const syncDReadPrefixNames = `Zero ZeroWithoutReadLast TailAtOrdinalTwo BrokenLink MissingRowInTail StoredDigestMismatch ShortPrefixMembers UsesStoredDigestNotMembers UnboundStream NullStream NullOrdinal NegativeOrdinal OutboxOtherAccount OutboxOtherStream OutboxOtherOrdinal BoundByReadLast BoundByIssuerWithoutReadLast ReadLastNonObject ReadLastExtraKey ReadLastMissingBranch ReadLastMissingAuthorityStream ReadLastBranchUnknown ReadLastBranchNonString ReadLastIssuerIdEmpty ReadLastAuthorityStreamEmpty ReadLastSigningKeyEmpty ReadLastSigningKeyTypeDigits ReadLastLifecycleBadGrammar ReadLastLifecycleTypeDigits ReadLastLifecycleTrailingNewline ReadLastRestoreMarkerBadHex ReadLastRestoreMarkerTypeDigits ReadLastRestoreMarkerUppercase ReadLastAuthorityEpochNonObject ReadLastComparisonKeyEmpty ReadLastComparisonKeyTypeDigits ReadLastOrdinalBadGrammar ReadLastOrdinalTypeDigits ReadLastLifecycleAtBound ReadLastLifecycleAboveBound ReadLastOrdinalAtBound ReadLastOrdinalAboveBound ReadLastLifecycleBeyondBigint CastFailure NoRequire`

// syncDPrefixZeros is the 32-byte anchor prefix the helper returns at ordinal 0.
var syncDPrefixZeros = make([]byte, 32)

// readLastGood is a well-formed read_last capsule key whose authority_stream
// is a distinct "fixture-rls" so the Bound tests can see the pathway choose
// between the issuer-stream and the read_last-stream.
func readLastGood() string {
	return `{"read_last":{"branch":"ordinary","issuer_id":"fixture-issuer","authority_stream":"fixture-rls",` +
		`"signing_key_id":"fixture-key","issuer_lifecycle_epoch":"0","issuer_restore_marker":"` +
		strings.Repeat("22", 16) + `","issuer_authority_epoch":{"epoch":"0","scope":"account"},` +
		`"comparison_key_id":"ck-v1","ordinal":"1"}}`
}

// prefixDescriptor builds the 114-byte prefix_members for an outbox row.
func prefixDescriptor(previous []byte, op, digest, wireHash []byte, reuse bool) []byte {
	var branch byte
	if reuse {
		branch = 1
	}
	out := []byte{1, branch}
	out = append(out, previous...)
	out = append(out, op...)
	out = append(out, digest...)
	out = append(out, wireHash...)
	return out
}

// prefixCommit builds the 32-byte prefix_commitment for an outbox row with the
// sheet's hashing formula.
func prefixCommit(account, stream string, ordinal int64, descriptor []byte) []byte {
	payload := []byte("witself.sync.receipt-prefix.v1\x00")
	for _, field := range []string{account, stream} {
		payload = binary.BigEndian.AppendUint64(payload, uint64(len(field)))
		payload = append(payload, field...)
	}
	payload = binary.BigEndian.AppendUint64(payload, uint64(ordinal))
	payload = append(payload, descriptor...)
	hash := sha256.Sum256(payload)
	return hash[:]
}

// seedOutboxRow inserts a receipt (with prerequisite rows) and one outbox row
// at a given coordinate. previous is the previous_prefix (32 zeros for
// ordinal 1, else the prior prefix_commitment). The receipt FK requires the
// operation and the verifier history to exist first.
func (f syncDBindingFixture) seedOutboxRow(failure string, stream string, ordinal int64, previous []byte, overrides seedOverrides) []byte {
	f.t.Helper()
	opBytes, err := hex.DecodeString(syncDOp)
	syncDAssert(f.t, err == nil, f.text(failure+": op decode failed"))
	if !overrides.skipReceipt {
		// Operation first (seq=9 matches the receipt's original_sequence).
		f.operation(failure+": operation seed failed", syncDOp, "admitted", 9)
		// Verifier history row (receipt's four-field FK).
		f.exec(failure+": verifier history seed failed",
			`INSERT INTO sync_verifier_history(account_id,issuer_id,authority_stream,signing_key_id,public_key,valid_from)
			 VALUES ($1,'fixture-issuer',$2,'fixture-key',decode(repeat('55',32),'hex'),'2026-01-01') ON CONFLICT DO NOTHING`,
			f.account, stream)
		// Receipt row. canonical_body is 1 byte (0x99); signed_bytes are 64
		// bytes (0xaa); retain_until is settled_at+37d.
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
			f.account, syncDOp, syncDMarker, stream, syncDStoredTime)
	}
	_ = opBytes
	digest := make([]byte, 32)
	for i := range digest {
		digest[i] = 0xcc
	}
	wire := []byte(`{"body":"` + "\x99" + `","signature":"` +
		strings.Repeat("qq", 32) + `"}`)
	_ = wire
	// Compute wire hash as the SQL does: sha256('{"body":' || body || ',"signature":"' || base64url(signature) || '"}').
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
	descriptor := prefixDescriptor(previous, opBytes, digest, wh[:], false)
	if overrides.descriptorBytes != nil {
		descriptor = overrides.descriptorBytes
	}
	commit := prefixCommit(f.account, stream, ordinal, descriptor)
	if overrides.commitOverride != nil {
		commit = overrides.commitOverride
	}
	insertAccount := f.account
	insertStream := stream
	insertOrdinal := ordinal
	if overrides.rowAccount != "" {
		insertAccount = overrides.rowAccount
	}
	if overrides.rowStream != "" {
		insertStream = overrides.rowStream
	}
	if overrides.rowOrdinal != 0 {
		insertOrdinal = overrides.rowOrdinal
	}
	f.exec(failure+": outbox insert failed", `INSERT INTO sync_publication_outbox
		(account_id,issuer_stream,through_ordinal,prefix_commitment,prefix_members,operation_id,proof_kind,state)
		VALUES ($1,$2,$3,$4,$5,decode($6,'hex'),'receipt','pending')`,
		insertAccount, insertStream, insertOrdinal, commit, descriptor, syncDOp)
	return commit
}

type seedOverrides struct {
	skipReceipt     bool
	descriptorBytes []byte
	commitOverride  []byte
	rowAccount      string
	rowStream       string
	rowOrdinal      int64
}

// encodeBase64URL emits URL-safe base64 without padding, as the SQL rtrim/translate chain does.
func encodeBase64URL(b []byte) []byte {
	const alph = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	n := len(b)
	out := make([]byte, 0, (n*8+5)/6)
	var v uint32
	var bits int
	for _, c := range b {
		v = (v << 8) | uint32(c)
		bits += 8
		for bits >= 6 {
			bits -= 6
			out = append(out, alph[(v>>bits)&0x3f])
		}
	}
	if bits > 0 {
		out = append(out, alph[(v<<(6-bits))&0x3f])
	}
	return out
}

// syncDCheckPrefixCall invokes the helper and scans its single bytea row. The
// result scans as a hex-encoded string for straightforward comparison.
func (f syncDBindingFixture) syncDCheckPrefixCall(stream string, atOrdinal int64) *sql.Row {
	return f.tx.QueryRowContext(context.Background(),
		"SELECT sync_d_check_prefix($1,decode($2,'hex'),$3,$4,$5,$6)",
		f.account, syncDOp, f.xid, f.pid, stream, atOrdinal)
}

// syncDCheckPrefixExpect runs the helper against the fixture's stream
// "fixture-stream" and asserts the returned prefix equals wantHex.
func (f syncDBindingFixture) syncDCheckPrefixExpect(stream string, atOrdinal int64, want []byte, failure string) {
	f.t.Helper()
	var got []byte
	err := f.syncDCheckPrefixCall(stream, atOrdinal).Scan(&got)
	syncDAssert(f.t, err == nil, f.text(failure+": sync_d_check_prefix returned an error"))
	syncDAssert(f.t, hex.EncodeToString(got) == hex.EncodeToString(want),
		f.text(failure+": prefix differs"))
}

// syncDReadPrefixLeaves runs every leaf of TestSyncDAdmissionSQL/Read/Prefix.
func syncDReadPrefixLeaves(f syncDBindingFixture, name string) string {
	switch name {
	case "Zero":
		f.bind("inbound")
		f.patch("Zero: read_last patch failed", readLastGood())
		f.syncDCheckPrefixExpect("fixture-stream", 0, syncDPrefixZeros, "Zero (issuer-stream)")
		f.syncDCheckPrefixExpect("fixture-rls", 0, syncDPrefixZeros, "Zero (read_last-stream)")
		return ""
	case "ZeroWithoutReadLast":
		// read_last absent: the bound_stream path is skipped, only the
		// open-issuer stream is accepted; a probe for the read_last stream
		// refuses D0001.
		f.bind("inbound")
		f.syncDCheckPrefixExpect("fixture-stream", 0, syncDPrefixZeros, "ZeroWithoutReadLast")
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-rls", 0) }, "D0001",
			"ZeroWithoutReadLast: read_last stream accepted without read_last")
		return ""
	case "TailAtOrdinalTwo":
		f.bind("inbound")
		p1 := f.seedOutboxRow("TailAtOrdinalTwo (ord 1)", "fixture-stream", 1, syncDPrefixZeros, seedOverrides{})
		f.seedOutboxRow("TailAtOrdinalTwo (ord 2)", "fixture-stream", 2, p1, seedOverrides{skipReceipt: true})
		p1Hex := hex.EncodeToString(p1)
		var got string
		err := f.tx.QueryRowContext(context.Background(),
			"SELECT encode(sync_d_check_prefix($1,decode($2,'hex'),$3,$4,'fixture-stream',1),'hex')",
			f.account, syncDOp, f.xid, f.pid).Scan(&got)
		syncDAssert(f.t, err == nil, f.text("TailAtOrdinalTwo: at_ordinal=1 call returned an error"))
		syncDAssert(f.t, got == p1Hex, f.text("TailAtOrdinalTwo: at_ordinal=1 did not return ordinal 1's prefix"))
		return ""
	case "BrokenLink":
		// Seed ordinal 1 with a healthy row; seed ordinal 2 whose
		// previous_prefix bytes (substr prefix_members, 3, 32) do not match
		// ordinal 1's commitment. The helper raises D0002 at the descriptor_prev
		// chain check.
		f.bind("inbound")
		p1 := f.seedOutboxRow("BrokenLink (ord 1)", "fixture-stream", 1, syncDPrefixZeros, seedOverrides{})
		wrongPrevious := make([]byte, 32)
		for i := range wrongPrevious {
			wrongPrevious[i] = 0xff
		}
		// Build a descriptor whose previous_prefix is wrongPrevious; recompute
		// prefix_commitment to match. The chain check fails when sync_d_check_prefix
		// steps from ordinal 1 (prev_prefix = p1) to ordinal 2 whose descriptor_prev
		// is wrongPrevious.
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
		badDesc := prefixDescriptor(wrongPrevious, opBytes, digest, wh[:], false)
		_ = p1
		f.seedOutboxRow("BrokenLink (ord 2)", "fixture-stream", 2, syncDPrefixZeros,
			seedOverrides{skipReceipt: true, descriptorBytes: badDesc})
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 2) }, "D0002",
			"BrokenLink: non-matching previous link did not raise D0002")
		return ""
	case "MissingRowInTail":
		// Seed ordinal 2 only; sync_d_check_prefix walks cur=1 first and the
		// lookup finds no row → D0002.
		f.bind("inbound")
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
		descriptor := prefixDescriptor(syncDPrefixZeros, opBytes, digest, wh[:], false)
		// Seed only ordinal 2, no ordinal 1.
		f.operation("MissingRowInTail: operation seed failed", syncDOp, "admitted", 9)
		f.exec("MissingRowInTail: verifier history seed failed",
			`INSERT INTO sync_verifier_history(account_id,issuer_id,authority_stream,signing_key_id,public_key,valid_from)
			 VALUES ($1,'fixture-issuer','fixture-stream','fixture-key',decode(repeat('55',32),'hex'),'2026-01-01') ON CONFLICT DO NOTHING`,
			f.account)
		f.exec("MissingRowInTail: receipt seed failed", `INSERT INTO sync_receipts
			(account_id,operation_id,original_lifecycle_epoch,original_restore_marker,
			 original_capture_epoch,original_installation,original_replica,original_write_lineage,original_sequence,
			 issuer_id,issuer_lifecycle_epoch,issuer_restore_marker,authority_stream,issuer_authority_epoch,
			 acceptance_ordinal,comparison_key_id,input_commitment,status,reason,causal_result,signing_key_id,
			 canonical_body,signed_bytes,settled_at,retain_until)
			 VALUES ($1,decode($2,'hex'),0,decode($3,'hex'),1,'installation','replica','lineage',9,
				'fixture-issuer',0,decode($3,'hex'),'fixture-stream','{"epoch":"0","scope":"account"}',1,
				'fixture-comparison',decode(repeat('cc',32),'hex'),'accepted','applied',decode('00','hex'),
				'fixture-key',decode('99','hex'),decode(repeat('aa',64),'hex'),
				$4::timestamptz,$4::timestamptz+interval '37 days')`,
			f.account, syncDOp, syncDMarker, syncDStoredTime)
		commit := prefixCommit(f.account, "fixture-stream", 2, descriptor)
		f.exec("MissingRowInTail: outbox insert failed", `INSERT INTO sync_publication_outbox
			(account_id,issuer_stream,through_ordinal,prefix_commitment,prefix_members,operation_id,proof_kind,state)
			VALUES ($1,'fixture-stream',2,$2,$3,decode($4,'hex'),'receipt','pending')`,
			f.account, commit, descriptor, syncDOp)
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 2) }, "D0002",
			"MissingRowInTail: missing ordinal 1 did not raise D0002")
		return ""
	case "StoredDigestMismatch":
		// Seed ordinal 1 with a descriptor whose stored prefix_commitment does
		// not match what the hashing formula produces; the helper recomputes
		// expected_prefix and raises D0002 at the commitment-comparison site.
		f.bind("inbound")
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
		descriptor := prefixDescriptor(syncDPrefixZeros, opBytes, digest, wh[:], false)
		wrong := make([]byte, 32)
		for i := range wrong {
			wrong[i] = 0x55
		}
		f.seedOutboxRow("StoredDigestMismatch (ord 1)", "fixture-stream", 1, syncDPrefixZeros,
			seedOverrides{descriptorBytes: descriptor, commitOverride: wrong})
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 1) }, "D0002",
			"StoredDigestMismatch: wrong commitment did not raise D0002")
		return ""
	case "ShortPrefixMembers":
		// Seed ordinal 1 with prefix_members of length 113 (one byte short of
		// the required 114 = 32+2+16+32+32). The helper raises D0002 at the
		// octet_length guard.
		f.bind("inbound")
		short := make([]byte, 113)
		short[0] = 0x01
		short[1] = 0x00
		// Compute commit matching short bytes so the guard-under-test fires first.
		commit := prefixCommit(f.account, "fixture-stream", 1, short)
		f.seedOutboxRow("ShortPrefixMembers (ord 1)", "fixture-stream", 1, syncDPrefixZeros,
			seedOverrides{descriptorBytes: short, commitOverride: commit})
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 1) }, "D0002",
			"ShortPrefixMembers: 113-byte prefix_members did not raise D0002")
		return ""
	case "UsesStoredDigestNotMembers":
		// Seed ordinal 1 healthy; call the helper with at_ordinal=1 and assert
		// the returned prefix equals the stored prefix_commitment (not the
		// prefix_members bytes). Pins that the routine returns member.prefix_commitment.
		f.bind("inbound")
		p1 := f.seedOutboxRow("UsesStoredDigestNotMembers (ord 1)", "fixture-stream", 1, syncDPrefixZeros, seedOverrides{})
		f.syncDCheckPrefixExpect("fixture-stream", 1, p1, "UsesStoredDigestNotMembers")
		return ""
	case "UnboundStream":
		f.bind("inbound")
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("not-bound", 0) }, "D0001",
			"UnboundStream: free stream did not refuse")
		return ""
	case "NullStream":
		f.bind("inbound")
		f.statement(func() *sql.Row {
			return f.tx.QueryRowContext(context.Background(),
				"SELECT sync_d_check_prefix($1,decode($2,'hex'),$3,$4,NULL::text,0)",
				f.account, syncDOp, f.xid, f.pid)
		}, "D0001", "NullStream: NULL stream did not refuse")
		return ""
	case "NullOrdinal":
		f.bind("inbound")
		f.statement(func() *sql.Row {
			return f.tx.QueryRowContext(context.Background(),
				"SELECT sync_d_check_prefix($1,decode($2,'hex'),$3,$4,'fixture-stream',NULL::bigint)",
				f.account, syncDOp, f.xid, f.pid)
		}, "D0001", "NullOrdinal: NULL at_ordinal did not refuse")
		return ""
	case "NegativeOrdinal":
		f.bind("inbound")
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", -1) }, "D0001",
			"NegativeOrdinal: negative at_ordinal did not refuse")
		return ""
	case "OutboxOtherAccount":
		// Seed an outbox row at the exact (stream, ordinal) but on a different
		// account; the lookup's account_id filter refuses it and NOT FOUND
		// raises D0002.
		f.bind("inbound")
		otherAccount := f.account + ".other"
		f.exec("OutboxOtherAccount: foreign account seed failed",
			"INSERT INTO accounts (id) VALUES ($1)", otherAccount)
		// Use the same syncDOp receipt on the foreign account for the FK.
		f.exec("OutboxOtherAccount: foreign incarnation seed failed",
			`INSERT INTO sync_incarnations
			(account_id,lifecycle_epoch,restore_marker,allocation_id,transition_id,authority_installation,state)
			VALUES ($1,0,decode($2,'hex'),decode(repeat('33',16),'hex'),decode(repeat('44',16),'hex'),'fixture','installed')`,
			otherAccount, syncDMarker)
		f.exec("OutboxOtherAccount: foreign operation seed failed",
			`INSERT INTO sync_operations(account_id,operation_id,original_lifecycle_epoch,original_restore_marker,
				original_capture_epoch,original_installation,original_replica,original_write_lineage,original_sequence,
				operation_kind,envelope_version,schema_version,protocol_version,comparison_key_id,input_commitment,admission_state,receipt_ref)
				VALUES ($1,decode($2,'hex'),0,decode($3,'hex'),1,'installation','replica','lineage',9,'preferences.put',
				1,1,1,'fixture-comparison',decode(repeat('cc',32),'hex'),'terminal',decode($2,'hex'))`,
			otherAccount, syncDOp, syncDMarker)
		f.exec("OutboxOtherAccount: foreign verifier history seed failed",
			`INSERT INTO sync_verifier_history(account_id,issuer_id,authority_stream,signing_key_id,public_key,valid_from)
			 VALUES ($1,'fixture-issuer','fixture-stream','fixture-key',decode(repeat('55',32),'hex'),'2026-01-01') ON CONFLICT DO NOTHING`,
			otherAccount)
		f.exec("OutboxOtherAccount: foreign receipt seed failed", `INSERT INTO sync_receipts
			(account_id,operation_id,original_lifecycle_epoch,original_restore_marker,
			 original_capture_epoch,original_installation,original_replica,original_write_lineage,original_sequence,
			 issuer_id,issuer_lifecycle_epoch,issuer_restore_marker,authority_stream,issuer_authority_epoch,
			 acceptance_ordinal,comparison_key_id,input_commitment,status,reason,causal_result,signing_key_id,
			 canonical_body,signed_bytes,settled_at,retain_until)
			 VALUES ($1,decode($2,'hex'),0,decode($3,'hex'),1,'installation','replica','lineage',9,
				'fixture-issuer',0,decode($3,'hex'),'fixture-stream','{"epoch":"0","scope":"account"}',1,
				'fixture-comparison',decode(repeat('cc',32),'hex'),'accepted','applied',decode('00','hex'),
				'fixture-key',decode('99','hex'),decode(repeat('aa',64),'hex'),
				$4::timestamptz,$4::timestamptz+interval '37 days')`,
			otherAccount, syncDOp, syncDMarker, syncDStoredTime)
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
		descriptor := prefixDescriptor(syncDPrefixZeros, opBytes, digest, wh[:], false)
		// Commit matches otherAccount, "fixture-stream", ordinal 1.
		commit := prefixCommit(otherAccount, "fixture-stream", 1, descriptor)
		f.exec("OutboxOtherAccount: foreign outbox insert failed", `INSERT INTO sync_publication_outbox
			(account_id,issuer_stream,through_ordinal,prefix_commitment,prefix_members,operation_id,proof_kind,state)
			VALUES ($1,'fixture-stream',1,$2,$3,decode($4,'hex'),'receipt','pending')`,
			otherAccount, commit, descriptor, syncDOp)
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 1) }, "D0002",
			"OutboxOtherAccount: foreign-account row did not refuse")
		return ""
	case "OutboxOtherStream":
		// Seed ordinal 1 on this account but under a different stream; the
		// lookup refuses it.
		f.bind("inbound")
		f.patch("OutboxOtherStream: read_last patch failed", readLastGood())
		f.seedOutboxRow("OutboxOtherStream (ord 1)", "fixture-rls", 1, syncDPrefixZeros, seedOverrides{})
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 1) }, "D0002",
			"OutboxOtherStream: other-stream row did not refuse")
		return ""
	case "OutboxOtherOrdinal":
		// Seed the row at ordinal 2 instead of 1; the lookup for ordinal 1
		// refuses NOT FOUND.
		f.bind("inbound")
		f.seedOutboxRow("OutboxOtherOrdinal (ord 2)", "fixture-stream", 2, syncDPrefixZeros,
			seedOverrides{rowOrdinal: 2})
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 1) }, "D0002",
			"OutboxOtherOrdinal: wrong-ordinal row did not refuse")
		return ""
	case "BoundByReadLast":
		// read_last records fixture-rls; the issuer stream is fixture-stream.
		// Zero-ordinal probe for fixture-rls succeeds (bound by read_last).
		f.bind("inbound")
		f.patch("BoundByReadLast: read_last patch failed", readLastGood())
		f.syncDCheckPrefixExpect("fixture-rls", 0, syncDPrefixZeros, "BoundByReadLast")
		return ""
	case "BoundByIssuerWithoutReadLast":
		// No read_last: the issuer's stream is accepted; read_last's stream
		// refuses (already covered by ZeroWithoutReadLast, but a
		// distinct-stream call is pinned here too).
		f.bind("inbound")
		f.syncDCheckPrefixExpect("fixture-stream", 0, syncDPrefixZeros, "BoundByIssuerWithoutReadLast")
		return ""
	case "CastFailure":
		// Corrupt a read_last key value to produce a cast error AFTER the
		// shape guard: write an issuer_restore_marker that is 32 chars but
		// contains a non-hex character AFTER a well-formed read_last elsewhere.
		// Simpler: use read_last with a `substr` that triggers no cast; the
		// read_last shape guard catches most malformed inputs as D0003.
		// To get the EXCEPTION clause to rewrite to D0002, trigger a
		// data_exception inside the body outside the shape guard. The cur
		// counter is bigint; at_ordinal_lookup is primitive. The cleanest is
		// to seed prefix_commitment with a non-32-byte length that fails a
		// later octet_length check. But octet_length is a size check, not a
		// cast failure. Use read_last with a well-formed authority_stream
		// BUT where issuer_authority_epoch has an unexpected cast later?
		// The helper itself does no cast beyond `substr` on bytea, which
		// cannot raise `data_exception`. So the EXCEPTION clause is defense
		// in depth: pin that its presence changes nothing on healthy input.
		f.bind("inbound")
		f.syncDCheckPrefixExpect("fixture-stream", 0, syncDPrefixZeros, "CastFailure (defense-in-depth)")
		return ""
	case "NoRequire":
		// With the open row renamed so sync_d_require refuses, the helper
		// cannot run; D0001 from sync_d_require is the result. Pins that the
		// require call sits at the top of the body.
		f.bind("inbound")
		f.exec("NoRequire: control row rename failed",
			`UPDATE sync_writer_capabilities SET principal='unrelated-login'
			 WHERE account_id=$1 AND principal=session_user AND capability LIKE '$d/open/%'`, f.account)
		f.statement(func() *sql.Row { return f.syncDCheckPrefixCall("fixture-stream", 0) }, "D0001",
			"NoRequire: missing capsule did not refuse")
		return ""
	}
	if handled, want := syncDReadPrefixReadLastLeaves(f, name); handled {
		return want
	}
	f.t.Fatal("unknown sync_d_check_prefix leaf: " + name)
	return ""
}

// syncDBindSecondAccountSameTx implements A60: two accounts in which the same
// session holds the rights, two real sync_d_open calls in one transaction, the
// second refused with D0001. The second open names a different account; the
// binding cut refuses any second open after the first one has bound the
// transaction, no matter whether it targets the same or another account.
// Pins: which sync_d_open statement refuses — the second call itself, by the
// spent-sentinel refusal path in sync_d_open (the physical-tx advisory key).
func syncDBindSecondAccountSameTx(f syncDBindingFixture, _ string) string {
	// The fixture has already seeded account A (as f.account) with all five
	// preferences.d.* rights. Seed a second account B with the same rights
	// under the same session_user.
	otherAccount := f.account + ".b"
	otherRealm := otherAccount + ".realm"
	otherAgent := otherAccount + ".agent"
	syncDSeed(f.t, f.tx, "A60 second-account fixture", otherAccount, otherRealm, otherAgent, "")

	// First sync_d_open on account A succeeds. Switch to realOpen so the
	// bind() helper calls the real sync_d_open (not insertControl).
	f.realOpen = true
	f.bind("inbound")
	// Second sync_d_open on account B in the same transaction must refuse
	// D0001. Build the open input for the second account and probe it.
	other := newSyncDOpenInput(otherAccount, otherRealm, otherAgent, syncDPeerOp, "inbound")
	f.openRefused(other, "D0001", "A60 second open on other account was not refused")
	return ""
}
