//go:build unix && !aix

package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/witwave-ai/witself/internal/testenv"
)

type postgresFixture struct {
	dsn  string
	conn *pgx.Conn
}

func connectPostgresFixture(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	if dsn == "" {
		t.Fatal("missing fixture database address")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("fixture database is not reachable")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := conn.Close(ctx); err != nil {
			t.Error("close fixture database connection")
		}
	})
	return conn
}

func requirePostgresFixture(t *testing.T) postgresFixture {
	t.Helper()
	dsn := os.Getenv("WITSELF_TEST_DATABASE_URL")
	if dsn == "" {
		if os.Getenv("WITSELF_TEST_REQUIRE_DATABASE") == "1" {
			t.Fatal("store allocator proof requires a configured test database")
		}
		t.Skip("store allocator proof requires a configured test database")
	}
	pg := postgresFixture{dsn, connectPostgresFixture(t, dsn)}
	// These tests use fixed database names. One run at a time may hold them on
	// a server: the fixture's connection takes a session lock for the test's
	// length, released when the connection ends, also when the test process is
	// killed. A second run through the same base database fails here instead
	// of removing the first one's databases under it. (A session lock belongs
	// to one database: two runs that reach one server through different base
	// databases are not kept apart by it, and must not share a server.)
	var held bool
	if err := pg.conn.QueryRow(t.Context(), "SELECT pg_try_advisory_lock(hashtextextended($1, 0))", fixtureLockName).Scan(&held); err != nil || !held {
		t.Fatal("another run of the store allocator proof holds the fixture names on this server")
	}
	// A run that was killed never reached its cleanup and left its fixture
	// databases behind. With the lock held no live run owns them, so they are
	// removed before this run as they would have been after that one: an
	// ordinary drop, never forced. Otherwise one killed run would fail every
	// later run on the same server.
	if !pg.dropFixtures(t.Context()) {
		t.Fatal("remove a test-owned fixture database left by an earlier run")
	}
	for slot := 1; slot <= 3; slot++ {
		pg.assertExists(t, baseFixture(slot), false)
		pg.assertExists(t, derivedFixture(slot), false)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if !pg.dropFixtures(ctx) {
			t.Error("remove a test-owned fixture database")
		}
	})
	return pg
}

// fixtureLockName names the session lock that keeps two runs of these tests
// from using the fixed fixture names on one server at once. It is not the
// allocator's own lock.
const fixtureLockName = "witself store allocator proof fixtures"

// dropFixtures removes the six test-owned fixture databases that exist, each
// with one ordinary drop, and reports whether every drop succeeded.
func (pg postgresFixture) dropFixtures(ctx context.Context) bool {
	ok := true
	for slot := 1; slot <= 3; slot++ {
		for _, name := range []string{baseFixture(slot), derivedFixture(slot)} {
			if _, err := pg.conn.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()); err != nil {
				ok = false
			}
		}
	}
	return ok
}

func (pg postgresFixture) allocator() allocator {
	return realFixtureAllocator(pg.dsn)
}

func realFixtureAllocator(dsn string) allocator {
	a := systemAllocator()
	a.random = bytes.NewReader(fixtureEntropy)
	a.getenv = func(name string) string {
		switch name {
		case "WITSELF_TEST_DATABASE_URL":
			return dsn
		case "WITSELF_TEST_REQUIRE_DATABASE":
			return "1"
		default:
			return ""
		}
	}
	return a
}

func (pg postgresFixture) assertExists(t *testing.T, name string, expected bool) {
	t.Helper()
	var exists bool
	err := pg.conn.QueryRow(t.Context(), "SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname = $1)", name).Scan(&exists)
	if err != nil || exists != expected {
		t.Fatalf("fixture database %s existence must be %t", name, expected)
	}
}

func (pg postgresFixture) workerDSN(t *testing.T, name string) string {
	t.Helper()
	dsn, err := testenv.PostgresDSNWithDatabase(pg.dsn, name)
	if err != nil {
		t.Fatal("rewrite fixture database address")
	}
	return dsn
}

