package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const (
	repairEntryName       = "witself-service-host"
	repairEntryTemporary  = ".witself-service-host.next"
	repairEntryTransition = "service/transition.json"
	repairEntryFence      = "journal/maintenance.json"
	repairOperationLog    = "journal/operations.jsonl"
	repairBinding         = "service/binding.json"
	repairBindingStale    = `{"version":1,"generation":"stable-9-0123456789abcdef","activation_revision":7,"record_revision":4}`
)

// repairEntryRecords are the records that clearing a fault writes.
var repairEntryRecords = []string{removeDescriptor, "service/boot.json", "journal/operations.jsonl", "manifest.json"}

// repairEntryCell is repairFixture with the text that its entry must have.
func repairEntryCell(t *testing.T) (root, text string) {
	t.Helper()
	root = repairFixture(t)
	text, err := filepath.Rel(root, fixtureServiceMember(root, serviceActiveRecord(t, root).Generation))
	removeMust(t, err)
	repairEntryIs(t, root, text)
	return root, text
}

func repairEntryIs(t *testing.T, root, want string) {
	t.Helper()
	if text, err := os.Readlink(filepath.Join(root, repairEntryName)); err != nil || text != want {
		t.Fatal("the entry does not name the activated generation's host")
	}
}

func repairEntryGone(t *testing.T, root string, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := os.Lstat(filepath.Join(root, name)); err != nil {
			t.Fatal("the fixture misses a name that the row removes")
		}
		removeMust(t, os.RemoveAll(filepath.Join(root, name)))
	}
}

func repairEntryAbsent(t *testing.T, root string, names ...string) {
	t.Helper()
	for _, name := range names {
		if _, err := os.Lstat(filepath.Join(root, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s is there", name)
		}
	}
}

// repairEntryMissingBase is E25's partial removal after an earlier start.
func repairEntryMissingBase(t *testing.T) (root, text string) {
	t.Helper()
	root, text = repairEntryCell(t)
	removeWrite(t, root, "pg/PG_VERSION", []byte("16\n"))
	removeWrite(t, root, "pg/base/1/1", []byte("data"))
	repairEntryGone(t, root, repairEntryName, "service", "pg/base")
	return root, text
}

// repairEntryRun repairs the cell and requires the whole result, and a tree that
// differs in nothing but the named files. It fills in what the rows share: the
// installation, and no registration unless the row names one.
func repairEntryRun(ctx context.Context, t *testing.T, root string, want RepairResult, changed ...string) {
	t.Helper()
	want.InstallationID = removeID
	if want.Registration == "" {
		want.Registration = RepairUnregistered
	}
	before := removeSnapshot(t, root)
	if got := Repair(ctx, root); got != want {
		t.Fatalf("result = %+v, want %+v", got, want)
	}
	after := removeSnapshot(t, root)
	for _, name := range changed {
		delete(before, filepath.Join(root, name))
		delete(after, filepath.Join(root, name))
	}
	if !maps.Equal(before, after) {
		t.Fatalf("the command changed more than %q", changed)
	}
}

// repairEntryLive records a live child as the cell's server and returns how to
// ask whether it still runs.
func repairEntryLive(t *testing.T, root string) (alive func() bool) {
	t.Helper()
	pid := removeChild(t)
	start, running := removeChildIdentity(t, pid)
	if !running {
		t.Fatal("the synthetic program did not start")
	}
	removeProcess(t, root, "server", pid, start)
	return func() bool { _, alive := removeChildIdentity(t, pid); return alive }
}

// repairEntryEdit changes one record of the fixture as JSON and keeps its
// numbers as they are.
func repairEntryEdit(t *testing.T, root, name string, change func(map[string]any)) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(fixtureBytes(t, filepath.Join(root, name))))
	decoder.UseNumber()
	var record map[string]any
	removeMust(t, decoder.Decode(&record))
	change(record)
	removeJSON(t, root, name, record)
}

func repairEntryJournal(t *testing.T, root string, change func(active string, rows map[string]any)) {
	t.Helper()
	active := serviceActiveRecord(t, root).Generation
	repairEntryEdit(t, root, "payload/handoff.json", func(journal map[string]any) {
		change(active, journal["generations"].(map[string]any))
	})
}

// repairEntryRefused proves what a fixture is about: the republication itself
// gives the reason and changes nothing.
func repairEntryRefused(t *testing.T, root string, want trust.Reason) {
	t.Helper()
	before := removeSnapshot(t, root)
	if got, err := trust.Republish(t.Context(), root, removeID, repairFixtureAdmit); err != want || got != (trust.RepublishResult{}) {
		t.Fatalf("the fixture's republication gives %+v and %v, want %s", got, err, want)
	}
	if !maps.Equal(before, removeSnapshot(t, root)) {
		t.Fatal("the fixture's republication changed the tree")
	}
}

func repairEntryOutdated(t *testing.T, root string) {
	t.Helper()
	removeWrite(t, root, "payload/handoff.json", []byte(`{"version":1,"revision":3,"generations":{}}`+"\n"))
	repairEntryRefused(t, root, trust.ReasonInstallationOutdated)
}

func repairEntryActivating(t *testing.T, root string) {
	t.Helper()
	repairEntryJournal(t, root, func(active string, rows map[string]any) {
		row := rows[active].(map[string]any)
		row["state"], row["receipt"], row["activation_revision"] = "activating", nil, 0
	})
	repairEntryRefused(t, root, trust.ReasonHandoffTransition)
}

// repairEntryRegressed takes the activated generation's own record out of the
// trust state.
func repairEntryRegressed(t *testing.T, root string) {
	t.Helper()
	var document string
	repairEntryJournal(t, root, func(active string, rows map[string]any) {
		document = rows[active].(map[string]any)["staging_anchor"].(map[string]any)["document"].(string)
	})
	repairEntryEdit(t, root, "trust/trust-state.json", func(state map[string]any) {
		installed := state["installed"].(map[string]any)
		if installed[document] == nil {
			t.Fatal("the fixture's trust state has no record of its generation")
		}
		delete(installed, document)
	})
	repairEntryRefused(t, root, trust.ReasonInstallationRegressed)
}

// repairEntrySuperseded adds a superseded row whose trust record is gone.
func repairEntrySuperseded(t *testing.T, root string) {
	t.Helper()
	const other = "stable-9-0000000000000009"
	repairEntryJournal(t, root, func(active string, rows map[string]any) {
		receipt := maps.Clone(rows[active].(map[string]any)["receipt"].(map[string]any))
		receipt["generation"] = other
		rows[other] = map[string]any{
			"state": "superseded", "receipt": receipt, "activation_revision": 1,
			"predecessor": map[string]any{"generation": "", "activation_revision": 0}, "update_binding": nil,
			"staging_anchor": map[string]any{"document": strings.Repeat("0", 64), "installed": strings.Repeat("0", 64)},
		}
	})
	repairEntryRefused(t, root, trust.ReasonInstallationRegressed)
}

func repairEntryFenced(t *testing.T, root string) {
	t.Helper()
	removeJSON(t, root, repairEntryFence, map[string]any{
		"generation": 1, "operation_id": "update-1", "since": time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	})
}

func repairUpdateRecord(operation, step, state, id string) string {
	var updateID string
	if id != "" {
		updateID = fmt.Sprintf(`,"update_id":%q`, id)
	}
	return fmt.Sprintf(`{"operation":%q,"step":%q,"state":%q,"at":"2026-12-01T00:00:00Z"%s}`+"\n", operation, step, state, updateID)
}

func repairUpdateOpener() string {
	return repairUpdateRecord("update", "operation", "started", "update-1")
}

