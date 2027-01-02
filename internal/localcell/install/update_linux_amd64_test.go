package install

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
	"github.com/witwave-ai/witself/internal/localcell/update/run"
)

func TestUpdateContexts(t *testing.T) {
	t.Run("settlement_clock", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			parent, cancel := context.WithCancel(t.Context())
			defer cancel()
			work, operation, finish := updateContexts(parent)
			defer finish()

			time.Sleep(time.Hour)
			if work.Err() != nil || operation.Err() != nil {
				t.Fatal("a live work context started the settlement clock")
			}
			cancel()
			synctest.Wait()
			if !errors.Is(work.Err(), context.Canceled) {
				t.Fatal("work did not follow caller cancellation")
			}

			time.Sleep(5*time.Minute - time.Second)
			if operation.Err() != nil {
				t.Fatal("operation ended before its settlement budget")
			}
			time.Sleep(2 * time.Second)
			if !errors.Is(operation.Err(), context.Canceled) {
				t.Fatal("operation outlived its settlement budget")
			}
		})
	})
	t.Run("finish", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			parent, cancel := context.WithCancel(t.Context())
			defer cancel()
			_, operation, finish := updateContexts(parent)
			cancel()
			synctest.Wait()
			if operation.Err() != nil {
				t.Fatal("operation ended before finish")
			}
			finishedAt := time.Now()
			finish()
			synctest.Wait()
			if !errors.Is(operation.Err(), context.Canceled) {
				t.Fatal("finish left the operation context live")
			}
			if !time.Now().Equal(finishedAt) {
				t.Fatal("finish waited for the settlement clock")
			}
		})
	})
}

// Update scopes require the creation time in their stable-owner evidence.
func updateFixture(t *testing.T, successor bool) (root, source, activated string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("update installation holds require a non-root user")
	}
	if successor {
		var activate func() localcell.ServicePayload
		root, activate = repairFixtureWithSuccessor(t)
		source = serviceActiveRecord(t, root).Generation
		activated = activate().Generation
	} else {
		root = repairFixture(t)
		source = serviceActiveRecord(t, root).Generation
		activated = source
	}
	var manifest localcell.Manifest
	removeMust(t, json.Unmarshal(fixtureBytes(t, filepath.Join(root, "manifest.json")), &manifest))
	manifest.CreatedAt = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	removeJSON(t, root, "manifest.json", manifest)
	return root, source, activated
}

var updateLockRows = []struct{ name, lock string }{
	{"record", removeMarker},
	{"owner", ".owner.lock"},
	{"operation", "run/operation.lock"},
	{"handoff", "payload/.handoff.lock"},
	{"trust", "trust/.trust-state.lock"},
	{"channel", "channel/.channel-receipt.lock"},
	{"host", ".service-host.lock"},
}

func checkUpdateLocksReleased(t *testing.T, root, except string) {
	t.Helper()
	for _, row := range updateLockRows {
		if row.lock == except {
			continue
		}
		guard, err := lockfile.AcquireExisting(t.Context(), filepath.Join(root, filepath.Dir(row.lock)), filepath.Base(row.lock))
		if err != nil {
			t.Errorf("%s lock was not released: %v", row.name, err)
			continue
		}
		removeMust(t, guard.Close())
	}
}

func TestRecoverUpdateIdle(t *testing.T) {
	root, _, _ := updateFixture(t, false)
	before := removeSnapshot(t, root)
	entered, result, err := recoverUpdate(t.Context(), root, "")
	if err != nil {
		t.Fatalf("idle recovery failed while holding or releasing the update: %v", err)
	}
	if !entered || result.Opening.Operation != update.NextNoOperation || result.Opening.Closed || result.NamesMoved {
		t.Fatal("idle recovery did not report an idle installation")
	}
	if !maps.Equal(before, removeSnapshot(t, root)) {
		t.Fatal("idle recovery changed the installation")
	}
	checkUpdateLocksReleased(t, root, "")
}

