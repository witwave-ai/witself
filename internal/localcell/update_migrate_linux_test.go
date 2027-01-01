//go:build linux

package localcell

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pressly/goose/v3"
	"golang.org/x/sys/unix"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/probe"
	"github.com/witwave-ai/witself/internal/store"
)

const (
	migrationAttemptProgram = "migration-attempt-fixture"
	migrationAttemptAction  = "fixture-migration-action"
	migrationAttemptSQL     = "fixture-migration-sql"
	migrationAttemptSent    = "fixture-migration-sent"
	migrationAttemptPass    = "native-migration-only-fixture-password"
)

type migrationAttemptActionFixture struct {
	Mode             string
	Delay, ExitDelay time.Duration
}

type migrationAttemptChildReading struct {
	Order        update.MigrationOrder
	Answer       update.MigrationAnswer
	Binding      probe.Binding
	Connection   probe.ProgramConnection
	Deadline     time.Time `json:"deadline"`
	Hold         time.Time `json:"hold_deadline"`
	Backend      int64
	PID, Group   int
	Argv0        string
	CredentialOK bool
}

func init() {
	if filepath.Base(os.Args[0]) != migrationAttemptProgram {
		return
	}
	os.Exit(runMigrationAttemptFixtureChild())
}

// The copied test image enters through the real restricted reader and opens a
// session with the supplied migrator login. It never writes the order password.
func runMigrationAttemptFixtureChild() int {
	read := probe.ServerProgramOrderReader(os.Args[1:])
	if read == nil {
		return 2
	}
	var reading migrationAttemptChildReading
	var action migrationAttemptActionFixture
	actionBytes, err := os.ReadFile(migrationAttemptAction)
	if err != nil || json.Unmarshal(actionBytes, &action) != nil ||
		json.Unmarshal([]byte(os.Getenv("WITSELF_LOCALCELL_UPDATE_ORDER")), &reading) != nil {
		return 2
	}
	reading.CredentialOK = bytes.Equal(reading.Connection.Password, []byte(migrationAttemptPass))
	reading.Connection.Password = nil
	if action.Mode == "closed_child_endpoint" {
		_ = unix.Close(3)
		time.Sleep(2 * time.Second)
		return 2
	}
	proof, request := read()
	if proof != nil || request == nil {
		return 2
	}
	result := request.Run(func(ctx context.Context, config *pgx.ConnConfig, order update.MigrationOrder, send func(update.MigrationAnswer) error) error {
		if action.Mode == "exit_zero" {
			os.Exit(0)
		}
		if action.Mode == "eof" {
			return errors.New("fixture withheld its response")
		}
		if order.From != order.To || action.Mode == "execute_candidate" {
			return store.RunCandidateMigration(ctx, config, store.CandidateMigration{
				Before: store.MigrationVersions(order.From), After: store.MigrationVersions(order.To),
				Digest: order.Approval, Account: order.Account, Marker: order.Marker, PostmasterStart: order.PostmasterStart,
			}, func(result store.CandidateMigrationResult) error {
				answer := update.MigrationAnswer{MigrationRange: order.MigrationRange, Account: update.MigrationAccountFingerprint(result.Account),
					BackendPID: result.BackendPID, PostmasterStart: result.PostmasterStart, Binding: order.Binding, Repaired: result.RepairRows}
				if err := reading.record(order, answer, result.BackendPID); err != nil {
					return err
				}
				return send(answer)
			})
		}
		conn, err := pgx.ConnectConfig(ctx, config)
		if err != nil {
			return errors.New("fixture could not open the restricted session")
		}
		defer func() { _ = conn.Close(context.Background()) }()
		var login, owner, database, marker, account string
		var start int64
		err = conn.QueryRow(ctx, `SELECT session_user,current_user,current_database(),current_setting('cluster_name'),
  (SELECT id FROM public.accounts WHERE is_default),(extract(epoch FROM pg_postmaster_start_time())*1000000)::bigint`).
			Scan(&login, &owner, &database, &marker, &account, &start)
		if err != nil || login != "witself_sync_migrator" || owner != "witself_sync_owner" || database != localDatabaseName ||
			marker != order.Marker || account != order.Account || start != order.PostmasterStart {
			return errors.New("fixture received a different PostgreSQL identity")
		}
		backend := int64(conn.PgConn().PID())
		repairs := int64(0)
		if order.Approval != update.MigrationNone {
			repairs = 1
		}
		answer := update.MigrationAnswer{MigrationRange: order.MigrationRange, Account: update.MigrationAccountFingerprint(account),
			BackendPID: backend, PostmasterStart: start, Binding: order.Binding, Repaired: repairs}
		switch action.Mode {
		case "zero_backend":
			answer.BackendPID = 0
		case "oversize_backend":
			answer.BackendPID = 1 << 31
		case "negative_repairs":
			answer.Repaired = -1
		case "unapproved_repairs":
			answer.Repaired = 1
		}
		if err := reading.record(order, answer, backend); err != nil {
			return err
		}
		if action.Mode == "delay_answer" {
			time.Sleep(action.Delay)
		}
		if err := send(answer); err != nil {
			return err
		}
		if err := os.WriteFile(migrationAttemptSent, nil, 0o600); err != nil {
			return errors.New("fixture could not confirm its answer was sent")
		}
		if action.ExitDelay != 0 {
			time.Sleep(action.ExitDelay)
		}
		return nil
	})
	if result == 0 && action.Mode == "nonzero_after_answer" {
		return 2
	}
	if result == 0 && action.Mode == "signal_after_answer" {
		_ = unix.Kill(os.Getpid(), unix.SIGKILL)
	}
	return result
}

func (reading migrationAttemptChildReading) record(order update.MigrationOrder, answer update.MigrationAnswer, backend int64) error {
	reading.Order, reading.Answer, reading.PID, reading.Backend = order, answer, os.Getpid(), backend
	var err error
	reading.Group, err = unix.Getpgid(reading.PID)
	if err != nil {
		return errors.New("fixture could not measure the process group")
	}
	reading.Argv0 = os.Args[0]
	raw, err := json.Marshal(reading)
	if err != nil || os.WriteFile(migrationAttemptSQL+".tmp", raw, 0o600) != nil ||
		os.Rename(migrationAttemptSQL+".tmp", migrationAttemptSQL) != nil {
		return errors.New("fixture could not report the session")
	}
	return nil
}

type migrationAttemptFixture struct {
	updatePGNativeFixture
	input    updateMigrationInput
	progress updateProgressFixture
	prefix   string
}

func newMigrationAttemptFixture(t *testing.T, approval string) migrationAttemptFixture {
	t.Helper()
	return newMigrationAttemptFixtureWithRange(t, approval, false)
}

