//go:build linux

package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const coldAdmissionInstallation = "lc_abcdefghijklmnop"

var coldAdmissionBounds = [...]string{
	"max_connections setting: 24",
	"max_worker_processes setting: 8",
	"max_wal_senders setting: 5",
	"max_prepared_xacts setting: 3",
	"max_locks_per_xact setting: 64",
	"Bytes per WAL segment: 16777216",
}

func writeColdAdmissionControl(t *testing.T, c *Cell, bounds []string) {
	t.Helper()
	lines := append([]string{
		"pg_control version number: 1300",
		"Catalog version number: 202307071",
		"Database system identifier: 7161146583039329445",
		"Database cluster state: shut down",
		"Latest checkpoint location: 0/12000",
	}, bounds...)
	script := "#!/bin/sh\nprintf '%s\\n' '" + strings.Join(lines, "' '") + "'\n"
	updateHoldCheck(t, os.WriteFile(filepath.Join(c.cfg.Binaries.PostgresDir, "pg_controldata"), []byte(script), 0o700))
}

func withColdAdmissionScope(t *testing.T, change func(*Cell, *Manifest), use func(*Cell, *updateCommandScope)) {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	c, marker, pair := newCommandUpdateTestFixture(t, coldAdmissionInstallation)
	updateHoldCheck(t, c.layout())
	for _, dir := range []string{"pg", "service"} {
		updateHoldCheck(t, os.MkdirAll(c.path(dir), 0o700))
	}
	updateHoldCheck(t, writeAtomic(c.path("service", "boot.json"), serviceBootRecord{coldAdmissionInstallation, updateStoppedEarlierBoot}, nil))
	m, err := readManifest(t.Context(), c.cfg.Root)
	updateHoldCheck(t, err)
	m.PostgreSQLVersion = "16.7"
	updateHoldCheck(t, c.makePassword())
	updateHoldCheck(t, c.makePrincipalPasswords(t.Context(), m))
	writeUpdateBarrierPG(t, c)
	writeColdAdmissionControl(t, c, coldAdmissionBounds[:])
	if change != nil {
		change(c, m)
	}
	updateHoldCheck(t, writeAtomic(c.path("manifest.json"), m, nil))
	callbackDone := errors.New("admission callback completed")
	err = trust.WithUpdateSession(t.Context(), marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		store, err := newUpdateStore(t.Context(), c, pair)
		if err != nil {
			return err
		}
		store.installation = marker
		store, err = store.underUpdateColdSource(updateColdSource{
			cell: c, hold: pair, installationID: marker.ID(), hostSession: session.HostSession,
		})
		if err != nil {
			return err
		}
		use(c, &updateCommandScope{store: &store, ctx: t.Context()})
		return callbackDone
	})
	if err != callbackDone {
		t.Fatalf("held admission fixture: %v", err)
	}
}

func coldAdmissionNoService(context.Context, updateStoreScope) (updateAdmissionService, error) {
	return updateAdmissionService{registration: updateAdmissionAbsent, unit: updateAdmissionAbsent, link: updateAdmissionAbsent}, nil
}

func coldAdmissionFence(t *testing.T, c *Cell) updatePreparation {
	t.Helper()
	fence := maintenanceFence{Generation: 7, OperationID: journalUpdateTestID, Since: time.Date(2026, 6, 1, 1, 2, 3, 4, time.UTC)}
	updateHoldCheck(t, os.WriteFile(c.path("journal", "maintenance.json"), updateMaintenanceBytes(fence), 0o600))
	return updatePreparation{Fence: fence}
}

func checkColdAdmissionHBA(t *testing.T, profile updatePGConfig) {
	t.Helper()
	for _, name := range []string{"localcell", installerMigratorRole, updateProofRole} {
		if strings.Count(string(profile.hba), updatePGAccessLine(name)) != 1 {
			t.Fatalf("first-start HBA does not include role %s exactly once", name)
		}
	}
}

func TestCommandColdAdmissionAndEvent8(t *testing.T) {
	withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
		before := updateHoldTree(t, c)
		admission, err := scope.admitCommandCold(t.Context(), true, coldAdmissionNoService)
		updateHoldCheck(t, err)
		if admission.source != scope.store.cold || admission.witness.initial.source.cell != c || admission.witness.plan == nil {
			t.Fatal("admission did not retain the held source and copy plan")
		}
		control, _, err := c.readUpdatePGControl(t.Context(), c.path("pg"))
		updateHoldCheck(t, err)
		if admission.sourceSystem != control.SystemIdentifier {
			t.Fatal("admission did not return the measured source system")
		}
		if admission.settings != (updatePGSettings{connections: 24, workers: 8, walSenders: 5, prepared: 3, locks: 64}) {
			t.Fatal("admission did not preserve all five WAL settings")
		}
		if admission.account != "acc_aaaaaaaaaaaaaaaa" || admission.postgresVersion != "16.7" || admission.coreVersion != 100 {
			t.Fatal("admission did not return the recorded manifest values")
		}
		checkColdAdmissionHBA(t, admission.profile)
		updateHoldUnchanged(t, c, before)
		prep := coldAdmissionFence(t, c)
		profile, err := scope.recheckCommandCold(t.Context(), admission, prep)
		updateHoldCheck(t, err)
		checkColdAdmissionHBA(t, profile)
	})
}

