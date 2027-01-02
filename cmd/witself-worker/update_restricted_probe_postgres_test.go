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
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/witwave-ai/witself/internal/localcell/update/probe"
	"github.com/witwave-ai/witself/internal/store"
	"github.com/witwave-ai/witself/internal/testenv"
)

const workerProbePostgresAdmin = "worker_probe_admin"

func TestUpdateRestrictedWorkerProbePostgres(t *testing.T) {
	const child = "WITSELF_PROBE_POSTGRES_CHILD"
	if os.Getenv(child) == "worker_owner" {
		ownWorkerProbePostgres(t, flag.Args())
		return
	}
	pgbin := os.Getenv("WITSELF_LOCALCELL_PGBIN")
	if pgbin == "" {
		_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: no PostgreSQL binaries\n", t.Name())
		t.Skip("no PostgreSQL binaries")
	}
	binding := workerProbeBinding()
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		t.Fatal("fixture startup marker could not be chosen")
	}
	binding.Candidate.Marker = probe.Marker("update-" + base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(entropy[:]))
	pg := startWorkerProbePostgres(t, pgbin, child, binding.Candidate)

	for _, row := range []workerProbePostgresRow{
		{name: "happy", requests: 3, samples: 2, writes: 16},
		{name: "wrong_role", status: 1, writes: 5},
		{name: "backend_terminated", status: 1, requests: 2, samples: 1},
		{name: "channel_closed", status: 1, requests: 1, writes: 8},
		{name: "hold_expired", status: 1, requests: 1, writes: 8},
		{name: "postmaster_restarted", status: 1, requests: 2, samples: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			checkWorkerProbePostgres(t, pg, binding, row)
		})
	}
}

type workerProbePostgresRow struct {
	name                              string
	status, requests, samples, writes int
}