func newMigrationAttemptFixtureWithRange(t *testing.T, approval string, earlierSync bool) migrationAttemptFixture {
	t.Helper()
	target := update.Schemas{Core: store.SchemaVersion(), Sync: store.SyncSchemaVersion()}
	source := target
	if earlierSync {
		source.Sync--
		description, err := store.DescribeMigration(store.MigrationVersions(source), store.MigrationVersions(target))
		if err != nil {
			t.Fatal("fixture could not approve the latest sync migration")
		}
		approval = description.Digest
	}
	pg := newUpdatePGNativeFixtureWithPlan(t, []updatePGRole{updatePGBootstrap, updatePGMigrator, updatePGProof}, func(p *updatePlan) {
		p.SchemaFrom, p.SchemaTo = source, target
		p.Migration = updatePlanMigration{None: approval == "", Digest: approval}
	})
	pf, prep, plan := pg.progress, pg.progress.preparation, pg.plan
	subject := pf.events[0].subject
	prefix := updateLogContents(t, pg.store.cell.path(repairLog))
	seen := settleMigrationAttemptFixture(t, pf, subject)
	if seen.progress.head != pf.events[10].link || seen.progress.tail != updateTxnCleanTail {
		t.Fatal("fixture did not settle event 11 on the native preparation")
	}
	if earlierSync {
		setupMigrationAttemptPriorLedger(t, pg, source)
	} else {
		setupUpdateProofNativeSchema(t, pg)
	}
	session := updateSQLNativeBootstrap(pg.ctx, t, pg.start, pg.process, pg.socketDir)
	updateSQLNativeExec(pg.ctx, t, session, "ALTER ROLE witself_sync_migrator PASSWORD '"+migrationAttemptPass+"'")
	closeUpdateSQLNativeBootstrap(pg.ctx, t, session)
	program := updateHealthProgram{path: migrationAttemptProgram, digest: copyUpdateProcessTestImage(t, pg.store.cell.path(migrationAttemptProgram))}
	pair, reason := admittedMigrationAttemptFixturePair(prep, plan, update.Set(prep.Target), approval)
	if reason != update.ReasonAllowed {
		t.Fatal("fixture could not admit its preparation pair")
	}
	return migrationAttemptFixture{updatePGNativeFixture: pg, progress: pf, prefix: prefix,
		input: updateMigrationInput{prep: prep, plan: plan, subject: subject, progress: seen, pair: pair,
			start: pg.start, postmaster: pg.process, incarnation: pg.inc, server: program, password: migrationAttemptPass, wait: 12 * time.Second}}
}

// Apply only the predecessor's files to the empty fixture. The child later
// verifies the recorded source and moves it through the real range. The sync
// files already name the newest core table, so no database with sync custody
// can stand one core version back. One sync version back is a real state.
func setupMigrationAttemptPriorLedger(t *testing.T, pg updatePGNativeFixture, source update.Schemas) {
	t.Helper()
	admin := updateSQLNativeBootstrap(pg.ctx, t, pg.start, pg.process, pg.socketDir)
	for _, role := range installerRoleNames() {
		login := " LOGIN"
		if role == string(store.SyncPrincipalOwner) {
			login = " NOLOGIN"
		}
		updateSQLNativeExec(pg.ctx, t, admin, "CREATE ROLE "+role+login+" NOINHERIT")
	}
	updateSQLNativeExec(pg.ctx, t, admin, `GRANT witself_sync_owner TO witself_sync_migrator;
ALTER DATABASE witself OWNER TO witself_sync_owner;
ALTER SCHEMA public OWNER TO witself_sync_owner;
REVOKE CREATE ON SCHEMA public FROM PUBLIC`)
	closeUpdateSQLNativeBootstrap(pg.ctx, t, admin)
	directory, err := openUpdatePGDir(unix.AT_FDCWD, pg.socketDir)
	updateHoldCheck(t, err)
	defer func() { _ = directory.Close() }()
	address := url.URL{Scheme: "postgres", User: url.UserPassword("localcell", pg.start.password), Path: "/" + localDatabaseName,
		RawQuery: url.Values{"host": {filepath.Dir(updatePGSocketPath(directory))}, "sslmode": {"disable"}, "role": {"witself_sync_owner"}}.Encode()}
	db, err := sql.Open("pgx", address.String())
	if err != nil {
		t.Fatal("could not open the private predecessor database")
	}
	defer func() { _ = db.Close() }()
	files, err := fs.Sub(store.MigrationFiles(), "migrations")
	updateHoldCheck(t, err)
	for _, ledger := range []struct {
		files   fs.FS
		version int
		options []goose.ProviderOption
	}{
		{files, source.Core, nil},
		{os.DirFS(filepath.Join("..", "store", "sync_migrations")), source.Sync,
			[]goose.ProviderOption{goose.WithTableName("witself_sync_schema_version")}},
	} {
		provider, err := goose.NewProvider(goose.DialectPostgres, db, ledger.files,
			append(ledger.options, goose.WithDisableGlobalRegistry(true), goose.WithLogger(goose.NopLogger()))...)
		updateHoldCheck(t, err)
		if _, err := provider.UpTo(pg.ctx, int64(ledger.version)); err != nil {
			t.Fatal("could not apply the predecessor's files")
		}
	}
	admin = updateSQLNativeBootstrap(pg.ctx, t, pg.start, pg.process, pg.socketDir)
	updateSQLNativeExec(pg.ctx, t, admin, "INSERT INTO public.accounts(id,is_default,display_name) VALUES ('account',true,'migration fixture')")
	closeUpdateSQLNativeBootstrap(pg.ctx, t, admin)
}

func admittedMigrationAttemptFixturePair(prep updatePreparation, plan updatePlan, target update.Set, approval string) (update.Pair, update.Reason) {
	entry := update.Pair{Source: update.Set(plan.Source), Target: target, OldestSourceSequence: plan.Source.Sequence,
		Platform: plan.Platform, EligibleSourceSchemas: []update.Schemas{plan.SchemaFrom}, TargetSchemas: plan.SchemaTo,
		PostgreSQLMajor: 16, LayoutVersion: prep.Owner.LayoutVersion, PrincipalLayoutVersion: prep.Owner.PrincipalLayoutVersion,
		MigrationDigest: approval}
	return update.AdmitPair([]update.Pair{entry}, update.Observed{Source: entry.Source, Target: target, Platform: entry.Platform,
		InstalledSchemas: plan.SchemaFrom, SourcePostgreSQL: plan.SourcePostgreSQL, TargetPostgreSQL: plan.TargetPostgreSQL,
		LayoutVersion: entry.LayoutVersion, PrincipalLayoutVersion: entry.PrincipalLayoutVersion, RunningRelease: "dev"})
}

func settleMigrationAttemptFixture(t *testing.T, f updateProgressFixture, subject updateTxnSubject) updateProgressObservation {
	t.Helper()
	seen, _, err := f.cell.settleUpdateProgress(t.Context(), f.hold, updateLogObserve(t, f.cell), subject, &f.updateStore)
	updateHoldCheck(t, err)
	return seen
}

func (f migrationAttemptFixture) permits(t *testing.T) map[string]updatePermitObservation {
	t.Helper()
	permits, err := readUpdatePermits(f.ctx, f.store.scope.Root, f.start.intent.Scope)
	updateHoldCheck(t, err)
	return permits
}

func (f migrationAttemptFixture) assertLogUnchanged(t *testing.T, before string) {
	t.Helper()
	if updateLogContents(t, f.store.cell.path(repairLog)) != before {
		t.Fatal("held attempt wrote the progress log")
	}
}

