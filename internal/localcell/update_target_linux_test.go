//go:build linux

package localcell

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

const updateTargetTestControl = `#!/bin/sh
printf '%s\n' 'pg_control version number: 1300' 'Catalog version number: 202307071' \
 'Database system identifier: 12345' 'Database cluster state: shut down' 'Latest checkpoint location: 0/12000' \
 'max_connections setting: 10' 'max_worker_processes setting: 1' 'max_wal_senders setting: 0' \
 'max_prepared_xacts setting: 0' 'max_locks_per_xact setting: 64' 'Bytes per WAL segment: 16777216'
`

func markUpdateTargetTestImage(script, marker string) []byte {
	line := ": > '" + strings.ReplaceAll(marker, "'", `'"'"'`) + "'\n"
	return []byte(strings.Replace(script, "#!/bin/sh\n", "#!/bin/sh\n"+line, 1))
}

func assertUpdateTargetTestMarker(t *testing.T, marker string, ran bool) {
	t.Helper()
	_, err := os.Lstat(marker)
	if ran && err != nil {
		t.Fatal("the authenticated target program did not run")
	}
	if !ran && !errors.Is(err, os.ErrNotExist) {
		t.Fatal("an unauthenticated target program ran")
	}
}

func TestUpdateTargetPreflight(t *testing.T) {
	for _, row := range []string{"target_control", "wrong_digest", "unbound_digest"} {
		t.Run(row, func(t *testing.T) {
			store, start, op, pg := newUpdatePGPreflightFixture(t)
			start.intent.Role = updatePGPermitRole(false)
			marker := filepath.Join(op, "target-ran")
			control := markUpdateTargetTestImage(updateTargetTestControl, marker)
			writeUpdateTargetControl(t, &store, start.intent.Program, control)
			switch row {
			case "target_control":
				source := filepath.Join(store.cell.cfg.Binaries.PostgresDir, "pg_controldata")
				updateHoldCheck(t, os.WriteFile(source, []byte("#!/bin/sh\nexit 1\n"), 0o700))
			case "wrong_digest":
				updateHoldCheck(t, os.WriteFile(store.cell.path("pg_controldata"), append(control, "# changed\n"...), 0o700))
			case "unbound_digest":
				store.targetControlDigest = ""
			}
			if row == "target_control" {
				if _, err := store.checkUpdatePGCopy(t.Context(), start, nil, pg); err != nil {
					t.Fatalf("first private preflight did not use the target's control program: %v", err)
				}
			} else {
				process, ready, err := store.startUpdatePostgres(t.Context(), start)
				if err != errUpdatePGControl || process.Handle != nil || ready != (updatePGIncarnation{}) {
					assertUpdateTargetTestMarker(t, marker, false)
					t.Fatalf("private start with unproved control program returned %v", err)
				}
				assertUpdatePGNoPreflightEffects(t, op)
			}
			assertUpdateTargetTestMarker(t, marker, row == "target_control")
		})
	}
}

func newUpdateTargetStopFixture(t *testing.T) (updateProcessFixture, string) {
	t.Helper()
	f := newUpdateProcessFixture(t)
	f.intent.Role = updatePGPermitRole(false)
	op := f.store.cell.path("journal", "updates", f.intent.Scope.Operation)
	updateHoldCheck(t, os.MkdirAll(filepath.Join(op, "copy", "pg", "pg_twophase"), 0o700))
	return f, op
}

