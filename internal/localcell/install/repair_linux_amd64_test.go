package install

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"golang.org/x/sys/unix"
)

// repairFixture is a stopped cell with a verified, activated generation, the
// entry that names its host, the binding and a cut descriptor. Its path is
// short, because the control socket below it is limited to
// 107 bytes.
func repairFixture(t *testing.T) string {
	t.Helper()
	root, _ := repairFixtureWithSuccessor(t)
	return root
}

func repairFixtureAdmit(context.Context) error { return nil }

func repairFixtureWithSuccessor(t *testing.T) (string, func() localcell.ServicePayload) {
	t.Helper()
	for _, name := range []string{"WITSELF_HOME", "DSH_HOME"} {
		t.Setenv(name, t.TempDir())
	}
	t.Setenv("WITSELF_RUNTIME", "local")
	parent, err := os.MkdirTemp("", "")
	removeMust(t, err)
	t.Cleanup(func() { removeMust(t, os.RemoveAll(parent)) })
	parent, err = filepath.EvalSymlinks(parent)
	removeMust(t, err)
	root := filepath.Join(parent, "c")
	if size := len(filepath.Join(root, "service", "control.sock")); size > 107 {
		t.Fatalf("the temporary directory is too long for a control socket: %d bytes over", size-107)
	}
	removeMust(t, trust.CreateInstallation(t.Context(), root, removeID))
	removeManifest(t, root, removeID)
	removeWrite(t, root, ".owner.lock", nil)
	removeWrite(t, root, "run/operation.lock", nil)
	_, activateNext := removeStageWithSuccessor(t, root, nil)
	_, err = trust.Republish(t.Context(), root, removeID, repairFixtureAdmit)
	removeMust(t, err)
	removeMust(t, serviceDefaults().prepare(t.Context(), root, removeID))
	removeWrite(t, root, "pg/PG_VERSION", []byte("16\n"))
	for _, name := range []string{"spool", "run", "journal", "logs", "tmp", "home"} {
		removeMust(t, os.MkdirAll(filepath.Join(root, name), 0o700))
	}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var journal []byte
	for _, state := range []string{"started", "done"} {
		raw, err := json.Marshal(map[string]any{"operation": "start", "step": "operation", "state": state, "at": at})
		removeMust(t, err)
		journal = append(append(journal, raw...), '\n')
	}
	removeWrite(t, root, "journal/operations.jsonl", journal)
	return root, activateNext
}

// repairFault records a fault as a host would have left it: the mark, or five
// failures under the record's own repair revision.
func repairFault(t *testing.T, root, desired string, marked bool) localcell.ServiceDescriptor {
	t.Helper()
	d := serviceDescriptor(t, root)
	d.DesiredState, d.Faulted, d.Revision = desired, marked, d.Revision+1
	repairReplace(t, root, removeDescriptor, d)
	if !marked {
		repairFailures(t, root, d.RepairRevision)
	}
	return d
}

// repairReplace renames a complete record into place, as a live host expects.
func repairReplace(t *testing.T, root, name string, value any) {
	t.Helper()
	dir := t.TempDir()
	removeJSON(t, dir, "record", value)
	removeMust(t, os.Rename(filepath.Join(dir, "record"), filepath.Join(root, name)))
}

func repairFailures(t *testing.T, root string, revision uint64) {
	t.Helper()
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	repairReplace(t, root, "service/supervisor.json", map[string]any{
		"version": 1, "repair_revision": revision, "attempts": 5, "next_start": at, "failures": []time.Time{at, at, at, at, at},
	})
}

func repairRecorded(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(filepath.Dir(root), "systemd", "user")
	removeWrite(t, root, registrationRecord, []byte("v1\x00"+filepath.Join(dir, removeUnit)+"\x00"+filepath.Join(dir, "default.target.wants", removeUnit)))
}

// repairCleared is the one change a repair makes to the service record.
func repairCleared(t *testing.T, root string, before localcell.ServiceDescriptor) {
	t.Helper()
	before.Faulted, before.Revision, before.RepairRevision = false, before.Revision+1, before.RepairRevision+1
	if !reflect.DeepEqual(serviceDescriptor(t, root), before) {
		t.Fatal("the service record differs from clearing its fault")
	}
}

