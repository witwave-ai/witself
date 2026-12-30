package localcell

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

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
	}{
		{name: "journal_absent", absent: true},
		{name: "journal_empty"},
		{name: "closed_start", journal: start + journalUpdateTestLine("start", "operation", "done", "")},
		{name: "open_start", journal: start},
		{name: "closed_update", journal: journalUpdateTestClosed()},
		{name: "open_update", journal: open, want: ErrUpdateOpen},
		{name: "open_update_with_progress", journal: open + journalUpdateTestStep(journalUpdateTestSteps[0], "started"), want: ErrUpdateOpen},
		{name: "open_update_torn_progress", journal: open + `{"operation":"update","step":`, want: ErrUpdateOpen},
		{name: "torn_opener", journal: strings.TrimSuffix(open, "\n")},
		{name: "torn_opener_after_update", journal: journalUpdateTestClosed() + strings.TrimSuffix(open, "\n")},
		{name: "second_update_open", journal: journalUpdateTestClosed() + journalUpdateTestOpen(journalUpdateTestID+"-2"), want: ErrUpdateOpen},
		{name: "damaged", journal: "not a record\n", unreadable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := unitCell(t)
			path := c.path("journal", "operations.jsonl")
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if !tc.absent {
				if err := os.WriteFile(path, []byte(tc.journal), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err := c.updateLineAllows(t.Context())
			switch {
			case tc.unreadable && (err == nil || errors.Is(err, ErrUpdateOpen)):
				t.Fatalf("a damaged journal answered %v", err)
			case !tc.unreadable && err != tc.want:
				t.Fatalf("answer = %v, want %v", err, tc.want)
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