func TestCommandColdAdmissionNativeOffline(t *testing.T) {
	directory := os.Getenv("WITSELF_LOCALCELL_PGBIN")
	if directory == "" {
		directory = updateColdSystemPostgres16
	}
	binaries := updateColdNativeBin(t, directory, "postgres", "pg_controldata", "pg_resetwal")
	withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
		c.cfg.Binaries.PostgresDir = binaries
		c.cfg.Timeout = 10 * time.Second
		updateHoldCheck(t, os.MkdirAll(c.path("pg", "pg_wal", "archive_status"), 0o700))
		checkpointWrite(t, c, "pg/global/pg_control", "")
		updateHoldCheck(t, updateColdNativeCommand(t.Context(), c, "pg_resetwal", "-f", c.path("pg")))
		checkpointWrite(t, c, "pg/postgresql.conf", "max_prepared_transactions = 3\nmax_prepared_transactions = 0\n")
		control, observed, err := c.readUpdatePGControl(t.Context(), c.path("pg"))
		updateHoldCheck(t, err)
		admission, err := scope.admitCommandCold(t.Context(), true, coldAdmissionNoService)
		updateHoldCheck(t, err)
		if admission.sourceSystem != control.SystemIdentifier || admission.settings != observed.settings ||
			admission.walSegmentBytes != observed.walSegmentBytes || admission.walSegmentBytes == 0 {
			t.Fatal("native admission lost the packaged tool's source identity or WAL bounds")
		}
		checkColdAdmissionHBA(t, admission.profile)
		profile, err := scope.recheckCommandCold(t.Context(), admission, coldAdmissionFence(t, c))
		updateHoldCheck(t, err)
		checkColdAdmissionHBA(t, profile)
	})
}

func TestCommandColdAdmissionSettings(t *testing.T) {
	t.Run("main_setting_with_effective_zero", func(t *testing.T) {
		withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
			checkpointWrite(t, c, "pg/postgresql.conf", "max_prepared_transactions = 3\n")
			got, err := scope.admitCommandCold(t.Context(), true, coldAdmissionNoService)
			updateHoldCheck(t, err)
			if got.settings.prepared != 3 {
				t.Fatal("effective zero displaced the measured WAL lower bound")
			}
			_, err = scope.recheckCommandCold(t.Context(), got, coldAdmissionFence(t, c))
			updateHoldCheck(t, err)
		})
	})
	for index, name := range []string{"connections", "workers", "wal_senders", "prepared", "locks"} {
		for _, row := range []struct {
			name string
			edit func([]string) []string
			want error
		}{
			{"drop", func(v []string) []string { return slices.Delete(v, index, index+1) }, errUpdatePGSetting},
			{"duplicate", func(v []string) []string { return append(v, v[index]) }, errUpdatePGSetting},
			{"change", func(v []string) []string {
				key, _, _ := strings.Cut(v[index], ":")
				v[index] = key + ": 37"
				return v
			}, nil},
		} {
			t.Run(name+"/"+row.name, func(t *testing.T) {
				withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
					got, err := scope.admitCommandCold(t.Context(), true, coldAdmissionNoService)
					updateHoldCheck(t, err)
					prep := coldAdmissionFence(t, c)
					writeColdAdmissionControl(t, c, row.edit(slices.Clone(coldAdmissionBounds[:])))
					want := row.want
					if want == nil {
						want = errUpdateColdChanged
					}
					profile, err := scope.recheckCommandCold(t.Context(), got, prep)
					if !errors.Is(err, want) || profile.hba != nil {
						t.Fatalf("changed bound at event 8 returned %v, want %v and no profile", err, want)
					}
					updateHoldCheck(t, os.Remove(c.path("journal", "maintenance.json")))
					changed, err := scope.admitCommandCold(t.Context(), true, coldAdmissionNoService)
					if row.want != nil {
						checkColdAdmissionRefusal(t, changed, err, row.want)
						return
					}
					updateHoldCheck(t, err)
					values := []int{changed.settings.connections, changed.settings.workers, changed.settings.walSenders,
						changed.settings.prepared, changed.settings.locks}
					if values[index] != 37 {
						t.Fatal("fresh admission did not return the changed bound")
					}
				})
			})
		}
	}
}

func TestCommandColdAdmissionWALSegment(t *testing.T) {
	for _, row := range []struct {
		name     string
		segments []string
		want     uint64
	}{
		{"missing", nil, 0},
		{"duplicate", []string{"Bytes per WAL segment: 16777216", "Bytes per WAL segment: 16777216"}, 0},
		{"impossible", []string{"Bytes per WAL segment: 3145728"}, 0},
		{"changed", []string{"Bytes per WAL segment: 33554432"}, 32 << 20},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
				admitted, err := scope.admitCommandCold(t.Context(), true, coldAdmissionNoService)
				updateHoldCheck(t, err)
				if admitted.walSegmentBytes != 16<<20 {
					t.Fatal("admission did not carry the measured WAL segment size")
				}
				prep := coldAdmissionFence(t, c)
				bounds := append(slices.Clone(coldAdmissionBounds[:5]), row.segments...)
				writeColdAdmissionControl(t, c, bounds)
				want := errUpdatePGControl
				if row.want != 0 {
					want = errUpdateColdChanged
				}
				checkColdEvent8Refusal(t, scope, admitted, prep, want)
				updateHoldCheck(t, os.Remove(c.path("journal", "maintenance.json")))
				changed, err := scope.admitCommandCold(t.Context(), true, coldAdmissionNoService)
				if row.want == 0 {
					checkColdAdmissionRefusal(t, changed, err, errUpdatePGControl)
					return
				}
				updateHoldCheck(t, err)
				if changed.walSegmentBytes != row.want || changed.settings != admitted.settings {
					t.Fatal("fresh admission did not carry only the changed WAL segment size")
				}
			})
		})
	}
}

func checkColdAdmissionRefusal(t *testing.T, got updateColdAdmission, err, want error) {
	t.Helper()
	if !errors.Is(err, want) || !reflect.DeepEqual(got, updateColdAdmission{}) {
		t.Fatalf("fresh admission returned %v, want %v and zero result", err, want)
	}
}

