//go:build linux

package localcell

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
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