func TestUpdateTargetStoppedControl(t *testing.T) {
	for _, row := range []string{"target_control", "wrong_digest", "unbound_digest", "last_permit"} {
		t.Run(row, func(t *testing.T) {
			f, op := newUpdateTargetStopFixture(t)
			store := f.store
			writeUpdateBarrierPG(t, store.cell)
			source := filepath.Join(store.cell.cfg.Binaries.PostgresDir, "pg_controldata")
			updateHoldCheck(t, os.WriteFile(source, []byte("#!/bin/sh\nexit 1\n"), 0o700))
			marker := filepath.Join(op, "target-ran")
			control := markUpdateTargetTestImage(updateTargetTestControl, marker)
			first := updatePermitObservation{State: updatePermitPermitted, Intent: f.intent}
			permits := []updatePermitObservation{first}
			if row == "last_permit" {
				last := first
				last.Intent.Program = "private/postgres"
				last.Intent.Role = updatePGPermitRole(true)
				last.Intent.Number = 2
				last.Intent.Attempt = "attempt_bbbbbbbbbbbbbbbb"
				updateHoldCheck(t, os.Mkdir(store.cell.path("private"), 0o700))
				writeUpdateTargetControl(t, &store, first.Intent.Program, append(control, "# previous\n"...))
				writeUpdateTargetControl(t, &store, last.Intent.Program, control)
				permits = append(permits, last)
			} else {
				writeUpdateTargetControl(t, &store, first.Intent.Program, control)
			}
			if row == "wrong_digest" {
				updateHoldCheck(t, os.WriteFile(store.cell.path("pg_controldata"), append(control, "# changed\n"...), 0o700))
			}
			if row == "unbound_digest" {
				store.targetControlDigest = ""
			}
			want := updatePGStopClean
			if row == "wrong_digest" || row == "unbound_digest" {
				want = updateExitUnknown
			}
			got := store.readStoppedUpdatePostgres(t.Context(), f.intent.Scope, permits)
			if want == updateExitUnknown {
				assertUpdateTargetTestMarker(t, marker, false)
			}
			if got != want {
				t.Fatalf("stopped copy disposition = %v, want %v", got, want)
			}
			if want == updatePGStopClean {
				assertUpdateTargetTestMarker(t, marker, true)
			}
		})
	}
}

func TestUpdateTargetTicket(t *testing.T) {
	for _, row := range []string{"target_control", "no_source_program", "missing_tmpdir", "relative_tmpdir",
		"wrong_control_digest", "wrong_postgres_digest", "unbound_digest"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateTicketFixture(t, nil, updateCopyTestWorking, 160010)
			f.progress(t, 17)
			program := f.gone.lastPG.Intent.Program
			source := filepath.Join(f.store.cell.cfg.Binaries.PostgresDir, "pg_controldata")
			controlPath := f.store.cell.path(filepath.Join(filepath.Dir(program), "pg_controldata"))
			control, err := os.ReadFile(controlPath)
			updateHoldCheck(t, err)
			marker := filepath.Join(filepath.Dir(f.copyDir), "target-ran")
			switch row {
			case "target_control":
				raw, err := os.ReadFile(source)
				updateHoldCheck(t, err)
				body := strings.Replace(string(raw), "#!/bin/sh\n", "#!/bin/sh\n[ ! -f \"$2/PG_VERSION\" ] || exit 1\n", 1)
				updateHoldCheck(t, os.WriteFile(source, []byte(body), 0o700))
				writeUpdateTargetControl(t, &f.store, program, markUpdateTargetTestImage(string(control), marker))
			case "no_source_program":
				updateHoldCheck(t, os.WriteFile(source, []byte("#!/bin/sh\nexit 1\n"), 0o700))
				writeUpdateTargetControl(t, &f.store, program, markUpdateTargetTestImage(string(control), marker))
			case "missing_tmpdir", "relative_tmpdir":
				// The real program opens its input from its own working directory.
				body := strings.Replace(string(control), "#!/bin/sh\n", "#!/bin/sh\n[ -f \"$2/global/pg_control\" ] || exit 1\n", 1)
				updateHoldCheck(t, os.WriteFile(source, []byte(body), 0o700))
				writeUpdateTargetControl(t, &f.store, program, markUpdateTargetTestImage(string(control), marker))
				dir := t.TempDir()
				temporary := filepath.Join(dir, "missing")
				if row == "relative_tmpdir" {
					temporary = "present"
					updateHoldCheck(t, os.Mkdir(filepath.Join(dir, temporary), 0o700))
					t.Chdir(dir)
				}
				t.Setenv("TMPDIR", temporary)
			case "wrong_control_digest", "unbound_digest":
				body := markUpdateTargetTestImage(string(control), marker)
				if row == "wrong_control_digest" {
					updateHoldCheck(t, os.WriteFile(controlPath, body, 0o700))
				} else {
					writeUpdateTargetControl(t, &f.store, program, body)
					f.store.targetControlDigest = ""
				}
			case "wrong_postgres_digest":
				path := f.store.cell.path(program)
				raw, err := os.ReadFile(path)
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(path, markUpdateTargetTestImage(string(raw), marker), 0o700))
			}
			_, err = f.prepare(t)
			switch row {
			case "target_control", "no_source_program", "missing_tmpdir", "relative_tmpdir":
				if err != nil {
					t.Fatalf("the target's programs alone did not prove the ticket: %v", err)
				}
				assertUpdateTargetTestMarker(t, marker, true)
			default:
				assertUpdateTargetTestMarker(t, marker, false)
				if err != errUpdateTicketCandidate {
					t.Fatalf("ticket with an unproved target program returned %v", err)
				}
				f.missing(t)
			}
		})
	}
}

