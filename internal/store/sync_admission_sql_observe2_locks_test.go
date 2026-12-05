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
// A86, A93, A103). Locks: every row lock the new paths take is asked for by a
// second session in four NOWAIT modes while the caller is open and again after
// it committed (the completion trigger accepts the binding, and nothing of it
// is kept); the absence of the preference row is fenced by the agent's row: a
// second session's insert of that row waits while the caller is open and
// succeeds after it ended. Race: the preference row inserted or deleted while
// the call waits for the agent's row is seen by the call. A leaf whose name
// begins with a prior kind (Operation, Baseline, NullBasis) opens with that
// declared prior instead of the absent one: A103 answers `absent` for a
// missing row whatever the prior. Refused: every refusal this piece adds
// before the first lock, and the repeat, come without waiting for a held agent
// row. No leaf waits on a sleep: a wait is a bounded poll of pg_locks or a
// lock_timeout.

const (
	syncDObserve2LockNames    = `Absent Present OperationAbsent BaselineAbsent NullBasisAbsent`
	syncDObserve2RaceNames    = `Inserted Deleted HeldAbsent HeldPresent OperationInserted OperationDeleted OperationHeldAbsent`
	syncDObserve2RefusedNames = `BasisCorrupt BasisCorruptRow RecordStatusOperation RecordAbsentOverCollision SourceRecordUnavailable RepeatAbsent RepeatUnavailable RepeatAbsentOverOperationBasis NullRealm`
)

// syncDObserve2Prior splits a two-session leaf's name into the declared prior
// it opens with (a Basis table entry; none: the absent prior), the rest, and
// what the opening must then have frozen: the kind of the basis's prior, or
// "null" for the JSON null basis. The frozen kind is written here by name and
// not taken from the table, so syncDObserve2Caller catches an entry that is
// dropped or mapped to another kind: the leaf would otherwise open with
// another prior and pass as a copy of another leaf.
func syncDObserve2Prior(t *testing.T, name string) (string, func(*syncDOpenInput), string) {
	t.Helper()
	for _, declared := range [][2]string{{"Operation", "operation"}, {"Baseline", "baseline"}, {"NullBasis", "null"}} {
		if rest, ok := strings.CutPrefix(name, declared[0]); ok {
			for _, s := range syncDObserve2Shapes {
				if s.name == declared[0] && s.set != nil {
					return rest, s.set, declared[1]
				}
			}
			syncDAssert(t, false, "observe2: the basis table has no entry for the declared prior of "+name)
		}
	}
	return name, nil, "absent"
}

