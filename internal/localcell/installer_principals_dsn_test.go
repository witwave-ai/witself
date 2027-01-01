package localcell

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/witwave-ai/witself/internal/store"
)

func childDatabaseURL(t *testing.T, c *Cell, m *Manifest, component string) string {
	t.Helper()
	environment, err := c.childEnvironment(t.Context(), m, component)
	if err != nil {
		t.Fatal("child connection fixture failed")
	}
	for _, entry := range environment {
		if dsn, ok := strings.CutPrefix(entry, "WITSELF_DATABASE_URL="); ok {
			return dsn
		}
	}
	t.Fatal("child connection string missing")
	return ""
}

func TestLocalConnectionStrings(t *testing.T) {
	c, m, passwords := selectedCredentialFixture(t)
	const query = "?sslmode=disable&sslrootcert=&require_auth=scram-sha-256"
	const migration = "&options=-c%20role%3Dwitself_sync_owner"
	check := func(t *testing.T, role, password, path, wantQuery, dsn string) {
		t.Helper()
		if dsn != "postgres://"+role+":"+password+"@127.0.0.1:21101/"+path+wantQuery {
			t.Fatal("connection string differs from the pinned URL")
		}
	}
	for _, row := range []struct {
		role    string
		purpose credentialPurpose
		query   string
	}{
		{"localcell", credentialBootstrap, query},
		{"witself_sync_server", credentialServer, query},
		{"witself_sync_worker", credentialWorker, query},
		{"witself_sync_maintenance", credentialMaintenance, query},
		{"witself_sync_snapshot", credentialSnapshot, query},
		{"witself_sync_legacy", credentialLegacy, query},
		{"witself_sync_migrator", credentialMigrator, query + migration},
	} {
		t.Run(row.role, func(t *testing.T) {
			dsn, err := c.principalDSN(t.Context(), m, row.purpose)
			if err != nil {
				t.Fatal("principal connection fixture failed")
			}
			check(t, row.role, passwords[row.purpose], "witself", row.query, dsn)
		})
	}
	m.Database = "health fixture"
	dsn, err := c.healthDSN(t.Context(), m)
	if err != nil {
		t.Fatal("health connection fixture failed")
	}
	check(t, "witself_sync_maintenance", passwords[credentialMaintenance], "health%20fixture", query, dsn)
	m.PrincipalLayoutVersion, m.PrincipalRoles = 0, nil
	check(t, "localcell", passwords[credentialBootstrap], "witself", query, childDatabaseURL(t, c, m, "server"))
}

// Exercise the parser used by physical connections. PostgreSQL URI consumers
// preserve literal plus signs, so form-encoded spaces would break owner selection.
func TestInstallerPrincipalsMigrationStartupOption(t *testing.T) {
	clearTestPostgresEnvironment(t)
	c, m, _ := selectedCredentialFixture(t)
	config, err := pgx.ParseConfig(childDatabaseURL(t, c, m, "migration"))
	if err != nil {
		t.Fatal("migration startup option could not be parsed by PostgreSQL driver")
	}
	if config.User != installerMigratorRole || config.RuntimeParams["options"] != "-c role="+string(store.SyncPrincipalOwner) {
		t.Fatal("migration startup option lost owner selection in PostgreSQL driver")
	}
}

func TestLocalConnectionMigrationQueryLimit(t *testing.T) {
	const child = "WITSELF_TEST_LOCAL_MIGRATION_QUERY_LIMIT"
	if os.Getenv(child) == "1" {
		c, m, passwords := selectedCredentialFixture(t)
		dsn := childDatabaseURL(t, c, m, "migration")
		if dsn != "postgres://witself_sync_migrator:"+passwords[credentialMigrator]+"@127.0.0.1:21101/witself?sslmode=disable&sslrootcert=&require_auth=scram-sha-256&options=-c%20role%3Dwitself_sync_owner" {
			t.Fatal("migrator connection lost the pinned TLS and startup options under the query limit")
		}
		return
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal("could not locate the query limit test binary")
	}
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	t.Setenv("GODEBUG", "urlmaxqueryparams=2")
	t.Setenv(child, "1")
	cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestLocalConnectionMigrationQueryLimit$")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("migration query limit subprocess failed: %v\n%s", err, output)
	}
}