func checkWorkerProbePostgres(t *testing.T, pg *workerProbePostgres, binding probe.Binding, row workerProbePostgresRow) {
	t.Helper()
	start := pg.started
	if row.name == "wrong_role" {
		binding.Candidate.Role = "misbound_fixture_role"
	}
	var owned *workerProbeConn
	var retained probe.Retained
	var answer probe.Answer
	var takes, checks, sends, requests int
	var samples []probe.Sample
	now := time.Now()
	deliveryDeadline, holdDeadline := now.Add(15*time.Second), now.Add(time.Minute)
	if row.name == "hold_expired" {
		deliveryDeadline, holdDeadline = now.Add(2*time.Second), now.Add(3*time.Second)
	}
	request := &probe.Request{
		Deadline:     deliveryDeadline,
		HoldDeadline: holdDeadline,
		Binding:      binding,
		Process:      binding.Process,
		Core:         -1,
		Sync:         -1,
		Channel: probe.Channel{
			TakeGrant: func(context.Context) (probe.Grant, error) {
				takes++
				return probe.Grant{Binding: binding, Expires: deliveryDeadline}, nil
			},
			CheckCurrent: func(_ context.Context, got probe.Binding) bool {
				checks++
				return got == binding
			},
			SendAnswer: func(_ context.Context, got probe.Answer) error {
				sends++
				pg.assertRoleSession(t, got.Proof.BackendPID)
				answer = got
				return nil
			},
			NextRequest: func(ctx context.Context) (probe.HoldRequest, error) {
				requests++
				if sends != 1 || owned == nil || owned.closes != 0 {
					t.Fatal("worker began the hold without a delivered answer and the original session")
				}
				pg.assertRoleSession(t, retained.BackendPID)
				switch row.name {
				case "channel_closed":
					closed := make(chan probe.HoldRequest)
					close(closed)
					next, open := <-closed
					if !open {
						return probe.HoldRequest{}, io.EOF
					}
					return next, nil
				case "hold_expired":
					if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(holdDeadline) {
						t.Fatal("worker request wait did not use the hold deadline")
					}
					<-ctx.Done()
					return probe.HoldRequest{}, ctx.Err()
				case "backend_terminated":
					if requests == 2 {
						pg.terminateBackend(t, retained.BackendPID)
					}
				case "postmaster_restarted":
					if requests == 2 {
						pg.stop(t)
						closeWorkerProbePostgres(t, pg.launch(ctx, t))
						if pg.started == start {
							t.Fatal("restarted PostgreSQL did not come up with a new start time")
						}
						pg.assertRoleSession(t, 0)
					}
				case "happy":
					if requests == 3 {
						return probe.HoldRequest{Kind: probe.RequestRelease}, nil
					}
				}
				if requests > row.requests {
					t.Fatal("worker continued waiting after the terminal request")
				}
				return probe.HoldRequest{Kind: probe.RequestSample, Round: probe.AddressFingerprint(strconv.Itoa(requests))}, nil
			},
			SendSample: func(_ context.Context, sample probe.Sample) error {
				pg.assertRoleSession(t, retained.BackendPID)
				samples = append(samples, sample)
				return nil
			},
		},
		Acquire: func(ctx context.Context) (probe.Session, error) {
			if owned != nil {
				t.Fatal("worker acquired more than one PostgreSQL session")
			}
			dsn := workerProbeDSN(pg.root, pg.candidate.Role, pg.candidate.Database)
			owned, retained = openWorkerProbeSession(ctx, t, dsn, binding.Candidate.Identity, start)
			return probe.Session{Conn: owned, Retained: retained}, nil
		},
	}
	status := runWorkerEntry(func() *probe.Request { return request }, func() int {
		t.Fatal("worker PostgreSQL probe reached ordinary startup")
		return 27
	})
	pg.assertRoleSession(t, 0)
	if takes != 1 || owned == nil || owned.closes != 1 {
		t.Fatal("worker PostgreSQL probe session ownership differs")
	}
	if status != row.status || requests != row.requests || len(samples) != row.samples {
		t.Fatalf("worker hold status=%d requests=%d samples=%d, want %d, %d, %d", status, requests, len(samples), row.status, row.requests, row.samples)
	}
	if row.writes != 0 && owned.writes != row.writes {
		t.Fatalf("worker wrote %d wire messages, want %d", owned.writes, row.writes)
	}
	if row.name == "wrong_role" {
		if checks != 0 || sends != 0 {
			t.Fatal("worker must refuse the wrong database role at its session read, then clean up")
		}
		return
	}
	want := probe.Answer{
		Version: probe.Version, Binding: binding, Process: binding.Process,
		Proof: probe.Proof{
			Candidate: binding.Candidate.Identity, Marker: binding.Candidate.Marker, Peer: retained.Peer,
			Database: binding.Candidate.Database, Role: binding.Candidate.Role, SessionRole: binding.Candidate.Role,
			ReadOnly: true, BackendPID: retained.BackendPID, PostmasterStart: start,
			Core: store.SchemaVersion(), Sync: store.SyncSchemaVersion(), DefaultAccount: binding.Candidate.DefaultAccount,
		},
	}
	if checks != 1 || sends != 1 || answer != want {
		t.Fatal("worker proof differs from the private PostgreSQL fixture")
	}
	for i, sample := range samples {
		wantSample := probe.Sample{
			Version: probe.Version, Binding: binding, Sequence: uint64(i + 1),
			Round:      probe.AddressFingerprint(strconv.Itoa(i + 1)),
			BackendPID: retained.BackendPID, PostmasterStart: start, Marker: binding.Candidate.Marker,
			Database: binding.Candidate.Database, Role: binding.Candidate.Role, SessionRole: binding.Candidate.Role, ReadOnly: true,
		}
		if sample != wantSample {
			t.Fatalf("worker sample %d differs from the private PostgreSQL fixture", i+1)
		}
	}
}

type workerProbePostgres struct {
	root       string
	candidate  probe.Candidate
	processEnv []string
	args       []string
	started    int64
	stop       func(*testing.T)
}

