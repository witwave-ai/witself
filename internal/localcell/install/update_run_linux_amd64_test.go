package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/store"
	"golang.org/x/sys/unix"
)

// The update starts its four programs through this program's own file, which is
// the test binary in the child.
func init() { localcell.DispatchUpdateProcessHelper(context.Background()) }

const updateCutPairVariable = "WITSELF_TEST_UPDATE_CUT_PAIR"

// updateCutPairSource is the only entrance for a test pair. The shipped list
// stays empty: this file stands in the compiler overlay of the child and never
// on disk, so no shipped code can call it.
const updateCutPairSource = `package update

import (
	"encoding/json"
	"os"
)

func init() {
	raw, ok := os.LookupEnv("` + updateCutPairVariable + `")
	if !ok {
		return
	}
	var updateCutRow productionPairRow
	if json.Unmarshal([]byte(raw), &updateCutRow) != nil {
		panic("update pair fixture")
	}
	production = append(production, updateCutRow)
}
`

// updateCutPairRow has the members of a row of the shipped list.
type updateCutPairRow struct {
	update.Pair
	Channel, Tag string
}

type updateCutRunRequest struct{ Update UpdateRequest }

const updateCutRunChildArg = "localcell-update-cut-run-child"

// TestUpdateCutRunChild is the update command without its words: the same
// signals, the same entrance, and the answer on descriptor 3.
func TestUpdateCutRunChild(t *testing.T) {
	if !slices.Contains(os.Args, updateCutRunChildArg) {
		return
	}
	syscall.CloseOnExec(3)
	var req updateCutRunRequest
	if json.NewDecoder(os.Stdin).Decode(&req) != nil {
		t.Fatal("invalid run request")
	}
	wire := os.NewFile(3, "update-cut-answer")
	if wire == nil {
		t.Fatal("run answer stream absent")
	}
	defer func() { _ = wire.Close() }()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	if json.NewEncoder(wire).Encode(Update(ctx, req.Update)) != nil {
		t.Fatal("run answer stream failed")
	}
}

const (
	updateCutRunLimit    = 3 * time.Minute // A whole run. Its settlement has five minutes of its own.
	updateCutAnswerLimit = time.Minute     // A command that only answers.
)

// updateCutRuns holds one pair and one child binary for all groups.
type updateCutRuns struct {
	pair          updatePair
	binary        string
	scratch, home string
	row           updateCutPairRow
	before        updatePicture // The stopped cell, as every reset gives it.
}

// TestUpdateRun updates one real installed cell from one signed release to the
// next through the entrance of the command. The two releases are built from one
// tree, so no row here has a migration. Two packed releases can be given through
// the four variables of updatePairSets; their row needs their own schemas and is
// not built here.
func TestUpdateRun(t *testing.T) {
	updateCutRunNeeds(t)
	f := newUpdateCutRuns(t)
	for _, group := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"entrance", f.entrance},
		{"whole", f.whole},
		{"stopped", f.stopped},
	} {
		t.Run(group.name, func(t *testing.T) {
			began := time.Now()
			t.Cleanup(func() { f.clean(t) })
			group.run(t)
			t.Logf("group took %s", time.Since(began))
		})
	}
}

func updateCutRunNeeds(t *testing.T) {
	t.Helper()
	need := func(met bool, text string) {
		t.Helper()
		if !met {
			t.Skip("NOT RUN TestUpdateRun: " + text)
		}
	}
	need(os.Getenv("WITSELF_LOCALCELL_PGBIN") != "", "no PostgreSQL binaries")
	need(os.Getenv("WITSELF_UPDATE_OLD_TREE")+os.Getenv("WITSELF_UPDATE_NEW_TREE") == "", "two packed releases need a row of their own")
	need(os.Geteuid() != 0, "this user is root")
	var volume unix.Statfs_t
	need(unix.Statfs("/tmp", &volume) == nil && volume.Type == unix.EXT4_SUPER_MAGIC, "/tmp is not on ext4")
	need(volume.Bavail*uint64(volume.Frsize) >= 5<<30, "less than 5 GB are free below /tmp")
	// A nested process namespace or a closed /proc ends every run with
	// processes_not_visible.
	namespace, err := os.Readlink("/proc/self/ns/pid")
	need(err == nil && namespace == "pid:[4026531836]", "this is not the first process namespace")
	_, err = os.ReadFile("/proc/1/status")
	need(err == nil, "/proc hides processes")
}

func newUpdateCutRuns(t *testing.T) *updateCutRuns {
	t.Helper()
	f := &updateCutRuns{pair: newUpdatePair(t)}
	f.scratch, f.home = t.TempDir(), t.TempDir()
	f.before = takeUpdatePicture(t, f.pair.root, f.pair.binaries.PostgresDir)
	f.row = f.pairRow(t)
	began := time.Now()
	f.binary = buildUpdateCutOverlay(t, os.Getenv("WITSELF_UPDATE_CUT_RACE") == "1", []updateCutEdit{
		{path: "../update/update_cut_pair.go", add: true, edit: func(string) string { return updateCutPairSource }},
	})
	t.Logf("child binary took %s", time.Since(began))
	return f
}

