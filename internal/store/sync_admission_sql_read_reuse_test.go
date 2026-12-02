package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
)

// The reuse branch of sync_d_read (piece 4 of the ReadSQL cut, ruling A65):
// a call with a conflict digest reads the stored refusal of a caller whose
// input differs from the one the operation was admitted with. Every value the
// reuse fixture stores differs from the terminal receipt's own value of the
// same kind (A53), so a routine that returns or records the receipt's value
// where the refusal's belongs fails a leaf.
const (
	// syncDReuseConflict is the conflict digest of the stored refusal.
	syncDReuseConflict = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	// syncDReuseMissing is a conflict digest no refusal is stored for.
	syncDReuseMissing = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	// syncDReuseInput is the receipt's (and the operation's) input commitment.
	syncDReuseInput = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	// syncDReuseRetain is the refusal's retain_until; the receipt's is
	// syncDStoredTime + 37 days.
	syncDReuseRetain = "2026-06-01T00:00:00Z"
)

// syncDReuseBody and syncDReuseSig are the refusal's stored body and
// signature (the receipt stores 0x99 and 64 bytes of 0xaa).
var (
	syncDReuseBody = []byte{0x77}
	syncDReuseSig  = bytes.Repeat([]byte{0xbb}, 64)
)

// syncDReuseSeed configures seedReuse. Zero values select the defaults: the
// receipt on syncDReadFixtureStream, the reuse member at ordinal 2 after the
// ordinary member at ordinal 1, and the default refusal bytes. The ordinal is
// at least 2: the ordinary member always stands at ordinal 1 of the receipt's
// stream, so that the binding's ordinary read, which every reuse read follows
// (A76), succeeds on every fixture. A non-zero refusal places the refusal at
// its own locator and coordinate instead (A79); stream and ordinal then name
// the receipt's stream only, and the refusal's member stands at refusal.ordinal
// of refusal.stream after earlier refusals of the operation on that stream.
type syncDReuseSeed struct {
	stream    string
	ordinal   int64
	body, sig []byte
	refusal   syncDRefusalAt
	// receiptEpoch is the receipt's stored authority-epoch text; empty
	// stores the text its writer writes for lifecycle epoch 0 (A80).
	receiptEpoch string
}

// syncDRefusalAt is the issuer locator and coordinate a refusal row stores
// (A79): the bound issuer and the reserved coordinate of the binding that
// wrote it.
type syncDRefusalAt struct {
	issuer, stream, key, marker, epoch string
	lifecycle, ordinal                 int64
}

// syncDRefusalAtReceipt is the fixture receipt's issuer at ordinal of stream.
func syncDRefusalAtReceipt(stream string, ordinal int64) syncDRefusalAt {
	return syncDRefusalAt{issuer: "fixture-issuer", stream: stream, key: "fixture-key", marker: syncDMarker,
		epoch: `{"epoch":"0","scope":"account"}`, ordinal: ordinal}
}

// history is the locator as sync_d_read returns it, as a whole value.
func (at syncDRefusalAt) history() map[string]any {
	var epoch map[string]any
	_ = json.Unmarshal([]byte(at.epoch), &epoch)
	return map[string]any{"issuer_id": at.issuer, "authority_stream": at.stream, "signing_key_id": at.key,
		"issuer_lifecycle_epoch": strconv.FormatInt(at.lifecycle, 10), "issuer_restore_marker": at.marker,
		"issuer_authority_epoch": epoch}
}

// readLast is the read_last a hit of a refusal at this locator records, as a
// JSON literal.
func (at syncDRefusalAt) readLast() string {
	return `{"branch":"reuse","issuer_id":"` + at.issuer + `","authority_stream":"` + at.stream +
		`","signing_key_id":"` + at.key + `","issuer_lifecycle_epoch":"` + strconv.FormatInt(at.lifecycle, 10) +
		`","issuer_restore_marker":"` + at.marker + `","issuer_authority_epoch":` + at.epoch +
		`,"comparison_key_id":"fixture-comparison","ordinal":"` + strconv.FormatInt(at.ordinal, 10) + `"}`
}

