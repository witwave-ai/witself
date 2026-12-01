//go:build !windows

package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestExecWorkerLaunchRefusals(t *testing.T) {
	control, stop := interruptionContext(time.Second)
	t.Cleanup(func() {
		stop()
		control.stopTimer()
	})
	r := routedRun{
		runControl: control,
		workers:    1,
		names:      []string{"TestOne", "TestTwo"},
		binary:     "/bin/true",
		scratch:    t.TempDir(),
	}
	worker := workerPlan{
		workerLocation: workerLocation{phase: "parallel"},
		names:          []string{"TestTwo"},
		selection:      "-test.run=^(TestOne)$",
	}

	cmd, _, err := r.workerCommand(worker)
	if err != nil || cmd == nil || !slices.Contains(cmd.Args, "-test.run=^(TestTwo)$") {
		t.Fatal("single worker did not derive its own selection")
	}
	oversized := worker
	oversized.names = []string{"Test" + strings.Repeat("x", maxTestRunBytes)}
	result := r.runWorker(oversized)
	if got := result.unstarted; got == nil || got.Error() != "store-runner: FAIL worker: selection exceeds size limit" {
		t.Error("single worker did not return its selection-size refusal")
	}

	r.deadline = time.Now().Add(-time.Second)
	cmd, _, err = r.workerCommand(worker)
	if cmd != nil || err == nil || err.Error() != "store-runner: FAIL worker: deadline exceeded" {
		t.Error("expired single worker did not return its legacy deadline refusal")
	}

	r.deadline = time.Time{}
	r.workers = 2
	writeExecModule(t, filepath.Join(r.scratch, "worker-parallel-0"), "blocked\n")
	result = r.runWorker(worker)
	if got := result.unstarted; got == nil || got.Error() != "store-runner: FAIL worker-parallel-0: cannot create coverage directory" {
		t.Error("fan-out worker did not return its coverage-directory refusal")
	}
}

func TestExecWorkerConverterStartupCancellation(t *testing.T) {
	control, stop := interruptionContext(time.Second)
	t.Cleanup(func() {
		stop()
		control.stopTimer()
	})
	r := routedRun{
		runControl: control,
		workers:    2,
		binary:     "/bin/true",
		converter:  "/bin/true",
		scratch:    t.TempDir(),
	}
	worker := workerPlan{workerLocation: workerLocation{phase: "parallel"}}
	result := make(chan workerExecution, 1)
	func() {
		// Keep the converter at the startProcess launch lock while the worker
		// finishes preparing its coverage directory and transcript.
		control.mu.Lock()
		defer control.mu.Unlock()
		defer control.cancel(context.Canceled)
		go func() { result <- r.runWorker(worker) }()
		deadline := time.Now().Add(5 * time.Second)
		for {
			spools, err := filepath.Glob(filepath.Join(r.scratch, "output-*.json"))
			if err != nil || time.Now().After(deadline) {
				t.Fatal("worker did not prepare its transcript before converter launch")
			}
			if len(spools) == 1 {
				break
			}
			time.Sleep(time.Millisecond)
		}
	}()
	execution := <-result
	if execution.transcript.renderer != nil {
		_ = execution.transcript.renderer.file.Close()
	}
	if !errors.Is(execution.unstarted, context.Canceled) {
		t.Error("canceled private converter launch lost the worker cancellation")
	}
}

const workerDescriptorProbe = "STORETEST_WORKER_DESCRIPTOR_PROBE"

func TestExecWorkerDescriptorRefusals(t *testing.T) {
	if mode := os.Getenv(workerDescriptorProbe); mode != "" {
		checkWorkerDescriptorRefusal(t, mode)
		return
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal("locate descriptor test helper binary")
	}
	for _, mode := range []string{"pipe", "spool"} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestExecWorkerDescriptorRefusals$", "-test.count=1")
			cmd.Env = []string{workerDescriptorProbe + "=" + mode}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("worker descriptor probe failed: %s", out)
			}
		})
	}
}

