//go:build linux

package localcell

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

var updateAttemptFixtureExpected = [...]updateExitExpectation{
	{"attempt_aaaaaaaaaaaaaaaa", "postmaster", updatePermitPermitted},
	{"attempt_bbbbbbbbbbbbbbbb", "migrator", updatePermitPermitted},
	{"attempt_cccccccccccccccc", "server", updatePermitPermitted},
	{"attempt_dddddddddddddddd", "worker", updatePermitPermitted},
}

type updateAttemptFixture struct {
	updateProgressFixture
	t       *testing.T
	intent  updatePermitIntent
	permits string
	proc    *censusFake
}

func newUpdateAttemptFixture(t *testing.T, head int) updateAttemptFixture {
	t.Helper()
	f := newUpdateProgressFixture(t)
	for _, event := range f.events[:head] {
		updateHoldCheck(t, f.append(t, event, progressTestLine(event)))
	}
	intent := updatePermitFixtureIntent()
	intent.Scope = updatePermitScope{f.scope.InstallationID, f.preparation.OperationID, f.preparation.Initial.Counter, f.preparation.Data}
	intent.Boot, intent.ParentIdentity = updateExitOldBoot, updateExitOldBoot+":10"
	return updateAttemptFixture{f, t, intent, filepath.Join(f.dir, "permits"), newUpdateAttemptCensus(t)}
}

func newUpdateAttemptCensus(t *testing.T) *censusFake {
	t.Helper()
	proc := newCensusFake()
	if self := os.Getpid(); self != censusFakeSelf {
		proc.processesByID[self] = proc.processesByID[censusFakeSelf]
		delete(proc.processesByID, censusFakeSelf)
	}
	proc.namespacePIDs = strconv.Itoa(os.Getpid())
	for pid, process := range proc.processesByID {
		if pid != 1 {
			process.real, process.effective = os.Geteuid(), os.Geteuid()
		}
	}
	var err error
	proc.namespace, err = os.Readlink("/proc/self/ns/pid")
	updateHoldCheck(t, err)
	return proc
}

func (f updateAttemptFixture) settle() updateProgressObservation {
	f.t.Helper()
	seen, _, err := f.cell.settleUpdateProgress(f.t.Context(), f.hold, updateLogObserve(f.t, f.cell), f.events[0].subject, &f.updateStore)
	updateHoldCheck(f.t, err)
	return seen
}

func (f updateAttemptFixture) record(want updateExitExpectation) updatePermitIntent {
	i := f.intent
	i.Attempt, i.Role = want.attempt, want.role
	if i.Role == updatePGPermitRole(false) {
		i.Number = 1
	}
	return i
}

func (f updateAttemptFixture) write(i updatePermitIntent, state updatePermitState) string {
	f.t.Helper()
	files := updatePermitFixtureRecords(f.t, i)
	for n := range files {
		if int(state)-int(updatePermitIntentOnly) < n {
			files[n] = nil
		}
	}
	return f.writeRaw(i.Attempt, files)
}

func (f updateAttemptFixture) writeRaw(attempt string, files [3][]byte) string {
	f.t.Helper()
	dir := filepath.Join(f.permits, attempt)
	updateHoldCheck(f.t, os.MkdirAll(dir, 0o700))
	for n, raw := range files {
		path := filepath.Join(dir, updatePermitFiles[n])
		if raw == nil {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				updateHoldCheck(f.t, err)
			}
			continue
		}
		updateHoldCheck(f.t, os.WriteFile(path, raw, 0o600))
	}
	return dir
}

func (f updateAttemptFixture) required(count int) {
	f.t.Helper()
	for _, want := range updateAttemptFixtureExpected[:count] {
		f.write(f.record(want), updatePermitPermitted)
	}
}

func (f updateAttemptFixture) read(seen updateProgressObservation, committed bool) (updateAttemptFacts, error) {
	f.t.Helper()
	before := updatePermitTree(f.t, f.cell.cfg.Root)
	got, err := f.readUpdateAttemptsWith(f.t.Context(), f.events[0].subject, seen, committed, f.proc)
	if !maps.Equal(before, updatePermitTree(f.t, f.cell.cfg.Root)) {
		f.t.Fatal("passive attempt read changed the protected tree")
	}
	return got, err
}

func assertUpdateAttemptExpected(t *testing.T, got updateAttemptFacts, err error, count int) {
	t.Helper()
	updateHoldCheck(t, err)
	if !slices.Equal(got.expected, updateAttemptFixtureExpected[:count]) {
		t.Fatalf("independent expectations differ at count %d", count)
	}
}

func assertUpdateAttemptFailure(t *testing.T, got updateAttemptFacts, err error, attempt string, failure updateExitState) {
	t.Helper()
	if err == nil || got.attempt != attempt || got.failure != failure {
		t.Fatalf("attempt reading did not refuse with the expected diagnostic: err present=%t, attempt matches=%t, failure=%d", err != nil, got.attempt == attempt, got.failure)
	}
	if !reflect.DeepEqual(got, updateAttemptFacts{attempt: attempt, failure: failure}) {
		t.Fatal("failed attempt reading returned usable facts")
	}
}

func TestUpdateAttemptsIndependentExpectations(t *testing.T) {
	for _, row := range []struct{ head, count int }{{10, 0}, {11, 0}, {12, 2}, {13, 2}, {14, 4}, {16, 4}, {17, 4}, {18, 4}} {
		t.Run(fmt.Sprintf("head_%d", row.head), func(t *testing.T) {
			f := newUpdateAttemptFixture(t, row.head)
			f.required(row.count)
			if row.head == 11 || row.head == 13 {
				f.write(f.record(updateAttemptFixtureExpected[row.count]), updatePermitPermitted)
			}
			got, err := f.read(f.settle(), row.head >= 17)
			assertUpdateAttemptExpected(t, got, err, row.count)
		})
	}
	for _, head := range []int{11, 13} {
		for _, cut := range []string{"proof", "event", "torn"} {
			for _, present := range []bool{false, true} {
				t.Run(fmt.Sprintf("head_%d_%s_attempts_%t", head, cut, present), func(t *testing.T) {
					f := newUpdateAttemptFixture(t, head)
					count := head - 11
					f.required(count)
					if present {
						for _, want := range updateAttemptFixtureExpected[count : count+2] {
							f.write(f.record(want), updatePermitPermitted)
						}
					}
					event := f.events[head]
					line := progressTestLine(event)
					f.seed(t, event, line, cut != "proof")
					if cut == "torn" {
						path := f.cell.path(repairLog)
						repairSeed(t, f.cell, updateLogContents(t, path)+line[:len(line)-2])
					}
					settled := f.settle()
					if settled.progress.head.revision != uint64(head) {
						t.Fatal("fixture did not retain the preceding complete head")
					}
					got, err := f.read(settled, false)
					assertUpdateAttemptExpected(t, got, err, count)
				})
			}
		}
	}
}

