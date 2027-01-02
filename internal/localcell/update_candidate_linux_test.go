//go:build linux

package localcell

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
	"github.com/witwave-ai/witself/internal/localcell/update/probe"
)

// commandCandidateFixture is an operation at ten lines. Its next step is the
// start of the target's PostgreSQL on the copy.
type commandCandidateFixture struct {
	ctx     context.Context
	scope   *updateCommandScope
	program port.Program
	dir     string
	native  *updatePGNativeFixture // Nil when a script stands in for the server.
}

func newScriptedCommandCandidate(t *testing.T, c *Cell, scope *updateCommandScope) commandCandidateFixture {
	t.Helper()
	copied := startCommandCopyFixture(t, c, scope, true)
	updateHoldCheck(t, scope.finishCommandCopy(t.Context(), copied.input.Generation))
	updateHoldCheck(t, os.Mkdir(c.path("target"), 0o700))
	control := updateEventTestRead(t, filepath.Join(c.cfg.Binaries.PostgresDir, "pg_controldata"))
	updateHoldCheck(t, os.WriteFile(c.path("target", "pg_controldata"), control, 0o700))
	updateHoldCheck(t, scope.useCommandTarget(t.Context(), port.Target{Control: update.Digest(control)}))
	script := []byte("#!/bin/sh\nexit 0\n")
	updateHoldCheck(t, os.WriteFile(c.path("target", "postgres"), script, 0o700))
	return commandCandidateFixture{ctx: t.Context(), scope: scope, dir: copied.dir,
		program: port.Program{Path: "target/postgres", Digest: update.Digest(script)}}
}

func newNativeCommandCandidate(t *testing.T) commandCandidateFixture {
	t.Helper()
	pg := newUpdatePGNativeStoppedFixture(t, []updatePGRole{updatePGBootstrap, updatePGMigrator, updatePGProof}, func(*updatePlan) {}, false, 10)
	scope := &updateCommandScope{store: &pg.store, ctx: pg.ctx, sourceAdmission: nativeCommandAdmission(pg)}
	return commandCandidateFixture{ctx: pg.ctx, scope: scope, dir: pg.progress.dir, native: &pg,
		program: port.Program{Path: pg.start.intent.Program, Digest: pg.start.intent.ProgramDigest}}
}

func nativeCommandAdmission(pg updatePGNativeFixture) *updateSourceAdmission {
	measured := pg.start.inventory
	return &updateSourceAdmission{cold: &updateColdAdmission{source: pg.store.cold, bootstrap: pg.start.password,
		sourceSystem: measured.system, settings: measured.settings, walSegmentBytes: measured.walSegmentBytes}}
}

// eachCommandCandidate runs a row without PostgreSQL and with a real one.
func eachCommandCandidate(t *testing.T, use func(*testing.T, commandCandidateFixture)) {
	t.Helper()
	t.Run("scripted", func(t *testing.T) {
		withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
			use(t, newScriptedCommandCandidate(t, c, scope))
		})
	})
	t.Run("native", func(t *testing.T) { use(t, newNativeCommandCandidate(t)) })
}

func (f commandCandidateFixture) requireLines(t *testing.T, want int) {
	t.Helper()
	log := updateLogObserve(t, f.scope.store.cell)
	if len(log.lines) != want || log.tornTail {
		t.Fatalf("operation has %d progress lines, torn %t; want %d complete lines", len(log.lines), log.tornTail, want)
	}
}

func (f commandCandidateFixture) requirePermits(t *testing.T, want int) map[string]updatePermitObservation {
	t.Helper()
	return requireCommandPermits(t, *f.scope.store, want)
}

func requireCommandPermits(t *testing.T, store updateStore, want int) map[string]updatePermitObservation {
	t.Helper()
	prep, _, err := store.readUpdatePreparationSet(t.Context(), store.cell.path("journal", "updates", store.operation))
	updateHoldCheck(t, err)
	permits, err := readUpdatePermits(t.Context(), store.scope.Root,
		updatePermitScope{store.scope.InstallationID, store.operation, store.issued, prep.Data})
	updateHoldCheck(t, err)
	if len(permits) != want {
		t.Fatalf("operation has %d permits, want %d", len(permits), want)
	}
	return permits
}

// own gives a server that a test started to the cleanup of its fixture.
func (f commandCandidateFixture) own() {
	if f.native != nil {
		f.native.register(f.scope.candidate.process)
	}
}

