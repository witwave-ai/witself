package store

import (
	"bytes"
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

// syncDReadReuseCommitPaths are the A68 leaves for the reuse branch: a
// binding that made its ordinary read and then a reuse miss (both records in
// its capsule), or then a reuse hit, ends with the real writer's records, at
// commit and with the constraint set immediate, and a changed immutable key
// is still refused after a reuse read. The A69 leaf pins one reuse member's
// bytes with literals. A binding reads one distinct reuse digest (A76).
const syncDReadReuseCommitPaths = `
TestSyncDAdmissionSQL/Read/ReuseCommit/CompletesAfterOrdinaryAndMiss
TestSyncDAdmissionSQL/Read/ReuseCommit/CompletesImmediateAfterOrdinaryAndMiss
TestSyncDAdmissionSQL/Read/ReuseCommit/CompletesAfterOrdinaryAndHit
TestSyncDAdmissionSQL/Read/ReuseCommit/ImmutableKeyChangeRefusedAfterReuse
TestSyncDAdmissionSQL/Read/ReuseCommit/FixedHexLiteral`

// syncDReadReuseCommitLeaves registers the leaves of syncDReadReuseCommitPaths.
func syncDReadReuseCommitLeaves(t *testing.T, db *sql.DB, leaf func(*testing.T, string, func(*testing.T))) {
	t.Helper()
	t.Run("ReuseCommit", func(t *testing.T) {
		for _, name := range strings.Fields("CompletesAfterOrdinaryAndMiss CompletesImmediateAfterOrdinaryAndMiss CompletesAfterOrdinaryAndHit ImmutableKeyChangeRefusedAfterReuse FixedHexLiteral") {
			leaf(t, name, func(t *testing.T) { syncDReadReuseCommitLeaf(t, db, name) })
		}
	})
}

// syncDReadReuseCommitLeaf runs one leaf in its own transaction on its own
// account and checks the committed row counts afterwards.
func syncDReadReuseCommitLeaf(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	account := "fixture.Read.ReuseCommit." + name
	if name == "FixedHexLiteral" {
		account = "fixture.Read.ReuseBytes.FixedHexLiteral"
	}
	conn, err := db.Conn(ctx)
	syncDAssert(t, err == nil, "reuse commit "+name+": connection unavailable")
	defer func() { _ = conn.Close() }()
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	syncDAssert(t, err == nil, "reuse commit "+name+": transaction did not begin")
	defer func() { _ = tx.Rollback() }()
	f := syncDBindingFixture{t: t, tx: tx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	syncDSeed(t, tx, "reuse commit "+name+" seed", f.account, f.realm, f.agent, "")
	f.bind("inbound")
	want := "0/1/0/0/0/0/1/2/1/0"
	switch name {
	case "CompletesAfterOrdinaryAndMiss", "CompletesImmediateAfterOrdinaryAndMiss", "CompletesAfterOrdinaryAndHit":
		f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		if name == "CompletesAfterOrdinaryAndHit" {
			r, err := f.syncDReadScan(syncDReuseConflict)
			syncDAssert(t, err == nil && r.found, name+": the reuse hit did not answer found")
			f.expectRecords(syncDReuseReadLast, "", name+" before the end")
		} else {
			r, err := f.syncDReadScan(syncDReuseMissing)
			syncDAssert(t, err == nil && !r.found, name+": the reuse miss did not answer found false")
			f.expectRecords(syncDReuseOrdinaryReadLast, syncDReuseReadMiss, name+" before the end")
		}
		if name == "CompletesImmediateAfterOrdinaryAndMiss" {
			_, err = tx.ExecContext(ctx, "SET CONSTRAINTS sync_d_binding_end IMMEDIATE")
			syncDAssert(t, err == nil, name+": the immediate completion refused a binding that read the ordinary record and a miss")
			f.controlCount(0, name+": the immediate completion did not remove the binding")
		}
		syncDAssert(t, tx.Commit() == nil, name+": commit refused a binding that made its reads")
	case "ImmutableKeyChangeRefusedAfterReuse":
		f.seedReuse(name, syncDReuseSeed{})
		f.ordinaryFirst(name)
		r, err := f.syncDReadScan(syncDReuseMissing)
		syncDAssert(t, err == nil && !r.found, name+": the reuse miss did not answer found false")
		f.patch(name+": realm tamper failed", `{"realm":"fixture.Read.ReuseCommit.tampered"}`)
		syncDAssert(t, syncTestSQLState(tx.Commit()) == "D0003", name+": a changed immutable key after a reuse read was not refused D0003")
		want = "0/0/0/0/0/0/0/0/0/0"
	case "FixedHexLiteral":
		// A69: expected bytes computed outside the package and the SQL, from
		// the contract's definition, for one fixed input: account
		// fixture.Read.ReuseBytes.FixedHexLiteral, stream fixture-bytes-stream,
		// the ordinary member at ordinal 1 (receipt body 99, signature 64
		// bytes of aa, input 32 bytes of cc), and the refusal at ordinal 2:
		// digest 32 bytes of dd, body `"\{}` and a newline, signature bytes
		// fb fc fd repeated (its base64 has + and /). The report shows the
		// computation.
		body := []byte("\"\\{}\n")
		sig := make([]byte, 64)
		for i := range sig {
			sig[i] = byte(0xfb + i%3)
		}
		f.seedReuse(name, syncDReuseSeed{stream: "fixture-bytes-stream", body: body, sig: sig})
		f.ordinaryFirst(name)
		r, err := f.syncDReadScan(syncDReuseConflict)
		syncDAssert(t, err == nil && r.found, "reuse bytes FixedHexLiteral: the reuse read did not answer found")
		literalMembers := mustHex("0101" +
			"095d4831c48a9b1e4b0b3253f0a224407b03b60a0175be9121ca2ca596a1dc4b" +
			"10101010101010101010101010101010" +
			"dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd" +
			"9e85a812f26047ef1fbeca06fee7d69a25589ee7c90c3948c22420a40d3dd861")
		literalCommit := mustHex("4706c12956592b89d61ae82de19ec9f0886eda588ba7a158e8159988d6116eb9")
		syncDAssert(t, bytes.Equal(r.prefixMembers, literalMembers),
			"reuse bytes FixedHexLiteral: prefix_members differs from independently computed bytes")
		syncDAssert(t, bytes.Equal(r.prefixCommitment, literalCommit),
			"reuse bytes FixedHexLiteral: prefix_commitment differs from independently computed bytes")
		syncDAssert(t, bytes.Equal(r.body, body) && bytes.Equal(r.signature, sig),
			"reuse bytes FixedHexLiteral: body or signature differs from the stored refusal")
		want = "0/0/0/0/0/0/0/0/0/0"
	}
	_ = tx.Rollback()
	var got string
	err = db.QueryRowContext(ctx, `SELECT concat_ws('/',
		(SELECT count(*) FROM sync_writer_capabilities WHERE account_id=$1 AND capability LIKE '$d/open/%'),
		(SELECT count(*) FROM sync_operations WHERE account_id=$1),
		(SELECT count(*) FROM sync_tx_admissions WHERE account_id=$1),
		(SELECT count(*) FROM sync_bundles WHERE account_id=$1),
		(SELECT count(*) FROM sync_bundle_operations WHERE account_id=$1),
		(SELECT count(*) FROM sync_finalized_counter WHERE account_id=$1),
		(SELECT count(*) FROM sync_receipts WHERE account_id=$1),
		(SELECT count(*) FROM sync_publication_outbox WHERE account_id=$1),
		(SELECT count(*) FROM sync_reuse_refusals WHERE account_id=$1),
		(SELECT count(*) FROM sync_acceptance_counter WHERE account_id=$1))`, f.account).Scan(&got)
	syncDAssert(t, err == nil, "reuse commit "+name+": committed-count probe failed")
	syncDAssert(t, got == want, "reuse commit "+name+": committed row counts "+got+" differ from "+want)
}
