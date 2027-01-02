package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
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
	entered, result, _, err := recoverUpdate(t.Context(), root, "")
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

// The journal closes an update whose records are gone. Choosing the
// programs does not ask for them, so only the recovery itself fails.
func TestRecoverUpdateFailed(t *testing.T) {
	root, _, _ := updateFixture(t, false)
	removeWrite(t, root, "journal/operations.jsonl", []byte(repairUpdateOpener()+repairUpdateRecord("update", "operation", "done", "")))
	before := removeSnapshot(t, root)
	entered, result, answer, err := recoverUpdate(t.Context(), root, removeID)
	if !entered || err == nil || !result.Opening.Closed {
		t.Fatalf("recovery did not return its own error: entered=%t, closed=%t, err=%v", entered, result.Opening.Closed, err)
	}
	if answer.Token != update.ResultUnfinished || answer.Reason != update.ReasonRecordsNotReadable {
		t.Fatalf("answer = %+v, want unfinished, records_not_readable", answer)
	}
	if !maps.Equal(before, removeSnapshot(t, root)) {
		t.Fatal("the failed recovery changed the installation")
	}
	checkUpdateLocksReleased(t, root, "")
}

func TestHeldUpdateDriverRefusals(t *testing.T) {
	root, _, _ := updateFixture(t, false)
	before := removeSnapshot(t, root)
	t.Run("apply_development", func(t *testing.T) {
		entered, result, _, err := applyUpdate(t.Context(), root, "", run.ApplyRequest{})
		var refusal *update.Refusal
		if !entered || !errors.As(err, &refusal) || refusal.Reason != update.ReasonDevelopmentBuild || result != (run.ApplyResult{}) {
			t.Fatalf("development apply did not return its admission refusal: entered=%t, err=%v", entered, err)
		}
	})
	t.Run("discard_idle", func(t *testing.T) {
		entered, discarded, reconciled, _, err := discardUpdate(t.Context(), root, "", "op", "discard-pending-update")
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
	recovered := func(t *testing.T, root, expected string) (bool, error) {
		entered, _, _, err := recoverUpdate(t.Context(), root, expected)
		return entered, err
	}
	for _, row := range []struct {
		name, expected string
		mismatch       bool
		call           func(t *testing.T, root, expected string) (bool, error)
	}{
		{"recover_other", "lc_bbcdefghijklmnop", true, recovered},
		{"discard_other", "lc_bbcdefghijklmnop", true, func(t *testing.T, root, expected string) (bool, error) {
			entered, _, _, _, err := discardUpdate(t.Context(), root, expected, "op", "discard-pending-update")
			return entered, err
		}},
		{"apply_other", "lc_bbcdefghijklmnop", true, func(t *testing.T, root, expected string) (bool, error) {
			entered, _, _, err := applyUpdate(t.Context(), root, expected, run.ApplyRequest{})
			return entered, err
		}},
		{"same", removeID, false, recovered},
		{"empty", "", false, recovered},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, _, _ := updateFixture(t, false)
			if row.mismatch {
				removeHeld(t, root, ".owner.lock")
			}
			before := removeSnapshot(t, root)
			entered, err := row.call(t, root, row.expected)
			if row.mismatch {
				if entered || err != trust.ReasonInstallationInvalid {
					t.Fatalf("expected ID did not refuse before the busy operation pair: entered=%t, err=%v", entered, err)
				}
			} else if !entered || err != nil {
				t.Fatalf("matching or empty ID blocked recovery: entered=%t, err=%v", entered, err)
			}
			if !maps.Equal(before, removeSnapshot(t, root)) {
				t.Fatal("the run changed the installation")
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

// Nothing recovers a panic of the work. The scope, the session and the locks
// let go on its way out, and the next command reads what stands.
func TestHeldUpdatePanic(t *testing.T) {
	root, _, _ := updateFixture(t, false)
	before := removeSnapshot(t, root)
	value := &struct{ name string }{"fixture panic"}
	var seen any
	func() {
		defer func() { seen = recover() }()
		_, _ = withHeldUpdate(t.Context(), root, removeID, run.ReplacedRelease,
			func(context.Context, context.Context, port.Local, trust.UpdateSession) error { panic(value) })
	}()
	if seen != value {
		t.Errorf("the helper let out %v, want the value of the panic", seen)
	}
	if !maps.Equal(before, removeSnapshot(t, root)) {
		t.Error("the panic left a change in the installation")
	}
	checkUpdateLocksReleased(t, root, "")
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

func TestAnswerUpdatePlace(t *testing.T) {
	for _, ends := range []bool{false, true} {
		name := "live_work"
		if ends {
			name = "ended_work"
		}
		t.Run(name, func(t *testing.T) {
			root, _, _ := updateFixture(t, false)
			parent, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls []string
			ending := run.Ending{Command: update.ResultApply, Operation: "fixture"}
			want := run.Answer{Token: update.ResultUnfinished, Reason: update.ReasonProcessAlive}
			entered, answer, err := answerUpdate(parent, root, removeID,
				func(ctx context.Context, local port.Local, session trust.UpdateSession, got run.Ending) run.Answer {
					calls = append(calls, "finish")
					if got != ending || session.Observe == nil {
						t.Errorf("finish received the ending %+v, want %+v", got, ending)
					}
					if ctx.Err() != nil {
						t.Errorf("finish received an ended context: %v", ctx.Err())
					}
					if prefix, err := local.ReadPrefix(ctx); err != nil || prefix.InstallationID != removeID {
						t.Errorf("finish cannot read under the holds: %v", err)
					}
					return want
				},
				func(work, operation context.Context, local port.Local, _ trust.UpdateSession) run.Ending {
					calls = append(calls, "step")
					if ends {
						cancel()
					}
					if (work.Err() != nil) != ends || operation.Err() != nil || local.ReadPrefix == nil {
						t.Errorf("step received the wrong contexts: work=%v, operation=%v", work.Err(), operation.Err())
					}
					return ending
				})
			if !entered || err != nil || answer != want {
				t.Fatalf("answer = %+v, entered=%t, err=%v, want %+v", answer, entered, err, want)
			}
			if !slices.Equal(calls, []string{"step", "finish"}) {
				t.Fatalf("calls = %v, want one step and one finish behind it", calls)
			}
			checkUpdateLocksReleased(t, root, "")
		})
	}
}

// The closing question of the scope finds the exchanged lock. An error of the
// closing itself needs a failed flock or close, which no row can cause.
func TestAnswerUpdateLockLost(t *testing.T) {
	root, _, _ := updateFixture(t, false)
	entered, answer, err := answerUpdate(t.Context(), root, removeID,
		func(context.Context, port.Local, trust.UpdateSession, run.Ending) run.Answer {
			lock := filepath.Join(root, "run/operation.lock")
			removeMust(t, os.Rename(lock, filepath.Join(root, "run/operation.away")))
			removeWrite(t, root, "run/operation.lock", nil)
			return run.Answer{Token: update.ResultUpdated, Success: true, Operation: "fixture", Installed: "v1", Target: "v2", Object: "name"}
		},
		func(context.Context, context.Context, port.Local, trust.UpdateSession) run.Ending {
			return run.Ending{}
		})
	want := run.Answer{Token: update.ResultUnfinished, Reason: update.ReasonLockLost, Operation: "fixture", Installed: "v1", Target: "v2"}
	if !entered || err == nil || answer != want {
		t.Fatalf("answer = %+v, entered=%t, err=%v, want %+v", answer, entered, err, want)
	}
}

func TestAnswerUpdateFailedRun(t *testing.T) {
	root, _, _ := updateFixture(t, false)
	failure := errors.New("fixture run error")
	want := run.Answer{Token: update.ResultUpdatedNotReady, Reason: update.ReasonSettlementUnfinished, Operation: "fixture"}
	entered, answer, err := answerUpdate(t.Context(), root, removeID,
		func(_ context.Context, _ port.Local, _ trust.UpdateSession, ending run.Ending) run.Answer {
			if ending.Cause != failure {
				t.Errorf("finish saw the cause %v, want %v", ending.Cause, failure)
			}
			return want
		},
		func(context.Context, context.Context, port.Local, trust.UpdateSession) run.Ending {
			return run.Ending{Cause: failure}
		})
	if !entered || err != nil || answer != want {
		t.Fatalf("answer = %+v, entered=%t, err=%v, want %+v", answer, entered, err, want)
	}
	checkUpdateLocksReleased(t, root, "")
}

func TestUnheldAnswer(t *testing.T) {
	other := &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonCellDiffers, Object: "ckpt_fixture"}
	for _, row := range []struct {
		name  string
		err   error
		ended bool
		want  run.Answer
	}{
		{"busy", trust.ReasonInstallationBusy, false, run.Answer{Token: update.ResultUnfinished, Reason: update.ReasonBusy}},
		{"busy_ended", trust.ReasonInstallationBusy, true, run.Answer{Token: update.ResultUnfinished, Reason: update.ReasonBusy}},
		{"ended", context.Canceled, true, run.Answer{Token: update.ResultUnfinished, Reason: update.ReasonStateUnclear}},
		{"ended_wrapped", fmt.Errorf("fixture lock: %w", context.Canceled), true, run.Answer{Token: update.ResultUnfinished, Reason: update.ReasonStateUnclear}},
		{"canceled_live", context.Canceled, false, run.Answer{Token: update.ResultUnfinished, Reason: update.ReasonRecordsNotReadable}},
		{"refusal", &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonLockLost}, false, run.Answer{Token: update.ResultUnfinished, Reason: update.ReasonLockLost}},
		{"refusal_other", other, false, run.Answer{Token: update.ResultRefused, Reason: update.ReasonCellDiffers, Object: "ckpt_fixture"}},
		{"programs", errUpdateSourcePrograms, false, run.Answer{Token: update.ResultUnfinished, Reason: update.ReasonStateUnclear}},
		{"other", errors.New("fixture error"), false, run.Answer{Token: update.ResultUnfinished, Reason: update.ReasonRecordsNotReadable}},
	} {
		t.Run(row.name, func(t *testing.T) {
			work, cancel := context.WithCancel(t.Context())
			defer cancel()
			if row.ended {
				cancel()
			}
			if got := unheldAnswer(work, row.err); got != row.want {
				t.Fatalf("answer = %+v, want %+v", got, row.want)
			}
		})
	}
	t.Run("held_lock", func(t *testing.T) {
		root, _, _ := updateFixture(t, false)
		removeHeld(t, filepath.Join(root, "run"), "operation.lock")
		called := false
		entered, answer, err := answerUpdate(t.Context(), root, removeID,
			func(context.Context, port.Local, trust.UpdateSession, run.Ending) run.Answer {
				called = true
				return run.Answer{}
			},
			func(context.Context, context.Context, port.Local, trust.UpdateSession) run.Ending {
				called = true
				return run.Ending{}
			})
		want := run.Answer{Token: update.ResultUnfinished, Reason: update.ReasonBusy}
		if entered || called || answer != want || err != trust.ReasonInstallationBusy {
			t.Fatalf("answer = %+v, entered=%t, called=%t, err=%v, want %+v", answer, entered, called, err, want)
		}
	})
}

func TestAnswerUpdateInstalledTag(t *testing.T) {
	root, _, activated := updateFixture(t, false)
	generation, err := trust.LoadGeneration(root, activated)
	removeMust(t, err)
	if generation.Tag == "" || generation.Tag == "v9.9.9" {
		t.Fatalf("the fixture's tag %q tells nothing apart", generation.Tag)
	}
	for _, row := range []struct {
		name          string
		token         update.ResultToken
		answers, want string
	}{
		{"refused_unread", update.ResultRefused, "", generation.Tag},
		{"refused_read", update.ResultRefused, "v9.9.9", "v9.9.9"},
		{"unfinished_unread", update.ResultUnfinished, "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			entered, answer, err := answerUpdate(t.Context(), root, removeID,
				func(context.Context, port.Local, trust.UpdateSession, run.Ending) run.Answer {
					return run.Answer{Token: row.token, Reason: update.ReasonBusy, Installed: row.answers}
				},
				func(context.Context, context.Context, port.Local, trust.UpdateSession) run.Ending {
					return run.Ending{}
				})
			want := run.Answer{Token: row.token, Reason: update.ReasonBusy, Installed: row.want}
			if !entered || err != nil || answer != want {
				t.Fatalf("answer = %+v, entered=%t, err=%v, want %+v", answer, entered, err, want)
			}
		})
	}
	t.Run("session", func(t *testing.T) {
		entered, err := withHeldUpdate(t.Context(), root, "", run.ReplacedRelease,
			func(_, _ context.Context, _ port.Local, session trust.UpdateSession) error {
				if got := sessionInstalledTag(session); got != generation.Tag {
					t.Errorf("the good session gave %q, want %q", got, generation.Tag)
				}
				absent, failed := session, session
				absent.Observe = func() (trust.UpdateObservation, error) {
					observation, err := session.Observe()
					observation.Activated = removeOtherGeneration
					return observation, err
				}
				if got := sessionInstalledTag(absent); got != "" {
					t.Errorf("a generation that does not exist gave %q", got)
				}
				failed.Observe = func() (trust.UpdateObservation, error) {
					observation, err := session.Observe()
					removeMust(t, err)
					return observation, errors.New("fixture observation error")
				}
				if got := sessionInstalledTag(failed); got != "" {
					t.Errorf("a failed observation gave %q", got)
				}
				return nil
			})
		if !entered || err != nil {
			t.Fatalf("the tag spoiled the held update: entered=%t, err=%v", entered, err)
		}
	})
}

func updateHostUnasked(t *testing.T) func(*localcell.Cell, context.Context) bool {
	return func(*localcell.Cell, context.Context) bool {
		t.Errorf("the service host was asked")
		return true
	}
}

func TestUpdateIdle(t *testing.T) {
	root, _, activated := updateFixture(t, false)
	generation, err := trust.LoadGeneration(root, activated)
	removeMust(t, err)
	before := removeSnapshot(t, root)
	for _, row := range []struct {
		name    string
		request UpdateRequest
		reason  update.ResultReason
		target  string
	}{
		{"continue", UpdateRequest{Command: update.ResultApply, ReleaseTag: "v1.2.3"}, update.ReasonNothingPending, ""},
		{"discard", UpdateRequest{Command: update.ResultDiscard, Operation: "update_abcdefghijklmnop", Confirmation: "discard-pending-update", ReleaseTag: "v1.2.3"},
			update.ReasonNothingToDiscard, ""},
		// The admission asks for the release first, so this set does not exist.
		{"start", UpdateRequest{Command: update.ResultApply, SetDir: filepath.Join(root, "set")}, update.ReasonDevelopmentBuild, ""},
		// With a release it asks for the channel next, and the fixture's is not ours.
		{"start_release", UpdateRequest{Command: update.ResultApply, SetDir: filepath.Join(root, "set"), ReleaseTag: "v9.9.9"}, update.ReasonCellDiffers, "v9.9.9"},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.request.Root = root
			want := UpdateResult{Token: update.ResultRefused, Reason: row.reason, InstallationID: removeID, Installed: generation.Tag, Target: row.target,
				Registration: RepairUnregistered, DesiredState: "stopped"}
			if got := runUpdate(t.Context(), row.request, updateHostUnasked(t)); got != want {
				t.Errorf("result = %+v, want %+v", got, want)
			}
			if !maps.Equal(before, removeSnapshot(t, root)) {
				t.Error("the refusal changed the installation")
			}
			checkUpdateLocksReleased(t, root, "")
		})
	}
}

