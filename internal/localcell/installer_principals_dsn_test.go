package localcell

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/witwave-ai/witself/internal/store"
)

// net/url.Query accepts form-encoded spaces, but PostgreSQL URI consumers
// preserve literal plus signs. Exercise the parser used by physical connections.
func TestInstallerPrincipalsMigrationStartupOption(t *testing.T) {
	c, m, _ := selectedCredentialFixture(t)
	environment, err := c.childEnvironment(context.Background(), m, "migration")
	if err != nil {
		t.Fatal("migration startup option fixture failed")
	}
	for _, entry := range environment {
		dsn, ok := strings.CutPrefix(entry, "WITSELF_DATABASE_URL=")
		if !ok {
			continue
		}
		config, err := pgx.ParseConfig(dsn)
		if err != nil {
			t.Fatal("migration startup option could not be parsed by PostgreSQL driver")
		}
		if config.User != installerMigratorRole || config.RuntimeParams["options"] != "-c role="+string(store.SyncPrincipalOwner) {
			t.Fatal("migration startup option lost owner selection in PostgreSQL driver")
		}
		return
	}
	t.Fatal("migration startup option connection missing")
}

// A certificate file of the login has nothing to do with a cell. The driver
// takes PGSSLROOTCERT and ~/.postgresql/root.crt through the same setting.
func TestLocalConnectionIgnoresLoginCertificate(t *testing.T) {
	c, m, _ := selectedCredentialFixture(t)
	damaged := filepath.Join(t.TempDir(), "root.crt")
	if os.WriteFile(damaged, []byte("not a certificate"), 0600) != nil {
		t.Fatal("could not write the damaged certificate")
	}
	t.Setenv("PGSSLROOTCERT", damaged)
	if _, err := pgx.ParseConfig("postgres://fixture@127.0.0.1:1/witself?sslmode=disable"); err == nil {
		t.Fatal("the damaged certificate no longer stops a plain connection")
	}
	check := func(name, dsn string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: no connection string", name)
		}
		config, err := pgx.ParseConfig(dsn)
		if err != nil {
			t.Fatalf("%s: the login's certificate stops the connection", name)
		}
		if config.TLSConfig != nil || len(config.Fallbacks) != 0 {
			t.Fatalf("%s: the connection asks for TLS", name)
		}
	}
	for _, purpose := range append([]credentialPurpose{credentialBootstrap}, principalCredentialPurposes[:]...) {
		dsn, err := c.principalDSN(t.Context(), m, purpose)
		check("principal", dsn, err)
	}
	dsn, err := c.healthDSN(t.Context(), m)
	check("health", dsn, err)
	child := func(name string) {
		t.Helper()
		environment, err := c.childEnvironment(t.Context(), m, "server")
		for _, entry := range environment {
			if value, ok := strings.CutPrefix(entry, "WITSELF_DATABASE_URL="); ok {
				check(name, value, err)
				return
			}
		}
		t.Fatalf("%s: no connection string", name)
	}
	child("server")
	m.PrincipalLayoutVersion, m.PrincipalRoles = 0, nil
	child("server with one role")

	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatal("could not list the package")
	}
	for _, file := range files {
		if file == "types.go" || strings.HasSuffix(file, "_test.go") {
			continue
		}
		source, err := os.ReadFile(file)
		if err != nil || strings.Contains(string(source), "sslmode=") {
			t.Fatalf("%s builds a connection without localDatabaseQuery", file)
		}
	}
}
