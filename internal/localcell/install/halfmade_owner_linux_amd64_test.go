package install

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sys/unix"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/store"
)

const (
	o1Committed    = "committed"
	o1BeforeCommit = "before-commit"
	o1AfterDone    = "after-done"
)

func TestHalfmadeO1FirstOwner(t *testing.T) {
	pg := os.Getenv("WITSELF_LOCALCELL_PGBIN")
	if pg == "" {
		_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: no PostgreSQL binaries\n", t.Name())
		t.Skip("no PostgreSQL binaries")
	}
	o1NoAmbientPostgres(t)
	request, _ := fixture(t, pg)
	binary := instrumentedBinary(t)
	t.Setenv("HOME", t.TempDir())

	// Install the sibling without the observer. A failed assertion must leave
	// any uncertain root in place, including a partially installed sibling.
	sibling, siblingParent, _ := o1Request(t, request, 0)
	siblingRoot := sibling.Root
	siblingCtx, cancelSibling := context.WithTimeout(t.Context(), 5*time.Minute)
	result, err := Install(siblingCtx, sibling)
	cancelSibling()
	if err != nil || result.InstallationID == "" {
		t.Fatal("sibling install failed; private parent preserved")
	}
	siblingCell, siblingGeneration := o1Cell(t.Context(), t, siblingRoot)
	installJournal(t, siblingRoot, true)
	marker := filepath.Join(siblingParent, "marker")
	o1Write(t, marker, []byte("independent sibling"))
	checkSiblingFiles := o1KeepFiles(t, siblingParent, siblingRoot, marker,
		filepath.Join(siblingRoot, "manifest.json"), filepath.Join(siblingRoot, removeMarker),
		filepath.Join(siblingRoot, "journal", "operations.jsonl"), filepath.Join(siblingRoot, "payload", "handoff.json"))
	checkSibling := func(t *testing.T) {
		t.Helper()
		checkSiblingFiles(t)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		state := o1Inspect(ctx, t, siblingCell, siblingRoot, result.InstallationID, siblingGeneration)
		if !state.Manifest.Installed || state.Interrupted != nil || o1HasProcesses(state) {
			t.Fatal("sibling lost its completed stopped state")
		}
		hold, err := siblingCell.HoldForRemoval(ctx)
		if err != nil || hold.Close() != nil {
			t.Fatal("sibling stopped custody could not be held")
		}
	}
	checkSibling(t)

	for i, row := range []struct {
		name        string
		graph, open bool
	}{
		{o1Committed, true, true},
		{o1BeforeCommit, false, true},
		{o1AfterDone, true, false},
	} {
		if !t.Run(row.name, func(t *testing.T) {
			req, parent, stop := o1Request(t, request, i+1)
			root := req.Root
			input := filepath.Join(parent, "request")
			raw, err := json.Marshal(req)
			if err != nil {
				t.Fatal("could not encode private fixture request")
			}
			o1Write(t, input, raw)
			cmd := proofProcess(t, binary, input, row.name)
			timeoutIndex := -1
			for i, arg := range cmd.Args {
				flag, _, _ := strings.Cut(arg, "=")
				if flag != "-test.timeout" && flag != "--test.timeout" {
					continue
				}
				if arg != "-test.timeout=15m" || timeoutIndex >= 0 {
					t.Fatal("unexpected proof child timeout arguments")
				}
				timeoutIndex = i
			}
			if timeoutIndex <= 0 {
				t.Fatal("missing proof child timeout argument")
			}
			cmd.Args[timeoutIndex] = "-test.timeout=5m"
			runErr := cmd.Run()
			var exitErr *exec.ExitError
			if !errors.As(runErr, &exitErr) || cmd.ProcessState == nil || t.Context().Err() != nil {
				t.Fatal("installer child did not reach a joined signal exit")
			}
			status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
			if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
				t.Fatal("installer child did not exit with the selected signal")
			}
			for _, path := range []string{input + ".provisional", input + "." + row.name} {
				if len(o1Read(t, path, 0)) != 0 {
					t.Fatal("cut evidence must be value-free")
				}
			}

			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
			defer cancel()
			id := halfmadeInstallation(t, root)
			cell, generation := o1Cell(ctx, t, root)
			state := o1Inspect(ctx, t, cell, root, id, generation)
			pgRecord, epoch := o1LiveCut(t, root, state)
			*stop = o1ArmStop(t, root, id, cell, generation, pgRecord, epoch)
			journal := filepath.Join(root, "journal", "operations.jsonl")
			open := o1OpenStep(t, journal)
			checkFiles := o1KeepFiles(t, parent, root, journal, filepath.Join(root, "manifest.json"),
				filepath.Join(root, removeMarker), filepath.Join(root, "payload", "handoff.json"),
				filepath.Join(root, "run", "postgres.json"), filepath.Join(root, "pg", "postmaster.pid"))
			checkCustody := func() {
				t.Helper()
				checkFiles(t)
				got := o1Inspect(ctx, t, cell, root, id, generation)
				record, started := o1LiveCut(t, root, got)
				if record != pgRecord || started != epoch || o1OpenStep(t, journal) != open {
					t.Fatal("installation boundary changed around the independent read")
				}
			}
			var writer o1BackendRecord
			if json.Unmarshal(o1Read(t, input+".writer", 4096), &writer) != nil ||
				writer.Master != pgRecord || writer.PID <= 1 || writer.PID == pgRecord.PID ||
				!strings.HasPrefix(writer.Birth, "linux:") {
				t.Fatal("writer evidence is invalid or unrelated to the live cut")
			}
			o1WaitBackendExit(ctx, t, writer)
			checkCustody()
			view := o1ReadOwner(ctx, t, req, *state.Manifest, pgRecord, epoch, checkCustody)
			checkCustody()
			if view.complete != row.graph {
				t.Error("committed owner graph differs from the expected classification")
			}
			if view.empty != !row.graph {
				t.Error("independent empty snapshot differs from the expected classification")
			}
			if open != row.open {
				t.Error("durable first-owner record differs from the expected open-step classification")
			}
			if t.Failed() {
				return
			}

			checkSibling(t)
			if _, err := Remove(ctx, RemoveRequest{Root: root, InstallationID: id}); err != nil {
				t.Fatal("ordinary removal of the interrupted installation failed")
			}
			if halfmadeProcessIdentity(t, pgRecord.PID) == pgRecord.StartTime {
				t.Fatal("removal did not drain the original PostgreSQL birth")
			}
			o1Absent(t, root)
			checkSibling(t)
			o1Reclaim(t, parent, input, input+".provisional", input+"."+row.name, input+".writer")
		}) {
			// Keep the stopped sibling available for inspection if a row fails.
			return
		}
	}
	checkSibling(t)
	if _, err := Remove(t.Context(), RemoveRequest{Root: siblingRoot, InstallationID: result.InstallationID}); err != nil {
		t.Fatal("normal sibling removal failed")
	}
	o1Absent(t, siblingRoot)
	o1Reclaim(t, siblingParent, marker)
}

