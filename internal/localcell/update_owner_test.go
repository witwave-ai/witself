//go:build linux

package localcell

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

func updateOwnerFixture(t *testing.T) (*Cell, *UpdateHold, Manifest) {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	if os.Geteuid() == 0 {
		t.Skip("stable update owners must be non-root")
	}
	cell := updateHoldPairFixture(t)
	m := Manifest{LayoutVersion: LayoutVersion, InstallationID: "lc-owner",
		CreatedAt: time.Date(2026, 12, 30, 1, 0, 0, 123, time.FixedZone("fixture", -7*60*60)),
		Ports:     Ports{Postgres: 1, ServerAPI: 2, ServerHealth: 3, ServerMetrics: 4, WorkerHealth: 5, WorkerMetrics: 6},
		Database:  localDatabaseName, Role: "localcell", PrincipalLayoutVersion: PrincipalLayoutVersion,
		PrincipalRoles: installerRoleNames(), Installed: true}
	writeUpdateOwnerMarker(t, cell, cell.cfg.Root, strconv.Itoa(os.Geteuid()), m.InstallationID)
	updateHoldCheck(t, writeAtomic(cell.path("manifest.json"), m, nil))
	hold, err := cell.HoldUpdate(t.Context())
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, hold.Close()) })
	return cell, hold, m
}

func writeUpdateOwnerMarker(t *testing.T, cell *Cell, root, uid, id string) {
	t.Helper()
	data, err := lockfile.EncodeInstallationRecord(root, uid, id)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(cell.path(updateHoldMarker), data, 0o600))
}

func TestUpdateStableOwnerDerivesHost(t *testing.T) {
	cell, hold, m := updateOwnerFixture(t)
	want := update.StableOwner{InstallationID: m.InstallationID, UID: strconv.Itoa(os.Geteuid()), Root: cell.cfg.Root,
		Host: "witself-cell-lc-owner.service", CreatedAt: "2026-12-30T08:00:00.000000123Z", LayoutVersion: m.LayoutVersion,
		PrincipalLayoutVersion: m.PrincipalLayoutVersion, PrincipalRoles: m.PrincipalRoles, Database: m.Database, Role: m.Role}
	check := func(t *testing.T) {
		t.Helper()
		got, reason := cell.readUpdateStableOwner(t.Context(), hold)
		if reason != 0 || !reflect.DeepEqual(got, want) {
			t.Errorf("collected stable owner differs from installed evidence, reason %v", reason)
		}
	}
	t.Run("descriptor_absent", check)
	t.Run("mutable_service_observations", func(t *testing.T) {
		updateHoldCheck(t, os.Mkdir(cell.path("service"), 0o700))
		updateHoldCheck(t, writeAtomic(cell.path("service", "descriptor.json"), ServiceDescriptor{
			Version: 1, InstallationID: m.InstallationID, UID: want.UID, Root: want.Root,
			Runtime: "local", Scope: "user", Adapter: "systemd-user", ResourceProfile: "unconfigured",
			DesiredState: "stopped", Faulted: true, Revision: 4, RepairRevision: 3,
			Payload: ServicePayload{Host: cell.path("payload", "host"), Generation: "fixture"},
		}, nil))
		updateHoldCheck(t, os.WriteFile(cell.path("service", "registered"), []byte("fixture record"), 0o600))
		check(t)
	})
}