func checkWorkerDescriptorRefusal(t *testing.T, mode string) {
	t.Helper()
	r := routedRun{
		runControl: &runControl{ctx: context.Background()},
		workers:    2,
		binary:     "/bin/true",
		scratch:    t.TempDir(),
	}
	// Initialize the Go runtime poller before restricting descriptors.
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal("initialize descriptor probe pipes")
	}
	_ = reader.Close()
	_ = writer.Close()

	var limits unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_NOFILE, &limits); err != nil {
		t.Fatal("read descriptor probe resource limit")
	}
	limits.Cur = min(limits.Cur, 32)
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &limits); err != nil {
		t.Fatal("lower descriptor probe resource limit")
	}
	var files []*os.File
	defer func() {
		for _, file := range files {
			_ = file.Close()
		}
	}()
	for {
		file, err := os.Open(os.DevNull)
		if errors.Is(err, syscall.EMFILE) {
			break
		}
		if err != nil {
			t.Fatal("fill descriptor probe resource limit")
		}
		files = append(files, file)
	}
	want := "store-runner: FAIL converter: cannot create pipe"
	if mode == "spool" {
		if len(files) < 2 {
			t.Fatal("reserve two descriptors for the converter pipe")
		}
		_ = files[len(files)-1].Close()
		_ = files[len(files)-2].Close()
		files = files[:len(files)-2]
		want = "store-runner: FAIL output: cannot create spool"
	}
	execution := r.runWorker(workerPlan{workerLocation: workerLocation{phase: "parallel"}})
	if execution.unstarted == nil || execution.unstarted.Error() != want {
		t.Errorf("worker did not return %q", want)
	}
}

func TestExecFanoutConverterFaults(t *testing.T) {
	f := newFanoutFixture(t)
	for _, row := range []struct {
		name, diagnostic string
	}{
		{"late-death", "store-runner: FAIL converter: exited 137\n"},
		{"missing-seed", "store-runner: FAIL worker did not report -test.shuffle 573\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newFanoutRun(t, f)
			cmd := r.fanoutCommand(t)
			fanoutFaultConverter(t, r, cmd, row.name)

			r.run(t, cmd, 1, row.diagnostic)
			ledger := r.checkLedger(t, "store-ledger: FAIL accounting receipt absent\n")
			wallMatch := regexp.MustCompile(`(?m)^worker exclusive 0: wall=(\S+) exit=0 names=`).FindStringSubmatch(ledger)
			if len(wallMatch) != 2 {
				t.Fatal("ledger did not report the exclusive worker's wall time")
			}
			if wall, err := time.ParseDuration(wallMatch[1]); err != nil || wall < 80*time.Millisecond {
				t.Error("ledger lost the exclusive worker's measured wall time")
			}
			for _, name := range f.names {
				if !strings.Contains(ledger, " "+name+" 1 1 ") {
					t.Errorf("converter fault lost the start or terminal for %s", name)
				}
			}
			r.checkConverters(t, 3)
		})
	}
}

func fanoutFaultConverter(t *testing.T, r *fanoutRun, cmd *exec.Cmd, scenario string) {
	t.Helper()
	cmd.Env = append(cmd.Env, "FANOUT_CONVERTER_FAULT="+scenario)
	const converter = `#!/bin/sh
printf '%s\n' "$$" > "$FANOUT_RECEIPTS/converter-$$"
events="$FANOUT_RECEIPTS/events-$$"
"$FANOUT_CONVERTER" "$@" > "$events" || exit 85
if grep -Fq 'fixture output parallel-1' "$events"; then
	grep -Fq '"Output":"-test.shuffle 573\n"' "$events" || exit 87
	case "$FANOUT_CONVERTER_FAULT" in
	late-death)
		tail -n 1 "$events" | grep -Fq '"Action":"pass"' || exit 86
		cat "$events" || exit 88
		rm "$events" || exit 89
		kill -KILL "$$"
		;;
	missing-seed)
		grep -Fv '"Output":"-test.shuffle 573\n"' "$events" || exit 90
		rm "$events" || exit 91
		exit 0
		;;
	missing-failed-coverage)
		tail -n 1 "$events" | grep -Fq '"Action":"fail"' || exit 93
		grep -Fq '"Output":"coverage: 100.0% of statements\n"' "$events" || exit 94
		grep -Fv '"Output":"coverage: 100.0% of statements\n"' "$events" || exit 95
		rm "$events" || exit 96
		exit 0
		;;
	esac
fi
cat "$events" || exit 92
rm "$events"
`
	writeFanoutConverter(t, r, converter)
}

