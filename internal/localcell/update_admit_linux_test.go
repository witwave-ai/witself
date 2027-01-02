//go:build linux

package localcell

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
	"golang.org/x/sys/unix"
)

func updateAdmissionTestSource() port.Source {
	source := updateReferenceUnboundSource()
	return port.Source{Generation: source.generation, Receipt: source.receipt, PostgreSQL: "16.7", Core: 100}
}

func checkUpdateAdmissionRefusal(t *testing.T, got port.Layouts, err error, token update.ResultToken, reason update.ResultReason) {
	t.Helper()
	refusal, ok := err.(*update.Refusal)
	if !ok || refusal == nil {
		t.Fatalf("ReadSource returned %v, want *update.Refusal (%s, %s)", err, token, reason)
	}
	if refusal.Token != token || refusal.Reason != reason || refusal.Object != "" {
		t.Fatalf("ReadSource refusal = %s, want %s, %s and an empty object", refusal, token, reason)
	}
	if got != (port.Layouts{}) {
		t.Fatal("ReadSource returned layouts with a refusal")
	}
}

func observeUpdateAdmissionSource(ctx context.Context, t *testing.T, c *Cell, scope *updateCommandScope, source port.Source) (port.Layouts, error) {
	t.Helper()
	before := updateHoldTree(t, c)
	got, err := scope.readUpdateSource(ctx, source)
	updateHoldUnchanged(t, c, before)
	return got, err
}

func observedUpdateAdmissionSource(scope *updateCommandScope) *updateSourceAdmission {
	scope.mu.Lock()
	defer scope.mu.Unlock()
	return scope.sourceAdmission
}

func TestReadUpdateSourceAccepted(t *testing.T) {
	for _, name := range []string{"virgin", "counter_without_record", "empty_updates", "pending_counter", "bound_row", "version_line", "version_patch_line", "legacy_principal_layout"} {
		t.Run(name, func(t *testing.T) {
			withColdAdmissionScope(t, func(c *Cell, m *Manifest) {
				seedUpdateReapIdleJournal(t, updateStore{cell: c})
				switch name {
				case "version_line":
					m.PostgreSQLVersion = "postgres (PostgreSQL) 16.7"
				case "version_patch_line":
					m.PostgreSQLVersion = "postgres (PostgreSQL) 16.7.1"
				case "legacy_principal_layout":
					m.PrincipalLayoutVersion, m.PrincipalRoles = 0, nil
				}
			}, func(c *Cell, scope *updateCommandScope) {
				s := *scope.store
				source := updateAdmissionTestSource()
				wantLayouts := port.Layouts{Cell: 1, Principals: 1}
				wantFloor, wantMinimum := 1, 0
				wantVersion := "16.7"
				var prior *updateReferenceRecord
				switch name {
				case "counter_without_record":
					seedUpdateStoreCounter(t, s, updateCounter{s.scope, 2})
					wantFloor, wantMinimum = 2, 2
				case "empty_updates":
					updateHoldCheck(t, os.Mkdir(c.path("journal", "updates"), 0o700))
				case "pending_counter":
					updateReferenceTestWrite(t, s, ".pending-1", []byte("{"))
				case "bound_row":
					fixture := updateReferenceTestFixture(s)
					fixture.write(t, s)
					source.Commitment, prior = fixture.source.commitment, fixture.record
					wantFloor, wantMinimum = fixture.counter, fixture.counter
				case "version_line":
					wantVersion = "postgres (PostgreSQL) 16.7"
				case "version_patch_line":
					wantVersion = "postgres (PostgreSQL) 16.7.1"
				case "legacy_principal_layout":
					wantLayouts.Principals = 0
				}

				got, err := observeUpdateAdmissionSource(t.Context(), t, c, scope, source)
				updateHoldCheck(t, err)
				if got != wantLayouts {
					t.Fatalf("ReadSource layouts = %+v, want %+v", got, wantLayouts)
				}
				admission := observedUpdateAdmissionSource(scope)
				if admission == nil || admission.postgresVersion != wantVersion || admission.coreVersion != 100 {
					t.Fatal("ReadSource did not keep the observed versions")
				}
				ref := admission.reference
				if prior == nil {
					assertUpdateFirstReference(t, s, ref, updateReferenceUnboundSource(), wantFloor, wantMinimum, wantMinimum != 0)
				} else if ref.updateRetainedReference != (updateRetainedReference{s.scope, wantFloor, prior.Lineage, prior.Data}) ||
					ref.binding != prior.Binding || !ref.counterPresent || ref.spendMinimum() != wantMinimum {
					t.Fatal("ReadSource did not keep the retained reference and full binding")
				}
			})
		})
	}
}

func TestReadUpdateSourceVersions(t *testing.T) {
	for _, row := range []struct {
		name, postgres string
		core           int
		reason         update.ResultReason
	}{
		{"postgres_missing", "", 100, "cell_never_started"},
		{"core_missing", "16.7", 0, "cell_never_started"},
		{"postgres_differs", "16.6", 100, "cell_differs"},
		{"core_differs", "16.7", 99, "cell_differs"},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, func(c *Cell, m *Manifest) {
				seedUpdateReapIdleJournal(t, updateStore{cell: c})
				m.PostgreSQLVersion, m.LastVerifiedSchemaVersion = row.postgres, row.core
			}, func(c *Cell, scope *updateCommandScope) {
				got, err := observeUpdateAdmissionSource(t.Context(), t, c, scope, updateAdmissionTestSource())
				checkUpdateAdmissionRefusal(t, got, err, update.ResultRefused, row.reason)
			})
		})
	}
}

