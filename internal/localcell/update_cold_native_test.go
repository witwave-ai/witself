//go:build linux

package localcell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const updateColdSystemPostgres16 = "/usr/lib/postgresql/16/bin"

func updateColdNativeBin(t *testing.T, directory string, names ...string) string {
	t.Helper()
	if directory == "" {
		_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: no owner-selected PostgreSQL distribution\n", t.Name())
		t.Skip("no owner-selected PostgreSQL distribution")
	}
	if _, err := os.Stat(directory); errors.Is(err, os.ErrNotExist) && directory == updateColdSystemPostgres16 && os.Getenv("WITSELF_LOCALCELL_PGBIN") == "" {
		_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: no system PostgreSQL 16 offline tools\n", t.Name())
		t.Skip("no system PostgreSQL 16 offline tools")
	}
	for _, name := range names {
		info, err := os.Stat(filepath.Join(directory, name))
		if err != nil || !info.Mode().IsRegular() {
			t.Fatal("configured PostgreSQL distribution is incomplete")
		}
	}
	cmd := exec.CommandContext(t.Context(), filepath.Join(directory, "postgres"), "--version")
	cmd.Env = []string{"LC_ALL=C", "LANG=C"}
	output, err := cmd.Output()
	if err != nil || !strings.HasPrefix(string(output), "postgres (PostgreSQL) 16.") {
		t.Fatal("the native cold fixture requires PostgreSQL 16")
	}
	return directory
}

func updateColdNativeCommand(ctx context.Context, c *Cell, tool string, arguments ...string) error {
	cmd, err := c.command(ctx, filepath.Join(c.cfg.Binaries.PostgresDir, tool), arguments...)
	if err != nil {
		return err
	}
	cmd.Env = appendEnvironment(cmd.Env, "LC_ALL=C", "LANG=C")
	return cmd.Run()
}

func updateColdNativeWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal("cannot write the native cold fixture")
	}
}

// The real pg_resetwal writes a valid shut-down control file. This fixture
// supplies offline PostgreSQL readers with their inputs.
func updateColdNativeFixture(t *testing.T) *Cell {
	t.Helper()
	directory := os.Getenv("WITSELF_LOCALCELL_PGBIN")
	if directory == "" {
		directory = updateColdSystemPostgres16
	}
	c, m := unitCell(t)
	c.cfg.Binaries.PostgresDir = updateColdNativeBin(t, directory, "postgres", "pg_controldata", "pg_resetwal")
	c.cfg.Timeout = 10 * time.Second
	for _, name := range []string{"global", "pg_wal/archive_status", "pg_twophase", "pg_tblspc"} {
		if err := os.MkdirAll(c.path("pg", name), 0o700); err != nil {
			t.Fatal("cannot create the native cold fixture directories")
		}
	}
	updateColdNativeWrite(t, c.path("pg", "PG_VERSION"), []byte("16\n"))
	updateColdNativeWrite(t, c.path("pg", "global", "pg_control"), nil)
	if c.configurePostgres(m) != nil {
		t.Fatal("cannot configure the offline PostgreSQL 16 fixture")
	}
	updateColdNativeWrite(t, c.path("pg", "postgresql.auto.conf"), nil)
	updateColdNativeWrite(t, c.path("pg", "pg_hba.conf"), nil)
	updateColdNativeWrite(t, c.path("pg", "pg_ident.conf"), nil)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if updateColdNativeCommand(ctx, c, "pg_resetwal", "-f", c.path("pg")) != nil {
		t.Fatal("cannot generate a shut-down PostgreSQL 16 control file")
	}
	return c
}

func TestUpdateColdNativeOffline(t *testing.T) {
	for _, row := range []struct {
		name   string
		reason error
		change func(*testing.T, *Cell)
	}{
		{"control_crc", errUpdatePGControl, func(t *testing.T, c *Cell) {
			path := c.path("pg", "global", "pg_control")
			control, err := os.ReadFile(path)
			if err != nil || len(control) < 8 {
				t.Fatal("cannot read native control fixture")
			}
			control[0] ^= 1 // System identifier stays numeric; the CRC disagrees.
			updateColdNativeWrite(t, path, control)
		}},
		{"other_major", errUpdatePGVersion, func(t *testing.T, c *Cell) {
			updateColdNativeWrite(t, c.path("pg", "PG_VERSION"), []byte("15\n"))
		}},
		{"effective_setting", errUpdatePGSetting, func(t *testing.T, c *Cell) {
			main := c.path("pg", "postgresql.conf")
			raw, err := os.ReadFile(main)
			updateHoldCheck(t, err)
			updateColdNativeWrite(t, main, append(raw, "\nmax_prepared_transactions = '9'\n"...))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := updateColdNativeFixture(t)
			if _, err := c.readUpdateColdPG(t.Context()); err != nil {
				t.Fatalf("refused the unmodified offline PostgreSQL 16 fixture: %v", err)
			}
			row.change(t, c)
			assertUpdateColdNativeRefusal(t, c, row.reason)
		})
	}
}

