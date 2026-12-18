package localcell_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
)

const lifecycleUpdateID = "update_fixture"

func lifecycleUpdateLine(step, state string) []byte {
	extra := ""
	if step == "operation" && state == "started" {
		extra = fmt.Sprintf(",\"update_id\":%q", lifecycleUpdateID)
	}
	return fmt.Appendf(nil, "{\"operation\":\"update\",\"step\":%q,\"state\":%q,\"at\":\"2026-01-02T03:04:05Z\"%s}\n", step, state, extra)
}

func lifecycleUpdateCell(t, rootOwner *testing.T, binaries localcell.Binaries) (*localcell.Cell, localcell.Config, *lifecycleProcessWitness) {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	var root string
	if runtime.GOOS == "windows" {
		// Use the simulator's short private root under the parent's temporary directory.
		parent := rootOwner.TempDir()
		t.Setenv("TMP", parent)
		t.Setenv("TEMP", parent)
		root = shortLifecycleRoot(t)
	} else {
		root = t.TempDir()
		if os.Chmod(root, 0o700) != nil {
			t.Fatal("cannot make lifecycle root private")
		}
	}
	config := localcell.Config{Root: root, Binaries: binaries, Timeout: 30 * time.Second}
	cell, err := localcell.New(config)
	if err != nil {
		t.Fatal("cannot construct fixture owner")
	}
	witness := newLifecycleProcessWitness(t, root)
	t.Cleanup(func() {
		witness.capture(t)
		defer witness.assertStopped(t)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), config.Timeout)
		defer cancel()
		inspection, err := cell.Inspect(ctx)
		if err != nil || inspection.Manifest == nil {
			t.Error("cannot inspect the installed fixture in cleanup")
		}
		if inspection.Interrupted != nil && inspection.Interrupted.Operation != "update" {
			if err := cell.Repair(ctx); err != nil {
				t.Error("cannot repair an ordinary interruption in cleanup")
			}
		}
		if err := cell.Stop(ctx); err != nil {
			t.Error("cannot drain fixture-owned children in cleanup")
		}
	})
	if err := cell.Install(t.Context(), localcell.InstallOptions{}); err != nil {
		t.Fatalf("synthetic install failed: %v", err)
	}
	if lifecycleWriteFile(filepath.Join(root, "fixture-events"), nil) != nil {
		t.Fatal("cannot reset fixture lifecycle events")
	}
	if err := cell.Start(t.Context()); err != nil {
		t.Fatalf("synthetic start failed: %v", err)
	}
	witness.capture(t)
	assertReady(t, cell)
	return cell, config, witness
}

func lifecycleUpdateAppend(t *testing.T, root string, lines []byte) []byte {
	t.Helper()
	journal := admissionRead(t, root, "journal", "operations.jsonl")
	journal = append(journal, lines...)
	if lifecycleWriteFile(filepath.Join(root, "journal", "operations.jsonl"), journal) != nil {
		t.Fatal("cannot seed lifecycle journal evidence")
	}
	return journal
}

func lifecycleUpdateFence(t *testing.T, root, id string) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"generation": 1, "operation_id": id, "since": "2026-01-02T03:04:05Z"})
	if err != nil || lifecycleWriteFile(filepath.Join(root, "journal", "maintenance.json"), data) != nil {
		t.Fatal("cannot seed lifecycle maintenance fence")
	}
}

func lifecycleUpdateAssertEvidence(t *testing.T, root string, journal, manifest []byte) {
	t.Helper()
	if !bytes.Equal(admissionRead(t, root, "journal", "operations.jsonl"), journal) ||
		!bytes.Equal(admissionRead(t, root, "manifest.json"), manifest) {
		t.Fatal("protective stop changed the journal or manifest bytes")
	}
}