// The row holds what the installed cell and the second set say, so a constant of
// the code under test cannot answer for it.
func (f *updateCutRuns) pairRow(t *testing.T) updateCutPairRow {
	t.Helper()
	source, err := trust.LoadGeneration(f.pair.root, f.before.selected)
	removeMust(t, err)
	var manifest localcell.Manifest
	removeMust(t, json.Unmarshal(fixtureBytes(t, filepath.Join(f.pair.root, "manifest.json")), &manifest))
	major, minor, _ := strings.Cut(updatePairPostgres(manifest.PostgreSQLVersion), ".")
	number, err := strconv.ParseUint(minor, 10, 64)
	if err != nil || major != "16" {
		t.Fatal("paired fixture has no PostgreSQL 16")
	}
	schemas := update.Schemas{Core: store.SchemaVersion(), Sync: store.SyncSchemaVersion()}
	return updateCutPairRow{
		Pair: update.Pair{
			Source:               update.Set{ManifestDigest: source.ManifestDigest, Channel: source.Channel, Sequence: source.Sequence, Tag: source.Tag},
			OldestSourceSequence: source.Sequence, Platform: update.Platform{OS: "linux", Arch: "amd64"},
			EligibleSourceSchemas: []update.Schemas{schemas}, TargetSchemas: schemas,
			PostgreSQLMajor: 16, SourceMinMinor: number, TargetMinMinor: number,
			LayoutVersion: manifest.LayoutVersion, PrincipalLayoutVersion: manifest.PrincipalLayoutVersion,
		},
		Channel: f.pair.newSet.Channel, Tag: f.pair.newSet.ReleaseTag,
	}
}

// request is the command apply with the second set.
func (f *updateCutRuns) request() UpdateRequest {
	r := f.pair.second
	return UpdateRequest{Command: update.ResultApply, Root: f.pair.root, SetDir: r.SetDir, Roots: r.Roots, Clock: r.Clock, ReleaseTag: r.ReleaseTag}
}

// pending is the command apply without a set.
func (f *updateCutRuns) pending() UpdateRequest {
	r := f.request()
	r.SetDir = ""
	return r
}

func (f *updateCutRuns) environment(t *testing.T, row *updateCutPairRow) []string {
	t.Helper()
	// HOME is private: admission looks below it for a unit of this installation.
	environment := []string{"WITSELF_HOME=" + f.scratch, "DSH_HOME=" + f.scratch, "GORACE=atexit_sleep_ms=0",
		"WITSELF_RUNTIME=local", "HOME=" + f.home}
	if row == nil {
		return environment
	}
	raw, err := json.Marshal(row)
	removeMust(t, err)
	return append(environment, updateCutPairVariable+"="+string(raw))
}

type updateCutRun struct {
	cmd          *exec.Cmd
	wire, output *os.File
	ended        chan struct{}
	err          error
	began        time.Time
	took         time.Duration
}

// start never names the root in an argument and gives the child no pipe: every
// process that names the root counts as the installation, and a pipe would bind
// this run to the last program that holds it.
func (f *updateCutRuns) start(t *testing.T, binary string, environment []string, request UpdateRequest, limit time.Duration) *updateCutRun {
	t.Helper()
	input, err := json.Marshal(updateCutRunRequest{Update: request})
	removeMust(t, err)
	run := &updateCutRun{ended: make(chan struct{})}
	run.wire, err = os.CreateTemp(f.scratch, "answer-")
	removeMust(t, err)
	run.output, err = os.CreateTemp(f.scratch, "output-")
	removeMust(t, err)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), limit)
	run.cmd = exec.CommandContext(ctx, binary, "-test.run=^TestUpdateCutRunChild$", "--", updateCutRunChildArg)
	run.cmd.Env, run.cmd.Stdin = environment, bytes.NewReader(input)
	run.cmd.Stdout, run.cmd.Stderr, run.cmd.ExtraFiles = run.output, run.output, []*os.File{run.wire}
	run.began = time.Now()
	removeMust(t, run.cmd.Start())
	go func() {
		run.err, run.took = run.cmd.Wait(), time.Since(run.began)
		if ctx.Err() != nil {
			run.err = errors.Join(errors.New("the child reached its limit"), run.err)
		}
		close(run.ended)
	}()
	t.Cleanup(func() {
		cancel()
		<-run.ended
		if t.Failed() {
			raw, _ := os.ReadFile(run.output.Name())
			t.Logf("end of the child's output: %q", raw[max(0, len(raw)-2048):])
		}
		_, _ = run.wire.Close(), run.output.Close()
	})
	return run
}