// seedReuse seeds a terminal operation whose receipt carries a result
// commitment, the receipt's verifier history, the ordinary member at ordinal 1,
// one earlier refusal and its member at every ordinal between, and the refusal
// for syncDReuseConflict with its member at the configured ordinal. It returns
// that member's descriptor and commitment.
func (f syncDBindingFixture) seedReuse(failure string, s syncDReuseSeed) ([]byte, []byte) {
	f.t.Helper()
	if s.stream == "" {
		s.stream = syncDReadFixtureStream
	}
	if s.ordinal == 0 {
		s.ordinal = 2
	}
	at := s.refusal
	if at.stream == "" {
		at = syncDRefusalAtReceipt(s.stream, s.ordinal)
	}
	syncDAssert(f.t, at.ordinal >= 2 || (at.ordinal == 1 && at.stream != s.stream),
		f.text(failure+": a refusal's member cannot stand at ordinal 1 of the receipt's stream, where the ordinary member is"))
	if s.body == nil {
		s.body, s.sig = syncDReuseBody, syncDReuseSig
	}
	if s.receiptEpoch == "" {
		s.receiptEpoch = `{"epoch":"0","scope":"account"}`
	}
	f.operation(failure+": terminal operation seed failed", syncDOp, "terminal", 9)
	f.exec(failure+": verifier history seed failed",
		`INSERT INTO sync_verifier_history(account_id,issuer_id,authority_stream,signing_key_id,public_key,valid_from)
		 VALUES ($1,'fixture-issuer',$2,'fixture-key',decode(repeat('55',32),'hex'),'2026-01-01')`,
		f.account, s.stream)
	f.exec(failure+": receipt seed failed", `INSERT INTO sync_receipts
		(account_id,operation_id,original_lifecycle_epoch,original_restore_marker,
		 original_capture_epoch,original_installation,original_replica,original_write_lineage,original_sequence,
		 issuer_id,issuer_lifecycle_epoch,issuer_restore_marker,authority_stream,issuer_authority_epoch,
		 acceptance_ordinal,comparison_key_id,input_commitment,result_commitment,status,reason,causal_result,
		 signing_key_id,canonical_body,signed_bytes,settled_at,retain_until)
		 VALUES ($1,decode($2,'hex'),0,decode($3,'hex'),1,'installation','replica','lineage',9,
			'fixture-issuer',0,decode($3,'hex'),$4,$7,1,
			'fixture-comparison',decode($5,'hex'),decode(repeat('ef',32),'hex'),'accepted','applied',decode('00','hex'),
			'fixture-key',decode('99','hex'),decode(repeat('aa',64),'hex'),
			$6::timestamptz,$6::timestamptz+interval '37 days')`,
		f.account, syncDOp, syncDMarker, s.stream, syncDReuseInput, syncDStoredTime, s.receiptEpoch)
	f.exec(failure+": receipt_ref FK validation failed", "SET CONSTRAINTS sync_operation_receipt_ref IMMEDIATE")
	op := mustHex(syncDOp)
	previous := f.seedReuseMember(failure+": ordinary member", s.stream, 1,
		prefixMembersFor(make([]byte, 32), op, mustHex(syncDReuseInput), []byte{0x99}, bytes.Repeat([]byte{0xaa}, 64), false))
	first := int64(2)
	if at.stream != s.stream {
		first, previous = 1, make([]byte, 32)
	}
	for n := first; n < at.ordinal; n++ {
		digest, body, sig := syncDReuseEarlier(n)
		earlier := at
		earlier.ordinal = n
		f.seedRefusal(failure+": earlier refusal", "fixture-comparison", digest, body, sig, earlier)
		previous = f.seedReuseMember(failure+": earlier refusal member", at.stream, n,
			prefixMembersFor(previous, op, digest, body, sig, true))
	}
	f.seedRefusal(failure+": refusal", "fixture-comparison", mustHex(syncDReuseConflict), s.body, s.sig, at)
	members := prefixMembersFor(previous, op, mustHex(syncDReuseConflict), s.body, s.sig, true)
	return members, f.seedReuseMember(failure+": refusal member", at.stream, at.ordinal, members)
}

// syncDReuseEarlier is the digest, body and signature of the earlier refusal
// seedReuse stores at ordinal n; each differs from every other refusal's.
func syncDReuseEarlier(n int64) ([]byte, []byte, []byte) {
	return bytes.Repeat([]byte{byte(0xe0 + n)}, 32), []byte{byte(0x60 + n)}, bytes.Repeat([]byte{byte(0xc0 + n)}, 64)
}

// seedRefusal stores one reuse refusal of syncDOp at its locator and
// coordinate (A79), and the locator's verifier row unless the leaf seeded it
// first.
func (f syncDBindingFixture) seedRefusal(failure, key string, conflict, body, sig []byte, at syncDRefusalAt) {
	f.t.Helper()
	f.exec(failure+": refusal verifier history seed failed", `INSERT INTO sync_verifier_history
		(account_id,issuer_id,authority_stream,signing_key_id,public_key,valid_from)
		VALUES ($1,$2,$3,$4,decode(repeat('55',32),'hex'),'2026-01-01') ON CONFLICT DO NOTHING`,
		f.account, at.issuer, at.stream, at.key)
	f.exec(failure+": refusal insert failed", `INSERT INTO sync_reuse_refusals
		(account_id,operation_id,comparison_key_id,conflicting_commitment,canonical_body,signed_bytes,retain_until,
		 issuer_id,issuer_lifecycle_epoch,issuer_restore_marker,authority_stream,issuer_authority_epoch,signing_key_id,
		 acceptance_ordinal)
		VALUES ($1,decode($2,'hex'),$3,$4,$5,$6,$7::timestamptz,$8,$9,decode($10,'hex'),$11,$12,$13,$14)`,
		f.account, syncDOp, key, conflict, body, sig, syncDReuseRetain,
		at.issuer, at.lifecycle, at.marker, at.stream, at.epoch, at.key, at.ordinal)
}

