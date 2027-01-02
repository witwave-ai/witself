package install

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"golang.org/x/sys/unix"
)

const removeHandoffJournal = "payload/handoff.json"

func watchRemovalJournal(t *testing.T, root string) func(int) {
	t.Helper()
	opened := watchRemovalOpens(t, filepath.Join(root, removeHandoffJournal))
	return func(want int) {
		t.Helper()
		if opens := opened(); opens != want {
			t.Fatalf("removal opened the activation journal %d times, want %d", opens, want)
		}
	}
}

// watchRemovalOpens counts opens of a single file since the watch began.
func watchRemovalOpens(t *testing.T, path string) func() int {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	removeMust(t, err)
	t.Cleanup(func() { _ = unix.Close(fd) })
	// Observe closes too so successive opens cannot coalesce into one event.
	_, err = unix.InotifyAddWatch(fd, path, unix.IN_OPEN|unix.IN_CLOSE_NOWRITE)
	removeMust(t, err)
	opens := 0
	return func() int {
		t.Helper()
		var events [4096]byte
		for {
			n, err := unix.Read(fd, events[:])
			if errors.Is(err, unix.EAGAIN) {
				break
			}
			removeMust(t, err)
			for offset := 0; offset < n; {
				if binary.NativeEndian.Uint32(events[offset+4:])&unix.IN_OPEN != 0 {
					opens++
				}
				offset += unix.SizeofInotifyEvent + int(binary.NativeEndian.Uint32(events[offset+12:]))
			}
		}
		return opens
	}
}

func removePairBinding(t *testing.T, root string, pair trust.HandoffPredecessor) {
	t.Helper()
	record := servicebinding.Record{Generation: pair.Generation, ActivationRevision: pair.Revision, Revision: 1}
	binding, ok := servicebinding.Encode(record)
	if !ok {
		t.Fatal("fixture binding did not encode")
	}
	removeBinding(t, root, binding)
}

func removeCorruptGeneration(t *testing.T, root, generation string) {
	t.Helper()
	path := filepath.Join(root, "payload", generation, "generation.json")
	removeMust(t, os.Chmod(path, 0600))
	removeMust(t, os.WriteFile(path, []byte("{"), 0600))
	removeMust(t, os.Chmod(path, 0400))
	if _, err := trust.LoadGeneration(root, generation); err == nil {
		t.Fatal("damaged generation still loads")
	}
}

// Create the journal cut before the next activation commits. The next
// generation's immutable staging anchor comes from its real staged set.
func removeLeaveActivationIntent(t *testing.T, root string, activateNext func() localcell.ServicePayload) {
	t.Helper()
	type journal struct {
		Version     int                        `json:"version"`
		Revision    uint64                     `json:"revision"`
		Generations map[string]json.RawMessage `json:"generations"`
	}
	path := filepath.Join(root, removeHandoffJournal)
	var before, committed journal
	removeMust(t, json.Unmarshal(fixtureBytes(t, path), &before))
	next := activateNext()
	removeMust(t, json.Unmarshal(fixtureBytes(t, path), &committed))
	var intent map[string]json.RawMessage
	removeMust(t, json.Unmarshal(committed.Generations[next.Generation], &intent))
	intent["state"] = json.RawMessage(`"activating"`)
	intent["receipt"] = json.RawMessage("null")
	intent["activation_revision"] = json.RawMessage("0")
	var err error
	before.Generations[next.Generation], err = json.Marshal(intent)
	removeMust(t, err)
	before.Revision = committed.Revision - 1
	removeJSON(t, root, removeHandoffJournal, before)
}

// Each checked generation installs its own executable. Its path identifies the
// invocation even after the installation has been deleted.
func removePairFixture(t *testing.T) (RemoveRequest, *removeManager, localcell.ServicePayload, func() localcell.ServicePayload) {
	t.Helper()
	r, manager := removeFixture(t)
	removeServiceRecord(t, r.Root, "systemd-user")
	const pgctl = `#!/bin/sh
printf '%s %s %s\n' "$0" "$1" "$3" >> "$3/../../stop-programs"
read -r pid < "$3/postmaster.pid" && kill "$pid"
`
	first, activateNext := removeStageWithSuccessor(t, r.Root, map[string][]byte{"postgresql/bin/pg_ctl": []byte(pgctl)})
	return r, manager, first, activateNext
}

