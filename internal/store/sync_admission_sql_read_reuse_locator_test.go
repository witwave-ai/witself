package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A79: a reuse read takes stream, ordinal and issuer locator from the stored
// refusal's own row; its member is the outbox row at that coordinate, which
// must be of the reuse kind and carry the refusal's digest (D0002 otherwise);
// the verifier row it pins, the chain it walks, the history it returns and the
// read_last it records are the refusal's own. SQL takes the row's columns as
// its writer stored them; that they agree with the signed body is the store
// process's comparison (A2), and no leaf here says otherwise.

const syncDReadReuseLocatorNames = `ReceiptStream OtherStreamOrdinal1 OtherStreamOrdinal2 OtherStreamOrdinal3 OtherSigningKey ` +
	`CoordinateNoMember CoordinateOrdinaryMember CoordinateOtherDigest CoordinateOtherStream DuplicateDigestEarlier ` +
	`TwoStreamsEachItself OtherStreamHitThenOtherRefused OtherStreamHitThenSame HistoryAfterHit OtherStreamFixedHexLiteral`

// syncDReadReuseLocatorPaths lists the leaves of syncDReadReuseLocatorNames and
// the lock leaf of the refusal's own verifier row.
const syncDReadReuseLocatorPaths = `
TestSyncDAdmissionSQL/Read/ReuseLocator/ReceiptStream
TestSyncDAdmissionSQL/Read/ReuseLocator/OtherStreamOrdinal1
TestSyncDAdmissionSQL/Read/ReuseLocator/OtherStreamOrdinal2
TestSyncDAdmissionSQL/Read/ReuseLocator/OtherStreamOrdinal3
TestSyncDAdmissionSQL/Read/ReuseLocator/OtherSigningKey
TestSyncDAdmissionSQL/Read/ReuseLocator/CoordinateNoMember
TestSyncDAdmissionSQL/Read/ReuseLocator/CoordinateOrdinaryMember
TestSyncDAdmissionSQL/Read/ReuseLocator/CoordinateOtherDigest
TestSyncDAdmissionSQL/Read/ReuseLocator/CoordinateOtherStream
TestSyncDAdmissionSQL/Read/ReuseLocator/DuplicateDigestEarlier
TestSyncDAdmissionSQL/Read/ReuseLocator/TwoStreamsEachItself
TestSyncDAdmissionSQL/Read/ReuseLocator/OtherStreamHitThenOtherRefused
TestSyncDAdmissionSQL/Read/ReuseLocator/OtherStreamHitThenSame
TestSyncDAdmissionSQL/Read/ReuseLocator/HistoryAfterHit
TestSyncDAdmissionSQL/Read/ReuseLocator/OtherStreamFixedHexLiteral
TestSyncDAdmissionSQL/Read/ReuseLocks/RefusalVerifierHistory`

// syncDOtherVerifierKey is the public key of the refusal issuer's verifier row;
// the receipt issuer's row holds syncDVerifierKey (55…), so an answer from the
// receipt's row is visible.
const syncDOtherVerifierKey = "7777777777777777777777777777777777777777777777777777777777777777"

// syncDOtherIssuerAt is a refusal locator on another stream that differs from
// the receipt's issuer in every field: identity, stream, signing key,
// incarnation (lifecycle 1, restore marker 66…) and authority epoch.
func syncDOtherIssuerAt(ordinal int64) syncDRefusalAt {
	return syncDRefusalAt{issuer: "fixture-other-issuer", stream: "fixture-other-stream", key: "fixture-other-key",
		marker: strings.Repeat("66", 16), epoch: `{"epoch":"1","scope":"account"}`, lifecycle: 1, ordinal: ordinal}
}

// seedOtherIssuer stores the other issuer's incarnation and its verifier row
// with syncDOtherVerifierKey, before the refusal that names them.
func (f syncDBindingFixture) seedOtherIssuer(failure string, at syncDRefusalAt) {
	f.t.Helper()
	if at.lifecycle != 0 || at.marker != syncDMarker {
		f.exec(failure+": other incarnation seed failed", `INSERT INTO sync_incarnations
			(account_id,lifecycle_epoch,restore_marker,allocation_id,transition_id,authority_installation,state)
			VALUES ($1,$2,decode($3,'hex'),decode(repeat('67',16),'hex'),decode(repeat('68',16),'hex'),'fixture','installed')`,
			f.account, at.lifecycle, at.marker)
	}
	f.verifierSeed(failure+": other verifier row seed failed", f.account, at.issuer, at.stream, at.key, syncDOtherVerifierKey, false)
}