// seedReuseMember stores one pending receipt member of syncDOp and returns
// its prefix commitment.
func (f syncDBindingFixture) seedReuseMember(failure, stream string, ordinal int64, members []byte) []byte {
	f.t.Helper()
	commit := prefixCommitFor(f.account, stream, ordinal, members)
	f.exec(failure+": outbox insert failed", `INSERT INTO sync_publication_outbox
		(account_id,issuer_stream,through_ordinal,prefix_commitment,prefix_members,operation_id,proof_kind,state)
		VALUES ($1,$2,$3,$4,$5,decode($6,'hex'),'receipt','pending')`,
		f.account, stream, ordinal, commit, members, syncDOp)
	return commit
}

// syncDReadRow is one row of sync_d_read with every column nullable.
type syncDReadRow struct {
	found                             bool
	opKey, status, reason             sql.NullString
	opInput, body, signature, history []byte
	prefixMembers, prefixCommitment   []byte
	result, causal                    []byte
	ordinal                           sql.NullInt64
	settledAt, retainUntil            sql.NullTime
}

// syncDReadScan calls sync_d_read with the conflict digest given in hex
// (empty means SQL NULL) and scans its one row.
func (f syncDBindingFixture) syncDReadScan(conflictHex string) (syncDReadRow, error) {
	var conflict any
	if conflictHex != "" {
		conflict = mustHex(conflictHex)
	}
	var r syncDReadRow
	err := f.tx.QueryRowContext(context.Background(),
		`SELECT found, op_key, op_input, body, signature, history, ordinal, settled_at, retain_until,
		        prefix_members, prefix_commitment, receipt_status, receipt_reason, result_commitment, causal_result
		 FROM sync_d_read($1,decode($2,'hex'),$3,$4,$5)`,
		f.account, syncDOp, f.xid, f.pid, conflict).Scan(&r.found, &r.opKey, &r.opInput, &r.body, &r.signature,
		&r.history, &r.ordinal, &r.settledAt, &r.retainUntil, &r.prefixMembers, &r.prefixCommitment,
		&r.status, &r.reason, &r.result, &r.causal)
	return r, err
}

// expectReuseHit asserts a hit of a refusal stored with the receipt's issuer
// at ordinal of stream (expectReuseHitAt).
func (f syncDBindingFixture) expectReuseHit(r syncDReadRow, ordinal int64, stream string, body, sig, members, commit []byte, failure string) {
	f.t.Helper()
	f.expectReuseHitAt(r, syncDRefusalAtReceipt(stream, ordinal), body, sig, members, commit, failure)
}

// expectReuseHitAt asserts every column of a reuse hit against the refusal the
// fixture stored: its key, the operation's original input, its body and
// signature, its own issuer locator (A79), its member at its coordinate, no
// settlement, its retention, conflict/operation_id_reuse, and no result or
// causal bytes.
func (f syncDBindingFixture) expectReuseHitAt(r syncDReadRow, at syncDRefusalAt, body, sig, members, commit []byte, failure string) {
	f.t.Helper()
	ordinal := at.ordinal
	var history map[string]any
	syncDAssert(f.t, json.Unmarshal(r.history, &history) == nil, f.text(failure+": history is not a JSON object"))
	syncDAssert(f.t, r.found, f.text(failure+": found was not true for a stored refusal"))
	syncDAssert(f.t, r.opKey.Valid && r.opKey.String == "fixture-comparison", f.text(failure+": op_key differs from the refusal's key"))
	syncDAssert(f.t, hex.EncodeToString(r.opInput) == syncDReuseInput, f.text(failure+": op_input differs from the original input"))
	syncDAssert(f.t, bytes.Equal(r.body, body), f.text(failure+": body differs from the refusal's body"))
	syncDAssert(f.t, bytes.Equal(r.signature, sig), f.text(failure+": signature differs from the refusal's signature"))
	syncDAssert(f.t, reflect.DeepEqual(history, at.history()), f.text(failure+": history differs from the refusal's own issuer locator"))
	syncDAssert(f.t, r.ordinal.Valid && r.ordinal.Int64 == ordinal, f.text(failure+": ordinal differs from the refusal's member"))
	syncDAssert(f.t, !r.settledAt.Valid, f.text(failure+": settled_at is not NULL for a refusal"))
	syncDAssert(f.t, r.retainUntil.Valid && r.retainUntil.Time.UTC().Format("2006-01-02T15:04:05Z") == syncDReuseRetain,
		f.text(failure+": retain_until differs from the refusal's"))
	syncDAssert(f.t, bytes.Equal(r.prefixMembers, members), f.text(failure+": prefix_members differs from the refusal's member"))
	syncDAssert(f.t, bytes.Equal(r.prefixCommitment, commit), f.text(failure+": prefix_commitment differs from the refusal's member"))
	syncDAssert(f.t, r.status.Valid && r.status.String == "conflict" && r.reason.Valid && r.reason.String == "operation_id_reuse",
		f.text(failure+": receipt_status or receipt_reason is not conflict/operation_id_reuse"))
	syncDAssert(f.t, r.result == nil, f.text(failure+": result_commitment is not NULL for a refusal"))
	syncDAssert(f.t, r.causal == nil, f.text(failure+": causal_result is not NULL for a refusal"))
}