func TestHeldUpdateDriverRefusals(t *testing.T) {
	root, _, _ := updateFixture(t, false)
	before := removeSnapshot(t, root)
	t.Run("apply_development", func(t *testing.T) {
		entered, result, err := applyUpdate(t.Context(), root, run.ApplyRequest{})
		var refusal *update.Refusal
		if !entered || !errors.As(err, &refusal) || refusal.Reason != update.ReasonDevelopmentBuild || result != (run.ApplyResult{}) {
			t.Fatalf("development apply did not return its admission refusal: entered=%t, err=%v", entered, err)
		}
	})
	t.Run("discard_idle", func(t *testing.T) {
		entered, discarded, reconciled, err := discardUpdate(t.Context(), root, "op", "discard-pending-update")
		if !entered || err == nil || err.Error() != "update discard refused" ||
			discarded.Opening.Operation != update.NextNoOperation || reconciled != (run.Reconciled{}) {
			t.Fatalf("idle discard did not return its refusal without reconciliation: entered=%t, err=%v", entered, err)
		}
		// Every discard refusal has the same text. Only its private admission
		// shows that the two words were granted.
		if refusal := reflect.ValueOf(err); refusal.Kind() != reflect.Struct ||
			refusal.FieldByName("admission").Uint() != uint64(update.DiscardNothingToDiscard) {
			t.Fatalf("idle discard was refused for another reason than nothing to discard: %#v", err)
		}
	})
	if !maps.Equal(before, removeSnapshot(t, root)) {
		t.Fatal("refused update commands changed the installation")
	}
	checkUpdateLocksReleased(t, root, "")
}

func TestHeldUpdateBusy(t *testing.T) {
	for _, row := range updateLockRows {
		t.Run(row.name, func(t *testing.T) {
			root, _, _ := updateFixture(t, false)
			removeHeld(t, filepath.Join(root, filepath.Dir(row.lock)), filepath.Base(row.lock))
			before := removeSnapshot(t, root)
			called := false
			entered, err := withHeldUpdate(t.Context(), root, "", run.ReplacedRelease,
				func(context.Context, context.Context, port.Local, trust.UpdateSession) error {
					called = true
					return nil
				})
			if err != trust.ReasonInstallationBusy {
				t.Fatalf("busy lock did not give installation busy: %v", err)
			}
			if entered || called {
				t.Fatal("busy lock admitted the callback")
			}
			if !maps.Equal(before, removeSnapshot(t, root)) {
				t.Fatal("busy refusal changed the installation")
			}
			checkUpdateLocksReleased(t, root, row.lock)
		})
	}
}

func TestHeldUpdateInstallationID(t *testing.T) {
	for _, row := range []struct {
		name, expected string
		mismatch       bool
	}{
		{name: "other", expected: "lc_bbcdefghijklmnop", mismatch: true},
		{name: "same", expected: removeID},
		{name: "empty"},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, _, _ := updateFixture(t, false)
			if row.mismatch {
				removeHeld(t, root, ".owner.lock")
			}
			entered, _, err := recoverUpdate(t.Context(), root, row.expected)
			if row.mismatch {
				if entered || err != trust.ReasonInstallationInvalid {
					t.Fatalf("expected ID did not refuse before the busy operation pair: entered=%t, err=%v", entered, err)
				}
			} else if !entered || err != nil {
				t.Fatalf("matching or empty ID blocked recovery: entered=%t, err=%v", entered, err)
			}
		})
	}
}

func TestHeldUpdateCanceledWork(t *testing.T) {
	for _, site := range []string{"before_hold", "before_callback"} {
		t.Run(site, func(t *testing.T) {
			root, _, _ := updateFixture(t, false)
			work, cancel := context.WithCancel(t.Context())
			defer cancel()
			if site == "before_hold" {
				cancel()
			}
			located, called := false, false
			replaced := func(ctx context.Context, local port.Local) (string, bool, error) {
				located = true
				name, open, err := run.ReplacedRelease(ctx, local)
				cancel()
				return name, open, err
			}
			entered, err := withHeldUpdate(work, root, "", replaced,
				func(context.Context, context.Context, port.Local, trust.UpdateSession) error {
					called = true
					return nil
				})
			if entered || called || !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled work did not stop before the callback: entered=%t, called=%t, err=%v", entered, called, err)
			}
			if located != (site == "before_callback") {
				t.Fatalf("program selection ran at the wrong point: located=%t", located)
			}
			checkUpdateLocksReleased(t, root, "")
		})
	}
}

