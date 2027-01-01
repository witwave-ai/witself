//go:build linux

package localcell

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

var updateVersionFixtureLines = [3]string{"postgres (PostgreSQL) 16.13", "witself-server 2.1", "witself-worker 3.2"}

type updateVersionFixture struct {
	updateAttemptFixture
	programs [3]string
	markers  string
}

func newUpdateVersionFixture(t *testing.T, head int) updateVersionFixture {
	t.Helper()
	f := updateVersionFixture{
		updateAttemptFixture: newUpdateAttemptFixture(t, head),
		programs:             [3]string{"version-programs/postgres", "version-programs/server", "version-programs/worker"},
		markers:              t.TempDir(),
	}
	f.settle()
	updateHoldCheck(t, os.Mkdir(f.cell.path("version-programs"), 0o700))
	f.cell.cfg.Binaries.PostgresDir = f.cell.path("selected")
	return f
}

func updateVersionTestQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func updateVersionTestPrint(line string) string {
	return "printf '%s\\n' " + updateVersionTestQuote("  "+line+"  ") + "\n"
}

func (f updateVersionFixture) marker(slot int) string {
	return filepath.Join(f.markers, strconv.Itoa(slot))
}

func (f updateVersionFixture) program(path, marker, body string) string {
	f.t.Helper()
	script := "#!/bin/sh\nprintf x >> " + updateVersionTestQuote(marker) + "\n" + body
	updateHoldCheck(f.t, os.WriteFile(f.cell.path(path), []byte(script), 0o700))
	return updateProgressDigest([]byte(script))
}

func (f updateVersionFixture) permitsWith(bodies [3]string, serverState updatePermitState) {
	f.t.Helper()
	for n, slot := range [...]int{0, -1, 1, 2} {
		intent := f.record(updateAttemptFixtureExpected[n])
		state := updatePermitPermitted
		if slot >= 0 {
			body := bodies[slot]
			if body == "" {
				body = updateVersionTestPrint(updateVersionFixtureLines[slot])
			}
			intent.Program = f.programs[slot]
			intent.ProgramDigest = f.program(intent.Program, f.marker(slot), body)
		}
		if slot == 1 {
			state = serverState
		}
		f.write(intent, state)
	}
}

func (f updateVersionFixture) requireAbsent(path string) {
	f.t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		f.t.Fatalf("unexpected start marker %s, stat error = %v", filepath.Base(path), err)
	}
}

func (f updateVersionFixture) requireRefusal(lines [3]string, err error) {
	f.t.Helper()
	if err != errUpdateTargetVersions {
		f.t.Fatalf("version read did not give its fixed refusal: %v", err)
	}
	if lines != ([3]string{}) {
		f.t.Fatal("version refusal returned a partial result")
	}
}

func (f updateVersionFixture) requireLines(lines [3]string, err error) {
	f.t.Helper()
	updateHoldCheck(f.t, err)
	if lines != updateVersionFixtureLines {
		f.t.Fatalf("version lines = %q, want PostgreSQL, server, worker in that order", lines)
	}
}

func TestUpdateTargetVersionsRead(t *testing.T) {
	f := newUpdateVersionFixture(t, 14)
	order := filepath.Join(f.markers, "order")
	var bodies [3]string
	for slot, line := range updateVersionFixtureLines {
		bodies[slot] = fmt.Sprintf("printf '%%s' %d >> %s\n", slot, updateVersionTestQuote(order)) + updateVersionTestPrint(line)
	}
	f.permitsWith(bodies, updatePermitPermitted)
	before := updatePermitTree(t, f.cell.cfg.Root)

	lines, err := f.readUpdateTargetVersions(t.Context())
	f.requireLines(lines, err)
	for slot := range f.programs {
		raw, err := os.ReadFile(f.marker(slot))
		updateHoldCheck(t, err)
		if string(raw) != "x" {
			t.Fatalf("program %d did not run exactly once", slot)
		}
	}
	started, err := os.ReadFile(order)
	updateHoldCheck(t, err)
	if string(started) != "012" {
		t.Fatal("programs did not start in PostgreSQL, server, worker order")
	}
	if !maps.Equal(before, updatePermitTree(t, f.cell.cfg.Root)) {
		t.Fatal("version read changed the cell tree")
	}
}