func (f migrationAttemptFixture) priorMigrator(t *testing.T, want updatePermitState) {
	t.Helper()
	intent := f.process.intent
	intent.Role, intent.Number = probe.MigratorRole, 0
	intent.Program, intent.ProgramDigest = f.input.server.path, f.input.server.digest
	intent.Attempt = "attempt_bbbbbbbbbbbbbbbb"
	cmd := exec.CommandContext(f.ctx, "/bin/sleep", "10")
	cmd.Env = []string{}
	updateHoldCheck(t, cmd.Start())
	birth, alive, err := processIdentity(cmd.Process.Pid)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if err != nil || !alive {
		t.Fatal("fixture could not measure the departed launcher's birth")
	}
	intent.ParentPID, intent.ParentIdentity = cmd.Process.Pid, birth
	updateHoldCheck(t, f.store.beginUpdatePermit(f.ctx, intent))
	if want >= updatePermitBound {
		raw := updateEvidenceTestJSON(t, intent)
		binding, err := f.store.writeUpdatePermit(f.ctx, intent, updatePermitBinding{Intent: updateProgressDigest(raw), PID: cmd.Process.Pid, Identity: birth})
		updateHoldCheck(t, err)
		if want == updatePermitPermitted {
			_, err = f.store.writeUpdatePermit(f.ctx, intent, updatePermitPermission{Binding: binding})
			updateHoldCheck(t, err)
		}
	}
	if p := f.permits(t)[intent.Attempt]; p.State != want {
		t.Fatal("prior migrator did not have the requested permit state")
	}
}

func (f *migrationAttemptFixture) addMigrationEvidence(t *testing.T, visible, complete bool) {
	t.Helper()
	event := f.progress.events[11]
	line := progressTestLine(event)
	f.progress.seed(t, event, line, visible)
	if complete {
		repairSeed(t, f.store.cell, f.prefix+line)
	}
	f.input.progress = settleMigrationAttemptFixture(t, f.progress, f.input.subject)
}

func TestUpdateMigrationAttemptHeldAdmission(t *testing.T) {
	rows := []struct {
		name   string
		change func(*testing.T, *migrationAttemptFixture)
	}{
		{"generation_issuance", func(_ *testing.T, f *migrationAttemptFixture) { f.store.issued++ }},
		{"operation_issuance", func(_ *testing.T, f *migrationAttemptFixture) { f.store.operation = "" }},
		{"reopened_store", func(t *testing.T, f *migrationAttemptFixture) {
			s := heldUpdateStoreFixture(t, f.store.cell, f.store.hold)
			s, err := s.underUpdateColdSource(*f.store.cold)
			updateHoldCheck(t, err)
			f.store = s
		}},
		{"prior_intent", func(t *testing.T, f *migrationAttemptFixture) { f.priorMigrator(t, updatePermitIntentOnly) }},
		{"prior_binding", func(t *testing.T, f *migrationAttemptFixture) { f.priorMigrator(t, updatePermitBound) }},
		{"prior_departed_permission", func(t *testing.T, f *migrationAttemptFixture) { f.priorMigrator(t, updatePermitPermitted) }},
		{"abort", func(t *testing.T, f *migrationAttemptFixture) {
			p := f.input.prep
			decision := updateAbortDecision{Operation: p.OperationID, Generation: p.Initial.Counter, Events: 11,
				Selected: f.input.plan.SourceGeneration, Revision: p.StopEpoch + 1, Reason: updateAbortFailedStep}
			updateHoldCheck(t, os.WriteFile(filepath.Join(f.progress.dir, updateAbortName), updateDisposalRecordBytes(decision), 0o600))
		}},
		{"abort_uncertain", func(t *testing.T, f *migrationAttemptFixture) {
			updateHoldCheck(t, os.WriteFile(filepath.Join(f.progress.dir, updateAbortName), []byte("{"), 0o600))
		}},
		{"terminal", func(t *testing.T, f *migrationAttemptFixture) {
			p := f.input.prep
			record := updateTerminalRecord{Version: 1, Operation: p.OperationID, Direction: updateTerminalAborted, Events: 11,
				Last: f.input.progress.progress.head.id, Generation: p.Initial.Counter, Data: p.Initial.Data, Writer: p.Witness, At: time.Now().UTC()}
			updateHoldCheck(t, os.WriteFile(filepath.Join(f.progress.dir, "terminal.json"), updateEvidenceTestJSON(t, record), 0o600))
		}},
		{"terminal_uncertain", func(t *testing.T, f *migrationAttemptFixture) {
			updateHoldCheck(t, os.WriteFile(filepath.Join(f.progress.dir, "terminal.json"), []byte("{"), 0o600))
		}},
		{"orphan_12", func(t *testing.T, f *migrationAttemptFixture) { f.addMigrationEvidence(t, false, false) }},
		{"proposed_12", func(t *testing.T, f *migrationAttemptFixture) { f.addMigrationEvidence(t, true, false) }},
		{"complete_12", func(t *testing.T, f *migrationAttemptFixture) { f.addMigrationEvidence(t, true, true) }},
		{"unsettled_observation", func(_ *testing.T, f *migrationAttemptFixture) {
			f.input.progress.progress.tail = updateTxnTailObserved
		}},
		{"bad_tail", func(t *testing.T, f *migrationAttemptFixture) {
			repairSeed(t, f.store.cell, f.prefix+"{")
		}},
		{"fence_time", func(t *testing.T, f *migrationAttemptFixture) {
			fence := f.input.prep.Fence
			fence.Since = fence.Since.Add(time.Second)
			updateHoldCheck(t, os.WriteFile(f.store.cell.path("journal", "maintenance.json"), updateMaintenanceBytes(fence), 0o600))
		}},
		{"candidate", func(_ *testing.T, f *migrationAttemptFixture) {
			f.input.start.intent.Scope.Candidate = "different-candidate"
		}},
		{"postmaster_attempt", func(_ *testing.T, f *migrationAttemptFixture) {
			f.input.postmaster.Attempt = "attempt_bbbbbbbbbbbbbbbb"
		}},
		{"postmaster_pid", func(_ *testing.T, f *migrationAttemptFixture) { f.input.postmaster.PID++ }},
		{"postmaster_birth", func(_ *testing.T, f *migrationAttemptFixture) { f.input.postmaster.Identity += "-different" }},
		{"publication", func(_ *testing.T, f *migrationAttemptFixture) { f.store.hold.MarkPublicationUnproved() }},
		{"lost_hold", func(t *testing.T, f *migrationAttemptFixture) {
			name := f.store.cell.path(updateHoldRunFile)
			old := name + ".old"
			updateHoldCheck(t, os.Rename(name, old))
			t.Cleanup(func() { updateHoldCheck(t, os.Rename(old, name)) })
			updateHoldCheck(t, os.WriteFile(name, nil, 0o600))
			t.Cleanup(func() { updateHoldCheck(t, os.Remove(name)) })
		}},
		{"other_pair_release", func(t *testing.T, f *migrationAttemptFixture) {
			target := f.input.pair.Target
			target.Tag = "v-other"
			var reason update.Reason
			f.input.pair, reason = admittedMigrationAttemptFixturePair(f.input.prep, f.input.plan, target, "")
			if reason != update.ReasonAllowed {
				t.Fatal("changed release was not independently admissible")
			}
		}},
		{"other_pair_approval", func(t *testing.T, f *migrationAttemptFixture) {
			var reason update.Reason
			f.input.pair, reason = admittedMigrationAttemptFixturePair(f.input.prep, f.input.plan,
				f.input.pair.Target, update.Digest([]byte("another approval")))
			if reason != update.ReasonAllowed {
				t.Fatal("changed approval was not independently admissible")
			}
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			f := newMigrationAttemptFixture(t, "")
			row.change(t, &f)
			before := updateLogContents(t, f.store.cell.path(repairLog))
			count := len(f.permits(t))
			_, err := f.store.runUpdateMigrationAttempt(f.ctx, f.input)
			if err == nil || len(f.permits(t)) != count {
				t.Fatal("held refusal reached the launcher or admitted a restricted attempt")
			}
			f.assertLogUnchanged(t, before)
		})
	}
}