func TestCommandColdEvent8CopyMembers(t *testing.T) {
	names := []string{"manifest.json", "run/postgres.password"}
	for _, purpose := range principalCredentialPurposes {
		parts, err := credentialPathParts(purpose)
		updateHoldCheck(t, err)
		names = append(names, filepath.Join(parts...))
	}
	for _, name := range names {
		t.Run("new_inode/"+name, func(t *testing.T) {
			withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
				admitted, err := scope.admitCommandCold(t.Context(), true, coldAdmissionNoService)
				updateHoldCheck(t, err)
				prep := coldAdmissionFence(t, c)
				path := c.path(name)
				before, err := os.Stat(path)
				updateHoldCheck(t, err)
				raw, err := os.ReadFile(path)
				updateHoldCheck(t, err)
				updateHoldCheck(t, writeAtomicBytes(path, raw, nil))
				after, err := os.Stat(path)
				updateHoldCheck(t, err)
				if os.SameFile(before, after) {
					t.Fatal("fixture did not replace the inode")
				}
				checkColdEvent8Refusal(t, scope, admitted, prep, errUpdateColdChanged)
			})
		})
	}
}

func checkColdEvent8Refusal(t *testing.T, scope *updateCommandScope, admitted updateColdAdmission, prep updatePreparation, want error) {
	t.Helper()
	profile, err := scope.recheckCommandCold(t.Context(), admitted, prep)
	if !errors.Is(err, want) || !reflect.DeepEqual(profile, updatePGConfig{}) {
		t.Fatalf("event 8 returned %v, want %v and zero profile", err, want)
	}
}

func TestCommandColdEvent8Recheck(t *testing.T) {
	for _, row := range []struct {
		name   string
		want   error
		change func(*testing.T, *Cell, *updateCommandScope, *updatePreparation)
	}{
		{"valid_bootstrap_replacement", errUpdateColdChanged, func(t *testing.T, c *Cell, _ *updateCommandScope, _ *updatePreparation) {
			updateHoldCheck(t, c.makePassword())
		}},
		{"unplanned_seventh", ErrLocalPrincipalCredentialsRefused, func(t *testing.T, c *Cell, _ *updateCommandScope, _ *updatePreparation) {
			checkpointWrite(t, c, "run/credentials/extra", "unplanned")
		}},
		{"fence_time", errUpdateColdMaintenance, func(_ *testing.T, _ *Cell, _ *updateCommandScope, prep *updatePreparation) {
			prep.Fence.Since = prep.Fence.Since.Add(time.Nanosecond)
		}},
		{"transition", errUpdateServiceTransition, func(t *testing.T, c *Cell, _ *updateCommandScope, _ *updatePreparation) {
			checkpointWrite(t, c, "service/transition.json", "unsettled")
		}},
		{"another_source", errUpdateColdChanged, func(_ *testing.T, _ *Cell, s *updateCommandScope, _ *updatePreparation) {
			other := *s.store.cold
			s.store.cold = &other
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
				admitted, err := scope.admitCommandCold(t.Context(), true, coldAdmissionNoService)
				updateHoldCheck(t, err)
				prep := coldAdmissionFence(t, c)
				row.change(t, c, scope, &prep)
				checkColdEvent8Refusal(t, scope, admitted, prep, row.want)
			})
		})
	}
}

func TestCommandColdAdmissionHolds(t *testing.T) {
	for _, row := range []struct {
		name string
		lose func(*testing.T, *Cell, *updateCommandScope)
	}{
		{"installation", func(t *testing.T, _ *Cell, s *updateCommandScope) {
			updateHoldCheck(t, s.store.installation.(*trust.InstallationHold).Close())
		}},
		{"operation_pair", func(t *testing.T, _ *Cell, s *updateCommandScope) {
			updateHoldCheck(t, s.store.hold.Close())
		}},
		{"host_session", func(t *testing.T, c *Cell, _ *updateCommandScope) {
			updateHoldCheck(t, os.Rename(c.path(updateHoldHostFile), c.path("former-host-lock")))
			checkpointWrite(t, c, updateHoldHostFile, "")
		}},
	} {
		for _, last := range []bool{false, true} {
			when := "first"
			if last {
				when = "last"
			}
			t.Run(row.name+"/"+when, func(t *testing.T) {
				withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
					reached := false
					service := func(ctx context.Context, store updateStoreScope) (updateAdmissionService, error) {
						reached = true
						row.lose(t, c, scope)
						return coldAdmissionNoService(ctx, store)
					}
					if !last {
						row.lose(t, c, scope)
					}
					got, err := scope.admitCommandCold(t.Context(), true, service)
					checkColdAdmissionRefusal(t, got, err, errUpdateStoreScope)
					if reached != last {
						t.Fatal("fixture lost the hold at the wrong observation")
					}
				})
			})
		}
	}
}

func TestCommandColdAdmissionCanceledRead(t *testing.T) {
	withColdAdmissionScope(t, nil, func(_ *Cell, scope *updateCommandScope) {
		// The driver's work ends while its operation, which the holds answer to, lives on.
		ctx, cancel := context.WithCancel(WithUpdateOperation(t.Context(), t.Context()))
		defer cancel()
		service := func(observed context.Context, store updateStoreScope) (updateAdmissionService, error) {
			if observed != ctx {
				t.Fatal("service reader lost the work context")
			}
			cancel()
			return coldAdmissionNoService(observed, store)
		}
		got, err := scope.admitCommandCold(ctx, true, service)
		checkColdAdmissionRefusal(t, got, err, context.Canceled)
	})
}

func TestCommandColdAdmissionBootstrapChangedBeforePlan(t *testing.T) {
	withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
		original := scope.store.cold.hostSession
		checks := 0
		scope.store.cold.hostSession = updateColdTestHost(func(ctx context.Context, root string) error {
			checks++
			if checks == 5 { // First census hold check, after custody and before copy planning.
				updateHoldCheck(t, c.makePassword())
			}
			return original.RevalidateHostSession(ctx, root)
		})
		got, err := scope.admitCommandCold(t.Context(), true, coldAdmissionNoService)
		if checks < 6 {
			t.Fatal("fixture did not reach the admission barrier")
		}
		checkColdAdmissionRefusal(t, got, err, errUpdateColdChanged)
	})
}