func (pg postgresFixture) createDatabase(t *testing.T, name string) {
	t.Helper()
	if _, err := pg.conn.Exec(t.Context(), "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()); err != nil {
		t.Fatalf("create fixture database %s", name)
	}
}

func (pg postgresFixture) assertDropped(t *testing.T, dir string) {
	t.Helper()
	assertEmpty(t, dir)
	for slot := 1; slot <= 3; slot++ {
		pg.assertExists(t, baseFixture(slot), false)
		pg.assertExists(t, derivedFixture(slot), false)
	}
}

func TestStoreallocCreatesAndDrops(t *testing.T) {
	for workers := 2; workers <= 4; workers++ {
		t.Run(strconv.Itoa(workers), func(t *testing.T) {
			pg := requirePostgresFixture(t)
			dir := t.TempDir()
			a := pg.allocator()
			realProbe := a.probe
			var probed []string
			a.probe = func(ctx context.Context, dsn string) error {
				config, err := pgx.ParseConfig(dsn)
				if err != nil {
					t.Error("probe received an invalid worker database address")
					return err
				}
				probed = append(probed, config.Database)
				return realProbe(ctx, dsn)
			}

			assertCommand(t, a, "", "create", "-dir", dir, "-workers", strconv.Itoa(workers))
			assertFile(t, dir, "allocation", allocationFixture(workers))
			states := make([]string, workers-1)
			for i := range states {
				states[i] = "created"
			}
			assertFile(t, dir, "receipt", receiptFixture(states...))
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
				t.Error("create must publish exactly the receipt and allocation")
			}
			if len(probed) != workers-1 {
				t.Fatalf("create must probe each allocated database once, got %d probes", len(probed))
			}
			for slot := 1; slot < workers; slot++ {
				if probed[slot-1] != baseFixture(slot) {
					t.Errorf("probe for slot %d did not use its allocated database", slot)
				}
				pg.assertExists(t, baseFixture(slot), true)
				pg.assertExists(t, derivedFixture(slot), false)
				pg.createDatabase(t, derivedFixture(slot))
			}
			assertCommand(t, a, "", "drop", "-dir", dir)
			pg.assertDropped(t, dir)
			assertCommand(t, a, "", "drop", "-dir", dir)
			pg.assertDropped(t, dir)
		})
	}
}

func TestStoreallocRefusesExistingName(t *testing.T) {
	for _, test := range []struct {
		label, name string
	}{
		{"chosen", baseFixture(2)},
		{"derived", derivedFixture(2)},
	} {
		t.Run(test.label, func(t *testing.T) {
			pg := requirePostgresFixture(t)
			dir := t.TempDir()
			pg.createDatabase(t, test.name)
			a := pg.allocator()
			assertCommand(t, a, "database name already exists", "create", "-dir", dir, "-workers", "3")
			assertEmpty(t, dir)
			pg.assertExists(t, baseFixture(1), false)
			pg.assertExists(t, test.name, true)
			assertCommand(t, a, "", "drop", "-dir", dir)
			pg.assertExists(t, test.name, true)
		})
	}
}

func TestStoreallocRefusesPrimaryAliases(t *testing.T) {
	pg := requirePostgresFixture(t)
	dir := t.TempDir()
	pg.createDatabase(t, baseFixture(1))
	a := realFixtureAllocator(pg.workerDSN(t, baseFixture(1)))
	a.openCatalog = func(context.Context, string) (catalog, error) {
		t.Error("must refuse the primary alias before opening the catalog")
		return nil, errors.New("unexpected catalog")
	}
	assertCommand(t, a, "database name already exists", "create", "-dir", dir, "-workers", "2")
	assertEmpty(t, dir)
	writeFixture(t, dir, "receipt", receiptFixture("created"))
	assertCommand(t, a, "invalid receipt", "drop", "-dir", dir)
	assertFile(t, dir, "receipt", receiptFixture("created"))
	pg.assertExists(t, baseFixture(1), true)
}