func repairClosedUpdate() string {
	history := repairUpdateOpener()
	for _, step := range []string{
		"prepared", "maintenance_requested", "acknowledged", "quiesced", "recovery_verified",
		"migrating", "activated", "health_verified", "committed",
	} {
		history += repairUpdateRecord("update", step, "started", "") + repairUpdateRecord("update", step, "done", "")
	}
	return history + repairUpdateRecord("update", "operation", "done", "")
}

// repairWriterFixture gives both writes something to fix. The binding revision
// must advance exactly once, and every other path must retain its snapshot.
func repairWriterFixture(t *testing.T) (root, entry string) {
	t.Helper()
	root, entry = repairEntryCell(t)
	repairEntryGone(t, root, repairEntryName)
	removeWrite(t, root, repairBinding, []byte(repairBindingStale))
	return root, entry
}

func repairWriterRun(t *testing.T, root, entry string, cause RepairEntryCause) {
	t.Helper()
	want := RepairResult{Reason: RepairNone, DesiredState: "stopped", Entry: RepairEntry{Cause: cause}}
	if cause != RepairCauseNone {
		repairEntryRun(t.Context(), t, root, want)
		repairEntryAbsent(t, root, repairEntryName)
		repairBindingIs(t, root, repairBindingStale)
		return
	}
	want.MayHaveChanged = true
	want.Entry = RepairEntry{State: RepairEntryWritten, Binding: RepairBindingWritten}
	repairEntryRun(t.Context(), t, root, want, repairEntryName, repairBinding)
	repairEntryIs(t, root, entry)
	repairBindingIs(t, root, repairBindingText(t, root, 5))
}

func TestRepairWriterJournal(t *testing.T) {
	open := repairUpdateOpener()
	closed := repairClosedUpdate()
	start := repairUpdateRecord("start", "operation", "started", "")
	torn := strings.TrimSuffix(open, "\n")
	for _, row := range []struct {
		name, journal string
		absent        bool
		cause         RepairEntryCause
	}{
		{name: "journal_absent", absent: true},
		{name: "journal_empty"},
		{name: "closed_start", journal: start + repairUpdateRecord("start", "operation", "done", "")},
		{name: "open_start", journal: start},
		{name: "closed_update", journal: closed},
		{name: "open_update", journal: open, cause: RepairCauseMaintenance},
		{name: "open_update_with_progress", journal: open + repairUpdateRecord("update", "prepared", "started", ""), cause: RepairCauseMaintenance},
		{name: "open_update_torn_progress", journal: open + `{"operation":"update","step":`, cause: RepairCauseMaintenance},
		{name: "torn_opener", journal: torn},
		{name: "torn_opener_after_update", journal: closed + torn},
		{name: "second_update_open", journal: closed + repairUpdateRecord("update", "operation", "started", "update-2"), cause: RepairCauseMaintenance},
		{name: "damaged", journal: "not a record\n", cause: RepairCauseUnreadable},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, entry := repairWriterFixture(t)
			if row.absent {
				repairEntryGone(t, root, repairOperationLog)
			} else {
				removeWrite(t, root, repairOperationLog, []byte(row.journal))
			}
			repairWriterRun(t, root, entry, row.cause)
		})
	}
}

func TestRepairWriterFence(t *testing.T) {
	for _, row := range []struct {
		name    string
		prepare func(*testing.T, string)
		cause   RepairEntryCause
	}{
		{name: "absent_leaf"},
		{name: "absent_parent", prepare: func(t *testing.T, root string) {
			repairEntryGone(t, root, "journal")
		}},
		{name: "active", prepare: repairEntryFenced, cause: RepairCauseMaintenance},
		{name: "damaged", prepare: func(t *testing.T, root string) {
			removeWrite(t, root, repairEntryFence, []byte("{"))
		}, cause: RepairCauseMaintenance},
		{name: "unsafe_leaf", prepare: func(t *testing.T, root string) {
			removeMust(t, os.Symlink("elsewhere", filepath.Join(root, repairEntryFence)))
		}, cause: RepairCauseMaintenance},
		{name: "unsafe_parent", prepare: func(t *testing.T, root string) {
			removeMust(t, os.Chmod(filepath.Join(root, "journal"), 0o755))
		}, cause: RepairCauseUnreadable},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, entry := repairWriterFixture(t)
			if row.prepare != nil {
				row.prepare(t, root)
			}
			repairWriterRun(t, root, entry, row.cause)
		})
	}
}

func TestRepairWriterMissingLocks(t *testing.T) {
	for _, missing := range []struct {
		name  string
		locks []string
	}{
		{"owner", []string{".owner.lock"}},
		{"operation", []string{"run/operation.lock"}},
		{"both", []string{".owner.lock", "run/operation.lock"}},
		{"run", []string{"run"}},
	} {
		for _, row := range []struct {
			name    string
			prepare func(*testing.T, string)
			cause   RepairEntryCause
		}{
			{name: "clear"},
			{name: "fence", prepare: repairEntryFenced, cause: RepairCauseMaintenance},
			{name: "line", prepare: func(t *testing.T, root string) {
				removeWrite(t, root, repairOperationLog, []byte(repairUpdateOpener()))
			}, cause: RepairCauseMaintenance},
		} {
			t.Run(missing.name+"/"+row.name, func(t *testing.T) {
				root, entry := repairWriterFixture(t)
				repairEntryGone(t, root, missing.locks...)
				if row.prepare != nil {
					row.prepare(t, root)
				}
				repairWriterRun(t, root, entry, row.cause)
				repairEntryAbsent(t, root, missing.locks...)
			})
		}
	}
}

func TestRepairWriterBusy(t *testing.T) {
	for _, row := range []struct{ name, lock string }{
		{"record", removeMarker},
		{"owner", ".owner.lock"},
		{"operation", "run/operation.lock"},
		{"handoff", "payload/.handoff.lock"},
		{"trust", "trust/.trust-state.lock"},
		{"channel", "channel/.channel-receipt.lock"},
		{"host", ".service-host.lock"},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, entry := repairWriterFixture(t)
			removeHeld(t, filepath.Join(root, filepath.Dir(row.lock)), filepath.Base(row.lock))
			repairWriterRun(t, root, entry, RepairCauseBusy)
		})
	}
}

func TestRepairWriterUnsafeLocks(t *testing.T) {
	for _, name := range []string{".owner.lock", "run/operation.lock"} {
		t.Run(name, func(t *testing.T) {
			root, entry := repairWriterFixture(t)
			removeMust(t, os.Chmod(filepath.Join(root, name), 0o644))
			repairWriterRun(t, root, entry, RepairCauseUnreadable)
		})
	}
}

// repairBindingText is the record that names the activated generation, with the
// given revision of its own.
func repairBindingText(t *testing.T, root string, revision int) string {
	t.Helper()
	var journal struct {
		Generations map[string]struct {
			State    string      `json:"state"`
			Revision json.Number `json:"activation_revision"`
		} `json:"generations"`
	}
	removeMust(t, json.Unmarshal(fixtureBytes(t, filepath.Join(root, "payload/handoff.json")), &journal))
	for name, row := range journal.Generations {
		if row.State == "activated" {
			return fmt.Sprintf(`{"version":1,"generation":"%s","activation_revision":%s,"record_revision":%d}`, name, row.Revision, revision)
		}
	}
	t.Fatal("the fixture has no activated generation")
	return ""
}