func TestUpdateAttemptsMissingDecodedBodies(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*updateProgressObservation)
	}{
		{"aggregate", func(v *updateProgressObservation) { v.evidence = nil }},
		{"migration", func(v *updateProgressObservation) { v.evidence[11].Migration = nil }},
		{"programs", func(v *updateProgressObservation) { v.evidence[13].Programs = nil }},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateAttemptFixture(t, 14)
			f.required(4)
			seen := f.settle()
			row.change(&seen)
			got, err := f.read(seen, false)
			assertUpdateAttemptFailure(t, got, err, "", updateExitUnknown)
		})
	}
}

func TestUpdateAttemptsIncompatibleExpectations(t *testing.T) {
	f := newUpdateAttemptFixture(t, 13)
	event := f.events[13]
	kind, body := progressTestBody(14)
	body = []byte(strings.Replace(string(body), updateAttemptFixtureExpected[3].attempt, updateAttemptFixtureExpected[1].attempt, 1))
	updateHoldCheck(t, f.appendUpdateProgress(t.Context(), event, progressTestLine(event), kind, body, updateFenceAcknowledgment{}))
	f.required(3)
	worker := f.record(updateAttemptFixtureExpected[3])
	worker.Attempt = updateAttemptFixtureExpected[1].attempt
	f.write(worker, updatePermitPermitted)
	got, err := f.read(f.settle(), false)
	assertUpdateAttemptFailure(t, got, err, worker.Attempt, updateExitUnknown)
}

func TestUpdateAttemptsRequiredRecords(t *testing.T) {
	for _, row := range []struct {
		name       string
		head, slot int
		failure    updateExitState
		change     func(updateAttemptFixture, updatePermitIntent, string)
	}{
		{"folder", 12, 0, updateExitMissingPermit, func(f updateAttemptFixture, _ updatePermitIntent, _ string) {
			updateHoldCheck(f.t, os.RemoveAll(f.permits))
		}},
		{"missing_postmaster", 12, 0, updateExitMissingPermit, func(f updateAttemptFixture, _ updatePermitIntent, path string) {
			updateHoldCheck(f.t, os.RemoveAll(path))
		}},
		{"missing_migrator", 12, 1, updateExitMissingPermit, func(f updateAttemptFixture, _ updatePermitIntent, path string) {
			updateHoldCheck(f.t, os.RemoveAll(path))
		}},
		{"missing_worker", 14, 3, updateExitMissingPermit, func(f updateAttemptFixture, _ updatePermitIntent, path string) {
			updateHoldCheck(f.t, os.RemoveAll(path))
		}},
		{"substituted_attempt", 12, 0, updateExitMissingPermit, func(f updateAttemptFixture, i updatePermitIntent, path string) {
			updateHoldCheck(f.t, os.RemoveAll(path))
			i.Attempt = "attempt_xxxxxxxxxxxxxxxx"
			f.write(i, updatePermitPermitted)
		}},
		{"wrong_role", 14, 3, updateExitMissingPermit, func(f updateAttemptFixture, i updatePermitIntent, _ string) {
			i.Role = "helper"
			f.write(i, updatePermitPermitted)
		}},
		{"below_minimum", 12, 1, updateExitMissingPermit, func(f updateAttemptFixture, i updatePermitIntent, _ string) { f.write(i, updatePermitBound) }},
		{"damaged", 14, 3, updateExitUnknown, func(f updateAttemptFixture, _ updatePermitIntent, path string) {
			updateHoldCheck(f.t, os.Remove(filepath.Join(path, "bound.json")))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateAttemptFixture(t, row.head)
			count := 2
			if row.head == 14 {
				count = 4
			}
			f.required(count)
			i := f.record(updateAttemptFixtureExpected[row.slot])
			row.change(f, i, filepath.Join(f.permits, i.Attempt))
			got, err := f.read(f.settle(), false)
			assertUpdateAttemptFailure(t, got, err, i.Attempt, row.failure)
		})
	}
}

func TestUpdateAttemptsPrelaunchInventory(t *testing.T) {
	for _, row := range []string{"absent", "empty", "bare_attempt", "temporary"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateAttemptFixture(t, 11)
			switch row {
			case "empty":
				updateHoldCheck(t, os.Mkdir(f.permits, 0o700))
			case "bare_attempt", "temporary":
				dir := f.write(f.intent, updatePermitNone)
				if row == "temporary" {
					updateHoldCheck(t, os.WriteFile(filepath.Join(dir, ".pending-1"), make([]byte, 4096), 0o600))
				}
			}
			got, err := f.read(f.settle(), false)
			updateHoldCheck(t, err)
			if got.state != updateAttemptNeverLaunched || len(got.expected) != 0 || got.ordinaryLeft != 64 || got.recoveryLeft != 256 {
				t.Fatal("prelaunch inventory did not prove an empty launch schedule")
			}
		})
	}
}

func TestUpdateExitExpectationComparison(t *testing.T) {
	want := updateAttemptFixtureExpected[3]
	for _, row := range []struct {
		name    string
		change  func(*updateExitExpectation, map[string]updatePermitObservation)
		ok      bool
		attempt string
		failure updateExitState
	}{
		{"exact", func(*updateExitExpectation, map[string]updatePermitObservation) {}, true, "", updateExitUnknown},
		{"bad_attempt", func(w *updateExitExpectation, _ map[string]updatePermitObservation) { w.attempt = "bad" }, false, "", updateExitUnknown},
		{"bad_role", func(w *updateExitExpectation, _ map[string]updatePermitObservation) { w.role = "bad" }, false, "", updateExitUnknown},
		{"bad_minimum_low", func(w *updateExitExpectation, _ map[string]updatePermitObservation) { w.least = updatePermitNone }, false, "", updateExitUnknown},
		{"bad_minimum_high", func(w *updateExitExpectation, _ map[string]updatePermitObservation) {
			w.least = updatePermitPermitted + 1
		}, false, "", updateExitUnknown},
		{"absent", func(w *updateExitExpectation, p map[string]updatePermitObservation) { delete(p, w.attempt) }, false, want.attempt, updateExitMissingPermit},
		{"wrong_role", func(w *updateExitExpectation, p map[string]updatePermitObservation) {
			i := p[w.attempt]
			i.Intent.Role = "helper"
			p[w.attempt] = i
		}, false, want.attempt, updateExitMissingPermit},
		{"below_minimum", func(w *updateExitExpectation, p map[string]updatePermitObservation) {
			i := p[w.attempt]
			i.State = updatePermitBound
			p[w.attempt] = i
		}, false, want.attempt, updateExitMissingPermit},
		{"damaged_belongs_to_reader", func(w *updateExitExpectation, p map[string]updatePermitObservation) {
			p[w.attempt] = updatePermitObservation{}
		}, true, "", updateExitUnknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			exact := want
			permits := map[string]updatePermitObservation{want.attempt: {State: updatePermitPermitted, Intent: updatePermitIntent{Role: want.role}}}
			row.change(&exact, permits)
			got, ok := compareUpdateExitExpectations(permits, []updateExitExpectation{exact})
			if ok != row.ok || got != (updateExitResult{attempt: row.attempt, state: row.failure}) {
				t.Fatal("shared expectation comparator changed its refusal or damaged-record deferral")
			}
		})
	}
}

