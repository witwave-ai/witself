package localcell

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

func completeRemainderDisposal(t *testing.T, f disposalFixture) {
	t.Helper()
	f.ticket(t)
	updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
		if err := d.settleUpdateDisposal(update.NextSyncDisposal); err != nil {
			return err
		}
		return d.settleUpdateDisposal(update.NextCompleteDisposal)
	}))
}

func applyRemainder(t *testing.T, f disposalFixture, gone *updateAllGone) error {
	t.Helper()
	return f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
		return d.settleUpdateRemainder(gone)
	})
}

func requireRemainderComplete(t *testing.T, f disposalFixture) {
	t.Helper()
	updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
		if abort, disposal := d.readUpdateDisposal(); abort != update.NextExact || disposal != update.NextDisposalComplete {
			t.Fatalf("post-settlement disposal = %v/%v, want exact/complete", abort, disposal)
		}
		return nil
	}))
}

func writeRemainderFile(t *testing.T, path string, body []byte) {
	t.Helper()
	updateHoldCheck(t, os.WriteFile(path, body, 0o600))
}

func makeRemainderSocket(t *testing.T, path string) {
	t.Helper()
	dir, err := openUpdatePGDir(unix.AT_FDCWD, filepath.Dir(path))
	updateHoldCheck(t, err)
	defer func() { _ = dir.Close() }()
	address := fmt.Sprintf("/proc/self/fd/%d/%s", dir.Fd(), filepath.Base(path))
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: address, Net: "unix"})
	updateHoldCheck(t, err)
	listener.SetUnlinkOnClose(false)
	updateHoldCheck(t, listener.Close())
	updateHoldCheck(t, os.Chmod(path, 0o700))
}

func remainderNames(t *testing.T, f disposalFixture) map[string]fs.FileMode {
	t.Helper()
	root := filepath.Dir(f.copyDir)
	names := make(map[string]fs.FileMode)
	for _, leaf := range []string{updateProcessLogName, updatePGConfigDir} {
		err := filepath.WalkDir(filepath.Join(root, leaf), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			names[rel] = info.Mode()
			return nil
		})
		if !errors.Is(err, os.ErrNotExist) {
			updateHoldCheck(t, err)
		}
	}
	return names
}

func requireRemainderRefusal(t *testing.T, f disposalFixture, run func() error) {
	t.Helper()
	before := remainderNames(t, f)
	var effects []string
	noteRemainderEffects(t, func(site string) error {
		effects = append(effects, site)
		return nil
	})
	if err := run(); err == nil {
		t.Error("unexpected remainder settlement success")
	}
	if len(effects) != 0 || !maps.Equal(before, remainderNames(t, f)) {
		t.Fatalf("refused remainder changed its names or modes, effects %v", effects)
	}
}

func noteRemainderEffects(t *testing.T, hook func(string) error) {
	t.Helper()
	previous := afterUpdateDisposalEffect
	afterUpdateDisposalEffect = hook
	t.Cleanup(func() { afterUpdateDisposalEffect = previous })
}

func TestUpdateRemainderPreflightsEveryMember(t *testing.T) {
	for _, row := range []struct {
		name string
		edit func(*testing.T, string, string, string)
	}{
		{"unknown_profile_entry", func(t *testing.T, profile, _, _ string) {
			writeRemainderFile(t, filepath.Join(profile, "foreign"), nil)
		}},
		{"unknown_socket_entry", func(t *testing.T, _, socket, _ string) {
			writeRemainderFile(t, filepath.Join(socket, "foreign"), nil)
		}},
		{"nondecimal_pending", func(t *testing.T, profile, _, _ string) {
			writeRemainderFile(t, filepath.Join(profile, ".pending-a"), nil)
		}},
		{"profile_symlink", func(t *testing.T, profile, _, log string) {
			updateHoldCheck(t, os.Symlink(log, filepath.Join(profile, updatePGHBA)))
		}},
		{"profile_hard_link", func(t *testing.T, profile, _, _ string) {
			hba := filepath.Join(profile, updatePGHBA)
			writeRemainderFile(t, hba, nil)
			updateHoldCheck(t, os.Link(hba, filepath.Join(filepath.Dir(profile), "outside-profile")))
		}},
		{"profile_pipe", func(t *testing.T, profile, _, _ string) {
			updateHoldCheck(t, unix.Mkfifo(filepath.Join(profile, updatePGHBA), 0o600))
		}},
		{"profile_subdirectory", func(t *testing.T, profile, _, _ string) {
			updateHoldCheck(t, os.Mkdir(filepath.Join(profile, updatePGHBA), 0o700))
		}},
		{"profile_socket", func(t *testing.T, profile, _, _ string) {
			makeRemainderSocket(t, filepath.Join(profile, updatePGHBA))
		}},
		{"profile_file_mode", func(t *testing.T, profile, _, _ string) {
			path := filepath.Join(profile, updatePGHBA)
			writeRemainderFile(t, path, nil)
			updateHoldCheck(t, os.Chmod(path, 0o644))
		}},
		{"profile_directory_mode", func(t *testing.T, profile, _, _ string) {
			updateHoldCheck(t, os.Chmod(profile, 0o755))
		}},
		{"socket_directory_mode", func(t *testing.T, _, socket, _ string) {
			updateHoldCheck(t, os.Chmod(socket, 0o755))
		}},
		{"profile_bound", func(t *testing.T, profile, socket, _ string) {
			updateHoldCheck(t, os.Remove(socket))
			for i := range 65 {
				writeRemainderFile(t, filepath.Join(profile, ".pending-"+strconv.Itoa(i)), nil)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			completeRemainderDisposal(t, f)
			root := filepath.Dir(f.copyDir)
			profile := filepath.Join(root, updatePGConfigDir)
			socket := filepath.Join(profile, updatePGSocketDir)
			log := filepath.Join(root, updateProcessLogName)
			updateHoldCheck(t, os.MkdirAll(socket, 0o700))
			writeRemainderFile(t, log, []byte("private log"))
			row.edit(t, profile, socket, log)
			gone := f.gone(t)
			requireRemainderRefusal(t, f, func() error { return applyRemainder(t, f, gone) })
		})
	}
}

func TestUpdateRemainderLogBounds(t *testing.T) {
	for _, defect := range []string{"hard_link", "pipe", "mode", "size"} {
		t.Run(defect, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			completeRemainderDisposal(t, f)
			root := filepath.Dir(f.copyDir)
			log := filepath.Join(root, updateProcessLogName)
			if defect == "pipe" {
				updateHoldCheck(t, unix.Mkfifo(log, 0o600))
			} else {
				writeRemainderFile(t, log, []byte("private log"))
			}
			switch defect {
			case "hard_link":
				updateHoldCheck(t, os.Link(log, filepath.Join(root, "outside-log")))
			case "mode":
				updateHoldCheck(t, os.Chmod(log, 0o644))
			case "size":
				updateHoldCheck(t, os.Truncate(log, updateProcessLogLimit+1))
			}
			gone := f.gone(t)
			requireRemainderRefusal(t, f, func() error { return applyRemainder(t, f, gone) })
		})
	}
}

