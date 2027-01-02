package main

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/witwave-ai/witself/internal/localcell/update/probe"
	"github.com/witwave-ai/witself/internal/store"
	"github.com/witwave-ai/witself/internal/testenv"
)

const (
	probePostgresAdmin         = "probe_fixture_admin"
	probePostgresHost          = "127.0.0.1"
	probePostgresAccount       = "probe_fixture_default"
	probePostgresSocketLimit   = 103 // Darwin's usable sockaddr_un path bytes.
	probePostgresChildEnv      = "WITSELF_PROBE_POSTGRES_CHILD"
	probePostgresExitedReceipt = "postgres-exited"
)

func requireProbePostgres(t *testing.T) string {
	t.Helper()
	pgbin := os.Getenv("WITSELF_LOCALCELL_PGBIN")
	if pgbin == "" {
		_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: no PostgreSQL binaries\n", t.Name())
		t.Skip("no PostgreSQL binaries")
	}
	return pgbin
}

func TestUpdateRestrictedProbePostgres(t *testing.T) {
	pg := startProbePostgres(t, requireProbePostgres(t), "s")
	for _, row := range []struct {
		name string
		want updateProbeOutcome
	}{
		{"happy", updateProbeReleased},
		{"wrong_start", updateProbeSessionMismatch},
		{"wrong_account", updateProbeAccountMismatch},
		{"missing_sync", updateProbeEvidenceAbsent},
		{"under_granted", updateProbeReadDenied},
		{"expired", updateProbeRefused},
		{"aggregate_resolution", updateProbeReleased},
		{"wrong_marker", updateProbeSessionMismatch},
		{"sequence", updateProbeReleased},
		{"type_resolution", updateProbeReleased},
		{"transaction_open", updateProbeProtocolFailed},
		{"transaction_failed", updateProbeProtocolFailed},
		{"tcp_address", updateProbeReleased},
		{"backend_ended", probe.SessionLost},
		{"channel_closed", probe.ChannelLost},
		{"hold_expired", probe.HoldExpired},
		{"postmaster_restarted", probe.SessionLost},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newProbePostgresDatabase(t, pg, row.name)
			f.run(t, row.name, row.want)
			if row.name == "tcp_address" {
				f.run(t, "wrong_tcp_address", updateProbeSessionMismatch)
			}
		})
	}
}

type probePostgres struct {
	root, socket, port string
	marker             updateProbeMarker
	start              int64
	control            *pgx.Conn
	launch             func(*testing.T) (*os.File, chan error)
	shutdown           *os.File
	exited             chan error
}

func TestUpdateRestrictedProbePostgresFixture(t *testing.T) {
	t.Run("socket_length", func(t *testing.T) {
		const ciTemp = "/Users/runner/work/_temp/lc-pg16/testtmp"
		socket := filepath.Join(ciTemp, "p4294967295", "s")
		if _, err := probePostgresSocketPath(socket, "65535"); err != nil {
			t.Fatal(err)
		}
		separator := string(filepath.Separator)
		boundary := strings.Repeat("a", probePostgresSocketLimit-len(separator+".s.PGSQL.65535"))
		if _, err := probePostgresSocketPath(boundary, "65535"); err != nil {
			t.Fatal(err)
		}
		if _, err := probePostgresSocketPath(boundary+"a", "65535"); err == nil {
			t.Fatal("oversized PostgreSQL socket path was accepted")
		}
	})
	t.Run("inherited_settings", func(t *testing.T) {
		pgbin := requireProbePostgres(t)
		t.Setenv("PGSSLCERTMODE", "allow")
		t.Setenv("PGSERVICE", "probe-fixture-missing-service")
		t.Run("private_cluster", func(t *testing.T) {
			startProbePostgres(t, pgbin, "s")
			for _, name := range []string{"PGSSLCERTMODE", "PGSERVICE"} {
				if _, exists := os.LookupEnv(name); exists {
					t.Fatalf("inherited %s was left in the environment", name)
				}
			}
		})
		if os.Getenv("PGSSLCERTMODE") != "allow" || os.Getenv("PGSERVICE") != "probe-fixture-missing-service" {
			t.Fatal("inherited PostgreSQL settings were not restored")
		}
	})
	t.Run("space_and_plus", func(t *testing.T) {
		startProbePostgres(t, requireProbePostgres(t), "s + x")
	})
	t.Run("parent_exit", testProbePostgresParentExit)
}

func testProbePostgresParentExit(t *testing.T) {
	pgbin := requireProbePostgres(t)
	root, err := os.MkdirTemp("", "p")
	if err != nil {
		t.Fatal("fixture child temporary directory could not be created")
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error("fixture child temporary directory could not be removed")
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cmd := probePostgresChildCommand(ctx, t)
	cmd.Env = []string{"TMPDIR=" + root, "WITSELF_LOCALCELL_PGBIN=" + pgbin, probePostgresChildEnv + "=exit"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("fixture child could not start PostgreSQL and exit: %v", err)
	}
	dir, port, found := strings.Cut(strings.TrimSuffix(string(out), "\n"), "\n")
	portNumber, portErr := strconv.ParseUint(port, 10, 16)
	if !found || filepath.Dir(dir) != root || portErr != nil || portNumber == 0 {
		t.Fatal("fixture child did not identify its private ready socket")
	}
	socketPath, err := probePostgresSocketPath(filepath.Join(dir, "s"), port)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		// The owner writes the receipt only after reaping its exact postmaster.
		if _, err := os.Stat(filepath.Join(dir, probePostgresExitedReceipt)); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal("fixture child exit receipt could not be inspected")
		}
		select {
		case <-deadline.C:
			t.Fatal("postmaster remained after its starting test process exited")
		case <-ticker.C:
		}
	}
	conn, err := net.DialTimeout("unix", socketPath, time.Second)
	if err == nil {
		_ = conn.Close()
		t.Fatal("private PostgreSQL socket still answered after parent exit")
	}
	if !probePostgresRuntimeFilesGone(filepath.Join(dir, "data"), socketPath) {
		t.Fatal("private PostgreSQL runtime files remained after parent exit")
	}
}

