package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func TestHalfmadeC3StoppedWithoutSelection(t *testing.T) {
	pg := os.Getenv("WITSELF_LOCALCELL_PGBIN")
	if pg == "" {
		_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: no PostgreSQL binaries\n", t.Name())
		t.Skip("no PostgreSQL binaries")
	}
	req, _ := fixture(t, pg)
	binary := instrumentedBinary(t)

	// Keep this short root out of the builder's unconditional TempDir cleanup.
	dir, err := os.MkdirTemp("/tmp", "wlc-c3-")
	if err != nil {
		t.Fatal("fixture root: creation failed")
	}
	var reclaim bool
	var stopForCleanup func()
	t.Cleanup(func() {
		if stopForCleanup != nil {
			stopForCleanup()
		}
		if reclaim && os.RemoveAll(dir) != nil {
			t.Error("fixture cleanup: reclamation failed")
		}
	})
	info, err := os.Lstat(dir)
	physical, pathErr := filepath.EvalSymlinks(dir)
	if err != nil || pathErr != nil || physical != dir || info.Mode() != os.ModeDir|0700 ||
		info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		t.Fatal("fixture root: private physical directory unverified")
	}
	req.Root = filepath.Join(dir, "cell")
	if len(req.Root) > MaxRootBytes {
		t.Fatal("fixture root: length limit")
	}
	marker := filepath.Join(dir, "sibling")
	markerBytes := []byte("C3 sibling marker")
	fixtureWrite(t, marker, markerBytes)
	markerInfo, err := os.Lstat(marker)
	if err != nil {
		t.Fatal("fixture sibling: unavailable")
	}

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
	before := halfmadeOpenInstall(ctx, t, cell, req.Root, id, "before stop")
	pgState := before.Processes["postgres"]
	record := halfmadeLivePostgres(t, req.Root, pgState)

	stop := func(ctx context.Context) {
		state := halfmadeOpenInstall(ctx, t, cell, req.Root, id, "stop admission")
		if halfmadeLivePostgres(t, req.Root, state.Processes["postgres"]) != record {
			t.Fatal("stop admission: original PostgreSQL identity changed")
		}
		if cell.StopInterruptedInstall(ctx) != nil {
			t.Fatal("clean stop: refused")
		}
		halfmadeStopped(ctx, t, cell, req.Root, record, "after stop")
	}
	stopForCleanup = func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), cfg.Timeout)
		defer cancel()
		if halfmadeProcessIdentity(t, record.PID) == record.StartTime {
			stop(cleanupCtx)
		}
	}

	journal := filepath.Join(req.Root, "journal", "operations.jsonl")
	journalBefore := halfmadeDoneJournal(t, journal)
	manifestPath := filepath.Join(req.Root, "manifest.json")
	manifestBefore := fixtureBytes(t, manifestPath)
	installationPath := filepath.Join(req.Root, ".witself-installation.json")
	installationBefore := fixtureBytes(t, installationPath)

	// The stop must leave the installation open at the same durable cut.
	stopForCleanup = nil
	stop(ctx)
	recheck := func(phase string) {
		state := halfmadeOpenInstall(ctx, t, cell, req.Root, id, phase)
		if *state.Interrupted != *before.Interrupted || halfmadeInstallation(t, req.Root) != id ||
			!bytes.Equal(halfmadeDoneJournal(t, journal), journalBefore) ||
			!bytes.Equal(fixtureBytes(t, manifestPath), manifestBefore) ||
			!bytes.Equal(fixtureBytes(t, installationPath), installationBefore) {
			t.Fatalf("%s: open installation evidence changed", phase)
		}
	}
	recheck("after stop")

	// Synthetically remove selection evidence. The installer cut supplied the
	// interrupted installation, not this staged-only handoff state.
	handoffPath := filepath.Join(req.Root, "payload", "handoff.json")
	handoffInfo, err := os.Lstat(handoffPath)
	if err != nil || handoffInfo.Mode() != 0600 {
		t.Fatal("original handoff: private record unverified")
	}
	var handoff trust.HandoffJournal
	originalRaw := fixtureBytes(t, handoffPath)
	if json.Unmarshal(originalRaw, &handoff) != nil || handoff.Version != 2 ||
		len(handoff.Generations) != 1 || handoff.Generations[name].State != "activated" ||
		handoff.Generations[name].Receipt == nil {
		t.Fatal("original handoff: single activated record unverified")
	}
	// SWAP1: the journal on disk is version 2 bytes. Build a staged flip as
	// an anonymous map with all six wire members present so the row is
	// loadable, keeping the row's own staging_anchor from the original row
	// so the staging anchor is unchanged across the flip.
	var originalFields map[string]json.RawMessage
	var originalRows map[string]map[string]json.RawMessage
	if json.Unmarshal(originalRaw, &originalFields) != nil ||
		json.Unmarshal(originalFields["generations"], &originalRows) != nil {
		t.Fatal("original handoff: raw generation parse failed")
	}
	anchor := originalRows[name]["staging_anchor"]
	if len(anchor) == 0 {
		t.Fatal("original handoff: missing staging anchor")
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
		t.Fatal("staged handoff: encoding failed")
	}
	fixtureWrite(t, handoffPath, staged)

	selected, reason := trust.ReadActivatedGeneration(ctx, req.Root)
	if selected != "" || reason != trust.ReasonHandoffTransition {
		t.Fatal("staged handoff: no-selection reason unverified")
	}
	// Read the persisted record directly. InspectHandoff can reconcile a transition.
	stagedInfo, err := os.Lstat(handoffPath)
	var snapshot trust.HandoffJournal
	stagedRaw := fixtureBytes(t, handoffPath)
	if err != nil || !os.SameFile(handoffInfo, stagedInfo) || stagedInfo.Mode() != handoffInfo.Mode() ||
		json.Unmarshal(stagedRaw, &snapshot) != nil ||
		snapshot.Version != handoff.Version || snapshot.Revision != handoff.Revision ||
		len(snapshot.Generations) != 1 || snapshot.Generations[name] != (trust.HandoffRecord{State: "staged"}) {
		t.Fatal("staged handoff: independent snapshot mismatch")
	}
	// The struct-tag unmarshal drops the staging anchor (json:"-"); compare
	// it on the raw bytes so the flip keeps the same staging_anchor as the
	// original record.
	var stagedFields map[string]json.RawMessage
	var stagedRows map[string]map[string]json.RawMessage
	if json.Unmarshal(stagedRaw, &stagedFields) != nil ||
		json.Unmarshal(stagedFields["generations"], &stagedRows) != nil ||
		!bytes.Equal(stagedRows[name]["staging_anchor"], anchor) {
		t.Fatal("staged handoff: staging anchor changed")
	}
	if trust.RecheckGeneration(req.Root, generation) != nil {
		t.Fatal("staged handoff: original generation changed")
	}
	recheck("before removal")
	halfmadeStopped(ctx, t, cell, req.Root, record, "before removal")

	_, err = Remove(ctx, RemoveRequest{Root: req.Root, InstallationID: id})
	switch err {
	case nil:
	case RemoveUnsupported, RemoveRequestInvalid, RemoveNotInstalled, RemoveOtherInstallation,
		RemoveForeignContent, RemoveUnreadable, RemoveUnfinished, RemoveManagerUnavailable,
		RemoveBindingUnreadable, RemoveServiceConflict, RemoveBusy, RemoveCancelled, RemoveFailed:
		t.Fatalf("remove: %s", err.(RemoveReason))
	default:
		t.Fatal("remove: unclassified refusal")
	}
	if _, err := os.Lstat(req.Root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("after removal: root absence unverified")
	}
	if halfmadeProcessIdentity(t, record.PID) == record.StartTime {
		t.Fatal("after removal: original PostgreSQL identity alive")
	}
	afterMarker, err := os.Lstat(marker)
	if err != nil || !os.SameFile(markerInfo, afterMarker) || afterMarker.Mode() != markerInfo.Mode() ||
		!bytes.Equal(fixtureBytes(t, marker), markerBytes) {
		t.Fatal("after removal: sibling marker changed")
	}
	reclaim = true
}