func TestUpdateTargetProgramNames(t *testing.T) {
	for _, row := range []string{"program_link", "folder_link", "hard_link", "missing", "aliased_postgres", "replaced_during_use"} {
		t.Run(row, func(t *testing.T) {
			f, op := newUpdateTargetStopFixture(t)
			program := "private/postgres"
			f.intent.Program = program
			dir := f.store.cell.path("private")
			path := filepath.Join(dir, "pg_controldata")
			marker := filepath.Join(op, "target-ran")
			control := markUpdateTargetTestImage(updateTargetTestControl, marker)
			updateHoldCheck(t, os.Mkdir(dir, 0o700))
			writeUpdateTargetControl(t, &f.store, program, control)
			switch row {
			case "program_link":
				updateHoldCheck(t, os.Rename(path, path+".old"))
				updateHoldCheck(t, os.Symlink(filepath.Base(path)+".old", path))
			case "folder_link":
				updateHoldCheck(t, os.Rename(dir, dir+".old"))
				updateHoldCheck(t, os.Symlink(filepath.Base(dir)+".old", dir))
			case "hard_link":
				updateHoldCheck(t, os.Link(path, path+".hardlink"))
			case "missing":
				updateHoldCheck(t, os.Remove(path))
			case "aliased_postgres":
				authorized := []byte("#!/bin/sh\nprintf '0\\n'\n")
				f.intent.Program = "private/renamed"
				f.intent.ProgramDigest = update.Digest(authorized)
				updateHoldCheck(t, os.WriteFile(f.store.cell.path(f.intent.Program), authorized, 0o700))
				updateHoldCheck(t, os.WriteFile(f.store.cell.path(program), append(authorized, "# different postgres\n"...), 0o700))
			}
			ctx := t.Context()
			called := false
			err := f.store.withUpdateTargetPostgres(ctx, f.intent, row == "aliased_postgres", func(c *Cell) error {
				called = true
				_, _, err := c.readUpdatePGControl(ctx, filepath.Join(op, "copy", "pg"))
				if err != nil {
					return err
				}
				if row == "replaced_during_use" {
					updateHoldCheck(t, os.Rename(path, path+".old"))
					updateHoldCheck(t, os.WriteFile(path, control, 0o700))
				}
				return nil
			})
			replaced := row == "replaced_during_use"
			assertUpdateTargetTestMarker(t, marker, replaced)
			if called != replaced || err == nil {
				t.Fatalf("target name proof returned %v after running its callback = %t", err, called)
			}
		})
	}
}