func TestReadUpdateSourceAbsentLog(t *testing.T) {
	for _, name := range []string{"virgin", "empty_updates", "counter", "journal_name", "bound_row", "unreadable_updates", "dangling_updates"} {
		t.Run(name, func(t *testing.T) {
			withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
				s := *scope.store
				source := updateAdmissionTestSource()
				want := update.ResultReason("history_missing")
				switch name {
				case "virgin":
					want = "cell_never_started"
				case "empty_updates":
					updateHoldCheck(t, os.Mkdir(c.path("journal", "updates"), 0o700))
					want = "cell_never_started"
				case "counter":
					seedUpdateStoreCounter(t, s, updateCounter{s.scope, 1})
				case "journal_name":
					updateHoldCheck(t, os.WriteFile(c.path("journal", "update-x"), nil, 0o600))
				case "bound_row":
					source.Commitment = update.Digest([]byte("selected binding"))
				case "unreadable_updates":
					updateHoldCheck(t, os.WriteFile(c.path("journal", "updates"), nil, 0o600))
				case "dangling_updates":
					updateHoldCheck(t, os.Symlink("missing", c.path("journal", "updates")))
				}
				got, err := observeUpdateAdmissionSource(t.Context(), t, c, scope, source)
				checkUpdateAdmissionRefusal(t, got, err, update.ResultRefused, want)
			})
		})
	}
}

func TestReadUpdateSourceRecords(t *testing.T) {
	for _, row := range []struct {
		name   string
		token  update.ResultToken
		reason update.ResultReason
	}{
		{"bound_without_record", update.ResultRefused, "history_missing"},
		{"unbound_with_record", update.ResultRefused, "history_missing"},
		{"damaged_counter", update.ResultUnfinished, "records_not_readable"},
		{"foreign_name", update.ResultRefused, "leftover_unexplained"},
		{"damaged_log", update.ResultUnfinished, "records_not_readable"},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, func(c *Cell, _ *Manifest) {
				if row.name == "damaged_log" {
					repairSeed(t, c, "{,}\n")
				} else {
					seedUpdateReapIdleJournal(t, updateStore{cell: c})
				}
			}, func(c *Cell, scope *updateCommandScope) {
				s := *scope.store
				source := updateAdmissionTestSource()
				switch row.name {
				case "bound_without_record":
					fixture := updateReferenceTestFixture(s)
					source.Commitment = fixture.source.commitment
					fixture.record = nil
					fixture.write(t, s)
				case "unbound_with_record":
					updateReferenceTestFixture(s).write(t, s)
				case "damaged_counter":
					updateReferenceTestWrite(t, s, "high-water.json", []byte("{"))
				case "foreign_name":
					seedUpdateStoreCounter(t, s, updateCounter{s.scope, 2})
					updateReferenceTestWrite(t, s, "foreign", []byte{})
				}
				got, err := observeUpdateAdmissionSource(t.Context(), t, c, scope, source)
				checkUpdateAdmissionRefusal(t, got, err, row.token, row.reason)
			})
		})
	}
}

func TestReadUpdateSourceFirstRefusal(t *testing.T) {
	for _, row := range []struct {
		name                   string
		missingVersion, badLog bool
		boundSource, extraFile bool
		token                  update.ResultToken
		reason                 update.ResultReason
	}{
		{"versions_before_log", true, true, false, false, update.ResultRefused, "cell_never_started"},
		{"log_before_reference", false, true, true, false, update.ResultUnfinished, "records_not_readable"},
		{"reference_before_names", false, false, true, true, update.ResultRefused, "history_missing"},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, func(c *Cell, m *Manifest) {
				if row.missingVersion {
					m.PostgreSQLVersion = ""
				}
				if row.badLog {
					repairSeed(t, c, "{,}\n")
				} else {
					seedUpdateReapIdleJournal(t, updateStore{cell: c})
				}
			}, func(c *Cell, scope *updateCommandScope) {
				s := *scope.store
				source := updateAdmissionTestSource()
				if row.boundSource {
					seedUpdateStoreCounter(t, s, updateCounter{s.scope, 2})
					source.Commitment = update.Digest([]byte("selected binding"))
				}
				if row.extraFile {
					updateReferenceTestWrite(t, s, "foreign", []byte{})
				}
				got, err := observeUpdateAdmissionSource(t.Context(), t, c, scope, source)
				checkUpdateAdmissionRefusal(t, got, err, row.token, row.reason)
			})
		})
	}
}

func TestReadUpdateSourceEndedAndLost(t *testing.T) {
	for _, row := range []struct {
		name   string
		token  update.ResultToken
		reason update.ResultReason
		cause  error
	}{
		{"cancelled", update.ResultRefused, "stopped", context.Canceled},
		{"closed_pair", update.ResultUnfinished, "lock_lost", errUpdateStoreScope},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, func(c *Cell, _ *Manifest) {
				seedUpdateReapIdleJournal(t, updateStore{cell: c})
			}, func(c *Cell, scope *updateCommandScope) {
				ctx := t.Context()
				if row.name == "cancelled" {
					asked, cancel := context.WithCancel(ctx)
					ctx = WithUpdateOperation(asked, ctx)
					cancel()
				} else {
					updateHoldCheck(t, scope.store.hold.Close())
				}
				got, err := observeUpdateAdmissionSource(ctx, t, c, scope, updateAdmissionTestSource())
				checkUpdateAdmissionRefusal(t, got, err, row.token, row.reason)
				if !errors.Is(err, row.cause) {
					t.Fatal("ReadSource refusal lost its cause")
				}
			})
		})
	}
}

