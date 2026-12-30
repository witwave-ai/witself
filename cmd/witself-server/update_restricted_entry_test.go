package main

import (
	"bytes"
	"context"
	"errors"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/update/probe"
	"github.com/witwave-ai/witself/internal/runtimeconfig"
	"github.com/witwave-ai/witself/internal/server"
	"github.com/witwave-ai/witself/internal/store"
)

type updateEntryRequest = probe.Request

func proofOrder(read func() *updateEntryRequest) func() (*probe.Request, *probe.MigrationRequest) {
	return func() (*probe.Request, *probe.MigrationRequest) { return read(), nil }
}

const updateEntryChildSelector = "WITSELF_TEST_UPDATE_ENTRY_CHILD"
const serverOrderEnv = "WITSELF_LOCALCELL_UPDATE_ORDER"
const serverOrderWord = "--localcell-update-probe"

var runUpdateEntryTestChild func(string) int

func TestUpdateRestrictedEntrySelection(t *testing.T) {
	t.Run("main", func(t *testing.T) {
		files := token.NewFileSet()
		source, err := parser.ParseFile(files, "main.go", nil, 0)
		if err != nil {
			t.Fatal("could not parse the command entry declaration")
		}
		var mainDecl *ast.FuncDecl
		for _, declaration := range source.Decls {
			if fn, ok := declaration.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "main" {
				mainDecl = fn
				break
			}
		}
		const want = `func main() {
	os.Exit(runServerEntry(readServerProgramOrder(os.Args[1:]), func() int {
		return run(os.Args[1:])
	}))
}`
		var actual bytes.Buffer
		if mainDecl == nil || format.Node(&actual, files, mainDecl) != nil || actual.String() != want {
			t.Fatal("main must immediately select the program order and pass unchanged ordinary arguments lazily")
		}
	})
	for _, row := range []struct {
		name   string
		status int
	}{{"ordinary_success", 0}, {"ordinary_nonzero", 27}} {
		t.Run(row.name, func(t *testing.T) {
			const foreignOrder = "foreign order"
			t.Setenv(serverOrderEnv, foreignOrder)
			calls := 0
			status := runServerEntry(readServerProgramOrder([]string{"--version"}), func() int {
				calls++
				if os.Getenv(serverOrderEnv) != foreignOrder {
					t.Fatal("ordinary server selection changed the foreign order")
				}
				return row.status
			})
			if calls != 1 || status != row.status {
				t.Fatalf("ordinary calls=%d status=%d, want one call and status=%d", calls, status, row.status)
			}
		})
	}
	for _, row := range []struct {
		name                     string
		change                   func(*updateEntryRequest)
		empty, wire, sendFailure bool
		wantRelease              bool
		want                     entryProbeCounts
	}{
		{name: "empty_supplier", empty: true},
		{name: "incomplete", change: func(r *updateEntryRequest) { *r = updateEntryRequest{} }},
		{name: "no_deadline", change: func(r *updateEntryRequest) { r.Deadline = time.Time{} }},
		{name: "no_acquisition", change: func(r *updateEntryRequest) { r.Acquire = nil }},
		{name: "no_channel_operation", change: func(r *updateEntryRequest) { r.Channel.SendAnswer = nil }},
		{name: "invalid_binding", want: entryProbeCounts{takes: 1}, change: func(r *updateEntryRequest) { r.Binding.Installation = "" }},
		{name: "invalid_process", change: func(r *updateEntryRequest) { r.Process = updateProbeProcess{} }},
		{name: "acquisition_failure", want: entryProbeCounts{takes: 1, acquisitions: 1}},
		{name: "send_failure", wire: true, sendFailure: true, want: entryProbeCounts{1, 1, 1, 1, 0}},
		{name: "released", wire: true, wantRelease: true, want: entryProbeCounts{1, 1, 1, 1, 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var plan []fixtureProbeStep
			if row.wire {
				plan = fixtureProbePlan()
			}
			probe := newEntryProbeFixture(t, plan)
			if row.change != nil {
				row.change(&probe.request)
			}
			probe.channel.refuseSend = row.sendFailure
			var suppliers, ordinary int
			status := runServerEntry(proofOrder(func() *updateEntryRequest {
				suppliers++
				if row.empty {
					return nil
				}
				return &probe.request
			}), func() int { ordinary++; return 27 })
			if suppliers != 1 || ordinary != 0 {
				t.Fatalf("terminal selection: suppliers=%d ordinary=%d, want 1 and 0", suppliers, ordinary)
			}
			probe.check(t, status, row.wantRelease, row.want)
		})
	}
}

