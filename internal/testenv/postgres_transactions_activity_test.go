package testenv

import (
	"fmt"
	"testing"
)

func TestPostgresTransactionSelection(t *testing.T) {
	conn := proofConnection(t, RequirePostgres(t))
	ctx := t.Context()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal("selection fixture transaction failed")
	}
	defer func() {
		if tx.Rollback(ctx) != nil {
			t.Error("selection fixture rollback failed")
		}
	}()
	// Freeze the wall clock at transaction start so equality and one microsecond
	// below it are repeatable. The function and search path roll back together.
	schema := fmt.Sprintf("flake70_clock_%d", conn.PgConn().PID())
	if _, err := tx.Exec(ctx, "CREATE SCHEMA "+schema+"; SET LOCAL search_path TO "+schema+", pg_catalog;"+
		"CREATE FUNCTION clock_timestamp() RETURNS timestamptz LANGUAGE sql AS 'SELECT now()'"); err != nil {
		t.Fatal("selection fixture clock setup failed")
	}
	// Both catalog views are query-local. Every returned PID belongs to a row
	// below, even if another fixture in this process holds a transaction.
	const samples = `WITH nonidle(id,state,age) AS (VALUES
		(1,'active','1 second'), (2,'active',NULL),
		(3,'idle in transaction','1 second'), (4,'idle in transaction',NULL),
		(5,'idle in transaction (aborted)','1 second'), (6,'idle in transaction (aborted)',NULL),
		(7,NULL,'1 second'), (8,NULL,NULL),
		(9,'fastpath function call','1 second'), (10,'fastpath function call',NULL),
		(11,'disabled','1 second'), (12,'disabled',NULL)),
	samples(id,state,age) AS (
		SELECT id + delta, state, age FROM nonidle CROSS JOIN (VALUES (0),(100)) AS v(delta)
		UNION ALL VALUES
		(20,'idle','1 second'), (21,'idle','1 second'), (22,'idle','1 second'),
		(23,'idle','1 second'), (24,'idle','1 second'), (25,'idle','1 second'),
		(26,'idle','1 second'), (27,'idle','1 second'), (28,'idle',NULL), (29,'idle','1 second'),
		(30,'active','0.999999 seconds'), (31,'active','59.999999 seconds'), (32,'active','1 minute'),
		(33,'idle','1 second'), (34,'idle','1 second'), (35,'idle','1 second'),
		(36,'idle','1 second'), (37,'idle','1 second'), (38,'idle','1 second'),
		(40,'active','1 second'), (41,'active','1 second'), (42,'active','1 second'), (43,'active','1 second'), (0,'active','1 second')),
	pg_stat_activity AS (
		SELECT pg_backend_pid()+id AS pid, now() AS backend_start, now() AS query_start,
			now()-age::interval AS xact_start, state,
			CASE WHEN id=40 THEN current_database() || '_other' ELSE current_database() END AS datname,
			CASE WHEN id=41 THEN 'autovacuum worker' ELSE 'client backend' END AS backend_type,
			CASE WHEN id=42 THEN 'foreign' WHEN id=43 THEN NULL ELSE $1::text END AS application_name FROM samples),
	locks(id,locktype,relation,granted,mode) AS (
		VALUES (21,'relation',40000,true,'AccessShareLock'), (22,'virtualxid',NULL,true,'ExclusiveLock'),
			(23,'relation',16383,true,'AccessShareLock'), (24,'relation',16384,true,'AccessShareLock'),
			(25,'relation',40000,false,'AccessShareLock'), (26,'advisory',NULL,true,'ExclusiveLock'),
			(27,'relation',40000,true,'AccessShareLock'), (27,'relation',40001,true,'AccessShareLock'),
			(28,'relation',40000,true,'AccessShareLock'), (29,'page',40000,true,'ExclusiveLock'),
			(33,'relation',40000,true,'SIReadLock'), (34,'relation',40000,true,'RowExclusiveLock'),
			(35,'relation',40000,true,'SIReadLock'), (35,'relation',40000,true,'AccessShareLock'),
			(36,'page',40000,true,'SIReadLock'), (37,'tuple',40000,true,'SIReadLock'),
			(38,'tuple',40000,true,'ExclusiveLock')
		UNION ALL SELECT id+100, 'relation', 40000, true, 'AccessShareLock' FROM nonidle),
	pg_locks AS (SELECT pg_backend_pid()+id AS pid, locktype, relation::oid, granted, mode FROM locks) `
	rows, err := tx.Query(ctx, samples+postgresOpenTransactionsSQL, postgresTransactionProcessTag())
	if err != nil {
		t.Fatal("selection fixture query failed")
	}
	defer rows.Close()
	type result struct {
		id         int
		state, age string
	}
	var got []result
	for rows.Next() {
		var r result
		if err := rows.Scan(&r.id, nil, nil, &r.state, &r.age); err != nil {
			t.Fatal("selection fixture row scan failed")
		}
		r.id -= int(conn.PgConn().PID())
		got = append(got, r)
	}
	if rows.Err() != nil {
		t.Fatal("selection fixture result incomplete")
	}

	lookup := func(id int) (result, int) {
		var found result
		var count int
		for _, r := range got {
			if r.id == id {
				found = r
				count++
			}
		}
		return found, count
	}
	checkState := func(id int, want, failure string) {
		r, n := lookup(id)
		if (n != 0) != (want != "") || r.state != want {
			t.Error(failure)
		}
	}
	for _, c := range []struct {
		id                          int
		want, withoutLock, withLock string
	}{
		{1, "active", "active with a start lost its state", "active with a relation lock lost its state"},
		{2, "", "selected active without a start", "selected active without a start with a relation lock"},
		{3, "idle in transaction", "idle transaction with a start lost its state", "idle transaction with a start and lock lost its state"},
		{4, "idle in transaction", "idle transaction without a start lost its state", "idle transaction without a start but with a lock lost its state"},
		{5, "idle in transaction (aborted)", "aborted transaction with a start lost its state", "aborted transaction with a start and lock lost its state"},
		{6, "idle in transaction (aborted)", "aborted transaction without a start lost its state", "aborted transaction without a start but with a lock lost its state"},
		{7, "other", "missing state with a start did not report other", "missing state with a start and lock did not report other"},
		{8, "", "selected missing state without a start", "selected missing state without a start but with a lock"},
		{9, "other", "fastpath with a start did not report other", "fastpath with a start and lock did not report other"},
		{10, "", "selected fastpath without a start", "selected fastpath without a start but with a lock"},
		{11, "other", "disabled with a start did not report other", "disabled with a start and lock did not report other"},
		{12, "", "selected disabled without a start", "selected disabled without a start but with a lock"},
	} {
		checkState(c.id, c.want, c.withoutLock)
		checkState(c.id+100, c.want, c.withLock)
	}
	for _, c := range []struct {
		id            int
		want, failure string
	}{
		{20, "", "selected idle with no lock of its own"},
		{21, "other", "idle with a granted user relation lock did not report other"},
		{22, "", "selected idle with only its own virtual transaction"},
		{23, "", "selected idle with only relation 16383"},
		{24, "other", "idle with relation 16384 did not report other"},
		{25, "", "selected idle waiting for a user relation lock"},
		{26, "", "selected idle with only a session advisory lock"},
		{27, "other", "idle with two user relation locks did not report other"},
		// A finished idle transaction has released its relation locks. Keep this
		// impossible snapshot pair to pin the start requirement independently.
		{28, "", "selected idle with a relation lock but no transaction start"},
		{29, "", "selected idle with only a page lock on a user relation"},
		{33, "", "selected idle with only a relation predicate lock"},
		{34, "other", "idle with a row-exclusive relation lock did not report other"},
		{35, "other", "relation predicate lock hid a granted access-share lock"},
		{36, "", "selected idle with only a page predicate lock"},
		{37, "", "selected idle with only a tuple predicate lock"},
		{38, "", "selected idle with only a tuple lock on a user relation"},
		{40, "", "selected a different database"},
		{41, "", "selected a different backend type"},
		{42, "", "selected a different process tag"},
		{43, "", "selected a missing application name"},
		{0, "", "selected the observer session"},
	} {
		checkState(c.id, c.want, c.failure)
	}
	if _, n := lookup(35); n != 1 {
		t.Error("mixed predicate and access-share locks did not produce exactly one row")
	}
	if _, n := lookup(27); n != 1 {
		t.Error("two user relation locks did not produce exactly one row")
	}
	for _, c := range []struct {
		id           int
		age, failure string
	}{
		{4, "none", "missing start did not report age none"},
		{30, "under-1s", "age just below one second lost under-1s"},
		{1, "1s-to-1m", "age exactly one second lost 1s-to-1m"},
		{31, "1s-to-1m", "age just below one minute lost 1s-to-1m"},
		{32, "at-least-1m", "age exactly one minute lost at-least-1m"},
		{21, "1s-to-1m", "idle with a granted user relation lock lost its age class"},
	} {
		if r, _ := lookup(c.id); r.age != c.age {
			t.Error(c.failure)
		}
	}
}
