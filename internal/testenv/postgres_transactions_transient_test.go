package testenv

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// The WHERE clause is the pre-slice selection, restricted to this fixture.
// Count sessions, regardless of how many locks of each kind a session holds.
const oldPostgresTransactionSelection = `
SELECT count(*), count(*) FILTER (WHERE state IS DISTINCT FROM 'idle'),
       count(*) FILTER (WHERE user_relation), count(*) FILTER (WHERE catalog_relation),
       count(*) FILTER (WHERE advisory)
FROM pg_stat_activity a
CROSS JOIN LATERAL (
    SELECT bool_or(locktype='relation' AND relation>=16384) AS user_relation,
           bool_or(locktype='relation' AND relation<16384) AS catalog_relation,
           bool_or(locktype='advisory') AS advisory
    FROM pg_locks WHERE pid=a.pid AND granted
) locks
WHERE datname=current_database() AND backend_type='client backend' AND application_name=$1
  AND pid<>pg_backend_pid() AND pid=ANY($2::integer[])
  AND (xact_start IS NOT NULL OR state IN ('idle in transaction','idle in transaction (aborted)'))`

type idleTransactionSample struct {
	rows, nonIdle, userRelations, catalogRelations, advisory, reported int
}

func sampleIdleTransactions(ctx context.Context, t *testing.T, observer *pgx.Conn, pids []int32) idleTransactionSample {
	t.Helper()
	// The caller holds a transaction on observer. Both queries use its same
	// activity snapshot. The lock manager supplies current locks on each read.
	var s idleTransactionSample
	if err := observer.QueryRow(ctx, oldPostgresTransactionSelection, postgresTransactionProcessTag(), pids).
		Scan(&s.rows, &s.nonIdle, &s.userRelations, &s.catalogRelations, &s.advisory); err != nil {
		t.Fatal("idle fixture positive control query failed")
	}
	activities, err := postgresOpenTransactions(ctx, observer)
	if err != nil {
		t.Fatal("idle fixture guard observation failed")
	}
	for _, activity := range activities {
		if slices.Contains(pids, activity.identity.pid) {
			s.reported++
		}
	}
	return s
}

func idleFixtureTable(t *testing.T, writer *pgx.Conn) string {
	t.Helper()
	name := fmt.Sprintf("flake70_idle_%d", writer.PgConn().PID())
	if _, err := writer.Exec(t.Context(), "CREATE SCHEMA "+name); err != nil {
		t.Fatal("idle fixture schema creation failed")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := writer.Exec(ctx, "DROP SCHEMA "+name+" CASCADE"); err != nil {
			t.Error("idle fixture schema cleanup failed")
		}
	})
	if _, err := writer.Exec(t.Context(), "CREATE TABLE "+name+".items(i int); INSERT INTO "+name+".items VALUES (1)"); err != nil {
		t.Fatal("idle fixture user table setup failed")
	}
	return name
}

func idleFixtureListener(t *testing.T, dsn, name string) *pgx.Conn {
	t.Helper()
	conn := proofConnection(t, dsn)
	if _, err := conn.Exec(t.Context(), "SELECT set_config('application_name',$1,false)", postgresTransactionProcessTag()); err != nil {
		t.Fatal("idle fixture client attribution failed")
	}
	read := "SELECT i FROM " + name + ".items"
	// COMMIT releases table locks but keeps the cursor, prepared statement,
	// LISTEN subscription and session-level advisory lock.
	_, err := conn.Exec(t.Context(), read+"; PREPARE idle_read AS "+read+
		"; BEGIN; DECLARE idle_cursor CURSOR WITH HOLD FOR "+read+"; COMMIT; LISTEN "+name+
		"; SELECT pg_advisory_lock(pg_backend_pid(), 70)")
	if err != nil {
		t.Fatal("idle fixture session setup failed")
	}
	return conn
}

func idleFixtureObservation(t *testing.T, observer *pgx.Conn) {
	t.Helper()
	tx, err := observer.Begin(t.Context())
	if err != nil {
		t.Fatal("idle fixture observer transaction failed")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := tx.Rollback(ctx); err != nil {
			t.Error("idle fixture observer rollback failed")
		}
	})
}

func refreshIdleSnapshot(ctx context.Context, t *testing.T, observer *pgx.Conn) {
	t.Helper()
	if _, err := observer.Exec(ctx, "SELECT pg_stat_clear_snapshot()"); err != nil {
		t.Fatal("idle fixture snapshot refresh failed")
	}
}

func TestPostgresTransactionGuardIdleInvalidations(t *testing.T) {
	testPostgresTransactionGuardIdleChurn(t, false)
}

func TestPostgresTransactionGuardIdleNotifications(t *testing.T) {
	testPostgresTransactionGuardIdleChurn(t, true)
}