func probePostgresSocketPath(socket, port string) (string, error) {
	path := filepath.Join(socket, ".s.PGSQL."+port)
	if len(path) > probePostgresSocketLimit {
		return path, fmt.Errorf("PostgreSQL socket path is %d bytes, maximum is %d", len(path), probePostgresSocketLimit)
	}
	return path, nil
}

func startProbePostgres(t *testing.T, pgbin, socketDir string) *probePostgres {
	t.Helper()
	if !filepath.IsAbs(pgbin) {
		t.Fatal("PostgreSQL binary directory must be absolute")
	}
	root, err := os.MkdirTemp("", "p")
	if err != nil {
		t.Fatal("private PostgreSQL directory could not be created")
	}
	// Register first so the process and connection cleanups run before removal.
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error("private PostgreSQL directory could not be removed")
		}
	})
	for _, item := range os.Environ() {
		key, value, _ := strings.Cut(item, "=")
		if strings.HasPrefix(key, "PG") {
			t.Setenv(key, value) // Register restoration, including values that were already empty.
			if err := os.Unsetenv(key); err != nil {
				t.Fatal("inherited PostgreSQL setting could not be unset")
			}
		}
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("WITSELF_HOME", home)
	socket := filepath.Join(root, socketDir)
	if err := os.Mkdir(socket, 0o700); err != nil {
		t.Fatal("private PostgreSQL socket directory could not be created")
	}
	data := filepath.Join(root, "data")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	processEnv := []string{"HOME=" + home, "TMPDIR=" + root, "LC_ALL=C", "TZ=UTC"}
	for _, name := range []string{"postgres", "initdb"} {
		cmd := exec.CommandContext(ctx, filepath.Join(pgbin, name), "--version")
		cmd.Dir, cmd.Env = root, processEnv
		out, err := cmd.Output()
		fields := strings.Fields(string(out))
		if err != nil || len(fields) < 3 || fields[0] != name || fields[1] != "(PostgreSQL)" ||
			!strings.HasPrefix(fields[2], "16.") {
			t.Fatal("required PostgreSQL 16 executable is unavailable")
		}
	}
	init := exec.CommandContext(ctx, filepath.Join(pgbin, "initdb"), "-D", data, "--username",
		probePostgresAdmin, "--auth=trust", "--no-locale", "--encoding=UTF8", "--no-sync")
	init.Dir, init.Env = root, processEnv
	if err := init.Run(); err != nil {
		t.Fatal("private PostgreSQL initialization failed")
	}
	version, err := os.ReadFile(filepath.Join(data, "PG_VERSION"))
	if err != nil || string(version) != "16\n" {
		t.Fatal("initialized PostgreSQL major differs")
	}
	// Bind the administrator to the private socket. A fixture login can only
	// use the database named for its synthetic login role.
	const hba = "local all " + probePostgresAdmin + " trust\nlocal sameuser all trust\nhost sameuser all " + probePostgresHost + "/32 trust\n"
	if err := os.WriteFile(filepath.Join(data, "pg_hba.conf"), []byte(hba), 0o600); err != nil {
		t.Fatal("private PostgreSQL access rules could not be written")
	}
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		t.Fatal("fixture startup marker could not be chosen")
	}
	marker := updateProbeMarker("update-" + base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(entropy[:]))
	portLease, err := net.Listen("tcp4", net.JoinHostPort(probePostgresHost, "0"))
	if err != nil {
		t.Fatal("fixture TCP port could not be selected")
	}
	port := strconv.Itoa(portLease.Addr().(*net.TCPAddr).Port)
	socketPath, err := probePostgresSocketPath(socket, port)
	if err != nil {
		_ = portLease.Close()
		t.Fatal(err)
	}
	if portLease.Close() != nil {
		t.Fatal("fixture TCP port lease could not be released")
	}
	pg := &probePostgres{root: root, socket: socket, port: port, marker: marker}
	pg.launch = func(t *testing.T) (*os.File, chan error) {
		t.Helper()
		return launchProbePostgresOwner(t, root, processEnv, filepath.Join(pgbin, "postgres"),
			"-D", data, "-h", probePostgresHost, "-p", port, "-k", socket,
			"-c", "cluster_name="+string(marker), "-c", "unix_socket_permissions=0700", "-c", "statement_timeout=15000")
	}
	t.Cleanup(func() {
		if pg.control != nil {
			closeProbePostgresConnection(t, pg.control)
		}
		pg.stop(t)
		if !probePostgresRuntimeFilesGone(data, socketPath) {
			t.Error("private PostgreSQL left runtime files")
		}
	})

	pg.shutdown, pg.exited = pg.launch(t)
	pg.control = waitProbePostgres(ctx, t, pg, pg.exited)
	var observedMarker, observedAddress, observedData string
	var observedPort, major int
	var recovery bool
	var start time.Time
	err = pg.control.QueryRow(ctx, `SELECT pg_catalog.current_setting('cluster_name'),
pg_catalog.current_setting('listen_addresses'), pg_catalog.current_setting('data_directory'),
pg_catalog.current_setting('port')::integer, pg_catalog.current_setting('server_version_num')::integer / 10000,
pg_catalog.pg_is_in_recovery(), pg_catalog.pg_postmaster_start_time()`).Scan(
		&observedMarker, &observedAddress, &observedData, &observedPort, &major, &recovery, &start)
	if err != nil || observedMarker != string(marker) || observedAddress != probePostgresHost ||
		observedData != data || strconv.Itoa(observedPort) != port || major != 16 || recovery || start.UnixMicro() <= 0 {
		t.Fatal("private PostgreSQL readiness did not establish startup identity")
	}
	pg.start = start.UnixMicro()
	for _, name := range []string{"postgres", "template0", "template1"} {
		probePostgresExec(ctx, t, pg.control, "REVOKE ALL ON DATABASE "+pgx.Identifier{name}.Sanitize()+" FROM PUBLIC")
	}
	roles := store.SyncPrincipalRoleNames()
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if pg.control == nil {
			t.Error("fixture migration roles could not be checked after PostgreSQL stopped")
			return
		}
		for _, name := range roles {
			if _, err := pg.control.Exec(cleanup, "DROP ROLE IF EXISTS "+pgx.Identifier{name}.Sanitize()); err != nil {
				t.Error("fixture migration role cleanup failed")
			}
		}
	})
	if err := testenv.EnsureSyncPrincipalRoles(ctx, pg.control, roles...); err != nil {
		t.Fatal("fixture sync migration roles could not be provisioned")
	}
	return pg
}