func TestUpdateAttemptsDamagedInventory(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(updateAttemptFixture, updatePermitIntent) string
	}{
		{"installation", func(f updateAttemptFixture, i updatePermitIntent) string {
			i.Scope.Installation = "foreign"
			return f.write(i, updatePermitPermitted)
		}},
		{"operation", func(f updateAttemptFixture, i updatePermitIntent) string {
			i.Scope.Operation = "foreign"
			return f.write(i, updatePermitPermitted)
		}},
		{"generation", func(f updateAttemptFixture, i updatePermitIntent) string {
			i.Scope.Generation++
			return f.write(i, updatePermitPermitted)
		}},
		{"candidate", func(f updateAttemptFixture, i updatePermitIntent) string {
			i.Scope.Candidate = "foreign"
			return f.write(i, updatePermitPermitted)
		}},
		{"binding_digest", func(f updateAttemptFixture, i updatePermitIntent) string {
			raw := updatePermitFixtureRecords(f.t, i)
			raw[1] = updatePermitTestJSON(f.t, updatePermitBinding{"wrong", 701, i.Boot + ":64"})
			raw[2] = updatePermitTestJSON(f.t, updatePermitPermission{updateProgressDigest(raw[1])})
			return f.writeRaw(i.Attempt, raw)
		}},
		{"permission_digest", func(f updateAttemptFixture, i updatePermitIntent) string {
			raw := updatePermitFixtureRecords(f.t, i)
			raw[2] = updatePermitTestJSON(f.t, updatePermitPermission{"wrong"})
			return f.writeRaw(i.Attempt, raw)
		}},
		{"binding_without_intent", func(f updateAttemptFixture, i updatePermitIntent) string {
			raw := updatePermitFixtureRecords(f.t, i)
			raw[0], raw[2] = nil, nil
			return f.writeRaw(i.Attempt, raw)
		}},
		{"permission_without_binding", func(f updateAttemptFixture, i updatePermitIntent) string {
			raw := updatePermitFixtureRecords(f.t, i)
			raw[1] = nil
			return f.writeRaw(i.Attempt, raw)
		}},
		{"malformed", func(f updateAttemptFixture, i updatePermitIntent) string {
			return f.writeRaw(i.Attempt, [3][]byte{[]byte("{broken")})
		}},
		{"extra_name", func(f updateAttemptFixture, i updatePermitIntent) string {
			dir := f.write(i, updatePermitIntentOnly)
			updateHoldCheck(f.t, os.WriteFile(filepath.Join(dir, "extra"), nil, 0o600))
			return dir
		}},
		{"two_temporaries", func(f updateAttemptFixture, i updatePermitIntent) string {
			dir := f.write(i, updatePermitIntentOnly)
			for _, name := range []string{".pending-1", ".pending-2"} {
				updateHoldCheck(f.t, os.WriteFile(filepath.Join(dir, name), nil, 0o600))
			}
			return dir
		}},
		{"temporary_after_permission", func(f updateAttemptFixture, i updatePermitIntent) string {
			dir := f.write(i, updatePermitPermitted)
			updateHoldCheck(f.t, os.WriteFile(filepath.Join(dir, ".pending-1"), nil, 0o600))
			return dir
		}},
		{"overlong_member", func(f updateAttemptFixture, i updatePermitIntent) string {
			dir := f.write(i, updatePermitNone)
			updateHoldCheck(f.t, os.WriteFile(filepath.Join(dir, ".pending-1"), make([]byte, 4097), 0o600))
			return dir
		}},
		{"invalid_attempt_name", func(f updateAttemptFixture, i updatePermitIntent) string {
			return f.writeRaw("invalid-attempt", updatePermitFixtureRecords(f.t, i))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateAttemptFixture(t, 14)
			f.required(4)
			i := f.intent
			i.Attempt, i.Role = "attempt_yyyyyyyyyyyyyyyy", "helper"
			dir := row.change(f, i)
			attempt := filepath.Base(dir)
			if row.name == "invalid_attempt_name" {
				attempt = ""
			}
			got, err := f.read(f.settle(), false)
			assertUpdateAttemptFailure(t, got, err, attempt, updateExitUnknown)
		})
	}
	t.Run("valid_temporary_beside_intent", func(t *testing.T) {
		f := newUpdateAttemptFixture(t, 11)
		i := f.record(updateAttemptFixtureExpected[1])
		dir := f.write(i, updatePermitIntentOnly)
		updateHoldCheck(t, os.WriteFile(filepath.Join(dir, ".pending-1"), []byte("partial-binding"), 0o600))
		got, err := f.read(f.settle(), false)
		updateHoldCheck(t, err)
		if got.attempts[i.Attempt].State != updatePermitIntentOnly || got.ordinaryLeft != 63 {
			t.Fatal("a temporary advanced the attempt phase or spent another slot")
		}
	})
}

func TestUpdateAttemptsProtectedMemberBounds(t *testing.T) {
	t.Run("operation_only_scope", func(t *testing.T) {
		i := updatePermitFixtureIntent()
		scope := updatePermitScope{Operation: i.Scope.Operation}
		i.Scope.Operation = "foreign"
		if got := classifyUpdatePermit(scope, i.Attempt, updatePermitFixtureRecords(t, i)); got.State != updatePermitInvalid {
			t.Fatal("operation-only permit reading admitted another operation")
		}
	})
	t.Run("observer_name_limit_argument", func(t *testing.T) {
		const name = "update_permit.go"
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		updateHoldCheck(t, err)
		var argument ast.Expr
		for _, declaration := range f.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Name.Name != "observeUpdatePermit" {
				continue
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if ok {
					if name, ok := call.Fun.(*ast.Ident); ok && name.Name == "updatePermitNames" && len(call.Args) == 2 {
						argument = call.Args[1]
					}
				}
				return true
			})
		}
		literal, ok := argument.(*ast.BasicLit)
		if !ok || literal.Kind != token.INT || literal.Value != "4" {
			t.Fatal("permit observer did not pass the four-name limit to the protected name reader")
		}
	})
	t.Run("four_and_five_names", func(t *testing.T) {
		dir := t.TempDir()
		updateHoldCheck(t, os.Chmod(dir, 0o700))
		for n := range 5 {
			updateHoldCheck(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("name-%d", n)), nil, 0o600))
			if n == 3 {
				names, err := updatePermitNames(dir, 4)
				if err != nil || len(names) != 4 {
					t.Fatal("permit name reader refused exactly four names")
				}
			}
		}
		if _, err := updatePermitNames(dir, 4); err == nil {
			t.Fatal("permit name reader admitted a fifth name")
		}
	})
}