func (r *updateCutRun) answer(t *testing.T) UpdateResult {
	t.Helper()
	<-r.ended
	if r.err != nil {
		t.Fatalf("the child ended without an answer: %v", r.err)
	}
	var got UpdateResult
	decoder := json.NewDecoder(bytes.NewReader(fixtureBytes(t, r.wire.Name())))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&got); err != nil || decoder.More() {
		t.Fatalf("the child's answer is not readable: %v", err)
	}
	t.Logf("run took %s: %s %s", r.took, got.Token, got.Reason)
	return got
}

// ask runs a command that only answers.
func (f *updateCutRuns) ask(t *testing.T, request UpdateRequest) UpdateResult {
	t.Helper()
	return f.start(t, f.binary, f.environment(t, &f.row), request, updateCutAnswerLimit).answer(t)
}

func (f *updateCutRuns) updates(names ...string) string {
	return filepath.Join(append([]string{f.pair.root, "journal", "updates"}, names...)...)
}

// operations lists the folders of updates. It is the one reading of the root
// while a child runs: the ID of an operation is random.
func (f *updateCutRuns) operations(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(f.updates())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	var found []string
	for _, entry := range entries {
		if entry.IsDir() {
			found = append(found, entry.Name())
		}
	}
	return found
}

// wait ends as soon as the event of a new operation stands and names the operation.
func (f *updateCutRuns) wait(t *testing.T, run *updateCutRun, known []string, event string) string {
	t.Helper()
	for {
		for _, operation := range f.operations(t) {
			if _, err := os.Lstat(f.updates(operation, event)); err == nil && !slices.Contains(known, operation) {
				return operation
			}
		}
		select {
		case <-run.ended:
			t.Fatalf("the run ended before %s: %+v", event, run.answer(t))
		case <-time.After(2 * time.Millisecond):
		}
	}
}

// clean ends what a row left alive, and the row has failed then. It judges each
// process again behind an open handle, so a number with a new owner is safe.
func (f *updateCutRuns) clean(t *testing.T) {
	t.Helper()
	found, known := updatePictureProcesses(f.pair.root)
	if known && len(found) == 0 {
		return
	}
	t.Errorf("a process of the installation outlived the row: %d found, list complete %t", len(found), known)
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		for pid, birth := range found {
			handle, err := unix.PidfdOpen(pid, 0)
			if err != nil {
				continue
			}
			if again, _ := listUpdatePictureProcesses(f.pair.root); again[pid] == birth {
				_ = unix.PidfdSendSignal(handle, unix.SIGKILL, nil, 0)
			}
			_ = unix.Close(handle)
		}
		if found, known = listUpdatePictureProcesses(f.pair.root); known && len(found) == 0 {
			return
		}
	}
	t.Error("a process of the installation is still alive")
}

// updateCutTree judges a finished update. The copy of pg, its inode, the
// manifest and the log are those from before the run.
type updateCutTree struct {
	f             *updateCutRuns
	pg            string
	inode         uint64
	manifest, log []byte
	before, whole updatePicture
	earlier       []string // The updates from before the run.
	operation     string
	staged        bool // This run has unpacked the second release itself.
	except        []string
}

func updateCutInode(t *testing.T, path string) uint64 {
	t.Helper()
	var st unix.Stat_t
	removeMust(t, unix.Lstat(path, &st))
	return st.Ino
}

// updateCutSameTree compares names, types, modes and bytes and names the first difference.
func updateCutSameTree(before, after string) (string, error) {
	list := func(root string) (map[string]fs.FileMode, error) {
		found := make(map[string]fs.FileMode)
		return found, filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			name, err := filepath.Rel(root, path)
			found[name] = info.Mode()
			return err
		})
	}
	old, err := list(before)
	if err != nil {
		return "", err
	}
	got, err := list(after)
	if err != nil {
		return "", err
	}
	if !maps.Equal(old, got) {
		return "names or modes", nil
	}
	for _, name := range slices.Sorted(maps.Keys(old)) {
		if !old[name].IsRegular() {
			continue
		}
		a, err := os.ReadFile(filepath.Join(before, name))
		if err != nil {
			return "", err
		}
		b, err := os.ReadFile(filepath.Join(after, name))
		if err != nil {
			return "", err
		}
		if !bytes.Equal(a, b) {
			return "bytes of " + name, nil
		}
	}
	return "", nil
}

// successor gives the name and the state of the second release's row, or nothing.
func (f *updateCutRuns) successor(t *testing.T) (name, state string) {
	t.Helper()
	var journal struct {
		Generations map[string]struct {
			State string `json:"state"`
		} `json:"generations"`
	}
	removeMust(t, json.Unmarshal(fixtureBytes(t, filepath.Join(f.pair.root, "payload", "handoff.json")), &journal))
	for generation, row := range journal.Generations {
		if generation != f.before.selected {
			name, state = generation, row.State
		}
	}
	return name, state
}