// repairStart runs the released start up to its handoff to the host program,
// which these fixtures do not have.
func repairStart(t *testing.T, root string) (reached bool, err error) {
	t.Helper()
	calls := serviceDefaults()
	calls.closeRange = func(uint, uint, uint) error { return nil }
	execs := 0
	calls.exec = func(path string, args, _ []string) error {
		execs++
		entry := filepath.Join(root, repairEntryName)
		if path != entry || !slices.Equal(args, []string{entry}) {
			t.Fatal("start after repairing the binding must exec the entry with the entry as its only argument")
		}
		return errors.New("synthetic handoff")
	}
	_, err = calls.run(t.Context(), root, false)
	if err == ServiceExecFailed && execs != 1 || execs > 1 {
		t.Fatalf("start after repairing the binding executed %d times for %v", execs, err)
	}
	return execs == 1, err
}

func TestRepairStopProgramsFromBinding(t *testing.T) {
	t.Run("skipped_previous", func(t *testing.T) {
		root, activateNext := repairFixtureWithSuccessor(t)
		activateNext()
		repairFault(t, root, "running", true)
		alive := repairEntryLive(t, root)
		// A missing database marker skips republication but leaves fault repair
		// to judge whether it can stop the recorded process.
		repairEntryGone(t, root, "pg/PG_VERSION")
		before := removeSnapshot(t, root)
		got := Repair(t.Context(), root)
		if got.Reason != RepairBinariesUnavailable || got.Entry.Cause != RepairCauseIncomplete || got.MayHaveChanged {
			t.Fatalf("repair should refuse stop programs with the previous binding: %+v", got)
		}
		if !alive() || !maps.Equal(before, removeSnapshot(t, root)) {
			t.Fatal("refused repair stopped a process or changed the installation")
		}
	})
	for _, row := range []struct {
		name, binding          string
		generationMember, live bool
		want                   RepairReason
		revision               uint64
	}{
		{"lost", "absent", false, true, RepairRepaired, 1},
		{"damaged", "damaged", false, true, RepairRepaired, 1},
		{"stale", "generation", false, true, RepairRepaired, 8},
		{"foreign_link_live", "link", false, true, RepairBinariesUnavailable, 0},
		{"foreign_dir_live", "dir", false, true, RepairBinariesUnavailable, 0},
		{"foreign_mode_live", "mode", false, true, RepairBinariesUnavailable, 0},
		{"foreign_link_dead", "link", false, false, RepairRepaired, 0},
		{"foreign_dir_dead", "dir", false, false, RepairRepaired, 0},
		{"foreign_mode_dead", "mode", false, false, RepairRepaired, 0},
		{"old_absent_live", "absent", true, true, RepairBinariesUnavailable, 0},
		{"old_damaged_live", "damaged", true, true, RepairBinariesUnavailable, 0},
		{"old_foreign_live", "link", true, true, RepairBinariesUnavailable, 0},
		{"old_absent_dead", "absent", true, false, RepairRepaired, 0},
		{"old_damaged_dead", "damaged", true, false, RepairRepaired, 0},
		{"old_right", "right", true, true, RepairRepaired, 1},
		{"old_stale", "generation", true, true, RepairRepaired, 8},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := repairFixture(t)
			if row.generationMember {
				serviceUseGenerationMember(t, root)
			}
			before := repairFault(t, root, "running", true)
			if row.binding == "generation" {
				record := serviceActiveRecord(t, root)
				record.Generation, record.Revision = removeOtherGeneration, 7
				serviceWriteBinding(t, root, record)
			} else {
				changeServiceBinding(t, root, row.binding)
			}
			var alive func() bool
			if row.live {
				alive = repairEntryLive(t, root)
			} else if row.name == "old_absent_dead" || row.name == "old_damaged_dead" {
				pid := removeChild(t)
				identity, running := removeChildIdentity(t, pid)
				if !running {
					t.Fatal("generation-member row's process fixture did not start")
				}
				removeProcess(t, root, "server", pid, identity)
				removeMust(t, unix.Kill(pid, unix.SIGKILL))
				// Leave reaping to removeChild's cleanup so the PID cannot be reused during repair.
				exitCtx, cancelExit := context.WithTimeout(t.Context(), 30*time.Second)
				defer cancelExit()
				serviceWait(exitCtx, t, "generation-member process exit", func() bool {
					var status unix.Siginfo
					err := unix.Waitid(unix.P_PID, pid, &status, unix.WEXITED|unix.WNOWAIT|unix.WNOHANG, nil)
					if errors.Is(err, unix.EINTR) {
						return false
					}
					removeMust(t, err)
					return status.Signo != 0
				})
				cancelExit()
				if after, running := removeChildIdentity(t, pid); running || after != identity {
					t.Fatal("generation-member row's process fixture did not exit with its recorded identity")
				}
			}
			tree := removeSnapshot(t, root)
			got := Repair(t.Context(), root)
			if got.Reason != row.want {
				t.Fatalf("repair got %s, want %s", got.Reason, row.want)
			}
			switch row.binding {
			case "link", "dir", "mode":
				if got.Entry.Cause != RepairCauseBlocked || got.Entry.Leaf != "binding.json" {
					t.Fatal("repair did not identify the foreign binding")
				}
			}
			if row.want == RepairBinariesUnavailable {
				if !alive() || !maps.Equal(tree, removeSnapshot(t, root)) {
					t.Fatal("refused repair stopped a program or changed the cell")
				}
				return
			}
			if alive != nil && alive() {
				t.Fatal("verified program survived the repair")
			}
			repairCleared(t, root, before)
			if row.revision != 0 {
				want := serviceActiveRecord(t, root)
				want.Revision = row.revision
				record, kind, err := readServiceBinding(root)
				if err != nil || kind != bindingRecord || record != want {
					t.Fatal("repair left the wrong binding")
				}
				if !row.generationMember {
					if reached, err := repairStart(t, root); !reached || err != ServiceExecFailed {
						t.Fatal("start did not accept the repaired binding")
					}
				}
			}
		})
	}
}