func (pg *probePostgres) stop(t *testing.T) {
	t.Helper()
	if pg.shutdown != nil {
		stopProbePostgres(t, pg.shutdown, pg.exited)
		pg.shutdown, pg.exited = nil, nil
	}
}

func (pg *probePostgres) restart(ctx context.Context, t *testing.T) {
	t.Helper()
	closeProbePostgresConnection(t, pg.control)
	pg.control = nil
	pg.stop(t)
	socket, err := probePostgresSocketPath(pg.socket, pg.port)
	if err != nil || !probePostgresRuntimeFilesGone(filepath.Join(pg.root, "data"), socket) {
		t.Fatal("previous PostgreSQL left runtime files before restart")
	}
	pg.shutdown, pg.exited = pg.launch(t)
	pg.control = waitProbePostgres(ctx, t, pg, pg.exited)
	var start time.Time
	err = pg.control.QueryRow(ctx, "SELECT pg_catalog.pg_postmaster_start_time()").Scan(&start)
	if err != nil || start.UnixMicro() <= pg.start {
		t.Fatal("same socket did not acquire a new postmaster")
	}
	pg.start = start.UnixMicro()
}

func (pg *probePostgres) dsn(host, user, db string) string {
	options := url.Values{
		"host": {host}, "port": {pg.port}, "sslmode": {"disable"},
		"passfile": {filepath.Join(pg.root, "absent.pgpass")},
	}
	// pgx decodes percent escapes and preserves literal plus signs in query values.
	u := url.URL{Scheme: "postgresql", User: url.User(user), Host: probePostgresHost, Path: "/" + db,
		RawQuery: strings.ReplaceAll(options.Encode(), "+", "%20")}
	return u.String()
}

func waitProbePostgres(ctx context.Context, t *testing.T, pg *probePostgres, exited chan error) *pgx.Conn {
	t.Helper()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		dial, cancel := context.WithTimeout(ctx, time.Second)
		conn, err := pgx.Connect(dial, pg.dsn(pg.socket, probePostgresAdmin, "postgres"))
		cancel()
		if err == nil {
			return conn
		}
		select {
		case result := <-exited:
			exited <- result
			t.Fatal("private PostgreSQL exited during startup")
		case <-ctx.Done():
			t.Fatal("private PostgreSQL readiness deadline expired")
		case <-ticker.C:
		}
	}
}

func probePostgresChildCommand(ctx context.Context, t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal("fixture test executable could not be found")
	}
	return exec.CommandContext(ctx, executable,
		append([]string{"-test.run=^TestUpdateRestrictedProbePostgresChild$", "--"}, args...)...)
}

func launchProbePostgresOwner(t *testing.T, root string, processEnv []string, args ...string) (*os.File, chan error) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal("private PostgreSQL shutdown pipe could not be created")
	}
	defer func() { _ = reader.Close() }()
	// Keep the owner alive through test cancellation so it can reap PostgreSQL.
	cmd := probePostgresChildCommand(context.Background(), t, args...)
	cmd.Dir, cmd.Env, cmd.Stdin = root, append(processEnv, probePostgresChildEnv+"=owner"), reader
	if err := cmd.Start(); err != nil {
		_ = writer.Close()
		t.Fatal("private PostgreSQL owner could not start")
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	return writer, exited
}

func TestUpdateRestrictedProbePostgresChild(t *testing.T) {
	switch os.Getenv(probePostgresChildEnv) {
	case "owner":
		ownProbePostgres(t, flag.Args())
	case "exit":
		pg := startProbePostgres(t, requireProbePostgres(t), "s")
		if _, err := fmt.Fprintln(os.Stdout, pg.root); err != nil {
			t.Fatal("fixture child could not report its ready socket")
		}
		if _, err := fmt.Fprintln(os.Stdout, pg.port); err != nil {
			t.Fatal("fixture child could not report its ready socket port")
		}
		// A timeout or external exit can leave the folder for the runner to remove.
		os.Exit(0)
	}
}

func ownProbePostgres(t *testing.T, args []string) {
	t.Helper()
	if len(args) == 0 || !filepath.IsAbs(args[0]) {
		t.Fatal("private PostgreSQL owner needs an absolute executable path")
	}
	// Ensure exec resets SIGINT to its default disposition even if this owner
	// inherited it ignored from an asynchronous launcher.
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	defer signal.Stop(interrupts)
	cmd := exec.Command(args[0], args[1:]...)
	if err := cmd.Start(); err != nil {
		t.Fatal("private PostgreSQL process could not start")
	}
	_, pipeErr := io.Copy(io.Discard, os.Stdin)
	// Wait only after signaling so a reaped child's PID cannot be reused here.
	signalErr := cmd.Process.Signal(os.Interrupt)
	waitErr := cmd.Wait()
	if pipeErr != nil || (signalErr != nil && !errors.Is(signalErr, os.ErrProcessDone)) || waitErr != nil {
		t.Fatal("private PostgreSQL owner could not shut down its child cleanly")
	}
	if err := os.WriteFile(probePostgresExitedReceipt, nil, 0o600); err != nil {
		t.Fatal("private PostgreSQL owner could not record that it reaped its child")
	}
}

func stopProbePostgres(t *testing.T, shutdown *os.File, exited <-chan error) {
	t.Helper()
	if err := shutdown.Close(); err != nil {
		t.Error("private PostgreSQL shutdown pipe could not be closed")
	}
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case err := <-exited:
		if err != nil {
			t.Error("private PostgreSQL did not exit cleanly")
		}
	case <-timer.C:
		t.Error("private PostgreSQL shutdown deadline expired")
	}
}