// closes says whether the last line of the log closes this operation. That line
// has no ID: it repeats the time of the terminal record, and the line before it
// that opens an update names the operation.
func (f *updateCutRuns) closes(t *testing.T, operation, direction string) bool {
	t.Helper()
	type line struct {
		Operation string    `json:"operation"`
		Step      string    `json:"step"`
		State     string    `json:"state"`
		At        time.Time `json:"at"`
		UpdateID  string    `json:"update_id"`
	}
	var terminal struct {
		Operation string    `json:"operation_id"`
		Direction string    `json:"direction"`
		At        time.Time `json:"at"`
	}
	raw, err := os.ReadFile(f.updates(operation, "terminal.json"))
	if err != nil || json.Unmarshal(raw, &terminal) != nil || terminal.Operation != operation || terminal.Direction != direction {
		return false
	}
	var opened string
	var last line
	for text := range strings.SplitSeq(strings.TrimSuffix(string(fixtureBytes(t, filepath.Join(f.pair.root, "journal", "operations.jsonl"))), "\n"), "\n") {
		last = line{}
		if json.Unmarshal([]byte(text), &last) != nil {
			return false
		}
		if last.UpdateID != "" {
			opened = last.UpdateID
		}
	}
	return opened == operation && last == line{Operation: "update", Step: "operation", State: "done", At: terminal.At}
}

// interrupted asks the cell of this release whether an operation is open.
func (f *updateCutRuns) interrupted(t *testing.T, generation string) bool {
	t.Helper()
	g, err := trust.LoadGeneration(f.pair.root, generation)
	removeMust(t, err)
	cfg, err := configuration(f.pair.root, g)
	removeMust(t, err)
	cell, err := localcell.New(cfg)
	removeMust(t, err)
	i, err := cell.Inspect(t.Context())
	removeMust(t, err)
	return i.Interrupted != nil
}

// stands says which of these names stand below the root.
func (f *updateCutRuns) stands(names ...string) []string {
	var found []string
	for _, name := range names {
		if _, err := os.Lstat(filepath.Join(f.pair.root, name)); !errors.Is(err, fs.ErrNotExist) {
			found = append(found, name)
		}
	}
	return found
}

func updateCutManifestChanges(before, after []byte) ([]string, error) {
	var old, got map[string]json.RawMessage
	if err := errors.Join(json.Unmarshal(before, &old), json.Unmarshal(after, &got)); err != nil {
		return nil, err
	}
	names := make(map[string]bool)
	for name := range old {
		names[name] = true
	}
	for name := range got {
		names[name] = true
	}
	var changed []string
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if !bytes.Equal(old[name], got[name]) {
			changed = append(changed, name)
		}
	}
	return changed, nil
}

var updateCutAttempt = regexp.MustCompile(`attempt_[a-z0-9]+`)

// evidence is everything that a finished update keeps in its folder. The old
// database at source/pg is judged on its own.
func (w updateCutTree) evidence() []string {
	names := []string{".", "copy", "copy/inventory.json", "copy/manifest.json", "copy/witness.json", "journal-before.json", "move.json",
		"permits", "plan.json", "preparation.json", "source", "source/pg", "sql-final-ATTEMPT.json", "sql-target.json", "terminal.json"}
	for number := 1; number <= 18; number++ {
		names = append(names, fmt.Sprintf("event-%02d.json", number), fmt.Sprintf("proof-%02d.json", number))
	}
	// The private PostgreSQL, the migrator, the server and the worker.
	for range 4 {
		names = append(names, "permits/ATTEMPT", "permits/ATTEMPT/bound.json", "permits/ATTEMPT/intent.json", "permits/ATTEMPT/permission.json")
	}
	if w.staged {
		names = append(names, "build", "claims", "claims/builder.json", "claims/introduced.json")
	}
	slices.Sort(names)
	return names
}

func (w updateCutTree) kept(t *testing.T) []string {
	t.Helper()
	var names []string
	folder := w.f.updates(w.operation)
	removeMust(t, filepath.WalkDir(folder, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(folder, path)
		names = append(names, updateCutAttempt.ReplaceAllString(name, "ATTEMPT"))
		if name == "source/pg" {
			return fs.SkipDir
		}
		return err
	}))
	slices.Sort(names)
	return names
}