func TestReadUpdateSourceOnlyKeepsSuccess(t *testing.T) {
	for _, name := range []string{"refused_retry", "lost_after_read"} {
		t.Run(name, func(t *testing.T) {
			withColdAdmissionScope(t, func(c *Cell, _ *Manifest) {
				seedUpdateReapIdleJournal(t, updateStore{cell: c})
			}, func(c *Cell, scope *updateCommandScope) {
				ctx := t.Context()
				source := updateAdmissionTestSource()
				original := scope.store.installation
				checks, failAt := 0, 0
				scope.store.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
					checks++
					if checks == failAt {
						return errUpdateStoreScope
					}
					return original.RevalidateInstallation(ctx, root)
				})
				_, err := observeUpdateAdmissionSource(ctx, t, c, scope, source)
				updateHoldCheck(t, err)
				if observedUpdateAdmissionSource(scope) == nil || checks < 2 {
					t.Fatal("successful source read did not leave a record under checked holds")
				}
				token := update.ResultRefused
				reason := update.ResultReason("cell_differs")
				if name == "refused_retry" {
					source.Core++
				} else {
					// In the same successful read, the last revalidation is the
					// scope check after the source and inventory have been read.
					failAt = checks * 2
					token, reason = update.ResultUnfinished, "lock_lost"
				}
				got, err := observeUpdateAdmissionSource(ctx, t, c, scope, source)
				checkUpdateAdmissionRefusal(t, got, err, token, reason)
				if observedUpdateAdmissionSource(scope) != nil {
					t.Fatal("failed source read left an admission record")
				}
			})
		})
	}
}

func TestUpdateAdmissionRefusal(t *testing.T) {
	for _, row := range []struct {
		name   string
		stage  updateAdmissionStage
		cause  error
		ended  bool
		reason update.ResultReason
	}{
		{"cancelled_scope", updateAdmissionManifest, errUpdateStoreScope, true, "lock_lost"},
		{"joined_cold_hold", updateAdmissionManifest, errors.Join(context.Canceled, errUpdateColdHold), false, "lock_lost"},
		{"unavailable_scope", updateAdmissionManifest, errUpdateCommandUnavailable, false, "lock_lost"},
		{"step_deadline", updateAdmissionManifest, context.DeadlineExceeded, false, "records_not_readable"},
		{"partial_names", updateAdmissionNames, errUpdatePartialState, false, "records_not_readable"},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if row.ended {
				cancel()
			}
			err := updateAdmissionRefusal(ctx, row.cause, row.stage)
			checkUpdateAdmissionRefusal(t, port.Layouts{}, err, update.ResultUnfinished, row.reason)
			if !errors.Is(err, row.cause) {
				t.Fatal("admission translation lost its cause")
			}
		})
	}
}

