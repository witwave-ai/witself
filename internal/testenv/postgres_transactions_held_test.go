package testenv

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
)

func postgresHeldSchema(t *testing.T, observer *pgx.Conn) string {
	t.Helper()
	schema := fmt.Sprintf("flake70_held_%d", observer.PgConn().PID())
	if _, err := observer.Exec(t.Context(), "CREATE SCHEMA "+schema); err != nil {
		t.Fatal("held fixture schema creation failed")
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := observer.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error("held fixture schema cleanup failed")
		}
	})
	if _, err := observer.Exec(t.Context(), "CREATE TABLE "+schema+".guarded (i int)"); err != nil {
		t.Fatal("held fixture table creation failed")
	}
	return schema
}

func postgresHeldClient(t *testing.T, dsn string) *pgx.Conn {
	t.Helper()
	holder := proofConnection(t, dsn)
	if _, err := holder.Exec(t.Context(), "SELECT set_config('application_name',$1,false)", postgresTransactionProcessTag()); err != nil {
		t.Fatal("held fixture client attribution failed")
	}
	return holder
}

func flushPostgresHeldUntil[Reply pgproto3.BackendMessage](t *testing.T, holder *pgx.Conn) {
	t.Helper()
	conn := holder.PgConn().Conn()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal("held fixture could not bound the protocol exchange")
	}
	defer func() {
		if err := conn.SetDeadline(time.Time{}); err != nil {
			t.Error("held fixture could not clear the protocol deadline")
		}
	}()
	frontend := holder.PgConn().Frontend()
	if err := frontend.Flush(); err != nil {
		t.Fatal("held fixture protocol flush failed")
	}
	for {
		msg, err := frontend.Receive()
		if err != nil {
			t.Fatal("held fixture protocol receive failed")
		}
		if _, ok := msg.(Reply); ok {
			return
		}
		switch msg.(type) {
		case *pgproto3.ErrorResponse, *pgproto3.NoData, *pgproto3.ReadyForQuery:
			t.Fatal("held fixture received an unexpected protocol response")
		}
	}
}

func parsePostgresHeldStatement(t *testing.T, holder *pgx.Conn, query string) {
	t.Helper()
	holder.PgConn().Frontend().Send(&pgproto3.Parse{Name: "s1", Query: query})
	syncPostgresHeldTransaction(t, holder)
}

func describePostgresHeld(t *testing.T, holder *pgx.Conn, object byte, name string) {
	t.Helper()
	frontend := holder.PgConn().Frontend()
	frontend.Send(&pgproto3.Describe{ObjectType: object, Name: name})
	frontend.Send(&pgproto3.Flush{})
	flushPostgresHeldUntil[*pgproto3.RowDescription](t, holder)
}

func syncPostgresHeldTransaction(t *testing.T, holder *pgx.Conn) {
	t.Helper()
	holder.PgConn().Frontend().Send(&pgproto3.Sync{})
	flushPostgresHeldUntil[*pgproto3.ReadyForQuery](t, holder)
}

func checkPostgresHeldContention(t *testing.T, observer *pgx.Conn, table string, blocked bool) {
	t.Helper()
	ctx := t.Context()
	tx, err := observer.Begin(ctx)
	if err != nil {
		t.Fatal("table lock probe transaction begin failed")
	}
	_, err = tx.Exec(ctx, "LOCK TABLE "+table+" IN ACCESS EXCLUSIVE MODE NOWAIT")
	if tx.Rollback(ctx) != nil {
		t.Fatal("table lock probe rollback failed")
	}
	if blocked {
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			t.Fatal("held table lock did not reject the exclusive lock with 55P03")
		}
	} else if err != nil {
		t.Fatal("released table did not grant the exclusive lock")
	}
}

func postgresHeldActivities(t *testing.T, observer, holder *pgx.Conn) []postgresTransactionActivity {
	t.Helper()
	activities, err := postgresOpenTransactions(t.Context(), observer)
	if err != nil {
		t.Fatal("held fixture selection failed")
	}
	var held []postgresTransactionActivity
	for _, row := range activities {
		if row.identity.pid == int32(holder.PgConn().PID()) {
			held = append(held, row)
		}
	}
	return held
}