// moveRefusal changes, as the owner, the coordinate the stored refusal of the
// digest names; nothing else of the row or of the outbox changes.
func (f syncDBindingFixture) moveRefusal(failure string, digest []byte, stream string, ordinal int64) {
	f.t.Helper()
	f.exec(failure+": refusal trigger disable failed", "ALTER TABLE sync_reuse_refusals DISABLE TRIGGER sync_evidence_immutable")
	f.exec(failure+": refusal move failed", `UPDATE sync_reuse_refusals SET authority_stream=$3, acceptance_ordinal=$4
		WHERE account_id=$1 AND operation_id=decode('`+syncDOp+`','hex') AND conflicting_commitment=$2`,
		f.account, digest, stream, ordinal)
}

// expectLocatorHit reads the default conflict after the ordinary read and
// asserts the hit at the refusal's own locator and the read_last it records.
func (f syncDBindingFixture) expectLocatorHit(name string, at syncDRefusalAt, members, commit []byte) {
	f.t.Helper()
	f.ordinaryFirst(name)
	f.expectRecords(syncDReuseOrdinaryReadLast, "", name+" after the ordinary read")
	r, err := f.syncDReadScan(syncDReuseConflict)
	syncDAssert(f.t, err == nil, f.text(name+": the reuse read of a refusal at its own locator returned an error"))
	f.expectReuseHitAt(r, at, syncDReuseBody, syncDReuseSig, members, commit, name)
	f.expectRecords(at.readLast(), "", name+" after the hit")
}