func TestUpdateRemainderOptionalMembers(t *testing.T) {
	for _, shape := range []string{"profile_only", "log_limit", "pending_only", "64_pending", "all_settings"} {
		t.Run(shape, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			completeRemainderDisposal(t, f)
			root := filepath.Dir(f.copyDir)
			profile := filepath.Join(root, updatePGConfigDir)
			log := filepath.Join(root, updateProcessLogName)
			if shape != "log_limit" {
				updateHoldCheck(t, os.Mkdir(profile, 0o700))
			}
			switch shape {
			case "log_limit":
				writeRemainderFile(t, log, nil)
				updateHoldCheck(t, os.Truncate(log, updateProcessLogLimit))
			case "pending_only":
				writeRemainderFile(t, filepath.Join(profile, ".pending-0"), nil)
			case "64_pending":
				for i := range 64 {
					writeRemainderFile(t, filepath.Join(profile, ".pending-"+strconv.Itoa(i)), nil)
				}
			case "all_settings":
				for _, name := range []string{updatePGMain, updatePGHBA, updatePGIdent, updatePGRecoveryHBA, ".pending-0"} {
					writeRemainderFile(t, filepath.Join(profile, name), []byte("arbitrary bytes"))
				}
				updateHoldCheck(t, os.Mkdir(filepath.Join(profile, updatePGSocketDir), 0o700))
				writeRemainderFile(t, log, []byte("private log"))
			}
			updateHoldCheck(t, applyRemainder(t, f, f.gone(t)))
			requireRemainderComplete(t, f)
		})
	}
}

func TestUpdateRemainderWholeCopy(t *testing.T) {
	f := newDisposalFixtureFromCopy(t, newUpdateCopyTestFixture(t, nil, updateCopyTestWorking))
	f.fill(t)
	const passwordPath = "run/postgres.password"
	_, err := os.Lstat(filepath.Join(f.copyDir, passwordPath))
	updateHoldCheck(t, err)
	raw, err := os.ReadFile(filepath.Join(f.copyDir, checkpointInventoryName))
	updateHoldCheck(t, err)
	var inventory checkpointInventory
	updateHoldCheck(t, json.Unmarshal(raw, &inventory))
	index := slices.IndexFunc(inventory.Entries, func(entry checkpointInventoryEntry) bool {
		return entry.Path == passwordPath
	})
	if index < 0 || inventory.Entries[index].Size == nil || inventory.Entries[index].SHA256 == "" {
		t.Fatal("the copy inventory lacks the bootstrap credential")
	}
	password := inventory.Entries[index]
	makeCompleteRemainder(t, f)
	read := backOutFixtureRead(t, f, 0, false)
	updateHoldCheck(t, f.store.decideUpdateAbort(t.Context(), f.key, read))
	updateHoldCheck(t, f.store.backOutUpdate(t.Context(), f.key, read))
	requireRemainderComplete(t, f)
	updateHoldCheck(t, filepath.WalkDir(filepath.Dir(f.copyDir), func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		info, err := entry.Info()
		if err != nil || info.Size() != *password.Size {
			return err
		}
		raw, err := os.ReadFile(path)
		if err == nil && update.Digest(raw) == password.SHA256 {
			t.Error("the operation retained a copy of the bootstrap credential")
		}
		return err
	}))
}

func TestUpdateRemainderRechecksNamesAtUnlink(t *testing.T) {
	f := newDisposalFixture(t, nil)
	completeRemainderDisposal(t, f)
	root := filepath.Dir(f.copyDir)
	profile := filepath.Join(root, updatePGConfigDir)
	foreign := filepath.Join(profile, "foreign")
	updateHoldCheck(t, os.Mkdir(profile, 0o700))
	writeRemainderFile(t, filepath.Join(root, updateProcessLogName), []byte("private log"))
	noteRemainderEffects(t, func(site string) error {
		if site == "log-sync" {
			writeRemainderFile(t, foreign, nil)
		}
		return nil
	})
	if err := applyRemainder(t, f, f.gone(t)); err == nil {
		t.Error("executor accepted a foreign member added after preflight")
	}
	_, err := os.Lstat(foreign)
	updateHoldCheck(t, err)
}

func TestUpdateRemainderRequiresThisAbortDeparture(t *testing.T) {
	for _, defect := range []string{"missing", "previous_hold", "commit_direction", "different_scope"} {
		t.Run(defect, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			completeRemainderDisposal(t, f)
			writeRemainderFile(t, filepath.Join(filepath.Dir(f.copyDir), updateProcessLogName), []byte("private log"))
			gone := f.gone(t)
			switch defect {
			case "missing":
				gone = nil
			case "previous_hold":
				f.renew(t)
			case "commit_direction":
				gone.reason = updateExitCommit
			case "different_scope":
				gone.scope.Candidate = "different-candidate"
			}
			requireRemainderRefusal(t, f, func() error { return applyRemainder(t, f, gone) })
		})
	}
}

func TestUpdateRemainderRequiresCompletedDisposal(t *testing.T) {
	for _, state := range []string{"before_ticket", "ticket", "synced_absence"} {
		t.Run(state, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			profile := filepath.Join(filepath.Dir(f.copyDir), updatePGConfigDir)
			updateHoldCheck(t, os.Mkdir(profile, 0o700))
			switch state {
			case "before_ticket":
				updateHoldCheck(t, f.apply(t, update.NextRecordAbort))
			case "ticket", "synced_absence":
				f.ticket(t)
			}
			gone := f.gone(t)
			if state == "synced_absence" {
				updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
					updateHoldCheck(t, d.settleUpdateDisposal(update.NextSyncDisposal))
					requireRemainderRefusal(t, f, func() error { return d.settleUpdateRemainder(gone) })
					return nil
				}))
				return
			}
			requireRemainderRefusal(t, f, func() error { return applyRemainder(t, f, gone) })
		})
	}
}

func TestUpdateRemainderRequiresProvedSource(t *testing.T) {
	f := newDisposalFixture(t, nil)
	completeRemainderDisposal(t, f)
	writeRemainderFile(t, filepath.Join(filepath.Dir(f.copyDir), updateProcessLogName), []byte("private log"))
	writeRemainderFile(t, f.store.cell.path("pg", "PG_VERSION"), []byte("15\n"))
	gone := f.gone(t)
	requireRemainderRefusal(t, f, func() error { return applyRemainder(t, f, gone) })
}

