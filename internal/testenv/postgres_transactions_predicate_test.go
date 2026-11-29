package testenv

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestPostgresTransactionGuardRetainedPredicateLock(t *testing.T) {
	dsn := RequirePostgres(t)
	for attempt := 1; attempt <= 5; attempt++ {
		var proved bool
		if !t.Run(fmt.Sprintf("attempt_%d", attempt), func(t *testing.T) {
			proved = testRetainedPredicateLock(t, dsn)
		}) || proved {
			return
		}
	}
	t.Skip("NOT RUN could not keep the retained SIReadLock under the reader PID")
}

// PostgreSQL can transfer a committed reader's predicate lock to a shared
// owner while the overlap is still open. Retry only when that control is lost.
func testRetainedPredicateLock(t *testing.T, dsn string) bool {
	t.Helper()
	writer := proofConnection(t, dsn)
	name := idleFixtureTable(t, writer)
	table := name + ".items"
	read := "SELECT i FROM " + table
	ctx := t.Context()

	// The older serializable transaction retains its snapshot until the
	// connection closes. That keeps the younger reader's predicate lock alive
	// after commit, while its ordinary AccessShareLock has been released.
	overlap := proofConnection(t, dsn)
	if _, err := overlap.Exec(ctx, "SET application_name = 'flake70_overlap'; BEGIN ISOLATION LEVEL SERIALIZABLE; "+read); err != nil {
		t.Fatal("overlapping serializable read failed")
	}
	holder := postgresHeldClient(t, dsn)
	if _, err := holder.Exec(ctx, "LISTEN "+name); err != nil {
		t.Fatal("serializable reader could not listen")
	}
	if _, err := holder.Exec(ctx, "BEGIN ISOLATION LEVEL SERIALIZABLE; "+read+"; COMMIT"); err != nil {
		t.Fatal("serializable listener read or commit failed")
	}
	observer := proofConnection(t, dsn)
	pid := holder.PgConn().PID()
	hasControl := func(phase string, otherTableLocks ...string) bool {
		return checkPredicateFixtureLocks(ctx, t, observer, pid, table, phase, otherTableLocks...)
	}
	// Losing the control never ends an attempt early: both halves below always
	// run and always judge the guard; the control only decides whether this
	// attempt also proved the coexistence it was built for.
	proved := hasControl("committed")
	idleFixtureObservation(t, observer)
	// The committed reader holds nothing a client put there, whichever owner
	// PostgreSQL shows for its predicate lock: a report is wrong in every
	// sample, so it is judged before the control decides about a retry.
	checkQuiet := func(s idleTransactionSample) {
		t.Helper()
		if s.reported != 0 {
			t.Fatal("guard reported the blocked listener with only a retained predicate lock")
		}
	}
	var blockedControl bool
	runPostgresNotificationBacklog(t, writer, holder, observer, name, func(ctx context.Context, initial idleTransactionSample) {
		checkQuiet(initial)
		// Delivery is blocked and the activity snapshot is pinned. Sample
		// again here so both lock checks directly bracket the observation.
		before := hasControl("before blocked observation")
		s := sampleIdleTransactions(ctx, t, observer, []int32{int32(pid)})
		checkQuiet(s)
		blockedControl = before && hasControl("after blocked observation")
		if !blockedControl {
			return
		}
		// The unread listener cannot reacquire this committed lock, so it
		// also held it throughout the backlog helper's stable sample.
		// userRelations counts the old selection's idle rows with a granted
		// user relation lock, exactly the previous guard's idle branch.
		if initial.userRelations != 1 || s.userRelations != 1 {
			t.Fatal("previous guard missed the blocked listener with a retained predicate lock")
		}
	})
	proved = proved && blockedControl && hasControl("drained")

	parsePostgresHeldStatement(t, holder, read)
	describePostgresHeld(t, holder, 'S', "s1")
	defer syncPostgresHeldTransaction(t, holder)
	// The observer's last snapshot came from the drain. Take a fresh one
	// for the held describe while keeping the serializable overlap open.
	refreshIdleSnapshot(ctx, t, observer)
	const accessShare = "relation/AccessShareLock=1"
	before := hasControl("before held describe observation", accessShare)
	rows := postgresHeldActivities(t, observer, holder)
	// The describe's own table lock is real whichever owner the predicate
	// lock has: a missing row is judged before the control decides anything.
	if len(rows) != 1 || rows[0].state != "other" {
		t.Fatal("guard missed the held describe alongside its retained predicate lock")
	}
	return proved && before && hasControl("after held describe observation", accessShare)
}

// Record all granted locks, distinguishing the fixture table from unrelated
// objects. Only the fixture table's modes are part of the assertion.
func checkPredicateFixtureLocks(ctx context.Context, t *testing.T, observer *pgx.Conn, pid uint32, table, phase string, otherTableLocks ...string) bool {
	t.Helper()
	rows, err := observer.Query(ctx, `SELECT locktype, mode, relation IS NOT DISTINCT FROM $2::text::regclass AS on_table, count(*)
		FROM pg_catalog.pg_locks WHERE pid=$1 AND granted
		GROUP BY 1,2,3 ORDER BY 1,2,3`, pid, table)
	if err != nil {
		t.Fatal("predicate fixture lock observation failed")
	}
	defer rows.Close()
	var tableLocks, otherLocks []string
	for rows.Next() {
		var kind, mode string
		var onTable bool
		var count int
		if err := rows.Scan(&kind, &mode, &onTable, &count); err != nil {
			t.Fatal("predicate fixture lock row read failed")
		}
		entry := fmt.Sprintf("%s/%s=%d", kind, mode, count)
		if onTable {
			tableLocks = append(tableLocks, entry)
		} else {
			otherLocks = append(otherLocks, entry)
		}
	}
	if rows.Err() != nil {
		t.Fatal("predicate fixture lock observation did not finish")
	}
	t.Logf("%s: table locks %v, other locks %v", phase, tableLocks, otherLocks)
	if slices.Equal(tableLocks, otherTableLocks) {
		return false
	}
	want := append(otherTableLocks, "relation/SIReadLock=1")
	if !slices.Equal(tableLocks, want) {
		t.Fatalf("%s: expected fixture table locks %v, got %v", phase, want, tableLocks)
	}
	return true
}
