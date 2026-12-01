package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"testing"
	"time"
)

// syncDReadOrdinaryBytesPaths is the A69 leaf set: byte-level coverage of
// inputs where the SQL's wire envelope, base64 URL encoding, int8send ordinal
// bytes and UTF-8 account/stream framing would show a difference if the
// implementations drifted. The `account`, `realm` and `agent` arguments are
// regex-restricted by sync_d_preflight (ASCII alphanumeric + `_.:-`, 1-128
// chars; see the preflight at
// sync_admission_sql/0004_sync_application_admission.sql:93-97), so the
// multi-byte UTF-8 vector is exercised through the receipt's
// `authority_stream` (not regex-restricted) in MultibyteStream, and
// MultibyteAccount asserts the preflight regex refuses a multi-byte
// account at the bind/require step with D0001.
const syncDReadOrdinaryBytesPaths = `
TestSyncDAdmissionSQL/Read/OrdinaryBytes/JSONEscapeBody
TestSyncDAdmissionSQL/Read/OrdinaryBytes/Base64Special
TestSyncDAdmissionSQL/Read/OrdinaryBytes/MultibyteAccountRefused
TestSyncDAdmissionSQL/Read/OrdinaryBytes/MultibyteStream
TestSyncDAdmissionSQL/Read/OrdinaryBytes/OrdinalAbove255
TestSyncDAdmissionSQL/Read/OrdinaryBytes/FixedHexLiteral`

// syncDReadOrdinaryBytesLeaves registers A69 leaves. Each leaf seeds a
// fixture with the specific byte input that the review's N4 called out and
// asserts the healthy read returns the expected record.
func syncDReadOrdinaryBytesLeaves(t *testing.T, db *sql.DB, leaf func(*testing.T, string, func(*testing.T))) {
	t.Helper()
	t.Run("OrdinaryBytes", func(t *testing.T) {
		for _, name := range strings.Fields("JSONEscapeBody Base64Special MultibyteAccountRefused MultibyteStream OrdinalAbove255 FixedHexLiteral") {
			leaf(t, name, func(t *testing.T) { syncDReadOrdinaryBytesLeaf(t, db, name) })
		}
	})
}