func TestRepairWriterRemainingLock(t *testing.T) {
	for _, row := range []struct{ name, missing, remaining string }{
		{"owner", "run/operation.lock", ".owner.lock"},
		{"operation", ".owner.lock", "run/operation.lock"},
	} {
		t.Run(row.name+"/busy", func(t *testing.T) {
			root, entry := repairWriterFixture(t)
			repairEntryGone(t, root, row.missing)
			removeHeld(t, filepath.Join(root, filepath.Dir(row.remaining)), filepath.Base(row.remaining))
			repairWriterRun(t, root, entry, RepairCauseBusy)
		})
		t.Run(row.name+"/unsafe", func(t *testing.T) {
			root, entry := repairWriterFixture(t)
			repairEntryGone(t, root, row.missing)
			removeMust(t, os.Chmod(filepath.Join(root, row.remaining), 0o644))
			repairWriterRun(t, root, entry, RepairCauseUnreadable)
		})
		t.Run(row.name+"/unsafe_special_mode", func(t *testing.T) {
			root, entry := repairWriterFixture(t)
			repairEntryGone(t, root, row.missing)
			removeHeld(t, filepath.Join(root, filepath.Dir(row.remaining)), filepath.Base(row.remaining))
			removeMust(t, os.Chmod(filepath.Join(root, row.remaining), 0o600|os.ModeSticky))
			repairWriterRun(t, root, entry, RepairCauseUnreadable)
		})
		for _, change := range []struct {
			name  string
			apply func(*testing.T, string)
		}{
			{"missing_appears", func(t *testing.T, root string) { removeWrite(t, root, row.missing, nil) }},
			{"unsafe_late_mode", func(t *testing.T, root string) {
				removeMust(t, os.Chmod(filepath.Join(root, row.remaining), 0o600|os.ModeSticky))
			}},
		} {
			t.Run(row.name+"/"+change.name, func(t *testing.T) {
				root, _ := repairWriterFixture(t)
				repairEntryGone(t, root, row.missing)
				var before map[string]removeEntry
				got := repair(t.Context(), root, func() {
					change.apply(t, root)
					before = removeSnapshot(t, root)
				})
				if got.Entry.Cause != RepairCauseUnreadable || !maps.Equal(before, removeSnapshot(t, root)) {
					t.Fatal("an operation hold that changed after admission allowed an entry write")
				}
			})
		}
	}
}

func repairBindingIs(t *testing.T, root, want string) {
	t.Helper()
	info, err := os.Lstat(filepath.Join(root, repairBinding))
	removeMust(t, err)
	if raw := string(fixtureBytes(t, filepath.Join(root, repairBinding))); raw != want || info.Mode() != 0o600 {
		t.Fatalf("the record is %q with the mode %v, want %q", raw, info.Mode(), want)
	}
}

func TestRepairWriterBeforeSession(t *testing.T) {
	root, _ := repairWriterFixture(t)
	removeWrite(t, root, repairOperationLog, []byte(repairUpdateOpener()))
	before := removeSnapshot(t, root)
	entered := false
	got := repair(t.Context(), root, func() { entered = true })
	if entered || got.Entry.Cause != RepairCauseMaintenance || !maps.Equal(before, removeSnapshot(t, root)) {
		t.Fatal("an open update passed the admission before the writer session")
	}
}

func TestRepairUnmarkedRemovalOpenUpdate(t *testing.T) {
	root, _ := repairWriterFixture(t)
	repairEntryGone(t, root, removeDescriptor)
	removeWrite(t, root, repairOperationLog, []byte(repairUpdateOpener()))
	repairEntryRun(t.Context(), t, root, RepairResult{Reason: RepairNone, Entry: RepairEntry{Cause: RepairCauseMaintenance}})
	repairEntryAbsent(t, root, repairEntryName, repairEntryTemporary)
}

func TestRepairWriterRechecksEntry(t *testing.T) {
	for _, row := range []struct {
		name, remove string
		cause        RepairEntryCause
	}{
		{"manifest", "manifest.json", RepairCauseNone},
		{"mark", "pg/PG_VERSION", RepairCauseIncomplete},
		{"unreadable", "pg", RepairCauseUnreadable},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, _ := repairWriterFixture(t)
			var before map[string]removeEntry
			got := repair(t.Context(), root, func() {
				repairEntryGone(t, root, row.remove)
				if row.name == "unreadable" {
					removeWrite(t, root, "pg", nil)
				}
				before = removeSnapshot(t, root)
			})
			if before == nil {
				t.Fatal("the first look did not admit entry repair")
			}
			repairEntryAbsent(t, root, repairEntryName, repairEntryTemporary)
			if want := (RepairEntry{Cause: row.cause}); got.Entry != want || got.EndedAtEntry || got.MayHaveChanged {
				t.Fatalf("the held look gave %+v, want entry %+v and no effect", got, want)
			}
			if !maps.Equal(before, removeSnapshot(t, root)) {
				t.Fatal("the held look changed the installation")
			}
		})
	}
}

func TestRepairWriterSessionRefusal(t *testing.T) {
	for _, row := range []struct {
		name        string
		change      func(*testing.T, string)
		cause       RepairEntryCause
		reason      RepairReason
		faultWrites bool
	}{
		{"line", func(t *testing.T, root string) {
			removeWrite(t, root, repairOperationLog, []byte(repairUpdateOpener()))
		}, RepairCauseMaintenance, RepairOperationOpen, false},
		{"fence", repairEntryFenced, RepairCauseMaintenance, RepairMaintenance, false},
		{"lost_owner", func(t *testing.T, root string) {
			repairEntryGone(t, root, ".owner.lock")
			removeWrite(t, root, ".owner.lock", nil)
		}, RepairCauseUnreadable, RepairRepaired, true},
		{"lost_operation", func(t *testing.T, root string) {
			repairEntryGone(t, root, "run/operation.lock")
			removeWrite(t, root, "run/operation.lock", nil)
		}, RepairCauseUnreadable, RepairRepaired, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, _ := repairWriterFixture(t)
			fault := repairFault(t, root, "running", true)
			var before map[string]removeEntry
			got := repair(t.Context(), root, func() {
				if before != nil {
					t.Fatal("the command reached the seam twice")
				}
				for _, name := range []string{removeMarker, ".owner.lock", "run/operation.lock"} {
					guard, err := lockfile.AcquireExisting(t.Context(), filepath.Join(root, filepath.Dir(name)), filepath.Base(name))
					if guard != nil {
						removeMust(t, guard.Close())
					}
					if !errors.Is(err, lockfile.ErrBusy) {
						t.Fatalf("the command reached the session without its hold on %s", name)
					}
				}
				row.change(t, root)
				before = removeSnapshot(t, root)
			})
			if before == nil {
				t.Fatal("the command did not reach the seam before the writer session")
			}
			want := RepairResult{
				Reason: row.reason, DesiredState: "running", Marked: true, Unfinished: row.reason == RepairOperationOpen,
				InstallationID: removeID, Registration: RepairUnregistered, Entry: RepairEntry{Cause: row.cause},
				MayHaveChanged: row.faultWrites, StepsTaken: row.faultWrites,
			}
			if got != want {
				t.Fatalf("the late refusal gave %+v, want %+v", got, want)
			}
			after := removeSnapshot(t, root)
			if row.faultWrites {
				repairCleared(t, root, fault)
				for _, name := range repairEntryRecords {
					delete(before, filepath.Join(root, name))
					delete(after, filepath.Join(root, name))
				}
			}
			if !maps.Equal(before, after) {
				t.Fatal("the late refusal wrote outside the fault repair")
			}
		})
	}
}

// repairEntryContext ends for the command at the first look at it that finds
// what the row waits for, and stays ended.
type repairEntryContext struct {
	context.Context
	found func() bool
	ended bool
}

func (c *repairEntryContext) Err() error {
	if c.ended = c.ended || c.found(); c.ended {
		return context.Canceled
	}
	return nil
}