func TestUpdateTargetVersionsSelection(t *testing.T) {
	t.Run("later_server_permit", func(t *testing.T) {
		f := newUpdateVersionFixture(t, 14)
		f.permitsWith([3]string{}, updatePermitPermitted)
		other := f.record(updateAttemptFixtureExpected[2])
		other.Attempt = "attempt_eeeeeeeeeeeeeeee"
		other.Program = "version-programs/other"
		marker := filepath.Join(f.markers, "other")
		other.ProgramDigest = f.program(other.Program, marker, updateVersionTestPrint(updateVersionFixtureLines[1]))
		f.write(other, updatePermitPermitted)

		lines, err := f.readUpdateTargetVersions(t.Context())
		f.requireLines(lines, err)
		f.requireAbsent(marker)
	})
	t.Run("head_13", func(t *testing.T) {
		f := newUpdateVersionFixture(t, 13)
		f.permitsWith([3]string{}, updatePermitPermitted)

		f.requireRefusal(f.readUpdateTargetVersions(t.Context()))
		f.requireAbsent(f.marker(0))
	})
	t.Run("server_only_bound", func(t *testing.T) {
		f := newUpdateVersionFixture(t, 14)
		f.permitsWith([3]string{}, updatePermitBound)

		f.requireRefusal(f.readUpdateTargetVersions(t.Context()))
		f.requireAbsent(f.marker(0))
	})
	t.Run("selected_release", func(t *testing.T) {
		f := newUpdateVersionFixture(t, 14)
		updateHoldCheck(t, os.Mkdir(f.cell.cfg.Binaries.PostgresDir, 0o700))
		f.cell.cfg.Binaries.Server = f.cell.path("selected", "server")
		f.cell.cfg.Binaries.Worker = f.cell.path("selected", "worker")
		names := [...]string{"postgres", "server", "worker"}
		var bodies [3]string
		for slot, name := range names {
			// The selected files have the same bytes, so their markers distinguish
			// the opened programs even when the digest check still succeeds.
			marker := filepath.Join(f.markers, "selected-"+name)
			bodies[slot] = fmt.Sprintf(`case "$(/bin/readlink /proc/$$/fd/3)" in
	*/selected/*) printf x > %s ;;
esac
`, updateVersionTestQuote(marker)) + updateVersionTestPrint(updateVersionFixtureLines[slot])
		}
		f.permitsWith(bodies, updatePermitPermitted)
		for slot, name := range names {
			script, err := os.ReadFile(f.cell.path(f.programs[slot]))
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.WriteFile(f.cell.path("selected", name), script, 0o700))
		}

		lines, err := f.readUpdateTargetVersions(t.Context())
		for _, name := range names {
			f.requireAbsent(filepath.Join(f.markers, "selected-"+name))
		}
		f.requireLines(lines, err)
	})
}

func TestUpdateTargetVersionsBytes(t *testing.T) {
	for _, row := range []string{"worker_digest", "worker_absent", "server_symlink"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateVersionFixture(t, 14)
			f.permitsWith([3]string{}, updatePermitPermitted)
			server, worker := f.cell.path(f.programs[1]), f.cell.path(f.programs[2])
			switch row {
			case "worker_digest":
				f.program(f.programs[2], f.marker(2), updateVersionTestPrint("another worker build"))
			case "worker_absent":
				updateHoldCheck(t, os.Remove(worker))
			case "server_symlink":
				right := server + "-right"
				updateHoldCheck(t, os.Rename(server, right))
				updateHoldCheck(t, os.Symlink(filepath.Base(right), server))
			}

			f.requireRefusal(f.readUpdateTargetVersions(t.Context()))
			for slot := range f.programs {
				f.requireAbsent(f.marker(slot))
			}
		})
	}
}

func TestUpdateTargetVersionsChangedName(t *testing.T) {
	f := newUpdateVersionFixture(t, 14)
	replacement := f.programs[1] + "-replacement"
	other := filepath.Join(f.markers, "replacement")
	f.program(replacement, other, updateVersionTestPrint("replacement server"))
	move := fmt.Sprintf("/bin/mv -- %s %s || exit 1\n", updateVersionTestQuote(f.cell.path(replacement)), updateVersionTestQuote(f.cell.path(f.programs[1])))
	f.permitsWith([3]string{move + updateVersionTestPrint(updateVersionFixtureLines[0])}, updatePermitPermitted)

	lines, err := f.readUpdateTargetVersions(t.Context())
	f.requireLines(lines, err)
	f.requireAbsent(other)
	if _, err := os.Stat(f.cell.path(replacement)); !os.IsNotExist(err) {
		t.Fatalf("first script did not replace the server name: %v", err)
	}
}