// start makes the first start of a row that needs one. The image of a script is
// its shell, so the launcher never verifies it.
func (f commandCandidateFixture) start(t *testing.T) {
	t.Helper()
	err := f.scope.startCommandCandidate(f.ctx, f.program)
	f.own()
	if f.native == nil {
		if err != errUpdateProcessUnverified {
			t.Fatalf("start of a script returned %v, want %v", err, errUpdateProcessUnverified)
		}
		return
	}
	updateHoldCheck(t, err)
}

func recordCommandCandidateAbort(ctx context.Context, t *testing.T, store updateStore, head int) {
	t.Helper()
	scope := updateCommandScope{store: &store, ctx: ctx}
	plan, prep, subject, _, err := scope.readCommandCopyEvent(ctx, uint64(head)+1)
	updateHoldCheck(t, err)
	f := updateHealthNativeFixture{updatePGNativeFixture: updatePGNativeFixture{ctx: ctx, store: store}}
	f.input.prep, f.input.plan, f.input.subject = prep, plan, subject
	f.abortUnderSameHold(t, head)
	if _, err := os.Lstat(store.cell.path("journal", "updates", store.operation, updateAbortName)); err != nil {
		t.Fatal("the same holder left no abort record")
	}
}

func TestCommandMeasureTarget(t *testing.T) {
	f := newUpdateVersionFixture(t, 10)
	scope := updateCommandScope{store: &f.updateStore, ctx: t.Context()}
	var files [3]port.Program
	for slot, path := range f.programs {
		files[slot] = port.Program{Path: path, Digest: f.program(path, f.marker(slot), updateVersionTestPrint(updateVersionFixtureLines[slot]))}
	}
	programs := port.Programs{PostgreSQL: files[0], Server: files[1], Worker: files[2]}

	t.Run("other_worker", func(t *testing.T) {
		other := programs
		other.Worker.Digest = update.Digest([]byte("another worker"))
		versions, err := scope.measureCommandTarget(t.Context(), other)
		if err != errUpdateTargetVersions || versions != (port.Versions{}) {
			t.Fatalf("another worker gave %v, %v", versions, err)
		}
		for slot := range files {
			f.requireAbsent(f.marker(slot))
		}
	})
	t.Run("lines", func(t *testing.T) {
		versions, err := scope.measureCommandTarget(t.Context(), programs)
		updateHoldCheck(t, err)
		want := port.Versions{PostgreSQL: updateVersionFixtureLines[0], Server: updateVersionFixtureLines[1], Worker: updateVersionFixtureLines[2]}
		if versions != want {
			t.Fatalf("target versions = %v, want %v", versions, want)
		}
		f.requireAbsent(f.permits)
	})
}

func TestCommandStartCandidateEventFirst(t *testing.T) {
	eachCommandCandidate(t, func(t *testing.T, f commandCandidateFixture) {
		original := syncUpdateJournalDirectory
		defer func() { syncUpdateJournalDirectory = original }()
		failed := false
		syncUpdateJournalDirectory = func(dir string) error {
			if _, err := os.Lstat(filepath.Join(f.dir, updateProgressName("event", 11))); err == nil {
				failed = true
				return errors.New("fixture sync failure")
			}
			return original(dir)
		}
		err := f.scope.startCommandCandidate(f.ctx, f.program)
		f.own()
		if !failed || err == nil {
			t.Fatalf("start went on after the failed sync of event 11: sync reached %t, error %v", failed, err)
		}
		assertCommandCopyAbsent(t, filepath.Join(f.dir, "permits"))
	})
}