func probePostgresRuntimeFilesGone(data, socketPath string) bool {
	for _, name := range []string{filepath.Join(data, "postmaster.pid"), socketPath, socketPath + ".lock"} {
		if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}

func closeProbePostgresConnection(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := conn.Close(ctx); err != nil {
		t.Error("fixture observation connection did not close cleanly")
	}
}

type probePostgresDatabase struct {
	pg    *probePostgres
	name  string
	admin *pgx.Conn
}

func newProbePostgresDatabase(t *testing.T, pg *probePostgres, row string) *probePostgresDatabase {
	t.Helper()
	f := &probePostgresDatabase{pg: pg, name: "probe_" + row}
	t.Cleanup(func() { f.cleanup(t) })
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	id := pgx.Identifier{f.name}.Sanitize()
	probePostgresExec(ctx, t, pg.control, "CREATE ROLE "+id+" LOGIN NOINHERIT")
	probePostgresExec(ctx, t, pg.control, "CREATE DATABASE "+id+" TEMPLATE template0")
	probePostgresExec(ctx, t, pg.control, "REVOKE ALL ON DATABASE "+id+" FROM PUBLIC")
	probePostgresExec(ctx, t, pg.control, "GRANT CONNECT ON DATABASE "+id+" TO "+id)
	dsn := pg.dsn(pg.socket, probePostgresAdmin, f.name)

	var err error
	f.admin, err = pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("fixture database administration connection failed")
	}
	migrateProbePostgres(ctx, t, dsn, f.admin)
	probePostgresExec(ctx, t, f.admin, "REVOKE ALL ON SCHEMA public FROM PUBLIC")
	probePostgresExec(ctx, t, f.admin, "REVOKE ALL ON ALL ROUTINES IN SCHEMA public FROM PUBLIC")
	probePostgresExec(ctx, t, f.admin, "GRANT USAGE ON SCHEMA public TO "+id)
	probePostgresExec(ctx, t, f.admin, "GRANT SELECT ON public.goose_db_version TO "+id)
	tables := []string{"goose_db_version"}
	if row == "missing_sync" {
		probePostgresExec(ctx, t, f.admin, "DROP TABLE public.witself_sync_schema_version")
	} else {
		probePostgresExec(ctx, t, f.admin, "GRANT SELECT ON public.witself_sync_schema_version TO "+id)
		tables = append(tables, "witself_sync_schema_version")
	}
	if row != "under_granted" {
		probePostgresExec(ctx, t, f.admin, "GRANT SELECT ON public.accounts TO "+id)
		tables = append(tables, "accounts")
	}
	if row == "happy" {
		f.assertNonsequencePrivilege(ctx, t, tables[0])
	}
	f.assertRole(ctx, t, tables)
	return f
}

func migrateProbePostgres(ctx context.Context, t *testing.T, dsn string, admin *pgx.Conn) {
	t.Helper()
	s, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal("fixture migration connection failed")
	}
	defer s.Close()
	// The nonparallel fixture uses the store's normal migrations. Keep their
	// diagnostics private even if a migration unexpectedly fails.
	output := log.Writer()
	log.SetOutput(io.Discard)
	defer log.SetOutput(output)
	if err := s.MigrateContext(ctx); err != nil {
		t.Fatal("fixture core migration failed")
	}
	probePostgresExec(ctx, t, admin, "INSERT INTO public.accounts (id, is_default, status) VALUES ($1, true, 'active')",
		probePostgresAccount)
	if err := s.MigrateSync(ctx); err != nil {
		t.Fatal("fixture sync migration failed")
	}
}

func probePostgresExec(ctx context.Context, t *testing.T, conn *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(ctx, sql, args...); err != nil {
		t.Fatal("fixture SQL setup or control failed")
	}
}

const probePostgresSequencePrivilege = `CASE WHEN seq.relkind = 'S'
    THEN pg_catalog.has_sequence_privilege(r.oid, seq.oid, 'USAGE, SELECT, UPDATE')
    ELSE false END`

func (f *probePostgresDatabase) assertNonsequencePrivilege(ctx context.Context, t *testing.T, table string) {
	t.Helper()
	const projection = `SELECT seq.relkind::text, ` + probePostgresSequencePrivilege + `, count(*) OVER ()
    FROM pg_catalog.pg_class AS seq
    JOIN pg_catalog.pg_namespace AS n ON seq.relnamespace = n.oid
    CROSS JOIN pg_catalog.pg_roles AS r
    WHERE r.rolname = $1 AND n.nspname = 'public' AND seq.relname = $2`
	var kind string
	var hasPrivilege bool
	var matches int64
	if err := f.admin.QueryRow(ctx, projection, f.name, table).Scan(&kind, &hasPrivilege, &matches); err != nil {
		t.Fatal("nonsequence privilege regression query or scan failed")
	}
	if matches != 1 || kind != "r" || hasPrivilege {
		t.Fatal("nonsequence privilege regression result invalid")
	}
}

func (f *probePostgresDatabase) assertRole(ctx context.Context, t *testing.T, tables []string) {
	t.Helper()
	const privileges = `SELECT r.rolcanlogin AND NOT
(r.rolsuper OR r.rolinherit OR r.rolcreaterole OR r.rolcreatedb OR r.rolreplication OR r.rolbypassrls)
AND NOT EXISTS (SELECT FROM pg_catalog.pg_auth_members WHERE member = r.oid)
AND d.datdba <> r.oid AND pg_catalog.has_database_privilege(r.oid, d.oid, 'CONNECT')
AND NOT pg_catalog.has_database_privilege(r.oid, d.oid, 'CONNECT WITH GRANT OPTION, CREATE, TEMPORARY')
AND NOT EXISTS (SELECT FROM pg_catalog.pg_database AS other
	WHERE other.oid <> d.oid AND pg_catalog.has_database_privilege(r.oid, other.oid, 'CONNECT'))
AND n.nspowner <> r.oid AND pg_catalog.has_schema_privilege(r.oid, n.oid, 'USAGE')
AND NOT pg_catalog.has_schema_privilege(r.oid, n.oid, 'USAGE WITH GRANT OPTION, CREATE')
AND NOT EXISTS (SELECT FROM pg_catalog.pg_proc AS p WHERE p.pronamespace = n.oid
	AND pg_catalog.has_function_privilege(r.oid, p.oid, 'EXECUTE'))
AND NOT EXISTS (SELECT FROM pg_catalog.pg_class AS seq WHERE seq.relnamespace = n.oid AND seq.relkind = 'S'
	AND ` + probePostgresSequencePrivilege + `)
AND NOT EXISTS (
	SELECT FROM pg_catalog.pg_class AS c
	WHERE c.relnamespace = n.oid AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
	AND (c.relowner = r.oid OR pg_catalog.has_table_privilege(r.oid, c.oid, 'SELECT') <> (c.relname::text = ANY($2::text[]))
		OR pg_catalog.has_table_privilege(r.oid, c.oid,
			'SELECT WITH GRANT OPTION, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER')
		OR pg_catalog.has_any_column_privilege(r.oid, c.oid, 'INSERT, UPDATE, REFERENCES'))
)
FROM pg_catalog.pg_roles AS r, pg_catalog.pg_database AS d, pg_catalog.pg_namespace AS n
WHERE r.rolname = $1 AND d.datname = pg_catalog.current_database() AND n.nspname = 'public'`
	var leastPrivilege bool
	if err := f.admin.QueryRow(ctx, privileges, f.name, tables).Scan(&leastPrivilege); err != nil || !leastPrivilege {
		t.Fatal("fixture login is not a restricted non-owner")
	}
}