func TestReadUpdateAdmissionServiceArtifacts(t *testing.T) {
	for _, row := range []struct {
		name                     string
		registration, unit, link updateTxnPresence
	}{
		{"absent_in_shared_config", updateAdmissionAbsent, updateAdmissionAbsent, updateAdmissionAbsent},
		{"registration_owned", updateAdmissionOwned, updateAdmissionAbsent, updateAdmissionAbsent},
		{"registration_other_unit", updateTxnUnknown, updateAdmissionAbsent, updateAdmissionAbsent},
		{"registration_other_link", updateTxnUnknown, updateAdmissionAbsent, updateAdmissionAbsent},
		{"registration_unit_only", updateTxnUnknown, updateAdmissionAbsent, updateAdmissionAbsent},
		{"registration_link_only", updateTxnUnknown, updateAdmissionAbsent, updateAdmissionAbsent},
		{"registration_error", updateTxnUnknown, updateAdmissionAbsent, updateAdmissionAbsent},
		{"relative_paths", updateTxnUnknown, updateTxnUnknown, updateTxnUnknown},
		{"unit_owned", updateAdmissionAbsent, updateAdmissionOwned, updateAdmissionAbsent},
		{"unit_changed", updateAdmissionAbsent, updateTxnUnknown, updateAdmissionAbsent},
		{"unit_dangling", updateAdmissionAbsent, updateTxnUnknown, updateAdmissionAbsent},
		{"link_owned", updateAdmissionAbsent, updateAdmissionAbsent, updateAdmissionOwned},
		{"link_changed", updateAdmissionAbsent, updateAdmissionAbsent, updateTxnUnknown},
		{"unit_without_descriptor", updateAdmissionAbsent, updateTxnUnknown, updateAdmissionAbsent},
		{"link_without_descriptor", updateAdmissionAbsent, updateAdmissionAbsent, updateTxnUnknown},
		{"damaged_descriptor", updateTxnUnknown, updateTxnUnknown, updateTxnUnknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, func(c *Cell, _ *Manifest) {
				seedUpdateReapIdleJournal(t, updateStore{cell: c})
			}, func(c *Cell, scope *updateCommandScope) {
				adapter, _, manager := systemdFixture(t)
				d := coldAdmissionServiceDescriptor(scope.store.scope)
				adapter.uid, manager.descriptor = d.UID, d
				unit, link := adapter.SystemdUnitPaths(d)
				updateHoldCheck(t, os.MkdirAll(filepath.Dir(link), 0o700))
				switch row.name {
				case "unit_without_descriptor", "link_without_descriptor":
				case "damaged_descriptor":
					updateHoldCheck(t, os.WriteFile(c.path("service", "descriptor.json"), []byte("{"), 0o600))
				default:
					writeColdAdmissionDescriptor(t, c, d)
				}

				var registrationUnit, registrationLink string
				var registrationErr error
				relativeStats := 0
				switch row.name {
				case "absent_in_shared_config":
					updateHoldCheck(t, os.Chmod(filepath.Join(adapter.home, ".config"), 0o770))
					updateHoldCheck(t, os.Chmod(filepath.Dir(link), 0o770))
				case "registration_owned":
					registrationUnit, registrationLink = unit, link
				case "registration_other_unit":
					registrationUnit, registrationLink = unit+"-foreign", link
				case "registration_other_link":
					registrationUnit, registrationLink = unit, link+"-foreign"
				case "registration_unit_only":
					registrationUnit = unit
				case "registration_link_only":
					registrationLink = link
				case "registration_error":
					registrationUnit, registrationLink = unit, link
					registrationErr = errors.New("fixture registration read failed")
				case "relative_paths":
					adapter.unitDir = ""
					adapter.inspectFile = func(string) (os.FileInfo, error) {
						relativeStats++
						return nil, os.ErrNotExist
					}
				case "unit_owned", "unit_changed", "unit_without_descriptor":
					rendered, err := RenderSystemdUserUnit(d)
					updateHoldCheck(t, err)
					if row.name == "unit_changed" {
						rendered[0] = '!'
					}
					updateHoldCheck(t, os.WriteFile(unit, rendered, 0o600))
				case "unit_dangling":
					updateHoldCheck(t, os.Symlink(unit+"-absent", unit))
				case "link_owned", "link_without_descriptor":
					updateHoldCheck(t, os.Symlink(unit, link))
				case "link_changed":
					// Keep the unit absent so its own ownership check cannot reject the link.
					updateHoldCheck(t, os.Symlink(unit+"-foreign", link))
				}

				// The manager's fixture cell is separate from its temporary home.
				serviceHome := &Cell{cfg: Config{Root: adapter.runtimeDir}}
				cellBefore, serviceBefore := updateHoldTree(t, c), updateHoldTree(t, serviceHome)
				reads := 0
				got, err := scope.readUpdateServiceArtifacts(t.Context(), adapter, func(context.Context) (string, string, error) {
					reads++
					return registrationUnit, registrationLink, registrationErr
				})
				updateHoldUnchanged(t, c, cellBefore)
				updateHoldUnchanged(t, serviceHome, serviceBefore)
				if row.name == "damaged_descriptor" {
					if !errors.Is(err, errUpdateServiceUnverified) {
						t.Fatalf("damaged descriptor returned %v, want service verification error", err)
					}
				} else {
					updateHoldCheck(t, err)
				}
				if got.registration != row.registration || got.unit != row.unit || got.link != row.link {
					t.Fatalf("registration, unit, link = %v, %v, %v, want %v, %v, %v",
						got.registration, got.unit, got.link, row.registration, row.unit, row.link)
				}
				wantReads := 1
				if row.name == "relative_paths" || row.name == "damaged_descriptor" {
					wantReads = 0
				}
				if reads != wantReads || len(manager.calls) != 0 {
					t.Fatalf("registration reads = %d, manager calls = %d, want %d and 0", reads, len(manager.calls), wantReads)
				}
				if relativeStats != 0 {
					t.Fatal("relative planned paths reached lstat")
				}
			})
		})
	}
}