// A certificate file of the login has nothing to do with a cell. The driver
// takes PGSSLROOTCERT and ~/.postgresql/root.crt through the same setting.
func TestLocalConnectionIgnoresLoginCertificate(t *testing.T) {
	clearTestPostgresEnvironment(t)
	c, m, passwords := selectedCredentialFixture(t)
	damaged := filepath.Join(t.TempDir(), "root.crt")
	if os.WriteFile(damaged, []byte("not a certificate"), 0600) != nil {
		t.Fatal("could not write the damaged certificate")
	}
	t.Setenv("PGSSLROOTCERT", damaged)
	if _, err := pgx.ParseConfig("postgres://fixture@127.0.0.1:1/witself?sslmode=disable"); err == nil {
		t.Fatal("the damaged certificate no longer stops a plain connection")
	}
	check := func(dsn string, purpose credentialPurpose) {
		t.Helper()
		role, err := credentialRole(purpose)
		if err != nil {
			t.Fatal("invalid test role")
		}
		config, err := pgx.ParseConfig(dsn)
		if err != nil {
			t.Fatal("the login's certificate stops the cell connection")
		}
		if config.Host != "127.0.0.1" || config.Port != uint16(m.Ports.Postgres) ||
			config.Database != "witself" || config.User != role || config.Password != passwords[purpose] ||
			config.TLSConfig != nil || len(config.Fallbacks) != 0 {
			t.Fatal("expected the cell host, port, database and login with no TLS")
		}
	}
	for _, purpose := range append([]credentialPurpose{credentialBootstrap}, principalCredentialPurposes[:]...) {
		dsn, err := c.principalDSN(t.Context(), m, purpose)
		if err != nil {
			t.Fatal("principal connection fixture failed")
		}
		check(dsn, purpose)
	}
	dsn, err := c.healthDSN(t.Context(), m)
	if err != nil {
		t.Fatal("health connection fixture failed")
	}
	check(dsn, credentialMaintenance)
	check(childDatabaseURL(t, c, m, "server"), credentialServer)
	m.PrincipalLayoutVersion, m.PrincipalRoles = 0, nil
	check(childDatabaseURL(t, c, m, "server"), credentialBootstrap)
}

func clearTestPostgresEnvironment(t *testing.T) {
	t.Helper()
	for _, entry := range os.Environ() {
		name, value, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "PG") || (runtime.GOOS == "windows" && strings.HasPrefix(strings.ToUpper(name), "PG")) {
			t.Setenv(name, value)
		}
	}
	ClearPostgresEnvironment()
}

func TestClearPostgresEnvironment(t *testing.T) {
	for _, name := range []string{"PGSERVICE", "PGSERVICEFILE", "PGOPTIONS", "PGCHANNELBINDING", "PG_UNKNOWN_FUTURE_OPTION", "PG"} {
		t.Setenv(name, "fixture")
	}
	if runtime.GOOS == "windows" {
		t.Setenv("pgMixedCase", "fixture")
	}
	for _, name := range []string{"PATH", "HOME", "XPGHOST"} {
		t.Setenv(name, "fixture")
	}
	clearTestPostgresEnvironment(t)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "PG") || (runtime.GOOS == "windows" && strings.HasPrefix(strings.ToUpper(name), "PG")) {
			t.Fatal("a PostgreSQL environment variable survived")
		}
	}
	for _, name := range []string{"PATH", "HOME", "XPGHOST"} {
		if os.Getenv(name) != "fixture" {
			t.Errorf("%s was changed", name)
		}
	}
}

// foreignDatabase listens on the PostgreSQL port of a cell, answers every
// startup packet with one request for authentication and keeps what comes back.
type foreignDatabase struct {
	port     int
	mu       sync.Mutex
	startups int
	open     int
	answers  []byte
}

func newForeignDatabase(t *testing.T, request pgproto3.BackendMessage) *foreignDatabase {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal("foreign listener unavailable")
	}
	f := &foreignDatabase{port: listener.Addr().(*net.TCPAddr).Port}
	var clients sync.WaitGroup
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			clients.Add(1)
			go func() { defer clients.Done(); f.serve(conn, request) }()
		}
	}()
	t.Cleanup(func() { _ = listener.Close(); <-done; clients.Wait() })
	return f
}

func (f *foreignDatabase) serve(conn net.Conn, request pgproto3.BackendMessage) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	backend := pgproto3.NewBackend(conn, conn)
	if _, err := backend.ReceiveStartupMessage(); err != nil {
		return
	}
	f.mu.Lock()
	f.startups++
	f.open++
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.open--
		f.mu.Unlock()
	}()
	backend.Send(request)
	if backend.Flush() != nil {
		return
	}
	answer, _ := io.ReadAll(io.LimitReader(conn, 1<<16))
	f.mu.Lock()
	f.answers = append(f.answers, answer...)
	f.mu.Unlock()
}