// repairPostmasterOnly stamps the synthetic child with its observed Linux start
// epoch. The PID file alone gives no authority to signal it.
func repairPostmasterOnly(t *testing.T, root string, pid int) {
	t.Helper()
	identity, alive := removeChildIdentity(t, pid)
	if !alive {
		t.Fatal("postmaster-only child did not start")
	}
	start, err := strconv.ParseUint(identity[strings.LastIndexByte(identity, ':')+1:], 10, 64)
	removeMust(t, err)
	var boot, frequency uint64
	for line := range strings.SplitSeq(string(fixtureBytes(t, "/proc/stat")), "\n") {
		if value, ok := strings.CutPrefix(line, "btime "); ok {
			boot, err = strconv.ParseUint(value, 10, 64)
			removeMust(t, err)
			break
		}
	}
	auxv := fixtureBytes(t, "/proc/self/auxv")
	for offset := 0; offset+16 <= len(auxv); offset += 16 {
		if binary.NativeEndian.Uint64(auxv[offset:]) == 17 { // AT_CLKTCK
			frequency = binary.NativeEndian.Uint64(auxv[offset+8:])
			break
		}
	}
	if boot == 0 || frequency == 0 {
		t.Fatal("could not observe the postmaster-only child's start epoch")
	}
	removeWrite(t, root, "pg/postmaster.pid", fmt.Appendf(nil, "%d\n%s\n%d\n", pid, filepath.Join(root, "pg"), boot+start/frequency))
}

