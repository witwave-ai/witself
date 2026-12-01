package store

import (
	"context"
	"database/sql"
	"time"
)

// syncDReadVerifierLockLeaves runs TestSyncDAdmissionSQL/Read/VerifierLocks.
// The rows must be committed so a second session can see them, so each leaf
// commits its own account (".committed") and binds it in a reader transaction
// on its own connection; the leaf's own account stays untouched. A second
// session that the test owns asks for the same row twice, FOR UPDATE NOWAIT and
// FOR NO KEY UPDATE NOWAIT, while the reader is open and after it ends (A72): a
// share lock refuses both, a key-share lock grants the second, so the mode is
// pinned and not only the presence. NOWAIT bounds the wait, no sleep is the proof.
func syncDReadVerifierLockLeaves(f syncDBindingFixture, name string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	account := f.account + ".committed"
	seed, err := f.db.BeginTx(ctx, nil)
	syncDAssert(f.t, err == nil, name+": committed seed transaction did not begin")
	defer func() { _ = seed.Rollback() }()
	syncDSeed(f.t, seed, name+" committed fixture", account, account+".realm", account+".agent", "")
	for _, stream := range []string{"fixture-stream", "fixture-rls"} {
		_, err = seed.ExecContext(ctx, `INSERT INTO sync_verifier_history
			(account_id,issuer_id,authority_stream,signing_key_id,public_key,valid_from)
			VALUES ($1,'fixture-issuer',$2,'fixture-key',decode($3,'hex'),'2026-01-01T00:00:00Z')`, account, stream, syncDVerifierKey)
		syncDAssert(f.t, err == nil, name+": committed verifier row seed failed")
	}
	syncDAssert(f.t, seed.Commit() == nil, name+": committed seed transaction did not commit")

	conn, err := f.db.Conn(ctx)
	syncDAssert(f.t, err == nil, name+": reader connection unavailable")
	defer func() { _ = conn.Close() }()
	reader, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	syncDAssert(f.t, err == nil, name+": reader transaction did not begin")
	defer func() { _ = reader.Rollback() }()
	r := syncDBindingFixture{db: f.db, t: f.t, tx: reader, account: account, realm: account + ".realm", agent: account + ".agent", site: name + " reader"}
	r.bind("inbound")
	stream := "fixture-stream"
	if name == "VerifierRowHistory" {
		stream = "fixture-rls"
		r.patch("read_last patch failed", readLastGood())
		r.verifierExpect("history", syncDVerifierJSON(syncDVerifierLocator()), syncDVerifierFound, "history lookup did not return its stored row")
	} else {
		// The owner's change of the capsule reaches observed, where the issuance lookup holds its lock (A70).
		r.patch("observed phase patch failed", `{"phase":"observed"}`)
		r.verifierExpect("issue", syncDVerifierJSON(syncDVerifierIssuer()), syncDVerifierFound, "issuance lookup did not return its stored row")
	}

	peer := func(statement string, args ...any) error {
		tx, err := f.db.BeginTx(ctx, nil)
		syncDAssert(f.t, err == nil, name+": second session did not begin")
		defer func() { _ = tx.Rollback() }()
		_, err = tx.ExecContext(ctx, statement, args...)
		return err
	}
	const verifierRow = `SELECT FROM sync_verifier_history WHERE account_id=$1 AND issuer_id='fixture-issuer'
		AND authority_stream=$2 AND signing_key_id='fixture-key' `
	const incarnationRow = `SELECT FROM sync_incarnations WHERE account_id=$1 AND lifecycle_epoch=0
		AND restore_marker=decode($2,'hex') `
	const forUpdate, forNoKeyUpdate = "FOR UPDATE NOWAIT", "FOR NO KEY UPDATE NOWAIT"
	switch name {
	case "VerifierRowIssue", "VerifierRowHistory":
		syncDAssert(f.t, syncTestSQLState(peer(verifierRow+forUpdate, account, stream)) == "55P03",
			name+": the verifier row was not refused FOR UPDATE while the reader was open")
		syncDAssert(f.t, syncTestSQLState(peer(verifierRow+forNoKeyUpdate, account, stream)) == "55P03",
			name+": the verifier row was not refused FOR NO KEY UPDATE while the reader was open")
		syncDAssert(f.t, reader.Rollback() == nil, name+": reader transaction did not end")
		syncDAssert(f.t, peer(verifierRow+forUpdate, account, stream) == nil,
			name+": the verifier row was not granted FOR UPDATE after the reader ended")
		syncDAssert(f.t, peer(verifierRow+forNoKeyUpdate, account, stream) == nil,
			name+": the verifier row was not granted FOR NO KEY UPDATE after the reader ended")
	case "IncarnationUnlocked":
		// A57: the lookup takes no lock on the incarnation, and the row cannot
		// change under the open binding: its own triggers refuse UPDATE and DELETE.
		syncDAssert(f.t, peer(incarnationRow+forUpdate, account, syncDMarker) == nil,
			"IncarnationUnlocked: the lookup unexpectedly locked the incarnation row against FOR UPDATE")
		syncDAssert(f.t, peer(incarnationRow+forNoKeyUpdate, account, syncDMarker) == nil,
			"IncarnationUnlocked: the lookup unexpectedly locked the incarnation row against FOR NO KEY UPDATE")
		syncDAssert(f.t, syncTestSQLState(peer(`UPDATE sync_incarnations SET state=state
			WHERE account_id=$1 AND lifecycle_epoch=0`, account)) == "23514",
			"IncarnationUnlocked: the incarnation row could be updated under an open binding")
		syncDAssert(f.t, syncTestSQLState(peer(`DELETE FROM sync_incarnations WHERE account_id=$1`, account)) == "23514",
			"IncarnationUnlocked: the incarnation row could be deleted under an open binding")
	default:
		f.t.Fatal("unknown verifier lock leaf " + name)
	}
	return ""
}