func halfmadeInstallation(t *testing.T, root string) string {
	t.Helper()
	record, err := trust.OpenRemoval(root)
	if err != nil {
		t.Fatal("installation record: unavailable")
	}
	id, checkErr := record.ID(), record.Check()
	if record.Close() != nil || checkErr != nil || id == "" {
		t.Fatal("installation record: custody unverified")
	}
	return id
}

func halfmadeOpenInstall(ctx context.Context, t *testing.T, cell *localcell.Cell, root, id, phase string) localcell.Inspection {
	t.Helper()
	for _, lock := range []string{".owner.lock", filepath.Join("run", "operation.lock")} {
		if info, err := os.Lstat(filepath.Join(root, lock)); err != nil || info.Mode() != 0600 {
			t.Fatalf("%s: existing lock unverified", phase)
		}
	}
	state, err := cell.Inspect(ctx)
	if err != nil || state.Locked || state.Manifest == nil || state.Manifest.InstallationID != id ||
		state.Manifest.Installed || !state.PGDataPresent || state.InstallState != "installation did not finish; the owner must remove it with its installation ID" ||
		state.Interrupted == nil || *state.Interrupted != (localcell.Interruption{Operation: "install", Step: "postgres"}) ||
		state.JournalTailIncomplete {
		t.Fatalf("%s: unlocked interrupted install unverified", phase)
	}
	descriptor, descriptorErr := removeHasDescriptor(root)
	registration, registrationErr := readRegistration(root, id)
	if descriptorErr != nil || descriptor || registrationErr != nil || registration != (unitPaths{}) ||
		state.Processes["server"] != (localcell.ProcessState{}) || state.Processes["worker"] != (localcell.ProcessState{}) {
		t.Fatalf("%s: service absence unverified", phase)
	}
	return state
}

