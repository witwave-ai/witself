package install

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

const removeJournal = "journal/operations.jsonl"

func TestRemoveBegun(t *testing.T) {
	for _, row := range []struct {
		name, operation string
		fence           bool
	}{
		{name: "fence", fence: true},
		{name: "line_and_fence", operation: "update", fence: true},
		{name: "start", operation: "start"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, manager := removeFixture(t)
			removeWrite(t, r.Root, "pg/base/file", []byte("data"))
			if row.operation != "" {
				removeOpenOperation(t, r.Root, row.operation)
			}
			if row.fence {
				removeMaintenanceFence(t, r.Root)
			}
			removeGone(t, r, "account")
			if len(manager.calls) != 0 {
				t.Fatal("marked root without a unit reached the manager")
			}
		})
	}
}

func TestRemoveBegunProtected(t *testing.T) {
	for _, name := range []string{"operation_lock", "unmarked_before_record_lock", "host_running", "cancelled", "damaged_fence", "damaged_journal", "republished_entry"} {
		t.Run(name, func(t *testing.T) {
			r, manager := removeFixture(t)
			removeWrite(t, r.Root, "pg/base/file", []byte("data"))
			removeOpenOperation(t, r.Root, "start")
			ctx := t.Context()
			var look *removeCutContext
			want := RemoveResult{AccountID: "account"}
			reason := RemoveUnfinished
			switch name {
			case "operation_lock", "cancelled":
				cancellable, cancel := context.WithCancel(ctx)
				t.Cleanup(cancel)
				look = &removeCutContext{Context: cancellable, at: "/localcell.(*Cell).readUpdateMark", cut: cancel}
				ctx = look
				reason = RemoveCancelled
				if name == "operation_lock" {
					removeHeld(t, filepath.Join(r.Root, "run"), "operation.lock")
					reason = RemoveBusy
				}
			case "unmarked_before_record_lock":
				removeWrite(t, r.Root, "pg/PG_VERSION", []byte("16\n"))
				removeHeld(t, r.Root, removeMarker)
			case "host_running":
				recordedUnit(t, r)
				removeHeld(t, r.Root, ".service-host.lock")
				want.HostRunning = true
				reason = RemoveBusy
			case "damaged_fence":
				removeWrite(t, r.Root, "journal/maintenance.json", []byte("{"))
			case "damaged_journal":
				removeWrite(t, r.Root, removeJournal, []byte("{broken}\n"))
				reason = RemoveUnreadable
			case "republished_entry":
				removeMarkFixtureEntry(t, r.Root)
			}
			removeKeptContext(ctx, t, r, reason, want)
			if look != nil && look.looked != (name == "cancelled") {
				t.Fatal("the first mark look did not respect lock precedence")
			}
			if name == "host_running" && !slices.Equal(manager.calls, []string{"inspect"}) {
				t.Fatalf("host guard asked the manager %v", manager.calls)
			}
		})
	}
}

func removeMarkFixtureEntry(t *testing.T, root string) {
	t.Helper()
	const program = "payload/stable-1-0123456789abcdef/service_host/witself-service-host"
	removeWrite(t, root, program, []byte("service host"))
	removeMust(t, os.Chmod(filepath.Join(root, program), 0700))
	removeMust(t, os.Symlink(program, filepath.Join(root, "witself-service-host")))
}