func TestUpdateAttemptsLaunchTiming(t *testing.T) {
	for _, row := range []struct {
		name        string
		first, slot int
	}{
		{"early_original", 10, 0}, {"early_migrator", 10, 1},
		{"early_server", 12, 2}, {"early_worker", 12, 3},
		{"early_recovery", 16, 4},
	} {
		for _, started := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s_allowed_%t", row.name, started), func(t *testing.T) {
				head := row.first
				if started {
					head++
				}
				f := newUpdateAttemptFixture(t, head)
				f.required(row.slot / 2 * 2)
				i := f.intent
				if row.slot == 4 {
					i.Role, i.Number, i.Attempt = updatePGPermitRole(true), 2, "attempt_yyyyyyyyyyyyyyyy"
				} else {
					i = f.record(updateAttemptFixtureExpected[row.slot])
				}
				f.write(i, updatePermitIntentOnly)
				got, err := f.read(f.settle(), row.slot == 4)
				if !started {
					assertUpdateAttemptFailure(t, got, err, i.Attempt, updateExitUnknown)
				} else {
					updateHoldCheck(t, err)
					if got.attempts[i.Attempt].State != updatePermitIntentOnly {
						t.Fatal("legitimate interrupted launch did not survive with its real phase")
					}
				}
			})
		}
	}
	t.Run("recovery_without_committed_way", func(t *testing.T) {
		f := newUpdateAttemptFixture(t, 17)
		f.required(4)
		i := f.intent
		i.Role, i.Number, i.Attempt = updatePGPermitRole(true), 2, "attempt_yyyyyyyyyyyyyyyy"
		f.write(i, updatePermitIntentOnly)
		got, err := f.read(f.settle(), false)
		assertUpdateAttemptFailure(t, got, err, i.Attempt, updateExitUnknown)
	})
}

func TestUpdateAttemptsBudgets(t *testing.T) {
	t.Run("ordinary", func(t *testing.T) {
		f := newUpdateAttemptFixture(t, 11)
		for n := range 65 {
			i := f.intent
			i.Attempt = fmt.Sprintf("attempt_xxxxxxxxxxxxxx%c%c", 'a'+n/26, 'a'+n%26)
			i.Role = "migrator"
			if n == 0 {
				i.Role, i.Number = updatePGPermitRole(false), 1
			}
			f.write(i, updatePermitIntentOnly)
			if n == 63 {
				got, err := f.read(f.settle(), false)
				updateHoldCheck(t, err)
				if len(got.attempts) != 64 || got.ordinaryLeft != 0 || got.recoveryLeft != 256 || got.lastPG != (updatePermitObservation{}) {
					t.Fatal("ordinary intents did not spend exactly their own allowance")
				}
			}
		}
		got, err := f.read(f.settle(), false)
		assertUpdateAttemptFailure(t, got, err, "", updateExitUnknown)
	})
	t.Run("recovery", func(t *testing.T) {
		f := newUpdateAttemptFixture(t, 17)
		f.required(4)
		writeUpdatePermitBudgetFixture(t, f.permits, f.intent, updatePGPermitRole(true), 256)
		i := f.intent
		i.Role, i.Number, i.Attempt = updatePGPermitRole(true), 257, fmt.Sprintf("attempt_paaaaaaaaaaaaa%c%c", 'a'+255/26, 'a'+255%26)
		f.write(i, updatePermitPermitted)
		got, err := f.read(f.settle(), true)
		updateHoldCheck(t, err)
		if len(got.attempts) != 260 || got.ordinaryLeft != 60 || got.recoveryLeft != 0 || got.lastPG.Intent != i {
			t.Fatal("exhausted recovery allowance obscured the last usable server or spent ordinary allowance")
		}
		i.Attempt, i.Number = "attempt_yyyyyyyyyyyyyyyy", 258
		before := updatePermitTree(t, f.cell.cfg.Root)
		if err := f.beginUpdatePermit(t.Context(), i); err == nil || !maps.Equal(before, updatePermitTree(t, f.cell.cfg.Root)) {
			t.Fatal("writer admitted another recovery after exhausting its allowance")
		}
		f.write(i, updatePermitIntentOnly)
		got, err = f.read(f.settle(), true)
		assertUpdateAttemptFailure(t, got, err, "", updateExitUnknown)
	})
	t.Run("names", func(t *testing.T) {
		f := newUpdateAttemptFixture(t, 11)
		for n := range 321 {
			name := fmt.Sprintf("attempt_xxxxxxxxxxxxxx%c%c", 'a'+n/26, 'a'+n%26)
			updateHoldCheck(t, os.MkdirAll(filepath.Join(f.permits, name), 0o700))
			if n == 319 {
				got, err := f.read(f.settle(), false)
				updateHoldCheck(t, err)
				if got.state != updateAttemptNeverLaunched || got.ordinaryLeft != 64 || got.recoveryLeft != 256 {
					t.Fatal("empty directories consumed a launch allowance")
				}
			}
		}
		got, err := f.read(f.settle(), false)
		assertUpdateAttemptFailure(t, got, err, "", updateExitUnknown)
	})
}

func TestUpdateAttemptsPostgresOrder(t *testing.T) {
	f := newUpdateAttemptFixture(t, 18)
	f.required(4)
	second, last, following := f.intent, f.intent, f.intent
	second.Role, second.Number, second.Attempt = updatePGPermitRole(true), 2, "attempt_zzzzzzzzzzzzzzzz"
	last.Role, last.Number, last.Attempt = updatePGPermitRole(true), 3, "attempt_2222222222222222"
	last.Boot, last.ParentIdentity = "linux:553dec2a-a76a-43a5-a4a2-639b6af30237", "linux:553dec2a-a76a-43a5-a4a2-639b6af30237:1"
	following.Role, following.Number, following.Attempt = updatePGPermitRole(true), 4, "attempt_yyyyyyyyyyyyyyyy"
	f.write(second, updatePermitPermitted)
	raw := updatePermitFixtureRecords(t, last)
	raw[1] = updatePermitTestJSON(t, updatePermitBinding{updateProgressDigest(raw[0]), 701, last.Boot + ":2"})
	raw[2] = updatePermitTestJSON(t, updatePermitPermission{updateProgressDigest(raw[1])})
	f.writeRaw(last.Attempt, raw)
	for _, phase := range []updatePermitState{updatePermitIntentOnly, updatePermitBound} {
		t.Run(fmt.Sprintf("following_phase_%d", phase), func(t *testing.T) {
			f.write(following, phase)
			got, err := f.read(f.settle(), true)
			updateHoldCheck(t, err)
			if len(got.postgres) != 3 || got.postgres[0].Intent.Attempt != updateAttemptFixtureExpected[0].attempt ||
				got.postgres[1].Intent != second || got.postgres[2].Intent != last || got.lastPG != got.postgres[2] || got.recoveryLeft != 253 ||
				got.attempts[following.Attempt].State != phase {
				t.Fatal("permitted private servers lost launch-number order or used an unpermitted successor")
			}
		})
	}
	for _, row := range []struct {
		name   string
		number int
	}{{"gap", 5}, {"double", 3}, {"missing_middle", 0}} {
		t.Run(row.name, func(t *testing.T) {
			if row.number == 0 {
				updateHoldCheck(t, os.RemoveAll(filepath.Join(f.permits, second.Attempt)))
			} else {
				changed := following
				changed.Number = row.number
				f.write(changed, updatePermitBound)
			}
			got, err := f.read(f.settle(), true)
			assertUpdateAttemptFailure(t, got, err, "", updateExitUnknown)
			f.write(second, updatePermitPermitted)
			f.write(following, updatePermitBound)
		})
	}
}