func TestUpdateRestrictedServerOrderRefusal(t *testing.T) {
	for _, row := range []struct {
		name     string
		ordinary bool
	}{
		{"missing_order", false},
		{"foreign_order_with_ordinary_environment", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ordinary := newEntryOrdinaryFixture(t)
			clearServerRuntimeEnvironment(t)
			if row.ordinary {
				wire, dsn := newManagedStartupWire(t, "")
				ordinary.wire = wire
				t.Setenv("WITSELF_RUNTIME", "local")
				t.Setenv("WITSELF_LOCAL_SYNC_SCHEMA", "1")
				t.Setenv("WITSELF_LOCAL_MANAGED_PRINCIPALS", "1")
				t.Setenv("WITSELF_LOCAL_SPOOL_DIR", ordinary.spool)
				t.Setenv("WITSELF_LOCAL_SHUTDOWN_DESCRIPTOR", filepath.Join(ordinary.root, "service", "children", "server.json"))
				t.Setenv("WITSELF_DATABASE_URL", dsn)
				t.Setenv(serverOrderEnv, "foreign order")
			}
			status := captureEntryStreams(t, func() int {
				return runServerEntry(readServerProgramOrder([]string{serverOrderWord}), func() int {
					return ordinary.run(t, false)
				})
			})
			if status != 1 || ordinary.calls != 0 {
				t.Fatal("restricted server order refusal reached ordinary startup or returned a different status")
			}
			if _, present := os.LookupEnv(serverOrderEnv); present {
				t.Fatal("restricted server selection left the order in the environment")
			}
			ordinary.checkWire(t, 0, 0)
			ordinary.checkSpool(t, false)
		})
	}
}

func TestUpdateRestrictedServerMigrationSelection(t *testing.T) {
	incomplete := func() (*probe.Request, *probe.MigrationRequest) {
		return &probe.Request{}, &probe.MigrationRequest{}
	}
	status := captureEntryStreams(t, func() int {
		return runServerEntry(incomplete, func() int {
			t.Fatal("restricted migration reached ordinary startup")
			return 27
		})
	})
	if status != 1 {
		t.Fatal("restricted migration failure returned a different status")
	}
}

type entryProbeCounts struct {
	takes, acquisitions, checks, sends, deliveries int
}

type entryProbeFixture struct {
	request      updateEntryRequest
	channel      *fixtureProbeChannel
	db           *fixtureProbeDBWire
	acquisitions int
}

func newEntryProbeFixture(t *testing.T, plan []fixtureProbeStep) *entryProbeFixture {
	t.Helper()
	binding := fixtureProbeBinding(updateProbeServerRole)
	f := &entryProbeFixture{channel: newFixtureProbeChannel(binding)}
	if plan != nil {
		ctx, _ := fixtureProbeContext(t)
		f.db = newFixtureProbeDB(ctx, t, plan)
	}
	f.request = updateEntryRequest{
		Deadline: time.Now().Add(4 * time.Second), HoldDeadline: time.Now().Add(8 * time.Second),
		Binding: binding, Process: binding.Process, Channel: f.channel.operations(),
		Acquire: func(ctx context.Context) (updateProbeSession, error) {
			f.acquisitions++
			if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(f.request.Deadline) {
				t.Error("acquisition did not receive the request deadline")
			}
			if f.db == nil {
				return updateProbeSession{}, errors.New("fixture acquisition refused")
			}
			return f.db.acquire(ctx)
		},
	}
	f.request.Channel.TakeGrant = func(ctx context.Context) (updateProbeGrant, error) {
		if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(f.request.Deadline) {
			t.Error("grant take did not receive the request deadline")
		}
		return f.channel.take(ctx)
	}
	f.request.Channel.CheckCurrent = func(ctx context.Context, binding updateProbeBinding) bool {
		if f.db == nil || f.db.conn.closes != 0 {
			t.Error("delivery authority checked without a retained session")
		}
		return f.channel.current(ctx, binding)
	}
	return f
}

func (f *entryProbeFixture) check(t *testing.T, status int, wantRelease bool, want entryProbeCounts) {
	t.Helper()
	if f.acquisitions != want.acquisitions {
		t.Fatalf("session acquisition calls=%d, want %d", f.acquisitions, want.acquisitions)
	}
	if want.takes == 0 {
		if f.channel.consumed || f.channel.takes != 0 || f.channel.checks != 0 || f.channel.attempts != 0 || len(f.channel.delivered) != 0 {
			t.Fatal("incomplete request touched the probe channel")
		}
	} else {
		assertFixtureProbeChannel(t, f.channel, want.takes, want.checks, want.sends, want.deliveries)
	}
	if f.db != nil {
		f.db.assertTranscript(t, 1)
	}
	if want.deliveries != 0 {
		assertFixtureProbeAnswer(t, f.channel, f.request.Binding, f.db)
	}
	wantStatus := 1
	if wantRelease {
		wantStatus = 0
	}
	if status != wantStatus {
		t.Fatalf("restricted status=%d, want %d", status, wantStatus)
	}
}