func TestRemoveResumesMarkedCuts(t *testing.T) {
	for _, row := range []struct {
		name  string
		step  int
		carry string
	}{
		{"before_data_line", 3, "line"},
		{"before_data_fence", 3, "fence"},
		{"partial_data_line", 0, "line"},
		{"partial_data_fence", 0, "fence"},
		{"before_manifest", 4, ""},
		{"before_programs", 5, ""},
		{"before_locks", 6, ""},
		{"before_check", 7, ""},
		{"before_record", 8, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := removeFullTree(t)
			removeMarkFixtureEntry(t, r.Root)
			cutting, reached := true, false
			gone := func(name string) bool {
				_, err := os.Lstat(filepath.Join(r.Root, name))
				return errors.Is(err, os.ErrNotExist)
			}
			if row.step == 0 {
				removeDeviceLook(t, func(path string, device uint64) uint64 {
					if cutting && path == filepath.Join(r.Root, "spool") && gone("pg") {
						reached = true
						return device + 1
					}
					return device
				})
			}
			old := removeOpen
			t.Cleanup(func() { removeOpen = old })
			var missingLocks []string
			var protection, protectionBytes string
			var firstRetryLook bool
			removeOpen = func(root string) (*trust.Removal, error) {
				removal, err := old(root)
				if err == nil {
					removeReplaceCallback(t, removal, "before", func(step int) error {
						if cutting && step == row.step {
							reached = true
							return errors.New("test cut")
						}
						if !cutting {
							firstRetryLook = firstRetryLook || step == 1
							for _, name := range missingLocks {
								if !gone(name) {
									t.Errorf("retry recreated %q before deletion step %d", name, step)
								}
							}
							if protection != "" && step <= 3 {
								if raw, err := os.ReadFile(protection); err != nil || string(raw) != protectionBytes {
									t.Error("retry changed the protection before deleting journal")
								}
							}
						}
						return nil
					})
				}
				return removal, err
			}
			if _, err := Remove(t.Context(), r); err != RemoveFailed || !reached {
				t.Fatalf("removal failed to reach cut %q: %v", row.name, err)
			}
			if !gone("witself-service-host") || !gone(removeDescriptor) || !gone("pg/PG_VERSION") {
				t.Fatal("cut left an entry, descriptor, or PG_VERSION")
			}
			if gone("journal") != (row.carry == "") {
				t.Fatal("journal presence does not match the deletion cut")
			}
			switch row.carry {
			case "line":
				removeOpenOperation(t, r.Root, "update")
				protection = filepath.Join(r.Root, removeJournal)
			case "fence":
				removeMaintenanceFence(t, r.Root)
				protection = filepath.Join(r.Root, "journal/maintenance.json")
			}
			if protection != "" {
				protectionBytes = string(fixtureBytes(t, protection))
			}
			// A cut inside run/ can also lose the operation lock while
			// leaving both the manifest and the update protection.
			if row.step == 0 {
				removeMust(t, os.Remove(filepath.Join(r.Root, "run/operation.lock")))
			}
			for _, name := range []string{"run/operation.lock", ".owner.lock", ".service-host.lock"} {
				if gone(name) {
					missingLocks = append(missingLocks, name)
				}
			}
			cutting = false
			account := "account"
			if row.step >= 5 {
				account = ""
			}
			removeGone(t, r, account)
			if !firstRetryLook {
				t.Fatal("retry skipped the first deletion step")
			}
		})
	}
}

func TestRemoveDuringUpdateMove(t *testing.T) {
	for _, fence := range []bool{false, true} {
		for _, entry := range []bool{false, true} {
			t.Run(fmt.Sprintf("fence=%t/entry=%t", fence, entry), func(t *testing.T) {
				r, manager := removeFixture(t)
				removeOpenOperation(t, r.Root, "update")
				if entry {
					removeMarkFixtureEntry(t, r.Root)
					removeServiceRecord(t, r.Root, "foreground")
				}
				if fence {
					removeJSON(t, r.Root, "journal/maintenance.json", map[string]any{
						"generation": 2, "operation_id": "update-1", "since": "2026-01-01T00:00:00Z",
					})
				}
				ticket := update.MoveTicket{
					Version: 1, Generation: 2, Root: r.Root, InstallationID: r.InstallationID, OperationID: "update-1", Lineage: "lineage",
					OldMove: update.DataMove{From: "pg", To: "source/pg"}, NewMove: update.DataMove{From: "copy/pg", To: "pg"},
					OldData: "old", NewData: "new", OldInventory: strings.Repeat("a", 64), NewInventory: strings.Repeat("b", 64),
					OldControl: strings.Repeat("c", 64), OldState: update.MoveSourceExact,
					Witness: strings.Repeat("d", 64),
					Target:  update.ManifestTuple{PostgreSQLVersion: "16.1", ServerVersion: "1.2.3", WorkerVersion: "1.2.3"},
				}
				ticket.Final.Attempt = "attempt_abcdefghijklmnop"
				ticket.Final.Digest = strings.Repeat("e", 64)
				raw, err := ticket.Canonical()
				removeMust(t, err)
				const op = "journal/updates/update-1/"
				removeWrite(t, r.Root, op+"move.json", raw)
				removeWrite(t, r.Root, op+"source/pg/PG_VERSION", []byte("16\n"))
				removeWrite(t, r.Root, op+"copy/pg/PG_VERSION", []byte("16\n"))
				removeUnchanged(t.Context(), t, r, RemoveUnfinished, "account")
				if len(manager.calls) != 0 {
					t.Fatal("open move reached the service manager")
				}
			})
		}
	}
}

