package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/runtimeconfig"
	"github.com/witwave-ai/witself/internal/server"
	"github.com/witwave-ai/witself/internal/store"
)

type ordinaryReleaseChannel struct {
	wait  func(context.Context) error
	ready func()
	close func()
}

func (c ordinaryReleaseChannel) WaitRelease(ctx context.Context) error { return c.wait(ctx) }
func (c ordinaryReleaseChannel) RuntimeReady() error                   { c.ready(); return nil }
func (c ordinaryReleaseChannel) Close() error                          { c.close(); return nil }

func TestUpdateOrdinaryStartupEffects(t *testing.T) {
	for _, row := range []struct {
		name, wrong string
		refuse      bool
	}{
		{name: "release_refused", refuse: true},
		{name: "valid"},
		{name: "catalog_refused", wrong: "owned_tables"},
	} {
		t.Run(row.name, func(t *testing.T) {
			clearServerRuntimeEnvironment(t)
			const foreignOrder = "foreign order"
			t.Setenv(serverOrderEnv, foreignOrder)
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal("could not resolve the private fixture directory")
			}
			spool := filepath.Join(root, "spool")
			eligible := filepath.Join(spool, "witself-backup-validate-17.tar.gz")
			sibling := eligible + ".keep"
			directory := filepath.Join(spool, "witself-self-export-18.tar.gz")
			child := filepath.Join(directory, "child")
			if err := os.MkdirAll(directory, 0o700); err != nil {
				t.Fatal("could not create the private spool fixture")
			}
			for path, sentinel := range map[string]string{eligible: "eligible", sibling: "sibling", child: "child"} {
				if err := os.WriteFile(path, []byte(sentinel), 0o600); err != nil {
					t.Fatal("could not write a spool sentinel")
				}
			}
			checkSpool := func(stage string, swept bool) {
				t.Helper()
				if swept {
					if _, err := os.Lstat(eligible); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("%s: eligible spool file still present or absence unproved", stage)
					}
				} else {
					checkOrdinarySpoolSentinel(t, stage, eligible, "eligible")
				}
				checkOrdinarySpoolSentinel(t, stage, sibling, "sibling")
				if info, err := os.Lstat(directory); err != nil || !info.IsDir() {
					t.Errorf("%s: eligible-looking directory was not preserved", stage)
					return
				}
				checkOrdinarySpoolSentinel(t, stage, child, "child")
			}
			checkSpool("before startup", false)

			processTemp := t.TempDir()
			for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
				t.Setenv(name, processTemp)
			}
			t.Setenv("GOMEMLIMIT", "") // An explicit override preserves the process memory limit.
			t.Setenv("PGSERVICE", "")
			t.Setenv("PGPASSWORD", "")
			t.Setenv("PGPASSFILE", filepath.Join(root, "unused-pgpass"))
			t.Setenv("WITSELF_RUNTIME", "local")
			t.Setenv("WITSELF_LOCAL_SYNC_SCHEMA", "1")
			t.Setenv("WITSELF_LOCAL_MANAGED_PRINCIPALS", "1")
			t.Setenv("WITSELF_LOCAL_SPOOL_DIR", spool)
			descriptor := filepath.Join(root, "service", "children", "server.json")
			t.Setenv("WITSELF_LOCAL_SHUTDOWN_DESCRIPTOR", descriptor)
			wire, dsn := newManagedStartupWire(t, row.wrong)
			t.Setenv("WITSELF_DATABASE_URL", dsn)

			var stages []string
			var releaseCtx context.Context
			var runs, ready, migrations int
			refusal := errors.New("ordinary release fixture refused")
			checkWire := func(stage string, want ordinaryCapacityCounts, wantCatalogChecks int, noQuery bool) {
				t.Helper()
				wire.mu.Lock()
				defer wire.mu.Unlock()
				effects := wire.effects
				if effects.capacity != want || wire.writes != want.attempts {
					t.Errorf("%s: capacity counts = %+v, writes = %d (want %+v and %d)", stage, effects.capacity, wire.writes, want, want.attempts)
				}
				if noQuery && effects.queries != 0 {
					t.Errorf("%s: fixture received a query before release", stage)
				}
				if effects.ownedTableChecks != wantCatalogChecks || wire.unexpected {
					t.Errorf("%s: owned-table checks = %d (want %d), unexpected fixture message = %t",
						stage, effects.ownedTableChecks, wantCatalogChecks, wire.unexpected)
				}
			}
			channel := ordinaryReleaseChannel{
				wait: func(ctx context.Context) error {
					stages = append(stages, "wait_release")
					checkSpool("wait_release", true)
					checkWire("wait_release", ordinaryCapacityCounts{}, 0, true)
					if ctx != releaseCtx || ctx.Err() != nil || runs != 0 || ready != 0 || migrations != 0 {
						t.Error("release wait began outside the expected startup boundary")
					}
					if row.refuse {
						return refusal
					}
					return nil
				},
				ready: func() { ready++ },
				close: func() { stages = append(stages, "close") },
			}
			previousFactory := shutdownChannelFactory
			t.Cleanup(func() { shutdownChannelFactory = previousFactory })
			shutdownChannelFactory = func(ctx context.Context, _ context.CancelFunc, cfg runtimeconfig.LocalShutdown, component string) (localcell.LocalShutdownChannel, error) {
				stages = append(stages, "factory")
				releaseCtx = ctx
				if component != "server" || cfg.Transport != runtimeconfig.LocalShutdownNamedPipe || cfg.DescriptorPath != descriptor {
					t.Error("shutdown factory did not receive the local server descriptor selector")
				}
				return channel, nil
			}
			wantCapacity := ordinaryCapacityCounts{attempts: 1, commits: 1}
			startup := serverStartup{
				runtimeSetup: func() {
					stages = append(stages, "runtime_setup")
					checkSpool("runtime_setup", false)
				},
				beforeShutdown: func() {
					stages = append(stages, "before_shutdown")
					checkSpool("before_shutdown", true)
				},
				notifyContext: func(ctx context.Context, _ ...os.Signal) (context.Context, context.CancelFunc) {
					return context.WithCancel(ctx)
				},
				migrator: func(*store.Store) startupMigrator {
					migrations++
					return &managedServerFixture{}
				},
				migrationStore: func(context.Context, string) (managedMigrationStore, error) {
					migrations++
					return nil, errors.New("ordinary startup entered the migration phase")
				},
				run: func(ctx context.Context, cfg server.Config) error {
					checkWire("run entry", wantCapacity, 1, false)
					stages = append(stages, "run")
					runs++
					checkSpool("run", true)
					if ctx != releaseCtx || ctx.Err() != nil || !cfg.LocalRuntime || cfg.AccountID != "acc_fixture" ||
						cfg.Ready == nil || cfg.SyncSchemaReady == nil || cfg.LocalRuntimeReady == nil {
						t.Error("run boundary did not receive the ordinary managed configuration")
					}
					return nil
				},
			}
			var output string
			status := runServerEntry(readServerProgramOrder([]string{"serve"}), func() int {
				status, captured := captureMigrationStartup(t, startup)
				output = captured
				return status
			})
			if os.Getenv(serverOrderEnv) != foreignOrder {
				t.Fatal("ordinary server startup changed the foreign order")
			}
			checkSpool("after return", true)

			wantStages := []string{"runtime_setup", "before_shutdown", "factory", "wait_release"}
			wantRuns, wantStatus, wantCatalogChecks, cause := 0, 1, 1, ""
			switch {
			case row.refuse:
				wantCatalogChecks = 0
				cause = refusal.Error()
			case row.wrong != "":
				cause = localcell.ErrLocalRuntimeLoginOwnsTables.Error()
			default:
				wantRuns, wantStatus = 1, 0
				wantStages = append(wantStages, "run")
			}
			wantStages = append(wantStages, "close")
			if !slices.Equal(stages, wantStages) {
				t.Errorf("startup stages = %v, want %v", stages, wantStages)
			}
			if status != wantStatus || runs != wantRuns || ready != 0 || migrations != 0 {
				t.Errorf("status, runs, ready, migrations = %d, %d, %d, %d (want %d, %d, 0, 0)",
					status, runs, ready, migrations, wantStatus, wantRuns)
			}
			if cause != "" {
				line := "witself-server: " + cause + "\n"
				if strings.Count(output, line) != 1 || !strings.HasSuffix(output, line) {
					t.Error("startup did not end with the expected refusal")
				}
				wantCapacity = ordinaryCapacityCounts{}
			}
			checkWire("after return", wantCapacity, wantCatalogChecks, row.refuse)
		})
	}
	t.Run("recorder", testOrdinaryCapacityRecorder)
}