func TestCommandStartCandidateGoodStart(t *testing.T) {
	eachCommandCandidate(t, func(t *testing.T, f commandCandidateFixture) {
		f.start(t)
		f.requireLines(t, 11)
		kept := f.scope.candidate
		permit := f.requirePermits(t, 1)[kept.process.Attempt]
		if permit.State != updatePermitPermitted || permit.Intent.Role != updatePGPermitRole(false) || permit.Intent.Number != 1 ||
			permit.Intent.Program != f.program.Path || permit.Intent.ProgramDigest != f.program.Digest ||
			permit.Binding.PID != kept.process.PID || permit.Binding.Identity != kept.process.Identity {
			t.Fatal("the one permit does not describe the kept first private server")
		}
		var proof updateProgressProof
		_, err := readUpdateProgressRecord(f.ctx, filepath.Join(f.dir, updateProgressName("proof", 11)), &proof)
		updateHoldCheck(t, err)
		if proof.Kind != "migration-start" || proof.Body != nil {
			t.Fatal("event 11 has another kind of proof or a body")
		}
		profile, err := renderUpdatePGConfig(f.scope.sourceAdmission.cold.settings, []updatePGRole{updatePGBootstrap, updatePGMigrator, updatePGProof})
		updateHoldCheck(t, err)
		for name, want := range map[string][]byte{updatePGMain: profile.main, updatePGHBA: profile.hba, updatePGIdent: profile.ident} {
			if string(updateEventTestRead(t, filepath.Join(f.dir, updatePGConfigDir, name))) != string(want) {
				t.Fatalf("private %s differs from the profile of the admission", name)
			}
		}
		if f.native == nil {
			return
		}
		if birth, alive, err := processIdentity(kept.process.PID); err != nil || !alive || birth != kept.process.Identity {
			t.Fatal("the kept server is not alive")
		}
		// This compares the kept incarnation with the socket of the living server.
		assertUpdatePGNativeSession(f.ctx, t, kept.process, kept.incarnation, f.native.socketDir, f.native.profileDir, kept.start, false)
	})
}

func TestCommandStartCandidateAdmission(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*updateCommandScope)
	}{
		{"absent", func(s *updateCommandScope) { s.sourceAdmission = nil }},
		{"empty", func(s *updateCommandScope) { s.sourceAdmission = &updateSourceAdmission{} }},
		{"foreign_source", func(s *updateCommandScope) {
			source := *s.sourceAdmission.cold.source
			s.sourceAdmission.cold.source = &source
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
				f := newScriptedCommandCandidate(t, c, scope)
				row.change(scope)
				err := scope.startCommandCandidate(f.ctx, f.program)
				f.requireLines(t, 10)
				if err != errUpdateColdChanged {
					t.Fatalf("start without its own admission returned %v", err)
				}
				if _, _, err := scope.readCommandMigrationCopy(f.ctx, updateTxnKey{scope.store.scope.InstallationID, scope.store.operation, scope.store.issued}); err != errUpdateColdChanged {
					t.Fatalf("reading the copy without its own admission returned %v", err)
				}
			})
		})
	}
}

func TestCommandStartCandidateOneTurn(t *testing.T) {
	eachCommandCandidate(t, func(t *testing.T, f commandCandidateFixture) {
		f.start(t)
		kept := f.scope.candidate
		if err := f.scope.startCommandCandidate(f.ctx, f.program); err != errUpdateProgress {
			t.Fatalf("second start returned %v, want %v", err, errUpdateProgress)
		}
		f.requireLines(t, 11)
		if _, ok := f.requirePermits(t, 1)[kept.process.Attempt]; !ok || f.scope.candidate.process.Handle != kept.process.Handle {
			t.Fatal("second start replaced the server of the first")
		}
		if f.native != nil {
			if birth, alive, err := processIdentity(kept.process.PID); err != nil || !alive || birth != kept.process.Identity {
				t.Fatal("second start ended the server of the first")
			}
		}
	})
}

func TestCommandStartCandidateFails(t *testing.T) {
	eachCommandCandidate(t, func(t *testing.T, f commandCandidateFixture) {
		f.program.Digest = update.Digest([]byte("another program"))
		// The closing method is under test, so no cleanup may own this process.
		err := f.scope.startCommandCandidate(f.ctx, f.program)
		f.requireLines(t, 11)
		f.requirePermits(t, 1)
		process := f.scope.candidate.process
		if err == nil || process.Handle == nil {
			t.Fatalf("failed start returned %v and kept a handle: %t", err, process.Handle != nil)
		}
		f.scope.candidate.login.password = "login of the proof"
		f.scope.closeCommandCandidate()
		if err := process.Handle.Close(); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("the closing method left the process handle open: %v", err)
		}
		if kept := f.scope.candidate; kept.process.Handle != nil || kept.start.password != "" || kept.login.password != "" {
			t.Fatal("the closing method kept the started candidate or a password")
		}
		f.scope.closeCommandCandidate() // A command that started nothing closes too.
		if f.native != nil {
			f.native.prove(updateExitAbort)
			return
		}
		select {
		case <-process.completion.done:
		case <-time.After(10 * time.Second):
			t.Fatal("the refused program did not end")
		}
	})
}