func TestStoreallocPartialCreateFailure(t *testing.T) {
	pg := requirePostgresFixture(t)
	dir := t.TempDir()
	a := pg.allocator()
	open := a.openCatalog
	actualRejection := false
	a.openCatalog = func(ctx context.Context, dsn string) (catalog, error) {
		db, err := open(ctx, dsn)
		if err != nil {
			return nil, err
		}
		return testCatalog{catalog: db, createFunc: func(ctx context.Context, name string) error {
			if name != baseFixture(2) {
				return db.create(ctx, name)
			}
			tx, err := pg.conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
			if err != nil {
				return err
			}
			_, ddlErr := tx.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize())
			_ = tx.Rollback(ctx)
			var serverError *pgconn.PgError
			actualRejection = errors.As(ddlErr, &serverError) && (serverError.Code == "25001" || serverError.Code == "25006")
			return ddlErr
		}}, nil
	}
	assertCommand(t, a, "cannot create database", "create", "-dir", dir, "-workers", "3")
	if !actualRejection {
		t.Error("the server must reject the second CREATE DATABASE")
	}
	assertFile(t, dir, "receipt", receiptFixture("created", "reserved"))
	assertAbsent(t, dir, "allocation")
	pg.assertExists(t, baseFixture(1), true)
	pg.assertExists(t, baseFixture(2), false)
	assertCommand(t, pg.allocator(), "", "drop", "-dir", dir)
	pg.assertDropped(t, dir)
}

func TestStoreallocProbeFailureRetainsReceipt(t *testing.T) {
	pg := requirePostgresFixture(t)
	dir := t.TempDir()
	a := pg.allocator()
	a.probe = func(context.Context, string) error { return errors.New(fixtureDSN) }
	assertCommand(t, a, "cannot connect to worker database", "create", "-dir", dir, "-workers", "2")
	assertFile(t, dir, "receipt", receiptFixture("created"))
	assertAbsent(t, dir, "allocation")
	pg.assertExists(t, baseFixture(1), true)
	assertCommand(t, pg.allocator(), "", "drop", "-dir", dir)
	pg.assertDropped(t, dir)
}

func TestStoreallocBusyDropContinuesAndKeepsEvidence(t *testing.T) {
	pg := requirePostgresFixture(t)
	dir := t.TempDir()
	a := pg.allocator()
	assertCommand(t, a, "", "create", "-dir", dir, "-workers", "3")
	pg.createDatabase(t, derivedFixture(1))
	pg.createDatabase(t, derivedFixture(2))
	held := connectPostgresFixture(t, pg.workerDSN(t, baseFixture(1)))
	assertCommand(t, a, "cannot drop databases", "drop", "-dir", dir)
	assertFile(t, dir, "receipt", receiptFixture("created", "created"))
	assertFile(t, dir, "allocation", allocationFixture(3))
	pg.assertExists(t, baseFixture(1), true)
	pg.assertExists(t, derivedFixture(1), false)
	pg.assertExists(t, baseFixture(2), false)
	pg.assertExists(t, derivedFixture(2), false)
	if _, err := held.Exec(t.Context(), "SELECT 1"); err != nil {
		t.Error("failed drop must leave the connected session alive")
	}
	if err := held.Close(t.Context()); err != nil {
		t.Fatal("end the fixture session")
	}
	assertCommand(t, a, "", "drop", "-dir", dir)
	pg.assertDropped(t, dir)
}

func TestStoreallocKeepsReceiptWhenFileCleanupFails(t *testing.T) {
	pg := requirePostgresFixture(t)
	dir := t.TempDir()
	a := pg.allocator()
	assertCommand(t, a, "", "create", "-dir", dir, "-workers", "2")
	allocation := filepath.Join(dir, "allocation")
	if err := os.Remove(allocation); err != nil {
		t.Fatal("prepare allocation removal failure")
	}
	if err := os.Mkdir(allocation, 0700); err != nil {
		t.Fatal("block removal of the allocation path")
	}
	writeFixture(t, allocation, "marker", "keep")
	assertCommand(t, a, "cannot remove allocation files", "drop", "-dir", dir)
	assertFile(t, dir, "receipt", receiptFixture("created"))
	pg.assertExists(t, baseFixture(1), false)
	if err := os.RemoveAll(allocation); err != nil {
		t.Fatal("clear allocation removal failure")
	}
	assertCommand(t, a, "", "drop", "-dir", dir)
	pg.assertDropped(t, dir)
}