// expectReuseMiss asserts the miss row: found false and every other column NULL.
func (f syncDBindingFixture) expectReuseMiss(r syncDReadRow, failure string) {
	f.t.Helper()
	syncDAssert(f.t, !r.found, f.text(failure+": found was not false for a conflict without a refusal"))
	syncDAssert(f.t, !r.opKey.Valid && r.opInput == nil && r.body == nil && r.signature == nil && r.history == nil,
		f.text(failure+": a key, input, body, signature or history column of a miss is not NULL"))
	syncDAssert(f.t, !r.ordinal.Valid && !r.settledAt.Valid && !r.retainUntil.Valid,
		f.text(failure+": an ordinal or time column of a miss is not NULL"))
	syncDAssert(f.t, r.prefixMembers == nil && r.prefixCommitment == nil,
		f.text(failure+": a prefix column of a miss is not NULL"))
	syncDAssert(f.t, !r.status.Valid && !r.reason.Valid && r.result == nil && r.causal == nil,
		f.text(failure+": an outcome column of a miss is not NULL"))
}

// capsuleKey reports whether the binding's capsule has the key and whether its
// value equals want (a JSON literal) as a whole.
func (f syncDBindingFixture) capsuleKey(key, want, failure string) (bool, bool) {
	f.t.Helper()
	var present, exact sql.NullBool
	err := f.tx.QueryRowContext(context.Background(),
		`SELECT (manifest_version::jsonb) ? $2, (manifest_version::jsonb -> $2) = $3::jsonb FROM sync_writer_capabilities
		 WHERE account_id=$1 AND principal=session_user AND NOT enabled AND capability LIKE '$d/open/%'`,
		f.account, key, want).Scan(&present, &exact)
	syncDAssert(f.t, err == nil, f.text(failure+": capsule lookup failed"))
	return present.Bool, exact.Bool
}

// syncDReuseReadMiss is the read_miss a miss of syncDReuseMissing records on
// the default fixture, as a whole value.
const syncDReuseReadMiss = `{"conflict":"` + syncDReuseMissing + `","original_input":"` + syncDReuseInput +
	`","comparison_key_id":"fixture-comparison"}`

// syncDReuseReadLast is the read_last a hit of the default fixture records, as
// a whole value (the refusal row's locator is the receipt's issuer at ordinal 2
// of the receipt's stream).
const syncDReuseReadLast = `{"branch":"reuse","issuer_id":"fixture-issuer","authority_stream":"fixture-stream",` +
	`"signing_key_id":"fixture-key","issuer_lifecycle_epoch":"0","issuer_restore_marker":"` + syncDMarker + `",` +
	`"issuer_authority_epoch":{"epoch":"0","scope":"account"},"comparison_key_id":"fixture-comparison","ordinal":"2"}`

const syncDReadReuseNames = `Healthy HitRecordsReadLast MissRecordsReadMiss MissRefusalOtherAccount MissRefusalOtherOperation MissRefusalOtherComparisonKey ConflictEqualsOriginal ConflictShort ConflictLong ConflictEmpty OpNotTerminal ReceiptMissing ReceiptComparisonKeyMismatch ReceiptInputMismatch RefusalBodyEmpty RefusalSignatureShort MemberMissing MemberOtherDigest TwoRefusalsReadLater TwoRefusalsReadEarlier NoInspect InspectOnlySuffices`