// This is the rule of the private reading. It needs no reversal here.
func TestCommandStartCandidateFreshHolder(t *testing.T) {
	withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
		f := newScriptedCommandCandidate(t, c, scope)
		fresh := freshCommandCopyScope(t, c, scope)
		before := updateHoldTree(t, c)
		err := fresh.startCommandCandidate(f.ctx, f.program)
		updateHoldUnchanged(t, c, before)
		if err != errUpdateStoreScope {
			t.Fatalf("a later holder started the candidate: %v", err)
		}
	})
}

func TestCommandStartCandidateWorkEnds(t *testing.T) {
	eachCommandCandidate(t, func(t *testing.T, f commandCandidateFixture) {
		work, operation, _, endWork, _ := updateCancellationContexts(t)
		original := syncUpdateJournalDirectory
		defer func() { syncUpdateJournalDirectory = original }()
		syncUpdateJournalDirectory = func(dir string) error {
			if _, err := os.Lstat(filepath.Join(f.dir, updateProgressName("event", 11))); err == nil {
				endWork()
			}
			return original(dir)
		}
		err := f.scope.startCommandCandidate(work, f.program)
		f.own()
		if work.Err() == nil {
			t.Fatal("WORK did not end in the sync of event 11")
		}
		f.requireLines(t, 11)
		assertCommandCopyAbsent(t, filepath.Join(f.dir, "permits"))
		if err != context.Canceled {
			t.Fatalf("start returned %v, want the end of WORK", err)
		}
		recordCommandCandidateAbort(operation, t, *f.scope.store, 11)
	})
}

func TestCommandCandidateStartingHost(t *testing.T) {
	s, _ := startingUpdateTestStore(t, newUpdateStoreFixture(t), nil, false)
	// A closed scope tells its own guard from a refusal by the store it calls.
	scope := updateCommandScope{store: &s, ctx: t.Context(), closed: true}
	for _, row := range []struct {
		name string
		call func() error
	}{
		{"startCommandCandidate", func() error { return scope.startCommandCandidate(t.Context(), port.Program{}) }},
		{"migrateCommandCandidate", func() error {
			return scope.migrateCommandCandidate(t.Context(), update.Pair{}, port.Program{})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := updateHoldTree(t, s.cell)
			assertStartingUpdateRefusal(t, s, before, row.call())
		})
	}
}

func TestCommandMigrationCopyWait(t *testing.T) {
	for _, row := range []struct {
		name              string
		copied, set, want time.Duration
	}{
		{"copied_manifest", 90 * time.Second, 0, 90 * time.Second},
		{"configuration", 90 * time.Second, 30 * time.Second, 30 * time.Second},
		{"neither", 0, 0, 120 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, func(c *Cell, m *Manifest) {
				m.MigrationWait, c.cfg.MigrationWait = row.copied, row.set
			}, func(c *Cell, scope *updateCommandScope) {
				f := startCommandCopyFixture(t, c, scope, true)
				m, err := readManifest(t.Context(), c.cfg.Root)
				updateHoldCheck(t, err)
				m.MigrationWait = 45 * time.Second
				updateHoldCheck(t, writeAtomic(c.path("manifest.json"), m, nil))
				_, wait, err := scope.readCommandMigrationCopy(t.Context(), f.subject.key)
				updateHoldCheck(t, err)
				if wait != row.want {
					t.Fatalf("migration wait = %s, want %s", wait, row.want)
				}
			})
		})
	}
}

func TestCommandMigrationCopyPassword(t *testing.T) {
	withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
		const name = "run/credentials/" + installerMigratorRole
		f := startCommandCopyFixture(t, c, scope, true)
		want := strings.TrimSuffix(string(updateEventTestRead(t, c.path(name))), "\n")
		updateHoldCheck(t, os.WriteFile(c.path(name), []byte("another live password\n"), 0o600))
		password, _, err := scope.readCommandMigrationCopy(t.Context(), f.subject.key)
		updateHoldCheck(t, err)
		if want == "" || password != want {
			t.Fatal("the migrator's password did not come from the copy")
		}
		changeCommandCopiedCredential(t, f.dir)
		password, wait, err := scope.readCommandMigrationCopy(t.Context(), f.subject.key)
		if err != errUpdateCopyInvalid || password != "" || wait != 0 {
			t.Fatalf("a changed copied password was not refused: %v", err)
		}
	})
}