// syncDReadReuseLocatorLeaves runs TestSyncDAdmissionSQL/Read/ReuseLocator.
// Each call site owns its fatal text (A34); the parent rolls every leaf back.
func syncDReadReuseLocatorLeaves(f syncDBindingFixture, name string) string {
	switch name {
	case "TwoStreamsEachItself":
		f.twoStreamsEachItself(name)
		return ""
	case "HistoryAfterHit":
		f.historyAfterReuseHit(name)
		return ""
	}
	f.bind("inbound")
	switch name {
	case "ReceiptStream":
		at := syncDRefusalAtReceipt(syncDReadFixtureStream, 2)
		members, commit := f.seedReuse(name, syncDReuseSeed{})
		f.expectLocatorHit(name, at, members, commit)
	case "OtherStreamOrdinal1", "OtherStreamOrdinal2", "OtherStreamOrdinal3":
		at := syncDOtherIssuerAt(int64(name[len(name)-1] - '0'))
		f.seedOtherIssuer(name, at)
		members, commit := f.seedReuse(name, syncDReuseSeed{refusal: at})
		f.expectLocatorHit(name, at, members, commit)
	case "OtherSigningKey":
		// The same issuer, stream and incarnation as the receipt; only the
		// signing key differs, with its own verifier row.
		at := syncDRefusalAtReceipt(syncDReadFixtureStream, 2)
		at.key = "fixture-other-key"
		f.seedOtherIssuer(name, at)
		members, commit := f.seedReuse(name, syncDReuseSeed{refusal: at})
		f.expectLocatorHit(name, at, members, commit)
	case "CoordinateNoMember", "CoordinateOrdinaryMember":
		// The refusal's own member stands at ordinal 2; its row names
		// ordinal 3, where nothing stands, or ordinal 1, where the
		// operation's ordinary member stands.
		f.seedReuse(name, syncDReuseSeed{})
		ordinal := map[string]int64{"CoordinateNoMember": 3, "CoordinateOrdinaryMember": 1}[name]
		f.moveRefusal(name, mustHex(syncDReuseConflict), syncDReadFixtureStream, ordinal)
		f.ordinaryFirst(name)
		f.statement(func() *sql.Row { return f.syncDReadProbe(syncDReuseConflict) }, "D0002",
			name+": a refusal whose coordinate holds no member of the reuse kind with its digest was not refused D0002")
	case "CoordinateOtherDigest":
		// Two refusals: the earlier one's member at 2, this one's at 3. The
		// earlier row moves to 9 and this row to 2, where the earlier
		// refusal's member, of the reuse kind, carries another digest.
		f.seedReuse(name, syncDReuseSeed{ordinal: 3})
		digest, _, _ := syncDReuseEarlier(2)
		f.moveRefusal(name+" earlier", digest, syncDReadFixtureStream, 9)
		f.moveRefusal(name, mustHex(syncDReuseConflict), syncDReadFixtureStream, 2)
		f.ordinaryFirst(name)
		f.statement(func() *sql.Row { return f.syncDReadProbe(syncDReuseConflict) }, "D0002",
			"CoordinateOtherDigest: a refusal whose coordinate holds a member of another digest was not refused D0002")
	case "CoordinateOtherStream":
		// The member stands at ordinal 2 of the receipt's stream; the row
		// names ordinal 2 of another stream of the same issuer and key, where
		// nothing stands.
		f.seedReuse(name, syncDReuseSeed{})
		f.verifierSeed(name+": other stream verifier row seed failed", f.account, "fixture-issuer", "fixture-other-stream",
			"fixture-key", syncDOtherVerifierKey, false)
		f.moveRefusal(name, mustHex(syncDReuseConflict), "fixture-other-stream", 2)
		f.ordinaryFirst(name)
		f.statement(func() *sql.Row { return f.syncDReadProbe(syncDReuseConflict) }, "D0002",
			"CoordinateOtherStream: a refusal whose coordinate's stream holds no member was not refused D0002")
	case "DuplicateDigestEarlier":
		// A second member carrying the refusal's digest stands at ordinal 2,
		// before the row's own coordinate, 3, in the same chain: only the
		// coordinate tells the refusal's member apart.
		f.seedReuse(name, syncDReuseSeed{})
		at := syncDRefusalAtReceipt(syncDReadFixtureStream, 3)
		f.moveRefusal(name, mustHex(syncDReuseConflict), at.stream, at.ordinal)
		var second []byte
		err := f.tx.QueryRowContext(context.Background(), `SELECT prefix_commitment FROM sync_publication_outbox
			WHERE account_id=$1 AND issuer_stream=$2 AND through_ordinal=2`, f.account, at.stream).Scan(&second)
		syncDAssert(f.t, err == nil, "DuplicateDigestEarlier: the member at ordinal 2 could not be read back")
		members := prefixMembersFor(second, mustHex(syncDOp), mustHex(syncDReuseConflict), syncDReuseBody, syncDReuseSig, true)
		commit := f.seedReuseMember(name+": member at the row's coordinate", at.stream, at.ordinal, members)
		f.expectLocatorHit(name, at, members, commit)
	case "OtherStreamHitThenOtherRefused", "OtherStreamHitThenSame":
		// A76 (2) reads the member the recorded hit names, which now stands on
		// the refusal's own stream.
		at := syncDOtherIssuerAt(2)
		f.seedOtherIssuer(name, at)
		members, commit := f.seedReuse(name, syncDReuseSeed{refusal: at})
		f.expectLocatorHit(name, at, members, commit)
		if name == "OtherStreamHitThenOtherRefused" {
			f.statement(func() *sql.Row { return f.syncDReadProbe(syncDReuseMissing) }, "D0001",
				"OtherStreamHitThenOtherRefused: a reuse read of another digest after a hit on another stream was not refused D0001")
			f.expectRecords(at.readLast(), "", name+" after the refusal")
			break
		}
		r, err := f.syncDReadScan(syncDReuseConflict)
		syncDAssert(f.t, err == nil, "OtherStreamHitThenSame: the same hit again on another stream returned an error")
		f.expectReuseHitAt(r, at, syncDReuseBody, syncDReuseSig, members, commit, name+" again")
		f.expectRecords(at.readLast(), "", name+" after the second hit")
	case "OtherStreamFixedHexLiteral":
		f.otherStreamFixedHexLiteral(name)
	}
	return ""
}

