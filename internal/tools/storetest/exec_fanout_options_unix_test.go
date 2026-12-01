//go:build !windows

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func TestExecRouteOptionBoundaries(t *testing.T) {
	const usage = "store-runner: FAIL usage: [-route import-path] [-converter absolute-path] test-binary [test-flags]"
	const badConverter = "store-runner: FAIL converter: path must be an absolute executable regular file"
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"empty", nil, usage},
		{"missing_route", []string{"-route"}, usage},
		{"empty_route", []string{"-route", "", "fixture.test"}, usage},
		{"missing_converter", []string{"-converter"}, usage},
		{"bad_converter", []string{"-converter", "relative", "fixture.test"}, badConverter},
		{"nondecimal_workers", []string{"-workers", "0x2", "fixture.test"}, "store-runner: FAIL invalid worker count"},
		{"overflowing_workers", []string{"-workers", "256", "fixture.test"}, "store-runner: FAIL invalid worker count"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := routeArgs(tc.args)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("route option error = %v, want %q", err, tc.want)
			}
		})
	}
	for _, tc := range []struct{ name, flag, want string }{
		{"default", "", "github.com/witwave-ai/witself/internal/store"},
		{"explicit", "example.com/fixture/internal/store", "example.com/fixture/internal/store"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"fixture.test", "-test.v=test2json"}
			if tc.flag != "" {
				args = append([]string{"-route", tc.flag}, args...)
			}
			op, binary, err := routeArgs(args)
			if err != nil || op.target != tc.want || op.workers != 1 ||
				!slices.Equal(binary, []string{"fixture.test", "-test.v=test2json"}) {
				t.Fatalf("route arguments = %#v, %q, %v, want target %q, one worker and original binary arguments", op, binary, err, tc.want)
			}
		})
	}
}

func TestExecFanoutPlanRefusal(t *testing.T) {
	f := newFanoutFixture(t)
	path := filepath.Join(f.dir, "store_test.go")
	source := readProcessFile(t, path, "read fan-out fixture registration")
	const name = "TestSyncCaptureStaleSnapshots"
	registration := "\nfunc " + name + "(t *testing.T) { fanoutTest(t) }\n"
	if !strings.Contains(string(source), registration) {
		t.Fatal("fixture registration missing the mandatory inventory witness")
	}
	writeExecModule(t, path, strings.Replace(string(source), registration, "\n", 1))
	buildFanoutFixture(t, f, "-covermode=count")
	r := newFanoutRun(t, f)
	out := r.run(t, r.fanoutCommand(t), 1)
	requireFanoutText(t, out, "store-runner: FAIL invalid worker plan: exclusive name "+name+" is not listed\n")
	r.checkConverters(t, 0)
}

func TestExecFinishStatusPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		workers, status, want int
		late, canceled        bool
	}{
		{name: "single_late_signal", workers: 1, status: 17, want: 1, late: true},
		{name: "single_canceled", workers: 1, status: 17, want: 1, canceled: true},
		{name: "fanout_canceled_without_status", workers: 2, want: 1, canceled: true},
		{name: "fanout_canceled_with_status", workers: 2, status: 17, want: 17, canceled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WITSELF_STORE_TEST_LEDGER", "")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.canceled {
				cancel()
			}
			file, err := os.CreateTemp(t.TempDir(), "output")
			if err != nil {
				t.Fatal("open test output:", err)
			}
			defer func() { _ = file.Close() }()
			control := &runControl{ctx: ctx, output: t.Context()}
			output, err := newConsumerOutput(file, control)
			if err != nil {
				t.Fatal("create consumer output:", err)
			}
			r := &routedRun{runControl: control, workers: tc.workers, stdout: output, stderr: output, rows: []workerRow{{status: tc.status}}}
			status := r.finish(func() os.Signal {
				if tc.late {
					return syscall.SIGTERM
				}
				return nil
			})
			if status != tc.want {
				t.Fatalf("finished runner status = %d, want %d", status, tc.want)
			}
		})
	}
}

func TestExecFanoutFileLedgerAccountingError(t *testing.T) {
	names := []string{"TestLeft"}
	r := &routedRun{
		runControl: &runControl{ctx: t.Context()},
		names:      names,
		workers:    2,
		assignment: storePlan{
			first: testSlot{assigned: names},
		},
	}
	_, err := r.fileLedger("")
	if err == nil || !strings.Contains(err.Error(), "missing observation") {
		t.Fatalf("file ledger accounting error = %v, want missing observation", err)
	}
}

