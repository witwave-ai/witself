package store

import (
	"bytes"
	"database/sql"
	"encoding/hex"
)

// The order of a binding's reads (ruling A76). The contract: in the first
// phase an inbound binding reads "the scoped ordinary and then, after
// verifying that original, the one distinct reuse digest", and "reads do not
// authorize ... another distinct conflict". So: (1) a reuse read is refused
// unless the binding has a recorded last read, which only a successful
// ordinary read writes (or a reuse hit, which can only follow one); (2) a
// reuse read is refused after a reuse read of another digest, a recorded miss
// or a hit; (3) an ordinary read is refused after any reuse read. The same
// reuse digest again is answered again. After every step the leaves compare
// both records of the binding whole with literals; a refused step is probed
// inside a savepoint, so the records after it are the ones before it.

// syncDReuseOrdinaryReadLast is the read_last the ordinary read of the
// default reuse fixture records (its member at ordinal 1), as a whole value.
const syncDReuseOrdinaryReadLast = `{"branch":"ordinary","issuer_id":"fixture-issuer","authority_stream":"fixture-stream",` +
	`"signing_key_id":"fixture-key","issuer_lifecycle_epoch":"0","issuer_restore_marker":"` + syncDMarker + `",` +
	`"issuer_authority_epoch":{"epoch":"0","scope":"account"},"comparison_key_id":"fixture-comparison","ordinal":"1"}`

// syncDReuseReadLastAt3 is the read_last a hit of syncDReuseConflict records
// when seedReuse placed its member at ordinal 3.
const syncDReuseReadLastAt3 = `{"branch":"reuse","issuer_id":"fixture-issuer","authority_stream":"fixture-stream",` +
	`"signing_key_id":"fixture-key","issuer_lifecycle_epoch":"0","issuer_restore_marker":"` + syncDMarker + `",` +
	`"issuer_authority_epoch":{"epoch":"0","scope":"account"},"comparison_key_id":"fixture-comparison","ordinal":"3"}`

// syncDReuseFirstMiss is a second conflict digest no refusal is stored for.
const syncDReuseFirstMiss = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"

// syncDReuseReadMissFirst is the read_miss a miss of syncDReuseFirstMiss
// records on the default fixture.
const syncDReuseReadMissFirst = `{"conflict":"` + syncDReuseFirstMiss + `","original_input":"` + syncDReuseInput +
	`","comparison_key_id":"fixture-comparison"}`

const syncDReadReuseOrderNames = `OrdinaryThenHit OrdinaryThenMiss OrdinaryThenOrdinary HitThenSameHit MissThenSameMiss MissThenSameMissRewritesRecord ReuseFirstHitRefused ReuseFirstMissRefused ReuseAfterRefusedOrdinaryRefused MissThenOtherMissRefused MissThenOtherHitRefused HitThenOtherMissRefused HitThenOtherHitRefused HitThenOtherAccountMemberRefused HitThenOtherStreamMemberRefused MissThenOrdinaryRefused HitThenOrdinaryRefused`

const syncDReadReuseOrderPaths = `
TestSyncDAdmissionSQL/Read/ReuseOrder/OrdinaryThenHit
TestSyncDAdmissionSQL/Read/ReuseOrder/OrdinaryThenMiss
TestSyncDAdmissionSQL/Read/ReuseOrder/OrdinaryThenOrdinary
TestSyncDAdmissionSQL/Read/ReuseOrder/HitThenSameHit
TestSyncDAdmissionSQL/Read/ReuseOrder/MissThenSameMiss
TestSyncDAdmissionSQL/Read/ReuseOrder/MissThenSameMissRewritesRecord
TestSyncDAdmissionSQL/Read/ReuseOrder/ReuseFirstHitRefused
TestSyncDAdmissionSQL/Read/ReuseOrder/ReuseFirstMissRefused
TestSyncDAdmissionSQL/Read/ReuseOrder/ReuseAfterRefusedOrdinaryRefused
TestSyncDAdmissionSQL/Read/ReuseOrder/MissThenOtherMissRefused
TestSyncDAdmissionSQL/Read/ReuseOrder/MissThenOtherHitRefused
TestSyncDAdmissionSQL/Read/ReuseOrder/HitThenOtherMissRefused
TestSyncDAdmissionSQL/Read/ReuseOrder/HitThenOtherHitRefused
TestSyncDAdmissionSQL/Read/ReuseOrder/HitThenOtherAccountMemberRefused
TestSyncDAdmissionSQL/Read/ReuseOrder/HitThenOtherStreamMemberRefused
TestSyncDAdmissionSQL/Read/ReuseOrder/MissThenOrdinaryRefused
TestSyncDAdmissionSQL/Read/ReuseOrder/HitThenOrdinaryRefused`