// halfmadeO1Cut runs only in the overlay child. Writer evidence identifies
// the original backend while it is still executing the real transaction.
func halfmadeO1Cut(t *testing.T, input, mode string, req Request) {
	t.Helper()
	provisional := false
	interrupt := func() {
		if !provisional {
			t.Fatal("cut reached without successful provisional owner evidence")
		}
		o1Write(t, input+"."+mode, nil)
		if syscall.Kill(os.Getpid(), syscall.SIGKILL) != nil {
			t.Fatal("installer could not interrupt itself")
		}
		select {}
	}
	if mode == o1Committed {
		attachFirstOwnerCommit(interrupt)
	}
	attachObserver(func(event string) error {
		if mode == o1AfterDone && event == "done install first_owner" {
			interrupt()
		}
		return nil
	}, func(ctx context.Context, tx pgx.Tx, owner store.FirstOwner, r Request) error {
		if err := checkOwnerRows(ctx, tx, owner, r); err != nil {
			return err
		}
		if !owner.Window.Deadline.Equal(r.Expiry) || provisional {
			return errors.New("wrong provisional owner deadline or repeated write")
		}

		cell, err := localcell.New(localcell.Config{Root: req.Root})
		if err != nil {
			t.Fatal("could not inspect the provisional installation")
		}
		state, err := cell.Inspect(ctx)
		if err != nil || !state.Locked || state.Manifest == nil || state.Manifest.Installed ||
			state.Interrupted == nil || *state.Interrupted != (localcell.Interruption{Operation: "install", Step: "first_owner"}) {
			t.Fatal("could not establish writer installation custody")
		}
		master, _ := o1LiveCut(t, req.Root, state)
		writer := o1Backend(t, int(tx.Conn().PgConn().PID()), master)
		raw, err := json.Marshal(writer)
		if err != nil {
			t.Fatal("could not encode private writer identity")
		}
		o1Write(t, input+".writer", raw)
		o1Write(t, input+".provisional", nil)
		provisional = true
		if mode == o1BeforeCommit {
			interrupt()
		}
		return nil
	})
	_, _ = Install(t.Context(), req)
	t.Fatal("installer ran beyond the selected cut")
}