func TestUpdateAttemptsExactFence(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(maintenanceFence) []byte
	}{
		{"missing", func(maintenanceFence) []byte { return nil }},
		{"changed_time", func(f maintenanceFence) []byte {
			f.Since = f.Since.Add(time.Second)
			return updateMaintenanceBytes(f)
		}},
		{"foreign", func(f maintenanceFence) []byte {
			f.OperationID = "foreign"
			return updateMaintenanceBytes(f)
		}},
		{"noncanonical", func(f maintenanceFence) []byte { return append([]byte(" "), updateMaintenanceBytes(f)...) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateAttemptFixture(t, 12)
			f.required(2)
			seen := f.settle()
			path := f.cell.path("journal", "maintenance.json")
			if data := row.change(f.preparation.Fence); data == nil {
				updateHoldCheck(t, os.Remove(path))
			} else {
				updateHoldCheck(t, os.WriteFile(path, data, 0o600))
			}
			got, err := f.read(seen, false)
			assertUpdateAttemptFailure(t, got, err, "", updateExitUnknown)
			if f.proc.lists != 0 {
				t.Fatal("reader reached the census without the held preparation's exact fence")
			}
		})
	}
}

func TestUpdateAttemptsPreparationRecheck(t *testing.T) {
	f := newUpdateAttemptFixture(t, 12)
	f.required(2)
	seen := f.settle()
	before := updatePermitTree(t, f.cell.cfg.Root)
	var replaced bool
	f.proc.before = func(question string, list int) {
		if question != "list" || list != 6 {
			return
		}
		// SourceSystem is in the complete preparation and is not in its subject.
		// Keep the immutable plan and the fence exact to isolate the reread.
		other := f.preparation
		other.SourceSystem = "2"
		raw, err := f.updatePreparationBytes(other)
		updateHoldCheck(t, err)
		path := filepath.Join(f.dir, updatePreparationName)
		updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
		current, _, err := f.readUpdatePreparationSet(t.Context(), f.dir)
		updateHoldCheck(t, err)
		if current.SourceSystem != "2" || !updateTxnSameSubject(f.events[0].subject, updateTxnSubject{f.events[0].subject.intent, f.events[0].subject.key, current.updateTxnOwner()}) {
			t.Fatal("fixture did not substitute a valid preparation with the same subject")
		}
		before[path], replaced = string(raw), true
	}
	got, err := f.readUpdateAttemptsWith(t.Context(), f.events[0].subject, seen, false, f.proc)
	if !replaced {
		t.Fatal("preparation fixture did not reach the last observation")
	}
	assertUpdateAttemptFailure(t, got, err, "", updateExitUnknown)
	if !maps.Equal(before, updatePermitTree(t, f.cell.cfg.Root)) {
		t.Fatal("passive attempt read changed the protected tree after the fixture substitution")
	}
}

func TestUpdateAttemptsMissingHolds(t *testing.T) {
	t.Run("entry_and_final_questions", func(t *testing.T) {
		f := newUpdateAttemptFixture(t, 12)
		f.required(2)
		seen := f.settle()
		var installation, coldHost int
		f.installation = updateStoreTestInstallation(func(context.Context, string) error {
			installation++
			return nil
		})
		f.cold.hostSession = updateColdTestHost(func(context.Context, string) error {
			coldHost++
			return nil
		})
		var entryInstallation, entryColdHost int
		f.proc.before = func(question string, list int) {
			if question == "list" && list == 1 {
				entryInstallation, entryColdHost = installation, coldHost
			}
		}
		if _, err := f.read(seen, false); err != nil {
			t.Fatal(err)
		}
		if entryInstallation != 2 || entryColdHost != 2 || installation != 3 || coldHost != 3 {
			t.Fatalf("installation and host checks were %d/%d on entry and %d/%d overall, want 2/2 and 3/3",
				entryInstallation, entryColdHost, installation, coldHost)
		}
	})
	for _, hold := range []string{"installation", "pair", "cold_host"} {
		for _, late := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s_late_%t", hold, late), func(t *testing.T) {
				f := newUpdateAttemptFixture(t, 12)
				f.required(2)
				seen := f.settle()
				lost := !late
				var checks int
				switch hold {
				case "installation":
					f.installation = updateStoreTestInstallation(func(context.Context, string) error {
						checks++
						if lost {
							return errUpdateStoreScope
						}
						return nil
					})
				case "pair":
					if lost {
						updateHoldCheck(t, f.hold.Close())
					}
				case "cold_host":
					f.cold.hostSession = updateColdTestHost(func(context.Context, string) error {
						checks++
						if lost {
							return errUpdateColdHold
						}
						return nil
					})
				}
				if late {
					f.proc.before = func(question string, list int) {
						if question == "list" && list == 6 {
							lost = true
							if hold == "pair" {
								updateHoldCheck(t, f.hold.Close())
							}
						}
					}
				}
				got, err := f.read(seen, false)
				assertUpdateAttemptFailure(t, got, err, "", updateExitUnknown)
				if !lost || (!late && f.proc.lists != 0) || (hold != "pair" && checks == 0) {
					t.Fatal("reader did not encounter the lost hold at the intended check")
				}
			})
		}
	}
	t.Run("missing_cold_source", func(t *testing.T) {
		f := newUpdateAttemptFixture(t, 12)
		f.required(2)
		seen := f.settle()
		f.cold = nil
		got, err := f.read(seen, false)
		assertUpdateAttemptFailure(t, got, err, "", updateExitUnknown)
	})
}

func TestUpdateAttemptsRequireHeldScope(t *testing.T) {
	got, err := (updateStore{}).readUpdateAttempts(t.Context(), updateTxnSubject{}, updateProgressObservation{}, false)
	if err != errUpdateStoreScope {
		t.Fatalf("unheld reader returned %v", err)
	}
	assertUpdateAttemptFailure(t, got, err, "", updateExitUnknown)
}