// changeCommandCopiedCredential changes one letter and keeps the length.
func changeCommandCopiedCredential(t *testing.T, operation string) {
	t.Helper()
	path := filepath.Join(operation, "copy", "run", "credentials", installerMigratorRole)
	raw := updateEventTestRead(t, path)
	if raw[0]++; raw[0] == '\n' {
		t.Fatal("fixture credential has no first letter")
	}
	updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
}

// commandMigrationFixture has a running server at eleven lines, a copied
// credential and manifest under one witness, and the scope that started it.
type commandMigrationFixture struct {
	migrationAttemptFixture
	scope  *updateCommandScope
	work   context.Context
	server port.Program
}

func newCommandMigrationFixture(t *testing.T) commandMigrationFixture {
	t.Helper()
	f := newMigrationAttemptFixture(t, "")
	f.setAction(t, migrationAttemptActionFixture{Mode: "execute_candidate"})
	root := filepath.Dir(f.copyDir)
	updateHoldCheck(t, os.MkdirAll(filepath.Join(root, "run", "credentials"), 0o700))
	manifest := updateEvidenceTestJSON(t, Manifest{MigrationWait: f.input.wait})
	credential := []byte(migrationAttemptPass + "\n")
	name := "run/credentials/" + installerMigratorRole
	inventory := checkpointInventory{Format: 1, CheckpointID: f.input.prep.OperationID}
	for path, raw := range map[string][]byte{"manifest.json": manifest, name: credential} {
		updateHoldCheck(t, os.WriteFile(filepath.Join(root, path), raw, 0o600))
		size := int64(len(raw))
		inventory.Entries = append(inventory.Entries, checkpointInventoryEntry{Path: path, Type: "file", Size: &size, SHA256: update.Digest(raw)})
	}
	slices.SortFunc(inventory.Entries, func(a, b checkpointInventoryEntry) int { return strings.Compare(a.Path, b.Path) })
	_, _, total, err := checkpointInventoryShape(inventory)
	updateHoldCheck(t, err)
	raw, err := json.Marshal(inventory)
	updateHoldCheck(t, err)
	raw = append(raw, '\n')
	admission := nativeCommandAdmission(f.updatePGNativeFixture)
	admission.cold.witness.initial.pg.controlDigest = sha256.Sum256([]byte("admitted control file"))
	session := updateCopySession{store: f.store, key: f.input.subject.key, prep: f.input.prep, witness: admission.cold.witness}
	_, witness := session.copyWitnessBytes(raw, total)
	updateHoldCheck(t, os.WriteFile(filepath.Join(root, checkpointInventoryName), raw, 0o600))
	updateHoldCheck(t, os.WriteFile(filepath.Join(root, checkpointWitnessName), witness, 0o600))
	work := WithUpdateOperation(f.ctx, f.ctx)
	return commandMigrationFixture{migrationAttemptFixture: f, work: work,
		server: port.Program{Path: f.input.server.path, Digest: f.input.server.digest},
		scope: &updateCommandScope{store: &f.store, ctx: work, sourceAdmission: admission,
			candidate: updateCommandCandidate{start: f.start, process: f.process, incarnation: f.inc}}}
}

func TestCommandMigrateCandidate(t *testing.T) {
	f := newCommandMigrationFixture(t)
	// The live file changed after the copy. The migration does not read it.
	live := f.store.cell.path("run", "credentials")
	updateHoldCheck(t, os.Mkdir(live, 0o700))
	updateHoldCheck(t, os.WriteFile(filepath.Join(live, installerMigratorRole), []byte("another live password\n"), 0o600))
	started := time.Now()
	err := f.scope.migrateCommandCandidate(f.work, f.input.pair, f.server)
	updateHoldCheck(t, err)
	if lines := len(updateLogObserve(t, f.store.cell).lines); lines != 12 {
		t.Fatalf("migration left %d lines, want 12", lines)
	}
	f.assertOneMigrationPermit(t, updatePermitPermitted)
	login := f.scope.candidate.login
	f.checkMigrationJoinLogin(t, login, started, time.Now())
	if f.scope.candidate.process.Handle != f.process.Handle {
		t.Fatal("the kept login replaced the kept server")
	}
	f.checkPasswords(t, err)
	withLogin := f.migrationAttemptFixture
	withLogin.start.password = login.password
	withLogin.checkPasswords(t, err)
	log := updateLogContents(t, f.store.cell.path(repairLog))
	for _, password := range []string{migrationAttemptPass, f.start.password, login.password} {
		if strings.Contains(log, password) {
			t.Fatal("the progress log contains a password")
		}
	}
}