// differences reads the finished tree again. Only the rows and settings are
// those of the one whole picture, because nothing starts PostgreSQL between.
// The pictures also find a fence that stands and a process that lives.
func (w updateCutTree) differences(t *testing.T) []string {
	t.Helper()
	var found []string
	expect := func(met bool, text string) {
		if !met {
			found = append(found, text)
		}
	}
	root, second := w.f.pair.root, strings.TrimPrefix(w.f.pair.second.ReleaseTag, "v")
	target, _ := w.f.successor(t)
	after := takeUpdatePictureFiles(t, root)
	after.rows, after.settings, after.databaseMeasured = w.whole.rows, w.whole.settings, w.whole.databaseMeasured

	kept, evidence := w.kept(t), w.evidence()
	expect(slices.Equal(kept, evidence), fmt.Sprintf("the folder of the update has %q, want %q", kept, evidence))
	updates, err := os.ReadDir(w.f.updates())
	removeMust(t, err)
	expect(len(updates) == len(w.earlier)+3, "another number of names beside the updates")
	var reference struct{ Operation string }
	raw, err := os.ReadFile(w.f.updates("current.json"))
	expect(err == nil && json.Unmarshal(raw, &reference) == nil && reference.Operation == w.operation, "the reference does not name the update")
	expect(bytes.HasPrefix(fixtureBytes(t, filepath.Join(root, "journal", "operations.jsonl")), w.log), "the log lost its earlier lines")
	expect(w.f.closes(t, w.operation, "committed"), "the log does not close the update")
	expect(!w.f.interrupted(t, target), "the cell is interrupted")

	source := w.f.updates(w.operation, "source", "pg")
	expect(updateCutInode(t, source) == w.inode, "the old database is another folder")
	expect(updateCutInode(t, filepath.Join(root, "pg")) != w.inode, "pg is still the old folder")
	difference, err := updateCutSameTree(w.pg, source)
	removeMust(t, err)
	expect(difference == "", "the old database differs: "+difference)

	manifest := make(map[string]json.RawMessage)
	raw = fixtureBytes(t, filepath.Join(root, "manifest.json"))
	changed, err := updateCutManifestChanges(w.manifest, raw)
	removeMust(t, errors.Join(err, json.Unmarshal(raw, &manifest)))
	expect(slices.Equal(changed, []string{"server_version", "worker_version"}), fmt.Sprintf("changed members of the manifest: %q", changed))
	for _, name := range []string{"server_version", "worker_version"} {
		expect(bytes.Contains(manifest[name], []byte(" "+second+" ")), "the manifest has another "+name)
	}

	expect(after.selected == target && after.projectionsAgree, "selection and projections disagree")
	return append(found, compareUpdatePictures(w.before, after, append(w.except,
		"manifest.json",            // the landing writes the two versions of the programs
		repairEntryName,            // the settlement points the entry at the second release
		"payload/handoff.json",     // the staging and the switch write their rows
		"journal/operations.jsonl", // the update writes its opening and its closing line
	)...)...)
}

// tree remembers the stopped cell before a run.
func (f *updateCutRuns) tree(t *testing.T, before updatePicture) updateCutTree {
	t.Helper()
	if len(f.stands("journal/updates/current.json")) != 0 {
		t.Fatal("a reference stands before the first finished update")
	}
	root, pg := f.pair.root, filepath.Join(t.TempDir(), "pg")
	removeMust(t, copyUpdatePairTree(filepath.Join(root, "pg"), pg))
	return updateCutTree{f: f, pg: pg, inode: updateCutInode(t, filepath.Join(root, "pg")), before: before, earlier: f.operations(t),
		manifest: fixtureBytes(t, filepath.Join(root, "manifest.json")), log: fixtureBytes(t, filepath.Join(root, "journal", "operations.jsonl"))}
}

// whole is one uncut run from the kept copy.
func (f *updateCutRuns) whole(t *testing.T) {
	f.pair.reset(t)
	tree := f.tree(t, f.before)
	tree.staged = true
	run := f.start(t, f.binary, f.environment(t, &f.row), f.request(), updateCutRunLimit)
	tree.operation = f.wait(t, run, nil, "event-01.json")

	// The first run holds its locks until its end, and the proof has no
	// shortest time. So the second command starts at the first event.
	second := f.start(t, f.binary, f.environment(t, &f.row), f.pending(), updateCutAnswerLimit)
	busy := second.answer(t)
	if len(f.stands(filepath.Join("journal", "updates", tree.operation, "terminal.json"))) != 0 {
		t.Fatal("the second command came too late")
	}
	want := UpdateResult{Token: update.ResultUnfinished, Reason: update.ReasonBusy, InstallationID: f.pair.installationID, Registration: RepairUnregistered}
	if busy != want {
		t.Errorf("the second command answered %+v, want %+v", busy, want)
	}
	if second.took > 10*time.Second {
		t.Errorf("the second command took %s", second.took)
	}
	<-run.ended
	target, _ := f.successor(t)
	tree.except = []string{
		"payload/" + target, // the staging unpacks the second release
		"trust",             // the staging accepts the second set
		"journal/updates",   // the first update of a cell makes this folder
	}
	f.finished(t, run, &tree)
	f.damage(t, tree)
	f.serve(t, f.pair.second.ReleaseTag)

	before := takeUpdatePictureFiles(t, f.pair.root)
	for _, row := range []struct {
		request UpdateRequest
		reason  update.ResultReason
		target  string
	}{
		{f.request(), update.ReasonAlreadyInstalled, f.pair.second.ReleaseTag},
		{f.pending(), update.ReasonNothingPending, ""},
	} {
		if got, want := f.ask(t, row.request), f.refused(row.reason, f.pair.second.ReleaseTag, row.target); got != want {
			t.Errorf("the finished cell answered %+v, want %+v", got, want)
		}
	}
	expectUpdatePictureUnchanged(t, before, takeUpdatePictureFiles(t, f.pair.root))
}

