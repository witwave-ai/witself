package hostentry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// updateStartFixture is an open start of a prepared installation. It counts
// the two steps of update/run and the observations after the opening one.
type updateStartFixture struct {
	root                          string
	start                         *Start
	cell                          *localcell.Cell
	steps                         updateSteps
	replaced, recovered, observed int
	// The last answers of the two steps.
	source         string
	open, done     bool
	sourceErr, err error
}

func newUpdateStartFixture(t *testing.T, state string) *updateStartFixture {
	t.Helper()
	root, admission, _ := preparedHost(t)
	completeRecoveryFixture(t, root)
	switch state {
	case "none":
	case "damaged":
		requireFixtureOK(t, os.WriteFile(filepath.Join(root, "journal", "operations.jsonl"), []byte("no record\n"), 0600))
	default:
		writePrepareUpdate(t, root, state)
	}
	start, err := Open(t.Context(), root, admission.Generation, admission.Host)
	requireFixtureOK(t, err)
	t.Cleanup(func() { requireFixtureOK(t, start.Close()) })
	cell, err := localcell.New(start.Config)
	requireFixtureOK(t, err)
	f := &updateStartFixture{root: root, start: start, cell: cell}
	steps := newUpdateSteps()
	f.steps = updateSteps{
		replacedRelease: func(ctx context.Context, local port.Local) (string, bool, error) {
			f.replaced++
			f.source, f.open, f.sourceErr = steps.replacedRelease(ctx, local)
			return f.source, f.open, f.sourceErr
		},
		recoverStart: func(work, operation context.Context, recovery port.Recovery, observation trust.UpdateObservation, revalidate func(trust.HandoffJournal) error, generation trust.Generation) (bool, error) {
			f.recovered++
			if generation.Name != start.Admission.Generation || len(generation.Components) == 0 {
				t.Fatal("the recovery did not get the release that the start keeps")
			}
			f.done, f.err = steps.recoverStart(work, operation, recovery, observation, revalidate, generation)
			return f.done, f.err
		},
	}
	observe := start.observe
	start.observe = func(ctx context.Context) (trust.HostStart, error) {
		f.observed++
		return observe(ctx)
	}
	return f
}

// completeRecoveryFixture adds what the recovery scope reads and preparation
// does not write.
func completeRecoveryFixture(t *testing.T, root string) {
	t.Helper()
	path := filepath.Join(root, "manifest.json")
	raw, err := os.ReadFile(path)
	requireFixtureOK(t, err)
	var manifest localcell.Manifest
	requireFixtureOK(t, json.Unmarshal(raw, &manifest))
	if manifest.CreatedAt.IsZero() {
		manifest.CreatedAt = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		raw, err = json.Marshal(manifest)
		requireFixtureOK(t, err)
		requireFixtureOK(t, os.WriteFile(path, raw, 0600))
	}
	for _, dir := range []string{"run", "pg", "journal"} {
		requireFixtureOK(t, os.MkdirAll(filepath.Join(root, dir), 0700))
	}
	for _, name := range []string{".owner.lock", "run/operation.lock", "pg/PG_VERSION"} {
		file, err := os.OpenFile(filepath.Join(root, name), os.O_WRONLY|os.O_CREATE, 0600)
		requireFixtureOK(t, err)
		requireFixtureOK(t, file.Close())
	}
}

// answer replaces the second step by fixed results.
func (f *updateStartFixture) answer(done bool, err error) {
	f.steps.recoverStart = func(context.Context, context.Context, port.Recovery, trust.UpdateObservation, func(trust.HandoffJournal) error, trust.Generation) (bool, error) {
		f.recovered++
		return done, err
	}
}

func (f *updateStartFixture) recover(ctx context.Context) error {
	return f.start.recoverUpdate(ctx, f.cell, f.steps)
}

func (f *updateStartFixture) requireCalls(t *testing.T, replaced, recovered, observed int) {
	t.Helper()
	if f.replaced != replaced || f.recovered != recovered || f.observed != observed {
		t.Fatalf("calls of the source, the recovery and the second look are %d, %d, %d, want %d, %d, %d",
			f.replaced, f.recovered, f.observed, replaced, recovered, observed)
	}
}