func (f *probePostgresDatabase) cleanup(t *testing.T) {
	t.Helper()
	if f.admin != nil {
		closeProbePostgresConnection(t, f.admin)
	}
	if f.pg.control == nil {
		t.Error("fixture database and role could not be checked after PostgreSQL stopped")
		return
	}
	f.assertNoRoleSessions(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	id := pgx.Identifier{f.name}.Sanitize()
	if _, err := f.pg.control.Exec(ctx, "DROP DATABASE IF EXISTS "+id+" WITH (FORCE)"); err != nil {
		t.Error("fixture database cleanup failed")
	}
	if _, err := f.pg.control.Exec(ctx, "DROP ROLE IF EXISTS "+id); err != nil {
		t.Error("fixture role cleanup failed")
	}
	var gone bool
	if err := f.pg.control.QueryRow(ctx, `SELECT NOT EXISTS (SELECT FROM pg_catalog.pg_database WHERE datname = $1)
AND NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = $1)`, f.name).Scan(&gone); err != nil || !gone {
		t.Error("fixture database or role remained after cleanup")
	}
}

func (f *probePostgresDatabase) assertNoRoleSessions(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		var remaining int
		err := f.pg.control.QueryRow(ctx, `SELECT count(*) FROM pg_catalog.pg_stat_activity WHERE usename = $1`, f.name).Scan(&remaining)
		if err != nil {
			t.Error("fixture session cleanup could not be observed")
			return
		}
		if remaining == 0 {
			return
		}
		select {
		case <-ctx.Done():
			t.Error("fixture role sessions remained after close")
			return
		case <-ticker.C:
		}
	}
}

type probePostgresDeadlineObserver struct {
	context.Context
	channel          *fixtureProbeChannel
	checkedAfterTake bool
}

func (ctx *probePostgresDeadlineObserver) Deadline() (time.Time, bool) {
	if ctx.channel.takes > 0 {
		ctx.checkedAfterTake = true
	}
	return ctx.Context.Deadline()
}