func TestCommandMigrateCandidateRefusals(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*testing.T, *commandMigrationFixture)
		want   error
	}{
		{"copied_credential", func(t *testing.T, f *commandMigrationFixture) {
			changeCommandCopiedCredential(t, f.progress.dir)
		}, errUpdateCopyInvalid},
		{"other_pair", func(_ *testing.T, f *commandMigrationFixture) {
			f.input.pair.MigrationDigest = update.Digest([]byte("another approval"))
		}, errUpdateMigration},
		{"malformed_program_digest", func(_ *testing.T, f *commandMigrationFixture) { f.server.Digest = "another" }, errUpdateMigration},
		{"later_holder", func(t *testing.T, f *commandMigrationFixture) {
			fresh := freshCommandCopyScope(t, f.store.cell, f.scope)
			fresh.candidate = f.scope.candidate
			f.scope = fresh
		}, errUpdateStoreScope},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newCommandMigrationFixture(t)
			row.change(t, &f)
			before := updateLogContents(t, f.store.cell.path(repairLog))
			err := f.scope.migrateCommandCandidate(f.work, f.input.pair, f.server)
			requireCommandPermits(t, f.store, 1)
			f.assertLogUnchanged(t, before)
			if err != row.want || f.scope.candidate.login != (updateMigrationProofLogin{}) {
				t.Fatalf("migration returned %v, want %v and no login", err, row.want)
			}
		})
	}
}

// The program of another digest gets a record and is refused by the child that
// was to become it. The record shows that the caller's digest was used.
func TestCommandMigrateCandidateOtherProgram(t *testing.T) {
	f := newCommandMigrationFixture(t)
	f.server.Digest = update.Digest([]byte("another program"))
	before := updateLogContents(t, f.store.cell.path(repairLog))
	err := f.scope.migrateCommandCandidate(f.work, f.input.pair, f.server)
	migrators := 0
	for _, permit := range requireCommandPermits(t, f.store, 2) {
		if permit.Intent.Role == probe.MigratorRole {
			migrators++
			if permit.Intent.Program != f.server.Path || permit.Intent.ProgramDigest != f.server.Digest {
				t.Fatal("the migrator record names another program than the caller")
			}
		}
	}
	f.assertLogUnchanged(t, before)
	assertCommandCopyAbsent(t, filepath.Join(f.progress.dir, migrationAttemptSQL))
	if migrators != 1 || err == nil || f.scope.candidate.login != (updateMigrationProofLogin{}) {
		t.Fatalf("another program was not refused: %v", err)
	}
}

func TestCommandMigrateCandidateWorkEnded(t *testing.T) {
	check := func(t *testing.T, scope *updateCommandScope, pair update.Pair, server port.Program) {
		t.Helper()
		work, operation, _, endWork, _ := updateCancellationContexts(t)
		endWork()
		if err := scope.migrateCommandCandidate(work, pair, server); err != context.Canceled {
			t.Fatalf("migration returned %v, want the end of WORK", err)
		}
		requireCommandPermits(t, *scope.store, 1)
		recordCommandCandidateAbort(operation, t, *scope.store, 11)
	}
	t.Run("scripted", func(t *testing.T) {
		withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
			f := newScriptedCommandCandidate(t, c, scope)
			f.start(t)
			check(t, scope, update.Pair{}, f.program)
		})
	})
	t.Run("native", func(t *testing.T) {
		f := newCommandMigrationFixture(t)
		check(t, f.scope, f.input.pair, f.server)
	})
}

// The joined migration answers errUpdateProgress to a log that was only observed
// and errUpdateMigration to a server that never got ready.
func TestCommandMigrateCandidateWithoutServer(t *testing.T) {
	withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
		f := newScriptedCommandCandidate(t, c, scope)
		f.start(t)
		err := scope.migrateCommandCandidate(f.ctx, update.Pair{}, f.program)
		f.requirePermits(t, 1)
		f.requireLines(t, 11)
		if err != errUpdateMigration {
			t.Fatalf("migration without a server returned %v, want %v", err, errUpdateMigration)
		}
	})
}