func TestAdmitUpdateColdService(t *testing.T) {
	for _, row := range []struct {
		name        string
		reason      update.ResultReason
		cause       error
		wantManager bool
	}{
		{name: "not_registered", wantManager: true},
		{name: "manager_unavailable", reason: "processes_not_visible", cause: errUpdateAdmissionManager, wantManager: true},
		{name: "unit_without_descriptor", reason: "cell_differs", cause: errUpdateServiceUnverified},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, func(c *Cell, _ *Manifest) {
				seedUpdateReapIdleJournal(t, updateStore{cell: c})
			}, func(c *Cell, scope *updateCommandScope) {
				requireUpdateBudgetTestVolume(t, scope)
				adapter, _, manager := systemdFixture(t)
				d := coldAdmissionServiceDescriptor(scope.store.scope)
				adapter.uid, manager.descriptor = d.UID, d
				manager.unavailable = row.name == "manager_unavailable"
				unit, link := adapter.SystemdUnitPaths(d)
				var registrationUnit, registrationLink, descriptor string
				if row.name == "unit_without_descriptor" {
					rendered, err := RenderSystemdUserUnit(d)
					updateHoldCheck(t, err)
					updateHoldCheck(t, os.MkdirAll(filepath.Dir(unit), 0o700))
					updateHoldCheck(t, os.WriteFile(unit, rendered, 0o600))
				} else {
					descriptor = writeColdAdmissionDescriptor(t, c, d)
					registrationUnit, registrationLink = unit, link
				}
				ctx := t.Context()
				_, err := observeUpdateAdmissionSource(ctx, t, c, scope, updateAdmissionTestSource())
				updateHoldCheck(t, err)
				serviceHome := &Cell{cfg: Config{Root: adapter.runtimeDir}}
				cellBefore, serviceBefore := updateHoldTree(t, c), updateHoldTree(t, serviceHome)
				reads := 0
				err = scope.admitUpdateCold(ctx, adapter, func(context.Context) (string, string, error) {
					reads++
					return registrationUnit, registrationLink, nil
				})
				updateHoldUnchanged(t, c, cellBefore)
				updateHoldUnchanged(t, serviceHome, serviceBefore)

				if row.reason == "" {
					updateHoldCheck(t, err)
				} else {
					refusal, ok := err.(*update.Refusal)
					if !ok || refusal.Token != update.ResultRefused || refusal.Reason != row.reason ||
						refusal.Object != "" || !errors.Is(err, row.cause) {
						t.Fatalf("AdmitCold returned %v, want refused %s with its cause and an empty object", err, row.reason)
					}
				}
				if reads != 1 || (len(manager.calls) != 0) != row.wantManager {
					t.Fatalf("registration reads = %d, manager calls = %d, want one registration read and manager called = %t", reads, len(manager.calls), row.wantManager)
				}
				for _, call := range manager.calls {
					show := len(call) > 2 && call[0] == adapter.systemctl && call[2] == "show"
					get := len(call) > 3 && call[0] == adapter.busctl && call[3] == "get-property"
					if !show && !get {
						t.Fatal("cold admission issued a command outside the expected manager reads")
					}
				}
				scope.mu.Lock()
				cold := scope.sourceAdmission.cold
				scope.mu.Unlock()
				if row.reason == "" {
					if cold == nil || cold.enabled || cold.priorDescriptor != descriptor {
						t.Fatal("cold admission did not retain the disabled service and descriptor evidence")
					}
				} else if cold != nil {
					t.Fatal("refused cold admission left a cold record")
				}
			})
		})
	}
}

func checkAdmitUpdateColdRefusal(t *testing.T, err error, token update.ResultToken, reason update.ResultReason, cause error) {
	t.Helper()
	refusal, ok := err.(*update.Refusal)
	if !ok || refusal == nil || refusal.Token != token || refusal.Reason != reason || refusal.Object != "" {
		t.Fatalf("AdmitCold returned %v, want *update.Refusal (%s, %s) and an empty object", err, token, reason)
	}
	if cause != nil && !errors.Is(refusal, cause) {
		t.Fatal("AdmitCold refusal lost its cause")
	}
}

func seedUpdateColdAdmissionJournal(t *testing.T) func(*Cell, *Manifest) {
	t.Helper()
	return func(c *Cell, _ *Manifest) {
		seedUpdateReapIdleJournal(t, updateStore{cell: c})
	}
}

func absentUpdateColdRegistration(context.Context) (string, string, error) {
	return "", "", nil
}

func TestAdmitUpdateColdRequiresSource(t *testing.T) {
	for _, name := range []string{"missing", "failed_retry"} {
		t.Run(name, func(t *testing.T) {
			withColdAdmissionScope(t, seedUpdateColdAdmissionJournal(t), func(c *Cell, scope *updateCommandScope) {
				ctx := t.Context()
				adapter, _, _ := systemdFixture(t)
				if name == "failed_retry" {
					source := updateAdmissionTestSource()
					_, err := observeUpdateAdmissionSource(ctx, t, c, scope, source)
					updateHoldCheck(t, err)
					source.Core++
					layouts, err := observeUpdateAdmissionSource(ctx, t, c, scope, source)
					checkUpdateAdmissionRefusal(t, layouts, err, update.ResultRefused, "cell_differs")
				}
				registered := false
				before := updateHoldTree(t, c)
				err := scope.admitUpdateCold(ctx, adapter, func(context.Context) (string, string, error) {
					registered = true
					return "", "", nil
				})
				updateHoldUnchanged(t, c, before)
				if registered {
					t.Fatal("AdmitCold read the registration without successful source evidence")
				}
				checkAdmitUpdateColdRefusal(t, err, update.ResultUnfinished, "state_unclear", nil)
			})
		})
	}
}

func TestAdmitUpdateColdChangedVersions(t *testing.T) {
	for _, name := range []string{"postgres", "core"} {
		t.Run(name, func(t *testing.T) {
			withColdAdmissionScope(t, seedUpdateColdAdmissionJournal(t), func(c *Cell, scope *updateCommandScope) {
				ctx := t.Context()
				_, err := observeUpdateAdmissionSource(ctx, t, c, scope, updateAdmissionTestSource())
				updateHoldCheck(t, err)
				m, err := readManifest(ctx, c.cfg.Root)
				updateHoldCheck(t, err)
				if name == "postgres" {
					m.PostgreSQLVersion = "16.8"
				} else {
					m.LastVerifiedSchemaVersion = 101
				}
				updateHoldCheck(t, writeAtomic(c.path("manifest.json"), m, nil))

				adapter, _, _ := systemdFixture(t)
				before := updateHoldTree(t, c)
				err = scope.admitUpdateCold(ctx, adapter, absentUpdateColdRegistration)
				updateHoldUnchanged(t, c, before)
				checkAdmitUpdateColdRefusal(t, err, update.ResultUnfinished, "state_unclear", errUpdateColdChanged)
				if source := observedUpdateAdmissionSource(scope); source == nil || source.cold != nil {
					t.Fatal("a changed version did not leave just the successful source reading")
				}
			})
		})
	}
}