func TestStoreallocKeepsReceiptWhenAllocationCannotPublish(t *testing.T) {
	pg := requirePostgresFixture(t)
	dir := t.TempDir()
	a := pg.allocator()
	probe := a.probe
	a.probe = func(ctx context.Context, dsn string) error {
		if err := probe(ctx, dsn); err != nil {
			return err
		}
		if err := os.Mkdir(filepath.Join(dir, "allocation"), 0700); err != nil {
			t.Fatal("block publication of the allocation")
		}
		return nil
	}
	assertCommand(t, a, "cannot write allocation", "create", "-dir", dir, "-workers", "2")
	assertFile(t, dir, "receipt", receiptFixture("created"))
	pg.assertExists(t, baseFixture(1), true)
	assertCommand(t, pg.allocator(), "", "drop", "-dir", dir)
	pg.assertDropped(t, dir)
}

func TestStoreallocWaitsForCatalogAfterClientDeath(t *testing.T) {
	pg := requirePostgresFixture(t)
	dir := t.TempDir()
	receipt := receiptFixture("reserved")
	writeFixture(t, dir, "receipt", receipt)

	// The held server session represents a CREATE that outlived its client.
	// It has the reservation lock but the new database is still absent.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := pg.conn.Exec(ctx, "SELECT pg_advisory_lock(hashtextextended($1, 0))", baseFixture(1)); err != nil {
		t.Fatal("hold the fixture reservation lock")
	}
	var output bytes.Buffer
	var status int
	done := make(chan struct{})
	go func() {
		defer close(done)
		status = command(ctx, []string{"drop", "-dir", dir}, &output, pg.allocator())
	}()
	locked := true
	unlock := func(ctx context.Context) bool {
		var released bool
		err := pg.conn.QueryRow(ctx, "SELECT pg_advisory_unlock(hashtextextended($1, 0))", baseFixture(1)).Scan(&released)
		locked = err != nil || !released
		return !locked
	}
	defer func() {
		if locked {
			unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if !unlock(unlockCtx) {
				t.Error("release the fixture reservation lock")
			}
		}
		cancel()
		<-done
	}()

	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var blocked bool
		query := "SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND NOT granted AND $1 = ANY(pg_blocking_pids(pid)))"
		if err := pg.conn.QueryRow(ctx, query, int32(pg.conn.PgConn().PID())).Scan(&blocked); err != nil {
			t.Fatal("observe cleanup waiting on the reservation lock")
		}
		if blocked {
			break
		}
		select {
		case <-done:
			t.Fatal("drop completed before the reservation lock was released")
		case <-ctx.Done():
			t.Fatal("drop never reached the held reservation lock")
		case <-ticker.C:
		}
	}
	assertFile(t, dir, "receipt", receipt)
	pg.createDatabase(t, baseFixture(1))
	if !unlock(ctx) {
		t.Fatal("release the fixture reservation lock")
	}
	select {
	case <-done:
		if status != 0 || output.Len() != 0 {
			t.Fatal("drop must succeed silently after the reservation lock is released")
		}
	case <-ctx.Done():
		t.Fatal("drop did not finish after the reservation lock was released")
	}
	pg.assertDropped(t, dir)
}