func o1Request(t *testing.T, template Request, offset int) (Request, string, *func()) {
	t.Helper()
	// The runtime owner needs short paths and a parent outside TempDir so no
	// testing cleanup can unlink data while a postmaster might still own it.
	parent, err := os.MkdirTemp("/tmp", "wlc-o1-")
	if err != nil {
		t.Fatal("could not create a private fixture parent")
	}
	halfmadeC2Path(t, parent, os.ModeDir|0700)
	var stop func()
	t.Cleanup(func() {
		if stop != nil {
			stop()
		}
	})
	template.Root = filepath.Join(parent, "cell")
	if len(template.Root) > MaxRootBytes {
		t.Fatal("fixture root exceeds the native installation limit")
	}
	o1Absent(t, template.Root)
	template.Expiry = template.Clock.Now.Add(2*time.Hour + time.Duration(offset)*time.Second)
	return template, parent, &stop
}

func o1Absent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("fixture path was expected to be absent")
	}
}

func o1Reclaim(t *testing.T, parent string, files ...string) {
	t.Helper()
	halfmadeC2Path(t, parent, os.ModeDir|0700)
	for _, path := range files {
		halfmadeC2Path(t, path, 0600)
		if os.Remove(path) != nil {
			t.Fatal("could not reclaim known evidence from the stopped fixture")
		}
	}
	if os.Remove(parent) != nil {
		t.Fatal("fixture parent retains unexpected entries")
	}
}

func o1Write(t *testing.T, path string, data []byte) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal("could not create new private fixture evidence")
	}
	n, writeErr := f.Write(data)
	closeErr := f.Close()
	if n != len(data) || writeErr != nil || closeErr != nil {
		t.Fatal("could not finish private fixture evidence")
	}
}

// Pin the owned regular file across the bounded read. In particular this
// checks object identity, permissions and link count for the snapshot login.
func o1Read(t *testing.T, path string, limit int64) []byte {
	t.Helper()
	before := halfmadeC2Path(t, path, 0600)
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal("could not open private fixture evidence")
	}
	opened, err := f.Stat()
	if err != nil || !os.SameFile(before, opened) || opened.Mode() != 0600 ||
		opened.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || opened.Sys().(*syscall.Stat_t).Nlink != 1 {
		_ = f.Close()
		t.Fatal("private fixture evidence changed at open")
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	closeErr := f.Close()
	after := halfmadeC2Path(t, path, 0600)
	if err != nil || closeErr != nil || !os.SameFile(opened, after) ||
		int64(len(data)) > limit || int64(len(data)) != opened.Size() || opened.Size() != after.Size() {
		t.Fatal("private fixture evidence changed or could not be read completely")
	}
	return data
}

func o1KeepFiles(t *testing.T, parent, root string, files ...string) func(*testing.T) {
	t.Helper()
	parentInfo := halfmadeC2Path(t, parent, os.ModeDir|0700)
	rootInfo := halfmadeC2Path(t, root, os.ModeDir|0700)
	info := make([]os.FileInfo, len(files))
	content := make([][]byte, len(files))
	for i, path := range files {
		info[i] = halfmadeC2Path(t, path, 0600)
		content[i] = o1Read(t, path, 64<<10)
	}
	return func(t *testing.T) {
		t.Helper()
		if !os.SameFile(parentInfo, halfmadeC2Path(t, parent, os.ModeDir|0700)) ||
			!os.SameFile(rootInfo, halfmadeC2Path(t, root, os.ModeDir|0700)) {
			t.Fatal("fixture directory identity changed")
		}
		for i, path := range files {
			if !os.SameFile(info[i], halfmadeC2Path(t, path, 0600)) ||
				!bytes.Equal(content[i], o1Read(t, path, 64<<10)) {
				t.Fatal("fixture evidence changed")
			}
		}
	}
}

