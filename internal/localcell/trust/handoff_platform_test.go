//go:build linux || darwin || windows

package trust

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"
)

func allowRepublish(context.Context) error { return nil }

func TestHandoffPlatformBoundary(t *testing.T) {
	const generation = "stable-1-0000000000000001"

	t.Run("activate", func(t *testing.T) {
		if !validGenerationName(generation) {
			t.Fatal("activation fixture must use a valid generation name")
		}
		clock := Clock{Now: time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC), Trusted: true}
		root, checkUnchanged := handoffPlatformFixture(t)
		defer checkUnchanged()

		payload, receipt, err := Activate(context.Background(), root, generation, clock)
		if runtime.GOOS == "windows" {
			if err != ReasonStateIO || !reflect.DeepEqual(payload, ServicePayload{}) || !reflect.DeepEqual(receipt, ActivationReceipt{}) {
				t.Fatal("Windows Activate must return ReasonStateIO and zero payload and receipt")
			}
		} else if err != ReasonHandoffTransition {
			t.Fatal("Activate must return ReasonHandoffTransition for an absent generation")
		}
	})

	t.Run("inspect", func(t *testing.T) {
		root, checkUnchanged := handoffPlatformFixture(t)
		defer checkUnchanged()

		journal, err := InspectHandoff(context.Background(), root)
		if runtime.GOOS == "windows" {
			if err != ReasonStateIO || !reflect.DeepEqual(journal, HandoffJournal{}) {
				t.Fatal("Windows InspectHandoff must return ReasonStateIO and a zero journal")
			}
		} else if err != nil || journal.Version != 2 || journal.Revision != 0 || journal.Generations == nil || len(journal.Generations) != 0 {
			t.Fatal("InspectHandoff must return an empty version 2 journal at revision zero")
		}
	})

	t.Run("discard", func(t *testing.T) {
		root, checkUnchanged := handoffPlatformFixture(t)
		defer checkUnchanged()

		err := DiscardPendingActivation(context.Background(), root, generation, HandoffPredecessor{})
		if runtime.GOOS == "windows" {
			if err != ReasonStateIO {
				t.Fatal("Windows DiscardPendingActivation must return ReasonStateIO")
			}
		} else if err != ReasonNothingToDiscard {
			t.Fatal("DiscardPendingActivation must return ReasonNothingToDiscard for an empty journal")
		}
	})

	t.Run("republish", func(t *testing.T) {
		root, checkUnchanged := handoffPlatformFixture(t)
		defer checkUnchanged()

		// The ID is the one that createTestInstallation publishes.
		result, err := Republish(context.Background(), root, "lc_abcdefghijklmnop", allowRepublish)
		if result != (RepublishResult{}) {
			t.Fatal("Republish must return a zero result without an activated generation")
		}
		if runtime.GOOS == "windows" {
			if err != ReasonWrongPlatform {
				t.Fatal("Windows Republish must return ReasonWrongPlatform")
			}
		} else if err != ReasonHandoffTransition {
			t.Fatal("Republish must return ReasonHandoffTransition without an activated generation")
		}
	})

	t.Run("retire", func(t *testing.T) {
		if !validGenerationName(generation) {
			t.Fatal("retirement fixture must use a valid generation name")
		}
		root, checkUnchanged := handoffPlatformFixture(t)
		defer checkUnchanged()

		err := Retire(context.Background(), root, generation)
		if runtime.GOOS == "windows" {
			if err != ReasonStateIO {
				t.Fatal("Windows Retire must return ReasonStateIO")
			}
		} else if err != ReasonHandoffTransition {
			t.Fatal("Retire must return ReasonHandoffTransition for an absent generation")
		}
	})
}

func handoffPlatformFixture(t *testing.T) (string, func()) {
	t.Helper()
	root, err := filepath.Abs(t.TempDir())
	if err != nil {
		t.Fatal("resolve absolute handoff fixture root")
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil || !filepath.IsAbs(root) {
		t.Fatal("resolve physical handoff fixture root")
	}
	rootBefore := handoffPlatformDirectory(t, root)
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatal("handoff fixture root must be empty before payload creation")
	}

	payload := filepath.Join(root, "payload")
	makeHandoffPlatformPayload(t, root, payload)
	initial := hostStartFixtureSnapshot(t, root)
	snapshot := func() (os.FileInfo, os.FileInfo) {
		t.Helper()
		rootInfo := handoffPlatformDirectory(t, root)
		assertHostStartFixtureUnchanged(t, initial, hostStartFixtureSnapshot(t, root))
		payloadInfo := handoffPlatformDirectory(t, payload)
		if runtime.GOOS == "windows" && (len(initial) != 2 || initial["payload"].info == nil) {
			t.Fatal("unexpected Windows handoff fixture entries")
		}
		return rootInfo, payloadInfo
	}
	rootInfo, payloadBefore := snapshot()
	if !os.SameFile(rootBefore, rootInfo) {
		t.Fatal("payload setup changed the handoff fixture root identity")
	}

	return root, func() {
		t.Helper()
		rootAfter, payloadAfter := snapshot()
		if !os.SameFile(rootBefore, rootAfter) || !os.SameFile(payloadBefore, payloadAfter) {
			t.Fatal("handoff entry changed the root or payload directory identity")
		}
	}
}

func handoffPlatformDirectory(t *testing.T, dir string) os.FileInfo {
	t.Helper()
	pathInfo, err := os.Lstat(dir)
	if err != nil || !pathInfo.IsDir() || pathInfo.Mode()&os.ModeSymlink != 0 {
		t.Fatal("handoff fixture path must be a real directory")
	}
	// On Windows, stat the open handle to capture the directory identity now.
	handle, err := os.Open(dir)
	if err != nil {
		t.Fatal("open handoff fixture directory")
	}
	info, statErr := handle.Stat()
	closeErr := handle.Close()
	if statErr != nil || closeErr != nil || !info.IsDir() || !os.SameFile(pathInfo, info) {
		t.Fatal("capture handoff fixture directory identity")
	}
	return info
}