// Only a record that is proved absent is not_installed. One that stands, or that
// nobody can look for, stays unreadable.
func TestUpdateWithoutInstallation(t *testing.T) {
	notInstalled := UpdateResult{Token: update.ResultRefused, Reason: update.ReasonNotInstalled}
	unreadable := UpdateResult{Token: update.ResultUnfinished, Reason: update.ReasonRecordsNotReadable}
	missing := func(t *testing.T) string {
		parent := t.TempDir()
		removeMust(t, os.Chmod(parent, 0o700))
		return filepath.Join(parent, "c")
	}
	for _, row := range []struct {
		name   string
		root   func(*testing.T) string
		closed bool
		want   UpdateResult
	}{
		{"no_root", missing, false, notInstalled},
		{"empty_folder", func(t *testing.T) string {
			root := missing(t)
			removeMust(t, os.Mkdir(root, 0o700))
			return root
		}, false, notInstalled},
		{"record_gone", func(t *testing.T) string {
			root := repairFixture(t)
			removeMust(t, os.Remove(filepath.Join(root, removeMarker)))
			return root
		}, false, notInstalled},
		{"damaged_record", func(t *testing.T) string {
			root := missing(t)
			removeWrite(t, root, removeMarker, []byte("{}"))
			return root
		}, false, unreadable},
		{"record_is_link", func(t *testing.T) string {
			root := missing(t)
			removeMust(t, os.Mkdir(root, 0o700))
			removeMust(t, os.Symlink("absent", filepath.Join(root, removeMarker)))
			return root
		}, false, unreadable},
		// The record is good, but nobody can ask for its name.
		{"closed_folder", repairFixture, true, unreadable},
		{"root_is_link", func(t *testing.T) string {
			root := missing(t)
			removeMust(t, os.Symlink("absent", root))
			return root
		}, false, unreadable},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := row.root(t)
			before := removeSnapshot(t, filepath.Dir(root))
			if row.closed {
				t.Cleanup(func() { removeMust(t, os.Chmod(root, 0o700)) })
				removeMust(t, os.Chmod(root, 0))
			}
			for _, request := range []UpdateRequest{
				{Command: update.ResultApply, SetDir: filepath.Join(root, "set")},
				{Command: update.ResultApply},
				{Command: update.ResultDiscard, Operation: "update_abcdefghijklmnop", Confirmation: "discard-pending-update"},
			} {
				request.Root, request.ReleaseTag = root, "v0.0.348"
				if got := runUpdate(t.Context(), request, updateHostUnasked(t)); got != row.want {
					t.Errorf("command %d with set %t = %+v, want %+v", request.Command, request.SetDir != "", got, row.want)
				}
			}
			if row.closed {
				removeMust(t, os.Chmod(root, 0o700))
			}
			if !maps.Equal(before, removeSnapshot(t, filepath.Dir(root))) {
				t.Error("the answer changed the folder")
			}
		})
	}
}