func TestAdmitUpdateColdRefusalCauses(t *testing.T) {
	for _, row := range []struct {
		name   string
		stage  updateAdmissionStage
		cause  error
		ended  bool
		token  update.ResultToken
		reason update.ResultReason
	}{
		{"alive", updateAdmissionCold, errUpdateProcessAlive, false, update.ResultRefused, "busy"},
		{"launch_pending", updateAdmissionCold, errUpdateProcessPending, false, update.ResultRefused, "busy"},
		{"barrier_found", updateAdmissionCold, errUpdateBarrierFound, false, update.ResultRefused, "busy"},
		{"host_unproven", updateAdmissionCold, errUpdateHostUnproven, false, update.ResultRefused, "processes_not_visible"},
		{"process_unproven", updateAdmissionCold, errUpdateProcessUnproven, false, update.ResultRefused, "processes_not_visible"},
		{"barrier_unknown", updateAdmissionCold, errUpdateBarrierUnknown, false, update.ResultRefused, "processes_not_visible"},
		{"barrier_reboot", updateAdmissionCold, errUpdateBarrierReboot, false, update.ResultRefused, "processes_not_visible"},
		{"manager_unavailable", updateAdmissionCold, errUpdateAdmissionManager, false, update.ResultRefused, "processes_not_visible"},
		{"cold_changed", updateAdmissionCold, errUpdateColdChanged, false, update.ResultUnfinished, "state_unclear"},
		{"maintenance", updateAdmissionCold, errUpdateColdMaintenance, false, update.ResultUnfinished, "state_unclear"},
		{"unknown", updateAdmissionCold, errors.New("private cause"), false, update.ResultRefused, "cell_differs"},
		{"unsupported_volume", updateAdmissionVolume, errUpdateReserveUnsupported, false, update.ResultRefused, "file_system_not_supported"},
		{"changed_capacity", updateAdmissionVolume, errUpdateCapacityChanged, false, update.ResultUnfinished, "state_unclear"},
		{"unknown_capacity", updateAdmissionVolume, errUpdateCapacityUnknown, false, update.ResultRefused, "cell_differs"},
		{"step_deadline", updateAdmissionCold, context.DeadlineExceeded, false, update.ResultRefused, "cell_differs"},
		{"cancelled_scope", updateAdmissionCold, errUpdateStoreScope, true, update.ResultUnfinished, "lock_lost"},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if row.ended {
				cancel()
			}
			cause := row.cause
			if cause != context.DeadlineExceeded {
				cause = errors.Join(cause, errors.New("additional private cause"))
			}
			err := updateAdmissionRefusal(ctx, cause, row.stage)
			checkAdmitUpdateColdRefusal(t, err, row.token, row.reason, row.cause)
			if err.Cause != cause {
				t.Fatal("admission translation did not retain the whole cause")
			}
		})
	}
}

func TestAdmitUpdateColdRefusals(t *testing.T) {
	for _, row := range []struct {
		name   string
		token  update.ResultToken
		reason update.ResultReason
		cause  error
		object string
	}{
		{"service_transition", update.ResultRefused, "cell_differs", errUpdateServiceTransition, ""},
		{"live_postgres", update.ResultRefused, "busy", errUpdateProcessAlive, ""},
		{"live_host", update.ResultRefused, "busy", errUpdateProcessAlive, ""},
		{"maintenance_fence", update.ResultUnfinished, "state_unclear", errUpdateColdMaintenance, ""},
		{"kept_incomplete", update.ResultRefused, "cell_differs", errCheckpointIncomplete, locklessAbsent},
		{"kept_two", update.ResultRefused, "cell_differs", errCheckpointLimit, locklessTarget},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, seedUpdateColdAdmissionJournal(t), func(c *Cell, scope *updateCommandScope) {
				ctx := t.Context()
				_, err := observeUpdateAdmissionSource(ctx, t, c, scope, updateAdmissionTestSource())
				updateHoldCheck(t, err)
				switch row.name {
				case "service_transition":
					checkpointWrite(t, c, "service/transition.json", "unsettled")
				case "live_postgres":
					pid := os.Getpid()
					birth, live, err := updateColdProcessIdentity(pid)
					updateHoldCheck(t, err)
					if !live {
						t.Fatal("test process has no live identity")
					}
					record := ProcessRecord{Root: c.cfg.Root, Component: "postgres", InstallationID: coldAdmissionInstallation, PID: pid, StartTime: birth}
					updateHoldCheck(t, writeAtomic(c.path("run", "postgres.json"), record, nil))
				case "live_host":
					writeLiveHostLease(t, c, coldAdmissionInstallation)
				case "maintenance_fence":
					coldAdmissionFence(t, c)
				case "kept_incomplete":
					checkpointPlant(t, c, locklessTarget, locklessTarget)
					checkpointPlant(t, c, locklessAbsent, "")
				case "kept_two": // Of two equal times the first of the listing is named.
					created := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
					checkpointPlantAt(t, c, locklessTarget, created)
					checkpointPlantAt(t, c, locklessAbsent, created)
				}

				adapter, _, _ := systemdFixture(t)
				before := updateHoldTree(t, c)
				err = scope.admitUpdateCold(ctx, adapter, absentUpdateColdRegistration)
				updateHoldUnchanged(t, c, before)
				if row.object != "" {
					refusal, ok := err.(*update.Refusal)
					if !ok || refusal.Token != row.token || refusal.Reason != row.reason || refusal.Object != row.object || !errors.Is(err, row.cause) {
						t.Fatalf("AdmitCold returned %#v, want (%s, %s) with the object %s and its cause", err, row.token, row.reason, row.object)
					}
					return
				}
				checkAdmitUpdateColdRefusal(t, err, row.token, row.reason, row.cause)
			})
		})
	}
}