func TestStoreallocKilledCreateStates(t *testing.T) {
	for _, test := range []struct {
		stage     string
		receipt   string
		created   int
		allocated bool
	}{
		{"before-receipt", "", 0, false},
		{"after-receipt", receiptFixture("reserved", "reserved"), 0, false},
		{"after-ddl-before-marker", receiptFixture("reserved", "reserved"), 1, false},
		{"between-creations", receiptFixture("created", "reserved"), 1, false},
		{"before-allocation", receiptFixture("created", "created"), 2, false},
		{"after-allocation", receiptFixture("created", "created"), 2, true},
	} {
		t.Run(test.stage, func(t *testing.T) {
			pg := requirePostgresFixture(t)
			dir := t.TempDir()
			kill := startStoreallocCreate(t, test.stage, dir)
			if test.receipt == "" {
				assertAbsent(t, dir, "receipt")
			} else {
				assertFile(t, dir, "receipt", test.receipt)
			}
			if test.allocated {
				assertFile(t, dir, "allocation", allocationFixture(3))
			} else {
				assertAbsent(t, dir, "allocation")
			}
			for slot := 1; slot <= 2; slot++ {
				pg.assertExists(t, baseFixture(slot), slot <= test.created)
			}
			if test.stage == "after-receipt" {
				assertCommand(t, pg.allocator(), "directory unavailable", "drop", "-dir", dir)
				assertFile(t, dir, "receipt", test.receipt)
			}
			kill()
			assertCommand(t, pg.allocator(), "", "drop", "-dir", dir)
			pg.assertDropped(t, dir)
		})
	}
}

func startStoreallocCreate(t *testing.T, stage, dir string) func() {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal("resolve store allocator test executable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	child := exec.CommandContext(ctx, exe, "-test.run=^TestStoreallocKilledCreateHelper$")
	child.Env = append(os.Environ(), "STOREALLOC_TEST_STAGE="+stage, "STOREALLOC_TEST_DIR="+dir)
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal("open checkpoint output")
	}
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal("open checkpoint input")
	}
	if err := child.Start(); err != nil {
		t.Fatal("start allocator checkpoint process")
	}
	t.Cleanup(func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
		_ = stdin.Close()
	})
	scanner := bufio.NewScanner(stdout)
	if !scanner.Scan() || scanner.Text() != "ready" {
		t.Fatal("child did not reach the create checkpoint")
	}
	return func() {
		if err := child.Process.Kill(); err != nil {
			t.Fatal("kill the allocator process")
		}
		var status *exec.ExitError
		if err := child.Wait(); !errors.As(err, &status) || status.ExitCode() != -1 {
			t.Fatal("allocator process must exit by signal")
		}
	}
}

func TestStoreallocKilledCreateHelper(t *testing.T) {
	stage := os.Getenv("STOREALLOC_TEST_STAGE")
	if stage == "" {
		return
	}
	pause := func(at string) {
		if stage == at {
			_, _ = fmt.Fprintln(os.Stdout, "ready")
			_, _ = io.ReadFull(os.Stdin, make([]byte, 1))
			os.Exit(77)
		}
	}
	a := realFixtureAllocator(os.Getenv("WITSELF_TEST_DATABASE_URL"))
	open := a.openCatalog
	a.openCatalog = func(ctx context.Context, dsn string) (catalog, error) {
		db, err := open(ctx, dsn)
		if err != nil {
			return nil, err
		}
		return testCatalog{
			catalog: db,
			existsFunc: func(ctx context.Context, name string) (bool, error) {
				pause("before-receipt")
				return db.exists(ctx, name)
			},
			createFunc: func(ctx context.Context, name string) error {
				if name == baseFixture(1) {
					pause("after-receipt")
				} else {
					pause("between-creations")
				}
				err := db.create(ctx, name)
				if err == nil && name == baseFixture(1) {
					pause("after-ddl-before-marker")
				}
				return err
			},
		}, nil
	}
	probe := a.probe
	a.probe = func(ctx context.Context, dsn string) error {
		err := probe(ctx, dsn)
		if err == nil && strings.Contains(dsn, baseFixture(2)) {
			pause("before-allocation")
		}
		return err
	}
	dir := os.Getenv("STOREALLOC_TEST_DIR")
	if status := command(t.Context(), []string{"create", "-dir", dir, "-workers", "3"}, io.Discard, a); status != 0 {
		os.Exit(78)
	}
	pause("after-allocation")
	os.Exit(79)
}