func TestUpdateTargetHardAbortProof(t *testing.T) {
	f, _ := newUpdateTargetStopFixture(t)
	store, err := f.store.underUpdateColdSource(updateColdSource{
		cell: f.store.cell, hold: f.store.hold, installationID: f.store.scope.InstallationID,
		hostSession: updateColdTestHost(func(context.Context, string) error { return nil }),
	})
	updateHoldCheck(t, err)
	f.intent.Number = 1
	f.intent.Boot, f.intent.ParentPID, f.intent.ParentIdentity = updateExitOldBoot, 46, updateExitOldBoot+":10"
	permitUpdateExitChild(t, store, f.intent, updateExitChild{pid: 47, birth: updateExitOldBoot + ":12"})
	writeUpdateTargetControl(t, &store, f.intent.Program, []byte(updateTargetTestControl))
	updateHoldCheck(t, os.Remove(store.cell.path("pg_controldata")))
	got := store.hardAbortUpdatePostgres(t.Context(), f.intent.Scope, nil)
	assertUpdateTargetHardAbortProof(t, got, f.intent.Scope, f.intent.Attempt)
}

func TestUpdateTargetNativeHardAbortProof(t *testing.T) {
	f := newUpdatePGNativeFixture(t, []updatePGRole{updatePGBootstrap})
	intent := f.start.intent
	updateHoldCheck(t, os.Remove(f.store.cell.path(filepath.Join(filepath.Dir(intent.Program), "pg_controldata"))))
	for {
		got := f.store.hardAbortUpdatePostgres(f.ctx, intent.Scope, nil)
		if got.allGone != nil {
			assertUpdateTargetHardAbortProof(t, got, intent.Scope, intent.Attempt)
			return
		}
		select {
		case <-f.ctx.Done():
			t.Fatal("hard abort did not prove the operation departed")
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func assertUpdateTargetHardAbortProof(t *testing.T, got updatePGStopResult, scope updatePermitScope, attempt string) {
	t.Helper()
	if got.state != updateExitUnknown || !got.mayBeDirty {
		t.Fatalf("hard abort with a missing target program returned %v, possible dirty state = %t", got.state, got.mayBeDirty)
	}
	if got.allGone == nil || got.allGone.scope != scope || got.allGone.reason != updateExitAbort ||
		got.allGone.lastPG.Intent.Attempt != attempt {
		t.Fatal("hard abort lost its departure proof when the target program was missing")
	}
}

func TestUpdateTargetSetter(t *testing.T) {
	var store updateStore
	t.Run("invalid", func(t *testing.T) {
		if _, err := store.underUpdateTarget("invalid"); err == nil {
			t.Fatal("target binding accepted an invalid digest")
		}
	})
	t.Run("second_binding", func(t *testing.T) {
		digest := update.Digest([]byte("first target"))
		bound, err := store.underUpdateTarget(digest)
		updateHoldCheck(t, err)
		if bound.targetControlDigest != digest || store.targetControlDigest != "" {
			t.Fatal("target binding did not return a bound copy")
		}
		if _, err := bound.underUpdateTarget(update.Digest([]byte("second target"))); err == nil {
			t.Fatal("target binding accepted a second digest")
		}
	})
}

func newCommandTargetTestScope(t *testing.T) *updateCommandScope {
	t.Helper()
	store := newUpdateStoreFixture(t)
	store, err := store.underUpdateColdSource(updateColdSource{
		cell: store.cell, hold: store.hold, installationID: store.scope.InstallationID,
		hostSession: updateColdTestHost(func(context.Context, string) error { return nil }),
	})
	updateHoldCheck(t, err)
	return &updateCommandScope{store: &store, ctx: t.Context()}
}

func TestUseCommandTargetStore(t *testing.T) {
	scope := newCommandTargetTestScope(t)
	installed := scope.store
	c := installed.cell
	c.cfg.Binaries.PostgresDir = t.TempDir()
	const installedSystem = "54321"
	source := strings.Replace(updateTargetTestControl, "12345", installedSystem, 1)
	updateHoldCheck(t, os.WriteFile(filepath.Join(c.cfg.Binaries.PostgresDir, "pg_controldata"), []byte(source), 0o700))
	updateHoldCheck(t, os.Mkdir(c.path("pg"), 0o700))
	candidate := c.path("copy", "pg")
	updateHoldCheck(t, os.MkdirAll(candidate, 0o700))
	marker := c.path("target-ran")
	image := markUpdateTargetTestImage(updateTargetTestControl, marker)
	updateHoldCheck(t, os.WriteFile(c.path("pg_controldata"), image, 0o700))
	ctx := t.Context()
	readCandidate := func() (string, error) {
		var system string
		err := scope.store.withUpdateTargetPostgres(ctx, updatePermitIntent{Program: "postgres"}, false, func(target *Cell) error {
			control, _, err := target.readUpdatePGControl(ctx, candidate)
			system = control.SystemIdentifier
			return err
		})
		return system, err
	}
	if _, err := readCandidate(); err != errUpdatePGControl {
		t.Fatalf("unbound store read candidate control: %v", err)
	}
	assertUpdateTargetTestMarker(t, marker, false)
	updateHoldCheck(t, scope.useCommandTarget(ctx, port.Target{Control: update.Digest(image)}))
	if system, err := readCandidate(); err != nil || system != "12345" {
		t.Fatalf("bound store did not read candidate control with the target program: %v", err)
	}
	assertUpdateTargetTestMarker(t, marker, true)
	if installed.targetControlDigest != "" || scope.store.cold != installed.cold {
		t.Fatal("binding the candidate changed the installed store or cold source")
	}
	control, _, err := scope.store.cold.cell.readUpdatePGControl(ctx, c.path("pg"))
	if err != nil || control.SystemIdentifier != installedSystem {
		t.Fatalf("cold source did not keep its installed control program: %v", err)
	}
}

func commandTargetTestValues() port.Target {
	return port.Target{
		Control: update.Digest([]byte("target control")), PostgreSQL: "postgres (PostgreSQL) 16.8",
		Server: "witself-server v0.0.400", Worker: "witself-worker v0.0.400",
	}
}

func assertKeptCommandTarget(t *testing.T, scope *updateCommandScope, want port.Target) {
	t.Helper()
	if scope.store.targetControlDigest != want.Control {
		t.Fatal("scope retained the wrong control digest")
	}
	postgresql, server, worker := scope.keptTargetVersions()
	if postgresql != want.PostgreSQL || server != want.Server || worker != want.Worker {
		t.Fatal("scope retained the wrong target version lines")
	}
}

func TestUseCommandTargetVersions(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*port.Target)
	}{
		{name: "same_filled"},
		{name: "changed_control", change: func(target *port.Target) { target.Control = update.Digest([]byte("another control")) }},
		{name: "changed_postgresql", change: func(target *port.Target) { target.PostgreSQL += " changed" }},
		{name: "changed_server", change: func(target *port.Target) { target.Server += " changed" }},
		{name: "changed_worker", change: func(target *port.Target) { target.Worker += " changed" }},
		{name: "cleared_versions", change: func(target *port.Target) { *target = port.Target{Control: target.Control} }},
		{name: "partial_after_filled", change: func(target *port.Target) { target.Worker = "" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			scope := newCommandTargetTestScope(t)
			first := commandTargetTestValues()
			updateHoldCheck(t, scope.useCommandTarget(t.Context(), first))
			assertKeptCommandTarget(t, scope, first)
			next, want := first, error(nil)
			if row.change != nil {
				row.change(&next)
				want = errUpdateStoreScope
			}
			if err := scope.useCommandTarget(t.Context(), next); err != want {
				t.Fatalf("second target call returned %v, want %v", err, want)
			}
			assertKeptCommandTarget(t, scope, first)
		})
	}
}

func TestUseCommandTargetDeferredVersions(t *testing.T) {
	scope := newCommandTargetTestScope(t)
	filled := commandTargetTestValues()
	empty := port.Target{Control: filled.Control}
	ctx := t.Context()
	if err := scope.useCommandTarget(ctx, empty); err != nil {
		t.Fatalf("initial binding with deferred version lines failed: %v", err)
	}
	assertKeptCommandTarget(t, scope, empty)
	updateHoldCheck(t, scope.useCommandTarget(ctx, empty))
	updateHoldCheck(t, scope.useCommandTarget(ctx, filled))
	assertKeptCommandTarget(t, scope, filled)
	updateHoldCheck(t, scope.useCommandTarget(ctx, filled))
}

func TestUseCommandTargetRefusesUnboundValues(t *testing.T) {
	full := commandTargetTestValues()
	for _, row := range []struct {
		name  string
		first port.Target
		next  port.Target
	}{
		{name: "empty_tuple"},
		{name: "empty_control", next: port.Target{PostgreSQL: full.PostgreSQL, Server: full.Server, Worker: full.Worker}},
		{name: "malformed_control", next: port.Target{Control: "invalid", PostgreSQL: full.PostgreSQL, Server: full.Server, Worker: full.Worker}},
		{name: "partial_initial", next: port.Target{Control: full.Control, PostgreSQL: full.PostgreSQL}},
		{name: "partial_fill", first: port.Target{Control: full.Control}, next: port.Target{Control: full.Control, PostgreSQL: full.PostgreSQL}},
		{name: "changed_pending_control", first: port.Target{Control: full.Control}, next: port.Target{Control: update.Digest([]byte("another control"))}},
		{name: "changed_control_on_fill", first: port.Target{Control: update.Digest([]byte("another control"))}, next: full},
	} {
		t.Run(row.name, func(t *testing.T) {
			scope := newCommandTargetTestScope(t)
			ctx := t.Context()
			if row.first.Control != "" {
				updateHoldCheck(t, scope.useCommandTarget(ctx, row.first))
			}
			before := scope.store
			if err := scope.useCommandTarget(ctx, row.next); err != errUpdateStoreScope {
				t.Fatalf("invalid target call returned %v, want %v", err, errUpdateStoreScope)
			}
			if scope.store != before {
				t.Fatal("refused target replaced the scope's store")
			}
			assertKeptCommandTarget(t, scope, row.first)
		})
	}
}

func TestUseCommandTargetAuthority(t *testing.T) {
	for _, row := range []string{"busy_reader", "cold_admission", "ended_pair", "lost_pair"} {
		t.Run(row, func(t *testing.T) {
			scope := newCommandTargetTestScope(t)
			ctx, target := t.Context(), commandTargetTestValues()
			switch row {
			case "busy_reader":
				updateHoldCheck(t, scope.withCommandRead(ctx, func() error {
					if err := scope.useCommandTarget(ctx, target); err != errUpdateCommandUnavailable {
						t.Fatalf("busy reader admitted target binding: %v", err)
					}
					return nil
				}))
			case "cold_admission":
				scope.mu.Lock()
				scope.coldAdmitting = true
				scope.mu.Unlock()
				if err := scope.useCommandTarget(ctx, target); err != errUpdateCommandUnavailable {
					t.Fatalf("cold admission admitted target binding: %v", err)
				}
			case "ended_pair":
				updateHoldCheck(t, scope.store.hold.Close())
				if err := scope.useCommandTarget(ctx, target); err != errUpdateStoreScope {
					t.Fatalf("ended pair admitted target binding: %v", err)
				}
			case "lost_pair":
				restore := commandAuthorityExchange(t, scope.store.cell, updateHoldRunFile)
				defer restore()
				if err := scope.useCommandTarget(ctx, target); err != errUpdateStoreScope {
					t.Fatalf("lost pair admitted target binding: %v", err)
				}
			}
			assertKeptCommandTarget(t, scope, port.Target{})
		})
	}
}