func TestJournalUpdateLifecycle(t *testing.T) {
	rootOwner := t
	binaries := buildLifecycleFixture(t)
	for _, row := range []struct {
		name, fence string
		open, torn  bool
		closed      bool
	}{
		{name: "open", open: true},
		{name: "open_torn", open: true, torn: true},
		{name: "open_fenced", open: true, fence: lifecycleUpdateID},
		{name: "open_distinct_fence", open: true, fence: "another_fixture"},
		{name: "closed", closed: true},
		{name: "closed_fenced", closed: true, fence: lifecycleUpdateID},
		{name: "fence_only", fence: lifecycleUpdateID},
		{name: "ordinary_clean"},
	} {
		t.Run(row.name, func(t *testing.T) {
			cell, config, witness := lifecycleUpdateCell(t, rootOwner, binaries)
			var suffix []byte
			if row.open || row.closed {
				suffix = append(lifecycleUpdateLine("operation", "started"), lifecycleUpdateLine("prepared", "done")...)
			}
			if row.closed {
				suffix = append(suffix, lifecycleUpdateLine("operation", "done")...)
			}
			if row.torn {
				suffix = append(suffix, `{"operation":"update","step":`...)
			}
			journal := lifecycleUpdateAppend(t, config.Root, suffix)
			manifest := admissionRead(t, config.Root, "manifest.json")
			if row.fence != "" {
				lifecycleUpdateFence(t, config.Root, row.fence)
			}
			if row.open || row.fence != "" {
				if err := cell.Start(t.Context()); err == nil || err.Error() != "local_maintenance_fence_active" {
					t.Fatal("startup did not return its exact maintenance refusal")
				}
				lifecycleUpdateAssertEvidence(t, config.Root, journal, manifest)
			}
			if err := cell.Stop(t.Context()); err != nil {
				t.Fatalf("fixture drain failed: %v", err)
			}
			assertStopped(t, cell)
			assertFixtureEvents(t, config.Root, "postgres-start\nserver-start\nworker-start\nworker-stop\nserver-stop\npostgres-stop\n")
			inspection, err := cell.Inspect(t.Context())
			if err != nil || inspection.Manifest == nil {
				t.Fatal("cannot inspect stopped fixture")
			}
			if row.open {
				lifecycleUpdateAssertEvidence(t, config.Root, journal, manifest)
				want := localcell.Interruption{Operation: "update", Step: "prepared"}
				if inspection.Manifest.LastOperation != "start" || inspection.Interrupted == nil ||
					*inspection.Interrupted != want || inspection.JournalTailIncomplete != row.torn {
					t.Fatal("inspection did not preserve prior completion and pending update step")
				}
				status, err := cell.Status(t.Context())
				if err != nil {
					t.Fatal("status refused the protective stop state")
				}
				if status.Manifest == nil || status.Manifest.LastOperation != "start" ||
					status.Interrupted == nil || *status.Interrupted != want ||
					status.JournalTailIncomplete != row.torn {
					t.Fatal("status did not preserve prior completion and pending update step")
				}
				if status.ServerReady || status.WorkerReady {
					t.Fatal("status reported readiness after protective stop")
				}
				data, err := json.Marshal([]any{inspection, status})
				if err != nil || bytes.Contains(data, []byte(lifecycleUpdateID)) || bytes.Contains(data, []byte("another_fixture")) {
					t.Fatal("inspection or status exposed a private operation identity")
				}
				if err := cell.Stop(t.Context()); err != nil {
					t.Fatal("repeat protective stop refused the stopped prefix")
				}
				lifecycleUpdateAssertEvidence(t, config.Root, journal, manifest)
				assertFixtureEvents(t, config.Root, "postgres-start\nserver-start\nworker-start\nworker-stop\nserver-stop\npostgres-stop\n")
			} else {
				after := admissionRead(t, config.Root, "journal", "operations.jsonl")
				if inspection.Interrupted != nil || inspection.Manifest.LastOperation != "stop" ||
					!bytes.HasPrefix(after, journal) || !bytes.Contains(after[len(journal):], []byte(`"operation":"stop"`)) {
					t.Fatal("ordinary stop did not append to the existing closed history")
				}
				if row.fence == "" {
					if err := cell.Start(t.Context()); err != nil {
						t.Fatal("closed history imposed a startup hold")
					}
					witness.capture(t)
					assertReady(t, cell)
				}
			}
		})
	}
	t.Run("ordinary_pending_refuses", func(t *testing.T) {
		cell, config, _ := lifecycleUpdateCell(t, rootOwner, binaries)
		journal := lifecycleUpdateAppend(t, config.Root, []byte("{\"operation\":\"stop\",\"step\":\"operation\",\"state\":\"started\",\"at\":\"2026-01-02T03:04:05Z\"}\n"))
		manifest := admissionRead(t, config.Root, "manifest.json")
		if err := cell.Stop(t.Context()); err == nil || err.Error() != "local cell operation interrupted; run repair first" {
			t.Fatal("ordinary pending operation admitted a protective stop")
		}
		lifecycleUpdateAssertEvidence(t, config.Root, journal, manifest)
		assertReady(t, cell)
	})
}