func startWorkerProbePostgres(t *testing.T, pgbin, child string, candidate probe.Candidate) *workerProbePostgres {
	t.Helper()
	if !filepath.IsAbs(pgbin) {
		t.Fatal("PostgreSQL binary directory must be absolute")
	}
	root, err := os.MkdirTemp("", "wp")
	if err != nil {
		t.Fatal("private PostgreSQL directory could not be created")
	}
	t.Cleanup(func() {
		if os.RemoveAll(root) != nil {
			t.Error("private PostgreSQL directory could not be removed")
		}
	})
	if len(filepath.Join(root, ".s.PGSQL.5432")) > 103 {
		t.Fatal("private PostgreSQL socket path is too long")
	}
	for _, item := range os.Environ() {
		key, value, _ := strings.Cut(item, "=")
		if strings.HasPrefix(key, "PG") {
			t.Setenv(key, value)
			if os.Unsetenv(key) != nil {
				t.Fatal("inherited PostgreSQL setting could not be unset")
			}
		}
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("WITSELF_HOME", home)
	processEnv := []string{"HOME=" + home, "TMPDIR=" + root, "LC_ALL=C", "TZ=UTC"}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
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
	data := filepath.Join(root, "data")
	init := exec.CommandContext(ctx, filepath.Join(pgbin, "initdb"), "-D", data, "--username",
		workerProbePostgresAdmin, "--auth=trust", "--no-locale", "--encoding=UTF8", "--no-sync")
	init.Dir, init.Env = root, processEnv
	if init.Run() != nil {
		t.Fatal("private PostgreSQL initialization failed")
	}
	hba := "local all " + workerProbePostgresAdmin + " trust\nlocal " + candidate.Database + " " + candidate.Role + " trust\n"
	if os.WriteFile(filepath.Join(data, "pg_hba.conf"), []byte(hba), 0o600) != nil {
		t.Fatal("private PostgreSQL access rules could not be written")
	}
	pg := &workerProbePostgres{
		root: root, candidate: candidate, processEnv: append(processEnv, child+"=worker_owner"),
		args: []string{filepath.Join(pgbin, "postgres"), "-D", data, "-h", "", "-k", root, "-p", "5432",
			"-c", "cluster_name=" + string(candidate.Marker), "-c", "unix_socket_permissions=0700", "-c", "statement_timeout=15000"},
	}
	t.Cleanup(func() {
		if pg.stop != nil {
			pg.stop(t)
		}
	})
	admin := pg.launch(ctx, t)
	defer closeWorkerProbePostgres(t, admin)
	setupWorkerProbeDatabase(ctx, t, admin, root, candidate)
	return pg
}

func (pg *workerProbePostgres) launch(ctx context.Context, t *testing.T) *pgx.Conn {
	t.Helper()
	exited, stop := launchWorkerProbePostgres(t, pg.root, pg.processEnv, pg.args...)
	pg.stop = stop
	admin := waitWorkerProbePostgres(ctx, t, workerProbeDSN(pg.root, workerProbePostgresAdmin, "template1"), exited)
	var marker, dataDir, listen string
	var major int
	var start time.Time
	if admin.QueryRow(ctx, `SELECT current_setting('cluster_name'), current_setting('data_directory'),
current_setting('listen_addresses'), current_setting('server_version_num')::integer / 10000,
pg_postmaster_start_time()`).Scan(&marker, &dataDir, &listen, &major, &start) != nil ||
		marker != string(pg.candidate.Marker) || dataDir != filepath.Join(pg.root, "data") || listen != "" || major != 16 || start.UnixMicro() <= 0 {
		closeWorkerProbePostgres(t, admin)
		t.Fatal("private PostgreSQL readiness did not establish startup identity")
	}
	pg.started = start.UnixMicro()
	return admin
}

func (pg *workerProbePostgres) assertRoleSession(t *testing.T, pid int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, workerProbeDSN(pg.root, workerProbePostgresAdmin, "template1"))
	if err != nil {
		t.Fatal("fixture database administration connection failed")
	}
	defer closeWorkerProbePostgres(t, admin)
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		var total, idle int
		if err := admin.QueryRow(ctx, `SELECT count(*),
count(*) FILTER (WHERE datname = $2 AND pid = $3 AND state = 'idle' AND xact_start IS NULL)
FROM pg_catalog.pg_stat_activity WHERE usename = $1`,
			pg.candidate.Role, pg.candidate.Database, int32(pid)).Scan(&total, &idle); err != nil {
			t.Fatal("worker role session could not be counted")
		}
		if (pid == 0 && total == 0) || (pid != 0 && total == 1 && idle == 1) {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("worker role sessions total=%d idle with expected backend=%d", total, idle)
		case <-ticker.C:
		}
	}
}