func TestCommandColdEvent8Holds(t *testing.T) {
	for _, cut := range []int{1, 6} {
		t.Run(strconv.Itoa(cut), func(t *testing.T) {
			withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
				admitted, err := scope.admitCommandCold(t.Context(), true, coldAdmissionNoService)
				updateHoldCheck(t, err)
				prep := coldAdmissionFence(t, c)
				original := scope.store.cold.hostSession
				checks := 0
				lost := func(ctx context.Context, root string) error {
					checks++
					if checks == cut {
						updateHoldCheck(t, os.Rename(c.path(updateHoldHostFile), c.path("former-host-lock")))
						checkpointWrite(t, c, updateHoldHostFile, "")
					}
					return original.RevalidateHostSession(ctx, root)
				}
				scope.store.cold.hostSession = updateColdTestHost(lost)
				admitted.witness.initial.source.hostSession = updateColdTestHost(lost)
				checkColdEvent8Refusal(t, scope, admitted, prep, errUpdateStoreScope)
				if checks != cut {
					t.Fatalf("event 8 made %d hold checks, want %d", checks, cut)
				}
			})
		})
	}
}

func TestCommandColdEvent8OuterHolds(t *testing.T) {
	for _, hold := range []string{"installation", "operation_pair"} {
		for _, cut := range []int{1, 2} {
			t.Run(hold+"/"+strconv.Itoa(cut), func(t *testing.T) {
				withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
					admitted, err := scope.admitCommandCold(t.Context(), true, coldAdmissionNoService)
					updateHoldCheck(t, err)
					prep := coldAdmissionFence(t, c)
					marker := scope.store.installation.(*trust.InstallationHold)
					checks := 0
					scope.store.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
						checks++
						if checks == cut {
							if hold == "installation" {
								updateHoldCheck(t, marker.Close())
							} else {
								updateHoldCheck(t, scope.store.hold.Close())
							}
						}
						return marker.RevalidateInstallation(ctx, root)
					})
					checkColdEvent8Refusal(t, scope, admitted, prep, errUpdateStoreScope)
					if checks != cut {
						t.Fatalf("event 8 made %d outer hold checks, want %d", checks, cut)
					}
				})
			})
		}
	}
}

func TestCommandColdAdmissionProfileRefusals(t *testing.T) {
	for _, row := range []struct {
		name   string
		want   error
		change func(*testing.T, *Cell)
	}{
		{"prepared_directory", errUpdatePGPrepared, func(t *testing.T, c *Cell) {
			checkpointWrite(t, c, "pg/pg_twophase/00000001", "prepared")
		}},
		{"effective_nonzero", errUpdatePGSetting, func(t *testing.T, c *Cell) {
			updateHoldCheck(t, os.WriteFile(filepath.Join(c.cfg.Binaries.PostgresDir, "postgres"), []byte("#!/bin/sh\nprintf '3\\n'\n"), 0o700))
		}},
		{"effective_malformed", errUpdatePGSetting, func(t *testing.T, c *Cell) {
			updateHoldCheck(t, os.WriteFile(filepath.Join(c.cfg.Binaries.PostgresDir, "postgres"), []byte("#!/bin/sh\nprintf '0'\n"), 0o700))
		}},
		{"effective_missing", errUpdatePGSetting, func(t *testing.T, c *Cell) {
			updateHoldCheck(t, os.Remove(filepath.Join(c.cfg.Binaries.PostgresDir, "postgres")))
		}},
		{"automatic_setting", errUpdatePGConfig, func(t *testing.T, c *Cell) {
			checkpointWrite(t, c, "pg/postgresql.auto.conf", "max_prepared_transactions = 0\n")
		}},
		{"locks_nine", errUpdatePGProfile, func(t *testing.T, c *Cell) {
			bounds := coldAdmissionBounds
			bounds[4] = "max_locks_per_xact setting: 9"
			writeColdAdmissionControl(t, c, bounds[:])
		}},
		{"inherited_environment", errUpdatePGLogin, func(t *testing.T, _ *Cell) {
			t.Setenv("PG_COLD_ADMISSION_TEST", "present")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
				before, err := scope.admitCommandCold(t.Context(), true, coldAdmissionNoService)
				updateHoldCheck(t, err)
				prep := coldAdmissionFence(t, c)
				row.change(t, c)
				profile, err := scope.recheckCommandCold(t.Context(), before, prep)
				if !errors.Is(err, row.want) || profile.hba != nil {
					t.Fatalf("event 8 returned %v, want %v and zero profile", err, row.want)
				}
				updateHoldCheck(t, os.Remove(c.path("journal", "maintenance.json")))
				tree := updateHoldTree(t, c)
				after, err := scope.admitCommandCold(t.Context(), true, coldAdmissionNoService)
				checkColdAdmissionRefusal(t, after, err, row.want)
				updateHoldUnchanged(t, c, tree)
			})
		})
	}
}