func TestAdmitUpdateColdEndedAndLost(t *testing.T) {
	for _, row := range []struct {
		name   string
		token  update.ResultToken
		reason update.ResultReason
		cause  error
	}{
		{"cancelled", update.ResultRefused, "stopped", context.Canceled},
		{"closed_pair", update.ResultUnfinished, "lock_lost", errUpdateStoreScope},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, seedUpdateColdAdmissionJournal(t), func(c *Cell, scope *updateCommandScope) {
				ctx := t.Context()
				_, err := observeUpdateAdmissionSource(ctx, t, c, scope, updateAdmissionTestSource())
				updateHoldCheck(t, err)
				if row.name == "cancelled" {
					asked, cancel := context.WithCancel(ctx)
					ctx = WithUpdateOperation(asked, ctx)
					cancel()
				} else {
					updateHoldCheck(t, scope.store.hold.Close())
				}

				adapter, _, _ := systemdFixture(t)
				before := updateHoldTree(t, c)
				err = scope.admitUpdateCold(ctx, adapter, absentUpdateColdRegistration)
				updateHoldUnchanged(t, c, before)
				checkAdmitUpdateColdRefusal(t, err, row.token, row.reason, row.cause)
			})
		})
	}
}

func TestCommandReapPreparations(t *testing.T) {
	for _, row := range []struct {
		name   string
		token  update.ResultToken
		reason update.ResultReason
		cause  error
	}{
		{name: "admitted"},
		{"without_cold", update.ResultUnfinished, update.ReasonStateUnclear, nil},
		{"ended_work", update.ResultRefused, update.ReasonStopped, context.Canceled},
		{"ended_command", update.ResultRefused, update.ReasonStopped, context.Canceled},
		{"lost_hold_before", update.ResultUnfinished, update.ReasonLockLost, errUpdateStoreScope},
		{"remove_error", update.ResultUnfinished, update.ReasonStateUnclear, errUpdateStoreRecord},
		{"remove_error_and_cancel", update.ResultUnfinished, update.ReasonStateUnclear, context.Canceled},
		{"lost_hold_during", update.ResultUnfinished, update.ReasonLockLost, errUpdateStoreScope},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, seedUpdateColdAdmissionJournal(t), func(c *Cell, scope *updateCommandScope) {
				pending := c.path("journal", "updates", ".pending-1")
				pendingContent := []byte("{")
				updateReferenceTestWrite(t, *scope.store, ".pending-1", pendingContent)
				operation := t.Context()
				_, err := scope.readUpdateSource(operation, updateAdmissionTestSource())
				updateHoldCheck(t, err)
				if row.name != "without_cold" {
					requireUpdateBudgetTestVolume(t, scope)
					adapter, _, _ := systemdFixture(t)
					updateHoldCheck(t, scope.admitUpdateCold(operation, adapter, absentUpdateColdRegistration))
				}

				log := c.path("journal", "operations.jsonl")
				logBefore, err := os.ReadFile(log)
				updateHoldCheck(t, err)
				pg := &Cell{cfg: Config{Root: c.path("pg")}}
				pgBefore := checkpointTreeState(t, pg)
				work, cancel := context.WithCancel(operation)
				defer cancel()
				ctx := WithUpdateOperation(work, operation)
				preserveUpdateReapHooks(t)
				remove := removeUpdateReap
				attempted := false
				removeUpdateReap = func(path string) error {
					if path != pending || attempted {
						t.Fatal("Reap tried an unexpected removal")
					}
					attempted = true
					switch row.name {
					case "remove_error":
					case "remove_error_and_cancel":
						cancel()
					case "lost_hold_during":
						updateHoldCheck(t, scope.store.hold.Close())
					default:
						return remove(path)
					}
					return errors.New("fixture removal failed")
				}
				switch row.name {
				case "ended_work":
					cancel()
				case "ended_command":
					command, endCommand := context.WithCancel(operation)
					endCommand()
					scope.ctx = command
				case "lost_hold_before":
					updateHoldCheck(t, scope.store.hold.Close())
				}

				err = scope.reapCommandPreparations(ctx)
				if row.reason == "" {
					updateHoldCheck(t, err)
					updateReapAbsent(t, pending)
				} else {
					checkCommandReapRefusal(t, err, row.token, row.reason, row.cause)
					updateReapFileUnchanged(t, pending, pendingContent)
				}
				wantRemoval := row.name == "admitted" || strings.HasPrefix(row.name, "remove_error") || row.name == "lost_hold_during"
				if attempted != wantRemoval {
					t.Fatalf("Reap attempted removal = %t, want %t", attempted, wantRemoval)
				}
				updateReapFileUnchanged(t, log, logBefore)
				checkpointUnchanged(t, pg, pgBefore)
			})
		})
	}
}

