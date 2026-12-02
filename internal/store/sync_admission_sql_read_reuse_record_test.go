package store

import (
	"bytes"
	"context"
	"database/sql"
	"strings"
)

// syncDReadReuseRecordNames are the leaves that prove what the reuse branch
// records against its real readers (A65): read_miss against sync_d_context's
// reuse dispatch, read_last against sync_d_check_prefix's stream guard on a
// stream that is not the open issuer's (A66); and the closed phase (A70).
// Every reuse read follows the binding's successful ordinary read (A76).
const syncDReadReuseRecordNames = `MissThenContextReuse HitThenContextDenied HistoricalOrdinal2 HistoricalOrdinal3 HistoricalOrdinal4 RefusedLeavesOrdinaryReadLast PhaseObservedRefused PhaseStagedRefused PhaseReservedRefused PhaseDoneRefused`

const syncDReadReuseRecordPaths = `
TestSyncDAdmissionSQL/Read/ReuseRecord/MissThenContextReuse
TestSyncDAdmissionSQL/Read/ReuseRecord/HitThenContextDenied
TestSyncDAdmissionSQL/Read/ReuseRecord/HistoricalOrdinal2
TestSyncDAdmissionSQL/Read/ReuseRecord/HistoricalOrdinal3
TestSyncDAdmissionSQL/Read/ReuseRecord/HistoricalOrdinal4
TestSyncDAdmissionSQL/Read/ReuseRecord/RefusedLeavesOrdinaryReadLast
TestSyncDAdmissionSQL/Read/ReuseRecord/PhaseObservedRefused
TestSyncDAdmissionSQL/Read/ReuseRecord/PhaseStagedRefused
TestSyncDAdmissionSQL/Read/ReuseRecord/PhaseReservedRefused
TestSyncDAdmissionSQL/Read/ReuseRecord/PhaseDoneRefused`

