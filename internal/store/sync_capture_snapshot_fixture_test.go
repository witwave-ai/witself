package store

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func syncCaptureFixtureFailure(failure string, expectedHorizon bool) string {
	if expectedHorizon && failure == "capture fixture foreign snapshot horizon persisted" {
		return "capture fixture expected test transaction snapshot horizon persisted"
	}
	return failure
}

// A preactivation snapshot must postdate the account tuple's horizon. An idle
// read-committed writer can lend its older XID to a new snapshot even though it
// holds no backend_xmin itself. No fixture timing bounds the lifetime of that
// XID, so use the retry ceiling. Release unsuitable candidates before retrying.
func beginSyncCaptureSnapshot(t *testing.T, st *Store, account string, iso pgx.TxIsoLevel, onUnsafe ...func()) pgx.Tx {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), syncCaptureFixtureRetryCeiling)
	defer cancel()
	var tx pgx.Tx
	captureObserve(ctx, t, func(ctx context.Context) (bool, error) {
		var err error
		tx, err = st.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: iso})
		if err != nil {
			return false, err
		}
		var safe bool
		err = tx.QueryRow(ctx, `SELECT age(pg_snapshot_xmin(pg_current_snapshot())::xid)<age(xmin)
 FROM accounts WHERE id=$1`, account).Scan(&safe)
		if safe && err == nil {
			return true, nil
		}
		if rollbackErr := tx.Rollback(context.Background()); rollbackErr != nil {
			return false, rollbackErr
		}
		if err == nil {
			for _, observe := range onUnsafe {
				observe()
			}
		}
		return false, err
	})
	return tx
}

func TestSyncCaptureInheritedHorizonSnapshot(t *testing.T) {
	ctx := context.Background()
	var older pgx.Tx
	st, p, work := seedSyncCaptureFixture(t, func(st *Store) {
		var err error
		older, err = st.pool.Begin(ctx)
		if err != nil {
			t.Fatal("inherited horizon older begin failed")
		}
		t.Cleanup(func() { _ = older.Rollback(context.Background()) })
		if _, err = older.Exec(ctx, `SELECT pg_current_xact_id()`); err != nil {
			t.Fatal("inherited horizon assign failed")
		}
	})
	if _, failure := retrySyncCaptureFixtureAdmission(ctx, st, p.AccountID, false, work, t.Logf); failure != "" {
		t.Fatal(failure)
	}
	activateSyncFixture(t, st, p.AccountID)
	rejected := false
	v := beginSyncCaptureSnapshot(t, st, p.AccountID, pgx.RepeatableRead, func() {
		if !rejected && older.Rollback(ctx) != nil {
			t.Fatal("inherited horizon older release failed")
		}
		rejected = true
	})
	defer func() { _ = v.Rollback(ctx) }()
	// End the original writer even if no candidate was rejected.
	_ = older.Rollback(ctx)
	var count int
	if v.QueryRow(ctx, `SELECT count(*) FROM sync_capture WHERE account_id=$1`, p.AccountID).Scan(&count) != nil || count != 1 {
		t.Fatal("inherited horizon snapshot failed")
	}
	activateSyncFixture(t, st, p.AccountID, syncFixtureActivation{expectedPID: v.Conn().PgConn().PID()})
	_, err := admitSyncTx(ctx, v, p.AccountID, SyncPreferencesPrincipal, SyncPreferencesCapability)
	captureRefusedSnapshot(t, err)
	if !rejected {
		t.Fatal("inherited horizon unsafe candidate was not released")
	}
	if err := v.Rollback(ctx); err != nil {
		t.Fatal("inherited horizon snapshot release failed")
	}

	// Run the foreign XID witness in the store runner's exclusive phase.
	t.Run("foreign_database", func(t *testing.T) {
		testSyncCaptureForeignHorizonSnapshot(t, st.pool.Config().ConnConfig.Database)
	})
}

// connectSyncCaptureForeignDatabase opens a connection to a second database of
// the configured server and closes it when the test ends. It lives in a
// function of its own because its short connect deadline has nothing to do
// with the fixture's migration, which the caller runs afterwards.
func connectSyncCaptureForeignDatabase(t *testing.T, fixtureDatabase string) *pgx.Conn {
	t.Helper()
	// The package harness normally uses a separate database from its configured
	// base. Runs that use the base directly can name an existing sibling.
	config, err := pgx.ParseConfig(os.Getenv("WITSELF_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("capture fixture could not parse the configured PostgreSQL database")
	}
	if other := os.Getenv("WITSELF_TEST_SYNC_CAPTURE_FOREIGN_DATABASE"); other != "" {
		config.Database = other
	}
	// Where a package database is required, the base beside it is the second
	// database, and its absence is a failure of the environment, not a skip.
	strict := os.Getenv("WITSELF_TEST_REQUIRE_PACKAGE_DATABASE") == "1"
	if config.Database == "" || config.Database == fixtureDatabase {
		if strict {
			t.Fatal("capture fixture has no distinct PostgreSQL database configured")
		}
		t.Skip("capture fixture has no distinct PostgreSQL database configured")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	conn, err := pgx.ConnectConfig(ctx, config)
	cancel()
	if err != nil {
		if strict {
			t.Fatal("capture fixture could not connect to the second PostgreSQL database")
		}
		t.Skip("capture fixture could not connect to the second PostgreSQL database")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := conn.Close(ctx); err != nil {
			t.Error("capture fixture could not close the second PostgreSQL connection")
		}
	})
	return conn
}

func testSyncCaptureForeignHorizonSnapshot(t *testing.T, fixtureDatabase string) {
	conn := connectSyncCaptureForeignDatabase(t, fixtureDatabase)

	var older pgx.Tx
	st, p, _ := seedSyncCaptureFixture(t, func(*Store) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var err error
		older, err = conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		if err != nil {
			t.Fatal("capture fixture could not begin the foreign transaction")
		}
		if _, err := older.Exec(ctx, `SELECT pg_current_xact_id()`); err != nil {
			t.Fatal("capture fixture could not assign the foreign transaction ID")
		}
	})

	// Start the hold after the first unsafe observation so setup and scheduling
	// delays cannot consume the time the helper must wait.
	var timer *time.Timer
	var rollbackErr error
	released := make(chan struct{})
	defer func() {
		if timer != nil && !timer.Stop() {
			<-released
		}
	}()
	snapshot := beginSyncCaptureSnapshot(t, st, p.AccountID, pgx.RepeatableRead, func() {
		if timer == nil {
			timer = time.AfterFunc(3*time.Second, func() {
				defer close(released)
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				rollbackErr = older.Rollback(ctx)
			})
		}
	})
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := snapshot.Rollback(ctx); err != nil {
			t.Error("capture fixture could not roll back the safe snapshot")
		}
	}()
	if timer == nil || timer.Stop() {
		timer = nil
		t.Fatal("capture snapshot returned before the foreign transaction release")
	}
	<-released
	if rollbackErr != nil {
		t.Fatal("capture fixture could not roll back the foreign transaction")
	}
}