func TestExecSingleWorkerStartRefusal(t *testing.T) {
	f := newFanoutFixture(t)
	r := newFanoutRun(t, f)
	r.workers, r.scenario = 1, "exclusive-start-refusal"
	out := r.run(t, r.command(t), 1, "store-runner: FAIL worker: cannot start test binary\n")
	if strings.Contains(out, "store-runner: FAIL coverage:") {
		t.Fatal("an unstarted single worker attempted profile validation")
	}
}

func TestExecSingleWorkerConverterResult(t *testing.T) {
	f := newFanoutFixture(t)
	converterCommand := func(t *testing.T, r *fanoutRun, script string) *exec.Cmd {
		t.Helper()
		cmd := r.command(t)
		writeFanoutConverter(t, r, script)
		cmd.Args[slices.Index(cmd.Args, "-converter")+1] = filepath.Join(r.dir, "probe-converter")
		cmd.Env = append(cmd.Env, "FANOUT_CONVERTER="+r.converter)
		return cmd
	}
	t.Run("finished_converter_dies", func(t *testing.T) {
		r := newFanoutRun(t, f)
		r.workers = 1
		cmd := converterCommand(t, r, `#!/bin/sh
"$FANOUT_CONVERTER" "$@" || exit "$?"
kill -KILL "$$"
`)
		r.run(t, cmd, 1, "store-runner: FAIL converter: exited 137\n")
	})
	t.Run("interrupt_after_converter_output", func(t *testing.T) {
		r := newFanoutRun(t, f)
		r.workers, r.scenario = 1, "fail-single"
		cmd := converterCommand(t, r, `#!/bin/sh
"$FANOUT_CONVERTER" "$@" || exit "$?"
printf '%s\n' "$$" > "$FANOUT_RECEIPTS/finished-converter"
while [ ! -f "$FANOUT_RECEIPTS/release-failed-replay" ]; do sleep 0.01; done
`)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Start(); err != nil {
			t.Fatal("start interrupted lone-worker converter fixture:", err)
		}
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
		})
		awaitFanoutFile(t, r, "finished-converter")
		interruptF6Replay(t, filepath.Join(r.dir, "receipts"), cmd.Process.Pid, "interrupt lone worker after converter output")
		err := cmd.Wait()
		got := completedProcess(out.Bytes(), err)
		if !strings.Contains(got.output, "store-runner: FAIL interrupted by terminated; 0 results missing\n") {
			t.Errorf("closing-converter interruption lost its report: %q", got.output)
		}
		if got.status != 1 {
			t.Fatalf("interrupted lone-worker runner status = %d, want 1", got.status)
		}
		if !strings.Contains(got.output, "FAIL\tgithub.com/witwave-ai/witself/internal/store\t") {
			t.Fatal("interruption hid the failed worker's closing output")
		}
		r.checkScratch(t)
	})
}

func TestExecFanoutWorkerEnvironment(t *testing.T) {
	covered := newFanoutFixture(t)
	uncovered := *covered
	uncovered.binary = filepath.Join(t.TempDir(), "uncovered.test")
	buildFanoutFixture(t, &uncovered)

	for _, workers := range []int{2, 3} {
		for _, coverage := range []bool{false, true} {
			for _, preset := range []bool{false, true} {
				t.Run(fmt.Sprintf("workers=%d/coverage=%t/preset=%t", workers, coverage, preset), func(t *testing.T) {
					fixture := covered
					if !coverage {
						fixture = &uncovered
					}
					r := newFanoutRun(t, fixture)
					r.workers = workers
					cmd := r.fanoutCommand(t)
					if !coverage {
						cmd.Args = slices.DeleteFunc(cmd.Args, func(arg string) bool {
							return strings.HasPrefix(arg, "-test.coverprofile=")
						})
					}
					presetDir := ""
					if preset {
						presetDir = t.TempDir()
						cmd.Env = append(cmd.Env, "GOCOVERDIR="+presetDir)
					}
					cmd.Env = append(cmd.Env, "FANOUT_ENV_EXACT=value with spaces=and equals", "FANOUT_ENV_EMPTY=",
						runnerDatabaseEnv+"="+fanoutDSN+" application_name='quoted fixture option'")
					inherited := cmd.Environ()
					r.run(t, cmd, 0)

					roles := []string{"exclusive", "parallel-0", "parallel-1", "parallel-2"}[:workers+1]
					databases := []string{"fixture_primary", "fixture_primary", "fixture_secondary", "fixture_tertiary"}
					seen := make(map[string]bool, len(roles))
					for i, role := range roles {
						row := requireFanoutWorkerEnvironment(t, r, inherited, role, databases[i])
						dir := row["coverdir"]
						if dir == presetDir || !strings.HasPrefix(dir, r.scratch+string(os.PathSeparator)) || seen[dir] {
							t.Fatalf("%s did not receive its own private GOCOVERDIR", role)
						}
						seen[dir] = true
						if coverage && (row["flagdir"] != dir || row["profile"] == "") ||
							!coverage && (row["flagdir"] != "" || row["profile"] != "") {
							t.Fatalf("%s worker coverage arguments disagree with requested coverage=%t", role, coverage)
						}
					}
				})
			}
		}
	}
}