// seen waits until every connection has ended and returns what they said.
func (f *foreignDatabase) seen(t *testing.T) (int, []byte) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		f.mu.Lock()
		startups, open, answers := f.startups, f.open, bytes.Clone(f.answers)
		f.mu.Unlock()
		if open == 0 {
			return startups, answers
		}
		if time.Now().After(deadline) {
			t.Fatal("a connection to the foreign listener did not end")
		}
	}
}

// A stopped cell has no PostgreSQL, so its status speaks to nobody on that port.
func TestStatusSpeaksOnlyToItsOwnPostgreSQL(t *testing.T) {
	clearTestPostgresEnvironment(t)
	identity, alive, err := processIdentity(os.Getpid())
	if err != nil || !alive {
		t.Fatal("cannot identify the test process")
	}
	for _, row := range []struct {
		name   string
		change func(*ProcessRecord) bool // False publishes no record.
		want   bool
	}{
		{"no_record", func(*ProcessRecord) bool { return false }, false},
		{"another_start", func(r *ProcessRecord) bool { r.StartTime += "-earlier"; return true }, false},
		{"another_root", func(r *ProcessRecord) bool { r.Root += "-other"; return true }, false},
		{"no_process_file", func(*ProcessRecord) bool { return true }, false},
		{"own_process", func(*ProcessRecord) bool { return true }, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, m, _ := selectedCredentialFixture(t)
			foreign := newForeignDatabase(t, &pgproto3.AuthenticationCleartextPassword{})
			m.Ports.Postgres = foreign.port
			if selectedFixtureDataDirectory(c) != nil || writeAtomic(c.path("manifest.json"), m, nil) != nil {
				t.Fatal("could not publish the port")
			}
			record := ProcessRecord{PID: os.Getpid(), StartTime: identity, Root: c.cfg.Root, Component: "postgres"}
			if row.change(&record) && writeAtomic(c.path("run", "postgres.json"), &record, nil) != nil {
				t.Fatal("could not publish the process record")
			}
			// PostgreSQL writes this file itself, so it follows the rules of its own folder.
			if row.name != "no_process_file" && testWriteFile(c.path("pg", "postmaster.pid"),
				[]byte(strconv.Itoa(os.Getpid())+"\n"+c.path("pg")+"\n1\n"), 0600) != nil {
				t.Fatal("could not publish the PostgreSQL process file")
			}
			status, err := c.Status(t.Context())
			if err != nil || status.PrincipalTopology != "unverified" {
				t.Fatalf("status = topology %q, error %v", status.PrincipalTopology, err)
			}
			if startups, _ := foreign.seen(t); (startups > 0) != row.want {
				t.Fatalf("the foreign listener saw %d connections, want some: %t", startups, row.want)
			}
		})
	}
}

// Every login of a cell refuses a listener that wants its password or asks for
// nothing at all. The driver ends the connection before it sends an answer.
func TestLocalConnectionNeverSendsAPassword(t *testing.T) {
	clearTestPostgresEnvironment(t)
	c, m, passwords := selectedCredentialFixture(t)
	for _, row := range []struct {
		name    string
		request pgproto3.BackendMessage
	}{
		{"cleartext", &pgproto3.AuthenticationCleartextPassword{}},
		{"md5", &pgproto3.AuthenticationMD5Password{Salt: [4]byte{1, 2, 3, 4}}},
		{"nothing", &pgproto3.AuthenticationOk{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			foreign := newForeignDatabase(t, row.request)
			m.Ports.Postgres = foreign.port
			for _, purpose := range append([]credentialPurpose{credentialBootstrap}, principalCredentialPurposes[:]...) {
				dsn, err := c.principalDSN(t.Context(), m, purpose)
				if err != nil {
					t.Fatal("principal connection fixture failed")
				}
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				conn, err := pgx.Connect(ctx, dsn)
				cancel()
				if err == nil {
					_ = conn.Close(t.Context())
					t.Fatal("a foreign listener was taken for PostgreSQL")
				}
				if !strings.Contains(err.Error(), "require_auth") {
					t.Fatal("the connection failed for another reason than its login method")
				}
				if strings.Contains(err.Error(), passwords[purpose]) {
					t.Fatal("the refusal names the password")
				}
			}
			if startups, answers := foreign.seen(t); startups != len(principalCredentialPurposes)+1 || len(answers) != 0 {
				t.Fatalf("the foreign listener saw %d connections and %d bytes behind them", startups, len(answers))
			}
		})
	}
}