// A real prepared transaction needs a native postmaster. Follow the existing
// lifecycle opt-in so ordinary package runs never call initdb.
func TestUpdateColdNativePreparedTransaction(t *testing.T) {
	directory := updateColdNativeBin(t, os.Getenv("WITSELF_LOCALCELL_PGBIN"), "postgres", "pg_controldata", "initdb", "pg_ctl", "psql")
	c, m := unitCell(t)
	c.cfg.Binaries.PostgresDir = directory
	c.cfg.Timeout = 15 * time.Second
	pg := c.path("pg")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if updateColdNativeCommand(ctx, c, "initdb", "--no-locale", "--encoding=UTF8", "--auth=trust", "-D", pg) != nil {
		t.Fatal("cannot initialize the native prepared-transaction fixture")
	}
	// A Linux abstract socket avoids filesystem socket path limits and this
	// fixture never listens on TCP.
	socket := "@" + filepath.Base(c.cfg.Root) + "-" + filepath.Base(filepath.Dir(c.cfg.Root))
	updateColdNativeWrite(t, c.path("pg", "postgresql.conf"), fmt.Appendf(nil, "listen_addresses = ''\nunix_socket_directories = '%s'\n", socket))
	auto := c.path("pg", "postgresql.auto.conf")
	updateColdNativeWrite(t, auto, []byte("max_prepared_transactions = 4\n"))
	t.Cleanup(func() {
		if _, err := os.Lstat(c.path("pg", "postmaster.pid")); errors.Is(err, os.ErrNotExist) {
			return
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if updateColdNativeCommand(cleanup, c, "pg_ctl", "stop", "-D", pg, "-m", "immediate", "-w", "-t", "12") != nil {
			t.Error("cannot stop the native prepared-transaction fixture")
		}
	})
	if updateColdNativeCommand(ctx, c, "pg_ctl", "start", "-D", pg, "-l", c.path("logs", "native.log"), "-w", "-t", "20") != nil {
		t.Fatal("cannot start the native prepared-transaction fixture")
	}
	if updateColdNativeCommand(ctx, c, "psql", "-X", "-w", "-v", "ON_ERROR_STOP=1", "-h", socket, "-d", "template1",
		"-c", "BEGIN; CREATE TABLE cold_fixture (id int); INSERT INTO cold_fixture VALUES (1); PREPARE TRANSACTION 'cold_fixture';") != nil {
		t.Fatal("cannot prepare a transaction in the native fixture")
	}
	if updateColdNativeCommand(ctx, c, "pg_ctl", "stop", "-D", pg, "-m", "fast", "-w", "-t", "20") != nil {
		t.Fatal("cannot stop the native fixture with a prepared transaction")
	}
	entries, err := os.ReadDir(c.path("pg", "pg_twophase"))
	if err != nil || len(entries) != 1 || !entries[0].Type().IsRegular() {
		t.Fatal("the native prepared transaction did not survive shutdown")
	}
	if c.configurePostgres(m) != nil {
		t.Fatal("cannot configure the stopped PostgreSQL 16 fixture")
	}
	updateColdNativeWrite(t, auto, []byte("max_prepared_transactions = 0\n"))
	assertUpdateColdNativeRefusal(t, c, errUpdatePGPrepared)
}

func assertUpdateColdNativeRefusal(t *testing.T, c *Cell, reason error) {
	t.Helper()
	before := updateHoldTree(t, c)
	times := map[string]syscall.Stat_t{}
	for _, name := range []string{"PG_VERSION", "global/pg_control", "postgresql.conf", "postgresql.auto.conf", "pg_hba.conf", "pg_ident.conf"} {
		path := c.path("pg", name)
		info, err := os.Stat(path)
		updateHoldCheck(t, err)
		updateHoldCheck(t, os.Chtimes(path, time.Unix(2, 0), info.ModTime()))
		var initial syscall.Stat_t
		updateHoldCheck(t, syscall.Lstat(path, &initial))
		times[name] = initial
	}
	_, err := c.readUpdateColdPG(t.Context())
	if !errors.Is(err, reason) {
		t.Fatalf("cold PostgreSQL refused with %v, want %v", err, reason)
	}
	for name, before := range times {
		var current syscall.Stat_t
		updateHoldCheck(t, syscall.Lstat(c.path("pg", name), &current))
		if before.Atim != current.Atim || before.Mtim != current.Mtim || before.Ctim != current.Ctim {
			t.Errorf("refused cold observation changed %s timestamps", name)
		}
	}
	updateHoldUnchanged(t, c, before)
}