func TestUpdateRestrictedEntryEffects(t *testing.T) {
	for _, row := range []struct {
		name   string
		refuse bool
	}{{"ordinary_released", false}, {"ordinary_release_refused", true}} {
		t.Run(row.name, func(t *testing.T) {
			ordinary := newEntryOrdinaryFixture(t)
			status := runServerEntry(nil, func() int { return ordinary.run(t, row.refuse) })
			ordinary.checkSpool(t, true)
			wantStages := []string{"setup", "signal", "before_shutdown", "factory", "release"}
			wantCatalog, wantWrites, wantStatus := 0, 0, 1
			if !row.refuse {
				wantStages = append(wantStages, "run")
				wantCatalog, wantWrites, wantStatus = 1, 1, 0
			}
			ordinary.check(t, append(wantStages, "close"), wantCatalog, wantWrites)
			if status != wantStatus {
				t.Fatalf("ordinary status=%d, want %d", status, wantStatus)
			}
		})
	}
	for _, row := range []struct {
		name string
		want entryProbeCounts
	}{
		{"release", entryProbeCounts{1, 1, 1, 1, 1}},
		{"early_refusal", entryProbeCounts{takes: 1}},
		{"post_acquisition_refusal", entryProbeCounts{takes: 1, acquisitions: 1}},
		{"late_send_refusal", entryProbeCounts{1, 1, 1, 1, 0}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ordinary := newEntryOrdinaryFixture(t)
			var plan []fixtureProbeStep
			if row.name != "early_refusal" {
				plan = fixtureProbePlan()
			}
			if row.name == "post_acquisition_refusal" {
				plan[fixtureProbeSessionRead].rows[0][3] = []byte("off")
				plan = append(plan[:fixtureProbeSessionRead+1:fixtureProbeSessionRead+1], plan[fixtureProbeRollback])
			}
			probe := newEntryProbeFixture(t, plan)
			if row.name == "early_refusal" {
				probe.request.Binding.Installation = ""
			}
			probe.channel.refuseSend = row.name == "late_send_refusal"
			status := captureEntryStreams(t, func() int {
				return runServerEntry(proofOrder(func() *updateEntryRequest { return &probe.request }), func() int {
					return ordinary.run(t, true)
				})
			})
			ordinary.check(t, nil, 0, 0)
			ordinary.checkSpool(t, false)
			probe.check(t, status, row.name == "release", row.want)
		})
	}
}

type entryOrdinaryFixture struct {
	root, spool, eligible string
	identity              os.FileInfo
	calls                 int
	stages                []string
	wire                  *managedStartupWire
}

func newEntryOrdinaryFixture(t *testing.T) *entryOrdinaryFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal("could not resolve the private fixture directory")
	}
	spool := filepath.Join(root, "spool")
	eligible := filepath.Join(spool, "witself-backup-validate-17.tar.gz")
	if os.Mkdir(spool, 0o700) != nil || os.WriteFile(eligible, []byte("eligible"), 0o600) != nil {
		t.Fatal("could not create the private spool sentinel")
	}
	identity, err := os.Lstat(eligible)
	if err != nil {
		t.Fatal("could not record the private spool sentinel identity")
	}
	return &entryOrdinaryFixture{root: root, spool: spool, eligible: eligible, identity: identity}
}

func (f *entryOrdinaryFixture) checkSpool(t *testing.T, swept bool) {
	t.Helper()
	entries, err := os.ReadDir(f.spool)
	if swept {
		if err != nil || len(entries) != 0 {
			t.Error("eligible spool sentinel was not swept")
		}
		return
	}
	identity, identityErr := os.Lstat(f.eligible)
	if err != nil || len(entries) != 1 || identityErr != nil || !os.SameFile(f.identity, identity) {
		t.Fatal("eligible spool sentinel inventory or identity changed")
	}
	checkOrdinarySpoolSentinel(t, "restricted entry", f.eligible, "eligible")
}

