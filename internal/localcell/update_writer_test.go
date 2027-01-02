package localcell

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestOrdinaryWriterAdvice(t *testing.T) {
	for _, row := range []struct {
		name, journal, fence                        string
		holdRefuses, preCancel, holdCancels, noHold bool
		want                                        MaintenanceAdvice
	}{
		{name: "clear", want: MaintenanceClear},
		{name: "fence_before_line", fence: "invalid fence", journal: "invalid journal\n", want: MaintenanceActive},
		{name: "hold_before_fence", holdRefuses: true, fence: "invalid fence", want: MaintenanceUnreadable},
		{name: "hold_required", noHold: true, want: MaintenanceUnreadable},
		{name: "already_cancelled", preCancel: true, want: MaintenanceCancelled},
		{name: "cancelled_in_hold", holdCancels: true, holdRefuses: true, want: MaintenanceCancelled},
		{name: "line_open", journal: journalUpdateTestOpen(journalUpdateTestID), want: MaintenanceActive},
		{name: "line_unreadable", journal: "invalid journal\n", want: MaintenanceUnreadable},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, _ := unitCell(t)
			if row.journal != "" {
				if err := testWriteFile(c.path("journal", "operations.jsonl"), []byte(row.journal), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if row.fence != "" {
				if err := testWriteFile(c.path("journal", "maintenance.json"), []byte(row.fence), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if row.preCancel {
				cancel()
			}
			called := false
			hold := func(got context.Context, root string) error {
				called = true
				if got != ctx || root != c.cfg.Root {
					t.Fatal("the hold did not receive the writer's context and root")
				}
				if row.holdCancels {
					cancel()
				}
				if row.holdRefuses {
					return errors.New("hold lost")
				}
				return nil
			}
			if row.noHold {
				hold = nil
			}
			if got := c.OrdinaryWriterAdvice(ctx, hold); got != row.want {
				t.Fatalf("writer admission = %q, want %q", got, row.want)
			}
			if called != (!row.preCancel && !row.noHold) {
				t.Fatalf("hold called = %t", called)
			}
		})
	}
}

// TestUpdateLineAllows covers every state of the journal's last operation. Only
// an update that has begun and has not ended refuses by name.
func TestUpdateLineAllows(t *testing.T) {
	open := journalUpdateTestOpen(journalUpdateTestID)
	start := journalUpdateTestLine("start", "operation", "started", "")
	for _, tc := range []struct {
		name, journal string
		absent        bool
		want          error
		unreadable    bool
		sync          bool
	}{
		{name: "journal_absent", absent: true},
		{name: "journal_empty"},
		{name: "closed_start", journal: start + journalUpdateTestLine("start", "operation", "done", "")},
		{name: "open_start", journal: start},
		{name: "closed_update", journal: journalUpdateTestClosed(), sync: true},
		{name: "ordinary_after_close", journal: journalUpdateTestClosed() + start + journalUpdateTestLine("start", "operation", "done", "")},
		{name: "open_update", journal: open, want: ErrUpdateOpen},
		{name: "open_update_with_progress", journal: open + journalUpdateTestStep(journalUpdateTestSteps[0], "started"), want: ErrUpdateOpen},
		{name: "open_update_torn_progress", journal: open + `{"operation":"update","step":`, want: ErrUpdateOpen},
		{name: "torn_opener", journal: strings.TrimSuffix(open, "\n")},
		{name: "torn_opener_after_update", journal: journalUpdateTestClosed() + strings.TrimSuffix(open, "\n"), sync: true},
		{name: "second_update_open", journal: journalUpdateTestClosed() + journalUpdateTestOpen(journalUpdateTestID+"-2"), want: ErrUpdateOpen},
		{name: "duplicate_opener", journal: journalUpdateTestClosed() + open, unreadable: true},
		{name: "unpaired_progress", journal: open + journalUpdateTestStep("prepared", "done"), unreadable: true},
		{name: "invalid_closing_count", journal: journalUpdateTestPrefix(17) + journalUpdateTestStep("operation", "done"), unreadable: true},
		{name: "damaged", journal: "not a record\n", unreadable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := unitCell(t)
			path := c.path("journal", "operations.jsonl")
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if !tc.absent {
				if err := testWriteFile(path, []byte(tc.journal), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			original := syncFile
			t.Cleanup(func() { syncFile = original })
			syncs := 0
			syncFile = func(f *os.File) error {
				syncs++
				opened, openedErr := f.Stat()
				named, namedErr := os.Lstat(path)
				if openedErr != nil || namedErr != nil || !os.SameFile(opened, named) {
					t.Fatal("guard synced a different file")
				}
				return original(f)
			}
			err := c.updateLineAllows(t.Context())
			switch {
			case tc.unreadable && (err == nil || errors.Is(err, ErrUpdateOpen)):
				t.Fatalf("a damaged journal answered %v", err)
			case !tc.unreadable && err != tc.want:
				t.Fatalf("answer = %v, want %v", err, tc.want)
			}
			if syncs > 1 || (syncs == 1) != tc.sync {
				t.Fatalf("guard synced the journal %d times, want sync=%t", syncs, tc.sync)
			}
			if tc.absent {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("the look made a journal")
				}
				return
			}
			if after, err := os.ReadFile(path); err != nil || string(after) != tc.journal {
				t.Fatal("the look changed the journal")
			}
		})
	}
	t.Run("cancelled", func(t *testing.T) {
		c, _ := unitCell(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := c.updateLineAllows(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("a cancelled look answered %v", err)
		}
	})
}

func seedServiceStartUpdate(t *testing.T, c *Cell, state string) error {
	t.Helper()
	line := journalUpdateTestOpen(journalUpdateTestID)
	switch state {
	case "open", "both":
		if err := testWriteFile(c.path("journal", "operations.jsonl"), []byte(line), 0o600); err != nil {
			t.Fatal("cannot plant open update")
		}
		if state == "both" {
			updateTestFence(t, c)
			return errMaintenanceFenceActive
		}
		return ErrUpdateOpen
	case "fence":
		updateTestFence(t, c)
		return errMaintenanceFenceActive
	case "torn":
		if err := testWriteFile(c.path("journal", "operations.jsonl"), []byte(strings.TrimSuffix(line, "\n")), 0o600); err != nil {
			t.Fatal("cannot plant torn opener")
		}
		return nil
	default:
		t.Fatalf("invalid update fixture %q", state)
		return nil
	}
}

func TestServiceRegistrationAdmissionReadsOnly(t *testing.T) {
	for _, state := range []string{"open", "fence", "both", "torn"} {
		t.Run(state, func(t *testing.T) {
			c, _ := unitCell(t)
			want := seedServiceStartUpdate(t, c, state)
			lock, err := c.own(t.Context(), false)
			if err != nil {
				t.Fatal("cannot take registration owner lock")
			}
			defer func() { _ = lock.Close() }()
			before := serviceMaintenanceSnapshot(t, c)
			if got := c.AdmitServiceRegistration(t.Context()); got != want {
				t.Fatalf("registration admission returned %v, want %v", got, want)
			}
			serviceMaintenanceUnchanged(t, c, before)
		})
	}
}

func TestUpdateLineAllowsSettlesClosure(t *testing.T) {
	for _, row := range []struct {
		name, input string
		sync        func(*testing.T, *os.File)
	}{
		{
			name:  "changed_prefix",
			input: journalUpdateTestClosed(),
			sync: func(t *testing.T, f *os.File) {
				// Change an earlier timestamp without changing the length, parsed
				// operation, closing line or validity of any progress pair.
				offset := int64(strings.Index(journalUpdateTestOpen(journalUpdateTestID), ".123Z"))
				if _, err := f.WriteAt([]byte(".124Z"), offset); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:  "changed_suffix",
			input: journalUpdateTestClosed() + "{",
			sync: func(t *testing.T, f *os.File) {
				if _, err := f.WriteAt([]byte("["), int64(len(journalUpdateTestClosed()))); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:  "changed_padding",
			input: journalUpdateTestClosed() + "{\x00",
			sync: func(t *testing.T, f *os.File) {
				if _, err := f.WriteAt([]byte{0}, int64(len(journalUpdateTestClosed())+2)); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name:  "exchanged_file",
			input: journalUpdateTestClosed(),
			sync: func(t *testing.T, f *os.File) {
				path := f.Name()
				if err := os.Rename(path, path+".previous"); err != nil {
					t.Fatal(err)
				}
				if err := testWriteFile(path, []byte(journalUpdateTestClosed()), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{name: "sync_failure", input: journalUpdateTestClosed()},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, _ := unitCell(t)
			repairSeed(t, c, row.input)
			original := syncFile
			t.Cleanup(func() { syncFile = original })
			syncFile = func(f *os.File) error {
				if row.sync == nil {
					return errors.New("injected journal sync failure")
				}
				row.sync(t, f)
				return original(f)
			}
			if err := c.updateLineAllows(t.Context()); err == nil || err.Error() != "cannot settle local cell journal" {
				t.Fatalf("guard admitted an unsettled journal: %v", err)
			}
		})
	}
}

func TestUpdateJournalClosureRefusesOtherFileBeforeSync(t *testing.T) {
	c, _ := unitCell(t)
	repaired := journalUpdateTestClosed()
	repairSeed(t, c, repaired)
	path := c.path("journal", "operations.jsonl")
	seen, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Windows reads a file's identity at the first comparison. The product's
	// reading comes from an open handle and already has it.
	if !os.SameFile(seen, seen) {
		t.Fatal("cannot identify the first journal file")
	}
	if err := os.Rename(path, path+".previous"); err != nil {
		t.Fatal(err)
	}
	repairSeed(t, c, repaired)
	original := syncFile
	t.Cleanup(func() { syncFile = original })
	syncFile = func(*os.File) error {
		t.Fatal("guard synced a file other than the one it first read")
		return nil
	}
	if err := c.settleUpdateJournalClosure(t.Context(), seen, &journalUpdateEvidence{}); err == nil {
		t.Fatal("guard accepted a different file")
	}
}

func TestRemovalAllowsFencePrecedesLine(t *testing.T) {
	c, _ := unitCell(t)
	seedRemovalVersion(t, c)
	plantRemovalHoldBlocker(t, c, "update")
	plantRemovalHoldBlocker(t, c, "fence")
	err := c.RemovalAllows(t.Context())
	if !errors.Is(err, ErrRemovalBlocked) || !errors.Is(err, errMaintenanceFenceActive) || errors.Is(err, ErrUpdateOpen) {
		t.Fatalf("both blockers answered %v", err)
	}
}

func TestRemovalAllowsSettlesClosure(t *testing.T) {
	for _, row := range []struct {
		name, journal string
	}{
		{"finished", journalUpdateTestClosed()},
		{"aborted", journalUpdateTestPrefix(16) + journalUpdateTestStep("operation", "done")},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, cut := range []struct {
				name string
				fail bool
			}{{"settled", false}, {"sync_failed", true}} {
				t.Run(cut.name, func(t *testing.T) {
					c, _ := unitCell(t)
					seedRemovalVersion(t, c)
					repairSeed(t, c, row.journal)
					original := syncFile
					t.Cleanup(func() { syncFile = original })
					syncs := 0
					syncFile = func(file *os.File) error {
						if file.Name() != c.path("journal", "operations.jsonl") {
							t.Fatal("removal synced a file other than the operation journal")
						}
						syncs++
						if cut.fail {
							return errors.New("injected journal sync failure")
						}
						return original(file)
					}
					err := c.RemovalAllows(t.Context())
					if syncs != 1 {
						t.Fatalf("removal synced the closing line %d times, want once", syncs)
					}
					if cut.fail && (err == nil || err.Error() != "cannot settle local cell journal") || !cut.fail && err != nil {
						t.Fatalf("removal answered %v with sync failure %t", err, cut.fail)
					}
				})
			}
		})
	}
}

func TestRemovalAllowsDamagedEvidenceOnMarkedRoot(t *testing.T) {
	for _, damaged := range []string{"manifest.json", "journal/operations.jsonl", "journal/maintenance.json"} {
		t.Run(damaged, func(t *testing.T) {
			c, _ := unitCell(t)
			plantRemovalHoldBlocker(t, c, "fence")
			if err := testWriteFile(c.path(damaged), []byte("invalid record\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := c.RemovalAllows(t.Context()); !errors.Is(err, ErrRemovalBlocked) || !errors.Is(err, errMaintenanceFenceActive) {
				t.Fatalf("damaged evidence admitted removal or changed the fence refusal: %v", err)
			}
		})
	}
}

func TestRemovalHoldsCheckBeforeEffects(t *testing.T) {
	for _, boundary := range []string{"before_boot_reconciliation", "before_interrupted_install_stop"} {
		t.Run(boundary, func(t *testing.T) {
			for _, blocker := range []string{"update", "fence", "none"} {
				t.Run(blocker, func(t *testing.T) {
					c, _ := unitCell(t)
					seedRemovalVersion(t, c)
					lock, err := acquireLock(t.Context(), c.cfg.Root, true)
					if err != nil || lock.Close() != nil {
						t.Fatal("cannot prepare removal locks")
					}
					path, run := prepareRemovalHold(t, c, boundary)
					original, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					calls := 0
					c.cfg.Failpoint = func(operation, step string) error {
						if operation != "remove" || step != boundary {
							return nil
						}
						calls++
						contended, lockErr := acquireLock(t.Context(), c.cfg.Root, false)
						_ = contended.Close()
						if !errors.Is(lockErr, ErrLocked) {
							t.Fatal("the injected blocker must follow operation ownership")
						}
						plantRemovalHoldBlocker(t, c, blocker)
						return nil
					}
					err = run()
					if calls != 1 {
						t.Fatalf("admission boundary reached %d times", calls)
					}
					after, readErr := os.ReadFile(path)
					if blocker == "none" {
						if err != nil || !errors.Is(readErr, os.ErrNotExist) {
							t.Fatalf("unblocked effect = %v, file read = %v", err, readErr)
						}
						return
					}
					if readErr != nil || string(after) != string(original) {
						t.Fatal("the process record changed after the removal blocker")
					}
					want := map[string]error{"fence": errMaintenanceFenceActive, "update": ErrUpdateOpen}[blocker]
					if !errors.Is(err, ErrRemovalBlocked) || !errors.Is(err, want) {
						t.Fatalf("removal blocker answered %v, want %v", err, want)
					}
				})
			}
		})
	}
}

func seedRemovalVersion(t *testing.T, c *Cell) {
	t.Helper()
	if err := privateDir(c.path("pg"), true); err != nil {
		t.Fatal(err)
	}
	if err := testWriteFile(c.path("pg", "PG_VERSION"), []byte("16\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func prepareRemovalHold(t *testing.T, c *Cell, boundary string) (string, func() error) {
	t.Helper()
	if boundary == "before_boot_reconciliation" {
		path := c.path("run", "server.json")
		record := ProcessRecord{PID: os.Getpid(), StartTime: "linux:previous:1", BootID: "linux:previous", Root: c.cfg.Root, Component: "server"}
		if err := writeAtomic(path, record, nil); err != nil {
			t.Fatal(err)
		}
		return path, func() error {
			return c.ReconcileRemovalBoot(t.Context(), Inspection{earlierBoot: "linux:previous"})
		}
	}
	path := c.path("pg", "postmaster.pid")
	if err := privateDir(c.path("pg"), true); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		path:                                  "12\n",
		c.path(".witself-installation.json"):  "{}",
		c.path("journal", "operations.jsonl"): journalUpdateTestLine("install", "operation", "started", ""),
	} {
		if err := testWriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path, func() error { return c.StopInterruptedInstall(t.Context()) }
}

func plantRemovalHoldBlocker(t *testing.T, c *Cell, blocker string) {
	t.Helper()
	switch blocker {
	case "update":
		if err := testWriteFile(c.path("journal", "operations.jsonl"), []byte(journalUpdateTestOpen(journalUpdateTestID)), 0o600); err != nil {
			t.Fatal(err)
		}
	case "fence":
		updateTestFence(t, c)
	}
}
