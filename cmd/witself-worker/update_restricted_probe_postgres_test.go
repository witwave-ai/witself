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
	dsn, start := startWorkerProbePostgres(t, pgbin, child, binding.Candidate)

	t.Run("happy", func(t *testing.T) {
		checkWorkerProbePostgres(t, dsn, start, binding, true)
	})
	t.Run("wrong_role", func(t *testing.T) {
		binding.Candidate.Role = "misbound_fixture_role"
		checkWorkerProbePostgres(t, dsn, start, binding, false)
	})
}

func checkWorkerProbePostgres(t *testing.T, dsn string, start int64, binding probe.Binding, happy bool) {
	t.Helper()
	var owned *workerProbeConn
	var retained probe.Retained
	var answer probe.Answer
	var takes, checks, sends int
	request := &probe.Request{
		Deadline: time.Now().Add(15 * time.Second),
		Binding:  binding,
		Process:  binding.Process,
		Core:     -1,
		Sync:     -1,
		Channel: probe.Channel{
			TakeGrant: func(context.Context) (probe.Grant, error) {
				takes++
				return probe.Grant{Binding: binding, Expires: time.Now().Add(10 * time.Second)}, nil
			},
			CheckCurrent: func(_ context.Context, got probe.Binding) bool {
				checks++
				return got == binding
			},
			SendAnswer: func(_ context.Context, got probe.Answer) error {
				sends++
				answer = got
				return nil
			},
		},
		Acquire: func(ctx context.Context) (probe.Session, error) {
			if owned != nil {
				t.Fatal("worker acquired more than one PostgreSQL session")
			}
			owned, retained = openWorkerProbeSession(ctx, t, dsn, binding.Candidate.Identity, start)
			return probe.Session{Conn: owned, Retained: retained}, nil
		},
	}
	status := runWorkerEntry(func() *probe.Request { return request }, func() int {
		t.Fatal("worker PostgreSQL probe reached ordinary startup")
		return 27
	})
	if takes != 1 || owned == nil || owned.closes != 1 {
		t.Fatal("worker PostgreSQL probe session ownership differs")
	}
	if !happy {
		if status != 1 || checks != 0 || sends != 0 || owned.writes != 5 {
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
	if status != 0 || checks != 1 || sends != 1 || answer != want || owned.writes != 8 {
		t.Fatal("worker proof differs from the private PostgreSQL fixture")
	}
}

func startWorkerProbePostgres(t *testing.T, pgbin, child string, candidate probe.Candidate) (string, int64) {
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
	exited := launchWorkerProbePostgres(t, root, append(processEnv, child+"=worker_owner"), filepath.Join(pgbin, "postgres"),
		"-D", data, "-h", "", "-k", root, "-p", "5432", "-c", "cluster_name="+string(candidate.Marker),
		"-c", "unix_socket_permissions=0700", "-c", "statement_timeout=15000")
	admin := waitWorkerProbePostgres(ctx, t, workerProbeDSN(root, workerProbePostgresAdmin, "template1"), exited)
	defer closeWorkerProbePostgres(t, admin)
	var marker, dataDir, listen string
	var major int
	var start time.Time
	if admin.QueryRow(ctx, `SELECT current_setting('cluster_name'), current_setting('data_directory'),
current_setting('listen_addresses'), current_setting('server_version_num')::integer / 10000,
pg_postmaster_start_time()`).Scan(&marker, &dataDir, &listen, &major, &start) != nil ||
		marker != string(candidate.Marker) || dataDir != data || listen != "" || major != 16 || start.UnixMicro() <= 0 {
		t.Fatal("private PostgreSQL readiness did not establish startup identity")
	}
	setupWorkerProbeDatabase(ctx, t, admin, root, candidate)
	return workerProbeDSN(root, candidate.Role, candidate.Database), start.UnixMicro()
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

func launchWorkerProbePostgres(t *testing.T, root string, processEnv []string, args ...string) chan error {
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
	t.Cleanup(func() {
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
	})
	return exited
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
