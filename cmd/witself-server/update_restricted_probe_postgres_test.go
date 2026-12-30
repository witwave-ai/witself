package main

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/witwave-ai/witself/internal/store"
	"github.com/witwave-ai/witself/internal/testenv"
)

const (
	probePostgresAdmin   = "probe_fixture_admin"
	probePostgresHost    = "127.0.0.1"
	probePostgresAccount = "probe_fixture_default"
)

func TestUpdateRestrictedProbePostgres(t *testing.T) {
	pgbin := os.Getenv("WITSELF_LOCALCELL_PGBIN")
	if pgbin == "" {
		_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: no PostgreSQL binaries\n", t.Name())
		t.Skip("no PostgreSQL binaries")
	}
	pg := startProbePostgres(t, pgbin)
	for _, row := range []struct {
		name string
		want updateProbeOutcome
	}{
		{"happy", updateProbeDelivered},
		{"wrong_start", updateProbeSessionMismatch},
		{"wrong_account", updateProbeAccountMismatch},
		{"missing_sync", updateProbeEvidenceAbsent},
		{"under_granted", updateProbeReadDenied},
		{"expired", updateProbeRefused},
		{"aggregate_resolution", updateProbeDelivered},
		{"wrong_marker", updateProbeSessionMismatch},
		{"sequence", updateProbeDelivered},
		{"type_resolution", updateProbeDelivered},
		{"transaction_open", updateProbeProtocolFailed},
		{"transaction_failed", updateProbeProtocolFailed},
		{"tcp_address", updateProbeDelivered},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newProbePostgresDatabase(t, pg, row.name)
			f.run(t, row.name, row.want)
		})
	}
}

type probePostgres struct {
	root, socket, port string
	marker             updateProbeMarker
	start              int64
	control            *pgx.Conn
}

func startProbePostgres(t *testing.T, pgbin string) *probePostgres {
	t.Helper()
	if !filepath.IsAbs(pgbin) {
		t.Fatal("PostgreSQL binary directory must be absolute")
	}
	for _, item := range os.Environ() {
		key, _, _ := strings.Cut(item, "=")
		if strings.HasPrefix(key, "PG") {
			t.Setenv(key, "")
		}
	}

	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("USERPROFILE", root)
	t.Setenv("WITSELF_HOME", root)
	socket := filepath.Join(root, "s")
	if err := os.Mkdir(socket, 0o700); err != nil {
		t.Fatal("private PostgreSQL socket directory could not be created")
	}
	data := filepath.Join(root, "data")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	processEnv := []string{"HOME=" + root, "TMPDIR=" + root, "LC_ALL=C", "TZ=UTC"}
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
	// Bind the administrator to the private socket. A TCP login can only use
	// its own fixture database, which is named for its synthetic login role.
	const hba = "local all " + probePostgresAdmin + " trust\nhost sameuser all " + probePostgresHost + "/32 trust\n"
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
	cmd := exec.Command(filepath.Join(pgbin, "postgres"), "-D", data, "-h", probePostgresHost, "-p", port, "-k", socket,
		"-c", "cluster_name="+string(marker), "-c", "unix_socket_permissions=0700", "-c", "statement_timeout=15000")
	cmd.Dir, cmd.Env = root, processEnv
	if portLease.Close() != nil {
		t.Fatal("fixture TCP port lease could not be released")
	}
	if err := cmd.Start(); err != nil {
		t.Fatal("private PostgreSQL process could not start")
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() {
		stopProbePostgres(t, cmd.Process, exited)
		for _, name := range []string{filepath.Join(data, "postmaster.pid"),
			filepath.Join(socket, ".s.PGSQL."+port), filepath.Join(socket, ".s.PGSQL."+port+".lock")} {
			if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
				t.Error("private PostgreSQL left runtime files")
			}
		}
	})

	pg := &probePostgres{root: root, socket: socket, port: port, marker: marker}
	pg.control = waitProbePostgres(ctx, t, pg, exited)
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