func TestCommandColdAdmissionCustody(t *testing.T) {
	for _, row := range []struct {
		name, want string
		change     func(*testing.T, *Cell, *Manifest)
	}{
		{"never_verified", "update_manifest_last_verified_schema_version", func(_ *testing.T, _ *Cell, m *Manifest) {
			m.LastVerifiedSchemaVersion = 0
		}},
		{"account", "update_manifest_account_id", func(_ *testing.T, _ *Cell, m *Manifest) { m.AccountID = "" }},
		{"layout", "update_manifest_principal_layout_version", func(_ *testing.T, _ *Cell, m *Manifest) {
			m.PrincipalLayoutVersion, m.PrincipalRoles = 0, nil
		}},
		{"password_absent", "local cell password file is unavailable or not private", func(t *testing.T, c *Cell, _ *Manifest) {
			updateHoldCheck(t, os.Remove(c.path("run", "postgres.password")))
		}},
		{"password_invalid", "local cell password file is invalid", func(t *testing.T, c *Cell, _ *Manifest) {
			checkpointWrite(t, c, "run/postgres.password", "short")
		}},
		{"credential_extra", "local_principal_credentials_refused", func(t *testing.T, c *Cell, _ *Manifest) {
			checkpointWrite(t, c, "run/credentials/extra", "opaque")
		}},
		{"credential_absent", "local_principal_credentials_refused", func(t *testing.T, c *Cell, _ *Manifest) {
			path, err := c.credentialPath(credentialWorker)
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.Remove(path))
		}},
		{"credential_invalid", "local_principal_credentials_refused", func(t *testing.T, c *Cell, _ *Manifest) {
			path, err := c.credentialPath(credentialWorker)
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.WriteFile(path, []byte(strings.Repeat("!", 43)+"\n"), 0o600))
		}},
		{"credential_duplicate", "local_principal_credentials_refused", func(t *testing.T, c *Cell, _ *Manifest) {
			for _, purpose := range []credentialPurpose{credentialServer, credentialWorker} {
				path, err := c.credentialPath(purpose)
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(path, []byte(strings.Repeat("A", 43)+"\n"), 0o600))
			}
		}},
		{"checkpoint_unknown", "local_checkpoint_state_unsupported", func(t *testing.T, c *Cell, _ *Manifest) {
			checkpointPlant(t, c, "unknown", "")
		}},
		{"checkpoint_incomplete", "local_checkpoint_incomplete", func(t *testing.T, c *Cell, _ *Manifest) {
			checkpointPlant(t, c, locklessTarget, "")
		}},
		{"checkpoint_one", "", func(t *testing.T, c *Cell, _ *Manifest) {
			checkpointPlant(t, c, locklessTarget, locklessTarget)
		}},
		{"checkpoint_two", "local_checkpoint_limit_reached", func(t *testing.T, c *Cell, _ *Manifest) {
			checkpointPlant(t, c, locklessTarget, locklessTarget)
			checkpointPlant(t, c, locklessAbsent, locklessAbsent)
		}},
		{"recorded_postgres_missing", "", func(_ *testing.T, _ *Cell, m *Manifest) { m.PostgreSQLVersion = "" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, func(c *Cell, m *Manifest) { row.change(t, c, m) }, func(c *Cell, scope *updateCommandScope) {
				before := updateHoldTree(t, c)
				reads := 0
				service := func(ctx context.Context, scope updateStoreScope) (updateAdmissionService, error) {
					reads++
					return coldAdmissionNoService(ctx, scope)
				}
				wanted := func(err error) bool { return err != nil && err.Error() == row.want }
				if row.name == "checkpoint_incomplete" || row.name == "checkpoint_two" {
					wanted = func(err error) bool { // The refusal names the checkpoint, its cause keeps the text.
						var refusal *update.Refusal
						return checkpointSameError(err, row.want) && errors.As(err, &refusal) && refusal.Object == locklessTarget
					}
				}
				got, err := scope.admitCommandCold(t.Context(), true, service)
				if row.want == "" {
					updateHoldCheck(t, err)
					if reads != 1 || row.name == "recorded_postgres_missing" && got.postgresVersion != "" {
						t.Fatal("eligible admission did not preserve its recorded state")
					}
				} else if !wanted(err) || !reflect.DeepEqual(got, updateColdAdmission{}) || reads != 0 {
					t.Fatalf("custody returned %v, want %s before the service read and with zero result", err, row.want)
				}
				updateHoldUnchanged(t, c, before)
			})
		})
	}
}

func coldAdmissionServiceDescriptor(scope updateStoreScope) ServiceDescriptor {
	return ServiceDescriptor{
		Version: 1, Root: scope.Root, UID: scope.UID, InstallationID: scope.InstallationID,
		Scope: "user", Runtime: "local", Adapter: "systemd-user", ResourceProfile: "unconfigured",
		Revision: 3, RepairRevision: 2, DesiredState: "stopped",
		Payload: ServicePayload{Host: filepath.Join(scope.Root, updateMarkEntry), Generation: scope.InstallationID + "-1", Args: []string{}},
	}
}

func writeColdAdmissionDescriptor(t *testing.T, cell *Cell, descriptor ServiceDescriptor) string {
	t.Helper()
	raw, err := json.Marshal(descriptor)
	updateHoldCheck(t, err)
	// The whitespace is meaningful for the digest and immaterial to descriptor validation.
	raw = append(append([]byte("\n\t"), raw...), '\n')
	updateHoldCheck(t, os.WriteFile(cell.path("service", "descriptor.json"), raw, 0o600))
	return update.Digest(raw)
}