func TestUpdateRemainderChecksSourceBetweenRemovals(t *testing.T) {
	for _, defect := range []string{"started_source", "changed_fence"} {
		t.Run(defect, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			completeRemainderDisposal(t, f)
			root := filepath.Dir(f.copyDir)
			profile := filepath.Join(root, updatePGConfigDir)
			updateHoldCheck(t, os.Mkdir(profile, 0o700))
			hba := filepath.Join(profile, updatePGHBA)
			writeRemainderFile(t, hba, []byte("private profile"))
			remaining := []string{hba}
			if defect == "started_source" {
				socket := filepath.Join(profile, updatePGSocketDir)
				updateHoldCheck(t, os.Mkdir(socket, 0o700))
				node := filepath.Join(socket, updatePGSocketName)
				makeRemainderSocket(t, node)
				remaining = append(remaining, node)
			}
			log := filepath.Join(root, updateProcessLogName)
			writeRemainderFile(t, log, []byte("private log"))
			prep, _, err := f.store.readUpdatePreparationSet(t.Context(), root)
			updateHoldCheck(t, err)
			gone := f.gone(t)
			prep.Fence.Since = prep.Fence.Since.Add(time.Second)
			noteRemainderEffects(t, func(site string) error {
				if site == "log-unlink" {
					if defect == "started_source" {
						writeRemainderFile(t, f.store.cell.path("pg", "postmaster.pid"), []byte("started"))
					} else {
						return writeAtomic(f.store.cell.path("journal", "maintenance.json"), prep.Fence, nil)
					}
				}
				return nil
			})
			if err := applyRemainder(t, f, gone); err == nil {
				t.Error("executor crossed a changed source")
			}
			if _, err := os.Lstat(log); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("source mutation hook did not run after removing the log: %v", err)
			}
			for _, path := range remaining {
				_, err := os.Lstat(path)
				updateHoldCheck(t, err)
			}
		})
	}
}

func TestUpdateRemainderSocketLock(t *testing.T) {
	testUpdateRemainderSocketLock(t, false)
}

func TestBackOutUpdateSocketLock(t *testing.T) {
	testUpdateRemainderSocketLock(t, true)
}

func testUpdateRemainderSocketLock(t *testing.T, throughBackOut bool) {
	t.Helper()
	const permittedPID = 2147483647
	for _, row := range []struct {
		name, form string
		node       bool
		refuse     bool
	}{
		{name: "attributed_pair", node: true},
		{name: "attributed_lock"},
		{name: "foreign_pid", form: "pid", node: true, refuse: true},
		{name: "foreign_data", form: "data", node: true, refuse: true},
		{name: "foreign_port", form: "port", node: true, refuse: true},
		{name: "foreign_place", form: "place", node: true, refuse: true},
		{name: "no_permit", form: "no_permit", node: true, refuse: true},
		{name: "empty", form: "empty", node: true},
		{name: "short", form: "short", node: true},
		{name: "unlocked_socket", form: "missing", node: true},
		{name: "complete_foreign_data_line", form: "foreign_short", node: true, refuse: true},
		{name: "empty_hard_link", form: "empty_links", node: true, refuse: true},
		{name: "short_hard_link", form: "short_links", node: true, refuse: true},
		{name: "unlocked_socket_hard_link", form: "node_links", node: true, refuse: true},
		{name: "empty_wrong_mode", form: "empty_mode", node: true, refuse: true},
		{name: "short_wrong_mode", form: "short_mode", node: true, refuse: true},
		{name: "unlocked_socket_wrong_mode", form: "node_mode", node: true, refuse: true},
		{name: "lock_wrong_kind", form: "lock_kind", node: true, refuse: true},
		{name: "unlocked_socket_wrong_kind", form: "node_kind", node: true, refuse: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			var run func() error
			var gone *updateAllGone
			if throughBackOut {
				read := backOutFixtureRead(t, f, 11, false)
				if row.form != "no_permit" {
					intent := backOutEarlierBootIntent(t, f)
					permitUpdateExitChild(t, f.store, intent, updateExitChild{pid: permittedPID, birth: updateExitOldBoot + ":12"})
				}
				updateHoldCheck(t, f.store.decideUpdateAbort(t.Context(), f.key, read))
				run = func() error { return f.store.backOutUpdate(t.Context(), f.key, read) }
				// Reopen the composed step from the durable completion, with
				// no copy/pg for the stop to clear before remainder preflight.
				updateHoldCheck(t, run())
			} else {
				completeRemainderDisposal(t, f)
				gone = f.gone(t)
				run = func() error { return applyRemainder(t, f, gone) }
			}
			root := filepath.Dir(f.copyDir)
			socket := filepath.Join(root, updatePGConfigDir, updatePGSocketDir)
			updateHoldCheck(t, os.MkdirAll(socket, 0o700))
			writeRemainderFile(t, filepath.Join(root, updateProcessLogName), []byte("private log"))

			endpoint, err := filepath.Rel(f.store.cell.cfg.Root, socket)
			updateHoldCheck(t, err)
			if gone != nil && row.form != "no_permit" {
				gone.postgres = []updatePermitObservation{{
					State: updatePermitPermitted, Intent: updatePermitIntent{Endpoint: endpoint},
					Binding: updatePermitBinding{PID: permittedPID},
				}}
			}
			pid, data, port, place := permittedPID, filepath.Join(f.copyDir, "pg"), updatePGPort, updatePGSocketRelative
			switch row.form {
			case "pid":
				pid--
			case "data":
				data = root
			case "port":
				port++
			case "place":
				place = "elsewhere"
			}
			lock := filepath.Join(socket, updatePGSocketName+".lock")
			body := fmt.Appendf(nil, "%d\n%s\n100\n%d\n%s\n", pid, data, port, place)
			switch row.form {
			case "empty", "empty_links", "empty_mode":
				writeRemainderFile(t, lock, nil)
			case "short", "short_links", "short_mode":
				writeRemainderFile(t, lock, []byte("12\n"))
			case "foreign_short":
				writeRemainderFile(t, lock, fmt.Appendf(nil, "%d\n%s\n", pid, root))
			case "lock_kind":
				updateHoldCheck(t, unix.Mkfifo(lock, 0o600))
			case "missing", "node_links", "node_mode", "node_kind":
			default:
				writeRemainderFile(t, lock, body)
			}

			node := filepath.Join(socket, updatePGSocketName)
			if row.node {
				if row.form == "node_kind" {
					writeRemainderFile(t, node, nil)
				} else {
					makeRemainderSocket(t, node)
				}
			}
			switch row.form {
			case "empty_links", "short_links":
				updateHoldCheck(t, os.Link(lock, filepath.Join(root, "outside-lock")))
			case "node_links":
				updateHoldCheck(t, os.Link(node, filepath.Join(root, "outside-node")))
			case "empty_mode", "short_mode":
				updateHoldCheck(t, os.Chmod(lock, 0o644))
			case "node_mode":
				updateHoldCheck(t, os.Chmod(node, 0o755))
			}
			if row.refuse {
				requireRemainderRefusal(t, f, run)
				return
			}
			updateHoldCheck(t, run())
			requireRemainderComplete(t, f)
		})
	}
}