func (f migrationAttemptFixture) setAction(t *testing.T, action migrationAttemptActionFixture) {
	t.Helper()
	updateHoldCheck(t, os.WriteFile(filepath.Join(f.progress.dir, migrationAttemptAction), updateEvidenceTestJSON(t, action), 0o600))
}

func (f migrationAttemptFixture) checkPasswords(t *testing.T, err error) {
	t.Helper()
	passwords := []string{migrationAttemptPass, f.start.password,
		base64.StdEncoding.EncodeToString([]byte(migrationAttemptPass)),
		base64.StdEncoding.EncodeToString([]byte(f.start.password))}
	for _, password := range passwords {
		if err != nil && strings.Contains(err.Error(), password) {
			t.Fatal("migration attempt exposed a fixture credential in its error")
		}
	}
	updateHoldCheck(t, filepath.WalkDir(f.progress.dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == filepath.Dir(f.copyDir) {
			return filepath.SkipDir
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, password := range passwords {
			if bytes.Contains(raw, []byte(password)) {
				return errors.New("migration attempt exposed a fixture credential in a record or ordinary log")
			}
		}
		return nil
	}))
}

func (f migrationAttemptFixture) assertOneMigrationPermit(t *testing.T, state updatePermitState) updatePermitObservation {
	t.Helper()
	permits := f.permits(t)
	if len(permits) != 2 {
		t.Fatal("attempt did not leave exactly one postmaster and one migrator record")
	}
	for attempt, permit := range permits {
		if attempt == f.start.intent.Attempt {
			continue
		}
		if permit.State != state || permit.Intent.Role != probe.MigratorRole || permit.Intent.Number != 0 ||
			permit.Intent.Program != f.input.server.path || permit.Intent.ProgramDigest != f.input.server.digest {
			t.Fatal("migrator record does not describe the requested attempt")
		}
		return permit
	}
	t.Fatal("no migrator permit found")
	return updatePermitObservation{}
}

func testCloseMigrationAttempt(t *testing.T, result updateMigrationAttempt) {
	t.Helper()
	if result.migrator.Handle != nil {
		t.Cleanup(func() { updateHoldCheck(t, result.migrator.Handle.Close()) })
	}
	if result.line.line != nil {
		t.Cleanup(func() { result.line.closeUpdateMigrationLine() })
	}
}

func TestUpdateMigrationAttemptSingleTurn(t *testing.T) {
	t.Run("pre_intent_failure_survives_copy", func(t *testing.T) {
		f := newMigrationAttemptFixture(t, "")
		f.setAction(t, migrationAttemptActionFixture{})
		copied := f.store
		bad := f.input
		bad.password = ""
		_, err := f.store.runUpdateMigrationAttempt(f.ctx, bad)
		if err == nil || len(f.permits(t)) != 1 {
			t.Fatal("bad credential did not stop the first turn before intent")
		}
		_, err = copied.runUpdateMigrationAttempt(f.ctx, f.input)
		if err == nil || len(f.permits(t)) != 1 {
			t.Fatal("copied store obtained a second turn with no migrator record")
		}
		f.assertLogUnchanged(t, f.prefix)
		f.checkPasswords(t, err)
	})

	t.Run("parallel_copies", func(t *testing.T) {
		f := newMigrationAttemptFixture(t, "")
		f.setAction(t, migrationAttemptActionFixture{})
		type attempt struct {
			result updateMigrationAttempt
			err    error
		}
		responses := make(chan attempt, 2)
		start := make(chan struct{})
		for range 2 {
			go func(s updateStore) {
				<-start
				result, err := s.runUpdateMigrationAttempt(f.ctx, f.input)
				responses <- attempt{result, err}
			}(f.store)
		}
		close(start)
		successes := 0
		for range 2 {
			response := <-responses
			testCloseMigrationAttempt(t, response.result)
			if response.err == nil {
				successes++
			}
			f.checkPasswords(t, response.err)
		}
		if successes != 1 {
			t.Fatal("concurrent copies did not get exactly one answer")
		}
		f.assertOneMigrationPermit(t, updatePermitPermitted)
		f.assertLogUnchanged(t, f.prefix)
	})
}

func TestUpdateMigrationAttemptSocketIdentity(t *testing.T) {
	for _, row := range []string{"directory_identity_as_socket", "replacement_directory", "replacement_node", "sql_start"} {
		t.Run(row, func(t *testing.T) {
			f := newMigrationAttemptFixture(t, "")
			f.setAction(t, migrationAttemptActionFixture{})
			switch row {
			case "directory_identity_as_socket":
				var d unix.Stat_t
				updateHoldCheck(t, unix.Stat(f.socketDir, &d))
				f.input.incarnation.Socket = updatePGSocketID{device: uint64(d.Dev), inode: d.Ino}
			case "replacement_directory":
				old := f.socketDir + ".old"
				updateHoldCheck(t, os.Rename(f.socketDir, old))
				t.Cleanup(func() { updateHoldCheck(t, os.Rename(old, f.socketDir)) })
				updateHoldCheck(t, os.Mkdir(f.socketDir, 0o700))
				t.Cleanup(func() { updateHoldCheck(t, os.Remove(f.socketDir)) })
			case "replacement_node":
				node := filepath.Join(f.socketDir, updatePGSocketName)
				old := node + ".old"
				updateHoldCheck(t, os.Rename(node, old))
				t.Cleanup(func() { updateHoldCheck(t, os.Rename(old, node)) })
				dir, err := openUpdatePGDir(unix.AT_FDCWD, f.socketDir)
				updateHoldCheck(t, err)
				t.Cleanup(func() { updateHoldCheck(t, dir.Close()) })
				fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
				updateHoldCheck(t, err)
				t.Cleanup(func() { updateHoldCheck(t, unix.Close(fd)) })
				updateHoldCheck(t, unix.Bind(fd, &unix.SockaddrUnix{Name: updatePGSocketPath(dir)}))
				t.Cleanup(func() { updateHoldCheck(t, os.Remove(node)) })
				updateHoldCheck(t, os.Chmod(node, 0o700))
			case "sql_start":
				f.input.incarnation.Started++
			}
			result, err := f.store.runUpdateMigrationAttempt(f.ctx, f.input)
			testCloseMigrationAttempt(t, result)
			if err == nil || len(f.permits(t)) != 1 {
				t.Fatal("unproved socket or postmaster identity reached launch")
			}
			f.assertLogUnchanged(t, f.prefix)
		})
	}
}