func TestRemoveUnmarkedUpdate(t *testing.T) {
	for _, name := range []string{"38b", "49d", "50"} {
		t.Run(name, func(t *testing.T) {
			r, _ := removeFixture(t)
			switch name {
			case "38b":
				removeWrite(t, r.Root, "pg/PG_VERSION", []byte("16\n"))
				removeOpenOperation(t, r.Root, "update")
			case "49d":
				removeMarkFixtureEntry(t, r.Root)
				removeServiceRecord(t, r.Root, "foreground")
				removeOpenOperation(t, r.Root, "update")
			case "50":
				removeWrite(t, r.Root, "pg/PG_VERSION", []byte("16\n"))
				removeMaintenanceFence(t, r.Root)
			}
			removeUnchanged(t.Context(), t, r, RemoveUnfinished, "account")
		})
	}
}

func TestRemoveBegunLastInspection(t *testing.T) {
	for _, row := range []struct {
		name string
		boot bool
		want RemoveReason
	}{
		{"mark_disappears", false, RemoveUnfinished},
		{"mark_disappears_after_reconciliation", true, RemoveFailed},
		{"operation_changes", false, RemoveUnfinished},
		{"operation_changes_after_reconciliation", true, RemoveFailed},
		{"operation_disappears", false, RemoveUnfinished},
		{"another_installation", false, RemoveFailed},
		{"inspection_fails", false, RemoveFailed},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, manager := removeFixture(t)
			removeOpenOperation(t, r.Root, "start")
			removeWrite(t, r.Root, "pg/base/file", []byte("data"))
			if row.boot {
				removeProcess(t, r.Root, "server", removalBystander(t), "linux:previous:1")
			}
			var atRecheck map[string]removeEntry
			looks := 0
			removeDeviceLook(t, func(path string, device uint64) uint64 {
				if path != filepath.Join(r.Root, "run") {
					return device
				}
				looks++
				if looks != 2 {
					return device
				}
				if row.boot {
					if _, err := os.Lstat(filepath.Join(r.Root, "run/server.json")); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("old-boot reconciliation did not clear the record before the recheck")
					}
				}
				switch row.name {
				case "mark_disappears", "mark_disappears_after_reconciliation":
					removeWrite(t, r.Root, "pg/PG_VERSION", []byte("16\n"))
				case "operation_changes", "operation_changes_after_reconciliation":
					removeOpenOperation(t, r.Root, "stop")
				case "operation_disappears":
					removeMust(t, os.Remove(filepath.Join(r.Root, removeJournal)))
				case "another_installation":
					removeManifest(t, r.Root, "different")
				case "inspection_fails":
					removeWrite(t, r.Root, removeJournal, []byte("{broken}\n"))
				}
				atRecheck = removeSnapshot(t, r.Root)
				return device
			})
			if _, err := Remove(t.Context(), r); err != row.want {
				t.Fatalf("last inspection returned %v, want %v", err, row.want)
			}
			if atRecheck == nil || !maps.Equal(atRecheck, removeSnapshot(t, r.Root)) || len(manager.calls) != 0 {
				t.Fatal("last inspection was missed or caused a subsequent effect")
			}
		})
	}
}

func TestRemoveBegunFinalRefusal(t *testing.T) {
	for _, row := range []struct {
		name string
		want RemoveReason
	}{
		{"unit", RemoveServiceConflict},
		{"journal", RemoveFailed},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, manager := removeFixture(t)
			recordedUnit(t, r)
			removeOpenOperation(t, r.Root, "start")
			var atRecheck map[string]removeEntry
			manager.onInspect = func() {
				if len(manager.calls) != 2 {
					return
				}
				switch row.name {
				case "unit":
					manager.registered = true
					removeWrite(t, r.Root, "pg/PG_VERSION", []byte("16\n"))
				case "journal":
					removeWrite(t, r.Root, removeJournal, []byte("{broken}\n"))
				}
				atRecheck = removeSnapshot(t, r.Root)
			}
			if _, err := Remove(t.Context(), r); err != row.want {
				t.Fatalf("final admission returned %v, want %v", err, row.want)
			}
			if atRecheck == nil || !maps.Equal(atRecheck, removeSnapshot(t, r.Root)) {
				t.Fatal("refusal was missed or caused a subsequent effect")
			}
		})
	}
}
