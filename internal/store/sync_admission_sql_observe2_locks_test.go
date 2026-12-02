package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// Two-session leaves of the answers `absent` and `unavailable` (A54, A72,
// A86, A93). Locks: every row lock the new paths take is asked for by a second
// session in four NOWAIT modes while the caller is open and again after it
// committed (the completion trigger accepts the binding); the absence of the
// preference row is fenced by the agent's row: a second session's insert of
// that row waits while the caller is open and succeeds after it ended. Race:
// the preference row inserted or deleted while the call waits for the agent's
// row is seen by the call. Refused: every refusal this piece adds before the
// first lock, and the repeat, come without waiting for a held agent row. No
// leaf waits on a sleep: a wait is a bounded poll of pg_locks or a
// lock_timeout.

const (
	syncDObserve2LockNames    = `Absent Present`
	syncDObserve2RaceNames    = `Inserted Deleted HeldAbsent HeldPresent`
	syncDObserve2RefusedNames = `BasisCorrupt BasisCorruptRow RecordStatusOperation RecordAbsentOverCollision RecordAbsentWithoutAbsentBasis SourceRecordUnavailable RepeatAbsent RepeatUnavailable NullRealm`
)

// syncDObserve2Committed seeds the account as the first piece's lock leaves
// do; without present, the target's and the second agent's preference rows
// are removed again in a committed transaction.
func syncDObserve2Committed(ctx context.Context, t *testing.T, db *sql.DB, account, site string, present bool) {
	t.Helper()
	syncDObserveCommitted(ctx, t, db, account, site)
	if present {
		return
	}
	tx, err := db.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": preference removal did not begin")
	defer func() { _ = tx.Rollback() }()
	f := syncDBindingFixture{t: t, tx: tx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	f.observeToggleOriginal(false, site+": removal original right off failed")
	f.exec(site+": preference removal failed", "DELETE FROM agent_dashboard_preferences WHERE account_id=$1", account)
	f.observeToggleOriginal(true, site+": removal original right on failed")
	syncDAssert(t, tx.Commit() == nil, site+": preference removal did not commit")
}

// syncDObserve2Caller opens the caller's inbound binding that froze no
// collision on its own connection.
func syncDObserve2Caller(ctx context.Context, t *testing.T, db *sql.DB, account, site string) (syncDBindingFixture, *sql.Conn) {
	t.Helper()
	conn, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": caller connection unavailable")
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	syncDAssert(t, err == nil, site+": caller transaction did not begin")
	f := syncDBindingFixture{t: t, tx: tx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	f.observe2Open(nil, site)
	return f, conn
}