func o1Cell(ctx context.Context, t *testing.T, root string) (*localcell.Cell, trust.Generation) {
	t.Helper()
	name, err := trust.ReadActivatedGeneration(ctx, root)
	if err != nil || name == "" {
		t.Fatal("fixture has no readable activated generation")
	}
	generation, err := trust.LoadGeneration(root, name)
	if err != nil || trust.RecheckGeneration(root, generation) != nil {
		t.Fatal("activated fixture generation verification failed")
	}
	cfg, err := configuration(root, generation)
	if err != nil || cfg.Binaries.PostgresDir == "" {
		t.Fatal("activated fixture binaries could not be resolved")
	}
	cell, err := localcell.New(cfg)
	if err != nil {
		t.Fatal("could not open the activated fixture")
	}
	return cell, generation
}

// The activation lookup also acquires the installation writer fence. Inspect
// separately verifies the cell's own lock, and the persisted handoff proves
// the selection is the sole generation and has its activation receipt.
func o1Inspect(ctx context.Context, t *testing.T, cell *localcell.Cell, root, id string, generation trust.Generation) localcell.Inspection {
	t.Helper()
	for _, path := range []string{".owner.lock", "run/operation.lock"} {
		halfmadeC2Path(t, filepath.Join(root, path), 0600)
	}
	state, err := cell.Inspect(ctx)
	if err != nil || state.Locked || state.Manifest == nil || state.Manifest.InstallationID != id ||
		state.Manifest.Database != "witself" || state.Manifest.PrincipalLayoutVersion != localcell.PrincipalLayoutVersion ||
		!state.PGDataPresent || state.JournalTailIncomplete || halfmadeInstallation(t, root) != id {
		t.Fatal("fixture manifest, lock or installation identity was not proven")
	}
	var handoff trust.HandoffJournal
	raw := o1Read(t, filepath.Join(root, "payload", "handoff.json"), 64<<10)
	name, err := trust.ReadActivatedGeneration(ctx, root)
	if err != nil || json.Unmarshal(raw, &handoff) != nil || handoff.Version != 2 || len(handoff.Generations) != 1 {
		t.Fatal("fixture does not have a sole activated generation")
	}
	record := handoff.Generations[name]
	if record.State != "activated" || record.Receipt == nil || record.Receipt.Generation != name ||
		generation.Name != name || trust.RecheckGeneration(root, generation) != nil {
		t.Fatal("fixture activation or trusted binaries changed")
	}
	descriptor, descriptorErr := removeHasDescriptor(root)
	registration, registrationErr := readRegistration(root, id)
	if descriptorErr != nil || descriptor || registrationErr != nil || registration != (unitPaths{}) ||
		state.Processes["server"] != (localcell.ProcessState{}) || state.Processes["worker"] != (localcell.ProcessState{}) {
		t.Fatal("fixture has service, registration or runtime effects")
	}
	if pg := state.Processes["postgres"]; pg.Alive && pg.Matches {
		cfg, err := configuration(root, generation)
		if err != nil || cfg.Binaries.PostgresDir == "" {
			t.Fatal("could not resolve the trusted fixture postmaster")
		}
		program, programErr := os.Stat(filepath.Join(cfg.Binaries.PostgresDir, "postgres"))
		process := halfmadeLivePostgres(t, root, pg)
		running, runningErr := os.Stat(fmt.Sprintf("/proc/%d/exe", pg.PID))
		if programErr != nil || runningErr != nil || !os.SameFile(program, running) ||
			halfmadeProcessIdentity(t, process.PID) != process.StartTime {
			t.Fatal("live postmaster does not use the verified fixture executable")
		}
	}
	return state
}

func o1HasProcesses(state localcell.Inspection) bool {
	for _, process := range state.Processes {
		if process.Alive {
			return true
		}
	}
	return false
}