func TestHeldUpdateContextValues(t *testing.T) {
	for _, site := range []string{"work", "operation_child"} {
		t.Run(site, func(t *testing.T) {
			root, _, _ := updateFixture(t, false)
			parent, cancelWork := context.WithCancel(t.Context())
			defer cancelWork()
			entered, err := withHeldUpdate(parent, root, "", run.ReplacedRelease,
				func(work, operation context.Context, local port.Local, _ trust.UpdateSession) error {
					canceled := work
					if site == "work" {
						cancelWork()
					} else {
						child, cancelChild := context.WithCancel(operation)
						cancelChild()
						canceled = child
					}
					_, canceledErr := local.ReadPrefix(canceled)
					prefix, settlementErr := local.ReadPrefix(operation)
					// With an uncarried context both reads can fail. Check the
					// recovery read first to expose a poisoned hold in that case.
					if settlementErr != nil || prefix.InstallationID != removeID {
						t.Fatalf("canceled step poisoned the operation's hold: %v", settlementErr)
					}
					if !errors.Is(canceledErr, context.Canceled) {
						t.Fatalf("the canceled prefix read did not return cancellation: %v", canceledErr)
					}
					return nil
				})
			if !entered || err != nil {
				t.Fatalf("operation failed to release after a canceled read: entered=%t, err=%v", entered, err)
			}
		})
	}
}

func TestHeldUpdatePrograms(t *testing.T) {
	for _, row := range []struct {
		name               string
		open, damageSource bool
		want               error
	}{
		{name: "activated_damaged", open: true},
		{name: "source_damaged", open: true, damageSource: true, want: errUpdateSourcePrograms},
		{name: "idle_activated_damaged"},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, source, activated := updateFixture(t, true)
			damaged := activated
			if row.damageSource {
				damaged = source
			}
			program := filepath.Join(root, "payload", damaged, "postgresql/postgresql/bin/pg_ctl")
			info, err := os.Stat(program)
			removeMust(t, err)
			removeMust(t, os.Chmod(program, 0700))
			removeMust(t, os.WriteFile(program, []byte("Fixture"), 0700))
			removeMust(t, os.Chmod(program, info.Mode()))
			before := removeSnapshot(t, root)
			replaced := func(context.Context, port.Local) (string, bool, error) {
				if row.open {
					return source, true, nil
				}
				return "", false, nil
			}
			called := false
			entered, err := withHeldUpdate(t.Context(), root, "", replaced,
				func(context.Context, context.Context, port.Local, trust.UpdateSession) error {
					called = true
					return nil
				})
			wantEntered := row.want == nil
			if entered != wantEntered || called != wantEntered || err != row.want {
				t.Fatalf("program verification chose the wrong scope outcome: entered=%t, called=%t, err=%v, want %v", entered, called, err, row.want)
			}
			if !maps.Equal(before, removeSnapshot(t, root)) {
				t.Fatal("program selection changed the installation")
			}
		})
	}
}

func TestHeldUpdateLookupError(t *testing.T) {
	root, _, _ := updateFixture(t, false)
	before := removeSnapshot(t, root)
	failure := errors.New("fixture lookup error")
	called := false
	entered, err := withHeldUpdate(t.Context(), root, "",
		func(context.Context, port.Local) (string, bool, error) { return "", false, failure },
		func(context.Context, context.Context, port.Local, trust.UpdateSession) error {
			called = true
			return nil
		})
	if entered || called || err != failure {
		t.Fatalf("failed release lookup did not stop before the callback: entered=%t, called=%t, err=%v", entered, called, err)
	}
	if !maps.Equal(before, removeSnapshot(t, root)) {
		t.Fatal("failed release lookup changed the installation")
	}
	checkUpdateLocksReleased(t, root, "")
}

func TestUpdateGenerationConfig(t *testing.T) {
	root, source, activated := updateFixture(t, true)
	failure := errors.New("fixture observation error")
	for _, row := range []struct {
		name, active, generation, want string
		open                           bool
		failure                        error
	}{
		{name: "source", active: activated, generation: source, want: source, open: true},
		{name: "activated", active: activated, want: activated},
		{name: "neither"},
		{name: "observe_error", active: activated, failure: failure},
	} {
		t.Run(row.name, func(t *testing.T) {
			session := trust.UpdateSession{Observe: func() (trust.UpdateObservation, error) {
				return trust.UpdateObservation{Activated: row.active}, row.failure
			}}
			cfg, err := updateGenerationConfig(root, session, row.generation, row.open)
			if err != row.failure {
				t.Fatalf("configuration error = %v, want %v", err, row.failure)
			}
			if err != nil {
				return
			}
			if cfg.Root != root || cfg.Timeout != 60*time.Second {
				t.Fatal("configuration dropped the root or per-step limit")
			}
			if row.want == "" {
				if cfg.Binaries != (localcell.Binaries{}) {
					t.Fatal("configuration without a generation supplied programs")
				}
			} else if cfg.Binaries.PostgresDir != filepath.Join(root, "payload", row.want, "postgresql/postgresql/bin") {
				t.Fatal("configuration supplied programs from the wrong generation")
			}
		})
	}
}