func TestColdAdmissionServiceTable(t *testing.T) {
	const absent, owned = updateAdmissionAbsent, updateAdmissionOwned
	notRegistered := ServiceObservation{Available: true}
	registeredOwned := ServiceObservation{Available: true, Registered: true, Owned: true}
	for _, row := range []struct {
		name                     string
		descriptor               bool
		registration, unit, link updateTxnPresence
		manager                  ServiceObservation
		managerErr               error
		noManager                bool
		want                     error
		managerCalls             int
		enabled                  bool
	}{
		{name: "never_registered", registration: absent, unit: absent, link: absent, manager: registeredOwned},
		{name: "no_descriptor_with_record", registration: owned, unit: absent, link: absent, want: errUpdateServiceUnverified},
		{name: "no_descriptor_with_unit", registration: absent, unit: owned, link: absent, want: errUpdateServiceUnverified},
		{name: "no_descriptor_with_link", registration: absent, unit: absent, link: owned, want: errUpdateServiceUnverified},
		{name: "no_descriptor_unknown_record", unit: absent, link: absent, want: errUpdateServiceUnverified},
		{name: "no_descriptor_unknown_unit", registration: absent, link: absent, want: errUpdateServiceUnverified},
		{name: "no_descriptor_unknown_link", registration: absent, unit: absent, want: errUpdateServiceUnverified},
		{name: "descriptor_alone", descriptor: true, registration: absent, unit: absent, link: absent, manager: registeredOwned},
		{name: "interrupted_registration", descriptor: true, registration: owned, unit: absent, link: absent,
			manager: notRegistered, managerCalls: 1},
		{name: "older_owned_unit", descriptor: true, registration: absent, unit: owned, link: absent,
			manager: registeredOwned, managerCalls: 1},
		{name: "owned_link_without_unit", descriptor: true, registration: absent, unit: absent, link: owned,
			manager: notRegistered, managerCalls: 1, enabled: true},
		{name: "owned_record_and_link_without_unit", descriptor: true, registration: owned, unit: absent, link: owned,
			manager: notRegistered, managerCalls: 1, enabled: true},
		{name: "older_owned_enabled_unit", descriptor: true, registration: absent, unit: owned, link: owned,
			manager: registeredOwned, managerCalls: 1, enabled: true},
		{name: "disabled", descriptor: true, registration: owned, unit: owned, link: absent,
			manager: registeredOwned, managerCalls: 1},
		{name: "enabled", descriptor: true, registration: owned, unit: owned, link: owned,
			manager: registeredOwned, managerCalls: 1, enabled: true},
		{name: "foreign_registration", descriptor: true, unit: owned, link: absent, want: errUpdateServiceUnverified},
		{name: "foreign_unit", descriptor: true, registration: owned, link: absent, want: errUpdateServiceUnverified},
		{name: "foreign_enablement_link", descriptor: true, registration: owned, unit: owned, want: errUpdateServiceUnverified},
		{name: "manager_unknown", descriptor: true, registration: owned, unit: owned, link: absent,
			want: errUpdateAdmissionManager, managerCalls: 1},
		{name: "manager_cannot_be_asked", descriptor: true, registration: owned, unit: absent, link: absent,
			noManager: true, want: errUpdateAdmissionManager},
		{name: "manager_error", descriptor: true, registration: owned, unit: absent, link: absent,
			manager: notRegistered, managerErr: ErrServiceManagerUnavailable, want: errUpdateAdmissionManager, managerCalls: 1},
		{name: "manager_foreign_definition", descriptor: true, registration: owned, unit: owned, link: absent,
			manager: ServiceObservation{Available: true, Registered: true}, want: errUpdateServiceUnverified, managerCalls: 1},
		{name: "manager_ownership_error", descriptor: true, registration: owned, unit: owned, link: absent,
			manager: registeredOwned, managerErr: ErrServiceOwnershipConflict, want: errUpdateServiceUnverified, managerCalls: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, nil, func(cell *Cell, scope *updateCommandScope) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				descriptor := coldAdmissionServiceDescriptor(scope.store.scope)
				prior := "none"
				if row.descriptor {
					prior = writeColdAdmissionDescriptor(t, cell, descriptor)
				}
				before := updateHoldTree(t, cell)
				readerCalls, managerCalls := 0, 0
				got, err := scope.admitCommandCold(ctx, true, func(gotCtx context.Context, gotScope updateStoreScope) (updateAdmissionService, error) {
					readerCalls++
					if gotCtx != ctx || gotScope != scope.store.scope {
						t.Fatal("service observations lost the held context or installation")
					}
					read := updateAdmissionService{registration: row.registration, unit: row.unit, link: row.link}
					if !row.noManager {
						read.inspect = func(gotCtx context.Context, gotDescriptor ServiceDescriptor) (ServiceObservation, error) {
							managerCalls++
							if gotCtx != ctx || row.descriptor && !reflect.DeepEqual(gotDescriptor, descriptor) {
								t.Fatal("manager observation lost the context or exact installed descriptor")
							}
							return row.manager, row.managerErr
						}
					}
					return read, nil
				})
				updateHoldUnchanged(t, cell, before)
				if err != row.want {
					t.Fatalf("service admission refusal = %v, want %v", err, row.want)
				}
				if readerCalls != 1 || managerCalls != row.managerCalls {
					t.Fatalf("service observation calls = %d, manager calls = %d, want 1 and %d",
						readerCalls, managerCalls, row.managerCalls)
				}
				if row.want != nil {
					if !reflect.DeepEqual(got, updateColdAdmission{}) {
						t.Fatal("refused service observation returned usable admission")
					}
					return
				}
				if got.priorDescriptor != prior || got.enabled != row.enabled || got.source != scope.store.cold {
					t.Fatal("service observation lost exact prior bytes, independent enablement, or held source")
				}
			})
		})
	}
}