// backOutFixtureRead seeds a complete prefix without reacquiring the host hold.
// A launch row starts exactly at event 11, before any event needs two permits.
func backOutFixtureRead(t *testing.T, f disposalFixture, count int, nextProof bool) func(updateProgressObservation) (updateTxnSelection, error) {
	t.Helper()
	root := filepath.Dir(f.copyDir)
	prep, plan, err := f.store.readUpdatePreparationSet(t.Context(), root)
	updateHoldCheck(t, err)
	writeRemainderFile(t, f.store.cell.path("journal", "maintenance.json"), updateMaintenanceBytes(prep.Fence))
	if count == 0 {
		return func(updateProgressObservation) (updateTxnSelection, error) { return f.read() }
	}
	progress := updateProgressFixture{updateStore: f.store, dir: root, preparation: prep,
		events: updateTxnFixture(updateTxnEventLimit).progress.entries}
	progress.events[0].previous.id = plan.IntentID
	for i := range progress.events {
		progress.events[i].subject = updateTxnSubject{plan.IntentID, f.key, prep.updateTxnOwner()}
		progress.events[i].proof = ""
	}
	log := updateLogContents(t, f.store.cell.path(repairLog))
	for _, event := range progress.events[:count] {
		line := progressTestLine(event)
		progress.seed(t, event, line, true)
		log += line
	}
	if nextProof {
		next := progress.events[count]
		progress.seed(t, next, progressTestLine(next), false)
	}
	repairSeed(t, f.store.cell, log)
	evidence := updateEvidenceFixture{updateProgressFixture: progress, plan: plan}
	return func(seen updateProgressObservation) (updateTxnSelection, error) {
		if seen.progress.head.revision != uint64(count) || nextProof && seen.replay.number != count+1 {
			t.Fatal("fixture lacks the expected complete prefix and next-event proof")
		}
		image := evidence.selection(update.HandoffOwnStaged, false, seen)
		selection, ok := updateTxnAdmitSelection(plan.updatePlanIntent(prep).handoff, image)
		if !ok {
			t.Fatal("fixture selection did not admit")
		}
		return selection, nil
	}
}

func backOutEarlierBootIntent(t *testing.T, f disposalFixture) updatePermitIntent {
	t.Helper()
	intent := updatePermitFixtureIntent()
	intent.Role, intent.Scope, intent.Number = updatePGPermitRole(false), f.scope, 1
	intent.Boot, intent.ParentIdentity = updateExitOldBoot, updateExitOldBoot+":10"
	intent.Namespace = updateTicketTestNamespace(t)
	endpoint, err := filepath.Rel(f.store.cell.cfg.Root, filepath.Join(filepath.Dir(f.copyDir), updatePGConfigDir, updatePGSocketDir))
	updateHoldCheck(t, err)
	intent.Endpoint = endpoint
	return intent
}

func TestUpdateRemainderEarlierBootPIDAndRecords(t *testing.T) {
	f := newDisposalFixture(t, nil)
	// Leave a partial copy whose pg directory is absent. The stop must
	// prove departure but cannot consume these socket members.
	updateHoldCheck(t, os.Mkdir(f.copyDir, 0o700))
	writeRemainderFile(t, filepath.Join(f.copyDir, "partial"), []byte("partial copy"))
	root := filepath.Dir(f.copyDir)
	read := backOutFixtureRead(t, f, 11, true)

	socket := filepath.Join(root, updatePGConfigDir, updatePGSocketDir)
	updateHoldCheck(t, os.MkdirAll(socket, 0o700))
	node := filepath.Join(socket, updatePGSocketName)
	makeRemainderSocket(t, node)
	lock := filepath.Join(socket, updatePGSocketName+".lock")
	pid := os.Getpid()
	writeRemainderFile(t, lock, fmt.Appendf(nil, "%d\n%s\n100\n%d\n%s\n", pid, filepath.Join(f.copyDir, "pg"), updatePGPort, updatePGSocketRelative))
	writeRemainderFile(t, filepath.Join(root, updateProcessLogName), []byte("private log"))

	intent := backOutEarlierBootIntent(t, f)
	permitUpdateExitChild(t, f.store, intent, updateExitChild{pid: pid, birth: updateExitOldBoot + ":12"})
	updateHoldCheck(t, f.store.decideUpdateAbort(t.Context(), f.key, read))
	before := keptRemainderRecords(t, root)
	log := updateLogContents(t, f.store.cell.path(repairLog))
	for _, name := range []string{updateAbortName, updateOldJournalName, updatePlanName, updatePreparationName, "permits"} {
		if _, ok := before[name]; !ok {
			t.Fatalf("fixture lacks %s", name)
		}
	}
	updateHoldCheck(t, f.store.backOutUpdate(t.Context(), f.key, read))
	requireRemainderComplete(t, f)
	if _, err := os.Lstat(f.copyDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("copy survived backout")
	}
	after := keptRemainderRecords(t, root)
	for _, name := range []string{updateDisposalName, updateDisposedName} {
		if _, ok := after[name]; !ok {
			t.Errorf("disposal did not retain %s", name)
		}
		delete(after, name)
	}
	if !maps.Equal(before, after) || updateLogContents(t, f.store.cell.path(repairLog)) != log {
		t.Fatal("backout changed the retained operation records or log")
	}
}

func keptRemainderRecords(t *testing.T, root string) map[string]string {
	t.Helper()
	out := make(map[string]string)
	updateHoldCheck(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		switch rel {
		case updateCopyDirectory, updatePGConfigDir:
			return fs.SkipDir
		case updateProcessLogName:
			return nil
		}
		var raw []byte
		if entry.Type().IsRegular() {
			raw, err = os.ReadFile(path)
		}
		out[rel] = string(raw)
		return err
	}))
	return out
}