// syncDObserve2Insert inserts a preference row in a second session's own
// transaction under a lock_timeout, rolls it back, and returns the error.
func syncDObserve2Insert(ctx context.Context, probe *sql.Conn, account, agent string) error {
	tx, err := probe.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, "SET LOCAL lock_timeout = '1500ms'"); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE sync_writer_capabilities SET enabled=false WHERE account_id=$1 AND capability='preferences.put'", account); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO agent_dashboard_preferences (agent_id,account_id,realm_id,prefs)
		VALUES ($1,$2,$3,'{}')`, agent, account, account+".realm")
	return err
}

// syncDObserve2Fenced reports whether err is the lock timeout of the insert's
// foreign-key check on the agents table (the row the caller holds).
func syncDObserve2Fenced(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "55P03" && strings.Contains(pgErr.Where, `."agents"`) &&
		strings.Contains(pgErr.Where, "FOR KEY SHARE")
}

func syncDObserve2LockLeaves(t *testing.T, db *sql.DB, leaf func(*testing.T, string, func(*testing.T))) {
	t.Helper()
	t.Run("Locks", func(t *testing.T) {
		for _, name := range strings.Fields(syncDObserve2LockNames) {
			leaf(t, name, func(t *testing.T) { syncDObserve2LockLeaf(t, db, name) })
		}
	})
	t.Run("Race", func(t *testing.T) {
		for _, name := range strings.Fields(syncDObserve2RaceNames) {
			leaf(t, name, func(t *testing.T) { syncDObserve2RaceLeaf(t, db, name) })
		}
	})
	t.Run("Refused", func(t *testing.T) {
		for _, name := range strings.Fields(syncDObserve2RefusedNames) {
			leaf(t, name, func(t *testing.T) { syncDObserve2RefusedLeaf(t, db, name) })
		}
	})
}

// syncDObserve2LockLeaf: the caller observes `absent` (no preference row) or
// `unavailable` (the row present); a second session asks for every locked row
// in four modes, for the decoys, and for the absent row by an insert, while
// the caller is open and after it committed.
func syncDObserve2LockLeaf(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	site := "observe2 lock " + name
	account := "fixture.Observe2.Locks." + name
	present := name == "Present"
	syncDObserve2Committed(ctx, t, db, account, site, present)
	f, conn := syncDObserve2Caller(ctx, t, db, account, site)
	defer func() { _ = conn.Close() }()
	defer func() { _ = f.tx.Rollback() }()
	status := map[bool]string{false: "absent", true: "unavailable"}[present]
	f.observeAnswer(f.observeArgs("ordinary"), status, site+": the caller's observation was not answered "+status)
	f.expectRecord("ordinary", status, site)
	type lockedRow struct {
		row  syncDObserveRow
		held string
	}
	locked := []lockedRow{{syncDObserveAgentRow, "update"}}
	if present {
		locked = append(locked, lockedRow{syncDObservePrefRow, "update"})
	}
	locked = append(locked, lockedRow{syncDObserveIncarnationRow("original and issuing incarnation", syncDObserveKey{"0", syncDMarker}), "key share"},
		lockedRow{syncDObserveVerifyRow, "share"})
	probe, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": probe connection unavailable")
	defer func() { _ = probe.Close() }()
	for _, l := range locked {
		for i, req := range syncDObserveModes {
			syncDObserveAsk(ctx, t, probe, account, l.row, req, syncDObserveHeld[l.held][i],
				fmt.Sprintf("%s: %s asked %s while the caller was open did not get %q", site, l.row.name, req, syncDObserveHeld[l.held][i]))
		}
	}
	for _, row := range syncDObserveDecoys {
		// The other account's verifier is seeded only by the first piece's
		// lock leaves; the second preference row only with present.
		if row.name == "other-account verifier" || (row.name == "second preference" && !present) {
			continue
		}
		syncDObserveAsk(ctx, t, probe, account, row, "FOR UPDATE NOWAIT", "", site+": "+row.name+" was locked by the caller")
	}
	if !present {
		// A93: the absence is fenced by the agent's row the caller holds; the
		// second agent's row is not held, so its preference can be written.
		syncDAssert(t, syncDObserve2Fenced(syncDObserve2Insert(ctx, probe, account, f.agent)),
			site+": a second session's insert of the absent preference row did not wait for the caller's agent lock")
		syncDAssert(t, syncDObserve2Insert(ctx, probe, account, f.agent+".second") == nil,
			site+": a second session's insert of another agent's preference row was refused while the caller was open")
	}
	syncDAssert(t, f.tx.Commit() == nil, site+": the caller's binding that observed "+status+" did not commit")
	var left int
	err = db.QueryRowContext(ctx, "SELECT count(*) FROM sync_writer_capabilities WHERE account_id=$1 AND capability LIKE '$d/open/%'", account).Scan(&left)
	syncDAssert(t, err == nil && left == 0, site+": the completion trigger left the binding's control row")
	for _, l := range locked {
		for _, req := range syncDObserveModes {
			syncDObserveAsk(ctx, t, probe, account, l.row, req, "", site+": "+l.row.name+" asked "+req+" after the caller ended was not granted")
		}
	}
	if !present {
		syncDAssert(t, syncDObserve2Insert(ctx, probe, account, f.agent) == nil,
			site+": a second session's insert of the preference row failed after the caller ended")
	}
}

// syncDObserve2Waiting polls until the caller waits for the transaction of
// the holder's backend (the holder holds only the opened agent's row then).
func syncDObserve2Waiting(ctx context.Context, t *testing.T, db *sql.DB, pid, holderPid int, done <-chan error, fatal string) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			t.Fatalf("%s: the call returned before it waited (%v)", fatal, err != nil)
		case <-ctx.Done():
			t.Fatal(fatal + ": the call did not wait before the deadline")
		case <-tick.C:
			var waits bool
			err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM pg_locks AS w JOIN pg_locks AS h
				ON h.locktype = 'transactionid' AND h.transactionid = w.transactionid AND h.granted AND h.pid = $2
				WHERE w.pid = $1 AND w.locktype = 'transactionid' AND NOT w.granted)`, pid, holderPid).Scan(&waits)
			syncDAssert(t, err == nil, fatal+": lock lookup failed")
			if waits {
				return
			}
		}
	}
}