// syncDReadReusePaths lists the role-free reuse leaves of syncDReadReuseNames.
const syncDReadReusePaths = `
TestSyncDAdmissionSQL/Read/Reuse/Healthy
TestSyncDAdmissionSQL/Read/Reuse/HitRecordsReadLast
TestSyncDAdmissionSQL/Read/Reuse/MissRecordsReadMiss
TestSyncDAdmissionSQL/Read/Reuse/MissRefusalOtherAccount
TestSyncDAdmissionSQL/Read/Reuse/MissRefusalOtherOperation
TestSyncDAdmissionSQL/Read/Reuse/MissRefusalOtherComparisonKey
TestSyncDAdmissionSQL/Read/Reuse/ConflictEqualsOriginal
TestSyncDAdmissionSQL/Read/Reuse/ConflictShort
TestSyncDAdmissionSQL/Read/Reuse/ConflictLong
TestSyncDAdmissionSQL/Read/Reuse/ConflictEmpty
TestSyncDAdmissionSQL/Read/Reuse/OpNotTerminal
TestSyncDAdmissionSQL/Read/Reuse/ReceiptMissing
TestSyncDAdmissionSQL/Read/Reuse/ReceiptComparisonKeyMismatch
TestSyncDAdmissionSQL/Read/Reuse/ReceiptInputMismatch
TestSyncDAdmissionSQL/Read/Reuse/RefusalBodyEmpty
TestSyncDAdmissionSQL/Read/Reuse/RefusalSignatureShort
TestSyncDAdmissionSQL/Read/Reuse/MemberMissing
TestSyncDAdmissionSQL/Read/Reuse/MemberOtherDigest
TestSyncDAdmissionSQL/Read/Reuse/TwoRefusalsReadLater
TestSyncDAdmissionSQL/Read/Reuse/TwoRefusalsReadEarlier
TestSyncDAdmissionSQL/Read/Reuse/NoInspect
TestSyncDAdmissionSQL/Read/Reuse/InspectOnlySuffices`