// syncDObserve2Durable counts what a binding of the account could keep after
// its commit: the control row, an operation of the bound identifier, receipts,
// journal touches, bundles, reuse refusals, and every operation of the account
// (the committed seed's two competitors).
func syncDObserve2Durable(ctx context.Context, t *testing.T, db *sql.DB, account, site string) string {
	t.Helper()
	var got string
	err := db.QueryRowContext(ctx, `SELECT concat_ws('/',
		(SELECT count(*) FROM sync_writer_capabilities WHERE account_id=$1 AND capability LIKE '$d/open/%'),
		(SELECT count(*) FROM sync_operations WHERE account_id=$1 AND operation_id=decode($2,'hex')),
		(SELECT count(*) FROM sync_receipts WHERE account_id=$1),
		(SELECT count(*) FROM sync_tx_touches WHERE account_id=$1),
		(SELECT count(*) FROM sync_bundles WHERE account_id=$1),
		(SELECT count(*) FROM sync_reuse_refusals WHERE account_id=$1),
		(SELECT count(*) FROM sync_operations WHERE account_id=$1))`, account, syncDOp).Scan(&got)
	syncDAssert(t, err == nil, site+": durable row counts unavailable")
	return got
}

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
// collision on its own connection, with the declared prior set changes (nil:
// the absent prior), and requires the capsule to hold the prior of that kind.
func syncDObserve2Caller(ctx context.Context, t *testing.T, db *sql.DB, account, site string,
	set func(*syncDOpenInput), kind string) (syncDBindingFixture, *sql.Conn) {
	t.Helper()
	conn, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": caller connection unavailable")
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	syncDAssert(t, err == nil, site+": caller transaction did not begin")
	f := syncDBindingFixture{t: t, tx: tx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	f.observe2Open(set, site)
	var frozen sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT CASE WHEN manifest_version::jsonb #> '{expected,basis}' = 'null'::jsonb THEN 'null'
		ELSE manifest_version::jsonb #>> '{expected,basis,prior,kind}' END FROM sync_writer_capabilities
		WHERE account_id=$1 AND principal=session_user AND NOT enabled AND capability LIKE '$d/open/%'`, account).Scan(&frozen)
	syncDAssert(t, err == nil, site+": capsule lookup failed")
	syncDAssert(t, frozen.Valid && frozen.String == kind, site+": the opening did not freeze the prior the leaf declares")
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

// syncDObserve2LockLeaf: the caller observes `absent` (no preference row,
// whatever the declared prior, A103) or `unavailable` (the row present), and
// the same call again is answered from the record; a second session asks for
// every locked row in four modes, for the decoys, and for the absent row by an
// insert, while the caller is open and after it committed; the commit is
// accepted and keeps nothing of the binding.
func syncDObserve2LockLeaf(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	site := "observe2 lock " + name
	account := "fixture.Observe2.Locks." + name
	rest, set, kind := syncDObserve2Prior(t, name)
	// The name is its declared prior and then one of this leaf's two cases: a
	// name the helper did not cut would otherwise run as the absent case.
	syncDAssert(t, rest == "Absent" || rest == "Present", site+": the lock leaf name has no known case after its declared prior")
	present := rest == "Present"
	syncDObserve2Committed(ctx, t, db, account, site, present)
	durable := syncDObserve2Durable(ctx, t, db, account, site+" before")
	syncDAssert(t, durable == "0/0/0/0/0/0/2", site+": the committed seed is not the expected one")
	f, conn := syncDObserve2Caller(ctx, t, db, account, site, set, kind)
	defer func() { _ = conn.Close() }()
	defer func() { _ = f.tx.Rollback() }()
	status := map[bool]string{false: "absent", true: "unavailable"}[present]
	f.observeAnswer(f.observeArgs("ordinary"), status, site+": the caller's observation was not answered "+status)
	f.expectRecord("ordinary", status, site)
	f.observe2Repeat(f.observeArgs("ordinary"), status, site+": the caller's same observation again was not answered "+status+" from the record")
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
	syncDAssert(t, syncDObserve2Durable(ctx, t, db, account, site+" after") == durable,
		site+": the commit of a binding that observed "+status+" kept an operation, receipt, touch, bundle or refusal")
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
	rest, set, kind := syncDObserve2Prior(t, name)
	want, known := map[string]string{"Inserted": "unavailable", "Deleted": "absent", "HeldAbsent": "absent", "HeldPresent": "unavailable"}[rest]
	syncDAssert(t, known, site+": the race leaf name has no known case after its declared prior")
	present := rest == "Deleted" || rest == "HeldPresent"
	syncDObserve2Committed(ctx, t, db, account, site, present)
	f, conn := syncDObserve2Caller(ctx, t, db, account, site, set, kind)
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
	switch rest {
	case "Inserted":
		g.preferenceRow(f.agent, site)
	case "Deleted":
		g.observeToggleOriginal(false, site+": changer original right off failed")
		g.exec(site+": preference delete failed", "DELETE FROM agent_dashboard_preferences WHERE agent_id=$1", f.agent)
		g.observeToggleOriginal(true, site+": changer original right on failed")
	}
	syncDAssert(t, tx.Commit() == nil, site+": the change did not commit")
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
		// The frozen kind is read from the leaf's name and the set from the
		// table, apart: a leaf that loses either one fails the caller's
		// capsule check instead of running as a copy of an absent-prior leaf.
		set, kind := (func(*syncDOpenInput))(nil), "absent"
		if strings.HasSuffix(name, "OverOperationBasis") {
			kind = "operation"
		}
		if name == "RepeatAbsentOverOperationBasis" {
			_, set, _ = syncDObserve2Prior(t, "Operation")
		}
		f, conn = syncDObserve2Caller(ctx, t, db, account, site, set, kind)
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
	case "RepeatAbsentOverOperationBasis":
		// A103 withdrew A94's rule: the binding is opened with a declared
		// operation prior and the record `absent` is the one a real call
		// writes over it (Locks/OperationAbsent); the same call again is
		// answered from the record, without a lock, as RepeatAbsent is.
		answer = "absent"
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