// Parse every complete line independently of Inspect. Its Interrupted.Step
// reports the last step for either final state and cannot classify these rows.
func o1OpenStep(t *testing.T, path string) bool {
	t.Helper()
	lines := bytes.Split(o1Read(t, path, 64<<10), []byte{'\n'})
	if len(lines) < 2 || len(lines[len(lines)-1]) != 0 {
		t.Fatal("interrupted journal has an incomplete tail")
	}
	lines = lines[:len(lines)-1]
	want := []string{"operation started"}
	for _, step := range strings.Fields("manifest password initdb configure postgres database principal_credentials principals principal_migrations principal_grants principal_verified") {
		want = append(want, step+" started", step+" done")
	}
	want = append(want, "first_owner started")
	open := len(lines) == len(want)
	if !open {
		want = append(want, "first_owner done")
	}
	if len(lines) != len(want) {
		t.Fatal("interrupted journal has the wrong number of records")
	}
	for i, line := range lines {
		var entry struct {
			Operation, Step, State, Cause string
			At                            time.Time
		}
		if json.Unmarshal(line, &entry) != nil || entry.Operation != "install" ||
			entry.Step+" "+entry.State != want[i] || entry.At.IsZero() || entry.Cause != "" {
			t.Fatalf("interrupted journal record %d is invalid or out of sequence", i+1)
		}
	}
	return open
}

func o1LiveCut(t *testing.T, root string, state localcell.Inspection) (localcell.ProcessRecord, int64) {
	t.Helper()
	if state.Manifest == nil || state.Manifest.Installed ||
		state.Interrupted == nil || *state.Interrupted != (localcell.Interruption{Operation: "install", Step: "first_owner"}) {
		t.Fatal("fixture does not have an interrupted first-owner installation")
	}
	pg := filepath.Join(root, "pg")
	halfmadeC2Path(t, pg, os.ModeDir|0700)
	halfmadeC2Path(t, filepath.Join(root, "run", "postgres.json"), 0600)
	record := halfmadeLivePostgres(t, root, state.Processes["postgres"])
	lines := strings.Split(string(o1Read(t, filepath.Join(pg, "postmaster.pid"), 8192)), "\n")
	port := state.Manifest.Ports.Postgres
	if len(lines) != 9 || lines[0] != strconv.Itoa(record.PID) || lines[1] != pg ||
		port < 1 || port > 65535 || lines[3] != strconv.Itoa(port) ||
		lines[4] != "" || lines[5] != "127.0.0.1" || strings.TrimSpace(lines[7]) != "ready" || lines[8] != "" {
		t.Fatal("postmaster record does not bind the private data directory and loopback endpoint")
	}
	epoch, err := strconv.ParseInt(lines[2], 10, 64)
	cwd, cwdErr := os.Readlink(fmt.Sprintf("/proc/%d/cwd", record.PID))
	if err != nil || epoch <= 0 || cwdErr != nil || cwd != pg || halfmadeProcessIdentity(t, record.PID) != record.StartTime {
		t.Fatal("live postmaster birth or custody changed")
	}
	return record, epoch
}