func checkOrdinarySpoolSentinel(t *testing.T, stage, path, sentinel string) {
	t.Helper()
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
		if contents, err := os.ReadFile(path); err == nil && string(contents) == sentinel {
			return
		}
	}
	t.Errorf("%s: %s sentinel missing, changed, or not a regular file", stage, sentinel)
}

type ordinaryCapacityEvent string

const (
	capacityBegin    ordinaryCapacityEvent = "begin"
	capacityUpdate   ordinaryCapacityEvent = "update"
	capacityCommit   ordinaryCapacityEvent = "commit"
	capacityRollback ordinaryCapacityEvent = "rollback"
)

type ordinaryCapacityTransaction struct {
	started bool
	updates int
}

type ordinaryCapacityCounts struct{ attempts, commits int }

type ordinaryWireEffects struct {
	queries, ownedTableChecks int
	capacity                  ordinaryCapacityCounts
}

// The wire calls record under its lock with transaction state unique to each connection.
func (c *ordinaryCapacityCounts) record(tx *ordinaryCapacityTransaction, event ordinaryCapacityEvent) {
	switch event {
	case capacityBegin:
		*tx = ordinaryCapacityTransaction{started: true}
	case capacityUpdate:
		c.attempts++
		tx.updates++
	case capacityCommit:
		if tx.started && tx.updates == 1 {
			c.commits++
		}
		*tx = ordinaryCapacityTransaction{}
	case capacityRollback:
		*tx = ordinaryCapacityTransaction{}
	}
}