func TestRepairAsksForStopProgramsOnlyOnEvidence(t *testing.T) {
	for _, name := range []string{"dead", "foreign_pid", "postmaster_only", "postmaster_real"} {
		t.Run(name, func(t *testing.T) {
			root := repairFixture(t)
			repairFault(t, root, "running", true)
			pid := 2147483647
			if name != "dead" {
				pid = removeChild(t)
			}
			if name == "postmaster_only" || name == "postmaster_real" {
				repairPostmasterOnly(t, root, pid)
			} else {
				removeProcess(t, root, "server", pid, "mismatched-start")
			}
			cell, err := localcell.New(localcell.Config{Root: root})
			removeMust(t, err)
			calls := 0
			var binaries localcell.Binaries
			var lookupErr error
			result := cell.RepairFault(t.Context(), localcell.FaultRepairOptions{
				InstallationID: removeID,
				Binaries: func(ctx context.Context, d localcell.ServiceDescriptor) (localcell.Binaries, error) {
					calls++
					if name == "postmaster_real" {
						binaries, lookupErr = repairBinaries(ctx, root, removeID, d)
						return binaries, lookupErr
					}
					return localcell.Binaries{}, errors.New("fixture cannot supply stop programs")
				},
			})
			expected := localcell.FaultRepaired
			wantCalls := 0
			switch name {
			case "foreign_pid":
				// Program selection ignores an unrelated PID. The later stop
				// proof still refuses a live process that fails identification.
				expected = localcell.FaultNotStopped
			case "postmaster_only":
				expected, wantCalls = localcell.FaultBinariesUnavailable, 1
			case "postmaster_real":
				expected, wantCalls = localcell.FaultNotStopped, 1
				base := filepath.Join(root, "payload", serviceActiveRecord(t, root).Generation)
				want := localcell.Binaries{
					PostgresDir: filepath.Join(base, "postgresql", "postgresql", "bin"),
					Server:      filepath.Join(base, "server", "server", "witself-server"),
					Worker:      filepath.Join(base, "worker", "worker", "witself-worker"),
				}
				if lookupErr != nil || binaries != want {
					t.Fatal("real repair lookup did not supply the activated generation's stop programs")
				}
				wantResult := localcell.FaultRepair{Reason: expected, DesiredState: "running", Marked: true, MayHaveChanged: true, StepsTaken: true}
				if result != wantResult {
					t.Fatalf("postmaster-only repair returned %+v, want %+v", result, wantResult)
				}
			}
			if result.Reason != expected || calls != wantCalls {
				t.Fatalf("repair got %s with %d lookups", result.Reason, calls)
			}
			if name != "dead" {
				if _, alive := removeChildIdentity(t, pid); !alive {
					t.Fatal("repair signalled a process without verified programs")
				}
			}
		})
	}
}