func TestColdAdmissionDescriptor(t *testing.T) {
	for _, row := range []struct {
		name string
		want error
	}{
		{"whitespace_is_preserved", nil},
		{"foreign_root", errUpdateServiceUnverified},
		{"foreign_installation", errUpdateServiceUnverified},
		{"foreign_owner", errUpdateServiceUnverified},
		{"foreign_adapter", errUpdateServiceUnverified},
		{"foreign_host", errUpdateServiceUnverified},
		{"foreign_generation", errUpdateServiceUnverified},
		{"nil_arguments", errUpdateServiceUnverified},
		{"one_argument", errUpdateServiceUnverified},
		{"unreadable_descriptor", errUpdateServiceUnverified},
		{"undecodable_descriptor", errUpdateServiceUnverified},
		{"descriptor_symlink", errUpdateServiceUnverified},
		{"transition", errUpdateServiceTransition},
		{"fault", errUpdateServiceFault},
		{"maintenance", errUpdateServiceMaint},
		{"five_matching_failures", errUpdateServiceCircuit},
		{"four_matching_failures", nil},
		{"five_stale_failures", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, nil, func(cell *Cell, scope *updateCommandScope) {
				d := coldAdmissionServiceDescriptor(scope.store.scope)
				switch row.name {
				case "foreign_root":
					d.Root = filepath.Dir(d.Root)
				case "foreign_installation":
					d.InstallationID += "-other"
				case "foreign_owner":
					d.UID = strconv.Itoa(os.Geteuid() + 1)
				case "foreign_adapter":
					d.Adapter = "foreground"
				case "foreign_host":
					d.Payload.Host += ".other"
				case "foreign_generation":
					d.Payload.Generation = d.InstallationID + "-2"
				case "nil_arguments":
					d.Payload.Args = nil
				case "one_argument":
					d.Payload.Args = []string{"--foreground"}
				case "fault":
					d.Faulted = true
				case "maintenance":
					d.DesiredState = "maintenance"
				}
				prior := writeColdAdmissionDescriptor(t, cell, d)
				path := cell.path("service", "descriptor.json")
				switch row.name {
				case "undecodable_descriptor":
					updateHoldCheck(t, os.WriteFile(path, []byte("{"), 0o600))
				case "descriptor_symlink":
					updateHoldCheck(t, os.Rename(path, path+".original"))
					updateHoldCheck(t, os.Symlink("descriptor.json.original", path))
				case "transition":
					updateHoldCheck(t, os.WriteFile(cell.path("service", "transition.json"), nil, 0o600))
				case "four_matching_failures":
					updateHoldCheck(t, writeAtomic(cell.path("service", "supervisor.json"), repairFaultFailures(4, d.RepairRevision), nil))
				case "five_matching_failures":
					updateHoldCheck(t, writeAtomic(cell.path("service", "supervisor.json"), repairFaultFailures(5, d.RepairRevision), nil))
				case "five_stale_failures":
					updateHoldCheck(t, writeAtomic(cell.path("service", "supervisor.json"), repairFaultFailures(5, d.RepairRevision-1), nil))
				}
				before := updateHoldTree(t, cell)
				if row.name == "unreadable_descriptor" {
					updateHoldCheck(t, os.Chmod(path, 0))
				}
				if row.want == errUpdateServiceUnverified {
					// The earlier generic service check can reject the same shape.
					// Test that the held reader also refuses it on the actual bytes.
					_, prior, err := readUpdateAdmissionDescriptor(t.Context(), scope.store.hold.directories[0], scope.store.scope)
					if err != row.want || prior != "" {
						t.Fatalf("held descriptor reader refusal = %v, want %v with no prior value", err, row.want)
					}
				}
				readerCalls := 0
				got, err := scope.admitCommandCold(t.Context(), true, func(context.Context, updateStoreScope) (updateAdmissionService, error) {
					readerCalls++
					return updateAdmissionService{registration: updateAdmissionAbsent, unit: updateAdmissionAbsent, link: updateAdmissionAbsent}, nil
				})
				if row.name == "unreadable_descriptor" {
					info, statErr := os.Lstat(path)
					updateHoldCheck(t, statErr)
					if info.Mode().Perm() != 0 {
						t.Fatal("refusal changed the unreadable descriptor")
					}
					updateHoldCheck(t, os.Chmod(path, 0o600))
				}
				updateHoldUnchanged(t, cell, before)
				if err != row.want {
					t.Fatalf("descriptor admission refusal = %v, want %v", err, row.want)
				}
				if row.want != nil {
					if readerCalls != 0 || !reflect.DeepEqual(got, updateColdAdmission{}) {
						t.Fatal("descriptor refusal asked for service arrangements or returned usable admission")
					}
					return
				}
				if readerCalls != 1 || got.enabled || got.priorDescriptor != prior {
					t.Fatal("admission did not bind the installed descriptor's exact bytes")
				}
			})
		})
	}
}

func TestColdAdmissionMissingServiceParent(t *testing.T) {
	for _, row := range []struct {
		name, prior string
		link        bool
		want        error
	}{
		{name: "proved_absent", prior: "none"},
		{name: "dangling_parent_link", link: true, want: errUpdateServiceUnverified},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, nil, func(cell *Cell, scope *updateCommandScope) {
				path := cell.path("service")
				updateHoldCheck(t, os.Rename(path, path+".away"))
				if row.link {
					updateHoldCheck(t, os.Symlink("service.missing", path))
				}
				before := updateHoldTree(t, cell)
				err := scope.withCommandRead(t.Context(), func() error {
					_, prior, err := readUpdateAdmissionDescriptor(t.Context(), scope.store.hold.directories[0], scope.store.scope)
					if prior != row.prior {
						t.Fatal("held descriptor reader confused a missing descriptor with an unknown parent")
					}
					return err
				})
				if err != row.want {
					t.Fatalf("service parent refusal = %v, want %v", err, row.want)
				}
				updateHoldUnchanged(t, cell, before)
			})
		})
	}
}