func (pg *probePostgres) dsn(host, user, db string) string {
	options := url.Values{
		"host": {host}, "port": {pg.port}, "sslmode": {"disable"},
		"passfile": {filepath.Join(pg.root, "absent.pgpass")},
	}
	u := url.URL{Scheme: "postgresql", User: url.User(user), Host: probePostgresHost, Path: "/" + db, RawQuery: options.Encode()}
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
			t.Cleanup(func() { closeProbePostgresConnection(t, conn) })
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

func stopProbePostgres(t *testing.T, process *os.Process, exited <-chan error) {
	t.Helper()
	err := process.Signal(os.Interrupt)
	if err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Error("private PostgreSQL stop signal failed")
	}
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case err := <-exited:
		if err != nil {
			t.Error("private PostgreSQL did not exit cleanly")
		}
		return
	case <-timer.C:
		t.Error("private PostgreSQL shutdown deadline expired")
	}
	if err := process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Error("private PostgreSQL owned process could not be killed")
	}
	timer.Reset(5 * time.Second)
	select {
	case <-exited:
	case <-timer.C:
		t.Error("private PostgreSQL owned process could not be reaped")
	}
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

func (f *probePostgresDatabase) run(t *testing.T, row string, want updateProbeOutcome) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	binding := fixtureProbeBinding()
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
	if row == "expired" {
		ch.grant.Expires = time.Now().Add(-time.Second)
		wantAcquisitions = 0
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
		conn, pid = f.openWire(ctx, t, handoff)
		remote := conn.RemoteAddr()
		retained = updateProbeRetained{
			Candidate: binding.Candidate.Identity, BackendPID: pid, PostmasterStart: start,
			Peer: updateProbePeer{Network: remote.Network(), Address: remote.String()},
		}
		var role, database string
		err := f.admin.QueryRow(ctx, `SELECT usename, datname FROM pg_catalog.pg_stat_activity WHERE pid = $1`,
			int32(pid)).Scan(&role, &database)
		if err != nil || role != f.name || database != f.name {
			_ = conn.Conn.Close()
			t.Fatal("transferred backend did not match fixture ownership")
		}
		return updateProbeSession{conn: conn, retained: retained}, nil
	}
	got := runUpdateRestrictedProbe(ctx, binding, binding.Process, ch, acquire)
	assertFixtureProbeOutcome(t, got, want)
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
	if want != updateProbeDelivered {
		assertFixtureProbeChannel(t, ch, 1, 0, 0, 0)
		return
	}
	assertFixtureProbeChannel(t, ch, 1, 1, 1, 1)
	answer := updateProbeAnswer{Version: 1, Binding: binding, Process: binding.Process, Proof: updateProbeProof{
		Candidate: binding.Candidate.Identity, Marker: f.pg.marker, Peer: retained.Peer,
		Database: f.name, Role: f.name, SessionRole: f.name, ReadOnly: true,
		BackendPID: retained.BackendPID, PostmasterStart: f.pg.start,
		Core: store.SchemaVersion(), Sync: store.SyncSchemaVersion(), DefaultAccount: probePostgresAccount,
	}}
	if ch.delivered[0] != answer {
		t.Fatal("delivered private PostgreSQL proof differs from fixture observations")
	}
	if row == "tcp_address" && ch.delivered[0].Proof.Peer != measuredPeer {
		t.Fatal("probe peer differs from the independently observed TCP server")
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

func (f *probePostgresDatabase) openWire(ctx context.Context, t *testing.T, handoff byte) (owned *probePostgresWireConn, pid int64) {
	t.Helper()
	dialer := net.Dialer{}
	conn, err := dialer.DialContext(ctx, "tcp4", net.JoinHostPort(probePostgresHost, f.pg.port))
	if err != nil {
		t.Fatal("probe fixture TCP connection failed")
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
