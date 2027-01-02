//go:build !windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const partsCell = `package localcell

func left() int  { return 1 }
func right() int { return 2 }
func both() int  { return 3 }
func none() int  { return 4 }
`

// Each test of the fixture notes its process, prints a text of its own and then
// does what PARTS_DO names for it, as TestA=fail.
const partsCellTest = `package localcell

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func path(name string) string { return filepath.Join(os.Getenv("PARTS_NOTES"), name) }

func note(name string, value any) {
	file, err := os.OpenFile(path(name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = fmt.Fprintln(file, value)
	}
	if err != nil || file.Close() != nil {
		panic("cannot write a note")
	}
}

func await(t *testing.T, names ...string) {
	deadline := time.Now().Add(10 * time.Second)
	for _, name := range names {
		for {
			if _, err := os.Stat(path(name)); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("waited in vain for " + name)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
}

var acts = map[string]func(*testing.T){
	"fail":  func(t *testing.T) { t.Fatal("broken in " + t.Name()) },
	"exit0": func(*testing.T) { os.Exit(0) },
	"hang":  func(*testing.T) { time.Sleep(time.Hour) },
	"meet":  func(t *testing.T) { await(t, "TestA", "TestB", "TestC", "TestD") },
	"leave": func(t *testing.T) { note("left", ""); t.Fatal("broken in " + t.Name()) },
	"after": func(t *testing.T) {
		await(t, "left")
		time.Sleep(2 * time.Second)
		note(t.Name()+".end", "")
	},
	"hold": func(t *testing.T) {
		cmd := exec.Command("sleep", "60")
		cmd.Stdout = os.Stdout
		if err := cmd.Start(); err != nil {
			t.Fatal("cannot start sleep")
		}
		note("sleep", cmd.Process.Pid)
	},
	"signal": func(t *testing.T) {
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, syscall.SIGTERM)
		note(t.Name()+".ready", "")
		note(t.Name()+".signal", <-signals)
	},
	"args": func(*testing.T) { note("args", fmt.Sprint(os.Getpid(), "\n", strings.Join(os.Args, "\n"))) },
	"show": func(t *testing.T) {
		dir, _ := os.Getwd()
		input, err := io.ReadAll(os.Stdin)
		text, _ := json.Marshal(map[string]string{
			"dir": dir, "PWD": os.Getenv("PWD"), "TMPDIR": os.Getenv("TMPDIR"), "caller": os.Getenv("PARTS_CALLER"),
			"input": fmt.Sprintf("%q %v", input, err), "SIGINT ignored": fmt.Sprint(signal.Ignored(syscall.SIGINT)),
			"GOCOVERDIR": os.Getenv("GOCOVERDIR"), "gocoverdir": flag.Lookup("test.gocoverdir").Value.String(),
		})
		note(t.Name()+".seen", string(text))
	},
}

func partsTest(t *testing.T) {
	note(t.Name(), os.Getpid())
	fmt.Println("text of " + t.Name())
	for _, do := range strings.Fields(os.Getenv("PARTS_DO")) {
		if name, act, _ := strings.Cut(do, "="); name == t.Name() {
			acts[act](t)
		}
	}
}

func TestA(t *testing.T) { left(); both(); partsTest(t) }
func TestB(t *testing.T) { right(); both(); both(); partsTest(t) }
func TestC(t *testing.T) { partsTest(t) }
func TestD(t *testing.T) { partsTest(t) }
func TestE(t *testing.T) { partsTest(t) }
func TestF(t *testing.T) { partsTest(t) }
func TestG(t *testing.T) { partsTest(t) }
func TestH(t *testing.T) { partsTest(t) }

func BenchmarkCell(*testing.B) {}
`

const partsTrustTest = `package trust

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTrust(t *testing.T) {
	text := fmt.Sprint(os.Getpid(), "\n", strings.Join(os.Args, "\n"), "\n")
	if err := os.WriteFile(filepath.Join(os.Getenv("PARTS_NOTES"), "args"), []byte(text), 0o600); err != nil {
		t.Fatal("cannot write a note")
	}
}
`

var (
	partsTests = []string{"TestA", "TestB", "TestC", "TestD", "TestE", "TestF", "TestG", "TestH"}
	partsLines = []string{"^(TestA|TestE)$", "^(TestB|TestF)$", "^(TestC|TestG)$", "^(TestD|TestH)$"}

	buildPartsFixture sync.Once
	partsRoot         string
	partsFixtureError string
)

type partsRun struct {
	*processFixture
	notes, parts, binary, profile string
}

func newPartsRun(t *testing.T, do string) *partsRun {
	t.Helper()
	runner := processRunner(t) // TestMain removes its build directory, which holds the fixture too.
	buildPartsFixture.Do(func() {
		partsRoot = filepath.Join(processRunnerDir, "parts")
		cell := filepath.Join(partsRoot, "internal", "localcell")
		if err := os.MkdirAll(filepath.Join(cell, "trust"), 0o700); err != nil {
			partsFixtureError = "create the fixture's packages"
			return
		}
		for name, text := range map[string]string{
			filepath.Join(partsRoot, "go.mod"):            "module github.com/witwave-ai/witself\n\ngo 1.27.0\n",
			filepath.Join(cell, "cell.go"):                partsCell,
			filepath.Join(cell, "cell_test.go"):           partsCellTest,
			filepath.Join(cell, "trust", "trust.go"):      "package trust\n",
			filepath.Join(cell, "trust", "trust_test.go"): partsTrustTest,
		} {
			if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
				partsFixtureError = "write the fixture"
				return
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), processLimit)
		defer cancel()
		cmd := exec.CommandContext(ctx, fixtureGo(), "test", "-vet=off", "-c", "-covermode=atomic", "-o",
			filepath.Join(partsRoot, "localcell.test"), "./internal/localcell")
		cmd.Dir = partsRoot
		cmd.Env = append(cmd.Environ(), "GOFLAGS=-mod=readonly", "GOPROXY=off", "GOTOOLCHAIN=local", "GOWORK=off")
		if output, err := cmd.CombinedOutput(); err != nil {
			partsFixtureError = "build the fixture: " + hexValue.ReplaceAllString(string(output), "<hex>")
		}
	})
	if partsFixtureError != "" {
		t.Fatal(partsFixtureError)
	}
	base := t.TempDir()
	r := &partsRun{
		processFixture: &processFixture{
			t: t, root: partsRoot, runner: runner, tmp: filepath.Join(base, "tmp"), ledger: filepath.Join(base, "ledger"),
		},
		notes: filepath.Join(base, "notes"), parts: filepath.Join(base, "localcell-parts"),
		binary: filepath.Join(partsRoot, "localcell.test"), profile: filepath.Join(base, "profile"),
	}
	for _, dir := range []string{r.tmp, r.notes} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal("create the directories of a run")
		}
	}
	r.env = []string{"PARTS_NOTES=" + r.notes, "PARTS_DO=" + do, "PARTS_CALLER=the caller's"}
	r.execOptions = []string{"-parts", r.parts}
	r.write(partsLines...)
	return r
}

func (r *partsRun) write(lines ...string) {
	r.t.Helper()
	writeExecModule(r.t, r.parts, strings.Join(lines, "\n")+"\n")
}

// standIn replaces the fixture's program by a script that answers the listing
// with names and runs the rest of itself as each part.
func (r *partsRun) standIn(names, script string) {
	r.t.Helper()
	r.binary = filepath.Join(filepath.Dir(r.parts), "stand-in")
	script = "#!/bin/sh\nif [ \"$1\" = -test.list ]; then printf '" + names + "'; exit 0; fi\n" + script
	if err := os.WriteFile(r.binary, []byte(script), 0o700); err != nil {
		r.t.Fatal("write the stand-in program")
	}
}

// direct is the wrapper as go calls it in the directory of internal/localcell.
func (r *partsRun) direct(flags ...string) *exec.Cmd {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	r.t.Cleanup(cancel)
	args := slices.Concat(r.execOptions, []string{r.binary}, flags)
	cmd := exec.CommandContext(ctx, r.runner, args...)
	cmd.Dir = filepath.Join(r.root, "internal", "localcell")
	cmd.Env = append(cmd.Environ(), "GOFLAGS=-mod=readonly", "TMPDIR="+r.tmp, "WITSELF_STORE_TEST_LEDGER="+r.ledger)
	cmd.Env = append(cmd.Env, r.env...)
	cmd.WaitDelay = time.Second
	return cmd
}

func (r *partsRun) run(flags ...string) fixtureResult {
	r.t.Helper()
	output, err := r.direct(flags...).CombinedOutput()
	r.checkScratch(r.t, "the wrapper left its scratch folder")
	return completedProcess(output, err)
}

// noted returns the lines that the fixture's processes wrote under a name.
func (r *partsRun) noted(name string) []string {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.notes, name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		r.t.Fatal("read a note")
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func (r *partsRun) checkNothingRan() {
	r.t.Helper()
	if entries, err := os.ReadDir(r.notes); err != nil || len(entries) != 0 {
		r.t.Fatal("a test ran")
	}
}

var partsResult = regexp.MustCompile(`(?m)^localcell part ([0-9]+ of [0-9]+: .*) [0-9]+\.[0-9]s$`)

// checkParts wants the status and, in order, the result of every part.
func (r fixtureResult) checkParts(t *testing.T, status int, want ...string) {
	t.Helper()
	var got []string
	for _, match := range partsResult.FindAllStringSubmatch(r.output, -1) {
		got = append(got, match[1])
	}
	if r.status != status || !slices.Equal(got, want) {
		r.log(t, "parts")
		t.Fatalf("status %d and parts %q, want status %d and parts %q", r.status, got, status, want)
	}
}

func (r fixtureResult) checkText(t *testing.T, present bool, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if strings.Contains(r.output, text) != present {
			r.log(t, "parts")
			t.Fatalf("output holds %q = %t, want %t", text, !present, present)
		}
	}
}

func TestExecPartsRunEveryTestOnce(t *testing.T) {
	r := newPartsRun(t, "")
	got := r.run("-test.paniconexit0", "-test.timeout=20s")
	processes := make(map[string]string)
	for i, name := range partsTests {
		pid := r.noted(name)
		if len(pid) != 1 {
			t.Fatalf("%s ran %d times, want once", name, len(pid))
		}
		if first := r.noted(partsTests[i%4]); first[0] != pid[0] {
			t.Errorf("%s did not run in the process of its line", name)
		}
		processes[pid[0]] = name
	}
	if len(processes) != 4 {
		t.Fatalf("the tests ran in %d processes, want 4", len(processes))
	}
	got.checkParts(t, 0, "1 of 4: PASS", "2 of 4: PASS", "3 of 4: PASS", "4 of 4: PASS")
	got.checkText(t, false, "text of")
	if _, err := os.Stat(r.ledger); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the run wrote the store ledger")
	}
}

func TestExecPartsRefuseList(t *testing.T) {
	for _, row := range []struct {
		name string
		line int // Of partsLines, from 1, or a further one.
		text string
		want string
	}{
		{"missing_name", 4, "^(TestD)$", "no part names TestH"},
		{"name_in_two_parts", 2, "^(TestB|TestA|TestF)$", "part 2 names TestA a second time"},
		{"unknown_name", 3, "^(TestC|TestZ|TestG)$", "part 3 names TestZ, which is not a listed test"},
		{"empty_part", 5, "^()$", "part 5 names no test"},
		{"no_anchor", 1, "TestA|TestE", "part 1 is not an anchored pattern of names"},
		{"no_file", 0, "", "cannot read file"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newPartsRun(t, "")
			lines := append(slices.Clone(partsLines), "")
			if row.line == 0 {
				r.execOptions = []string{"-parts", r.parts + "-absent"}
			} else {
				lines[row.line-1] = row.text
			}
			r.write(slices.DeleteFunc(lines, func(line string) bool { return line == "" })...)
			got := r.run("-test.timeout=20s")
			if want := "store-runner: FAIL parts: " + row.want + "\n"; got.status != 1 || got.output != want {
				t.Fatalf("status %d and output %q, want status 1 and only %q", got.status, got.output, want)
			}
			r.checkNothingRan()
		})
	}
}

func TestExecPartsNoTestsRan(t *testing.T) {
	r := newPartsRun(t, "")
	r.standIn(`TestA\nTestB\n`, "printf 'testing: warning: no tests to run\\nPASS\\n'\n")
	r.write("^(TestA)$", "^(TestB)$")
	got := r.run("-test.timeout=20s")
	got.checkParts(t, 1, "1 of 2: FAIL (no tests to run)", "2 of 2: FAIL (no tests to run)")
}

func TestExecPartsRedPart(t *testing.T) {
	for _, row := range []struct {
		name, do   string
		want       []string
		red, green []string
	}{
		{"first", "TestA=fail", []string{"1 of 4: FAIL (exit 1)", "2 of 4: PASS", "3 of 4: PASS", "4 of 4: PASS"},
			[]string{"TestA"}, []string{"TestB", "TestC", "TestD"}},
		{"last", "TestD=fail", []string{"1 of 4: PASS", "2 of 4: PASS", "3 of 4: PASS", "4 of 4: FAIL (exit 1)"},
			[]string{"TestD"}, []string{"TestA", "TestB", "TestC"}},
		{"two", "TestB=fail TestC=fail", []string{"1 of 4: PASS", "2 of 4: FAIL (exit 1)", "3 of 4: FAIL (exit 1)", "4 of 4: PASS"},
			[]string{"TestB", "TestC"}, []string{"TestA", "TestD"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newPartsRun(t, row.do)
			got := r.goTest(true, "./internal/localcell", "-shuffle=on")
			if !got.packageStatus(1, partsPackage) {
				got.log(t, "parts")
				t.Fatal("go did not fail the package")
			}
			got.checkParts(t, 1, row.want...)
			for _, name := range row.red {
				part := slices.Index(partsTests, name) + 1
				got.checkText(t, true, "broken in "+name, "localcell part "+strconv.Itoa(part)+" of 4, its output:\n-test.shuffle ")
			}
			for _, name := range row.green {
				got.checkText(t, false, "text of "+name)
			}
			r.checkScratch(t, "the run left a file in the temporary folder")
		})
	}
}

func TestExecPartsRedPartStopsNoOther(t *testing.T) {
	r := newPartsRun(t, "TestA=leave TestB=after TestC=after TestD=after")
	got := r.run("-test.timeout=20s")
	for _, name := range []string{"TestB", "TestC", "TestD"} {
		if len(r.noted(name+".end")) != 1 {
			got.log(t, "parts")
			t.Fatalf("the red part stopped %s", name)
		}
	}
	got.checkParts(t, 1, "1 of 4: FAIL (exit 1)", "2 of 4: PASS", "3 of 4: PASS", "4 of 4: PASS")
}

func TestExecPartsOverlap(t *testing.T) {
	r := newPartsRun(t, "TestA=meet TestB=meet TestC=meet TestD=meet")
	got := r.run("-test.timeout=20s")
	got.checkParts(t, 0, "1 of 4: PASS", "2 of 4: PASS", "3 of 4: PASS", "4 of 4: PASS")
}

func TestExecPartsProfile(t *testing.T) {
	r := newPartsRun(t, "")
	got := r.goTest(true, "./internal/localcell", "-covermode=atomic", "-coverprofile="+r.profile)
	if !got.packageStatus(0, partsPackage) {
		got.log(t, "parts")
		t.Fatal("go did not pass the package")
	}
	profile := testProfile(t, string(readProcessFile(t, r.profile, "go wrote no profile")))
	var counts []uint64 // Of left, right, both and none, in the order of the file.
	spans := make(map[string]bool)
	for _, block := range profile.Blocks {
		counts = append(counts, block.Count)
		spans[block.Span] = true
	}
	if !slices.Equal(counts, []uint64{1, 1, 3, 0}) || len(spans) != len(counts) {
		t.Fatalf("the profile counts %d in %d blocks, want 1 1 3 0 in 4", counts, len(spans))
	}
	got.checkText(t, true, "\tcoverage: 75.0% of statements\n")
	r.checkScratch(t, "the run left a file in the temporary folder")
}

func TestExecPartsMissingProfile(t *testing.T) {
	r := newPartsRun(t, "")
	r.standIn(`TestA\nTestB\nTestC\n`, `
for word; do
	case $word in
	-test.run=*TestB*) exit 0 ;;
	-test.coverprofile=*) profile=${word#*=} ;;
	esac
done
printf 'mode: atomic\ncell.go:3.18,3.30 1 1\n' >"$profile"
`)
	r.write("^(TestA)$", "^(TestB)$", "^(TestC)$")
	got := r.run("-test.timeout=20s", "-test.coverprofile="+r.profile)
	got.checkParts(t, 1, "1 of 3: PASS", "2 of 3: FAIL (no readable coverage profile)", "3 of 3: PASS")
	if _, err := os.Stat(r.profile); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a red run published a profile")
	}
}

func TestExecPartsHeldOutput(t *testing.T) {
	r := newPartsRun(t, "TestC=hold")
	t.Cleanup(func() {
		for _, text := range r.noted("sleep") {
			if pid, err := strconv.Atoi(text); err != nil || syscall.Kill(pid, syscall.SIGKILL) != nil {
				t.Error("the program that holds the output ended before the row did")
			}
		}
	})
	got := r.run("-test.timeout=20s")
	got.checkParts(t, 1, "1 of 4: PASS", "2 of 4: PASS", "3 of 4: FAIL (output not read to its end)", "4 of 4: PASS")
}

func TestExecPartsExitZero(t *testing.T) {
	r := newPartsRun(t, "TestB=exit0")
	got := r.run("-test.paniconexit0", "-test.timeout=20s")
	got.checkParts(t, 2, "1 of 4: PASS", "2 of 4: FAIL (exit 2)", "3 of 4: PASS", "4 of 4: PASS")
	got.checkText(t, true, "unexpected call to os.Exit(0) during test")
}

func TestExecPartsTimeout(t *testing.T) {
	r := newPartsRun(t, "TestB=hang")
	started := time.Now()
	got := r.goTest(true, "./internal/localcell", "-timeout=5s")
	// Go stops the wrapper itself one minute after the limit.
	if took := time.Since(started); took >= time.Minute {
		t.Errorf("the run ended after %s", took)
	}
	got.checkParts(t, 1, "1 of 4: PASS", "2 of 4: FAIL (exit 2)", "3 of 4: PASS", "4 of 4: PASS")
	got.checkText(t, true, "panic: test timed out after 5s")
}

func TestExecPartsInterrupt(t *testing.T) {
	r := newPartsRun(t, "TestA=signal TestB=signal TestC=signal TestD=signal")
	cmd := r.direct("-test.timeout=20s")
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatal("start the wrapper")
	}
	ready := func() bool {
		return !slices.ContainsFunc(partsTests[:4], func(name string) bool { return r.noted(name+".ready") == nil })
	}
	for deadline := time.Now().Add(10 * time.Second); !ready(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatal("the parts did not start")
		}
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal("signal the wrapper")
	}
	got := completedProcess(nil, cmd.Wait())
	got.output = output.String()
	for _, name := range partsTests[:4] {
		if text := r.noted(name + ".signal"); len(text) != 1 || text[0] != "terminated" {
			got.log(t, "parts")
			t.Fatalf("the signal did not reach the part of %s", name)
		}
		if pid, err := strconv.Atoi(r.noted(name)[0]); err != nil || !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			t.Fatalf("the process of %s is left", name)
		}
	}
	// Each part took the signal as the end of its wait and passed, so only the signal makes the run red.
	got.checkParts(t, 1, "1 of 4: PASS", "2 of 4: PASS", "3 of 4: PASS", "4 of 4: PASS")
	got.checkText(t, true, "text of TestA", "text of TestD", "store-runner: FAIL interrupted by terminated\n")
	r.checkScratch(t, "the wrapper left its scratch folder")
}

func TestExecPartsSurroundings(t *testing.T) {
	r := newPartsRun(t, "TestA=show TestB=show TestC=show TestD=show")
	cmd := r.direct("-test.timeout=20s", "-test.gocoverdir="+t.TempDir())
	output, err := cmd.CombinedOutput()
	completedProcess(output, err).checkParts(t, 0, "1 of 4: PASS", "2 of 4: PASS", "3 of 4: PASS", "4 of 4: PASS")
	folders := make(map[string]bool)
	for _, name := range partsTests[:4] {
		var got map[string]string
		if err := json.Unmarshal([]byte(strings.Join(r.noted(name+".seen"), "")), &got); err != nil {
			t.Fatalf("read what %s saw", name)
		}
		folder := got["GOCOVERDIR"]
		if got["gocoverdir"] != folder || filepath.Dir(filepath.Dir(folder)) != r.tmp || folders[folder] {
			t.Errorf("the part of %s has no coverage folder of its own in the scratch folder", name)
		}
		folders[folder] = true
		for key, want := range map[string]string{
			"dir": cmd.Dir, "PWD": cmd.Dir, "TMPDIR": r.tmp, "caller": "the caller's", "input": `"" <nil>`, "SIGINT ignored": "false",
		} {
			if got[key] != want {
				t.Errorf("the part of %s has %s %q, want %q", name, key, got[key], want)
			}
		}
	}
	r.checkScratch(t, "the wrapper left its scratch folder")
}

func TestExecPartsOtherPackages(t *testing.T) {
	for _, row := range []struct {
		name, pkg string
		options   []string // Nil: the parts file.
	}{
		{"trust", "./internal/localcell/trust", nil},
		{"no_option", "./internal/localcell", []string{"-workers", "1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newPartsRun(t, "TestA=args")
			if row.options != nil {
				r.execOptions = row.options
			}
			shim := filepath.Join(t.TempDir(), "shim")
			script := "#!/bin/sh\nprintf '%s\\n' \"$$\" \"$@\" >\"$PARTS_NOTES/given\"\nexec \"$@\"\n"
			if err := os.WriteFile(shim, []byte(script), 0o700); err != nil {
				t.Fatal("write the shim")
			}
			r.execPrefix = []string{shim}
			got := r.goTest(true, row.pkg, "-shuffle=7")
			given, ran := r.noted("given"), r.noted("args")
			if got.status != 0 || len(ran) < 3 || len(given) < 4 {
				got.log(t, "parts")
				t.Fatalf("go test ended with %d, having run the program with %q", got.status, ran)
			}
			// The shim noted its process, the wrapper, the two words of its options, then the program and go's arguments.
			if want := append(given[:1:1], given[4:]...); !slices.Equal(ran, want) {
				t.Fatalf("the process and arguments of the program are %q, want the wrapper's %q", ran, want)
			}
			if slices.ContainsFunc(ran, func(word string) bool { return strings.HasPrefix(word, "-test.run") }) {
				t.Fatal("the program got a pattern")
			}
		})
	}
}

func TestExecPartsOption(t *testing.T) {
	for _, row := range []struct {
		name, flag string
		options    []string
		want       string
	}{
		{"relative", "-test.timeout=20s", []string{"-parts", "localcell-parts"}, "path must be absolute"},
		{"no_value", "", []string{"-parts"}, "path must be absolute"},
		{"test2json", "-test.v=test2json", nil, "test2json output is unsupported"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newPartsRun(t, "")
			if row.options != nil {
				r.execOptions = row.options
			}
			cmd := r.direct(row.flag)
			if row.flag == "" {
				cmd.Args = cmd.Args[:2] // The option is the last word.
			}
			output, err := cmd.CombinedOutput()
			got := completedProcess(output, err)
			if want := "store-runner: FAIL parts: " + row.want + "\n"; got.status != 2 || got.output != want {
				t.Fatalf("status %d and output %q, want status 2 and only %q", got.status, got.output, want)
			}
			r.checkNothingRan()
		})
	}
}

// A signal ends the wrapper although nobody reads the output that fills its pipe.
func TestExecPartsStuckReader(t *testing.T) {
	r := newPartsRun(t, "")
	r.standIn(`TestA\n`, `
i=0
while [ $i -lt 2000 ]; do printf '%0100d\n' $i; i=$((i + 1)); done
: >"$PARTS_NOTES/printed"
exit 1
`)
	r.write("^(TestA)$")
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal("make an output that nobody reads")
	}
	defer func() { _ = reader.Close() }()
	cmd := r.direct("-test.timeout=20s")
	cmd.Stdout, cmd.Stderr = writer, writer
	err = cmd.Start()
	_ = writer.Close()
	if err != nil {
		t.Fatal("start the wrapper")
	}
	for deadline := time.Now().Add(10 * time.Second); r.noted("printed") == nil && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal("signal the wrapper")
	}
	if got := completedProcess(nil, cmd.Wait()); got.status != 1 {
		t.Fatalf("the wrapper ended with %d, want 1 without a reader", got.status)
	}
	r.checkScratch(t, "the wrapper left its scratch folder")
}

// The failures of the wrapper itself: each is one line, and the run is red.
func TestExecPartsOwnFailure(t *testing.T) {
	for _, row := range []struct{ name, script, want string }{
		{"output", "", "store-runner: FAIL output: cannot write the results of the parts\n"},
		{"make_scratch", "", "store-runner: FAIL cannot create scratch directory\n"},
		{"remove_scratch", "chmod 500 \"${GOCOVERDIR%/*}\"\n", "store-runner: FAIL cannot remove scratch directory\n"},
		{"start", "", "localcell part 1 of 1: FAIL (not started) 0.0s\nlocalcell part 1 of 1, its output:\n\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.name == "remove_scratch" && os.Geteuid() == 0 {
				t.Skip("NOT RUN root removes a folder without permission")
			}
			r := newPartsRun(t, "")
			names := `TestA\n`
			if row.name == "start" {
				names += `'; mv "$0" "$0-gone"; printf '` // The program is gone once it has listed its tests.
			}
			r.standIn(names, row.script)
			r.write("^(TestA)$")
			cmd := r.direct("-test.timeout=20s")
			var output bytes.Buffer
			cmd.Stderr = &output
			switch row.name {
			case "output":
				reader, writer, err := os.Pipe()
				if err != nil || reader.Close() != nil {
					t.Fatal("make an output that nobody reads")
				}
				defer func() { _ = writer.Close() }()
				cmd.Stdout = writer
			case "make_scratch":
				cmd.Env = append(cmd.Env, "TMPDIR="+filepath.Join(r.tmp, "absent"))
			case "start":
				cmd.Stdout = &output
			}
			got := completedProcess(nil, cmd.Run())
			scratch, err := filepath.Glob(filepath.Join(r.tmp, "*"))
			if err != nil || (len(scratch) != 0) != (row.name == "remove_scratch") {
				t.Errorf("the wrapper left %d scratch folders", len(scratch))
			}
			for _, folder := range scratch {
				_ = os.Chmod(folder, 0o700)
			}
			if got.status != 1 || output.String() != row.want {
				t.Fatalf("status %d and output %q, want status 1 and only %q", got.status, output.String(), row.want)
			}
		})
	}
}