func TestHeldUpdateTwoScopes(t *testing.T) {
	root, _, _ := updateFixture(t, false)
	var firstRead func(context.Context) (port.Prefix, error)
	replaced := func(ctx context.Context, local port.Local) (string, bool, error) {
		firstRead = local.ReadPrefix
		_, err := firstRead(ctx)
		return "", false, err
	}
	entered, err := withHeldUpdate(t.Context(), root, "", replaced,
		func(_, operation context.Context, local port.Local, _ trust.UpdateSession) error {
			if firstRead == nil {
				t.Fatal("working scope opened before the reading scope")
			}
			if _, err := firstRead(operation); err == nil {
				t.Fatal("reading scope remained live in the working scope")
			}
			_, err := local.ReadPrefix(operation)
			return err
		})
	if !entered || err != nil {
		t.Fatalf("working scope could not enter and finish after the reading scope: entered=%t, err=%v", entered, err)
	}
}

func TestHeldUpdateEndsOperation(t *testing.T) {
	root, _, _ := updateFixture(t, false)
	var held context.Context
	entered, err := withHeldUpdate(t.Context(), root, "", run.ReplacedRelease,
		func(_, operation context.Context, _ port.Local, _ trust.UpdateSession) error {
			held = operation
			return operation.Err()
		})
	if !entered || err != nil {
		t.Fatalf("callback did not receive a live operation context: entered=%t, err=%v", entered, err)
	}
	if !errors.Is(held.Err(), context.Canceled) {
		t.Fatal("the operation context outlived the holds")
	}
}

func TestSessionRegistration(t *testing.T) {
	root, _, _ := updateFixture(t, false)
	repairRecorded(t, root)
	dir := filepath.Join(filepath.Dir(root), "systemd", "user")
	want := unitPaths{filepath.Join(dir, removeUnit), filepath.Join(dir, "default.target.wants", removeUnit)}
	entered, err := withHeldUpdate(t.Context(), root, "", run.ReplacedRelease,
		func(work, _ context.Context, _ port.Local, session trust.UpdateSession) error {
			unit, link, err := sessionRegistration(session)(work)
			if unit != want.unit || link != want.link || err != nil {
				t.Errorf("held session did not read its own registration: paths match=%t, err=%v", unit == want.unit && link == want.link, err)
			}
			return nil
		})
	if !entered || err != nil {
		t.Fatalf("registration read spoiled the held update: entered=%t, err=%v", entered, err)
	}
}

func TestUpdateRegistration(t *testing.T) {
	for _, row := range []struct {
		name, record string
		cancel       bool
		want         error
	}{
		{name: "absent"},
		{name: "valid", record: "valid"},
		{name: "damaged", record: "damaged", want: ServiceConflict},
		{name: "canceled", record: "damaged", cancel: true, want: context.Canceled},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := t.TempDir()
			var want unitPaths
			switch row.record {
			case "valid":
				dir := filepath.Join(root, "systemd", "user")
				want = unitPaths{filepath.Join(dir, removeUnit), filepath.Join(dir, "default.target.wants", removeUnit)}
				removeWrite(t, root, registrationRecord, []byte(want.encode()))
			case "damaged":
				removeWrite(t, root, registrationRecord, []byte("damaged"))
			}
			work, cancel := context.WithCancel(t.Context())
			defer cancel()
			if row.cancel {
				cancel()
			}
			unit, link, err := updateRegistration(root, removeID)(work)
			if unit != want.unit || link != want.link || err != row.want {
				t.Fatalf("registration paths or error differ: paths match=%t, err=%v, want %v", unit == want.unit && link == want.link, err, row.want)
			}
		})
	}
}