func TestUpdateTargetVersionsLine(t *testing.T) {
	for _, row := range []struct {
		name string
		slot int
		body string
	}{
		{"exit_error", 2, updateVersionTestPrint(updateVersionFixtureLines[2]) + "exit 7\n"},
		{"no_output", 2, ":\n"},
		{"two_lines", 2, "printf 'worker\\nversion\\n'\n"},
		{"too_long", 2, updateVersionTestPrint(strings.Repeat("w", 1100))},
		{"invalid_utf8", 2, "printf 'worker-\\377version\\n'\n"},
		{"embedded_nul", 2, "printf 'worker-\\000version\\n'\n"},
		{"embedded_cr", 2, "printf 'worker-\\rversion\\n'\n"},
		{"postgres_without_version", 0, updateVersionTestPrint("postgres without version")},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateVersionFixture(t, 14)
			var bodies [3]string
			bodies[row.slot] = row.body
			f.permitsWith(bodies, updatePermitPermitted)

			f.requireRefusal(f.readUpdateTargetVersions(t.Context()))
			_, err := os.Stat(f.marker(row.slot))
			updateHoldCheck(t, err)
		})
	}
}

func TestUpdateTargetVersionsOutputCap(t *testing.T) {
	var out updateVersionOutput
	first := bytes.Repeat([]byte{'a'}, 1000)
	last := bytes.Repeat([]byte{'b'}, 1000)
	for _, chunk := range [][]byte{first, last, last} {
		if n, err := out.Write(chunk); n != len(chunk) || err != nil {
			t.Fatal("version output did not drain the whole write")
		}
	}
	if want := append(first, last[:25]...); !bytes.Equal(out, want) {
		t.Fatal("version output did not retain exactly the first 1025 bytes")
	}
}