func (f *entryOrdinaryFixture) checkWire(t *testing.T, catalog, writes int) {
	t.Helper()
	if f.wire == nil {
		if catalog != 0 || writes != 0 {
			t.Fatal("ordinary wire was not initialized")
		}
		return
	}
	f.wire.mu.Lock()
	defer f.wire.mu.Unlock()
	effects := f.wire.effects
	if f.wire.unexpected || effects.ownedTableChecks != catalog || f.wire.writes != writes ||
		effects.capacity != (ordinaryCapacityCounts{attempts: writes, commits: writes}) {
		t.Fatalf("ordinary wire mismatch: catalog=%d writes=%d attempts=%d commits=%d unexpected=%t",
			effects.ownedTableChecks, f.wire.writes, effects.capacity.attempts, effects.capacity.commits, f.wire.unexpected)
	}
	if catalog == 0 && effects.queries != 0 {
		t.Fatal("ordinary wire received a query before release")
	}
}

func (f *entryOrdinaryFixture) check(t *testing.T, stages []string, catalog, writes int) {
	t.Helper()
	wantCalls := 0
	if len(stages) != 0 {
		wantCalls = 1
	}
	if f.calls != wantCalls || !slices.Equal(f.stages, stages) || (f.wire != nil) != (wantCalls == 1) {
		t.Fatalf("ordinary continuation calls=%d stages=%v, want calls=%d stages=%v", f.calls, f.stages, wantCalls, stages)
	}
	f.checkWire(t, catalog, writes)
}

func (f *entryOrdinaryFixture) run(t *testing.T, refuse bool) int {
	t.Helper()
	f.calls++
	stage := func(name string) { f.stages = append(f.stages, name) }
	processTemp := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, processTemp)
	}
	clearServerRuntimeEnvironment(t)
	t.Setenv("GOMEMLIMIT", "")
	t.Setenv("PGSERVICE", "")
	t.Setenv("PGPASSWORD", "")
	t.Setenv("PGPASSFILE", filepath.Join(f.root, "unused-pgpass"))
	t.Setenv("WITSELF_RUNTIME", "local")
	t.Setenv("WITSELF_LOCAL_SYNC_SCHEMA", "1")
	t.Setenv("WITSELF_LOCAL_MANAGED_PRINCIPALS", "1")
	t.Setenv("WITSELF_LOCAL_SPOOL_DIR", f.spool)
	t.Setenv("WITSELF_LOCAL_SHUTDOWN_DESCRIPTOR", filepath.Join(f.root, "service", "children", "server.json"))
	wire, dsn := newManagedStartupWire(t, "")
	f.wire = wire
	t.Setenv("WITSELF_DATABASE_URL", dsn)

	previous := shutdownChannelFactory
	t.Cleanup(func() { shutdownChannelFactory = previous })
	shutdownChannelFactory = func(context.Context, context.CancelFunc, runtimeconfig.LocalShutdown, string) (localcell.LocalShutdownChannel, error) {
		stage("factory")
		return ordinaryReleaseChannel{
			wait: func(context.Context) error {
				stage("release")
				f.checkSpool(t, true)
				f.checkWire(t, 0, 0)
				if refuse {
					return errors.New("fixture refuses ordinary release")
				}
				return nil
			},
			ready: func() { stage("ready") },
			close: func() { stage("close") },
		}, nil
	}
	status, _ := captureMigrationStartup(t, serverStartup{
		runtimeSetup:   func() { stage("setup") },
		beforeShutdown: func() { stage("before_shutdown") },
		notifyContext: func(ctx context.Context, _ ...os.Signal) (context.Context, context.CancelFunc) {
			stage("signal")
			return context.WithCancel(ctx)
		},
		migrator: func(*store.Store) startupMigrator {
			stage("migration")
			fail := func() error { return errors.New("fixture refuses ordinary migration") }
			return startupMigrationStub{unbounded: fail, bounded: func(context.Context) error { return fail() }}
		},
		migrationStore: func(context.Context, string) (managedMigrationStore, error) {
			stage("migration_store")
			return nil, errors.New("fixture refuses ordinary migration store")
		},
		run: func(context.Context, server.Config) error {
			stage("run")
			f.checkWire(t, 1, 1)
			return nil
		},
	})
	return status
}

func captureEntryStreams(t *testing.T, run func() int) int {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "streams-")
	if err != nil {
		t.Fatal("could not capture restricted entry streams")
	}
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = file, file
	defer func() {
		os.Stdout, os.Stderr = stdout, stderr
		_ = file.Close()
	}()
	status := run()
	if info, err := file.Stat(); err != nil || info.Size() != 0 {
		t.Fatal("restricted entry emitted on the standard streams")
	}
	return status
}