func (f *probePostgresDatabase) run(t *testing.T, row string, want updateProbeOutcome) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	binding := fixtureProbeBinding(updateProbeServerRole)
	binding.Candidate = updateProbeCandidate{
		Identity: "private-fixture-candidate", Database: f.name, Role: f.name,
		DefaultAccount: probePostgresAccount, Marker: f.pg.marker,
	}
	start := f.pg.start
	handoff := byte('I')
	var measuredPeer updateProbePeer
	switch row {
	case "wrong_start":
		start++
	case "wrong_account":
		binding.Candidate.DefaultAccount = "another-fixture-account"
	case "aggregate_resolution":
		f.assertAggregateControl(ctx, t)
	case "wrong_marker":
		prefix := "update-A"
		if strings.HasPrefix(string(f.pg.marker), prefix) {
			prefix = "update-B"
		}
		binding.Candidate.Marker = updateProbeMarker(prefix + string(f.pg.marker[len(prefix):]))
	case "sequence":
		f.assertSequenceControl(ctx, t)
	case "type_resolution":
		f.assertTypeControl(ctx, t)
	case "transaction_open":
		handoff = 'T'
	case "transaction_failed":
		handoff = 'E'
	case "tcp_address":
		measuredPeer = f.observeTCP(ctx, t)
	}

	ch := newFixtureProbeChannel(binding)
	wantAcquisitions := 1
	var expiry *probePostgresDeadlineObserver
	if row == "expired" {
		ch.grant.Expires = time.Now().Add(-time.Second)
		wantAcquisitions = 0
		// Give the caller the earlier live deadline so the probe's outer timeout
		// delegates Deadline. An expired grant must return before the probe tries
		// to derive a deadline from it, which would independently refuse the call.
		shorter, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		defer cancel()
		expiry = &probePostgresDeadlineObserver{Context: shorter, channel: ch}
		ctx = expiry
	}
	var conn *probePostgresWireConn
	var retained updateProbeRetained
	acquisitions := 0
	acquire := func(ctx context.Context) (updateProbeSession, error) {
		acquisitions++
		if acquisitions != wantAcquisitions {
			t.Fatal("unexpected fixture probe acquisition")
		}
		var pid int64
		conn, pid = f.openWire(ctx, t, handoff, row == "postmaster_restarted")
		remote := conn.RemoteAddr()
		retained = updateProbeRetained{
			Candidate: binding.Candidate.Identity, BackendPID: pid, PostmasterStart: start,
			Peer: updateProbePeer{Network: remote.Network(), Address: remote.String()},
		}
		if row == "wrong_tcp_address" {
			retained.Peer.Address = net.JoinHostPort("127.0.0.2", f.pg.port)
		}
		var role, database string
		err := f.admin.QueryRow(ctx, `SELECT usename, datname FROM pg_catalog.pg_stat_activity WHERE pid = $1`,
			int32(pid)).Scan(&role, &database)
		if err != nil || role != f.name || database != f.name {
			_ = conn.Conn.Close()
			t.Fatal("transferred backend did not match fixture ownership")
		}
		return updateProbeSession{Conn: conn, Retained: retained}, nil
	}
	deliveryDeadline, _ := ctx.Deadline()
	if expiry != nil {
		// Preserve delegation to the observed caller deadline so a new deadline
		// derived from an expired grant is distinguishable from early refusal.
		deliveryDeadline = deliveryDeadline.Add(time.Second)
	}
	holdDeadline := deliveryDeadline.Add(time.Minute)
	if row == "hold_expired" {
		deliveryDeadline = time.Now().Add(4 * time.Second)
		holdDeadline = deliveryDeadline.Add(time.Second)
	}
	checkHold := f.configureHold(t, row, ch)
	channel := ch.operations()
	if checkHold != nil {
		channel.SendAnswer = func(ctx context.Context, answer probe.Answer) error {
			f.assertIdleProbeBackend(ctx, t, int32(answer.Proof.BackendPID))
			return ch.send(ctx, answer)
		}
	}
	got := probe.Run(ctx, updateProbeServerRole, probe.Request{
		Deadline: deliveryDeadline, HoldDeadline: holdDeadline, Binding: binding, Process: binding.Process,
		Channel: channel, Acquire: acquire, Core: store.SchemaVersion(), Sync: store.SyncSchemaVersion(),
	})
	assertFixtureProbeOutcome(t, got, want)
	if expiry != nil && expiry.checkedAfterTake {
		t.Fatal("expired grant reached deadline setup instead of immediate refusal")
	}
	if acquisitions != wantAcquisitions || (wantAcquisitions == 1 && (conn == nil || conn.closes != 1)) ||
		(wantAcquisitions == 0 && conn != nil) {
		t.Fatal("fixture probe acquisition or owned close count differs")
	}
	if row == "transaction_open" || row == "transaction_failed" {
		t.Logf("invalid transaction handoff observed refusal class %d", got)
	}
	if row == "wrong_marker" && conn.writes != 5 {
		t.Fatal("marker refusal did not stop after the session read and cleanup")
	}
	if row == "wrong_tcp_address" && conn.writes != 0 {
		t.Fatal("wrong retained TCP address reached SQL")
	}
	if want != updateProbeReleased && checkHold == nil {
		assertFixtureProbeChannel(t, ch, 1, 0, 0, 0)
		return
	}
	assertFixtureProbeChannel(t, ch, 1, 1, 1, 1)
	answer := updateProbeAnswer{Version: 1, Binding: binding, Process: binding.Process, Proof: updateProbeProof{
		Candidate: binding.Candidate.Identity, Marker: f.pg.marker, Peer: retained.Peer,
		Database: f.name, Role: f.name, SessionRole: f.name, ReadOnly: true,
		BackendPID: retained.BackendPID, PostmasterStart: start,
		Core: store.SchemaVersion(), Sync: store.SyncSchemaVersion(), DefaultAccount: probePostgresAccount,
	}}
	if ch.delivered[0] != answer {
		t.Fatal("delivered private PostgreSQL proof differs from fixture observations")
	}
	if row == "tcp_address" && ch.delivered[0].Proof.Peer != measuredPeer {
		t.Fatal("probe peer differs from the independently observed TCP server")
	}
	if row == "postmaster_restarted" {
		socket, err := probePostgresSocketPath(f.pg.socket, f.pg.port)
		if err != nil || retained.Peer != (probe.Peer{Network: "unix", Address: socket}) {
			t.Fatal("proved backend did not use the restarted PostgreSQL socket")
		}
	}
	if checkHold != nil {
		checkHold()
	}
}

func (f *probePostgresDatabase) configureHold(t *testing.T, row string, ch *fixtureProbeChannel) func() {
	t.Helper()
	wantSamples := 0
	switch row {
	case "happy":
		wantSamples = 2
	case "backend_ended", "postmaster_restarted":
		wantSamples = 1
	case "channel_closed", "hold_expired":
	default:
		return nil
	}
	var samples []probe.Sample
	nextCalls := 0
	ch.sendSample = func(ctx context.Context, got probe.Sample) error {
		f.assertIdleProbeBackend(ctx, t, int32(ch.delivered[0].Proof.BackendPID))
		samples = append(samples, got)
		return nil
	}
	ch.nextRequest = func(ctx context.Context) (probe.HoldRequest, error) {
		nextCalls++
		if len(ch.delivered) != 1 {
			t.Fatal("coordinator asked for a sample before answer delivery")
		}
		pid := int32(ch.delivered[0].Proof.BackendPID)
		f.assertIdleProbeBackend(ctx, t, pid)
		switch row {
		case "happy":
			if len(samples) == wantSamples {
				return probe.HoldRequest{Kind: probe.RequestRelease}, nil
			}
		case "backend_ended":
			if len(samples) == wantSamples {
				var terminated bool
				err := f.admin.QueryRow(ctx, "SELECT pg_catalog.pg_terminate_backend($1, 5000)", pid).Scan(&terminated)
				if err != nil || !terminated {
					t.Fatal("administrator could not terminate the proved backend")
				}
			}
		case "channel_closed":
			requests := make(chan probe.HoldRequest)
			close(requests)
			next, open := <-requests
			if !open {
				return probe.HoldRequest{}, io.EOF
			}
			return next, nil
		case "hold_expired":
			<-ctx.Done()
			return probe.HoldRequest{}, ctx.Err()
		case "postmaster_restarted":
			if len(samples) == wantSamples {
				closeProbePostgresConnection(t, f.admin)
				f.admin = nil
				f.pg.restart(ctx, t)
			}
		}
		return probe.HoldRequest{Kind: probe.RequestSample, Round: probe.AddressFingerprint(strconv.Itoa(nextCalls))}, nil
	}
	return func() {
		t.Helper()
		if nextCalls != wantSamples+1 {
			t.Fatalf("coordinator requests=%d, want %d", nextCalls, wantSamples+1)
		}
		if len(samples) != wantSamples {
			t.Fatalf("sample deliveries=%d, want %d", len(samples), wantSamples)
		}
		answer := ch.delivered[0]
		for index, sample := range samples {
			want := probe.Sample{
				Version: answer.Version, Binding: answer.Binding, Sequence: uint64(index + 1),
				Round:      probe.AddressFingerprint(strconv.Itoa(index + 1)),
				BackendPID: answer.Proof.BackendPID, PostmasterStart: answer.Proof.PostmasterStart,
				Marker: answer.Proof.Marker, Database: answer.Proof.Database, Role: answer.Proof.Role,
				SessionRole: answer.Proof.SessionRole, ReadOnly: answer.Proof.ReadOnly,
			}
			if sample != want {
				t.Fatalf("sample %d changed the binding or proved session", index+1)
			}
		}
	}
}