func TestRepairNoHost(t *testing.T) {
	repair := func(t *testing.T, ctx context.Context, root string) RepairResult {
		t.Helper()
		names := [...]string{".owner.lock", ".service-host.lock", "run/operation.lock"}
		var locks [len(names)]*os.File
		for i, name := range names {
			path := filepath.Join(root, name)
			info, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil || !info.Mode().IsRegular() {
				t.Fatalf("cannot inspect fixture lock %s before repair", name)
			}
			file, err := os.Open(path)
			if err != nil {
				t.Fatalf("cannot open fixture lock %s before repair", name)
			}
			defer func() { _ = file.Close() }()
			locks[i] = file
		}

		got := Repair(ctx, root)

		for i, name := range names {
			path := filepath.Join(root, name)
			entry, err := os.Lstat(path)
			file := locks[i]
			if file == nil {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("fixture lock %s did not stay absent", name)
				}
				continue
			}
			if err != nil || !entry.Mode().IsRegular() {
				t.Fatalf("fixture lock %s did not stay a regular file", name)
			}
			held, heldErr := file.Stat()
			current, currentErr := os.Stat(path)
			if heldErr != nil || currentErr != nil || !os.SameFile(held, current) {
				t.Fatalf("fixture lock %s changed identity", name)
			}
			var stat unix.Stat_t
			if err := unix.Fstat(int(file.Fd()), &stat); err != nil || stat.Nlink < 1 {
				t.Fatalf("fixture lock %s did not keep a link", name)
			}
		}
		return got
	}
	for _, desired := range []string{"running", "stopped"} {
		for _, registration := range []RepairRegistration{RepairUnregistered, RepairRegistered, RepairRegistrationUnreadable} {
			t.Run(desired+"_"+string(registration), func(t *testing.T) {
				root := repairFixture(t)
				before := repairFault(t, root, desired, true)
				want := RepairResult{
					Reason: RepairRepaired, InstallationID: removeID, DesiredState: desired, Marked: true,
					MayHaveChanged: true, StepsTaken: true, Registration: registration,
					Entry: RepairEntry{State: RepairEntryRight},
				}
				switch registration {
				case RepairRegistered:
					repairRecorded(t, root)
					want.Unit = removeUnit
				case RepairRegistrationUnreadable:
					removeWrite(t, root, registrationRecord, []byte("damaged"))
				}
				tree := removeSnapshot(t, root)
				if got := repair(t, t.Context(), root); got != want {
					t.Fatalf("result = %+v", got)
				}
				repairCleared(t, root, before)
				// Everything else, the data directory included, is as it was.
				after := removeSnapshot(t, root)
				for _, name := range []string{removeDescriptor, "service/boot.json", "journal/operations.jsonl", "manifest.json"} {
					delete(tree, filepath.Join(root, name))
					delete(after, filepath.Join(root, name))
				}
				if !maps.Equal(tree, after) {
					t.Fatal("the repair changed more than its records")
				}
				state, err := Status(t.Context(), root)
				if err != nil || state.State != "stopped" {
					t.Fatal("the repaired cell is not reported as stopped")
				}
				want.Reason, want.Marked, want.MayHaveChanged, want.StepsTaken = RepairNone, false, false, false
				tree = removeSnapshot(t, root)
				if got := repair(t, t.Context(), root); got != want || !maps.Equal(tree, removeSnapshot(t, root)) {
					t.Fatal("a second repair changed the cell or misreports it")
				}
				if registration == RepairRegistrationUnreadable {
					return
				}
				// start accepts the repaired cell and requests running itself.
				repaired := serviceDescriptor(t, root)
				repaired.DesiredState, repaired.Revision = "running", repaired.Revision+1
				if reached, err := repairStart(t, root); !reached || err != ServiceExecFailed || !reflect.DeepEqual(serviceDescriptor(t, root), repaired) {
					t.Fatal("start did not accept the repaired cell")
				}
			})
		}
	}

	// A recorded program that still runs is stopped only while the installed
	// programs are the verified ones.
	for _, tc := range []struct {
		name   string
		change func(*testing.T, string)
		reason RepairReason
	}{
		{"live_verified", nil, RepairRepaired},
		{"live_changed_program", func(t *testing.T, root string) {
			program := filepath.Join(root, "payload", serviceActiveRecord(t, root).Generation, "postgresql/postgresql/bin/pg_ctl")
			info, err := os.Stat(program)
			removeMust(t, err)
			removeMust(t, os.Chmod(program, 0o700))
			removeMust(t, os.WriteFile(program, []byte("Fixture"), 0o700))
			removeMust(t, os.Chmod(program, info.Mode()))
		}, RepairBinariesUnavailable},
		{"live_other_generation", func(t *testing.T, root string) {
			d := serviceDescriptor(t, root)
			d.Payload.Host = removeOtherPayload(root).Host
			d.Payload.Generation = removeOtherGeneration
			removeJSON(t, root, removeDescriptor, d)
		}, RepairRepaired},
		{"live_other_generation_no_binding", func(t *testing.T, root string) {
			d := serviceDescriptor(t, root)
			removeDescribe(t, d, removeOtherPayload(root))
			repairEntryGone(t, root, repairBinding)
		}, RepairBinariesUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := repairFixture(t)
			repairFault(t, root, "running", true)
			if tc.change != nil {
				tc.change(t, root)
			}
			before, pid := serviceDescriptor(t, root), removeChild(t)
			start, alive := removeChildIdentity(t, pid)
			if !alive {
				t.Fatal("the synthetic program did not start")
			}
			removeProcess(t, root, "server", pid, start)
			tree := removeSnapshot(t, root)
			got := repair(t, t.Context(), root)
			if got.Reason != tc.reason {
				t.Fatalf("result = %s, want %s", got.Reason, tc.reason)
			}
			_, alive = removeChildIdentity(t, pid)
			if tc.reason == RepairRepaired {
				if alive {
					t.Fatal("the recorded program survived the repair")
				}
				repairCleared(t, root, before)
				return
			}
			if !alive || got.MayHaveChanged || !maps.Equal(tree, removeSnapshot(t, root)) {
				t.Fatal("unverified programs led to a signal or a write")
			}
		})
	}

	// A cancelled repair verifies no program and changes nothing.
	t.Run("live_cancelled", func(t *testing.T) {
		root := repairFixture(t)
		repairFault(t, root, "running", true)
		pid := removeChild(t)
		start, _ := removeChildIdentity(t, pid)
		removeProcess(t, root, "server", pid, start)
		tree := removeSnapshot(t, root)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		want := RepairResult{Reason: RepairNotStopped, InstallationID: removeID, DesiredState: "running", Marked: true, Registration: RepairUnregistered}
		if got := repair(t, ctx, root); got != want || !maps.Equal(tree, removeSnapshot(t, root)) {
			t.Fatalf("result = %+v, or the refusal changed the cell", got)
		}
		if _, alive := removeChildIdentity(t, pid); !alive {
			t.Fatal("a cancelled repair ended the recorded program")
		}
	})

	// The released start is the documented way out of a write that is not the
	// repair's own. It drops the write and requests stopped before anything else.
	for _, tc := range []struct {
		name    string
		marked  bool
		faulted bool
	}{{"pending_marked", true, true}, {"pending_failures", false, true}, {"pending_clear", false, false}} {
		t.Run(tc.name, func(t *testing.T) {
			root := repairFixture(t)
			d := repairFault(t, root, "running", tc.marked)
			if !tc.faulted {
				repairFailures(t, root, d.RepairRevision+1)
			}
			pending := d
			pending.DesiredState, pending.Revision = "stopped", d.Revision+1
			if !tc.marked && tc.faulted {
				pending.DesiredState, pending.Faulted = "running", true // the host's own mark
			}
			removeJSON(t, root, "service/transition.json", pending)
			tree := removeSnapshot(t, root)
			got := repair(t, t.Context(), root)
			if got.Reason != RepairRecordWritePending || got.Marked != tc.marked || got.Failures != (tc.faulted && !tc.marked) || got.MayHaveChanged {
				t.Fatalf("result = %+v", got)
			}
			if !maps.Equal(tree, removeSnapshot(t, root)) {
				t.Fatal("the refusal changed the cell")
			}
			reached, err := repairStart(t, root)
			if _, statErr := os.Lstat(filepath.Join(root, "service", "transition.json")); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatal("start kept the interrupted write")
			}
			settled, steps := serviceDescriptor(t, root), uint64(2) // stopped, then running
			if tc.marked {
				steps = 1
			}
			if settled.Revision != d.Revision+steps {
				t.Fatal("start wrote the service record another number of times")
			}
			if tc.marked {
				if reached || err != ServiceStateRefused || settled.DesiredState != "stopped" || !settled.Faulted {
					t.Fatal("start did not drop the write, request stopped and refuse the fault")
				}
			} else if !reached || err != ServiceExecFailed || settled.DesiredState != "running" || settled.Faulted {
				t.Fatal("start did not drop the write and go on to the host")
			}
			got = repair(t, t.Context(), root)
			if !tc.faulted {
				if got.Reason != RepairNone {
					t.Fatalf("result after start = %s", got.Reason)
				}
				return
			}
			if got.Reason != RepairRepaired || got.DesiredState != settled.DesiredState {
				t.Fatalf("result after start = %s with %s", got.Reason, got.DesiredState)
			}
			repairCleared(t, root, settled)
		})
	}
	// A first write that was cut leaves only its copy. The same start replaces it.
	t.Run("pending_no_record", func(t *testing.T) {
		root := repairFixture(t)
		removeJSON(t, root, "service/transition.json", serviceDescriptor(t, root))
		removeMust(t, os.Remove(filepath.Join(root, removeDescriptor)))
		tree := removeSnapshot(t, root)
		got := repair(t, t.Context(), root)
		if got.Reason != RepairRecordWritePending || got.Marked || got.Failures || got.MayHaveChanged || !maps.Equal(tree, removeSnapshot(t, root)) {
			t.Fatalf("result = %s, or the refusal changed the cell", got.Reason)
		}
		if reached, err := repairStart(t, root); !reached || err != ServiceExecFailed {
			t.Fatal("start did not go on to the host")
		}
		if d := serviceDescriptor(t, root); d.DesiredState != "running" || d.Faulted {
			t.Fatal("start did not record the cell as requested")
		}
		if _, err := os.Lstat(filepath.Join(root, "service", "transition.json")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("start kept the interrupted write")
		}
	})
	t.Run("maintenance_start", func(t *testing.T) {
		root := repairFixture(t)
		d := serviceDescriptor(t, root)
		d.DesiredState = "maintenance"
		removeJSON(t, root, removeDescriptor, d)
		d.Revision++
		removeJSON(t, root, "service/transition.json", d)
		type entryState struct {
			entry   removeEntry
			modTime time.Time
		}
		snapshot := func() map[string]entryState {
			entries := removeSnapshot(t, root)
			tree := make(map[string]entryState, len(entries))
			for path, entry := range entries {
				info, err := os.Lstat(path)
				if err != nil {
					t.Fatal("cannot read a fixture entry's modification time")
				}
				tree[path] = entryState{entry, info.ModTime()}
			}
			return tree
		}
		before := snapshot()
		if got := repair(t, t.Context(), root); got.Reason != RepairMaintenance || got.MayHaveChanged {
			t.Fatalf("result = %s", got.Reason)
		}
		if !maps.Equal(before, snapshot()) {
			t.Fatal("repair modified the installation under maintenance")
		}
		if reached, err := repairStart(t, root); reached || err != ServiceStateRefused {
			t.Fatal("start did not refuse a record under maintenance")
		}
		if _, err := os.Lstat(filepath.Join(root, "service", "transition.json")); err != nil {
			t.Fatal("start dropped a write under maintenance")
		}
	})

	for _, name := range []string{"relative", "missing", "empty", "damaged"} {
		t.Run("no_installation_"+name, func(t *testing.T) {
			t.Setenv("WITSELF_RUNTIME", "local")
			parent := t.TempDir()
			root := filepath.Join(parent, "cell")
			switch name {
			case "relative":
				t.Chdir(parent)
				root = "cell"
			case "empty":
				removeMust(t, os.Mkdir(root, 0o700))
			case "damaged":
				removeWrite(t, root, removeMarker, []byte("{}"))
			}
			tree := removeSnapshot(t, parent)
			got := repair(t, t.Context(), root)
			if got != (RepairResult{Reason: RepairStateUnreadable, Record: "installation"}) || !maps.Equal(tree, removeSnapshot(t, parent)) {
				t.Fatal("a path without an installation was accepted or changed")
			}
		})
	}
}

