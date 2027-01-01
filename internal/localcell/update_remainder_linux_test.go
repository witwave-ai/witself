package localcell

import (
	"context"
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
	"testing"
	"time"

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
	f.runToTerminal(t, true)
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
			completeRemainderDisposal(t, f)
			root := filepath.Dir(f.copyDir)
			socket := filepath.Join(root, updatePGConfigDir, updatePGSocketDir)
			updateHoldCheck(t, os.MkdirAll(socket, 0o700))
			writeRemainderFile(t, filepath.Join(root, updateProcessLogName), []byte("private log"))

			endpoint, err := filepath.Rel(f.store.cell.cfg.Root, socket)
			updateHoldCheck(t, err)
			gone := f.gone(t)
			if row.form != "no_permit" {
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
				requireRemainderRefusal(t, f, func() error { return applyRemainder(t, f, gone) })
				return
			}
			updateHoldCheck(t, applyRemainder(t, f, gone))
			requireRemainderComplete(t, f)
		})
	}
}

func TestUpdateRemainderEarlierBootPIDAndRecords(t *testing.T) {
	f := newDisposalFixture(t, nil)
	root := filepath.Dir(f.copyDir)
	prep, plan, err := f.store.readUpdatePreparationSet(t.Context(), root)
	updateHoldCheck(t, err)
	progress := updateProgressFixture{updateStore: f.store, dir: root, preparation: prep,
		events: updateTxnFixture(updateTxnEventLimit).progress.entries}
	progress.events[0].previous.id = plan.IntentID
	for i := range progress.events {
		progress.events[i].subject = updateTxnSubject{plan.IntentID, f.key, prep.updateTxnOwner()}
		progress.events[i].proof = ""
	}
	log := updateLogContents(t, f.store.cell.path(repairLog))
	for _, event := range progress.events[:11] {
		line := progressTestLine(event)
		progress.seed(t, event, line, true)
		log += line
	}
	next := progress.events[11]
	progress.seed(t, next, progressTestLine(next), false)
	repairSeed(t, f.store.cell, log)
	writeRemainderFile(t, f.store.cell.path("journal", "maintenance.json"), updateMaintenanceBytes(prep.Fence))

	socket := filepath.Join(root, updatePGConfigDir, updatePGSocketDir)
	updateHoldCheck(t, os.MkdirAll(socket, 0o700))
	node := filepath.Join(socket, updatePGSocketName)
	makeRemainderSocket(t, node)
	lock := filepath.Join(socket, updatePGSocketName+".lock")
	pid := os.Getpid()
	writeRemainderFile(t, lock, fmt.Appendf(nil, "%d\n%s\n100\n%d\n%s\n", pid, filepath.Join(f.copyDir, "pg"), updatePGPort, updatePGSocketRelative))
	writeRemainderFile(t, filepath.Join(root, updateProcessLogName), []byte("private log"))

	intent := updatePermitFixtureIntent()
	intent.Role, intent.Scope = updatePGPermitRole(false), f.scope
	intent.Boot, intent.ParentIdentity = updateExitOldBoot, updateExitOldBoot+":10"
	intent.Namespace = updateTicketTestNamespace(t)
	intent.Endpoint, err = filepath.Rel(f.store.cell.cfg.Root, socket)
	updateHoldCheck(t, err)
	permitUpdateExitChild(t, f.store, intent, updateExitChild{pid: pid, birth: updateExitOldBoot + ":12"})
	evidence := updateEvidenceFixture{updateProgressFixture: progress, plan: plan}
	read := func(seen updateProgressObservation) (updateTxnSelection, error) {
		image := evidence.selection(update.HandoffOwnStaged, false, seen)
		selection, ok := updateTxnAdmitSelection(plan.updatePlanIntent(prep).handoff, image)
		if !ok {
			t.Fatal("fixture selection did not admit")
		}
		return selection, nil
	}
	updateHoldCheck(t, f.store.decideUpdateAbort(t.Context(), f.key, read))
	subject := progress.events[0].subject
	seen, settledLog, err := f.store.cell.settleUpdateProgress(t.Context(), f.store.hold, updateLogObserve(t, f.store.cell), subject, &f.store)
	updateHoldCheck(t, err)
	if seen.progress.head.revision != 11 || seen.replay.number != 12 {
		t.Fatal("fixture lacks the expected complete prefix and next-event proof")
	}
	selection, err := read(seen)
	updateHoldCheck(t, err)
	attempts, err := f.store.readUpdateAttempts(t.Context(), subject, seen, false)
	updateHoldCheck(t, err)
	input := updatePGDepartureInput{
		prep: prep, plan: plan, subject: subject, progress: seen, log: settledLog,
		readSelection: func(context.Context) (updateTxnSelection, error) { return selection, nil },
		observer:      updateTxnFresh{}, source: updateRecoverySource{location: updateRecoveryAtRoot}, attempts: attempts,
	}
	result, err := f.store.departUpdatePostgres(t.Context(), input, nil, nil)
	updateHoldCheck(t, err)
	gone := result.stopped.allGone
	if gone == nil || len(gone.postgres) != 1 || gone.postgres[0].Binding.PID != pid {
		t.Fatal("the earlier-boot permit did not yield a complete departure")
	}
	before := keptRemainderRecords(t, root)
	for _, name := range []string{updateAbortName, updateOldJournalName, updatePlanName, updatePreparationName} {
		if _, ok := before[name]; !ok {
			t.Fatalf("fixture lacks %s", name)
		}
	}
	updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
		updateHoldCheck(t, d.publishUpdateDisposal(gone))
		updateHoldCheck(t, d.settleUpdateDisposal(update.NextSyncDisposal))
		updateHoldCheck(t, d.settleUpdateDisposal(update.NextCompleteDisposal))
		return d.settleUpdateRemainder(gone)
	}))
	requireRemainderComplete(t, f)
	after := keptRemainderRecords(t, root)
	for _, name := range []string{updateDisposalName, updateDisposedName} {
		if _, ok := after[name]; !ok {
			t.Errorf("disposal did not retain %s", name)
		}
		delete(after, name)
	}
	if !maps.Equal(before, after) {
		t.Fatal("remainder settlement changed the retained operation records")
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
		case updatePGConfigDir:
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