// A call would find the lock held and answer busy.
func TestUpdateUnknownCommand(t *testing.T) {
	root, _, _ := updateFixture(t, false)
	removeHeld(t, filepath.Join(root, "run"), "operation.lock")
	for _, command := range []update.ResultCommand{0, update.ResultStatus} {
		for _, set := range []string{"", filepath.Join(root, "set")} {
			got := runUpdate(t.Context(), UpdateRequest{Command: command, Root: root, SetDir: set, ReleaseTag: "v1.2.3"}, updateHostUnasked(t))
			if got.Token != update.ResultUnfinished || got.Reason != update.ReasonStateUnclear || got.InstallationID != removeID {
				t.Errorf("command %d gave %+v", command, got)
			}
		}
	}
}

func TestUpdateAsksAfterRelease(t *testing.T) {
	root, _, _ := updateFixture(t, false)
	removeHeld(t, filepath.Join(root, "run"), "operation.lock")
	asked := 0
	got := runUpdate(t.Context(), UpdateRequest{Command: update.ResultApply, Root: root}, func(cell *localcell.Cell, ctx context.Context) bool {
		asked++
		if cell == nil || ctx != t.Context() {
			t.Errorf("the question did not get the cell and the caller's context")
		}
		checkUpdateLocksReleased(t, root, "run/operation.lock")
		return true
	})
	if asked != 1 || !got.HostRunning || got.Token != update.ResultUnfinished || got.Reason != update.ReasonBusy {
		t.Fatalf("the host was asked %d times for %+v", asked, got)
	}
}