func holdOperationPair(t *testing.T, root string) [2]*lockfile.Guard {
	t.Helper()
	owner, err := lockfile.AcquireExisting(t.Context(), root, ".owner.lock")
	requireFixtureOK(t, err)
	operation, err := lockfile.AcquireExisting(t.Context(), filepath.Join(root, "run"), "operation.lock")
	requireFixtureOK(t, err)
	return [2]*lockfile.Guard{owner, operation}
}

func requirePairFreeHostHeld(t *testing.T, root string) {
	t.Helper()
	for dir, name := range map[string]string{root: ".owner.lock", filepath.Join(root, "run"): "operation.lock"} {
		guard, err := lockfile.AcquireExisting(t.Context(), dir, name)
		if err != nil || guard.Close() != nil {
			t.Fatalf("the operation pair is not free: %v", err)
		}
	}
	guard, err := lockfile.AcquireExisting(t.Context(), root, ".service-host.lock")
	if guard != nil {
		_ = guard.Close()
	}
	if !errors.Is(err, lockfile.ErrBusy) {
		t.Fatalf("the lifetime lock is not held: %v", err)
	}
}

func TestRecoverUpdateClear(t *testing.T) {
	for _, state := range []string{"none", "torn"} {
		t.Run(state, func(t *testing.T) {
			f := newUpdateStartFixture(t, state)
			for _, guard := range holdOperationPair(t, f.root) {
				defer func() { requireFixtureOK(t, guard.Close()) }()
			}
			before := startTree(t, f.root)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if err := f.recover(ctx); err != nil {
				t.Fatalf("a start without an update did not go on beside a held operation pair: %v", err)
			}
			f.requireCalls(t, 0, 0, 0)
			if !maps.Equal(before, startTree(t, f.root)) {
				t.Fatal("a clear look changed the installation")
			}
		})
	}
	t.Run("free_pair", func(t *testing.T) {
		f := newUpdateStartFixture(t, "none")
		if _, err := os.Lstat(filepath.Join(f.root, "journal", "operations.jsonl")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("the fixture already has an operation journal")
		}
		if err := f.recover(t.Context()); err != nil {
			t.Fatalf("a cell that never had an update did not start: %v", err)
		}
		f.requireCalls(t, 0, 0, 0)
	})
}

func TestRecoverUpdateRefuses(t *testing.T) {
	for _, row := range []struct {
		state     string
		recovered int
	}{{"fence", 1}, {"line", 0}, {"damaged", 0}} {
		t.Run(row.state, func(t *testing.T) {
			f := newUpdateStartFixture(t, row.state)
			before := startTree(t, f.root)
			if err := f.recover(t.Context()); err != localcell.ErrUpdateOpen {
				t.Fatalf("the start did not refuse with the open update alone: %v", err)
			}
			f.requireCalls(t, 1, row.recovered, 0)
			if row.recovered == 1 {
				if f.source != "" || f.open || f.sourceErr != nil || f.done || f.err != nil {
					t.Fatal("a fence alone did not answer nothing open and not done, both without an error")
				}
			} else if f.sourceErr == nil {
				t.Fatal("the source of an unreadable update came without an error")
			}
			if !maps.Equal(before, startTree(t, f.root)) {
				t.Fatal("a refused recovery changed the installation")
			}
			requirePairFreeHostHeld(t, f.root)
		})
	}
}

func TestRecoverUpdateLostHost(t *testing.T) {
	f := newUpdateStartFixture(t, "none")
	name := filepath.Join(f.root, ".service-host.lock")
	requireFixtureOK(t, os.Remove(name))
	requireFixtureOK(t, os.WriteFile(name, nil, 0600))
	if err := f.recover(t.Context()); err != localcell.ErrUpdateOpen {
		t.Fatalf("a start with a lost lifetime lock did not refuse: %v", err)
	}
	f.requireCalls(t, 0, 0, 0)
}

