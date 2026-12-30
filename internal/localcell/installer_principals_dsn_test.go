package localcell

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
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
	const query = "?sslmode=disable&sslrootcert="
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
		if dsn != "postgres://witself_sync_migrator:"+passwords[credentialMigrator]+"@127.0.0.1:21101/witself?sslmode=disable&sslrootcert=&options=-c%20role%3Dwitself_sync_owner" {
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