func makeCompleteRemainder(t *testing.T, f disposalFixture) {
	t.Helper()
	root := filepath.Dir(f.copyDir)
	profile := filepath.Join(root, updatePGConfigDir)
	socket := filepath.Join(profile, updatePGSocketDir)
	updateHoldCheck(t, os.MkdirAll(socket, 0o700))
	makeRemainderSocket(t, filepath.Join(socket, updatePGSocketName))
	writeRemainderFile(t, filepath.Join(socket, updatePGSocketName+".lock"), nil)
	for _, name := range []string{updatePGMain, updatePGHBA, updatePGIdent, updatePGRecoveryHBA, ".pending-0"} {
		writeRemainderFile(t, filepath.Join(profile, name), []byte("private profile"))
	}
	writeRemainderFile(t, filepath.Join(root, updateProcessLogName), []byte("private log"))
}

func TestUpdateRemainderCuts(t *testing.T) {
	want := []string{
		"log-unlink", "log-sync", "socket-entries", "profile-sync",
		// The four settings, the temporary file and the socket directory.
		"profile-unlink", "profile-unlink-sync",
		"profile-unlink", "profile-unlink-sync",
		"profile-unlink", "profile-unlink-sync",
		"profile-unlink", "profile-unlink-sync",
		"profile-unlink", "profile-unlink-sync",
		"profile-unlink", "profile-unlink-sync",
		// The profile directory itself.
		"profile-unlink", "profile-unlink-sync",
	}
	t.Run("trace", func(t *testing.T) {
		f := newDisposalFixture(t, nil)
		completeRemainderDisposal(t, f)
		makeCompleteRemainder(t, f)
		var effects []string
		noteRemainderEffects(t, func(site string) error {
			effects = append(effects, site)
			socket := filepath.Join(filepath.Dir(f.copyDir), updatePGConfigDir, updatePGSocketDir)
			if site == "socket-entries" {
				for _, name := range []string{updatePGSocketName, updatePGSocketName + ".lock"} {
					if _, err := os.Lstat(filepath.Join(socket, name)); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("socket member survived its reaper: %v", err)
					}
				}
			}
			return nil
		})
		updateHoldCheck(t, applyRemainder(t, f, f.gone(t)))
		if !slices.Equal(effects, want) {
			t.Fatalf("effect order = %v, want %v", effects, want)
		}
		requireRemainderComplete(t, f)
	})
	for cut, site := range want {
		t.Run(fmt.Sprintf("%02d_%s", cut+1, site), func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			completeRemainderDisposal(t, f)
			makeCompleteRemainder(t, f)
			var effects int
			noteRemainderEffects(t, func(site string) error {
				if effects >= len(want) || site != want[effects] {
					t.Fatalf("effect %d diverged at %s", effects+1, site)
				}
				effects++
				if effects == cut+1 {
					return unix.EIO
				}
				return nil
			})
			gone := f.gone(t)
			if err := applyRemainder(t, f, gone); !errors.Is(err, errUpdateDisposalEffect) || effects != cut+1 {
				t.Fatalf("first hold crossed the cut at %s after %d effects: %v", site, effects, err)
			}
			interrupted := remainderNames(t, f)
			if err := applyRemainder(t, f, gone); err == nil || effects != cut+1 || !maps.Equal(interrupted, remainderNames(t, f)) {
				t.Fatalf("the interrupted holder resumed writing: %v", err)
			}
			afterUpdateDisposalEffect = nil
			f.renew(t)
			if len(interrupted) != 0 {
				second := 0
				afterUpdateDisposalEffect = func(string) error {
					second++
					return unix.EIO
				}
				if err := applyRemainder(t, f, f.gone(t)); !errors.Is(err, errUpdateDisposalEffect) || second != 1 {
					t.Fatalf("second holder crossed the next cut after %d effects: %v", second, err)
				}
				afterUpdateDisposalEffect = nil
				f.renew(t)
			}
			f.runToTerminal(t, true)
			requireRemainderComplete(t, f)
		})
	}
}

func TestUpdateRemainderResumesPriorDisposalCuts(t *testing.T) {
	for _, row := range []struct {
		name, effect string
		step         update.NextStep
	}{
		{"ticket", "record-rename", update.NextPublishDisposal},
		{"copy_unlink", "unlink", update.NextRemoveCandidate},
		{"absence_sync", "absence-sync", update.NextSyncDisposal},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			f.seedCopy(t)
			makeCompleteRemainder(t, f)
			before := remainderNames(t, f)
			for _, step := range []update.NextStep{update.NextRecordAbort, update.NextPublishDisposal, update.NextRemoveCandidate} {
				if step == row.step {
					break
				}
				updateHoldCheck(t, f.apply(t, step))
			}
			first := 0
			if row.step == update.NextPublishDisposal {
				previous := afterUpdateDisposalRecordEffect
				t.Cleanup(func() { afterUpdateDisposalRecordEffect = previous })
				afterUpdateDisposalRecordEffect = func(name, site string) error {
					if name == updateDisposalName && site == row.effect {
						first++
						return unix.EIO
					}
					return nil
				}
			} else {
				noteRemainderEffects(t, func(site string) error {
					if site == row.effect {
						first++
						return unix.EIO
					}
					return nil
				})
			}
			if err := f.apply(t, row.step); err == nil || first != 1 || !maps.Equal(before, remainderNames(t, f)) {
				t.Fatalf("cut at %s did not leave the entire remainder: %v after %d effects", row.effect, err, first)
			}
			afterUpdateDisposalEffect, afterUpdateDisposalRecordEffect = nil, nil
			f.renew(t)
			f.runToTerminal(t, true)
			requireRemainderComplete(t, f)
		})
	}
}