func testRemoveStopPairs(t *testing.T, livePostgres func(*testing.T, string) int) {
	t.Helper()
	for _, name := range []string{
		"predecessor_intact", "predecessor_corrupt", "predecessor_absent", "active", "older_pair",
		"legacy_descriptor", "wrong_revision", "open_intent", "no_active", "damaged_journal", "damaged_active", "damaged_active_without_children",
	} {
		t.Run(name, func(t *testing.T) {
			r, manager, firstPayload, activateNext := removePairFixture(t)
			first, err := trust.ReadActivationPairs(r.Root, r.InstallationID)
			removeMust(t, err)
			activateNext()
			if name == "older_pair" || name == "legacy_descriptor" {
				activateNext()
			}
			pairs, err := trust.ReadActivationPairs(r.Root, r.InstallationID)
			removeMust(t, err)
			bound, want := pairs.Predecessor, pairs.Active.Generation
			var readerErr error
			switch name {
			case "predecessor_corrupt":
				removeCorruptGeneration(t, r.Root, bound.Generation)
			case "predecessor_absent":
				tree := filepath.Join(r.Root, "payload", bound.Generation)
				removeMust(t, filepath.WalkDir(tree, func(path string, entry fs.DirEntry, err error) error {
					if err != nil || !entry.IsDir() {
						return err
					}
					return os.Chmod(path, 0700)
				}))
				removeMust(t, os.RemoveAll(tree))
			case "active":
				bound = pairs.Active
			case "older_pair":
				bound, want = first.Active, first.Active.Generation
			case "wrong_revision":
				bound.Revision, want = pairs.Active.Revision, bound.Generation
			case "open_intent":
				removeLeaveActivationIntent(t, r.Root, activateNext)
				want, readerErr = bound.Generation, trust.ReasonHandoffTransition
			case "no_active":
				removeWrite(t, r.Root, removeHandoffJournal, []byte("{\"version\":2,\"revision\":0,\"generations\":{}}\n"))
				want, readerErr = bound.Generation, trust.ReasonHandoffTransition
			case "damaged_journal":
				removeWrite(t, r.Root, removeHandoffJournal, []byte("{"))
				want, readerErr = bound.Generation, trust.ReasonStateInvalid
			case "damaged_active", "damaged_active_without_children":
				removeCorruptGeneration(t, r.Root, pairs.Active.Generation)
				want = ""
			}
			if _, err := trust.ReadActivationPairs(r.Root, r.InstallationID); err != readerErr {
				t.Fatalf("fixture journal gave %v, want %v", err, readerErr)
			}
			cell, err := localcell.New(localcell.Config{Root: r.Root})
			removeMust(t, err)
			descriptor, err := cell.ServiceDescriptor()
			removeMust(t, err)
			payload := removeEntryPayload(r.Root)
			if name == "legacy_descriptor" {
				payload = firstPayload
				if payload.Generation == bound.Generation || payload.Generation == pairs.Active.Generation || bound.Generation == pairs.Active.Generation {
					t.Fatalf("fixture descriptor, binding and active generations must be distinct, got %q, %q and %q", payload.Generation, bound.Generation, pairs.Active.Generation)
				}
			}
			removeDescribe(t, descriptor, payload)
			removePairBinding(t, r.Root, bound)
			var pid int
			if name == "damaged_active_without_children" {
				removeOpenStart(t, r.Root, "postgres")
			} else {
				pid = livePostgres(t, r.Root)
			}
			checkJournal := watchRemovalJournal(t, r.Root)
			result, err := Remove(t.Context(), r)
			checkStopProgram(t, r.Root, want, err)
			checkJournal(1)
			wantAlive := want == "" && pid != 0
			var wantErr error
			rootErr := os.ErrNotExist
			if wantAlive {
				wantErr, rootErr = RemoveBusy, nil
			}
			if result != (RemoveResult{AccountID: "account"}) || err != wantErr {
				t.Fatalf("removal returned %+v, %v, want account and %v", result, err, wantErr)
			}
			if _, err := os.Lstat(r.Root); !errors.Is(err, rootErr) {
				t.Fatalf("installation after removal: %v, want %v", err, rootErr)
			}
			if pid != 0 {
				if alive := removeLives(t, pid); alive != wantAlive {
					t.Fatalf("PostgreSQL alive = %t, want %t", alive, wantAlive)
				}
			}
			if slices.Contains(manager.calls, "remove") {
				t.Fatal("the removal asked the manager to remove an unregistered unit")
			}
		})
	}
}

