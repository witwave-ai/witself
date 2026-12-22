package localcell

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/witwave-ai/witself/internal/testenv"
)

func TestRecordedInstallInterrupted(t *testing.T) {
	for _, cut := range []string{"principal_verified", "first_owner", "installed_manifest"} {
		t.Run(cut, func(t *testing.T) {
			c, m := selectedJournalFixture(t)
			lock, err := c.own(t.Context(), true)
			if err != nil || lock.Close() != nil {
				t.Fatal("cannot prepare ownership")
			}
			if testWriteFile(c.path(".witself-installation.json"), []byte("record"), 0600) != nil {
				t.Fatal("record fixture")
			}
			for _, step := range append(slices.Clone(selectedInstallSteps), "first_owner", "stop") {
				if c.step(t.Context(), "install", step, func() error { return nil }) != nil {
					t.Fatal("journal fixture")
				}
				if step == cut {
					break
				}
			}
			if cut == "installed_manifest" {
				m.Installed = true
				if writeAtomic(c.path("manifest.json"), m, nil) != nil {
					t.Fatal("manifest fixture")
				}
			}
			path := c.path("journal", "operations.jsonl")
			journal, err := os.ReadFile(path)
			if err != nil {
				t.Fatal("missing journal")
			}
			journal = append(journal, '{')
			if os.WriteFile(path, journal, 0600) != nil {
				t.Fatal("cannot simulate torn journal")
			}
			manifest, err := os.ReadFile(c.path("manifest.json"))
			if err != nil {
				t.Fatal("missing manifest")
			}
			calls := 0
			c.installerPrincipals = recordingPrincipalOperations(&calls)
			observed, err := c.Inspect(t.Context())
			if err != nil || !observed.JournalTailIncomplete || !strings.Contains(observed.InstallState, "must remove") || strings.Contains(observed.InstallState, "repair") {
				t.Fatal("incorrect recovery guidance")
			}
			if !errors.Is(c.Repair(t.Context()), errRecordedInstall) || calls != 0 {
				t.Fatal("repair admitted an interrupted recorded install")
			}
			if c.Reinstall(t.Context(), ReinstallOptions{InstallationID: m.InstallationID}) == nil || c.Install(t.Context(), InstallOptions{}) == nil {
				t.Fatal("adopted recorded install")
			}
			for file, before := range map[string][]byte{path: journal, c.path("manifest.json"): manifest} {
				if after, err := os.ReadFile(file); err != nil || !bytes.Equal(before, after) {
					t.Fatal("refusal changed interrupted state")
				}
			}
		})
	}
}

func TestFirstOwnerOptions(t *testing.T) {
	step := func(context.Context, pgx.Tx) error { t.Fatal("unexpected first owner"); return nil }
	for _, tc := range []struct {
		name   string
		record bool
		opts   InstallOptions
		want   error
	}{
		{"ordinary", true, InstallOptions{}, errRecordedInstall},
		{"selected", true, InstallOptions{ManagedPrincipals: true}, errRecordedInstall},
		{"id_only", false, InstallOptions{ManagedPrincipals: true, InstallationID: "lc_test"}, errPrincipalLayout},
		{"step_only", true, InstallOptions{ManagedPrincipals: true, FirstOwner: step}, errPrincipalLayout},
		{"no_principals", true, InstallOptions{InstallationID: "lc_test", FirstOwner: step}, errPrincipalLayout},
		{"no_record", false, InstallOptions{InstallationID: "lc_test", FirstOwner: step, ManagedPrincipals: true}, errPrincipalLayout},
		{"running", true, InstallOptions{InstallationID: "lc_test", FirstOwner: step, ManagedPrincipals: true, LeaveRunning: true}, errPrincipalLayout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := unitCell(t)
			if os.Remove(c.path("manifest.json")) != nil {
				t.Fatal("cannot clear fixture")
			}
			if tc.record && testWriteFile(c.path(".witself-installation.json"), []byte("record"), 0600) != nil {
				t.Fatal("record fixture")
			}
			if err := c.Install(t.Context(), tc.opts); !errors.Is(err, tc.want) {
				t.Fatal("option gate failed")
			}
			if _, err := os.Lstat(c.path("journal", "operations.jsonl")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("unexpected install journal")
			}
		})
	}
}