func TestBackOutUpdateWaysToComplete(t *testing.T) {
	for _, shape := range []string{"never_copied", "partial_copy", "intent", "bound", "permitted", "profile", "log", "temporary", "all"} {
		t.Run(shape, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			root := filepath.Dir(f.copyDir)
			profile := filepath.Join(root, updatePGConfigDir)
			count := 0
			switch shape {
			case "partial_copy":
				f.seedCopy(t)
			case "intent", "bound", "permitted":
				count = 11
			case "profile", "temporary":
				updateHoldCheck(t, os.Mkdir(profile, 0o700))
				if shape == "temporary" {
					writeRemainderFile(t, filepath.Join(profile, ".pending-1"), nil)
				}
			case "log":
				writeRemainderFile(t, filepath.Join(root, updateProcessLogName), []byte("private log"))
			case "all":
				f.seedCopy(t)
				makeCompleteRemainder(t, f)
			}
			read := backOutFixtureRead(t, f, count, false)
			if count == 11 {
				intent := backOutEarlierBootIntent(t, f)
				child := updateExitChild{pid: 2147483647, birth: updateExitOldBoot + ":12"}
				switch shape {
				case "intent":
					updateHoldCheck(t, f.store.beginUpdatePermit(t.Context(), intent))
				case "bound":
					updateHoldCheck(t, f.store.beginUpdatePermit(t.Context(), intent))
					digest := updateProgressDigest(updatePermitTestJSON(t, intent))
					_, err := f.store.writeUpdatePermit(t.Context(), intent, updatePermitBinding{digest, child.pid, child.birth})
					updateHoldCheck(t, err)
				case "permitted":
					permitUpdateExitChild(t, f.store, intent, child)
				}
			}
			updateHoldCheck(t, f.store.decideUpdateAbort(t.Context(), f.key, read))
			updateHoldCheck(t, f.store.backOutUpdate(t.Context(), f.key, read))
			requireRemainderComplete(t, f)
			if _, err := os.Lstat(f.copyDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("backout left the candidate copy")
			}
			for _, name := range []string{updateDisposalName, updateDisposedName} {
				_, err := os.Lstat(filepath.Join(root, name))
				updateHoldCheck(t, err)
			}
		})
	}
}