func o1ArmStop(t *testing.T, root, id string, cell *localcell.Cell, generation trust.Generation, original localcell.ProcessRecord, epoch int64) func() {
	t.Helper()
	rootInfo := halfmadeC2Path(t, root, os.ModeDir|0700)
	return func() {
		if halfmadeProcessIdentity(t, original.PID) != original.StartTime {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if !os.SameFile(rootInfo, halfmadeC2Path(t, root, os.ModeDir|0700)) {
			t.Fatal("cleanup cannot prove the original root")
		}
		state := o1Inspect(ctx, t, cell, root, id, generation)
		record, started := o1LiveCut(t, root, state)
		if record != original || started != epoch {
			t.Fatal("cleanup cannot prove the original postmaster")
		}
		if cell.StopInterruptedInstall(ctx) != nil {
			t.Error("verified fixture could not be stopped during cleanup")
			return
		}
		halfmadeStopped(ctx, t, cell, root, original, "cleanup")
	}
}

type o1BackendRecord struct {
	Master localcell.ProcessRecord
	PID    int
	Birth  string
}

func o1Backend(t *testing.T, pid int, master localcell.ProcessRecord) o1BackendRecord {
	t.Helper()
	if pid <= 1 || pid == master.PID || halfmadeProcessIdentity(t, master.PID) != master.StartTime {
		t.Fatal("backend has no live fixture postmaster")
	}
	birth := halfmadeProcessIdentity(t, pid)
	proc := fmt.Sprintf("/proc/%d", pid)
	raw, err := os.ReadFile(filepath.Join(proc, "stat"))
	end := bytes.LastIndexByte(raw, ')')
	if err != nil || end < 0 || birth == "" {
		t.Fatal("could not identify the fixture backend")
	}
	fields := strings.Fields(string(raw[end+1:]))
	if len(fields) < 2 || fields[1] != strconv.Itoa(master.PID) {
		t.Fatal("backend is not a child of the recorded postmaster")
	}
	cwd, cwdErr := os.Readlink(filepath.Join(proc, "cwd"))
	exe, exeErr := os.Stat(filepath.Join(proc, "exe"))
	masterExe, masterErr := os.Stat(fmt.Sprintf("/proc/%d/exe", master.PID))
	if cwdErr != nil || cwd != filepath.Join(master.Root, "pg") || exeErr != nil || masterErr != nil ||
		!os.SameFile(exe, masterExe) || halfmadeProcessIdentity(t, pid) != birth ||
		halfmadeProcessIdentity(t, master.PID) != master.StartTime {
		t.Fatal("fixture backend directory, executable or birth changed")
	}
	return o1BackendRecord{Master: master, PID: pid, Birth: birth}
}

func o1WaitBackendExit(ctx context.Context, t *testing.T, backend o1BackendRecord) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		if ctx.Err() != nil || halfmadeProcessIdentity(t, backend.Master.PID) != backend.Master.StartTime {
			t.Fatal("could not prove backend exit under the same live postmaster")
		}
		if halfmadeProcessIdentity(t, backend.PID) != backend.Birth {
			return
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
}

func o1NoAmbientPostgres(t *testing.T) {
	t.Helper()
	// pgx merges these before parsing the explicit connection settings.
	for _, key := range strings.Fields(
		"PGHOST PGPORT PGDATABASE PGUSER PGPASSWORD PGPASSFILE PGAPPNAME PGCONNECT_TIMEOUT " +
			"PGSSLMODE PGSSLKEY PGSSLCERT PGSSLCERTMODE PGSSLSNI PGSSLROOTCERT PGSSLPASSWORD PGSSLNEGOTIATION " +
			"PGTARGETSESSIONATTRS PGSERVICE PGSERVICEFILE PGTZ PGOPTIONS PGMINPROTOCOLVERSION " +
			"PGMAXPROTOCOLVERSION PGCHANNELBINDING PGREQUIREAUTH") {
		if _, ok := os.LookupEnv(key); ok {
			t.Fatal("ambient PostgreSQL connection settings are present")
		}
	}
}

func o1Password(t *testing.T, root, role string) string {
	t.Helper()
	run := filepath.Join(root, "run")
	dir := filepath.Join(run, "credentials")
	rootInfo := halfmadeC2Path(t, root, os.ModeDir|0700)
	runInfo := halfmadeC2Path(t, run, os.ModeDir|0700)
	dirInfo := halfmadeC2Path(t, dir, os.ModeDir|0700)
	raw := o1Read(t, filepath.Join(dir, role), 44)
	defer clear(raw)
	if len(raw) != 44 || raw[43] != '\n' ||
		!os.SameFile(rootInfo, halfmadeC2Path(t, root, os.ModeDir|0700)) ||
		!os.SameFile(runInfo, halfmadeC2Path(t, run, os.ModeDir|0700)) ||
		!os.SameFile(dirInfo, halfmadeC2Path(t, dir, os.ModeDir|0700)) {
		t.Fatal("fixture snapshot credential path or format was refused")
	}
	var decoded [32]byte
	defer clear(decoded[:])
	if n, err := base64.RawURLEncoding.Strict().Decode(decoded[:], raw[:43]); err != nil || n != len(decoded) {
		t.Fatal("fixture snapshot credential has an invalid encoding")
	}
	return string(raw[:43])
}

type o1OwnerView struct{ complete, empty bool }

func o1ReadOwner(ctx context.Context, t *testing.T, req Request, manifest localcell.Manifest, master localcell.ProcessRecord, epoch int64, checkCustody func()) o1OwnerView {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	role := string(store.SyncPrincipalSnapshot)
	port := manifest.Ports.Postgres
	if manifest.Database != "witself" || !slices.Contains(manifest.PrincipalRoles, role) {
		t.Fatal("fixture does not declare the snapshot login and database")
	}

	endpoint := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	config, err := pgx.ParseConfig("host=127.0.0.1 port=" + strconv.Itoa(port) + " dbname=" + manifest.Database +
		" user=" + role + " sslmode=disable require_auth=scram-sha-256 passfile=''")
	if err != nil || config.Host != "127.0.0.1" || config.Port != uint16(port) ||
		config.User != role || config.Database != manifest.Database || config.TLSConfig != nil ||
		config.RequireAuth != "scram-sha-256" ||
		len(config.Fallbacks) != 0 || len(config.RuntimeParams) != 0 || config.Password != "" {
		t.Fatal("could not construct isolated snapshot connection settings")
	}
	config.DefaultQueryExecMode = pgx.QueryExecModeExec
	var dials atomic.Int32
	config.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		// Also fence pgx's asynchronous cancel path against another dial.
		if dials.Add(1) != 1 || network != "tcp" || address != endpoint {
			return nil, errors.New("fixture snapshot dial refused")
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp4", endpoint)
	}
	config.Password = o1Password(t, req.Root, role)
	checkCustody()
	conn, err := pgx.ConnectConfig(ctx, config)
	config.Password = ""
	if err != nil {
		t.Fatal("fixture snapshot connection failed")
	}
	var closed bool
	closeReader := func() {
		t.Helper()
		if closed {
			return
		}
		closed = true
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if conn.Close(closeCtx) != nil || !conn.IsClosed() {
			t.Error("fixture snapshot connection did not close cleanly")
		}
		select {
		case <-conn.PgConn().CleanupDone():
		case <-closeCtx.Done():
			_ = conn.PgConn().Conn().Close()
			t.Error("fixture snapshot connection cleanup did not finish")
		}
	}
	defer closeReader()

	socket := conn.PgConn().Conn()
	local, ok := socket.LocalAddr().(*net.TCPAddr)
	if !ok || !local.IP.Equal(net.IPv4(127, 0, 0, 1)) || socket.RemoteAddr().String() != endpoint {
		t.Fatal("snapshot connection did not use the expected loopback endpoint")
	}
	backend := o1Backend(t, int(conn.PgConn().PID()), master)
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal("could not begin the independent read-only snapshot")
	}
	defer func() {
		if conn.PgConn().TxStatus() == 'I' {
			return
		}
		rollbackCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := tx.Rollback(rollbackCtx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Error("independent snapshot cleanup failed")
		}
	}()
	var admitted bool
	err = tx.QueryRow(ctx, `
SELECT current_database()::text=$1 AND current_user::text=$2 AND session_user::text=$2
   AND inet_server_addr()='127.0.0.1'::inet AND inet_server_port()=$3
   AND inet_client_addr()='127.0.0.1'::inet AND inet_client_port()=$4
   AND pg_backend_pid()=$5 AND abs(extract(epoch FROM pg_postmaster_start_time())-$6)<60
   AND current_setting('transaction_read_only')='on'
   AND current_setting('transaction_isolation')='repeatable read'
   AND pg_current_snapshot() IS NOT NULL`,
		manifest.Database, role, port, local.Port, backend.PID, float64(epoch)).Scan(&admitted)
	if err != nil || !admitted || conn.PgConn().TxStatus() != 'T' {
		t.Fatal("snapshot did not prove session identity, endpoint and read-only isolation")
	}
	var view o1OwnerView
	if err := tx.QueryRow(ctx, o1GraphSQL, req.Expiry.UTC()).Scan(&view.complete, &view.empty); err != nil {
		t.Fatal("independent first-owner graph query failed")
	}
	if o1Backend(t, backend.PID, master) != backend || conn.PgConn().TxStatus() != 'T' {
		t.Fatal("snapshot backend changed during observation")
	}
	if tx.Rollback(ctx) != nil || conn.PgConn().TxStatus() != 'I' || conn.IsClosed() {
		t.Fatal("independent snapshot transaction did not end cleanly")
	}
	closeReader()
	if t.Failed() || dials.Load() != 1 {
		t.Fatal("independent observer did not use exactly one cleanly closed connection")
	}
	o1WaitBackendExit(ctx, t, backend)
	return view
}