// syncDReadReuseLeaves runs TestSyncDAdmissionSQL/Read/Reuse. Each call site
// owns its fatal text (A34); the parent rolls every leaf back. Every reuse read
// follows the binding's successful ordinary read on an intact fixture (A76);
// a leaf that needs a contradictory state builds it after that read.
func syncDReadReuseLeaves(f syncDBindingFixture, name string) string {
	f.bind("inbound")
	switch name {
	case "Healthy":
		members, commit := f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		r, err := f.syncDReadScan(syncDReuseConflict)
		syncDAssert(f.t, err == nil, "Healthy: reuse read returned an error")
		f.expectReuseHit(r, 2, syncDReadFixtureStream, syncDReuseBody, syncDReuseSig, members, commit, name)
	case "HitRecordsReadLast":
		f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		_, err := f.syncDReadScan(syncDReuseConflict)
		syncDAssert(f.t, err == nil, "HitRecordsReadLast: reuse read returned an error")
		present, exact := f.capsuleKey("read_last", syncDReuseReadLast, name)
		syncDAssert(f.t, present && exact, "HitRecordsReadLast: read_last is not exactly what a hit of this refusal records")
		present, _ = f.capsuleKey("read_miss", "{}", name+" miss")
		syncDAssert(f.t, !present, "HitRecordsReadLast: a hit recorded read_miss")
	case "MissRecordsReadMiss":
		// A refusal is stored for syncDReuseConflict only; the call names
		// another digest, which only the conflicting-commitment filter of
		// the refusal lookup tells apart.
		f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		r, err := f.syncDReadScan(syncDReuseMissing)
		syncDAssert(f.t, err == nil, "MissRecordsReadMiss: reuse miss returned an error")
		f.expectReuseMiss(r, name)
		present, exact := f.capsuleKey("read_miss", syncDReuseReadMiss, name)
		syncDAssert(f.t, present && exact, "MissRecordsReadMiss: read_miss is not exactly what a miss of this digest records")
		present, exact = f.capsuleKey("read_last", syncDReuseOrdinaryReadLast, name+" last")
		syncDAssert(f.t, present && exact, "MissRecordsReadMiss: a miss changed the ordinary read's read_last")
	case "MissRefusalOtherAccount":
		// Another account stores a refusal of the same operation, key and
		// digest; only the refusal lookup's account filter keeps it out.
		f.seedReuse(name, syncDReuseSeed{})
		peer := f
		peer.account, peer.realm, peer.agent, peer.site = f.account+".peer", f.realm+".peer", f.agent+".peer", "peer"
		syncDSeed(f.t, f.tx, "MissRefusalOtherAccount peer", peer.account, peer.realm, peer.agent, "")
		peer.operation("MissRefusalOtherAccount: peer operation seed failed", syncDOp, "admitted", 9)
		peer.seedRefusal("MissRefusalOtherAccount", "fixture-comparison", mustHex(syncDReuseMissing), syncDReuseBody, syncDReuseSig,
			syncDRefusalAtReceipt(syncDReadFixtureStream, 2))
		f.expectMissAt(name)
	case "MissRefusalOtherOperation":
		f.seedReuse(name, syncDReuseSeed{})
		f.operation("MissRefusalOtherOperation: peer operation seed failed", syncDPeerOp, "admitted", 10)
		f.exec("MissRefusalOtherOperation: peer refusal insert failed", `INSERT INTO sync_reuse_refusals
			(account_id,operation_id,comparison_key_id,conflicting_commitment,canonical_body,signed_bytes,retain_until,
			 issuer_id,issuer_lifecycle_epoch,issuer_restore_marker,authority_stream,issuer_authority_epoch,signing_key_id,
			 acceptance_ordinal)
			VALUES ($1,decode($2,'hex'),'fixture-comparison',decode($3,'hex'),decode('77','hex'),decode(repeat('bb',64),'hex'),$4::timestamptz,
				'fixture-issuer',0,decode($5,'hex'),$6,'{"epoch":"0","scope":"account"}','fixture-key',5)`,
			f.account, syncDPeerOp, syncDReuseMissing, syncDReuseRetain, syncDMarker, syncDReadFixtureStream)
		f.expectMissAt(name)
	case "MissRefusalOtherComparisonKey":
		f.seedReuse(name, syncDReuseSeed{})
		f.dropForeignKey("MissRefusalOtherComparisonKey: refusal FK drop failed", "sync_reuse_refusals",
			"REFERENCES sync_operations(account_id, operation_id, comparison_key_id)")
		f.seedRefusal("MissRefusalOtherComparisonKey", "fixture-other-comparison", mustHex(syncDReuseMissing), syncDReuseBody, syncDReuseSig,
			syncDRefusalAtReceipt(syncDReadFixtureStream, 5))
		f.expectMissAt(name)
	case "ConflictEqualsOriginal":
		// A refusal and its member are stored under the original input
		// itself, so without the equality guard the read would be a hit.
		_, previous := f.seedReuse(name, syncDReuseSeed{})
		f.seedRefusal(name, "fixture-comparison", mustHex(syncDReuseInput), syncDReuseBody, syncDReuseSig,
			syncDRefusalAtReceipt(syncDReadFixtureStream, 3))
		f.seedReuseMember(name+": input member", syncDReadFixtureStream, 3,
			prefixMembersFor(previous, mustHex(syncDOp), mustHex(syncDReuseInput), syncDReuseBody, syncDReuseSig, true))
		f.ordinaryFirst(name)
		f.statement(func() *sql.Row { return f.syncDReadProbe(syncDReuseInput) }, "D0001",
			"ConflictEqualsOriginal: a conflict equal to the original input was not refused D0001")
	case "ConflictShort", "ConflictLong", "ConflictEmpty":
		// After the ordinary read, so that only the length check refuses.
		f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		conflict := map[string]string{"ConflictShort": strings.Repeat("dd", 31), "ConflictLong": strings.Repeat("dd", 33),
			"ConflictEmpty": ""}[name]
		f.statement(func() *sql.Row {
			return f.tx.QueryRowContext(context.Background(), "SELECT found FROM sync_d_read($1,decode($2,'hex'),$3,$4,decode($5,'hex'))",
				f.account, syncDOp, f.xid, f.pid, conflict)
		}, "D0001", name+": a conflict digest that is not 32 bytes was not refused D0001")
	case "OpNotTerminal":
		// A missing operation cannot follow a successful ordinary read (A76),
		// so the owner moves the operation back to admitted after that read:
		// the reuse read's own operation check refuses.
		f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		f.exec(name+": operation trigger disable failed", "ALTER TABLE sync_operations DISABLE TRIGGER sync_evidence_immutable")
		f.exec(name+": operation state change failed", `UPDATE sync_operations SET admission_state='admitted', receipt_ref=NULL
			WHERE account_id=$1 AND operation_id=decode($2,'hex')`, f.account, syncDOp)
		f.statement(func() *sql.Row { return f.syncDReadProbe(syncDReuseConflict) }, "D0002",
			"OpNotTerminal: a reuse read of an operation that is not terminal did not raise D0002")
	case "ReceiptMissing":
		// The receipt is deleted by the owner after the ordinary read, with
		// the outbox's foreign key to it dropped and the operation's deferred
		// reference never checked in the rolled-back leaf.
		f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		f.exec("ReceiptMissing: constraint deferral failed", "SET CONSTRAINTS ALL DEFERRED")
		f.dropForeignKey("ReceiptMissing: outbox FK drop failed", "sync_publication_outbox",
			"REFERENCES sync_receipts(account_id, operation_id)")
		f.exec("ReceiptMissing: receipt trigger disable failed", "ALTER TABLE sync_receipts DISABLE TRIGGER sync_evidence_immutable")
		f.exec("ReceiptMissing: receipt delete failed", `DELETE FROM sync_receipts WHERE account_id=$1 AND operation_id=decode($2,'hex')`,
			f.account, syncDOp)
		f.statement(func() *sql.Row { return f.syncDReadProbe(syncDReuseConflict) }, "D0002",
			"ReceiptMissing: a reuse read without a receipt did not raise D0002")
	case "ReceiptComparisonKeyMismatch", "ReceiptInputMismatch":
		f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		f.dropForeignKey(name+": receipt FK drop failed", "sync_receipts",
			"REFERENCES sync_operations(account_id, operation_id, comparison_key_id, input_commitment)")
		f.exec(name+": receipt trigger disable failed", "ALTER TABLE sync_receipts DISABLE TRIGGER sync_evidence_immutable")
		if name == "ReceiptComparisonKeyMismatch" {
			// The refusal is also stored under the receipt's changed key, so
			// only the receipt-against-operation comparison refuses.
			f.exec(name+": receipt key change failed", `UPDATE sync_receipts SET comparison_key_id='fixture-other-comparison'
				WHERE account_id=$1 AND operation_id=decode($2,'hex')`, f.account, syncDOp)
			f.dropForeignKey(name+": refusal FK drop failed", "sync_reuse_refusals",
				"REFERENCES sync_operations(account_id, operation_id, comparison_key_id)")
			f.exec(name+": refusal trigger disable failed", "ALTER TABLE sync_reuse_refusals DISABLE TRIGGER sync_evidence_immutable")
			f.exec(name+": refusal key change failed", `UPDATE sync_reuse_refusals SET comparison_key_id='fixture-other-comparison'
				WHERE account_id=$1 AND operation_id=decode($2,'hex')`, f.account, syncDOp)
		} else {
			f.exec(name+": receipt input change failed", `UPDATE sync_receipts SET input_commitment=decode(repeat('ab',32),'hex')
				WHERE account_id=$1 AND operation_id=decode($2,'hex')`, f.account, syncDOp)
		}
		f.statement(func() *sql.Row { return f.syncDReadProbe(syncDReuseConflict) }, "D0002",
			name+": a receipt that disagrees with its operation did not raise D0002")
	case "RefusalBodyEmpty", "RefusalSignatureShort":
		// The table's CHECK is dropped and the member is built from the
		// stored bytes, so only the routine's own length guard refuses.
		constraint, body, sig := "sync_reuse_refusals_canonical_body_check", []byte{}, syncDReuseSig
		if name == "RefusalSignatureShort" {
			constraint, body, sig = "sync_reuse_refusals_signed_bytes_check", syncDReuseBody, syncDReuseSig[:63]
		}
		f.exec(name+": refusal CHECK drop failed", "ALTER TABLE sync_reuse_refusals DROP CONSTRAINT "+constraint)
		f.seedReuse(name, syncDReuseSeed{body: body, sig: sig})
		f.ordinaryFirst(name)
		f.statement(func() *sql.Row { return f.syncDReadProbe(syncDReuseConflict) }, "D0002",
			name+": a refusal of the wrong length did not raise D0002")
	case "MemberMissing", "MemberOtherDigest":
		f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		f.exec(name+": outbox trigger disable failed", "ALTER TABLE sync_publication_outbox DISABLE TRIGGER sync_evidence_immutable")
		f.exec(name+": refusal member delete failed", `DELETE FROM sync_publication_outbox
			WHERE account_id=$1 AND issuer_stream=$2 AND through_ordinal=2`, f.account, syncDReadFixtureStream)
		if name == "MemberOtherDigest" {
			// A reuse member of another digest stands at the coordinate.
			commit := prefixCommitFor(f.account, syncDReadFixtureStream, 1,
				prefixMembersFor(make([]byte, 32), mustHex(syncDOp), mustHex(syncDReuseInput), []byte{0x99}, bytes.Repeat([]byte{0xaa}, 64), false))
			f.seedReuseMember(name+": other digest member", syncDReadFixtureStream, 2,
				prefixMembersFor(commit, mustHex(syncDOp), mustHex(syncDReuseMissing), syncDReuseBody, syncDReuseSig, true))
		}
		f.statement(func() *sql.Row { return f.syncDReadProbe(syncDReuseConflict) }, "D0002",
			name+": a stored refusal without its own member did not raise D0002")
	case "TwoRefusalsReadLater":
		// Two refusals of one operation: the earlier one's member at 2, this
		// one's at 3. The read selects its own member and walks the chain.
		members, commit := f.seedReuse(name, syncDReuseSeed{ordinal: 3})
		f.ordinaryFirst(name)
		r, err := f.syncDReadScan(syncDReuseConflict)
		syncDAssert(f.t, err == nil, "TwoRefusalsReadLater: reuse read returned an error")
		f.expectReuseHit(r, 3, syncDReadFixtureStream, syncDReuseBody, syncDReuseSig, members, commit, name)
	case "TwoRefusalsReadEarlier":
		f.seedReuse(name, syncDReuseSeed{ordinal: 3})
		f.ordinaryFirst(name)
		digest, body, sig := syncDReuseEarlier(2)
		ordinary := prefixMembersFor(make([]byte, 32), mustHex(syncDOp), mustHex(syncDReuseInput), []byte{0x99}, bytes.Repeat([]byte{0xaa}, 64), false)
		members := prefixMembersFor(prefixCommitFor(f.account, syncDReadFixtureStream, 1, ordinary), mustHex(syncDOp), digest, body, sig, true)
		r, err := f.syncDReadScan(hex.EncodeToString(digest))
		syncDAssert(f.t, err == nil, "TwoRefusalsReadEarlier: reuse read returned an error")
		f.expectReuseHit(r, 2, syncDReadFixtureStream, body, sig, members,
			prefixCommitFor(f.account, syncDReadFixtureStream, 2, members), name)
	case "NoInspect":
		// The right is withdrawn after the ordinary read, so that only the
		// reuse read's own require refuses.
		f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		f.capability("preferences.d.inspect")
		f.statement(func() *sql.Row { return f.syncDReadProbe(syncDReuseConflict) }, "D0001",
			"NoInspect: a reuse read without the inspect right was not refused D0001")
	case "InspectOnlySuffices":
		// The reuse read needs the inspect right only: with new and reuse
		// disabled a miss and a hit both answer. One binding reads one
		// distinct digest (A76), so the miss is rolled back to a savepoint
		// before the hit.
		members, commit := f.seedReuse(name, syncDReuseSeed{})
		f.capability("preferences.d.new")
		f.capability("preferences.d.reuse")
		f.ordinaryFirst(name)
		f.exec(name+": savepoint failed", "SAVEPOINT sync_d_inspect_only")
		r, err := f.syncDReadScan(syncDReuseMissing)
		syncDAssert(f.t, err == nil, "InspectOnlySuffices: miss under inspect only returned an error")
		f.expectReuseMiss(r, name+" miss")
		f.exec(name+": savepoint rollback failed", "ROLLBACK TO SAVEPOINT sync_d_inspect_only")
		r, err = f.syncDReadScan(syncDReuseConflict)
		syncDAssert(f.t, err == nil, "InspectOnlySuffices: hit under inspect only returned an error")
		f.expectReuseHit(r, 2, syncDReadFixtureStream, syncDReuseBody, syncDReuseSig, members, commit, name+" hit")
	}
	return ""
}