func TestBackOutUpdateRequiresDepartureWithStandingTicket(t *testing.T) {
	f := newDisposalFixture(t, nil)
	f.seedCopy(t)
	makeCompleteRemainder(t, f)
	read := backOutFixtureRead(t, f, 11, false)
	updateHoldCheck(t, f.store.decideUpdateAbort(t.Context(), f.key, read))
	updateHoldCheck(t, f.apply(t, update.NextPublishDisposal))

	intent := backOutEarlierBootIntent(t, f)
	boot, err := serviceBootID()
	updateHoldCheck(t, err)
	birth, alive, err := processIdentity(os.Getpid())
	updateHoldCheck(t, err)
	if !alive {
		t.Fatal("test coordinator has no live creation identity")
	}
	intent.Boot, intent.ParentPID, intent.ParentIdentity = boot, os.Getpid(), birth
	updateHoldCheck(t, f.store.beginUpdatePermit(t.Context(), intent))

	var effects []string
	noteRemainderEffects(t, func(site string) error {
		effects = append(effects, site)
		return nil
	})
	before := remainderNames(t, f)
	err = f.store.backOutUpdate(t.Context(), f.key, read)
	if len(effects) != 0 || !maps.Equal(before, remainderNames(t, f)) {
		t.Fatalf("backout before departure changed the copy or remainder, effects %v", effects)
	}
	if !errors.Is(err, errUpdateProcess) {
		t.Fatalf("backout with an intent of a live launcher returned %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(f.copyDir, "pg", "unlisted-file"))
	updateHoldCheck(t, err)
	if string(raw) != "candidate" {
		t.Fatal("the standing ticket enabled copy removal before departure")
	}
}

func TestBackOutUpdateCuts(t *testing.T) {
	want := []string{
		"ticket-rename",
		"unlink", "unlink-sync", // copy/pg/unlisted-file
		"unlink", "unlink-sync", // copy/pg
		"copy-sync",
		"unlink", "unlink-sync", // copy
		"absence-sync",
		"completion-rename",
		"log-unlink", "log-sync", "socket-entries", "profile-sync",
		"profile-unlink", "profile-unlink-sync", // setting or temporary
		"profile-unlink", "profile-unlink-sync",
		"profile-unlink", "profile-unlink-sync",
		"profile-unlink", "profile-unlink-sync",
		"profile-unlink", "profile-unlink-sync",
		"profile-unlink", "profile-unlink-sync", // socket directory
		"profile-unlink", "profile-unlink-sync", // profile directory
	}
	for cut := -1; cut < len(want); cut++ {
		name := "trace"
		if cut >= 0 {
			name = fmt.Sprintf("%02d_%s", cut+1, want[cut])
		}
		t.Run(name, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			f.seedCopy(t)
			makeCompleteRemainder(t, f)
			read := backOutFixtureRead(t, f, 0, false)
			updateHoldCheck(t, f.store.decideUpdateAbort(t.Context(), f.key, read))
			run := func() error { return f.store.backOutUpdate(t.Context(), f.key, read) }

			var effects []string
			note := func(site string) error {
				effects = append(effects, site)
				if cut >= 0 && len(effects) == cut+1 {
					return unix.EIO
				}
				return nil
			}
			noteRemainderEffects(t, note)
			previous := afterUpdateDisposalRecordEffect
			t.Cleanup(func() { afterUpdateDisposalRecordEffect = previous })
			afterUpdateDisposalRecordEffect = backOutRecordRenameHook(note)

			first := run()
			if cut < 0 {
				updateHoldCheck(t, first)
				if !slices.Equal(effects, want) {
					t.Fatalf("held backout effects = %v, want %v", effects, want)
				}
				requireRemainderComplete(t, f)
				return
			}
			if first == nil || !slices.Equal(effects, want[:cut+1]) {
				t.Fatalf("backout crossed cut after %s, effects %v, error %v", want[cut], effects, first)
			}
			interrupted := updateHoldTree(t, f.store.cell)
			if err := run(); err == nil || len(effects) != cut+1 || !maps.Equal(interrupted, updateHoldTree(t, f.store.cell)) {
				t.Fatalf("the cut holder resumed backout after %s: %v", want[cut], err)
			}

			// The next holder interrupts its first remaining effect. When
			// the final unlink already happened, that effect is the sync of
			// the completion record on readback.
			f.renew(t)
			var second int
			cutAgain := func(string) error {
				second++
				return unix.EIO
			}
			afterUpdateDisposalEffect = cutAgain
			afterUpdateDisposalRecordEffect = backOutRecordRenameHook(cutAgain)
			if len(remainderNames(t, f)) == 0 {
				afterUpdateDisposalRecordEffect = func(name, site string) error {
					if name == updateDisposedName && site == "directory-sync" {
						return cutAgain(site)
					}
					return nil
				}
			}
			if err := run(); err == nil || second != 1 {
				t.Fatalf("second holder crossed its next cut after %d effects: %v", second, err)
			}
			afterUpdateDisposalEffect, afterUpdateDisposalRecordEffect = nil, nil
			f.renew(t)
			updateHoldCheck(t, run())
			requireRemainderComplete(t, f)
		})
	}
}

func backOutRecordRenameHook(note func(string) error) func(string, string) error {
	return func(name, site string) error {
		if site != "record-rename" {
			return nil
		}
		switch name {
		case updateDisposalName:
			return note("ticket-rename")
		case updateDisposedName:
			return note("completion-rename")
		default:
			return nil
		}
	}
}

func TestBackOutUpdateLeavesStageLeftovers(t *testing.T) {
	for _, shape := range []string{"none", "builder", "sealed", "unsealed", "own_empty_claim", "older_claim_ticket", "partial_claim", "foreign"} {
		t.Run(shape, func(t *testing.T) {
			var preparedCell *Cell
			if shape == "older_claim_ticket" {
				preparedCell, _ = unitCell(t)
				writeUpdateBarrierPG(t, preparedCell)
				scope := updateStoreScope{"copy-installation", preparedCell.cfg.Root, strconv.Itoa(os.Geteuid())}
				counter := preparedCell.path("journal", "updates", "high-water.json")
				updateHoldCheck(t, os.MkdirAll(filepath.Dir(counter), 0o700))
				stageClaimTestWriteJSON(t, counter, updateCounter{Scope: scope, Value: 2})
			}
			f := newDisposalFixture(t, preparedCell)
			cell := f.store.cell
			f.seedCopy(t)
			makeCompleteRemainder(t, f)
			seedBackOutStageLeftover(t, f, shape)
			read := backOutFixtureRead(t, f, 0, false)
			updateHoldCheck(t, f.store.decideUpdateAbort(t.Context(), f.key, read))
			before := backOutStageTree(t, cell)
			updateHoldCheck(t, f.store.backOutUpdate(t.Context(), f.key, read))
			requireRemainderComplete(t, f)
			after := backOutStageTree(t, cell)
			if !maps.Equal(before, after) {
				t.Fatal("backout changed staging names, contents, modes or change times")
			}
		})
	}
}

func seedBackOutStageLeftover(t *testing.T, f disposalFixture, shape string) {
	t.Helper()
	cell := f.store.cell
	document := update.Digest([]byte("staging leftover"))
	claim := update.StageClaim{Installation: f.key.installation, Operation: f.key.operation, Maintenance: uint64(f.key.generation),
		Generation: "stable-7-" + document[:16], Document: document, Location: update.StageBuilder}
	writeClaim := func(name string, bytes []byte) {
		path := cell.path("journal", "updates", claim.Operation, "claims", name)
		updateHoldCheck(t, os.MkdirAll(filepath.Dir(path), 0o700))
		writeRemainderFile(t, path, bytes)
	}
	switch shape {
	case "builder":
		builder := cell.path("journal", "updates", claim.Operation, "build", claim.Generation)
		updateHoldCheck(t, os.MkdirAll(filepath.Join(builder, "app"), 0o700))
		writeRemainderFile(t, filepath.Join(builder, "app", "member"), []byte("builder content"))
		writeClaim("builder.json", updatePermitTestJSON(t, claim))
	case "sealed", "unsealed":
		stage := newCommandUpdateTestCell(t, "lc_abcdefghijklmnop")
		clock := trust.Clock{Now: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Trusted: true}
		_, target := stageUpdateSwitchGenerations(t, stage.cfg.Root, clock)
		generation, err := trust.LoadGeneration(stage.cfg.Root, target)
		updateHoldCheck(t, err)
		claim.Generation, claim.Document = generation.Name, generation.ManifestDigest
		claim.Location = update.StageIntroduced
		from, tree := stage.path("payload", target), cell.path("payload", target)
		updateHoldCheck(t, os.MkdirAll(filepath.Dir(tree), 0o700))
		updateHoldCheck(t, os.Chmod(from, 0o700))
		updateHoldCheck(t, os.Rename(from, tree))
		t.Cleanup(func() {
			updateHoldCheck(t, os.Chmod(tree, 0o700))
			updateHoldCheck(t, os.Rename(tree, from))
		})
		if shape == "sealed" {
			updateHoldCheck(t, os.Chmod(tree, 0o500))
		}
		writeClaim("introduced.json", updatePermitTestJSON(t, claim))
	case "own_empty_claim":
		writeClaim("builder.json", updatePermitTestJSON(t, claim))
	case "older_claim_ticket":
		claim.Operation, claim.Maintenance = "update_dddddddddddddddd", claim.Maintenance-1
		writeClaim("builder.json", updatePermitTestJSON(t, claim))
		ticket := update.StageTicket{ID: "update_ffffffffffffffff", Operation: f.key.operation,
			Digest: update.Digest([]byte("older staging ticket")), Claims: []update.StageClaim{claim}}
		if !ticket.Valid() {
			t.Fatal("fixture older claim and ticket do not describe a valid staging record")
		}
		tickets := cell.path("journal", "updates", "tickets")
		updateHoldCheck(t, os.MkdirAll(tickets, 0o700))
		stageClaimTestWriteJSON(t, filepath.Join(tickets, "ticket-"+ticket.ID+".json"), ticket)
	case "partial_claim":
		raw := updatePermitTestJSON(t, claim)
		writeClaim(".pending-7", raw[:len(raw)/2])
	case "foreign":
		updateHoldCheck(t, os.MkdirAll(cell.path("payload"), 0o700))
		writeRemainderFile(t, cell.path("payload", "foreign"), []byte("foreign staging content"))
	}
}

func backOutStageTree(t *testing.T, cell *Cell) map[string]updateHoldTreeEntry {
	t.Helper()
	updates := cell.path("journal", "updates")
	entries, err := os.ReadDir(updates)
	updateHoldCheck(t, err)
	roots := []string{cell.path("payload"), filepath.Join(updates, "tickets")}
	for _, entry := range entries {
		if entry.IsDir() && entry.Name() != "tickets" {
			roots = append(roots, filepath.Join(updates, entry.Name(), "claims"), filepath.Join(updates, entry.Name(), "build"))
		}
	}
	stage := make(map[string]updateHoldTreeEntry)
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(cell.cfg.Root, path)
			if err != nil {
				return err
			}
			stat := info.Sys().(*syscall.Stat_t)
			item := updateHoldTreeEntry{mode: info.Mode(), ctime: stat.Ctim, mtime: stat.Mtim}
			switch {
			case entry.Type().IsRegular():
				var raw []byte
				raw, err = os.ReadFile(path)
				item.data = string(raw)
			case entry.Type()&os.ModeSymlink != 0:
				item.data, err = os.Readlink(path)
			}
			stage[rel] = item
			return err
		})
		if !errors.Is(err, os.ErrNotExist) {
			updateHoldCheck(t, err)
		}
	}
	return stage
}