func TestUpdateStableOwnerReadRefusal(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*testing.T, *Cell, *Manifest)
	}{
		{"marker_absent", func(t *testing.T, c *Cell, _ *Manifest) {
			updateHoldCheck(t, os.Remove(c.path(updateHoldMarker)))
		}},
		{"marker_uid", func(t *testing.T, c *Cell, m *Manifest) {
			writeUpdateOwnerMarker(t, c, c.cfg.Root, strconv.Itoa(os.Geteuid()+1), m.InstallationID)
		}},
		{"marker_root", func(t *testing.T, c *Cell, m *Manifest) {
			writeUpdateOwnerMarker(t, c, c.path("different"), strconv.Itoa(os.Geteuid()), m.InstallationID)
		}},
		{"manifest_id", func(t *testing.T, c *Cell, m *Manifest) {
			m.InstallationID = "lc-foreign"
			updateHoldCheck(t, writeAtomic(c.path("manifest.json"), m, nil))
		}},
		{"manifest_created_at", func(t *testing.T, c *Cell, m *Manifest) {
			m.CreatedAt = time.Time{}
			updateHoldCheck(t, writeAtomic(c.path("manifest.json"), m, nil))
		}},
		{"manifest_mode", func(t *testing.T, c *Cell, _ *Manifest) {
			updateHoldCheck(t, os.Chmod(c.path("manifest.json"), 0o644))
		}},
		{"marker_hardlink", func(t *testing.T, c *Cell, _ *Manifest) {
			updateHoldCheck(t, os.Link(c.path(updateHoldMarker), c.path("linked-marker")))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			cell, hold, m := updateOwnerFixture(t)
			row.change(t, cell, &m)
			attempts := 0
			cell.observeRootWalk = func(begin bool) {
				if begin {
					attempts++
				}
			}
			if _, reason := cell.readUpdateStableOwner(t.Context(), hold); reason != updateTxnStableMemberUnreadable {
				t.Errorf("reason = %v, want stable member unreadable", reason)
			}
			if attempts != 2 {
				t.Errorf("attempts = %d, want 2", attempts)
			}
		})
	}
}

func TestUpdateStableOwnerRecordBounds(t *testing.T) {
	for _, row := range []struct {
		name string
		path string
		max  int
	}{
		{"manifest", "manifest.json", updateStoreMaxBytes},
		{"marker", updateHoldMarker, lockfile.InstallationRecordMaxBytes},
	} {
		t.Run(row.name, func(t *testing.T) {
			cell, hold, _ := updateOwnerFixture(t)
			path := cell.path(row.path)
			record := paddedUpdateLocalRecord(t, path, row.max)
			updateHoldCheck(t, os.WriteFile(path, []byte(record), 0o600))
			if _, reason := cell.readUpdateStableOwner(t.Context(), hold); reason != 0 {
				t.Fatal("owner record at the limit was refused")
			}
			updateHoldCheck(t, os.WriteFile(path, []byte(record+" "), 0o600))
			if _, reason := cell.readUpdateStableOwner(t.Context(), hold); reason != updateTxnStableMemberUnreadable {
				t.Fatal("oversized owner record with a valid prefix was accepted")
			}
		})
	}
}

func paddedUpdateLocalRecord(t *testing.T, path string, size int) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	updateHoldCheck(t, err)
	return string(raw) + strings.Repeat(" ", size-len(raw))
}

func TestUpdateStableOwnerRetriesUnderSameHold(t *testing.T) {
	cell, hold, m := updateOwnerFixture(t)
	updateHoldCheck(t, os.Remove(cell.path(updateHoldMarker)))
	attempts := 0
	cell.observeRootWalk = func(begin bool) {
		if begin {
			attempts++
			if attempts == 2 {
				writeUpdateOwnerMarker(t, cell, cell.cfg.Root, strconv.Itoa(os.Geteuid()), m.InstallationID)
			}
		}
	}
	if owner, reason := cell.readUpdateStableOwner(t.Context(), hold); reason != 0 || owner.InstallationID != m.InstallationID {
		t.Errorf("second guarded read did not collect owner, reason %v", reason)
	}
	if attempts != 2 {
		t.Errorf("attempts = %d, want 2", attempts)
	}
}

func TestUpdateStableOwnerRejectsLostExclusion(t *testing.T) {
	cell, hold, _ := updateOwnerFixture(t)
	t.Run("absent_hold", func(t *testing.T) {
		if _, reason := cell.readUpdateStableOwner(t.Context(), nil); reason != updateTxnMissingExclusion {
			t.Errorf("reason = %v, want missing exclusion", reason)
		}
	})
	t.Run("wrong_cell", func(t *testing.T) {
		other := updateHoldPairFixture(t)
		if _, reason := other.readUpdateStableOwner(t.Context(), hold); reason != updateTxnMissingExclusion {
			t.Errorf("reason = %v, want missing exclusion", reason)
		}
	})
	t.Run("lost_during_read", func(t *testing.T) {
		cell.observeRootWalk = func(begin bool) {
			if !begin {
				updateHoldCheck(t, hold.Close())
			}
		}
		if _, reason := cell.readUpdateStableOwner(t.Context(), hold); reason != updateTxnMissingExclusion {
			t.Errorf("reason = %v, want missing exclusion", reason)
		}
	})
}