func TestRepairEntry(t *testing.T) {
	right := RepairEntry{State: RepairEntryRight}
	written := RepairEntry{State: RepairEntryWritten}
	undescribed := RepairEntry{State: RepairEntryWritten, NoDescriptor: true}
	blocked := RepairEntry{Cause: RepairCauseBlocked, Leaf: repairEntryName}
	cancelledEntry := RepairEntry{Cancelled: true}
	cause := func(cause RepairEntryCause) RepairEntry { return RepairEntry{Cause: cause} }
	// The answers of the fault repair for the fixture, stopped and healthy or
	// asked to run and faulted, beside what is known of the entry.
	healthy := func(reason RepairReason, entry RepairEntry) RepairResult {
		return RepairResult{Reason: reason, DesiredState: "stopped", MayHaveChanged: entry.State == RepairEntryWritten, Entry: entry}
	}
	faulted := func(reason RepairReason, entry RepairEntry) RepairResult {
		repaired := reason == RepairRepaired
		return RepairResult{Reason: reason, DesiredState: "running", Marked: true, MayHaveChanged: repaired, StepsTaken: repaired, Entry: entry}
	}
	// settled is the answer after a repair that cleared the fixture's fault.
	settled := func(reason RepairReason, entry RepairEntry) RepairResult {
		result := healthy(reason, entry)
		result.DesiredState = "running"
		return result
	}
	cancelled := func(t *testing.T) context.Context {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		return ctx
	}

	for _, row := range []struct {
		name               string
		entryCurrent, busy bool
	}{
		{"previous_entry_and_binding", false, false},
		{"previous_binding", true, false},
		{"previous_entry_and_binding_busy", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _ := serviceFixture(t)
			prior, activateNext := removeStageWithSuccessor(t, r.Root, nil)
			removeMust(t, serviceDefaults().prepare(t.Context(), r.Root, r.InstallationID))
			binding := nativeHandoverBinding(t, r.Root)
			next := activateNext()
			priorText, err := filepath.Rel(r.Root, prior.Host)
			removeMust(t, err)
			nextText, err := filepath.Rel(r.Root, next.Host)
			removeMust(t, err)
			requireNativeHandoverProjection(t, r.Root, priorText, binding)
			if row.entryCurrent {
				setNativeHandoverEntry(t, filepath.Join(r.Root, repairEntryName), nextText)
			}
			if row.busy {
				removeHeld(t, r.Root, ".service-host.lock")
				repairEntryRun(t.Context(), t, r.Root, healthy(RepairNone, cause(RepairCauseBusy)))
				requireNativeHandoverProjection(t, r.Root, priorText, binding)
				return
			}
			got := Repair(t.Context(), r.Root)
			pair := serviceActiveRecord(t, r.Root)
			if got.Reason != RepairNone || !got.MayHaveChanged || got.Entry.Binding != RepairBindingWritten {
				t.Fatalf("stopped repair did not restore the activated binding: %+v", got)
			}
			pair.Revision = binding.Revision + 1
			requireNativeHandoverProjection(t, r.Root, nextText, pair)
			repairEntryRun(t.Context(), t, r.Root, healthy(RepairNone, right))
		})
	}

	t.Run("E1", func(t *testing.T) {
		root, text := repairEntryCell(t)
		before, err := os.Lstat(filepath.Join(root, repairEntryName))
		removeMust(t, err)
		repairEntryRun(t.Context(), t, root, healthy(RepairNone, right))
		after, err := os.Lstat(filepath.Join(root, repairEntryName))
		if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
			t.Fatal("a right entry was written again")
		}
		repairEntryIs(t, root, text)
	})
	t.Run("E2", func(t *testing.T) {
		root, text := repairEntryCell(t)
		repairEntryGone(t, root, repairEntryName)
		repairEntryRun(t.Context(), t, root, healthy(RepairNone, written), repairEntryName)
		repairEntryIs(t, root, text)
		repairEntryRun(t.Context(), t, root, healthy(RepairNone, right))
	})
	t.Run("E3", func(t *testing.T) {
		root, text := repairEntryCell(t)
		repairEntryGone(t, root, repairEntryName)
		removeMust(t, os.Symlink("payload/stable-9-0000000000000009/service_host/"+repairEntryName, filepath.Join(root, repairEntryName)))
		repairEntryRun(t.Context(), t, root, healthy(RepairNone, written), repairEntryName)
		repairEntryIs(t, root, text)
	})
	t.Run("E4", func(t *testing.T) {
		root, text := repairEntryCell(t)
		before := repairFault(t, root, "running", true)
		repairEntryGone(t, root, repairEntryName)
		repairEntryRun(t.Context(), t, root, faulted(RepairRepaired, written), append(repairEntryRecords, repairEntryName)...)
		repairCleared(t, root, before)
		repairEntryIs(t, root, text)
	})
	// A step that wrote the entry is told beside a refusal of the fault repair.
	t.Run("E4/refused", func(t *testing.T) {
		root, text := repairEntryCell(t)
		d := repairFault(t, root, "running", true)
		d.DesiredState, d.Revision = "stopped", d.Revision+1
		removeJSON(t, root, repairEntryTransition, d)
		repairEntryGone(t, root, repairEntryName)
		want := faulted(RepairRecordWritePending, written)
		want.MayHaveChanged = true
		repairEntryRun(t.Context(), t, root, want, repairEntryName)
		repairEntryIs(t, root, text)
	})
	t.Run("E5", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		repairEntryGone(t, root, repairEntryName)
		removeWrite(t, root, repairEntryName, []byte("foreign"))
		repairEntryRun(t.Context(), t, root, healthy(RepairEntryBlocked, blocked))
	})
	t.Run("E6", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		before := repairFault(t, root, "running", true)
		repairEntryGone(t, root, repairEntryName)
		removeWrite(t, root, repairEntryName, []byte("foreign"))
		repairEntryRun(t.Context(), t, root, faulted(RepairRepaired, blocked), repairEntryRecords...)
		repairCleared(t, root, before)
		repairEntryRun(t.Context(), t, root, settled(RepairEntryBlocked, blocked))
	})
	t.Run("E7", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		removeWrite(t, root, repairEntryTemporary, []byte("foreign"))
		repairEntryRun(t.Context(), t, root, healthy(RepairNone, right))
		repairEntryGone(t, root, repairEntryName)
		repairEntryRun(t.Context(), t, root, healthy(RepairEntryBlocked, RepairEntry{Cause: RepairCauseBlocked, Leaf: repairEntryTemporary}))
	})
	// A finished write is told as none; the next run gives the new reason.
	for _, row := range []struct {
		name    string
		prepare func(*testing.T, string)
		entry   RepairEntry
		next    RepairReason
	}{
		{"blocked", func(t *testing.T, root string) {
			repairEntryGone(t, root, repairEntryName)
			removeWrite(t, root, repairEntryName, []byte("foreign"))
		}, blocked, RepairEntryBlocked},
		{"outdated", repairEntryOutdated, cause(RepairCauseReinstall), RepairReinstallRequired},
	} {
		t.Run("E8/"+row.name, func(t *testing.T) {
			root, _ := repairEntryCell(t)
			removeJSON(t, root, repairEntryTransition, serviceDescriptor(t, root))
			row.prepare(t, root)
			want := healthy(RepairNone, row.entry)
			want.MayHaveChanged, want.RecordWriteFinished = true, true
			repairEntryRun(t.Context(), t, root, want, repairEntryTransition)
			repairEntryAbsent(t, root, repairEntryTransition)
			repairEntryRun(t.Context(), t, root, healthy(row.next, row.entry))
		})
	}
	t.Run("E9", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		repairEntryGone(t, root, repairEntryName)
		removeHeld(t, root, ".service-host.lock")
		repairEntryRun(t.Context(), t, root, healthy(RepairNone, cause(RepairCauseBusy)))
	})
	t.Run("E10", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		repairFault(t, root, "running", true)
		repairEntryGone(t, root, repairEntryName)
		repairControl(t, root, http.StatusOK)
		removeHeld(t, root, ".service-host.lock")
		repairEntryRun(t.Context(), t, root, faulted(RepairHostRunning, cause(RepairCauseBusy)))
	})
	t.Run("E11", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		repairEntryGone(t, root, repairEntryName)
		repairEntryActivating(t, root)
		repairEntryRun(t.Context(), t, root, healthy(RepairNone, cause(RepairCauseNothing)))
		repairFault(t, root, "running", true)
		repairEntryRun(t.Context(), t, root, faulted(RepairRepaired, cause(RepairCauseNothing)), repairEntryRecords...)
	})
	for name, fence := range map[string]func(*testing.T, string){
		"E12": repairEntryFenced,
		"E13": func(t *testing.T, root string) { removeWrite(t, root, repairEntryFence, []byte("{")) },
	} {
		t.Run(name, func(t *testing.T) {
			root, _ := repairEntryCell(t)
			repairEntryGone(t, root, repairEntryName)
			fence(t, root)
			repairEntryRun(t.Context(), t, root, healthy(RepairNone, cause(RepairCauseMaintenance)))
			repairFault(t, root, "running", true)
			repairEntryRun(t.Context(), t, root, faulted(RepairMaintenance, cause(RepairCauseMaintenance)))
		})
	}
	t.Run("E13b", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		repairEntryGone(t, root, repairEntryName)
		removeMust(t, os.Chmod(filepath.Join(root, "journal"), 0o755))
		repairEntryAbsent(t, root, repairEntryFence)
		repairEntryRun(t.Context(), t, root, healthy(RepairNone, cause(RepairCauseUnreadable)))
	})
	t.Run("E14/descriptor", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		repairEntryGone(t, root, repairEntryName)
		d := serviceDescriptor(t, root)
		d.DesiredState = "maintenance"
		removeJSON(t, root, removeDescriptor, d)
		want := RepairResult{Reason: RepairNone, Entry: cause(RepairCauseMaintenance)}
		repairEntryRun(t.Context(), t, root, want)
		d.Faulted = true
		removeJSON(t, root, removeDescriptor, d)
		want.Reason, want.Marked = RepairMaintenance, true
		repairEntryRun(t.Context(), t, root, want)
	})
	t.Run("E14/transition", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		repairEntryGone(t, root, repairEntryName)
		d := serviceDescriptor(t, root)
		d.DesiredState, d.Revision = "maintenance", d.Revision+1
		removeJSON(t, root, repairEntryTransition, d)
		repairEntryRun(t.Context(), t, root, healthy(RepairMaintenance, cause(RepairCauseMaintenance)))
	})
	for name, row := range map[string]struct{ file, desired string }{
		"service": {removeDescriptor, ""}, "transition": {repairEntryTransition, "stopped"}, "supervisor": {"service/supervisor.json", "stopped"},
	} {
		t.Run("E15/"+name, func(t *testing.T) {
			root, _ := repairEntryCell(t)
			repairEntryGone(t, root, repairEntryName)
			removeWrite(t, root, row.file, []byte("{"))
			repairEntryRun(t.Context(), t, root, RepairResult{Reason: RepairStateUnreadable, Record: name, DesiredState: row.desired, Entry: cause(RepairCauseUnreadable)})
		})
	}

	// An installation whose entry this build cannot judge. The fault repair
	// needs the installed programs only for a program that still runs.
	reinstall := cause(RepairCauseReinstall)
	for _, row := range []struct {
		name    string
		prepare func(*testing.T, string)
	}{{"E16", repairEntryOutdated}, {"E19/no_fault", repairEntryRegressed}, {"E20/no_fault", repairEntrySuperseded}} {
		t.Run(row.name, func(t *testing.T) {
			root, _ := repairEntryCell(t)
			repairEntryGone(t, root, repairEntryName)
			row.prepare(t, root)
			repairEntryRun(t.Context(), t, root, healthy(RepairReinstallRequired, reinstall))
		})
	}
	t.Run("E17", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		before := repairFault(t, root, "running", true)
		repairEntryOutdated(t, root)
		repairEntryRun(t.Context(), t, root, faulted(RepairRepaired, reinstall), repairEntryRecords...)
		repairCleared(t, root, before)
		repairEntryRun(t.Context(), t, root, settled(RepairReinstallRequired, reinstall))
	})
	for _, row := range []struct {
		name    string
		prepare func(*testing.T, string)
	}{{"E18", repairEntryOutdated}, {"E19/live", repairEntryRegressed}} {
		t.Run(row.name, func(t *testing.T) {
			root, _ := repairEntryCell(t)
			repairFault(t, root, "running", true)
			alive := repairEntryLive(t, root)
			row.prepare(t, root)
			repairEntryRun(t.Context(), t, root, faulted(RepairBinariesUnavailable, reinstall))
			if !alive() {
				t.Fatal("the recorded program was stopped without verified programs")
			}
		})
		t.Run(row.name+"/no_binding", func(t *testing.T) {
			root, _ := repairEntryCell(t)
			repairFault(t, root, "running", true)
			alive := repairEntryLive(t, root)
			repairEntryGone(t, root, repairBinding)
			row.prepare(t, root)
			repairEntryRun(t.Context(), t, root, faulted(RepairBinariesUnavailable, reinstall))
			if !alive() {
				t.Fatal("regressed or outdated cell lost its program without verified stop programs")
			}
		})
	}
	t.Run("E20/live", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		before := repairFault(t, root, "running", true)
		alive := repairEntryLive(t, root)
		repairEntrySuperseded(t, root)
		repairEntryRun(t.Context(), t, root, faulted(RepairRepaired, reinstall), append(repairEntryRecords, "run/server.json")...)
		repairCleared(t, root, before)
		if alive() {
			t.Fatal("the recorded program survived the repair")
		}
		repairEntryRun(t.Context(), t, root, settled(RepairReinstallRequired, reinstall))
	})
	t.Run("E20/live_no_binding", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		repairFault(t, root, "running", true)
		alive := repairEntryLive(t, root)
		repairEntryGone(t, root, repairBinding)
		repairEntrySuperseded(t, root)
		repairEntryRun(t.Context(), t, root, faulted(RepairBinariesUnavailable, reinstall))
		if !alive() {
			t.Fatal("repair selected the activated generation without a binding")
		}
	})

	// Roots that an installation or a removal left unfinished.
	t.Run("E21/record_only", func(t *testing.T) {
		parent, err := filepath.EvalSymlinks(t.TempDir())
		removeMust(t, err)
		root := filepath.Join(parent, "c")
		t.Setenv("WITSELF_RUNTIME", "local")
		removeMust(t, trust.CreateInstallation(t.Context(), root, removeID))
		repairEntryRun(t.Context(), t, root, RepairResult{Reason: RepairNone})
	})
	t.Run("E21/no_manifest", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		repairEntryGone(t, root, repairEntryName, "manifest.json")
		repairEntryRun(t.Context(), t, root, healthy(RepairNone, RepairEntry{}))
		repairEntryFenced(t, root)
		repairEntryRun(t.Context(), t, root, healthy(RepairNone, cause(RepairCauseMaintenance)))
	})
	t.Run("E22/removal", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		repairEntryGone(t, root, repairEntryName, "service", "pg")
		repairEntryRun(t.Context(), t, root, RepairResult{Reason: RepairNone, Entry: cause(RepairCauseIncomplete)})
		repairEntryAbsent(t, root, repairEntryName)
	})
	t.Run("E22/mark", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		removeWrite(t, root, "pg/base/1/1", []byte("data"))
		repairEntryGone(t, root, repairEntryName, "service", "pg/PG_VERSION")
		repairEntryRun(t.Context(), t, root, RepairResult{Reason: RepairNone, Entry: cause(RepairCauseIncomplete)})
		repairEntryAbsent(t, root, repairEntryName)
	})
	t.Run("E22/installation", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		repairEntryGone(t, root, "service", "pg")
		removeOpenOperation(t, root, "install")
		repairEntryEdit(t, root, "manifest.json", func(m map[string]any) { m["installed"] = false })
		repairEntryRun(t.Context(), t, root, RepairResult{Reason: RepairNone, Entry: cause(RepairCauseIncomplete)})
	})
	for _, row := range []struct {
		name string
		gone []string
		want RepairResult
	}{
		{name: "E23", gone: []string{repairEntryName}, want: healthy(RepairNone, written)},
		{name: "E24/removal", gone: []string{repairEntryName, removeDescriptor}, want: RepairResult{Reason: RepairNone, MayHaveChanged: true, Entry: undescribed}},
		{name: "E24/never_started", gone: []string{repairEntryName, "service"}, want: RepairResult{Reason: RepairNone, MayHaveChanged: true, Entry: undescribed}},
		{name: "E25", want: RepairResult{Reason: RepairNone, MayHaveChanged: true, Entry: undescribed}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var root, text string
			if row.name == "E25" {
				root, text = repairEntryMissingBase(t)
			} else {
				root, text = repairEntryCell(t)
				removeWrite(t, root, "pg/PG_VERSION", []byte("16\n"))
				removeWrite(t, root, "pg/base/1/1", []byte("data"))
				repairEntryGone(t, root, row.gone...)
			}
			repairEntryRun(t.Context(), t, root, row.want, repairEntryName)
			repairEntryIs(t, root, text)
			// The next run finds the entry right and says nothing more.
			next := row.want
			next.MayHaveChanged, next.Entry = false, right
			repairEntryRun(t.Context(), t, root, next)
		})
	}
	// Another error than absence cannot be produced at the command, because its
	// earlier steps need the same folder. So this row asks the looks themselves,
	// below a file in place of the folder.
	t.Run("E26", func(t *testing.T) {
		dir := t.TempDir()
		removeWrite(t, dir, "file", nil)
		file := filepath.Join(dir, "file")
		if republish, got := repairEntryLooks(file); republish || got != RepairCauseUnreadable {
			t.Fatalf("a failed look gives %v and %q", republish, got)
		}
		for name, absent := range map[string]RepairEntryCause{"manifest.json": RepairCauseNone, "pg/PG_VERSION": RepairCauseIncomplete} {
			if there, got := repairEntryLook(file, name, absent); there || got != RepairCauseUnreadable {
				t.Fatalf("a failed look at %s gives %v and %q", name, there, got)
			}
			if there, got := repairEntryLook(dir, name, absent); there || got != absent {
				t.Fatalf("an absent %s gives %v and %q", name, there, got)
			}
		}
		if repairEntryUndescribed(file) {
			t.Fatal("a failed look at the service record proves that there is none")
		}
		if !repairEntryUndescribed(t.TempDir()) {
			t.Fatal("an absent service record is not seen")
		}
	})

	// A cancelled command.
	t.Run("E27", func(t *testing.T) {
		root, text := repairEntryCell(t)
		repairEntryGone(t, root, repairEntryName)
		repairEntryRun(cancelled(t), t, root, healthy(RepairNone, cancelledEntry))
		repairEntryRun(t.Context(), t, root, healthy(RepairNone, written), repairEntryName)
		repairEntryIs(t, root, text)
	})
	for _, row := range []struct {
		name  string
		block bool
		want  RepairResult
	}{{"right", false, healthy(RepairNone, right)}, {"blocked", true, healthy(RepairEntryBlocked, blocked)}} {
		t.Run("E28/"+row.name, func(t *testing.T) {
			root, _ := repairEntryCell(t)
			if row.block {
				repairEntryGone(t, root, repairEntryName)
				removeWrite(t, root, repairEntryName, []byte("foreign"))
			}
			// The first look at the context after the session of the republication
			// has let go of the host lock is the command's own.
			held := false
			ctx := &repairEntryContext{Context: t.Context(), found: func() bool {
				guard, err := lockfile.AcquireExisting(t.Context(), root, ".service-host.lock")
				if errors.Is(err, lockfile.ErrBusy) {
					held = true
					return false
				}
				removeMust(t, err)
				removeMust(t, guard.Close())
				return held
			}}
			repairEntryRun(ctx, t, root, row.want)
			if !ctx.ended {
				t.Fatal("the command did not look at the context after the republication")
			}
		})
	}
	// ended is the answer of a command that is cancelled while it writes the
	// entry. It carries what every other answer carries.
	ended := func(entry RepairEntry) RepairResult {
		return RepairResult{Reason: RepairNotStopped, MayHaveChanged: true, Entry: entry, EndedAtEntry: true}
	}
	recorded := func(result RepairResult) RepairResult {
		result.Registration, result.Unit = RepairRegistered, removeUnit
		return result
	}
	for _, row := range []struct {
		name       string
		prepare    func(*testing.T, string)
		want, next RepairResult
		changed    []string // by the next run
	}{
		{"a", func(*testing.T, string) {}, ended(written), healthy(RepairNone, right), nil},
		{"b", func(t *testing.T, root string) { repairFault(t, root, "running", true) }, ended(written), faulted(RepairRepaired, right), repairEntryRecords},
		{"c", func(t *testing.T, root string) { repairEntryGone(t, root, removeDescriptor) }, ended(undescribed), RepairResult{Reason: RepairNone, Entry: right}, nil},
		{"d", repairRecorded, recorded(ended(written)), recorded(healthy(RepairNone, right)), nil},
	} {
		t.Run("E29/"+row.name, func(t *testing.T) {
			root, text := repairEntryCell(t)
			row.prepare(t, root)
			repairEntryGone(t, root, repairEntryName)
			ctx := &repairEntryContext{Context: t.Context(), found: func() bool {
				_, err := os.Lstat(filepath.Join(root, repairEntryName))
				return err == nil
			}}
			repairEntryRun(ctx, t, root, row.want, repairEntryName)
			repairEntryIs(t, root, text)
			repairEntryAbsent(t, root, repairEntryTemporary)
			repairEntryRun(t.Context(), t, root, row.next, row.changed...)
		})
	}

	for name, damage := range map[string]func(*testing.T, string){
		"lock":  func(t *testing.T, root string) { repairEntryGone(t, root, "trust/.trust-state.lock") },
		"state": func(t *testing.T, root string) { removeWrite(t, root, "trust/trust-state.json", []byte("{")) },
	} {
		t.Run("E33/"+name, func(t *testing.T) {
			root, _ := repairEntryCell(t)
			repairEntryGone(t, root, repairEntryName)
			damage(t, root)
			for range 2 {
				repairEntryRun(t.Context(), t, root, healthy(RepairNone, cause(RepairCauseUnreadable)))
			}
		})
	}
	for _, row := range []struct {
		name    string
		prepare func(*testing.T, string)
		entry   RepairEntry
	}{
		{"fence", repairEntryFenced, cancelledEntry},
		{"no_pg", func(t *testing.T, root string) { repairEntryGone(t, root, "pg") }, cancelledEntry},
		{"no_mark", func(t *testing.T, root string) { repairEntryGone(t, root, "pg/PG_VERSION") }, cancelledEntry},
		{"no_manifest", func(t *testing.T, root string) { repairEntryGone(t, root, "manifest.json") }, RepairEntry{}},
	} {
		t.Run("E35/"+row.name, func(t *testing.T) {
			root, _ := repairEntryCell(t)
			repairEntryGone(t, root, repairEntryName)
			row.prepare(t, root)
			repairEntryRun(cancelled(t), t, root, healthy(RepairNone, row.entry))
			repairEntryAbsent(t, root, repairEntryName)
		})
	}

	// The record service/binding.json.
	const advanced = 5
	bound := RepairEntry{State: RepairEntryWritten, Binding: RepairBindingWritten}
	alone := bound
	alone.Alone = true
	inTheWay := RepairEntry{Cause: RepairCauseBlocked, Leaf: "binding.json"}
	// A prepared cell already has a cut descriptor and a right binding.
	t.Run("V1", func(t *testing.T) {
		root, text := repairEntryCell(t)
		d := serviceDescriptor(t, root)
		if d.Payload.Host != filepath.Join(root, repairEntryName) || d.Payload.Generation != d.InstallationID+"-1" {
			t.Fatal("this build's service record does not name the entry and placeholder")
		}
		repairBindingIs(t, root, repairBindingText(t, root, 1))
		repairEntryRun(t.Context(), t, root, healthy(RepairNone, right))
		repairEntryGone(t, root, repairEntryName)
		repairEntryRun(t.Context(), t, root, healthy(RepairNone, written), repairEntryName)
		repairEntryIs(t, root, text)
		repairBindingIs(t, root, repairBindingText(t, root, 1))
	})
	t.Run("V2", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		removeWrite(t, root, repairBinding, []byte(repairBindingStale))
		repairEntryRun(t.Context(), t, root, healthy(RepairNone, alone), repairBinding)
		repairBindingIs(t, root, repairBindingText(t, root, advanced))
		repairEntryRun(t.Context(), t, root, healthy(RepairNone, right))
	})
	t.Run("V3", func(t *testing.T) {
		root, text := repairEntryCell(t)
		repairEntryGone(t, root, repairEntryName)
		removeWrite(t, root, repairBinding, []byte(repairBindingStale))
		repairEntryRun(t.Context(), t, root, healthy(RepairNone, bound), repairEntryName, repairBinding)
		repairEntryIs(t, root, text)
		repairBindingIs(t, root, repairBindingText(t, root, advanced))
		repairEntryRun(t.Context(), t, root, healthy(RepairNone, right))
	})
	t.Run("V4", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		before := repairFault(t, root, "running", true)
		removeWrite(t, root, repairBinding, []byte(repairBindingStale))
		repairEntryRun(t.Context(), t, root, faulted(RepairRepaired, alone), append(repairEntryRecords, repairBinding)...)
		repairCleared(t, root, before)
		repairBindingIs(t, root, repairBindingText(t, root, advanced))
	})
	t.Run("V5", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		repairEntryGone(t, root, repairBinding)
		for _, damaged := range []string{"", "{"} {
			if damaged != "" {
				removeWrite(t, root, repairBinding, []byte(damaged))
			}
			repairEntryRun(t.Context(), t, root, healthy(RepairNone, alone), repairBinding)
			repairBindingIs(t, root, repairBindingText(t, root, 1))
			repairEntryRun(t.Context(), t, root, healthy(RepairNone, right))
		}
	})
	t.Run("V6", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		serviceUseGenerationMember(t, root)
		removeWrite(t, root, repairBinding, []byte("{"))
		repairEntryRun(t.Context(), t, root, healthy(RepairNone, right))
	})
	for _, name := range []string{"right", "missing"} {
		foreign := func(t *testing.T) string {
			root, _ := repairEntryCell(t)
			removeWrite(t, root, "service/other.json", []byte(repairBindingText(t, root, advanced)))
			repairEntryGone(t, root, repairBinding)
			removeMust(t, os.Symlink("other.json", filepath.Join(root, repairBinding)))
			if name == "missing" {
				repairEntryGone(t, root, repairEntryName)
			}
			return root
		}
		t.Run("V7/"+name, func(t *testing.T) {
			root := foreign(t)
			repairEntryRun(t.Context(), t, root, healthy(RepairEntryBlocked, inTheWay))
		})
		t.Run("V8/"+name, func(t *testing.T) {
			root := foreign(t)
			before := repairFault(t, root, "running", true)
			repairEntryRun(t.Context(), t, root, faulted(RepairRepaired, inTheWay), repairEntryRecords...)
			repairCleared(t, root, before)
			repairEntryRun(t.Context(), t, root, settled(RepairEntryBlocked, inTheWay))
		})
	}
	for _, row := range []struct {
		name    string
		prepare func(*testing.T, string)
		want    RepairResult
	}{
		{"fence", repairEntryFenced, healthy(RepairNone, cause(RepairCauseMaintenance))},
		{"damaged_fence", func(t *testing.T, root string) { removeWrite(t, root, repairEntryFence, []byte("{")) }, healthy(RepairNone, cause(RepairCauseMaintenance))},
		{"descriptor", func(t *testing.T, root string) {
			d := serviceDescriptor(t, root)
			d.DesiredState = "maintenance"
			removeJSON(t, root, removeDescriptor, d)
		}, RepairResult{Reason: RepairNone, Entry: cause(RepairCauseMaintenance)}},
		{"transition", func(t *testing.T, root string) {
			d := serviceDescriptor(t, root)
			d.DesiredState, d.Revision = "maintenance", d.Revision+1
			removeJSON(t, root, repairEntryTransition, d)
		}, healthy(RepairMaintenance, cause(RepairCauseMaintenance))},
	} {
		t.Run("V9/"+row.name, func(t *testing.T) {
			root, _ := repairEntryCell(t)
			repairEntryGone(t, root, repairEntryName)
			removeWrite(t, root, repairBinding, []byte(repairBindingStale))
			row.prepare(t, root)
			repairEntryRun(t.Context(), t, root, row.want)
		})
	}
	t.Run("V10", func(t *testing.T) {
		root, text := repairEntryCell(t)
		removeWrite(t, root, repairBinding, []byte(repairBindingStale))
		repairEntryGone(t, root, repairEntryName)
		ctx := &repairEntryContext{Context: t.Context(), found: func() bool {
			_, err := os.Lstat(filepath.Join(root, repairEntryName))
			return err == nil
		}}
		repairEntryRun(ctx, t, root, ended(written), repairEntryName)
		repairEntryIs(t, root, text)
		repairEntryRun(t.Context(), t, root, healthy(RepairNone, alone), repairBinding)
		repairBindingIs(t, root, repairBindingText(t, root, advanced))
	})
	t.Run("V11", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		repairEntryGone(t, root, repairEntryName, removeDescriptor)
		both := bound
		both.NoDescriptor = true
		for _, row := range []struct {
			entry   RepairEntry
			changed []string
		}{{both, []string{repairEntryName, repairBinding}}, {alone, []string{repairBinding}}} {
			removeWrite(t, root, repairBinding, []byte(repairBindingStale))
			repairEntryRun(t.Context(), t, root, RepairResult{Reason: RepairNone, MayHaveChanged: true, Entry: row.entry}, row.changed...)
			repairBindingIs(t, root, repairBindingText(t, root, advanced))
		}
	})
	t.Run("V12", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		removeWrite(t, root, repairBinding, []byte(repairBindingText(t, root, advanced)))
		repairEntryRun(t.Context(), t, root, healthy(RepairNone, right))
	})
	// The command is cancelled at its n-th look at the context. The first n that
	// says more than that it was cancelled is the look before the record's writing.
	t.Run("V14", func(t *testing.T) {
		root, _ := repairEntryCell(t)
		removeWrite(t, root, repairBinding, []byte(repairBindingStale))
		before := removeSnapshot(t, root)
		complete := func(entry RepairEntry) RepairResult {
			result := healthy(RepairNone, entry)
			result.InstallationID, result.Registration = removeID, RepairUnregistered
			return result
		}
		for n, found := 1, false; !found; n++ {
			if n > 200 {
				t.Fatal("no look at the context stands before the record's writing")
			}
			asked := 0
			got := Repair(&repairEntryContext{Context: t.Context(), found: func() bool { asked++; return asked == n }}, root)
			found = got != complete(cancelledEntry)
			if want := complete(RepairEntry{State: RepairEntryRight, Cancelled: true}); found && got != want {
				t.Fatalf("the first other answer, of a command cancelled at its look %d, is %+v, want %+v", n, got, want)
			}
			if !maps.Equal(before, removeSnapshot(t, root)) {
				t.Fatalf("the command cancelled at its look %d changed the installation", n)
			}
		}
		repairEntryRun(t.Context(), t, root, healthy(RepairNone, alone), repairBinding)
	})
}