func TestUpdateHostRunning(t *testing.T) {
	for _, row := range []struct {
		name    string
		status  int // Zero for no listener.
		running bool
	}{
		{"answers", http.StatusOK, true},
		{"deferred", http.StatusAccepted, true},
		{"refuses", http.StatusUnauthorized, false},
		{"silent", 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, _, _ := updateFixture(t, false)
			removeHeld(t, root, ".service-host.lock")
			asked, want := func() []string { return nil }, []string(nil)
			if row.status != 0 {
				asked, want = repairControl(t, root, row.status), []string{"/observe"}
			}
			got := Update(t.Context(), UpdateRequest{Command: update.ResultApply, Root: root})
			if got.Token != update.ResultUnfinished || got.Reason != update.ReasonBusy || got.HostRunning != row.running {
				t.Errorf("result = %+v, want unfinished, busy and a running host %t", got, row.running)
			}
			if calls := asked(); !slices.Equal(calls, want) {
				t.Errorf("the host saw %v, want %v", calls, want)
			}
		})
	}
}

func TestRecoverUpdateNeverAsks(t *testing.T) {
	root, _, _ := updateFixture(t, false)
	removeHeld(t, root, ".service-host.lock")
	asked := repairControl(t, root, http.StatusOK)
	entered, _, answer, err := recoverUpdate(t.Context(), root, removeID)
	if entered || err != trust.ReasonInstallationBusy || answer.Reason != update.ReasonBusy {
		t.Fatalf("answer = %+v, entered=%t, err=%v, want a busy host", answer, entered, err)
	}
	if calls := asked(); len(calls) != 0 {
		t.Fatalf("a start asked the host for %v", calls)
	}
}