// Measure a round trip over the real views on this connection. Use the slowest
// of several reads to allow for scheduling under load.
func checkPostgresHeldActivity(t *testing.T, observer, holder *pgx.Conn, wantUserLock bool) {
	t.Helper()
	var idleWithStart, userLock bool
	err := observer.QueryRow(t.Context(), `SELECT state='idle' AND xact_start IS NOT NULL,
		EXISTS (SELECT FROM pg_catalog.pg_locks WHERE pid=a.pid AND granted AND locktype='relation' AND relation>=16384)
		FROM pg_catalog.pg_stat_activity a WHERE pid=$1`, holder.PgConn().PID()).Scan(&idleWithStart, &userLock)
	if err != nil {
		t.Fatal("held fixture native activity read failed")
	}
	if !idleWithStart {
		t.Fatal("describe did not leave the native backend idle with a transaction start")
	}
	if userLock != wantUserLock {
		t.Fatal("native describe held an unexpected set of user relation locks")
	}
}

type postgresHeldQueryCounter struct {
	statements int
}

func (c *postgresHeldQueryCounter) connect(ctx context.Context, dsn string) (*pgx.Conn, error) {
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	config.Tracer = c
	return pgx.ConnectConfig(ctx, config)
}

func (c *postgresHeldQueryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.statements++
	return ctx
}

func (*postgresHeldQueryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
}

func TestPostgresTransactionGuardHeldLock(t *testing.T) {
	dsn := RequirePostgres(t)
	var counter postgresHeldQueryCounter
	observer, err := counter.connect(t.Context(), dsn)
	if err != nil {
		t.Fatal("held fixture observer connection failed")
	}
	t.Cleanup(func() {
		if observer.Close(context.Background()) != nil {
			t.Error("held fixture observer close failed")
		}
	})
	table := postgresHeldSchema(t, observer) + ".guarded"
	holder := postgresHeldClient(t, dsn)
	parsePostgresHeldStatement(t, holder, "SELECT i FROM "+table)
	describePostgresHeld(t, holder, 'S', "s1")
	checkPostgresHeldContention(t, observer, table, true)
	checkPostgresHeldActivity(t, observer, holder, true)
	counter.statements = 0
	rows := postgresHeldActivities(t, observer, holder)
	if counter.statements != 1 {
		t.Fatalf("held observation made %d statements, want one", counter.statements)
	}
	if len(rows) != 1 {
		t.Fatal("held observation did not report exactly one holder transaction")
	}
	if rows[0].state != "other" {
		t.Fatal("held observation did not report the holder as other")
	}
	syncPostgresHeldTransaction(t, holder)
	checkPostgresHeldContention(t, observer, table, false)
	checkReleasedPostgresHeldObservation(t, observer, holder)
}

func TestPostgresTransactionGuardHeldWithoutUserLock(t *testing.T) {
	dsn := RequirePostgres(t)
	observer := proofConnection(t, dsn)
	t.Run("statement_without_table", func(t *testing.T) {
		holder := postgresHeldClient(t, dsn)
		parsePostgresHeldStatement(t, holder, "SELECT 1")
		describePostgresHeld(t, holder, 'S', "s1")
		checkPostgresHeldActivity(t, observer, holder, false)
		if len(postgresHeldActivities(t, observer, holder)) != 0 {
			t.Fatal("selected a held describe of a statement without a table")
		}
		syncPostgresHeldTransaction(t, holder)
		checkReleasedPostgresHeldObservation(t, observer, holder)
	})
	t.Run("holdable_cursor_portal", func(t *testing.T) {
		table := postgresHeldSchema(t, observer) + ".guarded"
		holder := postgresHeldClient(t, dsn)
		if _, err := holder.Exec(t.Context(), "BEGIN; DECLARE held_cursor CURSOR WITH HOLD FOR SELECT i FROM "+table+"; COMMIT"); err != nil {
			t.Fatal("held fixture could not create a holdable cursor")
		}
		describePostgresHeld(t, holder, 'P', "held_cursor")
		checkPostgresHeldActivity(t, observer, holder, false)
		if len(postgresHeldActivities(t, observer, holder)) != 0 {
			t.Fatal("selected a held describe of a holdable cursor portal")
		}
		syncPostgresHeldTransaction(t, holder)
		checkReleasedPostgresHeldObservation(t, observer, holder)
	})
}