// twoStreamsEachItself: two refusals of one operation on two streams, one at
// ordinal 1 of another issuer's stream and one at ordinal 2 of the receipt's
// stream, each read back as itself in its own binding.
func (f syncDBindingFixture) twoStreamsEachItself(name string) {
	f.t.Helper()
	at := syncDOtherIssuerAt(1)
	f.seedOtherIssuer(name, at)
	members, commit := f.seedReuse(name, syncDReuseSeed{refusal: at})
	second := syncDRefusalAtReceipt(syncDReadFixtureStream, 2)
	digest, body, sig := bytes.Repeat([]byte{0xd1}, 32), []byte{0x71}, bytes.Repeat([]byte{0xb1}, 64)
	f.seedRefusal(name+": second refusal", "fixture-comparison", digest, body, sig, second)
	ordinary := prefixMembersFor(make([]byte, 32), mustHex(syncDOp), mustHex(syncDReuseInput), []byte{0x99}, bytes.Repeat([]byte{0xaa}, 64), false)
	secondMembers := prefixMembersFor(prefixCommitFor(f.account, syncDReadFixtureStream, 1, ordinary), mustHex(syncDOp), digest, body, sig, true)
	secondCommit := f.seedReuseMember(name+": second refusal member", syncDReadFixtureStream, 2, secondMembers)
	f.exec(name+": first binding savepoint failed", "SAVEPOINT sync_d_first_binding")
	f.bind("inbound")
	f.expectLocatorHit(name+" first", at, members, commit)
	f.exec(name+": first binding rollback failed", "ROLLBACK TO SAVEPOINT sync_d_first_binding")
	f.controlCount(0, name+": the first binding outlived its rollback")
	f.bind("inbound")
	f.ordinaryFirst(name + " second")
	r, err := f.syncDReadScan(hex.EncodeToString(digest))
	syncDAssert(f.t, err == nil, "TwoStreamsEachItself: the second binding's reuse read returned an error")
	f.expectReuseHitAt(r, second, body, sig, secondMembers, secondCommit, name+" second")
	present, exact := f.capsuleKey("read_last", second.readLast(), name+" second")
	syncDAssert(f.t, present && exact, "TwoStreamsEachItself: the second binding did not record the second refusal's own locator")
}

// historyAfterReuseHit: piece 5's history lookup after a real reuse hit of a
// refusal on another issuer's stream answers for the refusal's own locator and
// refuses the receipt's. No test writes read_last; the reads record it.
func (f syncDBindingFixture) historyAfterReuseHit(name string) {
	f.t.Helper()
	f.bind("inbound")
	at := syncDOtherIssuerAt(2)
	f.seedOtherIssuer(name, at)
	members, commit := f.seedReuse(name, syncDReuseSeed{refusal: at})
	f.expectLocatorHit(name, at, members, commit)
	own, err := json.Marshal(at.history())
	syncDAssert(f.t, err == nil, "HistoryAfterHit: the refusal's locator could not be encoded")
	receipt, err := json.Marshal(syncDRefusalAtReceipt(syncDReadFixtureStream, 1).history())
	syncDAssert(f.t, err == nil, "HistoryAfterHit: the receipt's locator could not be encoded")
	f.verifierExpect("history", string(own), "1:true/"+syncDOtherVerifierKey+"/2026-01-01 00:00:00/-",
		"HistoryAfterHit: the history lookup for the refusal's own locator did not return its stored row")
	f.verifierRefused("history", string(receipt), "D0001",
		"HistoryAfterHit: the history lookup for the receipt's locator after a reuse hit was not refused D0001")
}

// otherStreamFixedHexLiteral (A69): the member and prefix commitment of a
// refusal at ordinal 2 of another issuer's stream, computed outside the
// package and the SQL from the contract's definition for one fixed input:
// account fixture.Read.ReuseLocator.OtherStreamFixedHexLiteral, stream
// fixture-other-stream, an earlier refusal of the operation at ordinal 1
// (previous 32 zero bytes, digest 32 bytes of e1, body 61, signature 64 bytes
// of c1), and the refusal at ordinal 2: digest 32 bytes of dd, body `"\{}` and
// a newline, signature bytes fb fc fd repeated. The report shows the
// computation.
func (f syncDBindingFixture) otherStreamFixedHexLiteral(name string) {
	f.t.Helper()
	body := []byte("\"\\{}\n")
	sig := make([]byte, 64)
	for i := range sig {
		sig[i] = byte(0xfb + i%3)
	}
	at := syncDOtherIssuerAt(2)
	f.seedOtherIssuer(name, at)
	f.seedReuse(name, syncDReuseSeed{body: body, sig: sig, refusal: at})
	f.ordinaryFirst(name)
	r, err := f.syncDReadScan(syncDReuseConflict)
	syncDAssert(f.t, err == nil && r.found, "OtherStreamFixedHexLiteral: the reuse read did not answer found")
	literalMembers := mustHex("0101" +
		syncDOtherStreamLiteralPrevious +
		"10101010101010101010101010101010" +
		"dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd" +
		syncDOtherStreamLiteralWire)
	literalCommit := mustHex(syncDOtherStreamLiteralCommit)
	syncDAssert(f.t, bytes.Equal(r.prefixMembers, literalMembers),
		"OtherStreamFixedHexLiteral: prefix_members differs from independently computed bytes")
	syncDAssert(f.t, bytes.Equal(r.prefixCommitment, literalCommit),
		"OtherStreamFixedHexLiteral: prefix_commitment differs from independently computed bytes")
}