func requireFanoutWorkerEnvironment(t *testing.T, r *fanoutRun, inherited []string, role, database string) map[string]string {
	t.Helper()
	expected := slices.DeleteFunc(slices.Clone(inherited), func(entry string) bool {
		return strings.HasPrefix(entry, "GOCOVERDIR=")
	})
	for i, entry := range expected {
		if strings.HasPrefix(entry, runnerDatabaseEnv+"=") {
			expected[i] = strings.Replace(entry, "dbname=fixture_primary", "dbname="+database, 1)
		}
	}
	slices.Sort(expected)
	digest := sha256.Sum256([]byte(strings.Join(expected, "\x00")))
	row := r.receipt(t, role)
	if row["environment"] != base64.StdEncoding.EncodeToString(digest[:]) {
		t.Fatalf("%s environment changed outside GOCOVERDIR and the assigned database", role)
	}
	return row
}

func TestExecFanoutMissingWorkerCount(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), fanoutRunner(t), "-workers")
	cmd.Env = []string{"WITSELF_HOME=" + t.TempDir(), "DSH_HOME=" + t.TempDir()}
	requireFanoutOptionResult(t, cmd, 2, "store-runner: FAIL invalid worker count\n")
}

func TestExecFanoutOptionOrder(t *testing.T) {
	f := newFanoutFixture(t)
	const target = "example.invalid/option-order/internal/store"
	writeExecModule(t, filepath.Join(f.dir, "..", "..", "go.mod"), "module example.invalid/option-order\n\ngo 1.27\n")
	var visit func(order []string, remaining []string)
	visit = func(order []string, remaining []string) {
		if len(remaining) != 0 {
			for i, flag := range remaining {
				visit(append(order, flag), slices.Delete(slices.Clone(remaining), i, i+1))
			}
			return
		}
		t.Run(strings.Join(order, ","), func(t *testing.T) {
			r := newFanoutRun(t, f)
			cmd := r.command(t)
			values := map[string]string{
				"-route": target, "-converter": r.converter, "-workers": "2", "-allocation": r.allocation,
			}
			args := []string{cmd.Args[0]}
			for _, flag := range order {
				args = append(args, flag, values[flag])
			}
			binary := slices.Index(cmd.Args, r.binary)
			cmd.Args = append(args, cmd.Args[binary:]...)
			const output = "-test.shuffle 573\nPASS\ncoverage: 100.0% of statements\n"
			requireFanoutOptionResult(t, cmd, 0, output)
			r.checkScratch(t)
		})
	}
	visit(nil, []string{"-route", "-converter", "-workers", "-allocation"})
}

func TestExecFanoutAllocationNameLength(t *testing.T) {
	f := newFanoutFixture(t)
	const prefix = "fixture_secondary"
	for _, size := range []int{63, 64} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			r := newFanoutRun(t, f)
			name := prefix + strings.Repeat("a", size-len(prefix))
			writeExecModule(t, r.allocation, "store-runner-allocation v1\nslot 1 "+name+"\n")
			cmd := r.command(t, "-workers", "2", "-allocation", r.allocation)
			if size == 63 {
				const output = "-test.shuffle 573\nPASS\ncoverage: 100.0% of statements\n"
				requireFanoutOptionResult(t, cmd, 0, output)
				requireFanoutWorkerEnvironment(t, r, cmd.Environ(), "parallel-1", name)
			} else {
				requireFanoutOptionResult(t, cmd, 2, "store-runner: FAIL worker 1 invalid database allocation\n")
				entries, err := os.ReadDir(filepath.Join(r.dir, "receipts"))
				if err != nil || len(entries) != 0 {
					t.Fatal("a refused allocation must start no test binary")
				}
			}
			r.checkScratch(t)
		})
	}
}

func requireFanoutOptionResult(t *testing.T, cmd *exec.Cmd, status int, output string) {
	t.Helper()
	raw, err := cmd.CombinedOutput()
	if got := completedProcess(raw, err); got.status != status || string(raw) != output {
		t.Fatalf("runner options: want exit %d and only %q, got exit %d and %q", status, output, got.status, raw)
	}
}