func TestUpdateMigrationAttemptExchange(t *testing.T) {
	for _, row := range []struct {
		name, mode             string
		approval               string
		wait, delay, exitDelay time.Duration
		caller                 time.Duration
		earlierSync            bool
		answer                 bool
		naturalExitOK          bool
	}{
		{name: "no_op", answer: true, naturalExitOK: true},
		{name: "equal_approved_repairs", approval: update.Digest([]byte("fixture repairs approval")), answer: true, naturalExitOK: true},
		{name: "approved_sync_range", earlierSync: true, answer: true, naturalExitOK: true},
		{name: "answer_after_delivery", mode: "delay_answer", delay: 5500 * time.Millisecond, answer: true, naturalExitOK: true},
		{name: "earlier_caller_deadline", caller: 9 * time.Second, answer: true, naturalExitOK: true},
		{name: "answer_before_deadline_and_exit_after", mode: "delay_answer", caller: 7 * time.Second, delay: 2 * time.Second, exitDelay: 7 * time.Second, answer: true, naturalExitOK: true},
		{name: "eof", mode: "eof"},
		{name: "exit_zero_without_answer", mode: "exit_zero"},
		{name: "answer_timeout", mode: "delay_answer", wait: 900 * time.Millisecond, delay: 2 * time.Second},
		{name: "nonzero_after_answer", mode: "nonzero_after_answer", answer: true},
		{name: "signal_after_answer", mode: "signal_after_answer", answer: true},
		{name: "wrong_credential"},
		{name: "closed_child_endpoint", mode: "closed_child_endpoint"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newMigrationAttemptFixtureWithRange(t, row.approval, row.earlierSync)
			f.setAction(t, migrationAttemptActionFixture{row.mode, row.delay, row.exitDelay})
			if row.name == "wrong_credential" {
				f.input.password = "different-fixture-credential"
			}
			if row.wait != 0 {
				f.input.wait = row.wait
			}
			ctx := f.ctx
			if row.caller != 0 {
				work, cancel := context.WithTimeout(ctx, row.caller)
				defer cancel()
				ctx = WithUpdateOperation(work, f.ctx)
			}
			before := time.Now()
			result, err := f.store.runUpdateMigrationAttempt(ctx, f.input)
			after := time.Now()
			testCloseMigrationAttempt(t, result)
			if (err == nil) != row.answer {
				t.Fatal("exchange did not distinguish its expected answer from EOF or failure")
			}
			permit := f.assertOneMigrationPermit(t, updatePermitPermitted)
			if err == nil {
				f.checkExchange(ctx, t, result, permit, before, after)
				if err := result.migrator.waitUpdateNaturalExit(f.ctx); (err == nil) != row.naturalExitOK {
					t.Fatal("the caller's retained launch did not report the distinct natural-exit outcome")
				}
				if row.exitDelay != 0 && ctx.Err() == nil {
					t.Fatal("the fixture exited before the original answer deadline")
				}
			} else if result.migrator.Handle != nil || result.line.line != nil {
				t.Fatal("failed exchange returned a retained handle or endpoint")
			}
			if row.mode == "delay_answer" && !row.answer {
				if _, err := os.Stat(filepath.Join(f.progress.dir, migrationAttemptSQL)); err != nil {
					t.Fatal("timeout occurred before the otherwise valid grant reached SQL")
				}
			}
			_, retryErr := f.store.runUpdateMigrationAttempt(f.ctx, f.input)
			if retryErr == nil || f.assertOneMigrationPermit(t, updatePermitPermitted) != permit {
				t.Fatal("retry changed the first attempt after the exchange ended")
			}
			f.assertLogUnchanged(t, f.prefix)
			f.checkPasswords(t, err)
		})
	}
}

func (f migrationAttemptFixture) checkExchange(ctx context.Context, t *testing.T, result updateMigrationAttempt, permit updatePermitObservation, before, after time.Time) {
	t.Helper()
	m := result.migrator
	if m.Handle == nil || result.line.line == nil || result.postmaster.Handle != f.process.Handle ||
		result.postmaster.Attempt != f.process.Attempt || m.Attempt != permit.Intent.Attempt || m.PID != permit.Binding.PID ||
		m.Identity != permit.Binding.Identity || m.Attempt == f.process.Attempt {
		t.Fatal("answer did not retain the two launches and their resources")
	}
	fds := []unix.PollFd{{Fd: int32(m.Handle.Fd()), Events: unix.POLLIN}}
	if _, err := unix.Poll(fds, 0); err != nil || fds[0].Revents&unix.POLLNVAL != 0 {
		t.Fatal("caller did not receive an open migrator pidfd")
	}
	var d unix.Stat_t
	updateHoldCheck(t, unix.Stat(f.socketDir, &d))
	var got migrationAttemptChildReading
	raw, err := os.ReadFile(filepath.Join(f.progress.dir, migrationAttemptSQL))
	updateHoldCheck(t, err)
	if json.Unmarshal(raw, &got) != nil {
		t.Fatal("child did not report an actual SQL connection")
	}
	r := result.order
	approval := f.input.plan.Migration.Digest
	if f.input.plan.Migration.None {
		approval = update.MigrationNone
	}
	if got.Order != r || r.From != f.input.plan.SchemaFrom || r.To != f.input.plan.SchemaTo || r.Approval != approval ||
		r.Marker != updateSQLMarker(f.start.intent.Scope) || r.Account != f.input.plan.Account || r.PostmasterStart != f.inc.Started ||
		result.answer.Binding != r.Binding || result.answer.MigrationRange != r.MigrationRange || result.answer.PostmasterStart != r.PostmasterStart ||
		result.answer.Account != update.MigrationAccountFingerprint(r.Account) || result.answer.BackendPID != got.Backend || got.PID != m.PID ||
		got.Group != m.PID || got.Argv0 != f.store.cell.path(f.input.server.path) {
		t.Fatal("child answer did not bind the planned range, account, postmaster and order")
	}
	scope := f.start.intent.Scope
	if got.Binding != m.proofBinding || got.Binding.Attempt != m.Attempt || !strings.HasPrefix(got.Binding.Challenge, "challenge_") ||
		got.Binding.Installation != scope.Installation || got.Binding.Operation != scope.Operation || got.Binding.Generation != uint64(scope.Generation) ||
		got.Binding.Process.Role != probe.MigratorRole || got.Binding.Process.Instance != m.Attempt ||
		got.Binding.Process.Image != update.Digest([]byte(f.input.server.path+"\x00"+f.input.server.digest)) ||
		got.Binding.Candidate.Identity != f.start.intent.Scope.Candidate || got.Binding.Candidate.Role != "witself_sync_migrator" ||
		got.Binding.Candidate.Database != localDatabaseName || string(got.Binding.Candidate.Marker) != r.Marker ||
		got.Binding.Candidate.DefaultAccount != r.Account || !got.CredentialOK ||
		got.Connection.Directory != f.socketDir || got.Connection.Device != uint64(d.Dev) || got.Connection.Inode != d.Ino ||
		got.Connection.Socket != updatePGSocketName || got.Connection.PostmasterPID != f.process.PID ||
		got.Connection.PostmasterCreation != f.inc.Birth || got.Connection.PostmasterStart != f.inc.Started ||
		filepath.Join(f.store.scope.Root, permit.Intent.Endpoint) != f.socketDir {
		t.Fatal("actual launcher and restricted reader did not use the original candidate and physical connection facts")
	}
	deadline, bounded := ctx.Deadline()
	limit := f.store.cell.cfg.Timeout + f.input.wait
	if bounded && deadline.Before(before.Add(limit)) {
		if !got.Deadline.Equal(deadline) {
			t.Fatal("order did not use the earlier caller deadline")
		}
	} else if got.Deadline.Before(before.Add(limit)) || got.Deadline.After(after.Add(limit)) {
		t.Fatal("order deadline does not span launch and the answer wait")
	}
	if !got.Hold.After(got.Deadline) {
		t.Fatal("order does not have a later hold deadline")
	}
}

func TestUpdateMigrationAttemptClockArithmetic(t *testing.T) {
	f := newMigrationAttemptFixture(t, "")
	f.setAction(t, migrationAttemptActionFixture{})
	f.input.wait = time.Duration(1<<63 - 1)
	_, err := f.store.runUpdateMigrationAttempt(f.ctx, f.input)
	if err == nil || len(f.permits(t)) != 1 {
		t.Fatal("overflowing launch and answer duration reached launch")
	}
	f.assertLogUnchanged(t, f.prefix)
}