// ordinaryFirst makes the binding's ordinary read on a reuse fixture, on which
// it succeeds, and checks that it recorded exactly the ordinary member's
// locator when the fixture is the default one (A76: every reuse read of these
// leaves follows a successful ordinary read).
func (f syncDBindingFixture) ordinaryFirst(failure string) {
	f.t.Helper()
	r, err := f.syncDReadScan("")
	syncDAssert(f.t, err == nil && r.found, f.text(failure+": the ordinary read before the reuse read did not answer found"))
}

// expectRecords compares the binding's two records whole with literals; an
// empty literal means the key is absent.
func (f syncDBindingFixture) expectRecords(last, miss, failure string) {
	f.t.Helper()
	for _, rec := range []struct{ key, want string }{{"read_last", last}, {"read_miss", miss}} {
		want := rec.want
		if want == "" {
			want = "{}"
		}
		present, exact := f.capsuleKey(rec.key, want, failure+" "+rec.key)
		if rec.want == "" {
			syncDAssert(f.t, !present, f.text(failure+": the binding carries "+rec.key+" where none belongs"))
		} else {
			syncDAssert(f.t, present && exact, f.text(failure+": "+rec.key+" is not exactly the expected record"))
		}
	}
}

// syncDReadReuseOrderLeaves runs TestSyncDAdmissionSQL/Read/ReuseOrder. Each
// call site owns its fatal text (A34); the parent rolls every leaf back.
func syncDReadReuseOrderLeaves(f syncDBindingFixture, name string) string {
	f.bind("inbound")
	switch name {
	case "OrdinaryThenHit":
		members, commit := f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		f.expectRecords(syncDReuseOrdinaryReadLast, "", name+" after the ordinary read")
		r, err := f.syncDReadScan(syncDReuseConflict)
		syncDAssert(f.t, err == nil, "OrdinaryThenHit: the hit after the ordinary read returned an error")
		f.expectReuseHit(r, 2, syncDReadFixtureStream, syncDReuseBody, syncDReuseSig, members, commit, name)
		f.expectRecords(syncDReuseReadLast, "", name+" after the hit")
	case "OrdinaryThenMiss":
		f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		f.expectRecords(syncDReuseOrdinaryReadLast, "", name+" after the ordinary read")
		r, err := f.syncDReadScan(syncDReuseMissing)
		syncDAssert(f.t, err == nil, "OrdinaryThenMiss: the miss after the ordinary read returned an error")
		f.expectReuseMiss(r, name)
		f.expectRecords(syncDReuseOrdinaryReadLast, syncDReuseReadMiss, name+" after the miss")
	case "OrdinaryThenOrdinary":
		f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name + " first")
		f.ordinaryFirst(name + " second")
		f.expectRecords(syncDReuseOrdinaryReadLast, "", name+" after two ordinary reads")
	case "HitThenSameHit":
		members, commit := f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		for _, step := range []string{" first hit", " second hit"} {
			r, err := f.syncDReadScan(syncDReuseConflict)
			syncDAssert(f.t, err == nil, "HitThenSameHit: a hit of the same digest returned an error")
			f.expectReuseHit(r, 2, syncDReadFixtureStream, syncDReuseBody, syncDReuseSig, members, commit, name+step)
			f.expectRecords(syncDReuseReadLast, "", name+" after the"+step)
		}
	case "MissThenSameMiss":
		f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		for _, step := range []string{" first miss", " second miss"} {
			r, err := f.syncDReadScan(syncDReuseMissing)
			syncDAssert(f.t, err == nil, "MissThenSameMiss: a miss of the same digest returned an error")
			f.expectReuseMiss(r, name+step)
			f.expectRecords(syncDReuseOrdinaryReadLast, syncDReuseReadMiss, name+" after the"+step)
		}
	case "MissThenSameMissRewritesRecord":
		// A recorded miss of the same digest whose other values are not the
		// ones this read derives (written by the owner, well formed) is
		// replaced whole by the record of the miss: the record is the
		// writer's, never a merge that keeps an older value.
		f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		f.patch(name+": read_miss patch failed", `{"read_miss":{"conflict":"`+syncDReuseMissing+
			`","original_input":"`+syncDReadGuardHex64+`","comparison_key_id":"fixture-other-comparison"}}`)
		r, err := f.syncDReadScan(syncDReuseMissing)
		syncDAssert(f.t, err == nil, "MissThenSameMissRewritesRecord: the miss of the recorded digest returned an error")
		f.expectReuseMiss(r, name)
		f.expectRecords(syncDReuseOrdinaryReadLast, syncDReuseReadMiss, name+" after the miss")
	case "ReuseFirstHitRefused", "ReuseFirstMissRefused":
		// (1) On a fixture where the ordinary read and both reuse reads
		// succeed, a reuse read that comes first is refused and records nothing.
		f.seedReuse(name, syncDReuseSeed{})
		conflict := map[string]string{"ReuseFirstHitRefused": syncDReuseConflict, "ReuseFirstMissRefused": syncDReuseMissing}[name]
		f.statement(func() *sql.Row { return f.syncDReadProbe(conflict) }, "D0001",
			name+": a reuse read before any ordinary read was not refused D0001")
		f.expectRecords("", "", name+" after the refusal")
	case "ReuseAfterRefusedOrdinaryRefused":
		// (1) The look's state Q1e, built by inserts only: a second ordinary
		// member of the operation makes the ordinary read contradictory
		// (D0002), while the refusal, its own member and the chain below it
		// are intact, so the reuse read would answer found. A refused
		// ordinary read records nothing, so the reuse read is refused.
		_, commit := f.seedReuse(name, syncDReuseSeed{})
		f.seedReuseMember(name+": second ordinary member", syncDReadFixtureStream, 3,
			prefixMembersFor(commit, mustHex(syncDOp), mustHex(syncDReuseInput), []byte{0x99}, bytes.Repeat([]byte{0xaa}, 64), false))
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
			"ReuseAfterRefusedOrdinaryRefused: the ordinary read of two ordinary members did not raise D0002")
		f.statement(func() *sql.Row { return f.syncDReadProbe(syncDReuseConflict) }, "D0001",
			"ReuseAfterRefusedOrdinaryRefused: a hit after a refused ordinary read was not refused D0001")
		f.statement(func() *sql.Row { return f.syncDReadProbe(syncDReuseMissing) }, "D0001",
			"ReuseAfterRefusedOrdinaryRefused: a miss after a refused ordinary read was not refused D0001")
		f.expectRecords("", "", name+" after the refusals")
	case "MissThenOtherMissRefused":
		// (2) The leaf that pinned a second miss replacing the first
		// (MissTwiceRecordsLatest) now pins its refusal.
		f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		r, err := f.syncDReadScan(syncDReuseFirstMiss)
		syncDAssert(f.t, err == nil && !r.found, "MissThenOtherMissRefused: the first miss did not answer found false")
		f.statement(func() *sql.Row { return f.syncDReadProbe(syncDReuseMissing) }, "D0001",
			"MissThenOtherMissRefused: a miss of another digest after a miss was not refused D0001")
		f.expectRecords(syncDReuseOrdinaryReadLast, syncDReuseReadMissFirst, name+" after the refusal")
	case "MissThenOtherHitRefused":
		f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		r, err := f.syncDReadScan(syncDReuseMissing)
		syncDAssert(f.t, err == nil && !r.found, "MissThenOtherHitRefused: the miss did not answer found false")
		f.statement(func() *sql.Row { return f.syncDReadProbe(syncDReuseConflict) }, "D0001",
			"MissThenOtherHitRefused: a hit of another digest after a miss was not refused D0001")
		f.expectRecords(syncDReuseOrdinaryReadLast, syncDReuseReadMiss, name+" after the refusal")
	case "HitThenOtherMissRefused":
		f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		r, err := f.syncDReadScan(syncDReuseConflict)
		syncDAssert(f.t, err == nil && r.found, "HitThenOtherMissRefused: the hit did not answer found")
		f.statement(func() *sql.Row { return f.syncDReadProbe(syncDReuseMissing) }, "D0001",
			"HitThenOtherMissRefused: a miss of another digest after a hit was not refused D0001")
		f.expectRecords(syncDReuseReadLast, "", name+" after the refusal")
	case "HitThenOtherHitRefused":
		// Two refusals of the operation, the earlier one's member at 2 on the
		// same stream: only the hit record's ordinal and digest tell them apart.
		f.seedReuse(name, syncDReuseSeed{ordinal: 3})
		f.ordinaryFirst(name)
		r, err := f.syncDReadScan(syncDReuseConflict)
		syncDAssert(f.t, err == nil && r.found, "HitThenOtherHitRefused: the hit did not answer found")
		digest, _, _ := syncDReuseEarlier(2)
		f.statement(func() *sql.Row { return f.syncDReadProbe(hex.EncodeToString(digest)) }, "D0001",
			"HitThenOtherHitRefused: a hit of the other stored refusal after a hit was not refused D0001")
		f.expectRecords(syncDReuseReadLastAt3, "", name+" after the refusal")
	case "HitThenOtherAccountMemberRefused", "HitThenOtherStreamMemberRefused":
		// A member carrying the other digest stands at the hit's ordinal on
		// the hit's stream of another account, or on another stream of this
		// account: only the record lookup's account or stream filter keeps it
		// from answering for the hit.
		f.seedReuse(name, syncDReuseSeed{})
		account, stream := f.account, "fixture-other-stream"
		if name == "HitThenOtherAccountMemberRefused" {
			peer := f
			peer.account, peer.realm, peer.agent, peer.site = f.account+".peer", f.realm+".peer", f.agent+".peer", "peer"
			syncDSeed(f.t, f.tx, name+" peer", peer.account, peer.realm, peer.agent, "")
			account, stream = peer.account, syncDReadFixtureStream
		}
		members := prefixMembersFor(make([]byte, 32), mustHex(syncDOp), mustHex(syncDReuseMissing), syncDReuseBody, syncDReuseSig, true)
		f.exec(name+": decoy member insert failed", `INSERT INTO sync_publication_outbox
			(account_id,issuer_stream,through_ordinal,prefix_commitment,prefix_members,operation_id,proof_kind,state)
			VALUES ($1,$2,2,$3,$4,NULL,'receipt','pending')`, account, stream, prefixCommitFor(account, stream, 2, members), members)
		f.ordinaryFirst(name)
		r, err := f.syncDReadScan(syncDReuseConflict)
		syncDAssert(f.t, err == nil && r.found, f.text(name+": the hit did not answer found"))
		f.statement(func() *sql.Row { return f.syncDReadProbe(syncDReuseMissing) }, "D0001",
			name+": a read of another digest after a hit was not refused D0001")
		f.expectRecords(syncDReuseReadLast, "", name+" after the refusal")
	case "MissThenOrdinaryRefused":
		// (3) An ordinary read after a reuse read would reopen rule (2).
		f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		r, err := f.syncDReadScan(syncDReuseMissing)
		syncDAssert(f.t, err == nil && !r.found, "MissThenOrdinaryRefused: the miss did not answer found false")
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0001",
			"MissThenOrdinaryRefused: an ordinary read after a miss was not refused D0001")
		f.expectRecords(syncDReuseOrdinaryReadLast, syncDReuseReadMiss, name+" after the refusal")
	case "HitThenOrdinaryRefused":
		f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		r, err := f.syncDReadScan(syncDReuseConflict)
		syncDAssert(f.t, err == nil && r.found, "HitThenOrdinaryRefused: the hit did not answer found")
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0001",
			"HitThenOrdinaryRefused: an ordinary read after a hit was not refused D0001")
		f.expectRecords(syncDReuseReadLast, "", name+" after the refusal")
	}
	return ""
}
