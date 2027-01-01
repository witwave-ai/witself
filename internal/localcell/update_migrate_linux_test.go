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
	migrationAttemptPass    = "native-migration-only-fixture-password"
)

type migrationAttemptActionFixture struct {
	Mode             string
	Delay, ExitDelay time.Duration
}

type migrationAttemptChildReading struct {
	Order        update.MigrationOrder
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
		if order.From != order.To {
			return store.RunCandidateMigration(ctx, config, store.CandidateMigration{
				Before: store.MigrationVersions(order.From), After: store.MigrationVersions(order.To),
				Digest: order.Approval, Account: order.Account, Marker: order.Marker, PostmasterStart: order.PostmasterStart,
			}, func(result store.CandidateMigrationResult) error {
				if err := reading.record(order, result.BackendPID); err != nil {
					return err
				}
				return send(update.MigrationAnswer{MigrationRange: order.MigrationRange, Account: update.MigrationAccountFingerprint(result.Account),
					BackendPID: result.BackendPID, PostmasterStart: result.PostmasterStart, Binding: order.Binding, Repaired: result.RepairRows})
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
		if err := reading.record(order, backend); err != nil {
			return err
		}
		if action.Mode == "delay_answer" {
			time.Sleep(action.Delay)
		}
		repairs := int64(0)
		if order.Approval != update.MigrationNone {
			repairs = 1
		}
		err = send(update.MigrationAnswer{MigrationRange: order.MigrationRange, Account: update.MigrationAccountFingerprint(account),
			BackendPID: backend, PostmasterStart: start, Binding: order.Binding, Repaired: repairs})
		if action.ExitDelay != 0 {
			time.Sleep(action.ExitDelay)
		}
		return err
	})
	if result == 0 && action.Mode == "nonzero_after_answer" {
		return 2
	}
	if result == 0 && action.Mode == "signal_after_answer" {
		_ = unix.Kill(os.Getpid(), unix.SIGKILL)
	}
	return result
}

func (reading migrationAttemptChildReading) record(order update.MigrationOrder, backend int64) error {
	reading.Order, reading.PID, reading.Backend = order, os.Getpid(), backend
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

func newMigrationAttemptFixtureWithRange(t *testing.T, approval string, differentCore bool) migrationAttemptFixture {
	t.Helper()
	target := update.Schemas{Core: store.SchemaVersion(), Sync: store.SyncSchemaVersion()}
	source := target
	if differentCore {
		source.Core--
		description, err := store.DescribeMigration(store.MigrationVersions(source), store.MigrationVersions(target))
		if err != nil {
			t.Fatal("fixture could not approve the latest core migration")
		}
		approval = description.Digest
	}
	pg := newUpdatePGNativeFixtureWithPlan(t, []updatePGRole{updatePGBootstrap, updatePGMigrator, updatePGProof}, func(p *updatePlan) {
		p.SchemaFrom, p.SchemaTo = source, target
		p.Migration = updatePlanMigration{None: approval == "", Digest: approval}
	})
	scope := pg.start.intent.Scope
	dir := pg.store.cell.path("journal", "updates", scope.Operation)
	prep, plan, err := pg.store.readUpdatePreparationSet(pg.ctx, dir)
	updateHoldCheck(t, err)
	pf := updateProgressFixture{updateStore: pg.store, open: journalUpdateTestOpen(scope.Operation), dir: dir,
		events: updateTxnFixture(updateTxnEventLimit).progress.entries, preparation: prep}
	subject := updateTxnSubject{plan.IntentID, updateTxnKey{scope.Installation, scope.Operation, scope.Generation}, prep.updateTxnOwner()}
	for i := range pf.events {
		pf.events[i].subject = subject
		pf.events[i].proof = ""
	}
	updateHoldCheck(t, os.WriteFile(pg.store.cell.path("journal", "maintenance.json"), updateMaintenanceBytes(prep.Fence), 0o600))
	prefix := pf.open
	for _, event := range pf.events[:11] {
		line := progressTestLine(event)
		pf.seed(t, event, line, true)
		prefix += line
	}
	repairSeed(t, pg.store.cell, prefix)
	seen := settleMigrationAttemptFixture(t, pf, subject)
	if seen.progress.head != pf.events[10].link || seen.progress.tail != updateTxnCleanTail {
		t.Fatal("fixture did not settle event 11 on the native preparation")
	}
	if differentCore {
		setupMigrationAttemptPriorLedger(t, pg, source.Core)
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

// Apply only the predecessor's core files to the empty fixture. The child
// later verifies the recorded source and moves it through the real range.
func setupMigrationAttemptPriorLedger(t *testing.T, pg updatePGNativeFixture, core int) {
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
	provider, err := goose.NewProvider(goose.DialectPostgres, db, files, goose.WithDisableGlobalRegistry(true), goose.WithLogger(goose.NopLogger()))
	updateHoldCheck(t, err)
	if _, err := provider.UpTo(pg.ctx, int64(core)); err != nil {
		t.Fatal("could not apply the predecessor's core files")
	}
	dbStore, err := store.Open(pg.ctx, address.String())
	if err != nil {
		t.Fatal("could not open the private sync predecessor")
	}
	defer dbStore.Close()
	if dbStore.MigrateSync(pg.ctx) != nil {
		t.Fatal("could not apply the fixture's sync schema")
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
		differentCore          bool
		answer                 bool
		naturalExitOK          bool
	}{
		{name: "no_op", answer: true, naturalExitOK: true},
		{name: "equal_approved_repairs", approval: update.Digest([]byte("fixture repairs approval")), answer: true, naturalExitOK: true},
		{name: "approved_core_range", differentCore: true, answer: true, naturalExitOK: true},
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
			f := newMigrationAttemptFixtureWithRange(t, row.approval, row.differentCore)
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
	updateHoldCheck(t, f.checkHeldUpdateProgress(t.Context(), prep, plan, subject, seen, 11))
	if f.checkHeldUpdateProgress(t.Context(), prep, plan, subject, seen, 12) == nil {
		t.Fatal("shared held guard treated event 11 as event 12")
	}
	updateHoldCheck(t, f.append(t, f.events[11], progressTestLine(f.events[11])))
	if f.checkHeldUpdateProgress(t.Context(), prep, plan, subject, seen, 11) == nil {
		t.Fatal("shared held guard accepted a stale settled prefix after event 12")
	}
	head12 := settleMigrationAttemptFixture(t, f, subject)
	updateHoldCheck(t, f.checkHeldUpdateProgress(t.Context(), prep, plan, subject, head12, 12))
	for _, name := range []string{".pending-" + updateAbortName, ".pending-terminal.json"} {
		t.Run(name, func(t *testing.T) {
			pending := filepath.Join(f.dir, name)
			updateHoldCheck(t, os.WriteFile(pending, []byte("{"), 0o600))
			t.Cleanup(func() { updateHoldCheck(t, os.Remove(pending)) })
			if f.checkHeldUpdateProgress(t.Context(), prep, plan, subject, head12, 12) == nil {
				t.Fatal("shared held guard accepted an uncertain decision")
			}
		})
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