func testPostgresTransactionGuardIdleChurn(t *testing.T, notifications bool) {
	t.Helper()
	dsn := RequirePostgres(t)
	writer := proofConnection(t, dsn)
	name := idleFixtureTable(t, writer)
	var pids [6]int32
	for i := range pids {
		pids[i] = int32(idleFixtureListener(t, dsn, name).PgConn().PID())
	}
	churn := "NOTIFY " + name
	if !notifications {
		churn = "ALTER TABLE " + name + ".items RENAME COLUMN i TO j; ALTER TABLE " + name + ".items RENAME COLUMN j TO i;" +
			"CREATE TABLE " + name + ".churn(i int); DROP TABLE " + name + ".churn"
	}
	observer := proofConnection(t, dsn)
	idleFixtureObservation(t, observer)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	stop := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				done <- nil
				return
			default:
				if _, err := writer.Exec(ctx, churn); err != nil {
					done <- err
					return
				}
			}
		}
	}()
	defer func() {
		close(stop)
		if <-done != nil {
			t.Error("idle fixture writer churn failed")
		}
	}()

	var samples, sightings, userRelations, catalogRelations, advisory int
	defer func() {
		t.Logf("idle churn samples=%d old_rows=%d user_relation=%d catalog_relation=%d advisory=%d",
			samples, sightings, userRelations, catalogRelations, advisory)
	}()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		refreshIdleSnapshot(ctx, t, observer)
		s := sampleIdleTransactions(ctx, t, observer, pids[:])
		samples++
		sightings += s.rows
		userRelations += s.userRelations
		catalogRelations += s.catalogRelations
		advisory += s.advisory
		if s.nonIdle != 0 {
			t.Fatal("idle fixture positive control saw a non-idle state")
		}
		if s.userRelations != 0 {
			t.Fatal("PostgreSQL idle transaction held a granted user relation lock during churn")
		}
		if s.reported != 0 {
			t.Fatal("guard reported an idle client during churn")
		}
		if s.rows != 0 {
			return
		}
	}
	t.Skip("NOT RUN idle transaction was not observed before the sampling deadline")
}

func TestPostgresTransactionGuardNotificationBacklog(t *testing.T) {
	dsn := RequirePostgres(t)
	writer := proofConnection(t, dsn)
	name := idleFixtureTable(t, writer)
	listener := idleFixtureListener(t, dsn, name)
	observer := proofConnection(t, dsn)
	idleFixtureObservation(t, observer)

	runPostgresNotificationBacklog(t, writer, listener, observer, name, func(_ context.Context, s idleTransactionSample) {
		if s.userRelations != 0 {
			t.Fatal("blocked notification delivery held a granted user relation lock")
		}
		if s.reported != 0 {
			t.Fatal("guard reported the idle listener blocked on delivery")
		}
	})
}

func runPostgresNotificationBacklog(t *testing.T, writer, listener, observer *pgx.Conn, name string, check func(context.Context, idleTransactionSample)) {
	t.Helper()
	pids := []int32{int32(listener.PgConn().PID())}
	// Each distinct payload is delivered once, even within a single commit.
	// Leave the listener entirely unread until delivery blocks on ClientWrite.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	blockedStart := func() *time.Time {
		refreshIdleSnapshot(ctx, t, observer)
		var started *time.Time
		if err := observer.QueryRow(ctx, `SELECT CASE WHEN state='idle'
			AND wait_event_type='Client' AND wait_event='ClientWrite' THEN xact_start END
			FROM pg_stat_activity WHERE pid=$1`, pids[0]).Scan(&started); err != nil {
			t.Fatal("backlog listener wait observation failed")
		}
		return started
	}
	var sent int
	for {
		const batch = 128
		_, err := writer.Exec(ctx, `SELECT pg_notify($1, lpad(i::text, 10, '0') || repeat('x', 7390))
			FROM generate_series($2::integer, $3::integer) i`, name, sent+1, sent+batch)
		if err != nil {
			t.Fatal("backlog notification batch failed before observing blocked delivery")
		}
		sent += batch
		start := blockedStart()
		if start == nil {
			continue
		}
		s := sampleIdleTransactions(ctx, t, observer, pids)
		if s.rows != 1 || s.nonIdle != 0 {
			t.Fatal("old selection missed the idle listener blocked on delivery")
		}
		// The kernel can absorb an early write while the client is still unread.
		// Verify the same delivery transaction is blocked across both selections.
		if end := blockedStart(); end != nil && end.Equal(*start) {
			check(ctx, s)
			t.Logf("backlog sent=%d old_rows=%d user_relation=%d catalog_relation=%d advisory=%d reported=%d",
				sent, s.rows, s.userRelations, s.catalogRelations, s.advisory, s.reported)
			break
		}
	}

	drainCtx, cancelDrain := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancelDrain()
	for range sent {
		n, err := listener.WaitForNotification(drainCtx)
		if err != nil || n.Channel != name {
			t.Fatal("backlog listener did not drain every sent notification")
		}
	}
	for {
		refreshIdleSnapshot(drainCtx, t, observer)
		var idle bool
		if err := observer.QueryRow(drainCtx, `SELECT state='idle' AND xact_start IS NULL
			FROM pg_stat_activity WHERE pid=$1`, pids[0]).Scan(&idle); err != nil {
			t.Fatal("drained listener did not return to idle without a transaction start")
		}
		if idle {
			return
		}
	}
}