func TestUpdateMigrationAttemptPermitCuts(t *testing.T) {
	for _, row := range []struct {
		name, leaf string
		state      updatePermitState
	}{
		{"after_binding", updatePermitFiles[1], updatePermitBound},
		{"after_permission", updatePermitFiles[2], updatePermitPermitted},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newMigrationAttemptFixture(t, "")
			f.setAction(t, migrationAttemptActionFixture{})
			original := syncUpdateStoreDirectory
			t.Cleanup(func() { syncUpdateStoreDirectory = original })
			cuts := 0
			syncUpdateStoreDirectory = func(path string) error {
				if err := original(path); err != nil {
					return err
				}
				if filepath.Base(filepath.Dir(path)) == "permits" {
					if _, err := os.Lstat(filepath.Join(path, row.leaf)); err == nil {
						cuts++
						return errors.New("fixture interrupted a persisted permit write")
					}
				}
				return nil
			}
			copied := f.store
			result, err := f.store.runUpdateMigrationAttempt(f.ctx, f.input)
			syncUpdateStoreDirectory = original
			testCloseMigrationAttempt(t, result)
			if err == nil || cuts != 1 || result.migrator.Handle != nil || result.line.line != nil {
				t.Fatal("interrupted production stage did not end its attempt and release its resources")
			}
			permit := f.assertOneMigrationPermit(t, row.state)
			_, err = copied.runUpdateMigrationAttempt(f.ctx, f.input)
			if err == nil || f.assertOneMigrationPermit(t, row.state) != permit {
				t.Fatal("copied store repeated the interrupted permit publication")
			}
			if _, err := os.Stat(filepath.Join(f.progress.dir, migrationAttemptSQL)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("interrupted permit publication reached SQL")
			}
			f.assertLogUnchanged(t, f.prefix)
			f.checkPasswords(t, err)
		})
	}
}

func TestUpdateMigrationHeldProgressExactEventCount(t *testing.T) {
	f := newUpdateProgressFixture(t)
	for _, event := range f.events[:11] {
		updateHoldCheck(t, f.append(t, event, progressTestLine(event)))
	}
	prep, plan, err := f.readUpdatePreparationSet(t.Context(), f.dir)
	updateHoldCheck(t, err)
	subject := f.events[0].subject
	seen := settleMigrationAttemptFixture(t, f, subject)
	updateHoldCheck(t, f.checkHeldUpdatePrefix(t.Context(), prep, plan, subject, seen, 11))
	if f.checkHeldUpdatePrefix(t.Context(), prep, plan, subject, seen, 12) == nil {
		t.Fatal("shared held guard treated event 11 as event 12")
	}
	updateHoldCheck(t, f.append(t, f.events[11], progressTestLine(f.events[11])))
	if f.checkHeldUpdatePrefix(t.Context(), prep, plan, subject, seen, 11) == nil {
		t.Fatal("shared held guard accepted a stale settled prefix after event 12")
	}
	head12 := settleMigrationAttemptFixture(t, f, subject)
	updateHoldCheck(t, f.checkHeldUpdatePrefix(t.Context(), prep, plan, subject, head12, 12))
	for _, name := range []string{".pending-" + updateAbortName, ".pending-terminal.json"} {
		t.Run(name, func(t *testing.T) {
			pending := filepath.Join(f.dir, name)
			updateHoldCheck(t, os.WriteFile(pending, []byte("{"), 0o600))
			t.Cleanup(func() { updateHoldCheck(t, os.Remove(pending)) })
			if f.checkHeldUpdatePrefix(t.Context(), prep, plan, subject, head12, 12) == nil {
				t.Fatal("shared held guard accepted an uncertain decision")
			}
		})
	}
}

func TestAppendHeldUpdateEventCanonicalProgress(t *testing.T) {
	f := newUpdateProgressFixture(t)
	for _, event := range f.events[:11] {
		updateHoldCheck(t, f.append(t, event, progressTestLine(event)))
	}
	head := f.events[10].link
	subject := f.events[10].subject
	for _, expected := range f.events[11:16] {
		number := expected.link.revision
		kind, body := progressTestBody(number)
		suppliedKind := kind
		if body == nil {
			suppliedKind = ""
		}
		previous := head
		updateHoldCheck(t, f.appendHeldUpdateEvent(t.Context(), subject, &head, expected.state, expected.kind, suppliedKind, body))
		log, err := f.cell.readUpdateLog(t.Context())
		updateHoldCheck(t, err)
		seen, err := f.cell.observeUpdateProgress(t.Context(), log, subject)
		updateHoldCheck(t, err)
		event := seen.progress.entries[number-1]
		if head != event.link || event.link.revision != number || event.link.id == expected.link.id ||
			event.previous != previous || event.state != expected.state || event.kind != expected.kind {
			t.Fatalf("event %d did not extend the preceding event with a fresh identity", number)
		}
		var proof updateProgressProof
		_, err = readUpdateProgressRecord(t.Context(), f.path("proof", int(number)), &proof)
		updateHoldCheck(t, err)
		if proof.Kind != kind || !bytes.Equal(proof.Body, body) || (body == nil && proof.Body != nil) {
			t.Fatalf("event %d did not carry the supplied evidence", number)
		}
		line := log.lines[number-1]
		if !strings.HasSuffix(line, "\n") || strings.ContainsRune(line, '\r') || !strings.HasSuffix(strings.TrimSuffix(line, "\n"), `Z"}`) {
			t.Fatalf("event %d did not have a UTC line ending in one LF", number)
		}
	}
}

func TestUpdateMigrationTurnOneAcquisition(t *testing.T) {
	s := newUpdateStoreFixture(t)
	results := make(chan bool, 2)
	start := make(chan struct{})
	for range 2 {
		go func(acquisition updateStore) {
			<-start
			results <- acquisition.hold.takeUpdateMigrationTurn()
		}(s)
	}
	close(start)
	if first, second := <-results, <-results; first == second {
		t.Fatal("copies of one acquisition did not share exactly one migration turn")
	}
}