// finished takes the answer of a run that reached the second release and judges its tree.
func (f *updateCutRuns) finished(t *testing.T, run *updateCutRun, tree *updateCutTree) {
	t.Helper()
	if got, want := run.answer(t), f.updated(tree.operation); got != want {
		t.Fatalf("the run answered %+v, want %+v", got, want)
	}
	tree.whole = takeUpdatePicture(t, f.pair.root, f.pair.binaries.PostgresDir)
	target, _ := f.successor(t)
	expectUpdatePictureSelected(t, tree.before, tree.whole, target)
	for _, difference := range tree.differences(t) {
		t.Errorf("finished tree: %s", difference)
	}
	t.Logf("from event 09 to event 18: %s", f.written(t, tree.operation, "event-18.json").Sub(f.written(t, tree.operation, "event-09.json")))
}

func (f *updateCutRuns) written(t *testing.T, operation, event string) time.Time {
	t.Helper()
	info, err := os.Lstat(f.updates(operation, event))
	removeMust(t, err)
	return info.ModTime()
}

// damage proves each comparison of the finished tree with one damage of its own.
func (f *updateCutRuns) damage(t *testing.T, tree updateCutTree) {
	t.Helper()
	replace := func(path string, change func([]byte) []byte) func(*testing.T) func() {
		return func(t *testing.T) func() {
			original := fixtureBytes(t, path)
			fixtureWrite(t, path, change(slices.Clone(original)))
			return func() { fixtureWrite(t, path, original) }
		}
	}
	root := f.pair.root
	for _, row := range []struct {
		name string
		do   func(*testing.T) func()
		want []string
	}{
		{"old_byte", replace(f.updates(tree.operation, "source", "pg", "PG_VERSION"), func(raw []byte) []byte {
			raw[0] ^= 1
			return raw
		}), []string{"the old database differs: bytes of PG_VERSION"}},
		{"fence", func(t *testing.T) func() {
			path := filepath.Join(root, "journal", "maintenance.json")
			fixtureWrite(t, path, []byte("{}"))
			return func() { removeMust(t, os.Remove(path)) }
		}, []string{"maintenance record added"}},
		{"closing_line", replace(filepath.Join(root, "journal", "operations.jsonl"), func(raw []byte) []byte {
			return raw[:bytes.LastIndexByte(raw[:len(raw)-1], '\n')+1]
		}), []string{"the log does not close the update", "the cell is interrupted"}},
		{"entry", func(t *testing.T) func() {
			path := filepath.Join(root, repairEntryName)
			point := func(text string) { removeMust(t, errors.Join(os.Remove(path), os.Symlink(text, path))) }
			now, err := os.Readlink(path)
			removeMust(t, err)
			old, err := os.Readlink(filepath.Join(f.pair.baseline, repairEntryName))
			removeMust(t, err)
			point(old)
			return func() { point(now) }
		}, []string{"selection and projections disagree"}},
		{"process", func(t *testing.T) func() {
			cmd := exec.Command("/bin/cat")
			cmd.Dir = root
			input, err := cmd.StdinPipe()
			removeMust(t, err)
			removeMust(t, cmd.Start())
			return func() { removeMust(t, errors.Join(input.Close(), cmd.Wait())) }
		}, []string{"installation process left alive"}},
	} {
		t.Run("damage_"+row.name, func(t *testing.T) {
			undo := row.do(t)
			got := tree.differences(t)
			undo()
			if !slices.Equal(got, row.want) {
				t.Errorf("differences %q, want %q", got, row.want)
			}
			if left := tree.differences(t); len(left) != 0 {
				t.Errorf("the damage stayed: %q", left)
			}
		})
	}
}

// entrance proves that only the overlay and the variable together open the way,
// and that no refusal leaves a trace.
func (f *updateCutRuns) entrance(t *testing.T) {
	plain, err := os.Executable()
	removeMust(t, err)
	development, installed, higher := f.request(), f.request(), f.row
	development.ReleaseTag = ""
	installed.SetDir, installed.ReleaseTag = f.pair.first.SetDir, f.pair.first.ReleaseTag
	higher.SourceMinMinor++
	higher.TargetMinMinor++
	for _, row := range []struct {
		name, binary string
		row          *updateCutPairRow
		request      UpdateRequest
		reason       update.ResultReason
	}{
		{"no_variable", f.binary, nil, f.request(), update.ReasonReleasePairNotSupported},
		{"no_overlay", plain, &f.row, f.request(), update.ReasonReleasePairNotSupported},
		{"no_tag", f.binary, &f.row, development, update.ReasonDevelopmentBuild},
		{"first_set", f.binary, &f.row, installed, update.ReasonAlreadyInstalled},
		{"higher_minors", f.binary, &higher, f.request(), update.ReasonReleasePairNotSupported},
		{"no_set", f.binary, &f.row, f.pending(), update.ReasonNothingPending},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := takeUpdatePictureFiles(t, f.pair.root)
			target := row.request.ReleaseTag
			if row.request.SetDir == "" {
				target = ""
			}
			got := f.start(t, row.binary, f.environment(t, row.row), row.request, updateCutAnswerLimit).answer(t)
			if want := f.refused(row.reason, f.pair.first.ReleaseTag, target); got != want {
				t.Errorf("the child answered %+v, want %+v", got, want)
			}
			expectUpdatePictureUnchanged(t, before, takeUpdatePictureFiles(t, f.pair.root))
			if left := f.stands("journal/updates"); len(left) != 0 {
				t.Error("a refusal left the folder of the updates")
			}
		})
	}
}