func TestUpdateAdvice(t *testing.T) {
	for _, row := range []struct {
		name, record, state string // An empty state is a damaged descriptor.
		ended               bool
		registration        RepairRegistration
		unit, desired       string
	}{
		{name: "none", state: "stopped", registration: RepairUnregistered, desired: "stopped"},
		{name: "none_state_damaged", registration: RepairUnregistered},
		{name: "running", record: "recorded", state: "running", registration: RepairRegistered, unit: removeUnit, desired: "running"},
		{name: "stopped", record: "recorded", state: "stopped", registration: RepairRegistered, unit: removeUnit, desired: "stopped"},
		{name: "maintenance", record: "recorded", state: "maintenance"},
		{name: "state_damaged", record: "recorded"},
		{name: "record_damaged", record: "damaged", state: "stopped", registration: RepairRegistrationUnreadable, desired: "stopped"},
		{name: "ended_work", record: "recorded", state: "running", ended: true, registration: RepairRegistered, unit: removeUnit, desired: "running"},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, _, _ := updateFixture(t, false)
			if row.state == "" {
				removeWrite(t, root, removeDescriptor, []byte("damaged"))
			} else if d := serviceDescriptor(t, root); d.DesiredState != row.state {
				d.DesiredState, d.Revision = row.state, d.Revision+1
				repairReplace(t, root, removeDescriptor, d)
			}
			switch row.record {
			case "recorded":
				repairRecorded(t, root)
			case "damaged":
				removeWrite(t, root, registrationRecord, []byte("damaged"))
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			token, reason := update.ResultRefused, update.ReasonNothingPending
			if row.ended {
				cancel()
				token, reason = update.ResultUnfinished, update.ReasonStateUnclear
			}
			got := runUpdate(ctx, UpdateRequest{Command: update.ResultApply, Root: root}, updateHostUnasked(t))
			if got.Registration != row.registration || got.Unit != row.unit || got.DesiredState != row.desired {
				t.Errorf("advice = %q, %q, %q, want %q, %q, %q", got.Registration, got.Unit, got.DesiredState, row.registration, row.unit, row.desired)
			}
			if got.Token != token || got.Reason != reason || got.Stopped != row.ended {
				t.Errorf("answer = %s, %s, stopped %t, want %s, %s, stopped %t", got.Token, got.Reason, got.Stopped, token, reason, row.ended)
			}
		})
	}
}

