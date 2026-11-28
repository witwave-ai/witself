//go:build linux || darwin || windows

package localcell

import (
	"errors"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func hintCell(t *testing.T) *Cell {
	t.Helper()
	c := locklessDirs(t, locklessRoot(t), "journal")
	locklessLock(t, c, ".owner.lock", false)
	return c
}

func TestCheckpointInspectJournalHint(t *testing.T) {
	begin := repairRecord(t, "checkpoint", "operation", "started")
	deleting := repairRecord(t, "checkpoint_delete", "operation", "started")
	foreign := repairRecord(t, "stop", "operation", "started")
	closed := begin + repairRecord(t, "checkpoint", "operation", "done")
	closedStop := foreign + repairRecord(t, "stop", "operation", "done")
	copyStep := repairRecord(t, "checkpoint", "copy", "started")
	remove := strings.TrimSuffix(repairRecord(t, "checkpoint_delete", "remove", "started"), "\n")
	pad := strings.Repeat("\x00", 131072)
	long, _, _ := strings.Cut(begin, `"at":`)
	long += `"at":"` + strings.Repeat("x", 60000)
	inspect, settle := hintCell(t), hintCell(t)
	// The two cells receive identical bytes. Inspect never needs the write hold.
	check := func(t *testing.T, data, kind string) {
		t.Helper()
		repairSeed(t, inspect, data)
		repairSeed(t, settle, data)
		before := checkpointTreeState(t, inspect)
		obs, err := inspect.Inspect(t.Context())
		if !maps.Equal(before, checkpointTreeState(t, inspect)) {
			t.Fatal("inspect changed the checkpoint root")
		}
		hint := obs.CheckpointJournalRepairSuggested
		if kind == "invalid" && hint {
			t.Fatal("inspect advertised repair for an unreadable or invalid journal")
		}
		if (err != nil) != (kind == "invalid") {
			t.Fatal("inspect changed a released read refusal")
		}
		switch kind {
		case "cut":
			if !hint {
				t.Fatal("inspect omitted the compatible checkpoint tail hint")
			}
		case "closed-stop":
			if !hint {
				t.Fatal("inspect rejected closed lifecycle history")
			}
		case "clean", "clean-foreign":
			if hint {
				t.Fatal("inspect advertised repair without a torn suffix")
			}
		case "prefix":
			if hint {
				t.Fatal("inspect ignored the committed journal prefix")
			}
		case "header":
			if hint {
				t.Fatal("inspect accepted a foreign checkpoint writer header")
			}
		}
		status, err := settle.RepairCheckpointJournal(t.Context())
		wantBytes := data
		switch kind {
		case "cut", "closed-stop":
			wantBytes = data[:strings.LastIndexByte(data, '\n')+1]
			if err != nil {
				t.Fatal("inspect diverged from the repair journal classifier")
			}
			if status != CheckpointJournalTailDiscarded {
				t.Fatal("inspect diverged from the repair journal classifier")
			}
		case "clean":
			if err != nil {
				t.Fatal("inspect diverged from the repair journal classifier")
			}
			if status != CheckpointJournalClean {
				t.Fatal("inspect diverged from the repair journal classifier")
			}
		case "header", "prefix", "clean-foreign":
			if !errors.Is(err, errCheckpointState) {
				t.Fatal("inspect diverged from the repair journal classifier")
			}
		case "invalid":
			if ClassifyCheckpointFailure(err).Class != "local_checkpoint_operation_failed" {
				t.Fatal("inspect diverged from the repair journal classifier")
			}
		}
		if string(retainedRead(t, settle, repairLog)) != wantBytes {
			t.Fatal("inspect diverged from the repair journal classifier")
		}
	}
	for _, row := range []struct{ name, prefix, record string }{
		{"first", "", begin}, {"pending", begin, copyStep}, {"closed", closed, deleting},
	} {
		complete, partial := strings.TrimSuffix(row.record, "\n"), row.record[:19]
		for _, suffix := range []struct{ name, bytes string }{
			{"partial", partial}, {"zero", "\x00"}, {"complete", complete}, {"fill", pad}, {"partial-fill", partial + pad}, {"complete-fill", complete + pad},
		} {
			t.Run(row.name+"/"+suffix.name, func(t *testing.T) { check(t, row.prefix+suffix.bytes, "cut") })
		}
	}
	for _, row := range []struct{ name, bytes, kind string }{
		{"empty", "", "clean"}, {"closed-checkpoint", closed, "clean"}, {"pending-checkpoint", begin, "clean"}, {"clean-foreign", foreign, "clean-foreign"},
		{"closed-lifecycle", closedStop, "clean"}, {"closed-lifecycle-begin", closedStop + strings.TrimSuffix(begin, "\n"), "closed-stop"},
		{"delete-remove", deleting + remove, "cut"}, {"delete-close", deleting + strings.TrimSuffix(repairRecord(t, "checkpoint_delete", "operation", "done"), "\n"), "cut"},
		{"sub-limit-partial", long, "cut"}, {"sub-limit-full", long + `"}`, "cut"},
		{"scalar", "42", "header"}, {"unrelated", `{"unrelated":`, "header"}, {"foreign-header", closed + strings.TrimSuffix(foreign, "\n"), "header"},
		{"conflict", begin + remove, "header"}, {"second-begin", begin + strings.TrimSuffix(begin, "\n"), "header"},
		{"foreign-pending", foreign + "{", "prefix"}, {"revert-stop", begin + repairRecord(t, "checkpoint", "revert_stop", "started") + "{", "prefix"},
		{"unknown", repairRecord(t, "other", "operation", "started") + "{", "invalid"}, {"bad-line", "{\n{", "invalid"},
		{"bad-fill", "{" + pad + "x", "invalid"}, {"two-values", begin + "{}{}", "invalid"}, {"whitespace", " ", "invalid"},
		{"at-limit", long + strings.Repeat("x", 65536-len(long)), "invalid"}, {"over-limit", strings.Repeat("x", 65537), "invalid"},
	} {
		t.Run(row.name, func(t *testing.T) { check(t, row.bytes, row.kind) })
	}
	// CI's result checker admits only plain characters in a test name.
	for name, from := range map[string]string{"brace": "{", "zero": "0"} {
		t.Run("observation/"+name, func(t *testing.T) {
			c := hintCell(t)
			repairSeed(t, c, from)
			c.inspectCheckpointListing = func(string) { repairSeed(t, c, map[string]string{"{": "0", "0": "{"}[from]) }
			obs, err := c.Inspect(t.Context())
			if err != nil {
				t.Fatal("inspect changed a released read refusal")
			}
			if obs.CheckpointJournalRepairSuggested != (from == "{") {
				t.Fatal("inspect classified a later journal observation")
			}
		})
	}
	t.Run("targets", checkpointHintTargets)
	t.Run("harness", checkpointHintHarness)
	t.Run("observed-guards", checkpointHintGuards)
	t.Run("source", checkpointHintSource)
}

func checkpointHintGuards(t *testing.T) {
	live := signalSafetyChild(t)
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestProcessIdentityHelperProcess$", "--", "localcell-process-helper")
	child.Env = []string{}
	if child.Run() != nil {
		t.Fatal("cannot reap fixture child")
	}
	dead := ProcessRecord{PID: child.ProcessState.Pid(), StartTime: "exited"}
	for _, name := range strings.Fields("no-file no-dir owner-busy run-busy corrupt-busy lockless-listed lockless-unowned cleanup masked-cleanup bad-manifest bad-component regular-file-tmp live live-worker live-postgres mismatch dead pid-live pid-dead pid-malformed pid-unreadable fence bad-fence") {
		t.Run(name, func(t *testing.T) {
			c, m := unitCell(t)
			locklessLock(t, c, ".owner.lock", false)
			repairSeed(t, c, "{")
			var listed Inspection
			switch name {
			case "no-file", "no-dir":
				path := map[string]string{"no-file": repairLog, "no-dir": "journal"}[name]
				if os.RemoveAll(c.path(path)) != nil {
					t.Fatal("cannot prepare absent journal fixture")
				}
			case "corrupt-busy", "owner-busy", "run-busy":
				if name == "corrupt-busy" {
					repairSeed(t, c, "{\n{")
				}
				locklessLock(t, c, map[bool]string{true: "run/operation.lock", false: ".owner.lock"}[name == "run-busy"], true)
			case "lockless-listed", "lockless-unowned":
				if os.Remove(c.path(".owner.lock")) != nil {
					t.Fatal("cannot prepare missing owner lock")
				}
				if name == "lockless-unowned" {
					locklessDirs(t, c, "recovery")
				}
			case "cleanup", "masked-cleanup":
				m.Cleanup = &journalEntry{Operation: "remove", Step: "runtime_cleanup", State: "started", At: m.CreatedAt}
				if writeAtomic(c.path("manifest.json"), m, nil) != nil {
					t.Fatal("cannot prepare manifest cleanup")
				}
				if name == "masked-cleanup" {
					repairSeed(t, c, repairRecord(t, "checkpoint", "operation", "started")+"{")
				}
			case "bad-manifest", "bad-component":
				checkpointWrite(t, c, map[string]string{"bad-manifest": "manifest.json", "bad-component": "run/server.json"}[name], "{}")
			case "regular-file-tmp":
				if os.Remove(c.path("tmp")) != nil {
					t.Fatal("cannot prepare refused layout fixture")
				}
				checkpointWrite(t, c, "tmp", "file")
			case "live", "live-worker", "live-postgres", "mismatch", "dead":
				rec := live
				component := "server"
				switch name {
				case "live-worker", "live-postgres":
					rec = signalSafetyChild(t)
					component = strings.TrimPrefix(name, "live-")
				case "dead":
					rec = dead
				case "mismatch":
					rec.StartTime = "other"
				}
				rec.Root, rec.Component = c.cfg.Root, component
				if writeAtomic(c.path("run", component+".json"), rec, nil) != nil {
					t.Fatal("cannot prepare component record")
				}
			case "pid-unreadable":
				locklessDirs(t, c, "pg")
				listed = checkpointInspectState(t, c, "listed")
				if !listed.CheckpointJournalRepairSuggested {
					t.Fatal("missing pid file did not establish an eligible control")
				}
				locklessDirs(t, c, "pg/postmaster.pid")
			case "pid-live", "pid-dead", "pid-malformed":
				locklessDirs(t, c, "pg")
				line := strconv.Itoa(map[bool]int{true: live.PID, false: dead.PID}[name == "pid-live"])
				if name == "pid-malformed" {
					line = "invalid"
				}
				checkpointWrite(t, c, "pg/postmaster.pid", line+"\n"+c.path("pg")+"\n1\n")
			case "fence":
				updateTestFence(t, c)
			case "bad-fence":
				checkpointWrite(t, c, "journal/maintenance.json", "{")
			}
			before := checkpointTreeState(t, c)
			obs, err := c.Inspect(t.Context())
			hint := obs.CheckpointJournalRepairSuggested
			if !maps.Equal(before, checkpointTreeState(t, c)) {
				t.Fatal("inspect changed the checkpoint root")
			}
			if (err != nil) != (name == "bad-manifest" || name == "bad-component" || name == "corrupt-busy" || name == "regular-file-tmp") {
				t.Fatal("inspect changed a released read refusal")
			}
			switch {
			case name == "fence" || name == "bad-fence":
				if !hint {
					t.Fatal("inspect turned journal advice into repair admission")
				}
				if _, err := c.RepairCheckpointJournal(t.Context()); !errors.Is(err, errMaintenanceFenceActive) {
					t.Fatal("repair did not recheck the observed cell")
				}
				if err := os.Remove(c.path("journal", "maintenance.json")); err != nil {
					t.Fatal("cannot release the fixture maintenance fence")
				}
				status, err := c.RepairCheckpointJournal(t.Context())
				if err != nil {
					t.Fatal("repair did not recheck the observed cell")
				}
				if status != CheckpointJournalTailDiscarded {
					t.Fatal("repair reported a stale journal disposition")
				}
			case name == "dead" && !hint:
				t.Fatal("inspect treated an exited component as live")
			case (name == "live" || name == "mismatch") && hint:
				t.Fatal("inspect advertised repair with a live component")
			case name == "live-worker" && hint:
				t.Fatal("inspect advertised repair with a live worker")
			case name == "live-postgres" && hint:
				t.Fatal("inspect advertised repair with live PostgreSQL")
			case name == "pid-unreadable":
				if hint {
					t.Fatal("inspect treated an unreadable pid file as absent")
				}
				listed.CheckpointJournalRepairSuggested = false
				if !reflect.DeepEqual(obs, listed) {
					t.Fatal("unreadable pid file changed other inspection fields")
				}
			case strings.HasPrefix(name, "pid-") && hint:
				t.Fatal("inspect lost the observed postmaster file")
			case strings.HasSuffix(name, "cleanup") && hint:
				t.Fatal("inspect advertised repair during manifest cleanup")
			case name == "lockless-listed" && hint:
				t.Fatal("inspect advertised repair for a merely listed lockless root")
			case (strings.HasSuffix(name, "busy") || name == "lockless-unowned") && hint:
				t.Fatal("inspect advertised repair without operation ownership")
			case err != nil && hint:
				t.Fatal("inspect exposed a hint from a rejected observation")
			case strings.HasPrefix(name, "no-") && hint:
				t.Fatal("inspect advertised repair without a torn suffix")
			}
		})
	}
}

func checkpointHintHarness(t *testing.T) {
	// Compare the entire harness encoding for both values of the internal bit.
	for _, status := range []bool{false, true} {
		encode := func(hint bool) []byte {
			obs := Inspection{CheckpointJournalRepairSuggested: hint}
			if status {
				return drillJSON(t, Status{Inspection: obs})
			}
			return drillJSON(t, obs)
		}
		if string(encode(true)) != string(encode(false)) {
			t.Fatal("inspect exposed the hint projection in harness JSON")
		}
	}
}

// Count calls in the synchronous read path, including nested expressions. A
// second open that returns identical bytes cannot be detected by the disk rows.
func checkpointHintSource(t *testing.T) {
	calls := func(file, function string) map[string]int {
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal("cannot parse journal inspection source")
		}
		count := map[string]int{}
		for _, call := range locklessAllCalls(maintenanceControlFunction(f, function)) {
			count[types.ExprString(call.Fun)]++
			count[types.ExprString(call)]++
		}
		return count
	}
	inspect, read := calls("lifecycle.go", "Inspect"), calls("files.go", "readJournal")
	if inspect["c.observePostmaster"] != 1 {
		t.Fatal("inspect must observe the postmaster pid file exactly once")
	}
	if inspect["c.postmaster"] != 0 {
		t.Fatal("inspect called the postmaster wrapper")
	}
	if inspect["c.readJournal"] != 1 || read["openRegular"] != 1 || read["parseJournalFile"] != 1 {
		t.Fatal("inspect re-read the journal to produce the hint")
	}
	if inspect["acquireLock"] != 1 || inspect["acquireLock(ctx, c.cfg.Root, false)"] != 1 {
		t.Fatal("inspect changed its operation lock acquisition")
	}
	parse := calls("files.go", "parseJournalFile")
	if parse["checkpointTailCompatible"] != 1 || parse["checkpointLeftover"] != 1 || calls("checkpoint_journal_repair.go", "settleCheckpointJournal")["parseJournalFile"] != 1 {
		t.Fatal("inspect forked the repair eligibility predicate")
	}
}

// CheckpointHintLiveFixture starts a matched server after the released CLI has inspected the torn cell.
func CheckpointHintLiveFixture(t *testing.T) (root string, start func()) {
	t.Helper()
	c := locklessDirs(t, hintCell(t), "run")
	repairSeed(t, c, "{")
	return c.cfg.Root, func() {
		child := signalSafetyChild(t)
		child.Root, child.Component = c.cfg.Root, "server"
		if writeAtomic(c.path("run", "server.json"), child, nil) != nil {
			t.Fatal("cannot publish the matched live server")
		}
	}
}