// The literals of otherStreamFixedHexLiteral: the earlier member's commitment
// (the refusal member's previous prefix), the refusal's wire hash, and the
// refusal member's commitment.
const (
	syncDOtherStreamLiteralPrevious = "fa72f50098c379479a934c9fd91057b56dc94d3e64da26994f05773c0313b1e1"
	syncDOtherStreamLiteralWire     = "9e85a812f26047ef1fbeca06fee7d69a25589ee7c90c3948c22420a40d3dd861"
	syncDOtherStreamLiteralCommit   = "58b4d37c36a2746aabf2e1710ef71c1564f99bd9b03450168fd58a1e7c49886c"
)

// syncDReadReuseRefusalLockLeaf: a reuse hit pins the refusal issuer's own
// verifier row for share (A79, A72): a second session's FOR UPDATE NOWAIT and
// FOR NO KEY UPDATE NOWAIT are granted on it after the ordinary read and
// before the hit, refused while the reader is open after the hit, and granted
// after it ends. The receipt issuer's row is held from the ordinary read on.
func syncDReadReuseRefusalLockLeaf(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	site := "reuse lock RefusalVerifierHistory"
	account := "fixture.Read.ReuseLocks.RefusalVerifierHistory"
	at := syncDOtherIssuerAt(2)
	seed, err := db.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": seed transaction did not begin")
	defer func() { _ = seed.Rollback() }()
	syncDSeed(t, seed, site+" seed", account, account+".realm", account+".agent", "")
	sf := syncDBindingFixture{t: t, tx: seed, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	sf.seedOtherIssuer(site, at)
	sf.seedReuse(site, syncDReuseSeed{refusal: at})
	syncDAssert(t, seed.Commit() == nil, site+": seed commit failed")
	reader, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": reader connection unavailable")
	defer func() { _ = reader.Close() }()
	readerTx, err := reader.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	syncDAssert(t, err == nil, site+": reader transaction did not begin")
	defer func() { _ = readerTx.Rollback() }()
	rf := syncDBindingFixture{t: t, tx: readerTx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	rf.bind("inbound")
	rf.ordinaryFirst(site)
	other, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": second-session connection unavailable")
	defer func() { _ = other.Close() }()
	refusalRow := `account_id=$1 AND issuer_id='fixture-other-issuer' AND authority_stream='fixture-other-stream'
		AND signing_key_id='fixture-other-key'`
	receiptRow := syncDReuseLockRows["VerifierHistory"].where
	modes := []string{"FOR UPDATE NOWAIT", "FOR NO KEY UPDATE NOWAIT"}
	expect := func(stage, where, row, want string) {
		for _, mode := range modes {
			got, ok := syncDReuseAsk(ctx, other, "sync_verifier_history", where, mode, account)
			syncDAssert(t, ok && got == want, site+": "+row+" verifier row "+mode+" answered otherwise "+stage)
		}
	}
	expect("after the ordinary read", refusalRow, "refusal issuer's", "")
	expect("after the ordinary read", receiptRow, "receipt issuer's", "55P03")
	r, err := rf.syncDReadScan(syncDReuseConflict)
	syncDAssert(t, err == nil && r.found, site+": the reuse read did not answer found")
	expect("while the reader was open after the hit", refusalRow, "refusal issuer's", "55P03")
	expect("while the reader was open after the hit", receiptRow, "receipt issuer's", "55P03")
	syncDAssert(t, readerTx.Rollback() == nil, site+": reader rollback failed")
	expect("after the reader ended", refusalRow, "refusal issuer's", "")
	expect("after the reader ended", receiptRow, "receipt issuer's", "")
}