// Whoever holds a lock keeps it. A held host lock is a running host only when
// its control socket answers an authenticated request.
func TestRepairBusy(t *testing.T) {
	repair := func(t *testing.T, ctx context.Context, root string) RepairResult {
		t.Helper()
		names := [...]string{".owner.lock", ".service-host.lock", "run/operation.lock"}
		var locks [len(names)]*os.File
		for i, name := range names {
			path := filepath.Join(root, name)
			info, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil || !info.Mode().IsRegular() {
				t.Fatalf("cannot inspect fixture lock %s before repair", name)
			}
			file, err := os.Open(path)
			if err != nil {
				t.Fatalf("cannot open fixture lock %s before repair", name)
			}
			defer func() { _ = file.Close() }()
			locks[i] = file
		}

		got := Repair(ctx, root)

		for i, name := range names {
			path := filepath.Join(root, name)
			entry, err := os.Lstat(path)
			file := locks[i]
			if file == nil {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("fixture lock %s did not stay absent", name)
				}
				continue
			}
			if err != nil || !entry.Mode().IsRegular() {
				t.Fatalf("fixture lock %s did not stay a regular file", name)
			}
			held, heldErr := file.Stat()
			current, currentErr := os.Stat(path)
			if heldErr != nil || currentErr != nil || !os.SameFile(held, current) {
				t.Fatalf("fixture lock %s changed identity", name)
			}
			var stat unix.Stat_t
			if err := unix.Fstat(int(file.Fd()), &stat); err != nil || stat.Nlink < 1 {
				t.Fatalf("fixture lock %s did not keep a link", name)
			}
		}
		return got
	}
	for _, name := range []string{"owner", "operation", "host_silent"} {
		t.Run(name, func(t *testing.T) {
			root := repairFixture(t)
			repairFault(t, root, "running", true)
			switch name {
			case "owner":
				removeHeld(t, root, ".owner.lock")
			case "operation":
				removeHeld(t, filepath.Join(root, "run"), "operation.lock")
			default:
				removeHeld(t, root, ".service-host.lock")
			}
			tree := removeSnapshot(t, root)
			got := repair(t, t.Context(), root)
			if got.Reason != RepairBusy || got.MayHaveChanged || !maps.Equal(tree, removeSnapshot(t, root)) {
				t.Fatalf("result = %s, or the refusal changed the cell", got.Reason)
			}
		})
	}
	for _, tc := range []struct {
		name     string
		status   int
		recorded bool
		reason   RepairReason
	}{
		{"host_foreground", http.StatusOK, false, RepairHostRunning},
		{"host_registered", http.StatusOK, true, RepairHostRunning},
		{"host_deferred", http.StatusAccepted, false, RepairHostRunning},
		{"host_refuses", http.StatusUnauthorized, false, RepairBusy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := repairFixture(t)
			repairFault(t, root, "running", true)
			unit := ""
			if tc.recorded {
				repairRecorded(t, root)
				unit = removeUnit
			}
			asked := repairControl(t, root, tc.status)
			removeHeld(t, root, ".service-host.lock")
			files := func() map[string]removeEntry { return removeSnapshot(t, root) }
			tree := files()
			got := repair(t, t.Context(), root)
			if got.Reason != tc.reason || got.Unit != unit || got.MayHaveChanged || !maps.Equal(tree, files()) {
				t.Fatalf("result = %s, or the refusal changed the cell", got.Reason)
			}
			if !slices.Equal(asked(), []string{"/observe"}) {
				t.Fatal("the host was asked for anything but one observation")
			}
		})
	}
}