func TestUpdateAttemptsCancelAndUnsettled(t *testing.T) {
	t.Run("cancel_during_census", func(t *testing.T) {
		f := newUpdateAttemptFixture(t, 12)
		f.required(2)
		seen := f.settle()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		before := updatePermitTree(t, f.cell.cfg.Root)
		f.proc.before = func(question string, list int) {
			if question == "list" && list == 6 {
				cancel()
			}
		}
		got, err := f.readUpdateAttemptsWith(ctx, f.events[0].subject, seen, false, f.proc)
		assertUpdateAttemptFailure(t, got, err, "", updateExitUnknown)
		if ctx.Err() == nil || !maps.Equal(before, updatePermitTree(t, f.cell.cfg.Root)) {
			t.Fatal("census cancellation missed its observation or changed the protected tree")
		}
	})
	t.Run("only_observed", func(t *testing.T) {
		f := newUpdateAttemptFixture(t, 12)
		f.required(2)
		seen, err := f.observe(t)
		updateHoldCheck(t, err)
		if _, ok := updateTxnScanPrefix(f.events[0].subject, seen.progress); !ok || seen.progress.tail != updateTxnTailObserved {
			t.Fatal("fixture did not supply an exact observed prefix with only its settlement missing")
		}
		got, err := f.read(seen, false)
		assertUpdateAttemptFailure(t, got, err, "", updateExitUnknown)
		if f.proc.lists != 0 {
			t.Fatal("unsettled progress reached the process survey")
		}
	})
}

func attemptProcessAdd(f *censusFake, pid int, birth, cwd, exe string) *censusFakeProcess {
	p := censusFakeOwn(cwd, exe, exe)
	p.real, p.effective, p.start = os.Geteuid(), os.Geteuid(), birth
	f.processesByID[pid] = p
	return p
}

const attemptProcessSurvivor = 1 << 29

func attemptProcessLateSurvivor(f *censusFake, root string) {
	f.before = func(question string, passes int) {
		if question == "list" && passes == 3 {
			p := attemptProcessAdd(f, attemptProcessSurvivor, "unrelated", "/", "/usr/bin/stranger")
			p.command += root + "\x00"
		}
	}
}

func TestUpdateAttemptsLauncherProcesses(t *testing.T) {
	launcher := startUpdateExitChild(t, "ordinary")
	t.Run("living_parent_in_clear_census", func(t *testing.T) {
		f := newAttemptProcessFixture(t)
		f.intent.ParentPID, f.intent.ParentIdentity = launcher.pid, launcher.birth
		attemptProcessAdd(f.fake, launcher.pid, launcher.birth, "/", "/usr/bin/launcher")
		f.put(t, updatePermitIntentOnly, updateExitChild{})
		got, err := f.read(t, launcher)
		wantAttemptProcess(t, got, err, f.intent, updatePermitIntentOnly, updateAttemptRestrictedLive, updateExitStillThere, f.intent.Attempt)
	})
	t.Run("command_is_live_launcher", func(t *testing.T) {
		f := newAttemptProcessFixture(t)
		f.fake.processesByID[os.Getpid()].command += f.dir + "\x00"
		f.put(t, updatePermitIntentOnly, updateExitChild{})
		got, err := f.read(t, updateExitChild{pid: os.Getpid(), fd: -1})
		wantAttemptProcess(t, got, err, f.intent, updatePermitIntentOnly, updateAttemptRestrictedLive, updateExitStillThere, f.intent.Attempt)
	})
	launcher.end(t)
	t.Run("departed_parent_clear_census", func(t *testing.T) {
		f := newAttemptProcessFixture(t)
		f.intent.ParentPID, f.intent.ParentIdentity = launcher.pid, launcher.birth
		f.put(t, updatePermitIntentOnly, updateExitChild{})
		got, err := f.read(t)
		wantAttemptProcess(t, got, err, f.intent, updatePermitIntentOnly, updateAttemptNeverLaunched, updateExitNeverAuthorized, "")
	})
	t.Run("departed_parent_with_survivor_on_third_pass", func(t *testing.T) {
		f := newAttemptProcessFixture(t)
		f.intent.ParentPID, f.intent.ParentIdentity = launcher.pid, launcher.birth
		f.put(t, updatePermitIntentOnly, updateExitChild{})
		attemptProcessLateSurvivor(f.fake, f.dir)
		got, err := f.read(t)
		wantAttemptProcess(t, got, err, f.intent, updatePermitIntentOnly, updateAttemptUnproved, updateExitUnknown, f.intent.Attempt)
		if got.restricted.Answer != censusFound || got.restricted.PID != attemptProcessSurvivor {
			t.Fatal("the independent restricted census lost the last-pass survivor")
		}
	})
	t.Run("current_boot_without_usable_parent", func(t *testing.T) {
		f := newAttemptProcessFixture(t)
		f.intent.ParentPID, f.intent.ParentIdentity = 0, ""
		dir := filepath.Join(f.dir, "permits", f.intent.Attempt)
		updateHoldCheck(t, os.MkdirAll(dir, 0o700))
		updateHoldCheck(t, os.WriteFile(filepath.Join(dir, updatePermitFiles[0]), updatePermitTestJSON(t, f.intent), 0o600))
		got, err := f.read(t)
		wantAttemptProcess(t, got, err, f.intent, updatePermitIntentOnly, updateAttemptUnproved, updateExitUnknown, f.intent.Attempt)
	})
}

func TestUpdateAttemptsChildProcesses(t *testing.T) {
	stranger := startUpdateExitChild(t, "ordinary")
	for _, row := range []struct {
		name       string
		phase      updatePermitState
		state      updateAttemptState
		process    updateExitState
		oldBoot    bool
		reused     bool
		unreadable bool
		blocked    bool
	}{
		{name: "bound_live", phase: updatePermitBound, state: updateAttemptRestrictedLive, process: updateExitStillThere, blocked: true},
		{name: "permitted_live", phase: updatePermitPermitted, state: updateAttemptRestrictedLive, process: updateExitStillThere, blocked: true},
		{name: "permitted_prior_boot", phase: updatePermitPermitted, state: updateAttemptDeparted, process: updateExitDeparted, oldBoot: true},
		{name: "reused_pid", phase: updatePermitPermitted, state: updateAttemptDeparted, process: updateExitDeparted, reused: true},
		{name: "unreadable_birth", phase: updatePermitPermitted, state: updateAttemptUnproved, process: updateExitUnknown, reused: true, unreadable: true, blocked: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newAttemptProcessFixture(t)
			child := stranger
			if row.reused {
				child.birth = f.intent.Boot + ":1"
				if child.birth == stranger.birth {
					child.birth = f.intent.Boot + ":2"
				}
			}
			if row.oldBoot {
				f.intent.Boot = updateExitOldBoot
				f.intent.ParentIdentity = updateExitOldBoot + ":4"
				child.birth = updateExitOldBoot + ":3"
			}
			p := attemptProcessAdd(f.fake, stranger.pid, stranger.birth, "/", "/usr/bin/stranger")
			if row.unreadable {
				p.fail = map[string]error{"identity": unix.EACCES}
			}
			f.put(t, row.phase, child)
			got, err := f.read(t, stranger)
			blocker := ""
			if row.blocked {
				blocker = f.intent.Attempt
			}
			wantAttemptProcess(t, got, err, f.intent, row.phase, row.state, row.process, blocker)
		})
	}
}