// stopped stops a run while server, worker and the private PostgreSQL live, and
// then updates the same cell.
func (f *updateCutRuns) stopped(t *testing.T) {
	f.pair.reset(t)
	run := f.start(t, f.binary, f.environment(t, &f.row), f.request(), updateCutRunLimit)
	operation := f.wait(t, run, nil, "event-14.json")
	signal := func(number syscall.Signal) {
		t.Helper()
		removeMust(t, run.cmd.Process.Signal(number))
	}
	// Only the child gets a signal. While it stands still its programs can be counted.
	signal(syscall.SIGSTOP)
	programs := updateCutPrograms(t, f.pair.root, run.cmd.Process.Pid)
	signal(syscall.SIGTERM)
	signal(syscall.SIGCONT)
	got := run.answer(t)
	target, state := f.successor(t)
	if state != "staged" {
		t.Fatalf("the stop came too late: the run answered %s, want %s, and the second release is %q", got.Token, update.ResultNotUpdated, state)
	}
	want := UpdateResult{Token: update.ResultNotUpdated, Reason: update.ReasonStopped, InstallationID: f.pair.installationID, Operation: operation,
		Installed: f.pair.first.ReleaseTag, Target: f.pair.second.ReleaseTag, Stopped: true, Registration: RepairUnregistered}
	if got != want {
		t.Fatalf("the stopped run answered %+v, want %+v", got, want)
	}
	for pid, birth := range programs {
		if now, err := updatePictureProcessIdentity(filepath.Join("/proc", strconv.Itoa(pid))); err == nil && now == birth {
			t.Errorf("process %d of the candidate still lives", pid)
		}
	}
	folder := filepath.Join("journal", "updates", operation)
	join := func(names ...string) []string {
		for i := range names {
			names[i] = filepath.Join(folder, names[i])
		}
		return names
	}
	if records := join("abort.json", "claims/builder.json", "claims/introduced.json", "dispose.json", "disposed.json", "terminal.json"); !slices.Equal(f.stands(records...), records) {
		t.Errorf("records of the back-out: %q, want %q", f.stands(records...), records)
	}
	if left := f.stands(append(join("event-17.json", "reserve", "copy", "source", "postgres", "postgres.log"), "journal/maintenance.json")...); len(left) != 0 {
		t.Errorf("the back-out left %q", left)
	}
	if !f.closes(t, operation, "aborted") || f.interrupted(t, f.before.selected) {
		t.Error("the back-out did not close the update")
	}
	after := takeUpdatePicture(t, f.pair.root, f.pair.binaries.PostgresDir)
	if after.selected != f.before.selected || !after.projectionsAgree {
		t.Error("the back-out changed the selection")
	}
	expectUpdatePictureExcept(t, f.before, after,
		"payload/"+target,                             // the staged release stays
		"payload/handoff.json",                        // and so does its row
		"trust",                                       // the staging accepted the second set
		"journal/operations.jsonl", "journal/updates", // the lines and the records of this update
	)
	f.serve(t, f.pair.first.ReleaseTag)

	// The same command again, on this tree. The start above has written in pg.
	tree := f.tree(t, takeUpdatePicture(t, f.pair.root, f.pair.binaries.PostgresDir))
	counter := f.counter(t)
	run = f.start(t, f.binary, f.environment(t, &f.row), f.request(), updateCutRunLimit)
	tree.operation = f.wait(t, run, tree.earlier, "event-01.json")
	builder := join("claims/builder.json")
	tree.except = []string{
		builder[0], // the second staging takes the builder's claim of the first back
		"journal/updates/current.json", "journal/updates/high-water.json", "journal/updates/" + tree.operation,
	}
	f.finished(t, run, &tree)
	if len(f.stands(builder...)) != 0 {
		t.Error("the builder's claim of the first try still stands")
	}
	if got := f.counter(t); got != counter+1 {
		t.Errorf("the counter went from %d to %d", counter, got)
	}
	if got := f.operations(t); len(got) != 2 || !slices.Contains(got, operation) || !slices.Contains(got, tree.operation) {
		t.Errorf("folders of updates: %q, want %q and %q", got, operation, tree.operation)
	}
	f.serve(t, f.pair.second.ReleaseTag)
}