func TestRecoverUpdateDone(t *testing.T) {
	t.Run("second_look", func(t *testing.T) {
		f := newUpdateStartFixture(t, "fence")
		f.answer(true, nil)
		observe := f.start.observe
		f.start.observe = func(ctx context.Context) (trust.HostStart, error) {
			requirePairFreeHostHeld(t, f.root)
			return observe(ctx)
		}
		if err := f.recover(t.Context()); err != nil {
			t.Fatalf("a finished recovery did not let the host go on: %v", err)
		}
		f.requireCalls(t, 1, 1, 1)
	})
	t.Run("beside_error", func(t *testing.T) {
		f := newUpdateStartFixture(t, "fence")
		f.answer(true, errors.New("marked"))
		if err := f.recover(t.Context()); err != localcell.ErrUpdateOpen {
			t.Fatalf("done beside an error was taken for a success: %v", err)
		}
		f.requireCalls(t, 1, 1, 0)
	})
	t.Run("changed_journal", func(t *testing.T) {
		f := newUpdateStartFixture(t, "fence")
		f.steps.recoverStart = func(_, _ context.Context, _ port.Recovery, observation trust.UpdateObservation, revalidate func(trust.HandoffJournal) error, _ trust.Generation) (bool, error) {
			f.recovered++
			journal, settled := observation.SettledHandoff(observation.SettleHandoff())
			if !settled {
				t.Fatal("the fixture has no settled journal")
			}
			journal.Revision++
			if revalidate(journal) == nil {
				t.Fatal("the second reading accepted another journal")
			}
			return true, nil
		}
		if err := f.recover(t.Context()); err != localcell.ErrUpdateOpen {
			t.Fatalf("a changed journal did not refuse the start: %v", err)
		}
		f.requireCalls(t, 1, 1, 0)
	})
	t.Run("no_cause", func(t *testing.T) {
		f := newUpdateStartFixture(t, "fence")
		f.answer(false, errors.Join(trust.ReasonStateInvalid, lockfile.ErrBusy))
		if err := f.recover(t.Context()); err != localcell.ErrUpdateOpen {
			t.Fatalf("the refusal carried its cause: %v", err)
		}
	})
}

func TestRecoverUpdateSecondLook(t *testing.T) {
	for _, row := range []struct {
		name string
		edit func(*trust.HostStart) error
		want error
	}{
		{"revision", func(o *trust.HostStart) error { o.Revision++; return nil }, trust.ReasonStateInvalid},
		{"predecessor", func(o *trust.HostStart) error {
			o.Predecessor = trust.HandoffPredecessor{Generation: "stable-9-0000000000000009", Revision: 9}
			return nil
		}, trust.ReasonStateInvalid},
		{"installation", func(o *trust.HostStart) error { o.InstallationID = "lc_abcdefghijklmnox"; return nil }, trust.ReasonStateInvalid},
		{"handover", func(o *trust.HostStart) error { o.Handover = "next"; return nil }, trust.ReasonStateInvalid},
		{"release", func(o *trust.HostStart) error { o.Generation.Name = "stable-9-0000000000000009"; return nil }, trust.ReasonStateInvalid},
		{"own_error", func(*trust.HostStart) error { return trust.ReasonEntryInvalid }, trust.ReasonEntryInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateStartFixture(t, "fence")
			f.answer(true, nil)
			observe := f.start.observe
			f.start.observe = func(ctx context.Context) (trust.HostStart, error) {
				observed, err := observe(ctx)
				requireFixtureOK(t, err)
				err = row.edit(&observed)
				return observed, err
			}
			if err := f.recover(t.Context()); err != row.want {
				t.Fatalf("the second look answered %v, want %v", err, row.want)
			}
			f.requireCalls(t, 1, 1, 1)
		})
	}
}

