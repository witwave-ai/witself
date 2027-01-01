package install

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

const updateStatusFolder = "journal/updates/update-1"

func updateStatusFixture(t *testing.T) string {
	t.Helper()
	r, _ := removeFixture(t)
	removeWrite(t, r.Root, "pg/PG_VERSION", []byte("16\n"))
	return r.Root
}

func updateStatusUnread(record string) UpdateStatusResult {
	return UpdateStatusResult{UpdateResult: UpdateResult{Token: update.ResultUnfinished, Reason: update.ReasonRecordsNotReadable,
		InstallationID: removeID, Operation: "update-1"}, Record: record}
}

func updateStatusBusy() UpdateStatusResult {
	got := updateStatusUnread(updateStatusFolder)
	got.Reason = update.ReasonBusy
	return got
}

// The fixture has no protected update records beyond the operation log.
func TestUpdateStatus(t *testing.T) {
	for _, row := range []struct {
		name         string
		change       func(t *testing.T, root string)
		installation string
		busy         bool
		want         UpdateStatusResult
	}{
		{"no_update", func(*testing.T, string) {}, removeID, false, UpdateStatusResult{}},
		{"no_update_busy", func(*testing.T, string) {}, removeID, true, UpdateStatusResult{}},
		{"open", func(t *testing.T, root string) { removeOpenOperation(t, root, "update") }, removeID, false, updateStatusUnread(updateStatusFolder)},
		{"open_without_id", func(t *testing.T, root string) { removeOpenOperation(t, root, "update") }, "", false, updateStatusUnread(updateStatusFolder)},
		{"another_installation", func(t *testing.T, root string) { removeOpenOperation(t, root, "update") }, "lc_ponmlkjihgfedcba", false, UpdateStatusResult{}},
		{"other_operation", func(t *testing.T, root string) { removeOpenOperation(t, root, "start") }, removeID, false, UpdateStatusResult{}},
		{"damaged_marker", func(t *testing.T, root string) {
			removeOpenOperation(t, root, "update")
			removeWrite(t, root, removeMarker, []byte("{}"))
		}, "", false, UpdateStatusResult{}},
		{"removal_begun", func(t *testing.T, root string) {
			removeOpenOperation(t, root, "update")
			removeMust(t, os.Remove(filepath.Join(root, "pg", "PG_VERSION")))
		}, removeID, false, UpdateStatusResult{}},
		{"held_busy", func(t *testing.T, root string) {
			removeOpenOperation(t, root, "update")
			removeHeld(t, root, ".owner.lock")
		}, removeID, true, updateStatusBusy()},
		{"open_lock_taken", func(t *testing.T, root string) {
			removeOpenOperation(t, root, "update")
			removeHeld(t, filepath.Join(root, "run"), "operation.lock")
		}, removeID, false, updateStatusBusy()},
		{"closed_lock_taken", func(t *testing.T, root string) {
			removeWrite(t, root, "journal/operations.jsonl", []byte(`{"operation":"update","step":"operation","state":"started","at":"2026-12-01T00:00:00Z","update_id":"update-1"}
{"operation":"update","step":"operation","state":"done","at":"2026-12-01T00:00:00Z"}
`))
			removeHeld(t, filepath.Join(root, "run"), "operation.lock")
		}, removeID, false, updateStatusUnread(updateStatusFolder)},
		{"lock_taken_inspection_failed", func(t *testing.T, root string) {
			removeOpenOperation(t, root, "update")
			removeWrite(t, root, "run/postgres.json", []byte("{"))
			removeHeld(t, filepath.Join(root, "run"), "operation.lock")
		}, removeID, false, updateStatusUnread(updateStatusFolder)},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := updateStatusFixture(t)
			row.change(t, root)
			before := removeSnapshot(t, filepath.Dir(root))
			if got := UpdateStatus(t.Context(), root, row.installation, row.busy); got != row.want {
				t.Errorf("update status = %+v, want %+v", got, row.want)
			}
			if !maps.Equal(before, removeSnapshot(t, filepath.Dir(root))) {
				t.Error("update status changed the tree")
			}
		})
	}
	t.Run("bad_paths", func(t *testing.T) {
		root := updateStatusFixture(t)
		for _, path := range []string{"relative", filepath.Join(filepath.Dir(root), "missing")} {
			if got := UpdateStatus(t.Context(), path, "", false); got != (UpdateStatusResult{}) {
				t.Errorf("a root without a record gave %+v", got)
			}
		}
	})
	t.Run("ended", func(t *testing.T) {
		root := updateStatusFixture(t)
		removeOpenOperation(t, root, "update")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if got := UpdateStatus(ctx, root, removeID, false); got != (UpdateStatusResult{}) {
			t.Errorf("an ended context gave %+v", got)
		}
	})
}