func TestJournalUpdateDrainRetry(t *testing.T) {
	rootOwner := t
	for _, reconstruct := range []bool{false, true} {
		t.Run(fmt.Sprintf("reconstruct=%t", reconstruct), func(t *testing.T) {
			binaries := buildLifecycleFixture(t)
			tool := filepath.Join(binaries.PostgresDir, lifecycleExecutableName("pg_ctl"))
			if runtime.GOOS == "windows" {
				// The running PostgreSQL simulator shares the fixture image through
				// hard links. Give the withheld tool its own file before launch.
				image, err := os.ReadFile(tool)
				if err != nil || os.Remove(tool) != nil || os.WriteFile(tool, image, 0o755) != nil {
					t.Fatal("cannot isolate synthetic stop executable")
				}
			}
			cell, config, _ := lifecycleUpdateCell(t, rootOwner, binaries)
			before, err := cell.Inspect(t.Context())
			if err != nil || !before.Processes["postgres"].Alive || !before.Processes["postgres"].Matches {
				t.Fatal("fixture PostgreSQL is not owned and running")
			}
			journal := lifecycleUpdateAppend(t, config.Root, lifecycleUpdateLine("operation", "started"))
			manifest := admissionRead(t, config.Root, "manifest.json")
			aside := tool + ".held"
			if os.Rename(tool, aside) != nil {
				t.Fatal("cannot withhold synthetic stop executable")
			}
			t.Cleanup(func() {
				if _, err := os.Stat(aside); err == nil && os.Rename(aside, tool) != nil {
					t.Error("cannot restore synthetic stop executable")
				}
			})
			if err := cell.Stop(t.Context()); err == nil {
				t.Fatal("failed drain reported success")
			} else if err.Error() != "PostgreSQL command could not start" {
				t.Fatal("withheld stop tool did not fail at the command boundary")
			}
			lifecycleUpdateAssertEvidence(t, config.Root, journal, manifest)
			partial, err := cell.Inspect(t.Context())
			if err != nil || partial.Processes["worker"].Alive || partial.Processes["server"].Alive ||
				partial.Processes["postgres"] != before.Processes["postgres"] {
				t.Fatal("partial drain lost its surviving PostgreSQL identity")
			}
			assertFixtureEvents(t, config.Root, "postgres-start\nserver-start\nworker-start\nworker-stop\nserver-stop\n")
			if os.Rename(aside, tool) != nil {
				t.Fatal("cannot restore synthetic stop executable for retry")
			}
			if reconstruct {
				cell, err = localcell.New(config)
				if err != nil {
					t.Fatal("cannot reconstruct local cell owner")
				}
			}
			for range 2 {
				if err := cell.Stop(t.Context()); err != nil {
					t.Fatal("protective retry did not drain its fresh owned survivor")
				}
				assertStopped(t, cell)
				lifecycleUpdateAssertEvidence(t, config.Root, journal, manifest)
			}
			assertFixtureEvents(t, config.Root, "postgres-start\nserver-start\nworker-start\nworker-stop\nserver-stop\npostgres-stop\n")
		})
	}
}