func (pg *workerProbePostgres) terminateBackend(t *testing.T, pid int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, workerProbeDSN(pg.root, workerProbePostgresAdmin, "template1"))
	if err != nil {
		t.Fatal("fixture database administration connection failed")
	}
	defer closeWorkerProbePostgres(t, admin)
	var terminated bool
	if admin.QueryRow(ctx, `SELECT pg_catalog.pg_terminate_backend($1, 4000)`, int32(pid)).Scan(&terminated) != nil || !terminated {
		t.Fatal("worker backend was not terminated by the administrator")
	}
}

func setupWorkerProbeDatabase(ctx context.Context, t *testing.T, control *pgx.Conn, root string, candidate probe.Candidate) {
	t.Helper()
	role := pgx.Identifier{candidate.Role}.Sanitize()
	database := pgx.Identifier{candidate.Database}.Sanitize()
	execWorkerProbeSetup(ctx, t, control, "CREATE ROLE "+role+" LOGIN NOINHERIT")
	execWorkerProbeSetup(ctx, t, control, "CREATE DATABASE "+database+" TEMPLATE template0")
	execWorkerProbeSetup(ctx, t, control, "REVOKE ALL ON DATABASE "+database+" FROM PUBLIC")
	execWorkerProbeSetup(ctx, t, control, "GRANT CONNECT ON DATABASE "+database+" TO "+role)
	if testenv.EnsureSyncPrincipalRoles(ctx, control, store.SyncPrincipalRoleNames()...) != nil {
		t.Fatal("fixture sync migration roles could not be provisioned")
	}
	dsn := workerProbeDSN(root, workerProbePostgresAdmin, candidate.Database)
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("fixture database administration connection failed")
	}
	defer closeWorkerProbePostgres(t, admin)
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal("fixture migration connection failed")
	}
	defer st.Close()
	output := log.Writer()
	log.SetOutput(io.Discard)
	defer log.SetOutput(output)
	if st.MigrateContext(ctx) != nil {
		t.Fatal("fixture core migration failed")
	}
	execWorkerProbeSetup(ctx, t, admin, "INSERT INTO public.accounts (id, is_default, status) VALUES ($1, true, 'active')", candidate.DefaultAccount)
	if st.MigrateSync(ctx) != nil {
		t.Fatal("fixture sync migration failed")
	}
	execWorkerProbeSetup(ctx, t, admin, "REVOKE ALL ON SCHEMA public FROM PUBLIC")
	execWorkerProbeSetup(ctx, t, admin, "REVOKE ALL ON ALL ROUTINES IN SCHEMA public FROM PUBLIC")
	execWorkerProbeSetup(ctx, t, admin, "GRANT USAGE ON SCHEMA public TO "+role)
	execWorkerProbeSetup(ctx, t, admin, "GRANT SELECT ON public.goose_db_version, public.witself_sync_schema_version, public.accounts TO "+role)
}

func workerProbeDSN(root, user, database string) string {
	options := url.Values{"host": {root}, "port": {"5432"}, "sslmode": {"disable"},
		"passfile": {filepath.Join(root, "absent.pgpass")}}
	u := url.URL{Scheme: "postgresql", Host: "localhost", User: url.User(user), Path: "/" + database,
		RawQuery: strings.ReplaceAll(options.Encode(), "+", "%20")}
	return u.String()
}