func TestRemoveDamagedStopPrograms(t *testing.T) {
	r, manager, _, activateNext := removePairFixture(t)
	manager.registered = true
	active := activateNext()
	pairs, err := trust.ReadActivationPairs(r.Root, r.InstallationID)
	removeMust(t, err)
	removePairBinding(t, r.Root, pairs.Predecessor)
	cell, err := localcell.New(localcell.Config{Root: r.Root})
	removeMust(t, err)
	descriptor, err := cell.ServiceDescriptor()
	removeMust(t, err)
	removeDescribe(t, descriptor, removeEntryPayload(r.Root))

	// Damage a listed program other than pg_ctl so launching pg_ctl would
	// still work if the removal skipped the complete inventory check.
	program := filepath.Join(r.Root, "payload", active.Generation, "postgresql/postgresql/bin/psql")
	info, err := os.Stat(program)
	removeMust(t, err)
	removeMust(t, os.Chmod(program, 0700))
	removeMust(t, os.WriteFile(program, []byte("Fixture"), 0700))
	removeMust(t, os.Chmod(program, info.Mode()))
	generation, err := trust.LoadGeneration(r.Root, active.Generation)
	removeMust(t, err)
	if trust.RecheckGeneration(r.Root, generation) == nil {
		t.Fatal("damaged program still verifies")
	}

	pid := removeLivePostgres(t, r.Root)
	checkJournal := watchRemovalJournal(t, r.Root)
	for attempt := 1; attempt <= 2; attempt++ {
		result, err := Remove(t.Context(), r)
		checkStopProgram(t, r.Root, "", err)
		if err != RemoveBusy || result != (RemoveResult{AccountID: "account"}) {
			t.Fatalf("removal %d: %v with %+v, want busy with the account", attempt, err, result)
		}
		if !removeLives(t, pid) || !manager.registered || slices.Contains(manager.calls, "remove") {
			t.Fatalf("removal %d ended PostgreSQL or unregistered the unit", attempt)
		}
		checkJournal(attempt)
	}
	if !slices.Equal(manager.calls, []string{"inspect", "inspect"}) {
		t.Fatalf("the manager was asked %q before PostgreSQL ended", manager.calls)
	}
	removeMust(t, unix.Kill(pid, unix.SIGKILL))
	removeMust(t, unix.Waitid(unix.P_PID, pid, nil, unix.WEXITED|unix.WNOWAIT, nil))
	removeGone(t, r, "account")
	checkStopProgram(t, r.Root, "", nil)
	if manager.registered || !slices.Contains(manager.calls, "remove") {
		t.Fatal("the unit survived removal after PostgreSQL ended")
	}
}

func testRemoveForeignActivationInstallation(t *testing.T) {
	t.Helper()
	r, _, _, activateNext := removePairFixture(t)
	activateNext()
	pairs, err := trust.ReadActivationPairs(r.Root, r.InstallationID)
	removeMust(t, err)
	removePairBinding(t, r.Root, pairs.Predecessor)
	removal, err := trust.OpenRemoval(r.Root)
	removeMust(t, err)
	defer func() { _ = removal.Close() }()
	removeMust(t, removal.HoldRecord(t.Context()))
	// Exercise the selection with a different expected installation. Remove's
	// earlier identity checks prevent reaching this case on the ordinary path.
	service := removeService{id: "lc_bcdefghijklmnopq"}
	checkJournal := watchRemovalJournal(t, r.Root)
	removeMust(t, service.chooseStopGeneration(t.Context(), r.Root, true))
	if service.stopGeneration != pairs.Predecessor.Generation {
		t.Fatalf("foreign activation journal selected %q, want the bound generation", service.stopGeneration)
	}
	checkJournal(1)
}

func checkStopProgram(t *testing.T, root, generation string, removalErr error) {
	t.Helper()
	want := ""
	if generation != "" {
		tool := filepath.Join(root, "payload", generation, "postgresql/postgresql/bin/pg_ctl")
		want = fmt.Sprintf("%s stop %s\n", tool, filepath.Join(root, "pg"))
	}
	got, err := os.ReadFile(filepath.Join(filepath.Dir(root), "stop-programs"))
	if !errors.Is(err, os.ErrNotExist) {
		removeMust(t, err)
	}
	if string(got) != want {
		t.Fatalf("pg_ctl calls = %q, want %q (removal returned %v)", got, want, removalErr)
	}
}