// serveSCRAM is the other side of the one login method that a cell accepts.
// It answers also a client whose proof does not fit its password.
func serveSCRAM(wire *pgproto3.Backend, password string) error {
	wire.Send(&pgproto3.AuthenticationSASL{AuthMechanisms: []string{"SCRAM-SHA-256"}})
	if err := errors.Join(wire.Flush(), wire.SetAuthType(pgproto3.AuthTypeSASL)); err != nil {
		return err
	}
	message, err := wire.Receive()
	if err != nil {
		return err
	}
	first, ok := message.(*pgproto3.SASLInitialResponse)
	if !ok || first.AuthMechanism != "SCRAM-SHA-256" {
		return errors.New("the client did not start SCRAM")
	}
	_, nonce, ok := strings.Cut(string(first.Data), ",r=")
	_, bare, _ := strings.Cut(string(first.Data), ",,")
	if !ok || nonce == "" {
		return errors.New("the client sent no nonce")
	}
	const rounds = 4096
	salt := []byte("synthetic salt")
	challenge := "r=" + nonce + "server,s=" + base64.StdEncoding.EncodeToString(salt) + ",i=" + strconv.Itoa(rounds)
	wire.Send(&pgproto3.AuthenticationSASLContinue{Data: []byte(challenge)})
	if err := errors.Join(wire.Flush(), wire.SetAuthType(pgproto3.AuthTypeSASLContinue)); err != nil {
		return err
	}
	if message, err = wire.Receive(); err != nil {
		return err
	}
	last, ok := message.(*pgproto3.SASLResponse)
	if !ok {
		return errors.New("the client did not finish SCRAM")
	}
	unproved, _, _ := strings.Cut(string(last.Data), ",p=")
	salted, err := pbkdf2.Key(sha256.New, password, salt, rounds, sha256.Size)
	if err != nil {
		return err
	}
	sign := func(key []byte, text string) []byte {
		mac := hmac.New(sha256.New, key)
		_, _ = io.WriteString(mac, text)
		return mac.Sum(nil)
	}
	signature := sign(sign(salted, "Server Key"), bare+","+challenge+","+unproved)
	wire.Send(&pgproto3.AuthenticationSASLFinal{Data: []byte("v=" + base64.StdEncoding.EncodeToString(signature))})
	wire.Send(&pgproto3.AuthenticationOk{})
	return wire.Flush()
}

// A cell knows its own PostgreSQL by the password as well: a program that asks
// for SCRAM and takes every answer cannot show that it knows the password.
func TestLocalConnectionProvesItsPostgreSQL(t *testing.T) {
	clearTestPostgresEnvironment(t)
	c, m, passwords := selectedCredentialFixture(t)
	for _, row := range []struct {
		name, password string
		want           bool
	}{{"own_password", passwords[credentialServer], true}, {"another_password", "synthetic-other-password", false}} {
		t.Run(row.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal("SCRAM listener unavailable")
			}
			defer func() { _ = listener.Close() }()
			served := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					served <- err
					return
				}
				defer func() { _ = conn.Close() }()
				_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
				wire := pgproto3.NewBackend(conn, conn)
				if _, err = wire.ReceiveStartupMessage(); err == nil {
					err = serveSCRAM(wire, row.password)
				}
				if err == nil {
					wire.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
					err = wire.Flush()
				}
				served <- err
				_, _ = io.Copy(io.Discard, conn)
			}()
			m.Ports.Postgres = listener.Addr().(*net.TCPAddr).Port
			dsn, err := c.principalDSN(t.Context(), m, credentialServer)
			if err != nil {
				t.Fatal("principal connection fixture failed")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			conn, err := pgx.Connect(ctx, dsn)
			if err == nil {
				_ = conn.Close(ctx)
			}
			if (err == nil) != row.want {
				t.Fatalf("connected = %t, want %t", err == nil, row.want)
			}
			if err != nil && !strings.Contains(err.Error(), "server SCRAM signature") && !strings.Contains(err.Error(), "invalid SCRAM") {
				t.Fatalf("refused for another reason: %v", err)
			}
			if err := <-served; err != nil && row.want {
				t.Fatalf("SCRAM listener: %v", err)
			}
		})
	}
}