// syncDReadReuseRecordLeaves runs TestSyncDAdmissionSQL/Read/ReuseRecord.
func syncDReadReuseRecordLeaves(f syncDBindingFixture, name string) string {
	switch name {
	case "MissThenContextReuse", "HitThenContextDenied":
		// The binding is opened by the real sync_d_open on the terminal
		// fixture, so its disposition is the one the open derives.
		f.seedReuse(name, syncDReuseSeed{})
		f.realOpen = true
		f.bind("inbound")
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0001",
			name+": the context answered a terminal binding before any reuse read")
		f.ordinaryFirst(name)
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0001",
			name+": the context answered a terminal binding after the ordinary read only")
		if name == "HitThenContextDenied" {
			r, err := f.syncDReadScan(syncDReuseConflict)
			syncDAssert(f.t, err == nil && r.found, "HitThenContextDenied: the reuse hit did not answer found")
			f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0001",
				"HitThenContextDenied: the context answered after a hit, which records no miss")
			return ""
		}
		r, err := f.syncDReadScan(syncDReuseMissing)
		syncDAssert(f.t, err == nil && !r.found, "MissThenContextReuse: the reuse miss did not answer found false")
		f.syncDContextExpect(f.realm, f.agent, true, true, "MissThenContextReuse after the miss")
		// The answer came from the reuse dispatch: without the reuse right
		// the same call is refused.
		f.capability("preferences.d.reuse")
		f.statement(func() *sql.Row { return f.syncDContextCall(f.realm, f.agent) }, "D0001",
			"MissThenContextReuse: the context answered after the miss without the reuse right")
	case "HistoricalOrdinal2", "HistoricalOrdinal3", "HistoricalOrdinal4":
		// The receipt and its refusal are on a stream that is not the open
		// issuer's; the reuse read there at ordinal two to four walks the
		// chain through sync_d_check_prefix, whose stream guard accepts it
		// through the read_last of the ordinary read before it (A76) and of
		// the reuse read itself. Here the refusal row names the receipt's
		// stream and issuer, so its member stands on the receipt's stream;
		// a refusal at its own stream and issuer (A79) is read by the leaves
		// of ReuseLocator.
		ordinal := map[string]int64{"HistoricalOrdinal2": 2, "HistoricalOrdinal3": 3, "HistoricalOrdinal4": 4}[name]
		f.bind("inbound")
		members, commit := f.seedReuse(name, syncDReuseSeed{stream: syncDReadHistoricalStream, ordinal: ordinal})
		f.ordinaryFirst(name)
		r, err := f.syncDReadScan(syncDReuseConflict)
		syncDAssert(f.t, err == nil, f.text(name+": first reuse read on a historical stream returned an error"))
		f.expectReuseHit(r, ordinal, syncDReadHistoricalStream, syncDReuseBody, syncDReuseSig, members, commit, name)
		// The same digest again is answered again (A76): the hit's record is
		// looked up on the stream it names, not on the open issuer's.
		r, err = f.syncDReadScan(syncDReuseConflict)
		syncDAssert(f.t, err == nil, f.text(name+": the same reuse read again on a historical stream returned an error"))
		f.expectReuseHit(r, ordinal, syncDReadHistoricalStream, syncDReuseBody, syncDReuseSig, members, commit, name+" again")
		var got []byte
		err = f.tx.QueryRowContext(context.Background(), "SELECT sync_d_check_prefix($1,decode($2,'hex'),$3,$4,$5,$6)",
			f.account, syncDOp, f.xid, f.pid, syncDReadHistoricalStream, ordinal).Scan(&got)
		syncDAssert(f.t, err == nil && bytes.Equal(got, commit),
			f.text(name+": sync_d_check_prefix did not accept the stream the reuse read recorded"))
		f.statement(func() *sql.Row {
			return f.tx.QueryRowContext(context.Background(), "SELECT sync_d_check_prefix($1,decode($2,'hex'),$3,$4,'unrelated-stream',0)",
				f.account, syncDOp, f.xid, f.pid)
		}, "D0001", name+": sync_d_check_prefix accepted an unrelated stream after the reuse read")
	case "RefusedLeavesOrdinaryReadLast":
		// A refused reuse read leaves the record of the ordinary read before
		// it, exactly, once the caller rolls back to its savepoint.
		f.bind("inbound")
		f.seedReuse(name, syncDReuseSeed{stream: syncDReadHistoricalStream})
		f.ordinaryFirst(name)
		f.exec(name+": outbox trigger disable failed", "ALTER TABLE sync_publication_outbox DISABLE TRIGGER sync_evidence_immutable")
		f.exec(name+": commitment flip failed", `UPDATE sync_publication_outbox SET prefix_commitment=decode(repeat('55',32),'hex')
			WHERE account_id=$1 AND issuer_stream=$2 AND through_ordinal=2`, f.account, syncDReadHistoricalStream)
		f.exec(name+": savepoint failed", "SAVEPOINT sync_d_reuse_probe")
		_, err := f.syncDReadScan(syncDReuseConflict)
		syncDAssert(f.t, syncTestSQLState(err) == "D0002", "RefusedLeavesOrdinaryReadLast: a flipped reuse member did not refuse D0002")
		f.exec(name+": savepoint rollback failed", "ROLLBACK TO SAVEPOINT sync_d_reuse_probe")
		f.expectRecords(strings.Replace(syncDReuseOrdinaryReadLast, `"fixture-stream"`, `"`+syncDReadHistoricalStream+`"`, 1), "",
			"RefusedLeavesOrdinaryReadLast: after the rollback")
		f.exec(name+": savepoint release failed", "RELEASE SAVEPOINT sync_d_reuse_probe")
	default:
		// A70: on a fixture where the reuse read succeeds in `initial`, after
		// the ordinary read there (A76), the owner's change of the capsule's
		// phase is refused for both a hit and a miss. No routine of this cut
		// moves a phase.
		phase := map[string]string{"PhaseObservedRefused": "observed", "PhaseStagedRefused": "staged",
			"PhaseReservedRefused": "reserved", "PhaseDoneRefused": "done"}[name]
		f.bind("inbound")
		f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		f.patch(name+": phase patch failed", `{"phase":"`+phase+`"}`)
		f.statement(func() *sql.Row { return f.syncDReadProbe(syncDReuseConflict) }, "D0001",
			name+": a reuse hit in phase "+phase+" was not refused D0001")
		f.statement(func() *sql.Row { return f.syncDReadProbe(syncDReuseMissing) }, "D0001",
			name+": a reuse miss in phase "+phase+" was not refused D0001")
	}
	return ""
}