func (f *probePostgresDatabase) assertIdleProbeBackend(ctx context.Context, t *testing.T, pid int32) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		var idle bool
		err := f.pg.control.QueryRow(ctx, `SELECT count(*) = 1 AND
COALESCE(bool_and(pid = $1 AND state = 'idle' AND xact_start IS NULL), false)
FROM pg_catalog.pg_stat_activity WHERE usename = $2`, pid, f.name).Scan(&idle)
		if err != nil {
			t.Fatal("administrator could not observe the held backend")
		}
		if idle {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("probe backend did not wait idle and outside a transaction")
		case <-ticker.C:
		}
	}
}

// Count complete frontend flushes after transfer without recording their bytes.
type probePostgresWireConn struct {
	fixtureProbeConn
	writes int
}

func (c *probePostgresWireConn) Write(data []byte) (int, error) {
	c.writes++
	return c.Conn.Write(data)
}

func (f *probePostgresDatabase) openWire(ctx context.Context, t *testing.T, handoff byte, local bool) (owned *probePostgresWireConn, pid int64) {
	t.Helper()
	network, address := "tcp4", net.JoinHostPort(probePostgresHost, f.pg.port)
	if local {
		socket, err := probePostgresSocketPath(f.pg.socket, f.pg.port)
		if err != nil {
			t.Fatal("private PostgreSQL socket path could not be determined")
		}
		network, address = "unix", socket
	}
	dialer := net.Dialer{}
	conn, err := dialer.DialContext(ctx, network, address)
	if err != nil {
		t.Fatal("probe fixture connection failed")
	}
	defer func() {
		if owned == nil {
			_ = conn.Close()
		}
	}()
	deadline, ok := ctx.Deadline()
	if !ok || conn.SetDeadline(deadline) != nil {
		t.Fatal("probe fixture startup deadline could not be set")
	}
	// The one-byte reader prevents read-ahead across the ReadyForQuery handoff.
	wire := pgproto3.NewFrontend(iotest.OneByteReader(conn), conn)
	wire.Send(&pgproto3.StartupMessage{ProtocolVersion: pgproto3.ProtocolVersionNumber,
		Parameters: map[string]string{"user": f.name, "database": f.name, "client_encoding": "UTF8"}})
	if wire.Flush() != nil {
		t.Fatal("probe fixture startup write failed")
	}
	pid = receiveProbePostgresStartup(t, wire)
	if handoff != 'I' {
		assertProbePostgresWireExchange(t, wire, "BEGIN", "BEGIN", "", 'T')
	}
	if handoff == 'E' {
		assertProbePostgresWireExchange(t, wire, "SELECT 1/0", "", "22012", 'E')
	}
	return &probePostgresWireConn{fixtureProbeConn: fixtureProbeConn{Conn: conn}}, pid
}

func receiveProbePostgresStartup(t *testing.T, wire *pgproto3.Frontend) int64 {
	t.Helper()
	var authenticated bool
	var pid int64
	for {
		message, err := wire.Receive()
		if err != nil {
			t.Fatal("probe fixture startup response failed")
		}
		switch msg := message.(type) {
		case *pgproto3.AuthenticationOk:
			if authenticated {
				t.Fatal("probe fixture authentication response repeated")
			}
			authenticated = true
		case *pgproto3.ParameterStatus:
			if !authenticated || pid != 0 {
				t.Fatal("probe fixture startup parameter was out of sequence")
			}
		case *pgproto3.BackendKeyData:
			if !authenticated || pid != 0 || msg.ProcessID == 0 {
				t.Fatal("probe fixture backend process evidence invalid")
			}
			pid = int64(msg.ProcessID)
		case *pgproto3.ReadyForQuery:
			if pid <= 0 || msg.TxStatus != 'I' {
				t.Fatal("probe fixture startup was not idle and ready")
			}
			return pid
		default:
			t.Fatal("unexpected probe fixture startup message")
		}
	}
}

func assertProbePostgresWireExchange(t *testing.T, wire *pgproto3.Frontend, sql, tag, code string, state byte) {
	t.Helper()
	wire.SendQuery(&pgproto3.Query{String: sql})
	if wire.Flush() != nil {
		t.Fatal("invalid-handoff control write failed")
	}
	message, err := wire.Receive()
	if err != nil {
		t.Fatal("invalid-handoff control response failed")
	}
	switch msg := message.(type) {
	case *pgproto3.CommandComplete:
		if code != "" || string(msg.CommandTag) != tag {
			t.Fatal("invalid-handoff control completed unexpectedly")
		}
	case *pgproto3.ErrorResponse:
		if code == "" || msg.Code != code {
			t.Fatal("invalid-handoff control returned an unexpected SQL state")
		}
	default:
		t.Fatal("unexpected invalid-handoff control message")
	}
	message, err = wire.Receive()
	ready, ok := message.(*pgproto3.ReadyForQuery)
	if err != nil || !ok || ready.TxStatus != state {
		t.Fatal("invalid-handoff control did not establish its transaction state")
	}
}

func (f *probePostgresDatabase) withRole(ctx context.Context, t *testing.T, observe func(*pgx.Conn)) {
	t.Helper()
	conn, err := pgx.Connect(ctx, f.pg.dsn(probePostgresHost, f.name, f.name))
	if err != nil {
		t.Fatal("fixture role observation connection failed")
	}
	defer closeProbePostgresConnection(t, conn)
	observe(conn)
}