func launchWorkerProbePostgres(t *testing.T, root string, processEnv []string, args ...string) (chan error, func(*testing.T)) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal("fixture test executable could not be found")
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal("private PostgreSQL shutdown pipe could not be created")
	}
	defer func() { _ = reader.Close() }()
	// The owner reaps PostgreSQL when the test closes its pipe or exits.
	cmd := exec.Command(executable, append([]string{"-test.run=^TestUpdateRestrictedWorkerProbePostgres$", "--"}, args...)...)
	cmd.Dir, cmd.Env, cmd.Stdin = root, processEnv, reader
	if cmd.Start() != nil {
		_ = writer.Close()
		t.Fatal("private PostgreSQL owner could not start")
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	var stopped bool
	stop := func(t *testing.T) {
		t.Helper()
		if stopped {
			return
		}
		stopped = true
		if writer.Close() != nil {
			t.Error("private PostgreSQL shutdown pipe could not be closed")
		}
		select {
		case err := <-exited:
			if err != nil {
				t.Error("private PostgreSQL did not exit cleanly")
			}
		case <-time.After(10 * time.Second):
			t.Error("private PostgreSQL shutdown deadline expired")
		}
		for _, name := range []string{"data/postmaster.pid", ".s.PGSQL.5432", ".s.PGSQL.5432.lock"} {
			if _, err := os.Lstat(filepath.Join(root, name)); !errors.Is(err, os.ErrNotExist) {
				t.Error("private PostgreSQL left a runtime file")
			}
		}
	}
	return exited, stop
}

func ownWorkerProbePostgres(t *testing.T, args []string) {
	t.Helper()
	if len(args) == 0 || !filepath.IsAbs(args[0]) {
		t.Fatal("private PostgreSQL owner needs an absolute executable path")
	}
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	defer signal.Stop(interrupts)
	cmd := exec.Command(args[0], args[1:]...)
	if cmd.Start() != nil {
		t.Fatal("private PostgreSQL process could not start")
	}
	_, pipeErr := io.Copy(io.Discard, os.Stdin)
	signalErr := cmd.Process.Signal(os.Interrupt)
	waitErr := cmd.Wait()
	if pipeErr != nil || (signalErr != nil && !errors.Is(signalErr, os.ErrProcessDone)) || waitErr != nil {
		t.Fatal("private PostgreSQL owner could not shut down its child cleanly")
	}
}

func waitWorkerProbePostgres(ctx context.Context, t *testing.T, dsn string, exited chan error) *pgx.Conn {
	t.Helper()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		dial, cancel := context.WithTimeout(ctx, time.Second)
		conn, err := pgx.Connect(dial, dsn)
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

func closeWorkerProbePostgres(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if conn.Close(ctx) != nil {
		t.Error("fixture PostgreSQL connection could not be closed")
	}
}

func execWorkerProbeSetup(ctx context.Context, t *testing.T, conn *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(ctx, sql, args...); err != nil {
		t.Fatal("fixture PostgreSQL setup failed")
	}
}

type workerProbeConn struct {
	net.Conn
	closes, writes int
}

func (c *workerProbeConn) Write(data []byte) (int, error) {
	c.writes++
	return c.Conn.Write(data)
}

func (c *workerProbeConn) Close() error {
	c.closes++
	return c.Conn.Close()
}

func openWorkerProbeSession(ctx context.Context, t *testing.T, dsn, candidate string, started int64) (*workerProbeConn, probe.Retained) {
	t.Helper()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal("worker probe session could not connect")
	}
	if conn.PgConn().SyncConn(ctx) != nil {
		closeWorkerProbePostgres(t, conn)
		t.Fatal("worker probe session could not synchronize before handoff")
	}
	handedOff, err := conn.PgConn().Hijack()
	if err != nil {
		closeWorkerProbePostgres(t, conn)
		t.Fatal("worker probe session could not transfer ownership")
	}
	if handedOff.PID == 0 || handedOff.TxStatus != 'I' {
		_ = handedOff.Conn.Close()
		t.Fatal("worker probe session was not at an idle ReadyForQuery handoff")
	}
	remote := handedOff.Conn.RemoteAddr()
	return &workerProbeConn{Conn: handedOff.Conn}, probe.Retained{
		Candidate: candidate, Peer: probe.Peer{Network: remote.Network(), Address: remote.String()},
		BackendPID: int64(handedOff.PID), PostmasterStart: started,
	}
}