func TestUpdateStableOwnerUsesLiveLinuxEncodings(t *testing.T) {
	pid := os.Getpid()
	boot, err := serviceBootID()
	updateHoldCheck(t, err)
	start, alive, err := processIdentity(pid)
	updateHoldCheck(t, err)
	if !alive {
		t.Fatal("test process not observed alive")
	}
	witness, ok := update.PreparationWitnessFromLinuxLease(boot, start, pid)
	if !ok || !witness.Valid() || witness.PID != pid {
		t.Fatal("live lease did not produce a valid update witness")
	}
}

func TestUpdatePreparationSubjectRequiresCommittedPlan(t *testing.T) {
	s := newUpdateStoreFixture(t)
	p := updateStorePreparationFixture(t, &s)
	updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), p))
	dir := s.cell.path("journal", "updates", p.OperationID)
	subject := updateTxnSubject{intent: p.plan.IntentID,
		key: updateTxnKey{s.scope.InstallationID, p.OperationID, p.Initial.Counter}, owner: p.updateTxnOwner()}
	// Opened operations can already have durable progress beside the records.
	updateHoldCheck(t, os.WriteFile(s.cell.path("journal", "updates", p.OperationID, "event-1.json"), nil, 0o600))
	if got, ok := s.cell.matchesUpdatePreparation(t.Context(), dir, subject); !ok || got.StopEpoch != p.StopEpoch {
		t.Fatal("opened operation did not match its prepared subject")
	}
	t.Run("foreign_directory", func(t *testing.T) {
		foreign := filepath.Join(testPrivateRoot(t), p.OperationID)
		updateHoldCheck(t, os.Mkdir(foreign, 0o700))
		for _, name := range updatePreparationNames {
			raw, err := os.ReadFile(filepath.Join(dir, name))
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.WriteFile(filepath.Join(foreign, name), raw, 0o600))
		}
		if _, ok := s.cell.matchesUpdatePreparation(t.Context(), foreign, subject); ok {
			t.Fatal("owner reader accepted the records outside their installation")
		}
	})
	t.Run("intent", func(t *testing.T) {
		changed := subject
		changed.intent = "different-intent"
		if _, ok := s.cell.matchesUpdatePreparation(t.Context(), dir, changed); ok {
			t.Fatal("owner reader accepted an intent supplied by its caller")
		}
	})
	t.Run("plan_commitment", func(t *testing.T) {
		name := s.cell.path("journal", "updates", p.OperationID, updatePlanName)
		old, err := os.ReadFile(name)
		updateHoldCheck(t, err)
		t.Cleanup(func() { updateHoldCheck(t, os.WriteFile(name, old, 0o600)) })
		changed := p.plan
		changed.ReservedBytes += changed.ReserveBlockSize
		raw, err := changed.updatePlanBytes(p.journal)
		updateHoldCheck(t, err)
		updateHoldCheck(t, os.WriteFile(name, raw, 0o600))
		if _, ok := s.cell.matchesUpdatePreparation(t.Context(), dir, subject); ok {
			t.Fatal("owner reader accepted a plan with a different commitment")
		}
	})
	for _, name := range updatePreparationNames {
		t.Run(name, func(t *testing.T) {
			path := s.cell.path("journal", "updates", p.OperationID, name)
			raw, err := os.ReadFile(path)
			updateHoldCheck(t, err)
			t.Cleanup(func() { updateHoldCheck(t, os.WriteFile(path, raw, 0o600)) })
			updateHoldCheck(t, os.Remove(path))
			if _, ok := s.cell.matchesUpdatePreparation(t.Context(), dir, subject); ok {
				t.Fatal("owner reader accepted an incomplete preparation")
			}
		})
	}
}
