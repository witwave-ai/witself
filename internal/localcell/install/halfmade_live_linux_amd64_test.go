package install

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func TestHalfmadeC2LiveWithoutSelection(t *testing.T) {
	pg := os.Getenv("WITSELF_LOCALCELL_PGBIN")
	if pg == "" {
		_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: no PostgreSQL binaries\n", t.Name())
		t.Skip("no PostgreSQL binaries")
	}
	req, _ := fixture(t, pg)
	binary := instrumentedBinary(t)

	// A failure can leave PostgreSQL live. Keep this root outside t.TempDir
	// and preserve it and the sibling evidence on every unproven outcome.
	dir, err := os.MkdirTemp("/tmp", "wlc-c3-")
	if err != nil {
		t.Fatal("could not create the private fixture parent")
	}
	parentInfo := halfmadeC2Path(t, dir, os.ModeDir|0700)
	req.Root = filepath.Join(dir, "cell")
	if len(req.Root) > MaxRootBytes {
		t.Fatal("fixture root: length limit")
	}
	if _, err := os.Lstat(req.Root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("fixture root was present before launch")
	}
	marker := filepath.Join(dir, "sibling")
	markerBytes := []byte("C3 sibling marker")
	fixtureWrite(t, marker, markerBytes)
	markerInfo := halfmadeC2Path(t, marker, 0600)

	input := filepath.Join(dir, "request")
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal("fixture request: encoding failed")
	}
	fixtureWrite(t, input, raw)

	cmd := proofProcess(t, binary, input, "done install postgres")
	runErr := cmd.Run() // Run joins the child whenever Start succeeds.
	var exitErr *exec.ExitError
	if !errors.As(runErr, &exitErr) || cmd.ProcessState == nil ||
		cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL || t.Context().Err() != nil {
		t.Fatal("installer cut: expected joined signal exit")
	}

	ctx := t.Context()
	rootInfo := halfmadeC2Path(t, req.Root, os.ModeDir|0700)
	id := halfmadeInstallation(t, req.Root)
	name, err := trust.ReadActivatedGeneration(ctx, req.Root)
	if err != nil || name == "" {
		t.Fatal("original selection: activated generation unverified")
	}
	generation, err := trust.LoadGeneration(req.Root, name)
	if err != nil || trust.RecheckGeneration(req.Root, generation) != nil {
		t.Fatal("original generation: fixture tools unverified")
	}
	cfg, err := configuration(req.Root, generation)
	if err != nil || cfg.Binaries.PostgresDir == "" {
		t.Fatal("original generation: PostgreSQL tools unavailable")
	}
	cell, err := localcell.New(cfg)
	if err != nil {
		t.Fatal("cell setup: inspection unavailable")
	}
	before := halfmadeOpenInstall(ctx, t, cell, req.Root, id, "initial cut")
	pgState := before.Processes["postgres"]
	record := halfmadeLivePostgres(t, req.Root, pgState)

	journal := filepath.Join(req.Root, "journal", "operations.jsonl")
	journalBefore := halfmadeDoneJournal(t, journal)
	manifestPath := filepath.Join(req.Root, "manifest.json")
	manifestBefore := fixtureBytes(t, manifestPath)
	installationPath := filepath.Join(req.Root, ".witself-installation.json")
	installationBefore := fixtureBytes(t, installationPath)

	recordPath := filepath.Join(req.Root, "run", "postgres.json")
	recordBefore := fixtureBytes(t, recordPath)
	pidPath := filepath.Join(req.Root, "pg", "postmaster.pid")
	pidBefore := fixtureBytes(t, pidPath)

	handoffPath := filepath.Join(req.Root, "payload", "handoff.json")
	payload := filepath.Dir(handoffPath)
	payloadInfo := halfmadeC2Path(t, payload, os.ModeDir|0700)
	handoffInfo := halfmadeC2Path(t, handoffPath, 0600)
	original := fixtureBytes(t, handoffPath)
	var handoff trust.HandoffJournal
	if json.Unmarshal(original, &handoff) != nil || handoff.Version != 2 ||
		len(handoff.Generations) != 1 || handoff.Generations[name].State != "activated" ||
		handoff.Generations[name].Receipt == nil || handoff.Generations[name].Receipt.Generation != name {
		t.Fatal("initial handoff did not select its sole generation")
	}
	// SWAP1: build the staged flip as an anonymous map with all six wire
	// members. The original row's staging_anchor is kept so the flip does
	// not change the staging anchor.
	var originalFields map[string]json.RawMessage
	var originalRows map[string]map[string]json.RawMessage
	if json.Unmarshal(original, &originalFields) != nil ||
		json.Unmarshal(originalFields["generations"], &originalRows) != nil {
		t.Fatal("initial handoff: raw generation parse failed")
	}
	anchor := originalRows[name]["staging_anchor"]
	if len(anchor) == 0 {
		t.Fatal("initial handoff: missing staging anchor")
	}
	flipped := map[string]any{
		"version":  handoff.Version,
		"revision": handoff.Revision,
		"generations": map[string]any{
			name: map[string]any{
				"state":               "staged",
				"receipt":             nil,
				"activation_revision": uint64(0),
				"predecessor":         nil,
				"update_binding":      nil,
				"staging_anchor":      json.RawMessage(anchor),
			},
		},
	}
	staged, err := json.Marshal(flipped)
	if err != nil {
		t.Fatal("could not encode the staged handoff")
	}

	checkSibling := func() {
		t.Helper()
		if !os.SameFile(parentInfo, halfmadeC2Path(t, dir, os.ModeDir|0700)) ||
			!os.SameFile(markerInfo, halfmadeC2Path(t, marker, 0600)) ||
			!bytes.Equal(fixtureBytes(t, marker), markerBytes) {
			t.Fatal("fixture parent or sibling custody changed")
		}
	}
	checkHandoff := func(want []byte) []byte {
		t.Helper()
		if !os.SameFile(handoffInfo, halfmadeC2Path(t, handoffPath, 0600)) {
			t.Fatal("handoff file custody changed")
		}
		got := fixtureBytes(t, handoffPath)
		if !bytes.Equal(got, want) {
			t.Fatal("handoff bytes changed")
		}
		return got
	}
	checkLiveCut := func(phase string) {
		t.Helper()
		checkSibling()
		if !os.SameFile(rootInfo, halfmadeC2Path(t, req.Root, os.ModeDir|0700)) ||
			!os.SameFile(payloadInfo, halfmadeC2Path(t, payload, os.ModeDir|0700)) {
			t.Fatalf("%s fixture root or payload custody changed", phase)
		}
		if trust.RecheckGeneration(req.Root, generation) != nil {
			t.Fatalf("%s generation verification failed", phase)
		}
		state := halfmadeOpenInstall(ctx, t, cell, req.Root, id, phase)
		if *state.Interrupted != *before.Interrupted || halfmadeInstallation(t, req.Root) != id ||
			!bytes.Equal(halfmadeDoneJournal(t, journal), journalBefore) ||
			!bytes.Equal(fixtureBytes(t, manifestPath), manifestBefore) ||
			!bytes.Equal(fixtureBytes(t, installationPath), installationBefore) ||
			!bytes.Equal(fixtureBytes(t, recordPath), recordBefore) ||
			!bytes.Equal(fixtureBytes(t, pidPath), pidBefore) {
			t.Fatalf("%s interrupted install evidence changed", phase)
		}
		if state.Processes["postgres"] != pgState || halfmadeLivePostgres(t, req.Root, state.Processes["postgres"]) != record {
			t.Fatalf("%s original PostgreSQL identity changed", phase)
		}
	}
	checkStaged := func() {
		t.Helper()
		selected, reason := trust.ReadActivatedGeneration(ctx, req.Root)
		if selected != "" || reason != trust.ReasonHandoffTransition {
			t.Fatal("staged handoff did not report the exact missing selection")
		}
		// Read the file independently and verify the activation lookup left it intact.
		var snapshot trust.HandoffJournal
		stagedRaw := checkHandoff(staged)
		if json.Unmarshal(stagedRaw, &snapshot) != nil ||
			snapshot.Version != handoff.Version || snapshot.Revision != handoff.Revision ||
			len(snapshot.Generations) != 1 || snapshot.Generations[name] != (trust.HandoffRecord{State: "staged"}) {
			t.Fatal("staged handoff snapshot changed")
		}
		// The struct-tag unmarshal drops the staging anchor (json:"-");
		// compare it on the raw bytes so the flip keeps the same
		// staging_anchor as the original record.
		var stagedFields map[string]json.RawMessage
		var stagedRows map[string]map[string]json.RawMessage
		if json.Unmarshal(stagedRaw, &stagedFields) != nil ||
			json.Unmarshal(stagedFields["generations"], &stagedRows) != nil ||
			!bytes.Equal(stagedRows[name]["staging_anchor"], anchor) {
			t.Fatal("staged handoff staging anchor changed")
		}
	}

	checkLiveCut("before projection")
	checkHandoff(original)
	halfmadeC2WriteHandoff(t, handoffPath, handoffInfo, staged)
	checkStaged()
	checkLiveCut("before busy removal")

	request := RemoveRequest{Root: req.Root, InstallationID: id}
	if _, err := Remove(ctx, request); err != RemoveBusy {
		t.Fatal("removal without selection did not return RemoveBusy")
	}
	checkLiveCut("after busy removal")
	checkStaged()
	halfmadeC2WriteHandoff(t, handoffPath, handoffInfo, original)
	if selected, reason := trust.ReadActivatedGeneration(ctx, req.Root); reason != nil || selected != name {
		t.Fatal("restored handoff did not select the original generation")
	}
	checkHandoff(original)
	checkLiveCut("before restored removal")

	if _, err := Remove(ctx, request); err != nil {
		t.Fatal("removal with restored selection failed")
	}
	if _, err := os.Lstat(req.Root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("root remained after restored removal")
	}
	if halfmadeProcessIdentity(t, record.PID) == record.StartTime {
		t.Fatal("original PostgreSQL remained after restored removal")
	}
	checkSibling()

	// Reclaim only the known parent files after proving the root and original process are gone.
	if os.Remove(input) != nil || os.Remove(marker) != nil || os.Remove(dir) != nil {
		t.Error("could not reclaim the completed fixture parent")
	}
}

func halfmadeC2Path(t *testing.T, path string, mode os.FileMode) os.FileInfo {
	t.Helper()
	info, err := os.Lstat(path)
	physical, pathErr := filepath.EvalSymlinks(path)
	if err != nil || pathErr != nil || physical != path || info.Mode() != mode {
		t.Fatal("fixture path lost private physical custody")
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || owner.Uid != uint32(os.Geteuid()) || mode.IsRegular() && owner.Nlink != 1 {
		t.Fatal("fixture path ownership changed")
	}
	return info
}

func halfmadeC2WriteHandoff(t *testing.T, path string, original os.FileInfo, data []byte) {
	t.Helper()
	// Open without creating or truncating, and verify the opened inode before writing.
	f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal("could not open the existing private handoff for writing")
	}
	defer func() {
		if f.Close() != nil {
			t.Fatal("could not close the written handoff")
		}
	}()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(original, actual) || actual.Mode() != original.Mode() {
		t.Fatal("opened handoff was not the verified private file")
	}
	if f.Truncate(0) != nil {
		t.Fatal("could not truncate the verified handoff")
	}
	if n, err := f.Write(data); err != nil || n != len(data) {
		t.Fatal("could not write the complete handoff")
	}
}