// syncDObserve2RaceLeaf (A93): a second session holds the opened agent's row;
// the caller's observe waits at the agent's lock; the second session then
// inserts the preference row (Inserted) or deletes it (Deleted), or changes
// nothing (Held*), and commits. The preference row is read by a statement
// after the agent's lock, so the call answers what was committed.
func syncDObserve2RaceLeaf(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	site := "observe2 race " + name
	account := "fixture.Observe2.Race." + name
	present := name == "Deleted" || name == "HeldPresent"
	syncDObserve2Committed(ctx, t, db, account, site, present)
	f, conn := syncDObserve2Caller(ctx, t, db, account, site)
	defer func() { _ = conn.Close() }()
	defer func() { _ = f.tx.Rollback() }()
	tx, err := db.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": changer transaction did not begin")
	defer func() { _ = tx.Rollback() }()
	holderPid := 0
	err = tx.QueryRowContext(ctx, "SELECT pg_backend_pid() FROM (SELECT 1 FROM agents WHERE id=$1 FOR UPDATE) AS h", f.agent).Scan(&holderPid)
	syncDAssert(t, err == nil && holderPid != 0, site+": the changer did not hold the agent's row")
	done := make(chan syncDObserveResult, 1)
	failed := make(chan error, 1)
	go func() {
		r, err := f.observeRows(f.observeArgs("ordinary"))
		if err != nil {
			failed <- err
			return
		}
		done <- r
	}()
	syncDObserve2Waiting(ctx, t, db, f.pid, holderPid, failed, site)
	g := syncDBindingFixture{t: t, tx: tx, account: account, realm: f.realm, agent: f.agent}
	switch name {
	case "Inserted":
		g.preferenceRow(f.agent, site)
	case "Deleted":
		g.observeToggleOriginal(false, site+": changer original right off failed")
		g.exec(site+": preference delete failed", "DELETE FROM agent_dashboard_preferences WHERE agent_id=$1", f.agent)
		g.observeToggleOriginal(true, site+": changer original right on failed")
	}
	syncDAssert(t, tx.Commit() == nil, site+": the change did not commit")
	want := map[string]string{"Inserted": "unavailable", "Deleted": "absent", "HeldAbsent": "absent", "HeldPresent": "unavailable"}[name]
	select {
	case r := <-done:
		syncDAssert(t, r.observed.Valid && r.observed.String == want && r.priorID == nil && r.priorEnvlpe == nil,
			site+": the call did not answer what the preference row was after the wait")
	case <-failed:
		t.Fatal(site + ": the call was refused after the wait")
	case <-ctx.Done():
		t.Fatal(site + ": the call did not return after the change committed")
	}
	f.expectRecord("ordinary", want, site)
}

// syncDObserve2RecordOf is a record of the leaf's opened target with the
// phase observed, as the owner writes it.
func syncDObserve2RecordOf(f syncDBindingFixture, purpose, status string) string {
	return fmt.Sprintf(`{"phase":"observed","observed":{"realm":%q,"agent":%q,"purpose":%q,"status":%q}}`,
		f.realm, f.agent, purpose, status)
}

