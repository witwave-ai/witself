//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/testenv"
	"golang.org/x/sys/unix"
)

func TestFanoutRefusesInvalidAllocation(t *testing.T) {
	f := newFanoutFixture(t)
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := unix.Mkfifo(fifo, 0600); err != nil {
		t.Fatal("create allocation FIFO")
	}
	const (
		header       = "store-runner-allocation v1\n"
		valid        = header + "slot 1 fixture_secondary\n"
		twoWorkers   = "-allocation @ -workers 2"
		threeWorkers = "-workers 3 -allocation @"
		badCount     = "invalid worker count"
		badSlot1     = "worker 1 invalid database allocation"
		badSlot2     = "worker 2 invalid database allocation"
	)
	primaryDerived := testenv.PostgresDatabaseName("fixture_primary", storePackage)
	secondaryDerived := testenv.PostgresDatabaseName("fixture_secondary", storePackage)
	for _, tc := range []struct {
		name, args, allocation, override, reason string
	}{
		{"zero", "-workers 0", "", "", badCount},
		{"negative", "-workers -1", "", "", badCount},
		{"signed", "-workers +2", "", "", badCount},
		{"too-many-workers", "-workers 5 -allocation @", valid, "", badCount},
		{"non-decimal", "-workers 0x2", "", "", badCount},
		{"missing-count", "-workers", "", "", badCount},
		{"implicit-single", "-allocation @", valid, "", "allocation is only supported with more than one worker"},
		{"explicit-single", "-workers 1 -allocation @", valid, "", "allocation is only supported with more than one worker"},
		{"missing-allocation", "-workers 2", "", "", "allocation is required for several workers"},
		{"relative-path", "-workers 2 -allocation relative", valid, "", "allocation: path must be absolute"},
		{"missing-file", "-workers 2 -allocation missing", "", "", "allocation: cannot read file"},
		{"directory", "-workers 2 -allocation directory", "", "", "allocation: must be a regular file"},
		{"fifo", "-workers 2 -allocation fifo", "", "", "allocation: must be a regular file"},
		{"too-long", twoWorkers, strings.Repeat("x", 4097), "", "allocation: exceeds 4096 bytes"},
		{"length-boundary", twoWorkers, strings.Repeat("x", 4096), "", "allocation: invalid header"},
		{"nul", twoWorkers, valid + "\x00", "", "allocation: invalid bytes"},
		{"carriage-return", twoWorkers, strings.Replace(valid, "\n", "\r\n", 1), "", "allocation: invalid bytes"},
		{"header", twoWorkers, strings.Replace(valid, "v1", "v2", 1), "", "allocation: invalid header"},
		{"too-few-rows", twoWorkers, header, "", "allocation: wrong number of slot rows"},
		{"extra-row", twoWorkers, valid + "\n", "", "allocation: wrong number of slot rows"},
		{"wrong-index", twoWorkers, header + "slot 0 fixture_secondary\n", "", "allocation: invalid slot row"},
		{"duplicate-index", threeWorkers, valid + "slot 1 fixture_tertiary\n", "", "allocation: invalid slot row"},
		{"wrong-order", threeWorkers, header + "slot 2 fixture_tertiary\nslot 1 fixture_secondary\n", "", "allocation: invalid slot row"},
		{"not-exact-spacing", twoWorkers, header + "slot\t1 fixture_secondary\n", "", "allocation: invalid slot row"},
		{"empty-name", twoWorkers, header + "slot 1 \n", "", badSlot1},
		{"uppercase-name", twoWorkers, header + "slot 1 FixtureSecondary\n", "", badSlot1},
		{"too-long-name", twoWorkers, header + "slot 1 " + strings.Repeat("a", 64) + "\n", "", badSlot1},
		{"address", twoWorkers, header + "slot 1 postgresql://fixture.invalid/db\n", "", badSlot1},
		{"extra-field", twoWorkers, header + "slot 1 fixture_secondary anything\n", "", badSlot1},
		{"base-name", twoWorkers, header + "slot 1 fixture_primary\n", "", badSlot1},
		{"duplicate-name", threeWorkers, valid + "slot 2 fixture_secondary\n", "", badSlot2},
		{"base-derived-name", twoWorkers, header + "slot 1 " + primaryDerived + "\n", "", badSlot1},
		{"slot-derived-name", threeWorkers, valid + "slot 2 " + secondaryDerived + "\n", "", badSlot2},
		{"slot-derives-base-name", twoWorkers, valid, runnerDatabaseEnv + "=" + strings.Replace(fanoutDSN, "fixture_primary", secondaryDerived, 1), badSlot1},
		{"slot-derives-slot-name", threeWorkers, header + "slot 1 " + secondaryDerived + "\nslot 2 fixture_secondary\n", "", badSlot2},
		{"missing-base", twoWorkers, valid, runnerDatabaseEnv + "=", "several workers require WITSELF_TEST_DATABASE_URL"},
		{"invalid-base", twoWorkers, valid, runnerDatabaseEnv + "=bad", "invalid base database configuration"},
		{"base-without-database", twoWorkers, valid, runnerDatabaseEnv + "=" + strings.Replace(fanoutDSN, "fixture_primary", "''", 1), "invalid base database configuration"},
		{"require-not-one", twoWorkers, valid, "WITSELF_TEST_REQUIRE_DATABASE=2", "several workers require WITSELF_TEST_REQUIRE_DATABASE=1"},
		{"pinned-harness", twoWorkers, valid, "WITSELF_SYNC_HARNESS_DB=fixture_primary", "several workers do not support WITSELF_SYNC_HARNESS_DB"},
		{"disposable-cluster", twoWorkers, valid, "WITSELF_TEST_DISPOSABLE_CLUSTER=1", "several workers do not support WITSELF_TEST_DISPOSABLE_CLUSTER=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newFanoutRun(t, f)
			if err := os.WriteFile(r.allocation, []byte(tc.allocation), 0600); err != nil {
				t.Fatal("write allocation fixture")
			}
			args := strings.Fields(tc.args)
			for i, arg := range args {
				switch arg {
				case "@":
					args[i] = r.allocation
				case "directory":
					args[i] = r.dir
				case "fifo":
					args[i] = fifo
				case "missing":
					args[i] = filepath.Join(r.dir, "absent")
				}
			}
			cmd := r.command(t, args...)
			if tc.override != "" {
				cmd.Env = append(cmd.Env, tc.override)
			}
			output, err := cmd.CombinedOutput()
			want := "store-runner: FAIL " + tc.reason + "\n"
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 2 || string(output) != want {
				t.Errorf("want exit 2 and only %q", want)
			}
			entries, err := os.ReadDir(filepath.Join(r.dir, "receipts"))
			if err != nil || len(entries) != 0 {
				t.Error("a refused allocation must start no test binary")
			}
		})
	}
}