// syncDReadProbe calls sync_d_read with the conflict digest given in hex and
// returns the row for a SQLSTATE probe.
func (f syncDBindingFixture) syncDReadProbe(conflictHex string) *sql.Row {
	return f.tx.QueryRowContext(context.Background(), "SELECT found FROM sync_d_read($1,decode($2,'hex'),$3,$4,decode($5,'hex'))",
		f.account, syncDOp, f.xid, f.pid, conflictHex)
}

// expectMissAt reads syncDReuseMissing on a fixture where a refusal of that
// digest is stored for something other than this account, operation and key,
// and asserts the miss and its record.
func (f syncDBindingFixture) expectMissAt(name string) {
	f.t.Helper()
	f.ordinaryFirst(name)
	r, err := f.syncDReadScan(syncDReuseMissing)
	syncDAssert(f.t, err == nil, f.text(name+": reuse read returned an error"))
	f.expectReuseMiss(r, name)
	_, exact := f.capsuleKey("read_miss", syncDReuseReadMiss, name)
	syncDAssert(f.t, exact, f.text(name+": read_miss is not exactly what a miss of this digest records"))
}

// dropForeignKey drops the one foreign key of the fixture's table whose
// definition ends with the given references clause. PostgreSQL truncates
// long constraint names, so the name is looked up, not spelled.
func (f syncDBindingFixture) dropForeignKey(failure, table, references string) {
	f.t.Helper()
	var name string
	err := f.tx.QueryRowContext(context.Background(), `SELECT pg_catalog.string_agg(c.conname, ',')
		FROM pg_catalog.pg_constraint AS c WHERE c.conrelid = $1::regclass AND c.contype = 'f'
		  AND pg_catalog.pg_get_constraintdef(c.oid) LIKE '%' || $2`, table, references).Scan(&name)
	syncDAssert(f.t, err == nil && name != "" && !strings.Contains(name, ","), f.text(failure+": lookup"))
	f.exec(failure, "ALTER TABLE "+table+" DROP CONSTRAINT "+name)
}