func testOrdinaryCapacityRecorder(t *testing.T) {
	type step struct {
		connection int
		event      ordinaryCapacityEvent
	}
	begin, update, commit, rollback := step{0, capacityBegin}, step{0, capacityUpdate}, step{0, capacityCommit}, step{0, capacityRollback}
	for _, row := range []struct {
		name  string
		steps []step
		want  ordinaryCapacityCounts
	}{
		{"matched_commit", []step{begin, update, commit}, ordinaryCapacityCounts{1, 1}},
		{"rollback", []step{begin, update, rollback}, ordinaryCapacityCounts{1, 0}},
		{"outside_transaction", []step{update, commit}, ordinaryCapacityCounts{1, 0}},
		{"no_completion", []step{begin, update}, ordinaryCapacityCounts{1, 0}},
		{"cross_connection", []step{begin, update, {1, capacityBegin}, {1, capacityCommit}}, ordinaryCapacityCounts{1, 0}},
		{"unrelated_transaction", []step{begin, commit}, ordinaryCapacityCounts{}},
		{"extra_attempt", []step{begin, update, update, commit}, ordinaryCapacityCounts{2, 0}},
		{"extra_transaction", []step{begin, update, commit, begin, update, commit}, ordinaryCapacityCounts{2, 2}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var counts ordinaryCapacityCounts
			var connections [2]ordinaryCapacityTransaction
			for _, step := range row.steps {
				counts.record(&connections[step.connection], step.event)
			}
			if counts != row.want {
				t.Errorf("capacity counts = %+v, want %+v", counts, row.want)
			}
		})
	}
}