func halfmadeDoneJournal(t *testing.T, path string) []byte {
	t.Helper()
	data := fixtureBytes(t, path)
	lines := bytes.Split(data, []byte{'\n'})
	var last struct{ Operation, Step, State string }
	if len(lines) < 2 || len(lines[len(lines)-1]) != 0 ||
		json.Unmarshal(lines[len(lines)-2], &last) != nil ||
		last.Operation != "install" || last.Step != "postgres" || last.State != "done" {
		t.Fatal("operation journal: complete PostgreSQL done entry unverified")
	}
	return data
}

func halfmadeLivePostgres(t *testing.T, root string, state localcell.ProcessState) localcell.ProcessRecord {
	t.Helper()
	var record localcell.ProcessRecord
	if !state.Alive || !state.Matches || state.PID <= 1 ||
		json.Unmarshal(fixtureBytes(t, filepath.Join(root, "run", "postgres.json")), &record) != nil ||
		record.LaunchPending || record.PID != state.PID || record.Root != root ||
		record.Component != "postgres" || record.StartTime == "" ||
		halfmadeProcessIdentity(t, record.PID) != record.StartTime {
		t.Fatal("PostgreSQL admission: exact live identity unverified")
	}
	return record
}

func halfmadeStopped(ctx context.Context, t *testing.T, cell *localcell.Cell, root string, record localcell.ProcessRecord, phase string) {
	t.Helper()
	if halfmadeProcessIdentity(t, record.PID) == record.StartTime {
		t.Fatalf("%s: original PostgreSQL identity alive", phase)
	}
	if _, err := os.Lstat(filepath.Join(root, "pg", "postmaster.pid")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s: PostgreSQL PID file still present or unverified", phase)
	}
	hold, err := cell.HoldForRemoval(ctx)
	if err != nil || hold.Close() != nil {
		t.Fatalf("%s: stopped custody unverified", phase)
	}
}

// Follow the Linux identity format used by the existing process fixture, with
// fixed diagnostics on failed observations.
func halfmadeProcessIdentity(t *testing.T, pid int) string {
	t.Helper()
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return ""
	}
	end := bytes.LastIndexByte(data, ')')
	if err != nil || end < 0 {
		t.Fatal("PostgreSQL identity: process observation unavailable")
	}
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) < 20 {
		t.Fatal("PostgreSQL identity: process observation incomplete")
	}
	if fields[0] == "Z" || fields[0] == "X" {
		return ""
	}
	ticks, tickErr := strconv.ParseUint(fields[19], 10, 64)
	boot, bootErr := os.ReadFile("/proc/sys/kernel/random/boot_id")
	bootID := strings.TrimSpace(string(boot))
	if tickErr != nil || ticks == 0 || bootErr != nil || bootID == "" {
		t.Fatal("PostgreSQL identity: birth identity unavailable")
	}
	return "linux:" + bootID + ":" + strconv.FormatUint(ticks, 10)
}