func (f *probePostgresDatabase) installResolutionPath(ctx context.Context, t *testing.T) {
	t.Helper()
	id := pgx.Identifier{f.name}.Sanitize()
	probePostgresExec(ctx, t, f.admin, "CREATE SCHEMA probe_control")
	probePostgresExec(ctx, t, f.admin, "GRANT USAGE ON SCHEMA probe_control TO "+id)
	probePostgresExec(ctx, t, f.admin, "ALTER ROLE "+id+" IN DATABASE "+id+" SET search_path TO probe_control, pg_catalog")
}

func (f *probePostgresDatabase) assertAggregateControl(ctx context.Context, t *testing.T) {
	t.Helper()
	f.installResolutionPath(ctx, t)
	probePostgresExec(ctx, t, f.admin, `CREATE FUNCTION probe_control.fixed_max(pg_catalog.int8, pg_catalog.int8)
RETURNS pg_catalog.int8 LANGUAGE SQL IMMUTABLE AS 'SELECT -1::pg_catalog.int8'`)
	probePostgresExec(ctx, t, f.admin, `CREATE AGGREGATE probe_control.max(pg_catalog.int8)
(SFUNC = probe_control.fixed_max, STYPE = pg_catalog.int8, INITCOND = '-1')`)

	f.withRole(ctx, t, func(conn *pgx.Conn) {
		const controls = `SELECT
(SELECT max(version_id) FROM public.goose_db_version WHERE is_applied),
(SELECT max(version_id) FROM public.witself_sync_schema_version WHERE is_applied),
(SELECT pg_catalog.max(version_id) FROM public.goose_db_version WHERE is_applied),
(SELECT pg_catalog.max(version_id) FROM public.witself_sync_schema_version WHERE is_applied)`
		var shadowCore, shadowSync, core, sync int
		if err := conn.QueryRow(ctx, controls).Scan(&shadowCore, &shadowSync, &core, &sync); err != nil ||
			shadowCore != -1 || shadowSync != -1 || core != store.SchemaVersion() || sync != store.SyncSchemaVersion() {
			t.Fatal("competing aggregate did not distinguish both real schema coordinates")
		}
	})
}

func (f *probePostgresDatabase) assertTypeControl(ctx context.Context, t *testing.T) {
	t.Helper()
	f.installResolutionPath(ctx, t)
	probePostgresExec(ctx, t, f.admin, `CREATE DOMAIN probe_control.text AS pg_catalog.text CHECK (VALUE = 'fixture_allowed')`)
	f.withRole(ctx, t, func(conn *pgx.Conn) {
		var shadowed bool
		if err := conn.QueryRow(ctx, `SELECT pg_catalog.pg_typeof('fixture_allowed'::text) = 'probe_control.text'::pg_catalog.regtype`).
			Scan(&shadowed); err != nil || !shadowed {
			t.Fatal("competing type did not resolve through the fixture role path")
		}
		if _, err := conn.Exec(ctx, `SELECT current_user::text`); !probePostgresSQLState(err, "23514") {
			t.Fatal("unqualified session-role cast did not exercise the competing type")
		}
	})
}

func probePostgresSQLState(err error, want string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == want
}

func (f *probePostgresDatabase) assertSequenceControl(ctx context.Context, t *testing.T) {
	t.Helper()
	id := pgx.Identifier{f.name}.Sanitize()
	probePostgresExec(ctx, t, f.admin, "CREATE SEQUENCE public.probe_control_sequence")
	probePostgresExec(ctx, t, f.admin, "GRANT USAGE ON SEQUENCE public.probe_control_sequence TO "+id)
	f.withRole(ctx, t, func(conn *pgx.Conn) {
		const next = "SELECT pg_catalog.nextval('public.probe_control_sequence')"
		var value int64
		if err := conn.QueryRow(ctx, next).Scan(&value); err != nil || value != 1 {
			t.Fatal("fixture role could not use its permitted sequence")
		}
		tx, err := conn.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal("sequence control could not start a read-only transaction")
		}
		_, opErr := tx.Exec(ctx, next)
		rollbackErr := tx.Rollback(ctx)
		if !probePostgresSQLState(opErr, "25006") || rollbackErr != nil {
			t.Fatal("sequence control did not show a read-only transaction refusal")
		}
		if err := conn.QueryRow(ctx, next).Scan(&value); err != nil || value != 2 {
			t.Fatal("read-only sequence refusal changed the sequence")
		}
	})
	probePostgresExec(ctx, t, f.admin, "REVOKE USAGE ON SEQUENCE public.probe_control_sequence FROM "+id)
	var granted bool
	if err := f.admin.QueryRow(ctx, `SELECT pg_catalog.has_sequence_privilege($1,
'public.probe_control_sequence', 'USAGE, SELECT, UPDATE')`, f.name).Scan(&granted); err != nil || granted {
		t.Fatal("fixture sequence control grant was not removed")
	}
}

func (f *probePostgresDatabase) observeTCP(ctx context.Context, t *testing.T) updateProbePeer {
	t.Helper()
	var peer updateProbePeer
	f.withRole(ctx, t, func(conn *pgx.Conn) {
		var serverIP, clientIP string
		var serverPort, clientPort int
		err := conn.QueryRow(ctx, `SELECT pg_catalog.host(pg_catalog.inet_server_addr()),
pg_catalog.inet_server_port(), pg_catalog.host(pg_catalog.inet_client_addr()), pg_catalog.inet_client_port()`).
			Scan(&serverIP, &serverPort, &clientIP, &clientPort)
		wire := conn.PgConn().Conn()
		remote, remoteOK := wire.RemoteAddr().(*net.TCPAddr)
		local, localOK := wire.LocalAddr().(*net.TCPAddr)
		if err != nil || !remoteOK || !localOK || serverIP != probePostgresHost || clientIP != probePostgresHost ||
			remote.IP.String() != serverIP || local.IP.String() != clientIP || serverPort != remote.Port ||
			clientPort != local.Port || strconv.Itoa(serverPort) != f.pg.port {
			t.Fatal("fixture server address and TCP endpoints did not reconcile")
		}
		peer = updateProbePeer{Network: remote.Network(), Address: net.JoinHostPort(serverIP, f.pg.port)}
	})
	return peer
}