func checkCommandReapRefusal(t *testing.T, err error, token update.ResultToken, reason update.ResultReason, cause error) {
	t.Helper()
	refusal, ok := err.(*update.Refusal)
	if !ok || refusal == nil || refusal.Token != token || refusal.Reason != reason || refusal.Object != "" {
		t.Fatalf("Reap returned %v, want *update.Refusal (%s, %s) and an empty object", err, token, reason)
	}
	if cause != nil && !errors.Is(refusal, cause) {
		t.Fatal("Reap refusal lost its cause")
	}
}

func TestAdmitUpdateColdVolumeBeforeSync(t *testing.T) {
	const isolated = "WITSELF_TEST_ADMISSION_MOUNT_NAMESPACE"
	namespace, err := os.Readlink("/proc/self/ns/mnt")
	updateHoldCheck(t, err)
	if parent := os.Getenv(isolated); parent == "" {
		testBinary, err := os.Executable()
		updateHoldCheck(t, err)
		child := exec.CommandContext(t.Context(), testBinary, "-test.v", "-test.run=^TestAdmitUpdateColdVolumeBeforeSync$")
		child.Env = append(child.Environ(), isolated+"="+namespace)
		child.SysProcAttr = &syscall.SysProcAttr{
			Cloneflags:  unix.CLONE_NEWUSER | unix.CLONE_NEWNS,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}},
			AmbientCaps: []uintptr{unix.CAP_SYS_ADMIN},
		}
		output, err := child.CombinedOutput()
		if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) {
			t.Skip("isolated mount namespace unavailable")
		}
		if err != nil {
			t.Fatalf("isolated mount test failed: %v\n%s", err, output)
		}
		if strings.Contains(string(output), "--- SKIP:") {
			t.Skipf("isolated mount fixture skipped:\n%s", output)
		}
		return
	} else if namespace == parent {
		t.Fatal("mount fixture did not enter its own namespace")
	}
	err = unix.Mount("", "/", "", unix.MS_PRIVATE|unix.MS_REC, "")
	if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) {
		// Ubuntu's AppArmor gives the new namespace, but no right to mount in it.
		t.Skip("isolated mount namespace unavailable")
	}
	updateHoldCheck(t, err)

	withColdAdmissionScope(t, seedUpdateColdAdmissionJournal(t), func(c *Cell, scope *updateCommandScope) {
		requireUpdateBudgetTestVolume(t, scope)
		ctx := t.Context()
		_, err := observeUpdateAdmissionSource(ctx, t, c, scope, updateAdmissionTestSource())
		updateHoldCheck(t, err)
		mounted := c.path("spool")
		if err := unix.Mount(testPrivateRoot(t), mounted, "", unix.MS_BIND, ""); err != nil {
			if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) || errors.Is(err, unix.ENOSYS) {
				t.Skip("isolated bind mount unavailable")
			}
			t.Fatal(err)
		}
		t.Cleanup(func() { updateHoldCheck(t, unix.Unmount(mounted, unix.MNT_DETACH)) })

		adapter, _, _ := systemdFixture(t)
		before := updateHoldTree(t, c)
		syncs := 0
		original := syncFile
		t.Cleanup(func() { syncFile = original })
		syncFile = func(f *os.File) error {
			if f.Name() == "pg" || strings.HasPrefix(f.Name(), "pg/") {
				syncs++
			}
			return original(f)
		}
		err = scope.admitUpdateCold(ctx, adapter, absentUpdateColdRegistration)
		updateHoldUnchanged(t, c, before)
		if syncs != 0 {
			t.Fatalf("the source was synced %d times before the volume refusal", syncs)
		}
		checkAdmitUpdateColdRefusal(t, err, update.ResultRefused, "cell_differs", errUpdateCapacityUnknown)
	})
}

func TestAdmitUpdateColdUnsupportedKindBeforeSync(t *testing.T) {
	commandRoomOnTmpfs(t)
	withColdAdmissionScope(t, seedUpdateColdAdmissionJournal(t), func(c *Cell, scope *updateCommandScope) {
		ctx := t.Context()
		_, err := observeUpdateAdmissionSource(ctx, t, c, scope, updateAdmissionTestSource())
		updateHoldCheck(t, err)
		adapter, _, _ := systemdFixture(t)
		before := updateHoldTree(t, c)
		syncs := 0
		original := syncFile
		t.Cleanup(func() { syncFile = original })
		syncFile = func(f *os.File) error {
			syncs++
			return original(f)
		}
		err = scope.admitUpdateCold(ctx, adapter, absentUpdateColdRegistration)
		updateHoldUnchanged(t, c, before)
		if syncs != 0 {
			t.Errorf("the source was synced %d times before the volume refusal", syncs)
		}
		checkAdmitUpdateColdRefusal(t, err, update.ResultRefused, "file_system_not_supported", errUpdateReserveUnsupported)
	})
}