func TestFirstOwnerLogging(t *testing.T) {
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, testenv.RequirePostgres(t))
	if err != nil {
		t.Fatal("open plain connection")
	}
	defer func() { _ = conn.Close(context.Background()) }()
	// Force observable defaults even if the test server already suppresses logging.
	if _, err := conn.Exec(ctx, "SET log_statement = 'ddl'; SET log_min_error_statement = 'error'; SET log_min_messages = 'warning'"); err != nil {
		t.Fatal("set session defaults")
	}
	refusal := errors.New("refused")
	for _, want := range []error{nil, refusal} {
		called := false
		err := runFirstOwner(ctx, conn, func(ctx context.Context, tx pgx.Tx) error {
			called = true
			var safe bool
			if tx.QueryRow(ctx, `SELECT current_setting('log_min_error_statement')='panic'
 AND current_setting('log_min_messages')='panic'
 AND current_setting('log_statement')='none'`).Scan(&safe) != nil || !safe {
				t.Fatal("first owner ran without transaction-local logging protection")
			}
			return want
		})
		if !called || err != want || conn.PgConn().TxStatus() != 'I' {
			t.Fatal("first owner transaction outcome")
		}
		var restored bool
		if conn.QueryRow(ctx, `SELECT current_setting('log_min_error_statement')='error'
 AND current_setting('log_min_messages')='warning'
 AND current_setting('log_statement')='ddl'`).Scan(&restored) != nil || !restored {
			t.Fatal("logging settings escaped transaction")
		}
	}
}

func TestRepairUnreadableInstallation(t *testing.T) {
	c, _ := selectedJournalFixture(t)
	if os.Symlink("missing", c.path(".witself-installation.json")) != nil {
		t.Fatal("unreadable installation fixture")
	}
	if !errors.Is(c.Repair(t.Context()), errRecordedInstall) {
		t.Fatal("repair accepted unreadable installation marker")
	}
}

func TestStopInterruptedInstallRequiresRecordAndJournal(t *testing.T) {
	c, _ := unitCell(t)
	if err := testWriteFile(c.path(".owner.lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := testWriteFile(c.path(".witself-installation.json"), []byte("record"), 0600); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(c.StopInterruptedInstall(t.Context()), errRecordedInstall) {
		t.Fatal("stop without pending install")
	}
	if os.Remove(c.path(".witself-installation.json")) != nil || c.begin(t.Context(), "install") != nil {
		t.Fatal("pending install fixture")
	}
	if !errors.Is(c.StopInterruptedInstall(t.Context()), errRecordedInstall) {
		t.Fatal("stop without installation record")
	}
}

func TestRecordedInstallInitdbDeadline(t *testing.T) {
	c, m := unitCell(t)
	if os.Remove(c.path("manifest.json")) != nil || testWriteFile(c.path(".witself-installation.json"), []byte("record"), 0600) != nil {
		t.Fatal("cannot prepare recorded root")
	}
	bin := t.TempDir()
	version := filepath.Join(bin, "postgres")
	c.cfg.Binaries = Binaries{PostgresDir: bin, Server: version, Worker: version}
	if testWriteFile(version, []byte("#!/bin/sh\necho 16.1\n"), 0700) != nil ||
		testWriteFile(filepath.Join(bin, "initdb"), []byte("#!/bin/sh\nexec /bin/sleep 5\n"), 0700) != nil {
		t.Fatal("cannot prepare initialization programs")
	}
	err := c.Install(t.Context(), InstallOptions{
		ManagedPrincipals: true, InstallationID: m.InstallationID,
		FirstOwner: func(context.Context, pgx.Tx) error { t.Fatal("unexpected owner"); return nil },
	})
	if err == nil || !strings.Contains(err.Error(), "initdb failed: PostgreSQL command timed out") {
		t.Fatalf("missing initdb timeout: %v", err)
	}
}