func TestUpdateAttemptsProcessCensus(t *testing.T) {
	t.Run("coordinator_only", func(t *testing.T) {
		f := newAttemptProcessFixture(t)
		f.fake.processesByID[os.Getpid()].command += f.dir + "\x00"
		got, err := f.read(t)
		if err != nil || got.state != updateAttemptNeverLaunched || got.restricted.Answer != censusEmpty || got.full.Answer != censusEmpty || f.fake.lists != 6 {
			t.Fatal("the coordinator alone must leave both inquiries clear")
		}
	})
	t.Run("coordinators_parent_named_operation_only_in_arguments", func(t *testing.T) {
		f := newAttemptProcessFixture(t)
		f.fake.processesByID[censusFakeShell].command += f.dir + "\x00"
		got, err := f.read(t)
		if err != nil || got.state != updateAttemptUnproved || got.restricted.Answer != censusFound ||
			got.restricted.PID != censusFakeShell || got.restricted.Fact != censusFactArgument {
			t.Fatal("the restricted inquiry incorrectly excluded the coordinator's parent")
		}
	})
	t.Run("unrelated_survivor_on_literal_third_pass", func(t *testing.T) {
		f := newAttemptProcessFixture(t)
		attemptProcessLateSurvivor(f.fake, f.dir)
		got, err := f.read(t)
		if err != nil || got.state != updateAttemptUnproved || got.restricted.Answer != censusFound ||
			got.restricted.PID != attemptProcessSurvivor {
			t.Fatal("the restricted inquiry did not find the unrelated third-pass survivor")
		}
	})
	t.Run("visibility_only", func(t *testing.T) {
		f := newAttemptProcessFixture(t)
		f.fake.procOptions = "rw,hidepid=ptraceable"
		got, err := f.read(t)
		if got.state != updateAttemptUnproved || err == nil && got.restricted.Answer != censusUnknown {
			t.Fatal("restricted proc visibility produced a usable process answer")
		}
	})
	t.Run("recorded_namespace_only", func(t *testing.T) {
		f := newAttemptProcessFixture(t)
		f.put(t, updatePermitIntentOnly, updateExitChild{})
		f.fake.namespace = "pid:[1]"
		got, err := f.read(t)
		if got.state != updateAttemptUnproved || got.attempt != f.intent.Attempt {
			t.Fatal("mismatched namespace did not retain the attempt barring a process answer")
		}
		if err == nil && got.processes[f.intent.Attempt] != updateExitUnknown {
			t.Fatal("a same-boot attempt was inspected in a different namespace")
		}
	})
}

func TestUpdateAttemptsPostgresCensus(t *testing.T) {
	child := startUpdateExitChild(t, "ordinary")
	for _, row := range []struct {
		name                     string
		badExecutable, badParent bool
	}{
		{name: "proved_child_in_restricted_only"},
		{name: "child_executable_changed", badExecutable: true},
		{name: "parent_birth_changed", badParent: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newAttemptProcessFixture(t)
			f.intent.Role, f.intent.Number = updatePGPermitRole(false), 1
			f.put(t, updatePermitPermitted, child)
			const childPID = attemptProcessSurvivor
			parent := attemptProcessAdd(f.fake, child.pid, child.birth, "/", "/usr/bin/postgres")
			descendant := attemptProcessAdd(f.fake, childPID, "pg-child", f.dir, parent.exe)
			descendant.parent = child.pid
			if row.badExecutable {
				descendant.exe = "/usr/bin/stranger"
			}
			if row.badParent {
				f.fake.before = func(question string, passes int) {
					if question == "list" && passes == 1 {
						parent.start = f.intent.Boot + ":1"
						if parent.start == child.birth {
							parent.start = f.intent.Boot + ":2"
						}
					}
				}
			}
			got, err := f.read(t, child)
			if err != nil {
				t.Fatalf("private PostgreSQL census refused canonical records: %v", err)
			}
			if row.badExecutable || row.badParent {
				if got.restricted.Answer != censusFound || got.restricted.PID != childPID || got.state != updateAttemptUnproved {
					t.Fatal("restricted inquiry exempted a descendant without executable and parent-birth proof")
				}
				return
			}
			if got.restricted.Answer != censusEmpty || got.full.Answer != censusFound || got.full.PID != childPID ||
				got.state != updateAttemptPostgresLive || got.attempt != f.intent.Attempt {
				t.Fatal("a proved PostgreSQL child must remain visible in the full inquiry only")
			}
		})
	}
}

func TestUpdateAttemptsBoundPostgresHelper(t *testing.T) {
	t.Run("live_binding_without_inert_identity", func(t *testing.T) {
		f := newAttemptProcessFixture(t)
		f.intent.Role, f.intent.Number = updatePGPermitRole(false), 1
		child := startUpdateExitChild(t, "ordinary")
		attemptProcessAdd(f.fake, child.pid, child.birth, "/", "/usr/bin/stranger")
		f.put(t, updatePermitBound, child)
		got, err := f.read(t, child)
		wantAttemptProcess(t, got, err, f.intent, updatePermitBound, updateAttemptUnproved, updateExitStillThere, f.intent.Attempt)
	})
	for _, row := range []struct {
		name, stage string
		phase       updatePermitState
	}{
		{"live_binding_proved_inert", "bound", updatePermitBound},
		{"live_permitted_helper_proved_inert", "permitted", updatePermitPermitted},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newAttemptProcessFixture(t)
			f.intent.Role, f.intent.Number = updatePGPermitRole(false), 1
			const program = "candidate"
			raw := []byte("unused candidate bytes")
			f.intent.Program, f.intent.ProgramDigest = program, updateProgressDigest(raw)
			updateHoldCheck(t, os.WriteFile(f.cell.path(program), raw, 0o700))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var observed bool
			p, err := launchUpdateProcess(ctx, f.updateStore, f.intent, []string{f.cell.path(program)}, nil, nil,
				func(stage string, launched updateLaunchedProcess) {
					if stage != row.stage {
						return
					}
					observed = true
					child := updateExitChild{pid: launched.PID, fd: int(launched.Handle.Fd()), birth: launched.Identity}
					attemptProcessAdd(f.fake, child.pid, child.birth, f.dir, "/proc/self/exe")
					got, err := f.read(t, child)
					wantAttemptProcess(t, got, err, f.intent, row.phase, updateAttemptRestrictedLive, updateExitStillThere, f.intent.Attempt)
					if row.phase == updatePermitPermitted && got.lastPG.Intent != f.intent {
						t.Fatal("a permitted but unreleased helper lost its place in the private-server launch history")
					}
					cancel()
				})
			if p.Handle != nil {
				updateHoldCheck(t, p.Handle.Close())
			}
			if err == nil || !observed {
				t.Fatal("helper fixture did not stop at the selected launch phase")
			}
			record := readUpdatePermit(t.Context(), f.cell.cfg.Root, f.intent.Scope, f.intent.Attempt)
			if record.State != row.phase {
				t.Fatal("helper launch phase changed despite cancellation at the observation")
			}
		})
	}
}