func (f *updateCutRuns) counter(t *testing.T) int {
	t.Helper()
	var record struct{ Value int }
	removeMust(t, json.Unmarshal(fixtureBytes(t, f.updates("high-water.json")), &record))
	return record.Value
}

// updateCutPrograms names the children of a stopped child. The other processes
// of the installation belong to the private server.
func updateCutPrograms(t *testing.T, root string, child int) map[int]string {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(child), "stat"))
		removeMust(t, err)
		if strings.HasPrefix(string(raw[bytes.LastIndex(raw, []byte(") "))+2:]), "T ") {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the child did not stand still")
		}
	}
	found, known := updatePictureProcesses(root)
	children := make(map[int]string)
	var names []string
	for pid, birth := range found {
		dir := filepath.Join("/proc", strconv.Itoa(pid))
		raw, err := os.ReadFile(filepath.Join(dir, "status"))
		removeMust(t, err)
		if !strings.Contains(string(raw), "\nPPid:\t"+strconv.Itoa(child)+"\n") {
			continue
		}
		program, err := os.Readlink(filepath.Join(dir, "exe"))
		removeMust(t, err)
		children[pid], names = birth, append(names, filepath.Base(program))
	}
	slices.Sort(names)
	if want := []string{"postgres", "witself-server", "witself-worker"}; !known || !slices.Equal(names, want) {
		t.Fatalf("programs of the candidate: %q, want %q", names, want)
	}
	return children
}

// refused is the whole answer of a command that changed nothing.
func (f *updateCutRuns) refused(reason update.ResultReason, installed, target string) UpdateResult {
	return UpdateResult{Token: update.ResultRefused, Reason: reason, InstallationID: f.pair.installationID,
		Installed: installed, Target: target, Registration: RepairUnregistered}
}

// updated is the whole answer of a run that reached the second release.
func (f *updateCutRuns) updated(operation string) UpdateResult {
	return UpdateResult{Token: update.ResultUpdated, Success: true, InstallationID: f.pair.installationID, Operation: operation,
		Installed: f.pair.first.ReleaseTag, Target: f.pair.second.ReleaseTag, Registration: RepairUnregistered}
}

// serve starts the cell with the installed release, reads the data of a person
// through the API, writes one more row and stops the cell.
func (f *updateCutRuns) serve(t *testing.T, tag string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	g, err := trust.LoadGeneration(f.pair.root, serviceActiveRecord(t, f.pair.root).Generation)
	removeMust(t, err)
	if g.Tag != tag {
		t.Fatalf("the cell has release %s, want %s", g.Tag, tag)
	}
	cfg, err := configuration(f.pair.root, g)
	removeMust(t, err)
	cell, err := localcell.New(cfg)
	removeMust(t, err)
	stopped := false
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if !stopped && cell.Stop(cleanup) != nil {
			t.Error("the cell did not stop after a failure")
		}
	}()
	if err := cell.Start(ctx); err != nil {
		t.Fatalf("the cell did not start with release %s: %v", tag, err)
	}
	i, err := cell.Inspect(ctx)
	if err != nil || i.Manifest == nil || i.Manifest.LastVerifiedSchemaVersion != store.SchemaVersion() {
		t.Fatal("the started cell did not verify its schema")
	}
	var programs []string
	found, known := updatePictureProcesses(f.pair.root)
	for pid := range found {
		program, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "exe"))
		removeMust(t, err)
		programs = append(programs, program)
		if !strings.HasPrefix(program, filepath.Join(f.pair.root, "payload", g.Name)+"/") {
			t.Errorf("a program of the cell runs from %s", program)
		}
	}
	if !known || !slices.Contains(programs, cfg.Binaries.Server) || !slices.Contains(programs, cfg.Binaries.Worker) {
		t.Errorf("server or worker of release %s does not run: %q", tag, programs)
	}
	api, token := "http://"+net.JoinHostPort("127.0.0.1", strconv.Itoa(i.Manifest.Ports.ServerAPI)), f.pair.token.Reveal()
	for number, memory := range f.pair.memories {
		got, err := client.GetMemory(ctx, api, token, memory.id)
		if number == len(f.pair.memories)-1 {
			if !errors.Is(err, client.ErrNotFound) {
				t.Error("the deleted memory was not refused as absent")
			}
		} else if err != nil || got.Content != memory.content {
			t.Errorf("memory %d does not have its text", number)
		}
	}
	text := "after " + tag
	if result, err := client.CaptureMemory(ctx, api, token, client.CaptureMemoryInput{
		Content: text, Kind: "observation", CaptureReason: "explicit", IdempotencyKey: "pair-row-" + tag,
		Evidence: []client.MemoryEvidenceInput{{Type: "conversation", State: "unavailable", UnavailableReason: "not_recorded"}},
	}); err != nil || result.Memory.Content != text {
		t.Error("a new memory was not written")
	}
	if err := cell.Stop(ctx); err != nil {
		t.Fatalf("the cell did not stop: %v", err)
	}
	stopped = true
}