func TestUpdateValue(t *testing.T) {
	forwarded := func(held bool, shortage port.Shortage) run.ApplyResult {
		return run.ApplyResult{Reconciled: run.Reconciled{ForwardResult: run.ForwardResult{Forwarded: port.Forwarded{Held: held, Shortage: shortage}}}}
	}
	refused := run.Answer{Token: update.ResultRefused, Reason: update.ReasonSetNotAccepted}
	refusedValue := UpdateResult{Token: update.ResultRefused, Reason: update.ReasonSetNotAccepted, InstallationID: removeID}
	with := func(value UpdateResult, change func(*UpdateResult)) UpdateResult {
		change(&value)
		return value
	}
	apply := UpdateRequest{Command: update.ResultApply, ReleaseTag: "v3"}
	start, discard := apply, apply
	start.SetDir, discard.SetDir, discard.Command = "/set", "/set", update.ResultDiscard
	for _, row := range []struct {
		name    string
		request UpdateRequest
		result  run.ApplyResult
		answer  run.Answer
		stopped bool
		want    UpdateResult
	}{
		{name: "members", request: start, stopped: true,
			answer: run.Answer{Token: update.ResultHeld, Reason: update.ReasonActivationPending, Success: true, Operation: "op", Installed: "v1", Target: "v2", Object: "name"},
			want: UpdateResult{Token: update.ResultHeld, Reason: update.ReasonActivationPending, Success: true, InstallationID: removeID,
				Operation: "op", Installed: "v1", Target: "v2", Object: "name", Stopped: true}},
		{name: "leftover", request: apply,
			answer: run.Answer{Token: update.ResultRefused, Reason: update.ReasonLeftoverUnexplained, Object: "journal/updates/x.json"},
			want:   UpdateResult{Token: update.ResultRefused, Reason: update.ReasonLeftoverUnexplained, InstallationID: removeID, Object: "journal/updates/x.json"}},
		{name: "checkpoint", request: apply,
			answer: run.Answer{Token: update.ResultRefused, Reason: update.ReasonCellDiffers, Object: "ckpt_abcdefghijklmnop"},
			want:   UpdateResult{Token: update.ResultRefused, Reason: update.ReasonCellDiffers, InstallationID: removeID, Object: "ckpt_abcdefghijklmnop"}},
		{name: "held_bytes", request: apply, result: forwarded(true, port.Shortage{Bytes: 1}), answer: refused, want: with(refusedValue, func(v *UpdateResult) { v.NoSpace = true })},
		{name: "held_names", request: apply, result: forwarded(true, port.Shortage{Inodes: 1}), answer: refused, want: with(refusedValue, func(v *UpdateResult) { v.NoSpace = true })},
		{name: "held_alone", request: apply, result: forwarded(true, port.Shortage{}), answer: refused, want: refusedValue},
		{name: "short_alone", request: apply, result: forwarded(false, port.Shortage{Bytes: 1, Inodes: 1}), answer: refused, want: refusedValue},
		{name: "set_refused", request: start, answer: refused, want: with(refusedValue, func(v *UpdateResult) { v.Target = "v3" })},
		{name: "no_set_refused", request: apply, answer: refused, want: refusedValue},
		{name: "discard_refused", request: discard, answer: refused, want: refusedValue},
		{name: "update_open", request: start, result: run.ApplyResult{Kind: run.ApplyUpdateOpen}, answer: refused, want: with(refusedValue, func(v *UpdateResult) { v.SetUnused = true })},
		{name: "names_due", request: start, result: run.ApplyResult{Kind: run.ApplyNamesDue}, answer: refused, want: with(refusedValue, func(v *UpdateResult) { v.Target = "v3" })},
		{name: "set_unfinished", request: start, answer: run.Answer{Token: update.ResultUnfinished, Reason: update.ReasonRecordsNotReadable},
			want: UpdateResult{Token: update.ResultUnfinished, Reason: update.ReasonRecordsNotReadable, InstallationID: removeID}},
		{name: "target_read", request: start, answer: run.Answer{Token: update.ResultRefused, Reason: update.ReasonUpdateCommitted, Target: "v2"},
			want: UpdateResult{Token: update.ResultRefused, Reason: update.ReasonUpdateCommitted, InstallationID: removeID, Target: "v2"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := updateValue(row.request, removeID, row.result, row.answer, row.stopped); got != row.want {
				t.Errorf("value = %+v, want %+v", got, row.want)
			}
		})
	}
}