func TestColdAdmissionRemovalCut(t *testing.T) {
	withColdAdmissionScope(t, nil, func(cell *Cell, scope *updateCommandScope) {
		d := coldAdmissionServiceDescriptor(scope.store.scope)
		writeColdAdmissionDescriptor(t, cell, d)
		unitName := "witself-cell-" + d.InstallationID + ".service"
		unitDir := filepath.Join(t.TempDir(), "systemd", "user")
		registration := "v1\x00" + filepath.Join(unitDir, unitName) + "\x00" + filepath.Join(unitDir, "default.target.wants", unitName)
		record := cell.path("service", "registered")
		updateHoldCheck(t, os.WriteFile(record, []byte(registration), 0o600))
		entry := cell.path(updateMarkEntry)
		target := filepath.Join("payload", "stable-fixture", "service_host", "service_host", updateMarkEntry)
		updateHoldCheck(t, os.MkdirAll(filepath.Dir(cell.path(target)), 0o700))
		updateHoldCheck(t, os.WriteFile(cell.path(target), nil, 0o700))
		updateHoldCheck(t, os.Symlink(target, entry))
		// Removal deletes the entry before the descriptor and can leave the registration record.
		updateHoldCheck(t, os.Remove(entry))
		updateHoldCheck(t, os.Remove(cell.path("service", "descriptor.json")))
		for _, name := range []string{"entry_deleted", "entry_restored"} {
			t.Run(name, func(t *testing.T) {
				if name == "entry_restored" {
					updateHoldCheck(t, os.Symlink(target, entry))
				}
				before := updateHoldTree(t, cell)
				managerCalls := 0
				got, err := scope.admitCommandCold(t.Context(), true, func(context.Context, updateStoreScope) (updateAdmissionService, error) {
					_, err := os.Lstat(cell.path("pg", "PG_VERSION"))
					updateHoldCheck(t, err)
					_, err = os.Lstat(record)
					updateHoldCheck(t, err)
					return updateAdmissionService{
						registration: updateAdmissionOwned, unit: updateAdmissionAbsent, link: updateAdmissionAbsent,
						inspect: func(context.Context, ServiceDescriptor) (ServiceObservation, error) {
							managerCalls++
							return ServiceObservation{Available: true}, nil
						},
					}, nil
				})
				updateHoldUnchanged(t, cell, before)
				if err != errUpdateServiceUnverified || managerCalls != 0 || !reflect.DeepEqual(got, updateColdAdmission{}) {
					t.Fatal("removal cut with a remaining registration record was admitted or observed by the manager")
				}
			})
		}
	})
}

func TestCommandColdAdmissionBootstrapReread(t *testing.T) {
	withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
		accepted, err := scope.admitCommandCold(t.Context(), true, coldAdmissionNoService)
		updateHoldCheck(t, err)
		prep := coldAdmissionFence(t, c)

		const member = "run/postgres.password"
		root := scope.store.hold.directories[0]
		before, err := updateCopyStat(root, member)
		updateHoldCheck(t, err)
		holder := leaseTaken(t, leaseHolder(t, "kept", unix.F_WRLCK), c.path(member))
		profile, err := scope.recheckCommandCold(t.Context(), accepted, prep)
		if err == nil || err.Error() != "local cell password file is invalid" ||
			!reflect.DeepEqual(profile, updatePGConfig{}) {
			t.Fatalf("leased bootstrap reread returned %v, want password refusal and zero profile", err)
		}
		after, err := updateCopyStat(root, member)
		updateHoldCheck(t, err)
		if before != after {
			t.Fatal("bootstrap fixture changed file metadata")
		}
		holder.release()
		profile, err = scope.recheckCommandCold(t.Context(), accepted, prep)
		updateHoldCheck(t, err)
		checkColdAdmissionHBA(t, profile)
	})
}

func TestCommandColdAdmissionEarlierState(t *testing.T) {
	t.Run("worker_readiness_history", func(t *testing.T) {
		withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
			ctx := t.Context()
			updateHoldCheck(t, c.journal(ctx, "start", "operation", "started"))
			updateHoldCheck(t, c.journal(ctx, "start", "worker_ready", "started"))
			cause := &readinessError{component: "worker", deadlineExceeded: true}
			updateHoldCheck(t, c.journalCause(ctx, "start", "worker_ready", "failed", cause.Error()))
			updateHoldCheck(t, c.journal(ctx, "start", "operation", "done"))
			history, err := c.readJournal(ctx)
			updateHoldCheck(t, err)
			if history.pending != nil || history.tornTail {
				t.Fatal("fixture did not close the failed prior start")
			}
			before := updateHoldTree(t, c)
			got, err := scope.admitCommandCold(ctx, true, coldAdmissionNoService)
			if err != nil || got.source != scope.store.cold {
				t.Fatalf("failed historical readiness refused fresh admission: %v", err)
			}
			updateHoldUnchanged(t, c, before)
			prep := coldAdmissionFence(t, c)
			before = updateHoldTree(t, c)
			profile, err := scope.recheckCommandCold(ctx, got, prep)
			if err != nil {
				t.Fatalf("failed historical readiness refused event 8: %v", err)
			}
			checkColdAdmissionHBA(t, profile)
			updateHoldUnchanged(t, c, before)
		})
	})
	t.Run("malformed_recovery_boundary", func(t *testing.T) {
		t.Run("fresh", func(t *testing.T) {
			withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
				checkpointWrite(t, c, "recovery", "file at the recovery directory boundary")
				before := updateHoldTree(t, c)
				got, err := scope.admitCommandCold(t.Context(), true, func(context.Context, updateStoreScope) (updateAdmissionService, error) {
					t.Fatal("invalid root reached the service reader")
					return updateAdmissionService{}, nil
				})
				checkColdAdmissionRefusal(t, got, err, errUpdateStoreScope)
				updateHoldUnchanged(t, c, before)
			})
		})
		t.Run("event8", func(t *testing.T) {
			withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
				got, err := scope.admitCommandCold(t.Context(), true, coldAdmissionNoService)
				updateHoldCheck(t, err)
				prep := coldAdmissionFence(t, c)
				checkpointWrite(t, c, "recovery", "file at the recovery directory boundary")
				before := updateHoldTree(t, c)
				profile, err := scope.recheckCommandCold(t.Context(), got, prep)
				if err != errUpdateStoreScope || !reflect.DeepEqual(profile, updatePGConfig{}) {
					t.Fatalf("invalid root at event 8 returned %v, want scope refusal and zero profile", err)
				}
				updateHoldUnchanged(t, c, before)
			})
		})
	})
}