func TestRecoverUpdateStop(t *testing.T) {
	for _, done := range []bool{false, true} {
		t.Run(fmt.Sprintf("done_%t", done), func(t *testing.T) {
			f := newUpdateStartFixture(t, "fence")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f.steps.recoverStart = func(work, operation context.Context, recovery port.Recovery, observation trust.UpdateObservation, revalidate func(trust.HandoffJournal) error, _ trust.Generation) (bool, error) {
				f.recovered++
				journal, settled := observation.SettledHandoff(observation.SettleHandoff())
				if !settled {
					t.Fatal("the fixture has no settled journal")
				}
				cancel()
				if !errors.Is(work.Err(), context.Canceled) {
					t.Fatal("the work context did not end with the start")
				}
				if operation.Err() != nil {
					t.Fatal("the operation context ended with the start")
				}
				if _, err := recovery.ReadPrefix(operation); err != nil {
					t.Fatalf("the recovery scope ended with the start: %v", err)
				}
				if err := revalidate(journal); err != nil {
					t.Fatalf("the second reading ended with the start: %v", err)
				}
				if done {
					return true, nil
				}
				return false, work.Err()
			}
			if err := f.recover(ctx); err != context.Canceled {
				t.Fatalf("a stop during the recovery answered %v", err)
			}
			f.requireCalls(t, 1, 1, 0)
		})
	}
}

func TestRecoverUpdateSecondLookStop(t *testing.T) {
	f := newUpdateStartFixture(t, "fence")
	f.answer(true, nil)
	start, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.start.observe = func(ctx context.Context) (trust.HostStart, error) {
		f.observed++
		cancel()
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatal("the second look did not end with the start")
		}
		return trust.HostStart{}, ctx.Err()
	}
	if err := f.recover(start); err != context.Canceled {
		t.Fatalf("a stop during the second look answered %v", err)
	}
	f.requireCalls(t, 1, 1, 1)
}

// operationKeyContext keeps the key under which the cell looks for the
// operation context.
type operationKeyContext struct {
	context.Context
	key atomic.Value
}

func (c *operationKeyContext) Value(key any) any {
	if fmt.Sprintf("%T", key) == "localcell.updateOperationKey" {
		c.key.Store(key)
	}
	return c.Context.Value(key)
}

func TestRecoverUpdateOperationValue(t *testing.T) {
	f := newUpdateStartFixture(t, "fence")
	ctx := &operationKeyContext{Context: t.Context()}
	f.steps.recoverStart = func(_, operation context.Context, recovery port.Recovery, _ trust.UpdateObservation, _ func(trust.HandoffJournal) error, _ trust.Generation) (bool, error) {
		f.recovered++
		if _, err := recovery.ReadPrefix(operation); err != nil {
			t.Fatalf("the recovery scope refused its own context: %v", err)
		}
		key := ctx.key.Load()
		if key == nil {
			t.Fatal("no reader asked the start's context for the operation")
		}
		if _, carried := operation.Value(key).(context.Context); !carried {
			t.Fatal("the operation context does not carry itself")
		}
		return true, nil
	}
	requireFixtureOK(t, f.recover(ctx))
	f.requireCalls(t, 1, 1, 1)
}

func TestStartOperation(t *testing.T) {
	t.Run("clock", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			operation, end := startOperation(ctx)
			defer end()
			time.Sleep(time.Hour)
			if operation.Err() != nil {
				t.Fatal("the operation clock ran without a stop")
			}
			cancel()
			time.Sleep(74 * time.Second)
			if operation.Err() != nil {
				t.Fatal("the operation ended before its 75 seconds")
			}
			time.Sleep(2 * time.Second)
			if !errors.Is(operation.Err(), context.Canceled) {
				t.Fatal("the operation outlived its 75 seconds")
			}
		})
	})
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("end_stopped_%t", stopped), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				operation, end := startOperation(ctx)
				if stopped {
					cancel()
					synctest.Wait()
				}
				began := time.Now()
				end()
				if !errors.Is(operation.Err(), context.Canceled) || !time.Now().Equal(began) {
					t.Fatal("the ending function did not end the operation at once")
				}
			})
		})
	}
}

// contentionContext calls second when the retry of a busy pair asks for the
// second time whether the start still lives.
type contentionContext struct {
	context.Context
	asked  atomic.Int32
	second func()
}

func (c *contentionContext) Err() error {
	var pc [1]uintptr
	frame, _ := runtime.CallersFrames(pc[:runtime.Callers(2, pc[:])]).Next()
	if strings.HasSuffix(frame.Function, "/localcell.retryServiceContention") && c.asked.Add(1) == 2 {
		c.second()
	}
	return c.Context.Err()
}

