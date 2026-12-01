package store

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"
)

// syncDReadOrdinaryCommitPaths is the A68 leaf set: a binding that has read
// must be able to end. One leaf proves the completion trigger accepts a
// capsule carrying `read_last`; another proves a changed immutable key is
// still refused after a read.
const syncDReadOrdinaryCommitPaths = `
TestSyncDAdmissionSQL/Read/OrdinaryCommit/CompletesWithReadLast
TestSyncDAdmissionSQL/Read/OrdinaryCommit/CompletesImmediateAfterRead
TestSyncDAdmissionSQL/Read/OrdinaryCommit/ImmutableKeyChangeRefusedAfterRead
TestSyncDAdmissionSQL/Read/OrdinaryCommit/MutableReadLastAdditionAccepted
TestSyncDAdmissionSQL/Read/OrdinaryCommit/MutableReadMissAdditionAccepted`

// syncDReadOrdinaryCommitLeaves registers A68 leaves. Each leaf opens an
// inbound binding on its own account, performs an ordinary read, and then
// ends the transaction the way the binding cut's Phase/Initial leaf
// (internal/store/sync_admission_sql_test.go:384-410) ends one that
// completes — f.tx.Commit() with the capsule at phase='initial'.
func syncDReadOrdinaryCommitLeaves(t *testing.T, db *sql.DB, leaf func(*testing.T, string, func(*testing.T))) {
	t.Helper()
	t.Run("OrdinaryCommit", func(t *testing.T) {
		for _, name := range strings.Fields("CompletesWithReadLast CompletesImmediateAfterRead ImmutableKeyChangeRefusedAfterRead MutableReadLastAdditionAccepted MutableReadMissAdditionAccepted") {
			leaf(t, name, func(t *testing.T) { syncDReadOrdinaryCommitLeaf(t, db, name) })
		}
	})
}

// syncDReadOrdinaryCommitLeaf runs one A68 leaf. The transaction is
// committed inside this function (not rolled back by a runGroup), matching
// the binding cut's own tests of a completing transaction.
func syncDReadOrdinaryCommitLeaf(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	account := "fixture.Read.OrdinaryCommit." + name
	conn, err := db.Conn(ctx)
	syncDAssert(t, err == nil, "ordinary commit "+name+": connection unavailable")
	defer func() { _ = conn.Close() }()
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	syncDAssert(t, err == nil, "ordinary commit "+name+": transaction did not begin")
	f := syncDBindingFixture{t: t, tx: tx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	syncDSeed(t, tx, "ordinary commit "+name+" seed", f.account, f.realm, f.agent, "")
	f.bind("inbound")
	f.seedTerminalOrdinary(name, 1, syncDReadOrdinal1Previous)
	switch name {
	case "CompletesWithReadLast", "MutableReadLastAdditionAccepted":
		// A68 primary: perform an ordinary read (writes read_last) then
		// commit. The deferred sync_d_binding_end constraint trigger is
		// still registered; mutable_keys includes `read_last` so the
		// identity guard strips it before comparing capsule shape.
		_, err = tx.ExecContext(ctx, "SELECT found FROM sync_d_read($1,decode($2,'hex'),$3,$4,NULL)",
			f.account, syncDOp, f.xid, f.pid)
		syncDAssert(t, err == nil, name+": sync_d_read returned an error")
		err = tx.Commit()
		syncDAssert(t, err == nil, name+": commit refused a binding that read")
	case "MutableReadMissAdditionAccepted":
		// Simulate what piece 4's sync_d_read reuse branch will do: add a
		// `read_miss` key to the capsule's manifest_version. The completion
		// trigger must accept it because `read_miss` is in the mutable_keys
		// list as well (A68's list, both new elements). The leaf is a
		// precursor-coverage probe for piece 4.
		f.patch(name+": read_miss patch failed",
			`{"read_miss":{"conflict":"`+strings.Repeat("ab", 32)+`","original_input":"`+
				strings.Repeat("cd", 32)+`","comparison_key_id":"ck-v1"}}`)
		err = tx.Commit()
		syncDAssert(t, err == nil, name+": commit refused a binding that added read_miss")
	case "CompletesImmediateAfterRead":
		// A68 variant: a read-then-SET-CONSTRAINTS-IMMEDIATE firing the
		// completion trigger immediately. The trigger evaluates NOW rather
		// than at commit, exercising the same identity guard on the
		// read_last-carrying capsule.
		_, err = tx.ExecContext(ctx, "SELECT found FROM sync_d_read($1,decode($2,'hex'),$3,$4,NULL)",
			f.account, syncDOp, f.xid, f.pid)
		syncDAssert(t, err == nil, name+": sync_d_read returned an error")
		_, err = tx.ExecContext(ctx, "SET CONSTRAINTS sync_d_binding_end IMMEDIATE")
		syncDAssert(t, err == nil, name+": immediate cleanup refused a binding that read")
		err = tx.Commit()
		syncDAssert(t, err == nil, name+": commit after immediate cleanup failed")
	case "ImmutableKeyChangeRefusedAfterRead":
		// A68 integrity: changing an immutable key in the capsule AFTER a
		// read must still be refused by the completion trigger. The test
		// reads (writes read_last), then rewrites the capsule's `account`
		// field (not in mutable_keys), and expects the commit to refuse
		// D0003 — the same guard that caught a tampered immutable key in
		// piece 1 still fires with the mutable-keys list extended.
		_, err = tx.ExecContext(ctx, "SELECT found FROM sync_d_read($1,decode($2,'hex'),$3,$4,NULL)",
			f.account, syncDOp, f.xid, f.pid)
		syncDAssert(t, err == nil, name+": sync_d_read returned an error")
		f.patch(name+": account tamper failed",
			`{"account":"fixture.Read.OrdinaryCommit.ImmutableKeyChangeRefusedAfterRead.tampered"}`)
		err = tx.Commit()
		syncDAssert(t, syncTestSQLState(err) == "D0003",
			name+": tampered immutable key was not refused D0003")
	}
	// Match the runGroup's post-transaction commit-count probe (the Read
	// parent's runGroup does this for every rollback-based leaf; this leaf
	// does its own commit, so verify the committed state matches what the
	// Read parent's visited-set census expects: open rows are 0 (cleanup
	// trigger deleted the control row for a successful commit; for the
	// D0003 refusal the whole tx rolled back so again 0), everything else
	// is 0 for the refused case or matches the seeded fixture for the
	// success case.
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
	syncDAssert(t, err == nil, "ordinary commit "+name+": committed-count probe failed")
	var want string
	switch name {
	case "CompletesWithReadLast", "CompletesImmediateAfterRead", "MutableReadLastAdditionAccepted", "MutableReadMissAdditionAccepted":
		want = "0/1/0/0/0/0/1/1/0/0"
	default:
		want = "0/0/0/0/0/0/0/0/0/0"
	}
	syncDAssert(t, got == want, "ordinary commit "+name+": committed row counts "+got+" differ from "+want)
}