// seedBytesFixture seeds a terminal fixture with configurable byte inputs
// (body, sig, stream, account, terminal ordinal). The outbox at the given
// ordinal is pre-chained if ordinalCount > 1 by inserting rows for
// ordinals 1..ordinalCount-1 under a dropped-FK window (same pattern as
// seedHistoricalChain).
func seedBytesFixture(f syncDBindingFixture, failure string, body, sig []byte, stream string, ordinalCount int64) []byte {
	f.t.Helper()
	// Verifier history on the chosen stream.
	f.exec(failure+": verifier history seed failed",
		`INSERT INTO sync_verifier_history(account_id,issuer_id,authority_stream,signing_key_id,public_key,valid_from)
		 VALUES ($1,'fixture-issuer',$2,'fixture-key',decode(repeat('55',32),'hex'),'2026-01-01')`,
		f.account, stream)
	// Operation + receipt with configurable body and sig.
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
			'fixture-key',$6,$7,
			$8::timestamptz,$8::timestamptz+interval '37 days')`,
		f.account, syncDOp, syncDMarker, stream, ordinalCount, body, sig, syncDStoredTime)
	f.exec(failure+": receipt_ref FK validation failed",
		"SET CONSTRAINTS sync_operation_receipt_ref IMMEDIATE")
	f.exec(failure+": outbox FK drop failed",
		"ALTER TABLE sync_publication_outbox DROP CONSTRAINT sync_publication_outbox_account_id_operation_id_fkey")
	opBytes, _ := hex.DecodeString(syncDOp)
	digest := make([]byte, 32)
	for i := range digest {
		digest[i] = 0xcc
	}
	previous := make([]byte, 32)
	priorOp, _ := hex.DecodeString(syncDPeerOp)
	var terminalCommit []byte
	for n := int64(1); n <= ordinalCount; n++ {
		useOp := priorOp
		useOperationHex := syncDPeerOp
		if n == ordinalCount {
			useOp = opBytes
			useOperationHex = syncDOp
		}
		members := prefixMembersFor(previous, useOp, digest, body, sig, false)
		commit := prefixCommitForAccount(f.account, stream, n, members)
		f.exec(failure+": outbox insert failed at ordinal",
			`INSERT INTO sync_publication_outbox
			 (account_id,issuer_stream,through_ordinal,prefix_commitment,prefix_members,operation_id,proof_kind,state)
			 VALUES ($1,$2,$3,$4,$5,decode($6,'hex'),'receipt','pending')`,
			f.account, stream, n, commit, members, useOperationHex)
		previous = commit
		if n == ordinalCount {
			terminalCommit = commit
		}
	}
	return terminalCommit
}

// prefixCommitForAccount is an alias for prefixCommitFor that accepts the
// fixture's account directly; kept separate from prefixCommitmentOrdinary so
// this file does not depend on the main ordinary file's hard-coded fixture.
func prefixCommitForAccount(account, stream string, ordinal int64, members []byte) []byte {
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

// syncDReadOrdinaryBytesLeaf drives one A69 leaf. Each leaf uses a unique
// account prefix, opens an inbound binding, seeds a terminal fixture with
// the specific byte input, calls sync_d_read, and asserts the returned
// record scans healthy; the inner transaction is rolled back after the
// assertions (no commit — the binding end is tested by the A68 leaves).
func syncDReadOrdinaryBytesLeaf(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	account := "fixture.Read.OrdinaryBytes." + name
	stream := "fixture-bytes-stream"
	// Body and signature defaults; mutated below per leaf.
	body := []byte{0x99}
	sig := make([]byte, 64)
	for i := range sig {
		sig[i] = 0xaa
	}
	var ordinalCount int64 = 1
	switch name {
	case "JSONEscapeBody":
		// Body with characters JSON escapes: " \ { } \n. The SQL concats
		// raw bytes into the wire envelope; descriptors must match
		// byte-for-byte regardless of character content.
		body = []byte("\"\\{}\n")
	case "Base64Special":
		// A signature whose standard base64 contains '+' and '/' (bytes
		// 0xfb 0xff 0xef repeated); after translate('+/\n', '-_') and
		// rtrim '=', the URL-safe form is the only acceptable encoding.
		for i := range sig {
			sig[i] = byte(0xfb + (i % 3))
		}
	case "MultibyteAccountRefused":
		// The regex at sync_admission_sql/0004_sync_application_admission.sql:93
		// restricts account to `^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`, which
		// forbids multi-byte characters. A bind attempt with such an account
		// is refused D0001 at sync_d_preflight/sync_d_require, so the SQL's
		// convert_to('UTF8') on account is never exercised in production.
		// This leaf pins the refusal: a bind of a multi-byte account raises
		// D0001 inside sync_d_read's own sync_d_require call-chain, since
		// the sync_d_open on this binding is not even attempted (f.bind's
		// insertControl writes account_id directly but sync_d_require's
		// preflight then refuses because the account fails the regex).
		account = "fixture.Read.OrdinaryBytes.MultibyteAccountRefused-多字节"
	case "MultibyteStream":
		stream = "fixture-bytes-stream-多字节"
	case "OrdinalAbove255":
		// Ordinal 300 (0x12C) exercises int8send at a value that uses more
		// than the low byte; a wrong byte order in either side would
		// yield a mismatched commitment.
		ordinalCount = 300
	case "FixedHexLiteral":
		// One fixed input whose expected descriptor and prefix commitment
		// are literal hexadecimal in this test, computed once by hand
		// from the contract's definition independently of the test
		// fixture's Go code — see the hex-literal assertions below.
	}

	conn, err := db.Conn(ctx)
	syncDAssert(t, err == nil, "ordinary bytes "+name+": connection unavailable")
	defer func() { _ = conn.Close() }()
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	syncDAssert(t, err == nil, "ordinary bytes "+name+": transaction did not begin")
	defer func() { _ = tx.Rollback() }()
	f := syncDBindingFixture{t: t, tx: tx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	syncDSeed(t, tx, "ordinary bytes "+name+" seed", f.account, f.realm, f.agent, "")
	// For MultibyteStream we also need the open-issuer binding to use the
	// multi-byte stream so sync_d_check_prefix's stream guard admits it.
	if name == "MultibyteStream" {
		f.physical()
		f.exec("MultibyteStream: binding sentinel lock failed",
			"SELECT pg_advisory_xact_lock(130984, pg_backend_pid())")
		f.insertControl("inbound", syncDOp, `{"issuer_id":"fixture-issuer",
			"issuer_lifecycle_epoch":"0","issuer_restore_marker":"`+syncDMarker+`",
			"authority_stream":"fixture-bytes-stream-多字节","issuer_authority_epoch":{"epoch":"0","scope":"account"},
			"signing_key_id":"fixture-key"}`, "", "{}")
	} else {
		f.bind("inbound")
	}
	if name == "MultibyteAccountRefused" {
		_, err := tx.ExecContext(ctx, "SELECT found FROM sync_d_read($1,decode($2,'hex'),$3,$4,NULL)",
			f.account, syncDOp, f.xid, f.pid)
		syncDAssert(t, syncTestSQLState(err) == "D0001",
			"ordinary bytes MultibyteAccountRefused: multi-byte account was not refused D0001")
		return
	}
	seedBytesFixture(f, name, body, sig, stream, ordinalCount)
	var found bool
	var opKey string
	var opInput, bodyGot, sigGot []byte
	var history []byte
	var gotOrdinal int64
	var dummy1, dummy2 interface{}
	var prefixMembers, prefixCommitment []byte
	var status, reason string
	var resultCommitment, causalResult []byte
	err = tx.QueryRowContext(ctx,
		`SELECT found, op_key, op_input, body, signature, history, ordinal, settled_at, retain_until,
		        prefix_members, prefix_commitment, receipt_status, receipt_reason, result_commitment, causal_result
		 FROM sync_d_read($1,decode($2,'hex'),$3,$4,NULL)`,
		f.account, syncDOp, f.xid, f.pid).Scan(&found, &opKey, &opInput, &bodyGot, &sigGot, &history,
		&gotOrdinal, &dummy1, &dummy2, &prefixMembers, &prefixCommitment,
		&status, &reason, &resultCommitment, &causalResult)
	if err != nil {
		t.Fatalf("ordinary bytes %s: sync_d_read returned an error: %v", name, err)
	}
	syncDAssert(t, found, "ordinary bytes "+name+": healthy read returned found=false")
	syncDAssert(t, hex.EncodeToString(bodyGot) == hex.EncodeToString(body),
		"ordinary bytes "+name+": body bytes differ")
	syncDAssert(t, hex.EncodeToString(sigGot) == hex.EncodeToString(sig),
		"ordinary bytes "+name+": signature bytes differ")
	syncDAssert(t, gotOrdinal == ordinalCount,
		"ordinary bytes "+name+": ordinal differs")
	if name == "FixedHexLiteral" {
		// Ruling A69: the expected bytes are literals, computed outside this
		// package's helpers and outside the SQL, from the contract's definition:
		//   previous = 32 zero bytes; op = 16 bytes of 0x10 (syncDOp);
		//   digest = 32 bytes of 0xcc (the receipt's input_commitment);
		//   body = 0x99; signature = 64 bytes of 0xaa;
		//   stream = "fixture-bytes-stream" (20 bytes);
		//   account = "fixture.Read.OrdinaryBytes.FixedHexLiteral" (42 bytes); ordinal = 1.
		//   wire = `{"body":` || body || `,"signature":"` || base64url(signature),
		//          unpadded || `"}` (111 bytes);
		//   members = 01 || 00 || previous || op || digest || sha256(wire) (114 bytes);
		//   commitment = sha256("witself.sync.receipt-prefix.v1\x00" ||
		//          be64(len(account)) || account || be64(len(stream)) || stream ||
		//          be64(ordinal) || members).
		literalMembers := mustHex("0100" +
			"0000000000000000000000000000000000000000000000000000000000000000" +
			"10101010101010101010101010101010" +
			"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc" +
			"459726ee665b0035a783310f0a6045a9703bfe30f77557897de138792f1b2803")
		literalCommit := mustHex("d52101a2ba7b79a0ae9eaad1206e8f38e48e185c0d391ce02cebdb699c1219fd")
		syncDAssert(t, hex.EncodeToString(prefixMembers) == hex.EncodeToString(literalMembers),
			"ordinary bytes FixedHexLiteral: prefix_members differs from independently computed bytes")
		syncDAssert(t, hex.EncodeToString(prefixCommitment) == hex.EncodeToString(literalCommit),
			"ordinary bytes FixedHexLiteral: prefix_commitment differs from independently computed bytes")
	}
}

// mustHex decodes a hex string that the test author guarantees is valid.
func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}