func readUpdateVersionTestPID(t *testing.T, path string) int {
	t.Helper()
	raw, err := os.ReadFile(path)
	updateHoldCheck(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	updateHoldCheck(t, err)
	if pid < 1 {
		t.Fatal("version program did not record a valid PID")
	}
	return pid
}

func (f updateVersionFixture) sleepProgram() string {
	return "printf '%s\\n' \"$$\" > " + updateVersionTestQuote(filepath.Join(f.markers, "pid")) + "\nexec /bin/sleep 60\n"
}

func assertUpdateVersionProcessGone(t *testing.T, pid int) {
	t.Helper()
	if err := unix.Kill(pid, 0); err != unix.ESRCH {
		t.Fatalf("version process still exists after the call: %v", err)
	}
}

func TestUpdateTargetVersionsTimeout(t *testing.T) {
	f := newUpdateVersionFixture(t, 14)
	f.cell.cfg.Timeout = 2 * time.Second
	f.permitsWith([3]string{f.sleepProgram()}, updatePermitPermitted)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	start := time.Now()
	f.requireRefusal(f.readUpdateTargetVersions(ctx))
	if ctx.Err() != nil {
		t.Fatalf("version timeout used the caller deadline: %v", ctx.Err())
	}
	if time.Since(start) < f.cell.cfg.Timeout {
		t.Fatal("version program exited before its own timeout")
	}
	assertUpdateVersionProcessGone(t, readUpdateVersionTestPID(t, filepath.Join(f.markers, "pid")))
	f.requireAbsent(f.marker(1))
}

func TestUpdateTargetVersionsCancel(t *testing.T) {
	f := newUpdateVersionFixture(t, 14)
	f.cell.cfg.Timeout = 30 * time.Second
	f.permitsWith([3]string{f.sleepProgram()}, updatePermitPermitted)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var lines [3]string
	var err error
	go func() {
		defer close(done)
		lines, err = f.readUpdateTargetVersions(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()

	pidPath := filepath.Join(f.markers, "pid")
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	pid := 0
	for pid == 0 {
		select {
		case <-done:
			t.Fatal("version read returned before cancellation")
		case <-deadline.C:
			t.Fatal("version script did not start sleep")
		case <-poll.C:
			raw, err := os.ReadFile(pidPath)
			if os.IsNotExist(err) || err == nil && len(raw) == 0 {
				continue
			}
			updateHoldCheck(t, err)
			candidate, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			updateHoldCheck(t, err)
			exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", candidate))
			if err == nil && filepath.Base(exe) == "sleep" {
				pid = candidate
			}
		}
	}

	start := time.Now()
	cancel()
	<-done
	if time.Since(start) >= 10*time.Second {
		t.Fatal("version program waited for its own timeout after caller cancellation")
	}
	f.requireRefusal(lines, err)
	assertUpdateVersionProcessGone(t, pid)
	f.requireAbsent(f.marker(1))
}

func TestUpdateTargetVersionsProcess(t *testing.T) {
	const sentinel = "WITSELF_TEST_VERSION_PROCESS_SENTINEL"
	t.Setenv(sentinel, "parent-only")
	f := newUpdateVersionFixture(t, 14)
	details := filepath.Join(f.markers, "process-details")
	body := fmt.Sprintf(`{
	pwd -P
	printf '%%s\n' "$#" "${1-}" "${%s-unset}"
	IFS=' ' read -r pid comm state parent group rest < "/proc/$$/stat" || exit 1
	printf '%%s\n' "$pid" "$group"
} > %s
`, sentinel, updateVersionTestQuote(details))
	f.permitsWith([3]string{"", body + updateVersionTestPrint(updateVersionFixtureLines[1])}, updatePermitPermitted)

	lines, err := f.readUpdateTargetVersions(t.Context())
	f.requireLines(lines, err)
	raw, err := os.ReadFile(details)
	updateHoldCheck(t, err)
	fields := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(fields) != 6 {
		t.Fatal("version process did not report all six observations")
	}
	if fields[0] != f.cell.cfg.Root {
		t.Fatal("version process did not run in the cell root")
	}
	if fields[1] != "1" || fields[2] != "--version" {
		t.Fatal("version process did not receive only --version")
	}
	if fields[3] != "unset" {
		t.Fatal("version process inherited the parent's environment sentinel")
	}
	pid, err := strconv.Atoi(fields[4])
	updateHoldCheck(t, err)
	if pid <= 0 || fields[4] != fields[5] {
		t.Fatal("version process did not run in its own process group")
	}
}

func TestUpdateTargetVersionsHolds(t *testing.T) {
	for _, row := range []struct {
		name string
		slot int
	}{
		{"between_starts", 0},
		{"after_last_run", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateVersionFixture(t, 14)
			lock := f.cell.path(updateHoldRunFile)
			parked := lock + "-parked"
			defer func() {
				if _, err := os.Stat(parked); !os.IsNotExist(err) {
					updateHoldCheck(t, err)
					updateHoldCheck(t, os.Rename(parked, lock))
				}
			}()
			var bodies [3]string
			bodies[row.slot] = fmt.Sprintf("umask 077\n/bin/mv -- %s %s || exit 1\nprintf replacement > %s || exit 1\n",
				updateVersionTestQuote(lock), updateVersionTestQuote(parked), updateVersionTestQuote(lock)) +
				updateVersionTestPrint(updateVersionFixtureLines[row.slot])
			f.permitsWith(bodies, updatePermitPermitted)

			f.requireRefusal(f.readUpdateTargetVersions(t.Context()))
			_, err := os.Stat(parked)
			updateHoldCheck(t, err)
			if row.slot == 0 {
				f.requireAbsent(f.marker(1))
			}
		})
	}
}

func TestUpdateTargetVersionsEndedWork(t *testing.T) {
	f := newUpdateVersionFixture(t, 14)
	f.permitsWith([3]string{}, updatePermitPermitted)
	work, operation, _, endWork, _ := updateCancellationContexts(t)
	s := f.updateStore
	scope := updateCommandScope{store: &s, ctx: work}
	endWork()

	got, err := scope.readCommandTargetVersions(operation)
	f.requireLines([3]string{got.PostgreSQL, got.Server, got.Worker}, err)
	got, err = scope.readCommandTargetVersions(work)
	if err == nil || ([3]string{got.PostgreSQL, got.Server, got.Worker} != [3]string{}) {
		t.Fatal("ended WORK did not refuse with the zero version value")
	}
}