// syncDObserve2RefusedLeaf: a holder keeps the opened agent's row FOR UPDATE
// (the caller's first lock); under a bounded lock_timeout the call is refused
// with the check's own SQLSTATE and message, or answered from the record,
// without waiting: a check placed after that lock would end in 55P03.
func syncDObserve2RefusedLeaf(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	site := "observe2 refused " + name
	account := "fixture.Observe2.Refused." + name
	syncDObserve2Committed(ctx, t, db, account, site, name == "BasisCorruptRow")
	var f syncDBindingFixture
	var conn *sql.Conn
	purpose := "ordinary"
	if name == "SourceRecordUnavailable" {
		purpose = "source"
		f, conn = syncDObserveCaller(ctx, t, db, account, "source", "", site, nil)
	} else {
		f, conn = syncDObserve2Caller(ctx, t, db, account, site)
	}
	defer func() { _ = conn.Close() }()
	defer func() { _ = f.tx.Rollback() }()
	state, message, answer := "D0003", "", ""
	a := f.observeArgs(purpose)
	switch name {
	case "NullRealm":
		// The sheet's order leaf: the first piece's Refused/TargetMissing
		// names a NULL agent; this one a NULL realm.
		a.realm = nil
		state, message = "D0001", syncDObsTargetNull
	case "BasisCorrupt", "BasisCorruptRow":
		f.patchPath(site+": basis patch failed", "{expected,basis,prior,kind}", `"deleted"`)
		message = syncDObsBasis
	case "RecordStatusOperation":
		f.patch(site+": record patch failed", syncDObserve2RecordOf(f, "ordinary", "operation"))
		message = syncDObsRecord
	case "RecordAbsentOverCollision":
		f.patch(site+": record patch failed", syncDObserve2RecordOf(f, "ordinary", "absent"))
		f.patchPath(site+": collision patch failed", "{collision}", "true")
		message = syncDObsNoCollision
	case "RecordAbsentWithoutAbsentBasis":
		f.patch(site+": record patch failed", syncDObserve2RecordOf(f, "ordinary", "absent"))
		f.patchPath(site+": prior patch failed", "{expected,basis,prior}", `{"kind":"operation","operation_id":"`+syncDOpenShapePriorID+`"}`)
		message = syncDObsNoAbsentBasis
	case "SourceRecordUnavailable":
		f.patch(site+": record patch failed", syncDObserve2RecordOf(f, "source", "unavailable"))
		f.patchPath(site+": collision patch failed", "{collision}", "false")
		message = syncDObsOutside
	case "RepeatAbsent", "RepeatUnavailable":
		// A82: the same call again is answered from the record without a
		// lock and without a write; the record is the owner's, in the shape
		// the routine writes.
		answer = strings.ToLower(strings.TrimPrefix(name, "Repeat"))
		f.patch(site+": record patch failed", syncDObserve2RecordOf(f, "ordinary", answer))
	default:
		t.Fatal("unknown observe2 refused leaf: " + name)
	}
	before := f.bindingRow(site + " before")
	holder, err := db.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": holder transaction did not begin")
	defer func() { _ = holder.Rollback() }()
	var locked int
	err = holder.QueryRowContext(ctx, "SELECT count(*) FROM (SELECT 1 FROM agents WHERE id=$1 FOR UPDATE) AS h", f.agent).Scan(&locked)
	syncDAssert(t, err == nil && locked == 1, site+": holder did not lock the agent's row")
	f.exec(site+": lock timeout failed", "SET LOCAL lock_timeout = '1500ms'")
	if answer != "" {
		r, err := f.observeRows(a)
		syncDAssert(t, err == nil && r.observed.String == answer && r.priorID == nil && r.priorEnvlpe == nil,
			site+": the repeated observation waited for a lock or was not answered from the record")
		syncDAssert(t, f.bindingRow(site+" after") == before, site+": the repeated observation wrote the binding")
		return
	}
	_, err = f.observeRows(a)
	code, text := syncDObserveError(err)
	syncDAssert(t, code == state && text == message, site+": the refusal was not raised before the first lock")
}