type attemptProcessFixture struct {
	updateAttemptFixture
	settled updateProgressObservation
	fake    *censusFake
}

func newAttemptProcessFixture(t *testing.T) attemptProcessFixture {
	t.Helper()
	f := newUpdateAttemptFixture(t, 11)
	f.intent.Attempt, f.intent.Role = "attempt_eeeeeeeeeeeeeeee", "helper"
	f.intent.ParentPID = os.Getpid()
	var err error
	f.intent.Boot, err = serviceBootID()
	updateHoldCheck(t, err)
	f.intent.Namespace = f.proc.namespace
	var alive bool
	f.intent.ParentIdentity, alive, err = processIdentity(f.intent.ParentPID)
	updateHoldCheck(t, err)
	if !alive {
		t.Fatal("the test coordinator must be live")
	}
	f.proc.processesByID[f.intent.ParentPID].start = f.intent.ParentIdentity
	return attemptProcessFixture{f, f.settle(), f.proc}
}

func (f attemptProcessFixture) put(t *testing.T, phase updatePermitState, child updateExitChild) {
	t.Helper()
	updateHoldCheck(t, f.beginUpdatePermit(t.Context(), f.intent))
	if phase >= updatePermitBound {
		raw := updatePermitTestJSON(t, f.intent)
		binding, err := f.writeUpdatePermit(t.Context(), f.intent, updatePermitBinding{updateProgressDigest(raw), child.pid, child.birth})
		updateHoldCheck(t, err)
		if phase == updatePermitPermitted {
			_, err = f.writeUpdatePermit(t.Context(), f.intent, updatePermitPermission{binding})
			updateHoldCheck(t, err)
		}
	}
	got := readUpdatePermit(t.Context(), f.cell.cfg.Root, f.intent.Scope, f.intent.Attempt)
	if got.State != phase || got.Intent != f.intent {
		t.Fatal("fixture failed to publish the exact process launch record")
	}
}

func attemptProcessHandles(t *testing.T, pid int) int {
	t.Helper()
	paths, err := os.ReadDir("/proc/self/fdinfo")
	updateHoldCheck(t, err)
	var total int
	for _, entry := range paths {
		raw, err := os.ReadFile(filepath.Join("/proc/self/fdinfo", entry.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue // ReadDir closed its own descriptor.
		}
		updateHoldCheck(t, err)
		if strings.Contains(string(raw), "\nPid:\t"+strconv.Itoa(pid)+"\n") {
			total++
		}
	}
	return total
}

func (f attemptProcessFixture) read(t *testing.T, live ...updateExitChild) (updateAttemptFacts, error) {
	t.Helper()
	before := make([]int, len(live))
	for i, p := range live {
		before[i] = attemptProcessHandles(t, p.pid)
	}
	got, err := f.updateAttemptFixture.read(f.settled, false)
	for i, p := range live {
		if attemptProcessHandles(t, p.pid) != before[i] {
			t.Fatal("passive process reading retained a process descriptor")
		}
		if p.fd >= 0 {
			if n, pollErr := pollUpdateNow([]unix.PollFd{{Fd: int32(p.fd), Events: unix.POLLIN}}); pollErr != nil || n != 0 {
				t.Fatal("passive process reading disturbed a live process")
			}
		}
	}
	return got, err
}

func wantAttemptProcess(t *testing.T, got updateAttemptFacts, err error, intent updatePermitIntent, phase updatePermitState, state updateAttemptState, process updateExitState, blocker string) {
	t.Helper()
	if err != nil {
		t.Fatalf("passive process reading refused canonical records: %v", err)
	}
	if got.state != state || got.attempt != blocker {
		t.Fatalf("passive process reading = state %d with blocker %t, want state %d with blocker %t", got.state, got.attempt != "", state, blocker != "")
	}
	if got.attempts[intent.Attempt].State != phase || got.processes[intent.Attempt] != process {
		t.Fatalf("attempt observation = phase %d, process %d, want phase %d, process %d",
			got.attempts[intent.Attempt].State, got.processes[intent.Attempt], phase, process)
	}
}

func TestUpdateAttemptsOperationDirectoryRecheck(t *testing.T) {
	f := newUpdateAttemptFixture(t, 12)
	f.required(2)
	seen := f.settle()
	spare := t.TempDir()
	replacement := filepath.Join(spare, "replacement")
	before := updatePermitTree(t, f.cell.cfg.Root)
	for path, data := range updatePermitTree(t, f.dir) {
		dst := replacement + strings.TrimPrefix(path, f.dir)
		if strings.HasSuffix(path, "/") {
			updateHoldCheck(t, os.MkdirAll(dst, 0o700))
			continue
		}
		updateHoldCheck(t, os.MkdirAll(filepath.Dir(dst), 0o700))
		updateHoldCheck(t, os.WriteFile(dst, []byte(data), 0o600))
	}
	var replaced bool
	f.proc.before = func(question string, list int) {
		if question == "list" && list == 6 {
			updateHoldCheck(t, os.Rename(f.dir, filepath.Join(spare, "previous")))
			updateHoldCheck(t, os.Rename(replacement, f.dir))
			replaced = true
		}
	}
	got, err := f.readUpdateAttemptsWith(t.Context(), f.events[0].subject, seen, false, f.proc)
	if !replaced || !maps.Equal(before, updatePermitTree(t, f.cell.cfg.Root)) {
		t.Fatal("fixture did not substitute the byte-identical operation directory at the last observation")
	}
	assertUpdateAttemptFailure(t, got, err, "", updateExitUnknown)
}

func TestUpdateAttemptsDiscardsFailedScan(t *testing.T) {
	f := newUpdateAttemptFixture(t, 14)
	f.required(4)
	seen := f.settle()
	seen.progress.entries[13].previous = seen.progress.entries[11].link
	partial, ok := updateTxnScan(f.events[0].subject, seen.progress)
	if ok || partial.head.revision != 13 || seen.progress.tail != updateTxnCleanTail {
		t.Fatal("fixture did not produce a failed scan with a usable-looking partial prefix")
	}
	got, err := f.read(seen, false)
	assertUpdateAttemptFailure(t, got, err, "", updateExitUnknown)
	if f.proc.lists != 0 {
		t.Fatal("the partial result of a failed scan reached the census")
	}
}