func TestUpdateMigrationJoinPublishesMeasuredAttempt(t *testing.T) {
	versions := store.MigrationVersions{Core: store.SchemaVersion(), Sync: store.SyncSchemaVersion()}
	equal, err := store.DescribeMigration(versions, versions)
	updateHoldCheck(t, err)
	for _, row := range []struct {
		name        string
		approval    string
		earlierSync bool
		action      migrationAttemptActionFixture
		wait        time.Duration
	}{
		{name: "approved_no_op", action: migrationAttemptActionFixture{Mode: "execute_candidate"}},
		{name: "approved_sync_range", earlierSync: true},
		{name: "equal_approved_repairs", approval: equal.Digest, action: migrationAttemptActionFixture{Mode: "execute_candidate"}},
		{name: "exit_uses_its_own_wait", action: migrationAttemptActionFixture{Mode: "delay_answer", Delay: time.Second, ExitDelay: 5 * time.Second}, wait: 4 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newMigrationAttemptFixtureWithRange(t, row.approval, row.earlierSync)
			f.setAction(t, row.action)
			if row.wait != 0 {
				f.input.wait = row.wait
			}
			started := time.Now()
			login, err := f.store.runUpdateMigration(WithUpdateOperation(f.ctx, f.ctx), f.input)
			updateHoldCheck(t, err)
			f.checkMigrationJoinLogin(t, login, started, time.Now())

			permit := f.assertOneMigrationPermit(t, updatePermitPermitted)
			var reading migrationAttemptChildReading
			raw, err := os.ReadFile(filepath.Join(f.progress.dir, migrationAttemptSQL))
			updateHoldCheck(t, err)
			updateHoldCheck(t, json.Unmarshal(raw, &reading))
			wantMeasurement := updateEvidenceTestJSON(t, struct {
				Version int `json:"version"`
				update.MigrationAnswer
			}{1, reading.Answer})
			seen, err := f.progress.observe(t)
			updateHoldCheck(t, err)
			event := seen.progress.entries[11]
			if seen.progress.head != event.link || event.link.revision != 12 || event.link.id == event.previous.id ||
				event.previous != f.input.progress.progress.head || event.state != updateMigrating || event.kind != updateTxnCompleted {
				t.Fatal("event 12 did not complete the authenticated event 11")
			}
			var proof updateProgressProof
			_, err = readUpdateProgressRecord(f.ctx, f.progress.path("proof", 12), &proof)
			updateHoldCheck(t, err)
			var measured struct {
				Version    int    `json:"version"`
				Postmaster string `json:"postmaster"`
				Migrator   string `json:"migrator"`
				Measured   []byte `json:"measured"`
			}
			updateHoldCheck(t, json.Unmarshal(proof.Body, &measured))
			if proof.Kind != "migration-measured" || measured.Version != 1 ||
				measured.Postmaster != f.process.Attempt || measured.Migrator != permit.Intent.Attempt ||
				!bytes.Equal(measured.Measured, wantMeasurement) ||
				bytes.Contains(proof.Body, []byte(login.password)) {
				t.Fatal("published measurement differs from the completed launch and received answer")
			}
			f.checkPasswords(t, nil)
			retry, err := f.store.runUpdateMigration(f.ctx, f.input)
			if err == nil || retry != (updateMigrationProofLogin{}) || f.assertOneMigrationPermit(t, updatePermitPermitted) != permit {
				t.Fatal("completed publication permitted a second migration")
			}
		})
	}
}

func (f migrationAttemptFixture) checkMigrationJoinLogin(t *testing.T, login updateMigrationProofLogin, started, finished time.Time) {
	t.Helper()
	lifetime := 10 * time.Minute
	if login.password == "" || login.expires.Location() != time.UTC ||
		login.expires.Nanosecond()%int(time.Microsecond) != 0 ||
		login.expires.Before(started.Add(lifetime).Truncate(time.Microsecond)) ||
		login.expires.After(finished.Add(lifetime)) {
		t.Fatal("the returned health login has an incorrect lifetime")
	}
	admin := updateSQLNativeBootstrap(f.ctx, t, f.start, f.process, f.socketDir)
	if !updateProofBool(f.ctx, admin, `SELECT rolcanlogin AND rolvaliduntil=$1::timestamptz
 FROM pg_catalog.pg_roles WHERE rolname=$2::name`, []byte(login.expires.Format(time.RFC3339Nano)), []byte(updateProofRole)) {
		t.Fatal("the retained expiry differs from PostgreSQL's actual login expiry")
	}
	closeUpdateSQLNativeBootstrap(f.ctx, t, admin)
	proof, err := connectUpdateProofNative(f.ctx, f.socketDir, f.process, login.password)
	if err != nil {
		t.Fatal("the returned health login did not authenticate against the original postmaster")
	}
	closeUpdateSQLNativeBootstrap(f.ctx, t, proof)
}

func TestUpdateMigrationJoinRefusesBeforePublication(t *testing.T) {
	for _, row := range []struct {
		name      string
		action    migrationAttemptActionFixture
		loginFail bool
		cause     error
	}{
		{name: "exit_zero_without_answer", action: migrationAttemptActionFixture{Mode: "exit_zero"}, cause: errUpdateMigration},
		{name: "eof", action: migrationAttemptActionFixture{Mode: "eof"}, cause: errUpdateMigration},
		{name: "answer_then_nonzero", action: migrationAttemptActionFixture{Mode: "nonzero_after_answer"}, cause: errUpdateMigration},
		{name: "answer_then_signal", action: migrationAttemptActionFixture{Mode: "signal_after_answer"}, cause: errUpdateMigration},
		{name: "answer_then_timeout", action: migrationAttemptActionFixture{ExitDelay: 8 * time.Second}, cause: errUpdateMigration},
		{name: "zero_backend", action: migrationAttemptActionFixture{Mode: "zero_backend"}, cause: errUpdateMigration},
		{name: "oversize_backend", action: migrationAttemptActionFixture{Mode: "oversize_backend"}, cause: errUpdateMigration},
		{name: "negative_repairs", action: migrationAttemptActionFixture{Mode: "negative_repairs"}, cause: errUpdateMigration},
		{name: "unapproved_repairs", action: migrationAttemptActionFixture{Mode: "unapproved_repairs"}, cause: errUpdateMigration},
		{name: "login_failure", loginFail: true, cause: errUpdateProofRole},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newMigrationAttemptFixture(t, "")
			f.setAction(t, row.action)
			if row.name == "answer_then_timeout" {
				f.store.cell.cfg.Timeout = 4 * time.Second
			}
			if row.loginFail {
				admin := updateSQLNativeBootstrap(f.ctx, t, f.start, f.process, f.socketDir)
				updateSQLNativeExec(f.ctx, t, admin, "CREATE ROLE "+updateProofRole+" NOLOGIN")
				closeUpdateSQLNativeBootstrap(f.ctx, t, admin)
			}
			login, err := f.store.runUpdateMigration(WithUpdateOperation(f.ctx, f.ctx), f.input)
			if !errors.Is(err, row.cause) || login != (updateMigrationProofLogin{}) {
				t.Fatal("failed migration did not refuse before handing back a health login")
			}
			_, sentErr := os.Stat(filepath.Join(f.progress.dir, migrationAttemptSent))
			withheld := row.action.Mode == "exit_zero" || row.action.Mode == "eof"
			if withheld && !errors.Is(sentErr, os.ErrNotExist) || !withheld && sentErr != nil {
				t.Fatal("the launched fixture gave a different answer disposition")
			}
			f.assertLogUnchanged(t, f.prefix)
			for _, kind := range []string{"proof", "event"} {
				if _, err := os.Stat(f.progress.path(kind, 12)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("a failed step reached event 12 publication")
				}
			}
			admin := updateSQLNativeBootstrap(f.ctx, t, f.start, f.process, f.socketDir)
			if !updateProofBool(f.ctx, admin, `SELECT NOT EXISTS
 (SELECT FROM pg_catalog.pg_roles WHERE rolname=$1::name AND rolcanlogin)`, []byte(updateProofRole)) {
				t.Fatal("a failed proof created a health login")
			}
			closeUpdateSQLNativeBootstrap(f.ctx, t, admin)
			permit := f.assertOneMigrationPermit(t, updatePermitPermitted)
			_, retryErr := f.store.runUpdateMigration(f.ctx, f.input)
			if retryErr == nil || f.assertOneMigrationPermit(t, updatePermitPermitted) != permit {
				t.Fatal("a refusal allowed another migration")
			}
			f.checkPasswords(t, err)
		})
	}
}