func TestDisposeUpdateAbortReserve(t *testing.T) {
	for _, name := range []string{"remainder_still_present", "whole", "partly_released", "temporary_ledger", "absent", "terminal", "cut"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			fixture := newUpdateCopyTestFixtureWithLayout(t, nil, func(f updateCopyTestFixture) (uint64, uint64) {
				return 0, 2 * f.block * update.ReservePieces
			})
			if _, err := updateReserveVolume(fixture.store.hold.directories[0]); errors.Is(err, errUpdateReserveUnsupported) {
				t.Skip("reserve disposal needs the supported extent filesystem")
			} else {
				updateHoldCheck(t, err)
			}
			f := newDisposalFixtureFromCopy(t, fixture)
			read := backOutFixtureRead(t, f, 0, false)
			root := filepath.Dir(f.copyDir)
			reserve := filepath.Join(root, "reserve")
			switch name {
			case "absent":
			case "temporary_ledger":
				updateHoldCheck(t, os.Mkdir(reserve, 0o700))
				writeRemainderFile(t, filepath.Join(reserve, ".pending-1"), []byte(`{"Operation":`))
			default:
				updateHoldCheck(t, f.store.createUpdateReserve(ctx, f.key, f.block, f.block, 2*f.block*update.ReservePieces))
			}
			if name == "partly_released" {
				updateHoldCheck(t, f.store.shrinkUpdateReserve(ctx, f.key, f.block))
				updateHoldCheck(t, f.store.releaseUpdateReserve(ctx, f.key, updateReserveAbort, 2*f.block, 1))
				if _, err := os.Lstat(filepath.Join(reserve, "settlement-1")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("fixture failed to release an allocated settlement piece")
				}
			}
			if name == "remainder_still_present" {
				makeCompleteRemainder(t, f)
			}
			completeRemainderDisposal(t, f)
			if name == "terminal" {
				prep, plan, err := f.store.readUpdatePreparationSet(ctx, root)
				updateHoldCheck(t, err)
				head := updateTxnLink{id: plan.IntentID}
				record := updateTerminalRecord{Version: 1, Operation: prep.OperationID, Direction: updateTerminalAborted,
					Last: head.id, Generation: prep.Fence.Generation, Data: prep.Initial.Data, Writer: prep.Witness, At: time.Now().UTC()}
				path := filepath.Join(root, "terminal.json")
				writeRemainderFile(t, path, updateEvidenceTestJSON(t, record))
				if got, _, err := readUpdateTerminal(ctx, path, prep, head, updateTerminalAborted); err != nil || got != record {
					t.Fatal("fixture failed to write a canonical abort terminal record")
				}
			}
			var effects []string
			unlinks := 0
			updateReserveTestHook(t, func(effect string) error {
				effects = append(effects, effect)
				if effect == "unlink" {
					unlinks++
					if name == "cut" && unlinks == 2 {
						return unix.EIO
					}
				}
				return nil
			})
			if name == "remainder_still_present" || name == "terminal" {
				before := keptRemainderRecords(t, reserve)
				err := f.store.disposeUpdateAbortReserve(ctx, f.key, read)
				want := error(errUpdateDisposalBoundary)
				if name == "terminal" {
					want = errUpdatePartialState
				}
				if !errors.Is(err, want) {
					t.Errorf("reserve refusal returned %v, want %v", err, want)
				}
				if len(effects) != 0 || !maps.Equal(before, keptRemainderRecords(t, reserve)) {
					t.Fatal("reserve refusal attempted an effect or changed allocated bytes")
				}
				return
			}
			err := f.store.disposeUpdateAbortReserve(ctx, f.key, read)
			if name == "cut" {
				if !errors.Is(err, errUpdateReserveEffect) || unlinks != 2 {
					t.Fatalf("reserve cut returned %v after %d unlink attempts", err, unlinks)
				}
				if _, err := os.Lstat(filepath.Join(reserve, updateReserveWorkingName)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("first reserve unlink did not finish before the cut")
				}
				if _, err := os.Lstat(filepath.Join(reserve, "settlement-1")); err != nil {
					t.Fatal("reserve cut did not preserve the next allocated piece")
				}
				f.renew(t)
				beforeUpdateReserveEffect = nil
				err = f.store.disposeUpdateAbortReserve(ctx, f.key, read)
			}
			updateHoldCheck(t, err)
			if name == "absent" && !slices.Equal(effects, []string{"parent-sync"}) {
				t.Fatalf("absent reserve effects = %v, want parent-sync only", effects)
			}
			if _, err := os.Lstat(reserve); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("reserve disposal left the reserve directory")
			}
			requireRemainderComplete(t, f)
		})
	}
}

func TestBackOutUpdateAndAbortReserveRequireSourceDirection(t *testing.T) {
	for _, row := range []struct {
		name    string
		meaning update.HandoffMeaning
		events  int
	}{
		{"activating", update.HandoffActivating, 16},
		{"committed", update.HandoffCommitted, 17},
		{"no_abort_record", update.HandoffOwnStaged, 16},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdatePGDirectionFixture(t, row.meaning, row.events, nil)
			if f.input.progress.progress.head.revision != uint64(row.events) {
				t.Fatal("direction fixture lacks its complete progress prefix")
			}
			if row.meaning != update.HandoffOwnStaged {
				decision := f.abort(updateAbortFailedStep)
				decision.Events = 16
				decision.Revision--
				if row.meaning == update.HandoffCommitted {
					decision.Revision--
				}
				f.writeAbort(t, updateAbortName, decision)
			}
			profile := filepath.Join(filepath.Dir(f.copyDir), updatePGConfigDir)
			updateHoldCheck(t, os.Mkdir(profile, 0o700))
			writeRemainderFile(t, filepath.Join(profile, updatePGHBA), nil)
			before := updateHoldTree(t, f.store.cell)
			disposalEffects, reserveEffects := 0, 0
			noteRemainderEffects(t, func(string) error {
				disposalEffects++
				return nil
			})
			updateReserveTestHook(t, func(string) error {
				reserveEffects++
				return nil
			})
			read := func(updateProgressObservation) (updateTxnSelection, error) { return f.selection, nil }
			for _, method := range []struct {
				name string
				call func() error
			}{
				{"backout", func() error { return f.store.backOutUpdate(t.Context(), f.key, read) }},
				{"reserve", func() error { return f.store.disposeUpdateAbortReserve(t.Context(), f.key, read) }},
			} {
				t.Run(method.name, func(t *testing.T) {
					if err := method.call(); !errors.Is(err, errUpdateRecoverySelection) {
						t.Errorf("wrong direction returned %v, want %v", err, errUpdateRecoverySelection)
					}
					f.requireSignals(t)
					f.requireLives(t)
					updateHoldUnchanged(t, f.store.cell, before)
					if disposalEffects != 0 || reserveEffects != 0 {
						t.Fatal("wrong direction reached a disposal or reserve effect")
					}
				})
			}
		})
	}
}