// repairControl answers on the cell's control socket as a host does.
func repairControl(t *testing.T, root string, status int) func() []string {
	t.Helper()
	path := filepath.Join(root, "service", "control.sock")
	listener, err := net.Listen("unix", path)
	if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) {
		t.Skip("NOT RUN: this host permits no Unix socket")
	}
	removeMust(t, err)
	removeMust(t, os.Chmod(path, 0o600))
	secret := string(fixtureBytes(t, filepath.Join(root, "service", "control.secret")))
	paths := make(chan string, 8)
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths <- r.URL.Path
		if r.Header.Get("Authorization") != "Bearer "+secret {
			status = http.StatusUnauthorized
		}
		w.WriteHeader(status)
		if status == http.StatusOK {
			_ = json.NewEncoder(w).Encode(localcell.ServiceStatus{DesiredState: "running", State: "faulted"})
		}
	})}
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(listener) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		removeMust(t, server.Shutdown(ctx))
		<-done
	})
	return func() []string {
		var asked []string
		for {
			select {
			case path := <-paths:
				asked = append(asked, path)
			default:
				return asked
			}
		}
	}
}

// The closed names of the engine and of this package are the same.
func TestRepairReasonNames(t *testing.T) {
	for engine, public := range map[localcell.FaultRepairReason]RepairReason{
		localcell.FaultRepaired: RepairRepaired, localcell.FaultNone: RepairNone,
		localcell.FaultRecordWritePending: RepairRecordWritePending, localcell.FaultBusy: RepairBusy,
		localcell.FaultHostRunning: RepairHostRunning, localcell.FaultMaintenance: RepairMaintenance,
		localcell.FaultOperationOpen: RepairOperationOpen, localcell.FaultStateUnreadable: RepairStateUnreadable,
		localcell.FaultBinariesUnavailable: RepairBinariesUnavailable, localcell.FaultNotStopped: RepairNotStopped,
		localcell.FaultWriteFailed: RepairWriteFailed,
	} {
		if fmt.Sprint(engine) != fmt.Sprint(public) {
			t.Errorf("%s and %s differ", engine, public)
		}
	}
}