func checkReleasedPostgresHeldObservation(t *testing.T, observer, holder *pgx.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for {
		tx, err := observer.Begin(ctx)
		if err != nil {
			t.Fatal("released activity snapshot begin failed")
		}
		var released bool
		err = tx.QueryRow(ctx, "SELECT state='idle' AND xact_start IS NULL FROM pg_catalog.pg_stat_activity WHERE pid=$1",
			holder.PgConn().PID()).Scan(&released)
		if err == nil && released && len(postgresHeldActivities(t, observer, holder)) != 0 {
			t.Error("released observation reported the holder")
		}
		if tx.Rollback(t.Context()) != nil {
			t.Fatal("released activity snapshot rollback failed")
		}
		if err != nil {
			t.Fatal("released activity snapshot read failed")
		}
		if released {
			return
		}
	}
}

func postgresHeldDiagnostic(name string) string {
	return regexp.QuoteMeta("postgres transaction guard test="+name+" left open transaction state=other age=") +
		`(under-1s|1s-to-1m|at-least-1m)`
}

func TestPostgresTransactionGuardHeldCleanup(t *testing.T) {
	const schemaKey = "WITSELF_TESTENV_HELD_CLEANUP_SCHEMA"
	dsn := RequirePostgres(t)
	observer := proofConnection(t, dsn)
	if schema := os.Getenv(schemaKey); schema != "" {
		if !regexp.MustCompile(`^flake70_held_[0-9]+$`).MatchString(schema) {
			t.Fatal("held cleanup child did not receive a fixture schema")
		}
		// The outer test owns the client so it remains held as the leaving
		// test returns and its real guard performs the cleanup observation.
		holder := postgresHeldClient(t, dsn)
		table := schema + ".guarded"
		parsePostgresHeldStatement(t, holder, "SELECT i FROM "+table)
		var counter postgresHeldQueryCounter
		stubObserverConnect(t, counter.connect)
		t.Run("leaving", func(t *testing.T) {
			registerPostgresTransactionGuard(t, dsn)
			describePostgresHeld(t, holder, 'S', "s1")
			checkPostgresHeldActivity(t, observer, holder, true)
			counter.statements = 0 // Count only the leaving test's cleanup observation.
		})
		if counter.statements != 1 {
			t.Errorf("held cleanup observation made %d statements, want one", counter.statements)
		}
		checkPostgresHeldContention(t, observer, table, true)
		return
	}

	// The parent owns the schema so it can drop it even when its command
	// deadline terminates the child before any child cleanup can run.
	schema := postgresHeldSchema(t, observer)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPostgresTransactionGuardHeldCleanup$", "-test.v")
	cmd.Env = append(os.Environ(), schemaKey+"="+schema)
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if ctx.Err() != nil || !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatal("held cleanup child did not exit with the expected test failure")
	}
	if strings.Count(string(output), "postgres transaction guard test=") != 1 {
		t.Fatal("held cleanup child did not emit exactly one guard diagnostic")
	}
	line := `(?m)^\s*\S+\.go:[0-9]+: ` + postgresHeldDiagnostic(t.Name()+"/leaving") + `\r?$`
	if !regexp.MustCompile(line).Match(output) {
		t.Fatal("held cleanup child did not identify the leaving test as other")
	}
	if len(regexp.MustCompile(`(?m)^\s*\S+\.go:[0-9]+: `).FindAllIndex(output, -1)) != 1 {
		t.Fatal("held cleanup child reported an additional fixture failure")
	}
}

// A query tracer observes database calls. Check the two observation paths for an
// explicit pause without making their tests depend on OS scheduling.
func TestPostgresTransactionGuardObservationNoSleep(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "postgres_transactions.go", nil, 0)
	if err != nil {
		t.Fatal("could not parse transaction guard source")
	}
	paths := make(map[string]ast.Node)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		switch fn.Name.Name {
		case "postgresOpenTransactions":
			paths["observation"] = fn.Body
		case "registerPostgresTransactionGuard":
			for node := range ast.Preorder(fn.Body) {
				call, ok := node.(*ast.CallExpr)
				if !ok || len(call.Args) != 1 {
					continue
				}
				selector, ok := call.Fun.(*ast.SelectorExpr)
				if ok && selector.Sel.Name == "Cleanup" {
					paths["cleanup"] = call.Args[0]
				}
			}
		}
	}
	for _, name := range []string{"observation", "cleanup"} {
		path := paths[name]
		if path == nil {
			t.Fatalf("could not find %s in guard source", name)
		}
		for node := range ast.Preorder(path) {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				continue
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if ok && selector.Sel.Name == "Sleep" {
				if pkg, ok := selector.X.(*ast.Ident); ok && pkg.Name == "time" {
					t.Errorf("%s calls time.Sleep", name)
				}
			}
		}
	}
}