func writeFanoutConverter(t *testing.T, r *fanoutRun, script string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, "probe-converter"), []byte(script), 0700); err != nil {
		t.Fatal("write converter fault fixture")
	}
}

func TestExecFanoutConverterStartRefusal(t *testing.T) {
	r := newFanoutRun(t, newFanoutFixture(t))
	cmd := r.fanoutCommand(t)
	// The probe is still executable and passes the argument check. The kernel
	// refuses to start it because its interpreter is absent.
	writeFanoutConverter(t, r, "#!"+filepath.Join(r.dir, "missing-interpreter")+"\n")

	r.run(t, cmd, 1, "store-runner: FAIL converter: cannot start\n")
	r.checkLedger(t, "store-ledger: FAIL tests missing\n")
	r.checkConverters(t, 0)
	r.assertNoSlot(t, 0)
	r.assertNoSlot(t, 1)
}

func TestExecFanoutConverterDoesNotReceiveWorkerSignal(t *testing.T) {
	r := newFanoutRun(t, newFanoutFixture(t))
	r.scenario = "interrupt-exclusive"
	cmd := r.fanoutCommand(t)
	writeFanoutConverter(t, r, `#!/bin/sh
trap 'printf TERM > "$FANOUT_RECEIPTS/private-converter-relay"' TERM
printf '%s\n' "$$" > "$FANOUT_RECEIPTS/converter-$$"
printf ready > "$FANOUT_RECEIPTS/private-converter-ready"
"$FANOUT_CONVERTER" "$@"
`)
	if err := cmd.Start(); err != nil {
		t.Fatal("start fan-out converter relay fixture")
	}
	waited := false
	defer func() {
		if !waited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	awaitFanoutFile(t, r, "private-converter-ready")
	awaitFanoutFile(t, r, "exclusive")
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal("signal runner during exclusive worker")
	}
	err := cmd.Wait()
	waited = true
	if got := completedProcess(nil, err); got.status != 96 {
		t.Fatalf("converter relay run exit=%d, want worker status 96", got.status)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "receipts", "private-converter-relay")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("private converter received the worker's SIGTERM")
	}
	if got := readProcessFile(t, filepath.Join(r.dir, "receipts", "exclusive.signal"), "exclusive worker did not observe SIGTERM"); string(got) != "TERM" {
		t.Fatal("exclusive worker received the wrong signal")
	}
	r.checkConverters(t, 1)
	r.checkScratch(t)
}

func TestExecFanoutCoverageWithoutWorkerReceipt(t *testing.T) {
	f := newFanoutFixture(t)
	r := newFanoutRun(t, f)
	r.scenario = "fail-slot"
	cmd := r.fanoutCommand(t)
	fanoutFaultConverter(t, r, cmd, "missing-failed-coverage")

	out := r.run(t, cmd, 1)
	requireFanoutText(t, out, "fixture failure parallel-1", "coverage: 100.0% of statements\n")
	if strings.Contains(out, "store-runner: FAIL coverage:") {
		t.Error("valid abnormal profile was rejected when its worker omitted a coverage receipt")
	}
	blocks := profileBlocks(t, r.profile, "runner did not publish valid abnormal profile")
	if len(blocks) != 1 || blocks[0].Count != uint64(len(f.names)+1) {
		t.Fatal("merged profile lost a failed worker's coverage")
	}
	r.checkLedger(t, "store-ledger: FAIL accounting receipt absent\n")
	r.checkConverters(t, 3)
}

func TestExecFanoutRejectsAbnormalWorkerProfileStructure(t *testing.T) {
	denominator, err := ParseProfile([]byte("mode: count\n" + storePackage + "/cover.go:1.1,1.10 1 0\n"))
	if err != nil {
		t.Fatal("parse fixture coverage denominator")
	}
	path := filepath.Join(t.TempDir(), "worker.cover")
	writeExecModule(t, path, "mode: count\n")
	r := routedRun{}
	worker := workerPlan{workerLocation: workerLocation{phase: "parallel", index: 1}}
	for _, row := range []struct {
		name, path, reason string
	}{
		{"unreadable-file", t.TempDir(), "cannot read worker profile"},
		{"missing-block", path, "block missing from worker profile: " + storePackage + "/cover.go:1.1,1.10"},
	} {
		t.Run(row.name, func(t *testing.T) {
			execution := workerExecution{row: workerRow{workerPlan: worker, status: 2}, profile: row.path}
			_, err := r.collectWorkerCoverage(execution, denominator)
			want := "store-runner: FAIL coverage: worker parallel/1: " + row.reason
			if err == nil || err.Error() != want {
				t.Errorf("abnormal worker profile was refused with %v, want %q", err, want)
			}
		})
	}
}