func TestUpdateMigrationJoinPublicationCut(t *testing.T) {
	f := newMigrationAttemptFixture(t, "")
	f.setAction(t, migrationAttemptActionFixture{})
	original := syncUpdateStoreDirectory
	t.Cleanup(func() { syncUpdateStoreDirectory = original })
	cuts := 0
	syncUpdateStoreDirectory = func(dir string) error {
		if err := original(dir); err != nil {
			return err
		}
		if dir == f.progress.dir {
			if _, err := os.Stat(f.progress.path("proof", 12)); err == nil {
				cuts++
				return errors.New("fixture cut after publishing the migration proof")
			}
		}
		return nil
	}
	login, err := f.store.runUpdateMigration(WithUpdateOperation(f.ctx, f.ctx), f.input)
	syncUpdateStoreDirectory = original
	if err == nil || login != (updateMigrationProofLogin{}) || cuts != 1 || updateProcessHolds(f.ctx, f.store) {
		t.Fatal("an interrupted event 12 failed to retain publication uncertainty")
	}
	f.assertLogUnchanged(t, f.prefix)
	seen, err := f.progress.observe(t)
	updateHoldCheck(t, err)
	if seen.progress.head.revision != 11 || seen.replay.number != 12 || seen.proposed != (updateTxnEvent{}) {
		t.Fatal("the historical reader did not observe the orphan proof beside event 11")
	}
	copyStore := f.store
	_, err = copyStore.runUpdateMigration(f.ctx, f.input)
	if err == nil {
		t.Fatal("the original hold repeated an interrupted publication")
	}
	f.assertOneMigrationPermit(t, updatePermitPermitted)
}

// A single post-answer clock would end before the idle session is released.
// The real exit and the remaining idle session each fit in their own clock.
func TestUpdateMigrationJoinSeparateDepartureWindows(t *testing.T) {
	f := newMigrationAttemptFixture(t, "")
	f.store.cell.cfg.Timeout = 6 * time.Second
	f.input.wait = 4 * time.Second
	f.setAction(t, migrationAttemptActionFixture{ExitDelay: 4 * time.Second})
	idle := updateSQLNativeBootstrap(f.ctx, t, f.start, f.process, f.socketDir)
	t.Cleanup(func() { _ = idle.Close(f.ctx) })
	released := make(chan error, 1)
	releaseCtx, stop := context.WithCancel(f.ctx)
	defer stop()
	go func() {
		for {
			if _, err := os.Stat(filepath.Join(f.progress.dir, migrationAttemptSent)); err == nil {
				break
			} else if !errors.Is(err, os.ErrNotExist) {
				released <- err
				return
			}
			select {
			case <-releaseCtx.Done():
				released <- releaseCtx.Err()
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
		select {
		case <-releaseCtx.Done():
			released <- releaseCtx.Err()
		case <-time.After(7 * time.Second):
			released <- idle.Close(releaseCtx)
		}
	}()
	login, err := f.store.runUpdateMigration(WithUpdateOperation(f.ctx, f.ctx), f.input)
	stop()
	releaseErr := <-released
	updateHoldCheck(t, err)
	updateHoldCheck(t, releaseErr)
	if login.password == "" {
		t.Fatal("independent exit and session bounds did not produce a health login")
	}
}

func TestUpdateMigrationJoinMeasuresOriginalOperands(t *testing.T) {
	f := newMigrationAttemptFixture(t, update.Digest([]byte("fixture repairs approval")))
	f.setAction(t, migrationAttemptActionFixture{})
	attempt, departed, err := f.store.proveUpdateMigrationDeparture(WithUpdateOperation(f.ctx, f.ctx), f.input)
	updateHoldCheck(t, err)

	for _, row := range []struct {
		name, reason string
		change       func(*update.Pair, *update.MigrationOrder, *update.MigrationAnswer)
	}{
		{name: "original", reason: "measured_as_approved"},
		{"commitment", "migration_binding", func(_ *update.Pair, _ *update.MigrationOrder, a *update.MigrationAnswer) { a.Binding[0] ^= 1 }},
		{"admitted_digest", "migration_approval", func(p *update.Pair, _ *update.MigrationOrder, _ *update.MigrationAnswer) {
			p.MigrationDigest = update.Digest([]byte("different fixture approval"))
		}},
		{"source_core", "migration_range", func(_ *update.Pair, _ *update.MigrationOrder, a *update.MigrationAnswer) { a.From.Core-- }},
		{"source_sync", "migration_range", func(_ *update.Pair, _ *update.MigrationOrder, a *update.MigrationAnswer) { a.From.Sync-- }},
		{"target_core", "migration_range", func(_ *update.Pair, _ *update.MigrationOrder, a *update.MigrationAnswer) { a.To.Core++ }},
		{"target_sync", "migration_range", func(_ *update.Pair, _ *update.MigrationOrder, a *update.MigrationAnswer) { a.To.Sync++ }},
		{"fingerprint", "migration_account", func(_ *update.Pair, _ *update.MigrationOrder, a *update.MigrationAnswer) {
			a.Account = update.MigrationAccountFingerprint("another-fixture-account")
		}},
		{"order_start", "migration_backend", func(_ *update.Pair, o *update.MigrationOrder, _ *update.MigrationAnswer) { o.PostmasterStart++ }},
		{"answer_start", "migration_backend", func(_ *update.Pair, _ *update.MigrationOrder, a *update.MigrationAnswer) { a.PostmasterStart++ }},
		{"zero_backend", "migration_backend", func(_ *update.Pair, _ *update.MigrationOrder, a *update.MigrationAnswer) { a.BackendPID = 0 }},
		{"oversize_backend", "migration_backend", func(_ *update.Pair, _ *update.MigrationOrder, a *update.MigrationAnswer) { a.BackendPID = 1 << 31 }},
		{"valid_backend", "measured_as_approved", func(_ *update.Pair, _ *update.MigrationOrder, a *update.MigrationAnswer) { a.BackendPID = 1<<31 - 1 }},
		{"negative_repair_count", "migration_repair", func(_ *update.Pair, _ *update.MigrationOrder, a *update.MigrationAnswer) { a.Repaired = -1 }},
		{"zero_repair_count", "measured_as_approved", func(_ *update.Pair, _ *update.MigrationOrder, a *update.MigrationAnswer) { a.Repaired = 0 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			pair, order, answer := f.input.pair, attempt.order, attempt.answer
			if row.change != nil {
				row.change(&pair, &order, &answer)
			}
			measured, reason := update.MeasureMigration(pair, order, answer, departed)
			if string(reason) != row.reason || (len(measured) != 0) != (row.reason == "measured_as_approved") {
				t.Fatalf("measurement result %q, want %q", reason, row.reason)
			}
		})
	}
}

func TestUpdateMigrationJoinSettlesAdmittedPublication(t *testing.T) {
	f := newMigrationAttemptFixture(t, "")
	f.setAction(t, migrationAttemptActionFixture{})
	work, stop := context.WithCancel(f.ctx)
	defer stop()
	original := syncUpdateStoreDirectory
	t.Cleanup(func() { syncUpdateStoreDirectory = original })
	syncUpdateStoreDirectory = func(dir string) error {
		if dir == f.progress.dir {
			if _, err := os.Stat(f.progress.path("proof", 12)); err == nil {
				stop()
			}
		}
		return original(dir)
	}
	login, err := f.store.runUpdateMigration(WithUpdateOperation(work, f.ctx), f.input)
	syncUpdateStoreDirectory = original
	if err != nil || work.Err() == nil || login.password == "" || !updateProcessHolds(f.ctx, f.store) {
		t.Fatal("cancellation interrupted a publication already admitted on WORK")
	}
	seen, err := f.progress.observe(t)
	updateHoldCheck(t, err)
	if seen.progress.head.revision != 12 || seen.evidence[11].Migration == nil {
		t.Fatal("the admitted proof and event did not settle under OPERATION")
	}
}