// A record of the update that cannot be read changes nothing in the ordinary
// status, and a manifest that cannot be read takes nothing from the update.
func TestUpdateStatusBesideOrdinary(t *testing.T) {
	want := StatusResult{InstallationID: removeID, AccountID: "account", State: "unfinished", Endpoint: "http://127.0.0.1:16002"}
	for _, row := range []struct {
		name, record string
		damage       func(t *testing.T, root string)
	}{
		{"maintenance", "journal/maintenance.json", func(t *testing.T, root string) {
			removeWrite(t, root, "journal/maintenance.json", []byte("{"))
		}},
		{"updates", updateStatusFolder, func(t *testing.T, root string) {
			removeMust(t, os.Remove(filepath.Join(root, "journal", "updates")))
			removeWrite(t, root, "journal/updates", nil)
		}},
		{"handoff", updateStatusFolder, func(t *testing.T, root string) {
			removeWrite(t, root, "payload/handoff.json", []byte("{"))
		}},
		{"manifest", "manifest.json", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := updateStatusFixture(t)
			removeOpenOperation(t, root, "update")
			removeJSON(t, root, "journal/maintenance.json", map[string]any{"generation": 1, "operation_id": "update-1", "since": time.Now().UTC()})
			removeMust(t, os.Mkdir(filepath.Join(root, "journal", "updates"), 0o700))
			removeWrite(t, root, "recovery/ckpt_aaaaaaaaaaaaaaaa/object", []byte("kept"))
			inspect := func() localcell.Inspection {
				t.Helper()
				cell, err := localcell.New(localcell.Config{Root: root})
				removeMust(t, err)
				got, err := cell.Inspect(t.Context())
				removeMust(t, err)
				return localcell.Inspection{Checkpoints: got.Checkpoints, CheckpointListing: got.CheckpointListing, CheckpointUnknown: got.CheckpointUnknown}
			}
			before := inspect()
			if len(before.Checkpoints) != 1 || before.CheckpointListing != "listed" {
				t.Fatalf("the fixture lists %d checkpoints, want one", len(before.Checkpoints))
			}
			check := func(record string) {
				t.Helper()
				if got, err := Status(t.Context(), root); err != nil || got != want {
					t.Errorf("ordinary status = %+v, error %v, want %+v", got, err, want)
				}
				if got := UpdateStatus(t.Context(), root, removeID, false); got != updateStatusUnread(record) {
					t.Errorf("update status = %+v, want the record %s", got, record)
				}
				if got := inspect(); !reflect.DeepEqual(got, before) {
					t.Error("the checkpoint summaries changed")
				}
			}
			check(updateStatusFolder)
			if row.damage != nil {
				row.damage(t, root)
				check(row.record)
				return
			}
			removeWrite(t, root, "manifest.json", []byte("{"))
			if got, err := Status(t.Context(), root); err != StatusUnreadable || got != (StatusResult{}) {
				t.Errorf("ordinary status = %+v, error %v, want unreadable", got, err)
			}
			if got := UpdateStatus(t.Context(), root, "", false); got != updateStatusUnread(row.record) {
				t.Errorf("update status = %+v, want the record %s", got, row.record)
			}
		})
	}
}