func TestExecFanoutCoverageWithoutStatements(t *testing.T) {
	f := newFanoutFixture(t)
	writeExecModule(t, filepath.Join(f.dir, "cover.go"), "package store\n")
	writeExecModule(t, filepath.Join(f.dir, "hit_test.go"), "package store\nfunc hit() {}\n")
	buildFanoutFixture(t, f, "-covermode=count")
	r := newFanoutRun(t, f)

	out := r.run(t, r.fanoutCommand(t), 0)
	if want := "-test.shuffle 573\nPASS\ncoverage: [no statements]\n"; out != want {
		t.Error("fan-out output differed from the exact no-statements coverage receipt")
	}
	if got := readProcessFile(t, r.profile, "merged no-statements profile missing"); string(got) != "mode: count\n" {
		t.Error("merged no-statements profile differed from the mode line")
	}
	r.checkLedger(t, "store-ledger: PASS\n")
	r.checkConverters(t, 3)
}

func TestExecFanoutUnpublishableProfile(t *testing.T) {
	r := newFanoutRun(t, newFanoutFixture(t))
	if err := os.Mkdir(r.profile, 0700); err != nil {
		t.Fatal("create directory at profile destination")
	}
	marker := filepath.Join(r.profile, "existing")
	writeExecModule(t, marker, "keep\n")

	r.run(t, r.fanoutCommand(t), 1, "store-runner: FAIL coverage: cannot publish profile\n")
	r.checkLedger(t, "store-ledger: FAIL accounting receipt absent\n")
	r.checkConverters(t, 3)
	if after := readProcessFile(t, marker, "profile publication removed existing destination"); string(after) != "keep\n" {
		t.Fatal("profile publication changed existing destination")
	}
}

func TestExecFanoutBootstrapDeadline(t *testing.T) {
	f := newFanoutFixture(t)
	for _, phase := range []string{"list", "denominator"} {
		t.Run(phase, func(t *testing.T) {
			r := newFanoutRun(t, f)
			r.timeout = "2s"
			fixture := *f
			fixture.binary = filepath.Join(r.dir, "bootstrap-delay")
			const script = `#!/bin/sh
case "$*" in
*'-test.list '*)
	if [ "$FANOUT_DELAY_PHASE" = list ]; then
		printf '%s\n' "$$" > "$FANOUT_RECEIPTS/delayed-pid"
		exec sleep 2.6
	fi
	sleep 1.2
	;;
*'-test.run=^$'*)
	printf '%s\n' "$$" > "$FANOUT_RECEIPTS/delayed-pid"
	sleep 1.2
	;;
esac
exec "$FANOUT_REAL_BINARY" "$@"
`
			if err := os.WriteFile(fixture.binary, []byte(script), 0700); err != nil {
				t.Fatal("write bootstrap delay fixture")
			}
			r.fanoutFixture = &fixture
			cmd := r.fanoutCommand(t)
			cmd.Env = append(cmd.Env, "FANOUT_REAL_BINARY="+f.binary, "FANOUT_DELAY_PHASE="+phase)

			r.run(t, cmd, 1, "store-runner: FAIL "+phase+": deadline exceeded\n")
			r.checkConverters(t, 0)
			for _, role := range []string{"denominator", "exclusive", "parallel-0", "parallel-1"} {
				if _, err := os.Stat(filepath.Join(r.dir, "receipts", role)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("%s ran after %s exhausted the deadline", role, phase)
				}
			}
			if phase == "denominator" {
				r.receipt(t, "list")
			}
			pidText := readProcessFile(t, filepath.Join(r.dir, "receipts", "delayed-pid"), "missing delayed process receipt")
			pid := fanoutPID(t, map[string]string{"pid": strings.TrimSpace(string(pidText))})
			if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
				t.Fatal("deadline did not reap delayed bootstrap process")
			}
		})
	}
}
