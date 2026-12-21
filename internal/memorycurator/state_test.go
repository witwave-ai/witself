package memorycurator

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestFileStateStoreIsAtomicPrivateAndValueFree(t *testing.T) {
	root := filepath.Join(t.TempDir(), "curation", "agent-test")
	store := FileStateStore{Root: root}
	state := validLaunchState(PhasePlanning)
	state.PlanHash = strings.Repeat("c", 64)
	state.PlanRevision = 1
	state.PlanReceiptID = "mplan_receipt"
	state.Client.Runtime = "codex"
	state.Client.Model = "provider-model"

	if err := store.Save(state); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	path := filepath.Join(root, state.LaunchID+".json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	assertCuratorFileMode(t, info, 0o600)
	directoryInfo, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	assertCuratorFileMode(t, directoryInfo, os.ModeDir|0o700)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{`"materialized_inputs":`, `"transcript_entries":`, `"draft":`, `"memory_content":`, `"evidence_artifact":`, "WITSELF_TOKEN"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("state contains forbidden payload field %q: %s", forbidden, raw)
		}
	}
	loaded, err := store.Load(state.LaunchID)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if loaded.PlanHash != state.PlanHash || loaded.Phase != state.Phase || loaded.Client.Runtime != "codex" {
		t.Fatalf("Load() = %#v", loaded)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != state.LaunchID+".json" {
		t.Fatalf("unexpected state directory entries: %#v", entries)
	}

	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = store.Load(state.LaunchID)
	if runtime.GOOS == "windows" {
		// Chmod cannot grant group or other access through Windows mode bits.
		if err != nil {
			t.Fatalf("reload after chmod on Windows: %v", err)
		}
	} else if err == nil || !strings.Contains(err.Error(), "group or other") {
		t.Fatalf("Load() with broad permissions error = %v", err)
	}
}

func TestFileStateStoreRejectsPathTraversal(t *testing.T) {
	store := FileStateStore{Root: t.TempDir()}
	if _, err := store.Load("../escape"); err == nil {
		t.Fatal("Load() accepted path traversal")
	}
	state := validLaunchState(PhaseStarted)
	state.LaunchID = "../escape"
	if err := store.Save(state); err == nil {
		t.Fatal("Save() accepted path traversal")
	}
}

func TestFileStateStoreRejectsLinkedReceipt(t *testing.T) {
	store := FileStateStore{Root: t.TempDir()}
	state := validLaunchState(PhaseStarted)
	if err := store.Save(state); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.Root, state.LaunchID+".json")
	target := path + ".regular"
	if err := os.Rename(path, target); err != nil {
		t.Fatal(err)
	}
	curatorTestSymlink(t, target, path)
	if _, err := store.Load(state.LaunchID); err == nil {
		t.Fatal("Load accepted a linked receipt with a matching launch ID")
	}
}

func TestFileStateStoreRejectsMismatchedLaunchID(t *testing.T) {
	store := FileStateStore{Root: t.TempDir()}
	state := validLaunchState(PhaseStarted)
	if err := store.Save(state); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(store.Root, state.LaunchID+".json")
	if err := os.Rename(path, filepath.Join(store.Root, "different.json")); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Load("different"); err == nil || got.LaunchID != "" {
		t.Fatal("Load returned a valid receipt belonging to another launch")
	}
}