func TestRepairBeforeFirstPreparation(t *testing.T) {
	for _, name := range []string{"lost_entry", "remove", "rem_reg", "register", "cut"} {
		t.Run(name, func(t *testing.T) {
			partial := name == "remove" || name == "rem_reg"
			var r RemoveRequest
			var payload localcell.ServicePayload
			if partial {
				root, text := repairEntryMissingBase(t)
				r = RemoveRequest{Root: root, InstallationID: removeID}
				payload = localcell.ServicePayload{Host: filepath.Join(root, text), Generation: serviceActiveRecord(t, root).Generation}
				old := removeAdapter
				removeAdapter = func() localcell.ServiceAdapter { return &removeManager{} }
				t.Cleanup(func() { removeAdapter = old })
			} else {
				r, _ = serviceFixture(t)
				payload = removeStage(t, r.Root)
			}
			removeLogin(t, r.Root)
			root := r.Root
			c := serviceDefaults()
			if name == "cut" {
				removeMust(t, c.prepare(t.Context(), root, r.InstallationID))
			}
			if !partial {
				repairEntryGone(t, root, repairEntryName)
			}
			before := serviceTree(t, root)
			var execs, plans, applies int
			c.exec = func(host string, argv, _ []string) error {
				execs++
				if host != filepath.Join(root, repairEntryName) || len(argv) != 1 || argv[0] != host {
					t.Fatal("foreground command did not execute the entry")
				}
				return syscall.ENOENT
			}
			c.manager = func() localcell.ServiceAdapter {
				return testServiceManager{
					inspect: func(localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
						owned := applies != 0
						return localcell.ServiceObservation{Available: true, Registered: owned, Owned: owned}, nil
					},
					plan: func(d localcell.ServiceDescriptor) (localcell.ServicePlan, error) {
						plans++
						return localcell.ServicePlan{Spec: d, RequiredPrivilege: "user", Observation: localcell.ServiceObservation{Available: true}}, nil
					},
					apply: func(localcell.ServicePlan) error { applies++; return nil },
				}
			}
			c.mainPID = func(context.Context, string) int { return 42 }
			c.peer = c.mainPID
			c.control = func(*localcell.Cell, context.Context, string) (localcell.ServiceStatus, error) {
				return localcell.ServiceStatus{State: "running", DesiredState: "running", Healthy: true, Generation: payload.Generation}, nil
			}
			status := c.status
			c.status = func(ctx context.Context, path string) (StatusResult, error) {
				if applies != 0 {
					return StatusResult{InstallationID: r.InstallationID, State: "running", Ready: true, Endpoint: "ready"}, nil
				}
				return status(ctx, path)
			}
			register := name == "register" || name == "rem_reg"
			got, err := c.run(t.Context(), root, register)
			kind, want, executions := ServiceDescriptorNone, ServiceConflict, 0
			if name == "cut" {
				kind, want, executions = ServiceDescriptorCut, ServiceExecFailed, 1
			}
			if err != want || !got.MayHaveChanged || got.DescriptorKind != kind || plans+applies != 0 || execs != executions {
				t.Fatalf("start without entry got %+v, %v", got, err)
			}
			if kind == ServiceDescriptorNone && !maps.Equal(before, serviceTree(t, root)) {
				t.Fatal("first refusal wrote a descriptor or binding over a missing entry")
			}
			repaired := RepairResult{Reason: RepairNone, MayHaveChanged: true,
				Entry: RepairEntry{State: RepairEntryWritten, NoDescriptor: kind == ServiceDescriptorNone}}
			if name == "cut" {
				repaired.DesiredState = "running"
			}
			repairEntryRun(t.Context(), t, root, repaired, repairEntryName)
			text, err := filepath.Rel(root, payload.Host)
			removeMust(t, err)
			repairEntryIs(t, root, text)
			if name == "remove" {
				removeGone(t, r, "account")
				return
			}
			_, err = c.run(t.Context(), root, name == "register")
			if name == "register" {
				if err != nil || plans != 1 || applies != 1 || execs != 0 {
					t.Fatal("registration did not proceed after repair")
				}
			} else if err != ServiceExecFailed || execs != executions+1 {
				t.Fatal("foreground execution did not proceed after repair")
			}
		})
	}
}