// Only snapshot-granted table metadata participates. Exact totals rule out
// extra rows as well as a matching subgraph hiding among unrelated rows.
const o1GraphSQL = `
WITH graph AS (
  SELECT a.id AS account_id, o.id AS operator_id, g.id AS agent_id
  FROM public.accounts a
  JOIN public.operators o ON o.account_id=a.id AND o.is_root AND o.role='account_owner' AND o.deleted_at IS NULL
  JOIN public.realms r ON r.account_id=a.id AND r.name='default' AND r.deleted_at IS NULL
  JOIN public.agents g ON g.realm_id=r.id AND g.name='default' AND g.deleted_at IS NULL
  JOIN public.realm_avatar_styles s ON s.account_id=a.id AND s.realm_id=r.id
  JOIN public.avatar_style_packs p ON p.account_id=a.id AND p.realm_id=r.id
      AND p.id=s.style_pack_id AND p.current_version=s.style_pack_version
  JOIN public.avatar_style_pack_versions v ON v.account_id=a.id AND v.realm_id=r.id
      AND v.style_pack_id=p.id AND v.version=p.current_version
  JOIN public.agent_avatar_profiles f ON f.account_id=a.id AND f.realm_id=r.id AND f.agent_id=g.id
      AND f.style_pack_id=s.style_pack_id AND f.style_pack_version=s.style_pack_version AND f.style_revision=s.revision
  WHERE a.is_default AND a.status='active'
), counts AS (
  SELECT (SELECT count(*) FROM public.accounts) AS accounts,
         (SELECT count(*) FROM public.operators) AS operators,
         (SELECT count(*) FROM public.realms) AS realms,
         (SELECT count(*) FROM public.agents) AS agents,
         (SELECT count(*) FROM public.realm_avatar_styles) AS styles,
         (SELECT count(*) FROM public.avatar_style_packs) AS packs,
         (SELECT count(*) FROM public.avatar_style_pack_versions) AS versions,
         (SELECT count(*) FROM public.agent_avatar_profiles) AS profiles,
         (SELECT count(*) FROM public.account_events) AS events,
         (SELECT count(*) FROM public.tokens) AS tokens
)
SELECT accounts=1 AND operators=1 AND realms=1 AND agents=1 AND styles=1 AND packs=1 AND versions=1
   AND profiles=1 AND events=3 AND tokens=2 AND (SELECT count(*)=1 FROM graph)
   AND EXISTS (
      SELECT FROM graph g
      JOIN public.tokens operator_token ON operator_token.account_id=g.account_id AND operator_token.operator_id=g.operator_id AND operator_token.agent_id IS NULL
          AND operator_token.kind='operator' AND operator_token.expires_at=$1 AND operator_token.consumed_at IS NULL
      JOIN public.tokens agent_token ON agent_token.account_id=g.account_id AND agent_token.agent_id=g.agent_id AND agent_token.operator_id IS NULL
          AND agent_token.kind='agent' AND agent_token.expires_at=$1 AND agent_token.consumed_at IS NULL
      JOIN public.account_events av ON av.account_id=g.account_id AND av.verb='avatar.generation.requested'
          AND av.actor_kind='system' AND av.metadata->>'agent_id'=g.agent_id
      JOIN public.account_events oe ON oe.account_id=g.account_id AND oe.verb='operator.token.minted'
          AND oe.actor_kind='operator' AND oe.actor_id=g.operator_id AND oe.metadata->>'token_id'=operator_token.id
      JOIN public.account_events ae ON ae.account_id=g.account_id AND ae.verb='agent.token.minted'
          AND ae.actor_kind='owner' AND ae.actor_id=g.operator_id AND ae.metadata->>'token_id'=agent_token.id
          AND ae.metadata->>'agent_id'=g.agent_id
   ),
   accounts=0 AND operators=0 AND realms=0 AND agents=0 AND styles=0 AND packs=0 AND versions=0
   AND profiles=0 AND events=0 AND tokens=0
FROM counts`