func TestRecoverUpdateBusyPair(t *testing.T) {
	t.Run("released", func(t *testing.T) {
		f := newUpdateStartFixture(t, "fence")
		f.answer(true, nil)
		owner, err := lockfile.AcquireExisting(t.Context(), f.root, ".owner.lock")
		requireFixtureOK(t, err)
		defer func() { _ = owner.Close() }()
		ctx := &contentionContext{Context: t.Context(), second: func() { requireFixtureOK(t, owner.Close()) }}
		if err := f.recover(ctx); err != nil {
			t.Fatalf("the start did not wait for the operation pair: %v", err)
		}
		f.requireCalls(t, 1, 1, 1)
	})
	t.Run("stopped", func(t *testing.T) {
		f := newUpdateStartFixture(t, "fence")
		owner, err := lockfile.AcquireExisting(t.Context(), f.root, ".owner.lock")
		requireFixtureOK(t, err)
		defer func() { requireFixtureOK(t, owner.Close()) }()
		parent, cancel := context.WithCancel(t.Context())
		defer cancel()
		defer time.AfterFunc(3*time.Second, cancel).Stop()
		began := time.Now()
		err = f.recover(&contentionContext{Context: parent, second: cancel})
		if err != context.Canceled {
			t.Fatalf("a stop while the pair was busy answered %v", err)
		}
		f.requireCalls(t, 0, 0, 0)
		if time.Since(began) > localcell.ServiceShutdownTimeout/2 {
			t.Fatal("the wait for the pair did not end with the start")
		}
	})
}

func TestRecoverUpdatePrograms(t *testing.T) {
	const other = "stable-9-0000000000000009"
	// The host is another release, and the fixture's generation is its source.
	asOther := func(t *testing.T, state string) (f *updateStartFixture, source string, want localcell.Config) {
		t.Helper()
		f = newUpdateStartFixture(t, state)
		source, want = f.start.Admission.Generation, f.start.Config
		dir := filepath.Join(f.root, "payload", other)
		f.start.Admission.Generation = other
		f.start.Config.Binaries = localcell.Binaries{PostgresDir: filepath.Join(dir, "postgresql"),
			Server: filepath.Join(dir, "server"), Worker: filepath.Join(dir, "worker")}
		return f, source, want
	}
	damage := func(t *testing.T, config localcell.Config) {
		t.Helper()
		path := filepath.Join(config.Binaries.PostgresDir, "pg_ctl")
		raw, err := os.ReadFile(path)
		requireFixtureOK(t, err)
		raw[0] ^= 1
		requireFixtureOK(t, os.WriteFile(path, raw, 0700))
	}
	for _, row := range []struct {
		name string
		open bool
	}{{"nothing_open", false}, {"own_release", true}} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateStartFixture(t, "none")
			source := ""
			if row.open {
				source = f.start.Admission.Generation
			}
			// The start has verified its own release and does not read it again.
			damage(t, f.start.Config)
			config, err := f.start.updateConfig(source, row.open)
			if err != nil || !reflect.DeepEqual(config, f.start.Config) {
				t.Fatal("the host's own release did not keep the configuration of the start")
			}
		})
	}
	t.Run("replaced_release", func(t *testing.T) {
		f, source, want := asOther(t, "none")
		config, err := f.start.updateConfig(source, true)
		if err != nil || config.Binaries != want.Binaries || config.Timeout != 60*time.Second || config.Root != f.root {
			t.Fatal("the programs of the replaced release were not chosen")
		}
		damage(t, want)
		if _, err := f.start.updateConfig(source, true); err == nil {
			t.Fatal("a changed program of the replaced release was accepted")
		}
	})
	for _, damaged := range []bool{false, true} {
		t.Run(fmt.Sprintf("damaged_%t", damaged), func(t *testing.T) {
			f, source, want := asOther(t, "fence")
			f.answer(false, nil)
			f.steps.replacedRelease = func(context.Context, port.Local) (string, bool, error) {
				f.replaced++
				return source, true, nil
			}
			recovered := 1
			if damaged {
				damage(t, want)
				recovered = 0
			}
			if err := f.recover(t.Context()); err != localcell.ErrUpdateOpen {
				t.Fatalf("the recovery did not refuse: %v", err)
			}
			f.requireCalls(t, 1, recovered, 0)
		})
	}
}