func TestRepairMarkedRemoval(t *testing.T) {
	for _, name := range []string{"start", "register"} {
		t.Run(name, func(t *testing.T) {
			root, entry := repairEntryCell(t)
			removeWrite(t, root, "pg/base/1/1", []byte("data"))
			repairEntryGone(t, root, repairEntryName, "service", "pg/PG_VERSION")

			c := serviceDefaults()
			c.exec = func(string, []string, []string) error {
				t.Fatal("the marked cell reached execution")
				return nil
			}
			prepare := c.prepare
			c.prepare = func(ctx context.Context, root, id string) error {
				t.Error("the marked cell reached preparation")
				return prepare(ctx, root, id)
			}
			c.manager = func() localcell.ServiceAdapter {
				return testServiceManager{
					inspect: func(localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
						t.Fatal("the marked cell reached manager inspection")
						return localcell.ServiceObservation{}, nil
					},
					plan: func(localcell.ServiceDescriptor) (localcell.ServicePlan, error) {
						t.Fatal("the marked cell reached manager planning")
						return localcell.ServicePlan{}, nil
					},
					apply: func(localcell.ServicePlan) error {
						t.Fatal("the marked cell reached manager application")
						return nil
					},
				}
			}
			refuses := func(phase string) {
				before := serviceTree(t, root)
				got, err := c.run(t.Context(), root, name == "register")
				if err != ServiceUnfinished {
					t.Fatalf("%s returned %v, want %v", phase, err, ServiceUnfinished)
				}
				if got.MayHaveChanged {
					t.Fatalf("%s reported a possible change", phase)
				}
				if !maps.Equal(before, serviceTree(t, root)) {
					t.Fatalf("%s changed the installation", phase)
				}
			}

			refuses("with the entry missing")
			repairEntryRun(t.Context(), t, root, RepairResult{Reason: RepairNone, Entry: RepairEntry{Cause: RepairCauseIncomplete}})
			repairEntryAbsent(t, root, repairEntryName)
			removeMust(t, os.Symlink(entry, filepath.Join(root, repairEntryName)))
			refuses("with the entry restored")
			if name == "start" {
				removeLogin(t, root)
				removeGone(t, RemoveRequest{Root: root, InstallationID: removeID}, "account")
			}
		})
	}
}
