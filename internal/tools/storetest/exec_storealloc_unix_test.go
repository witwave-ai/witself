//go:build unix && !aix

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/witwave-ai/witself/internal/testenv"
)

func TestStoreallocAllocationReachesEveryRunnerSlot(t *testing.T) {
	base := os.Getenv(runnerDatabaseEnv)
	if base == "" {
		if os.Getenv("WITSELF_TEST_REQUIRE_DATABASE") == "1" {
			t.Fatal("store allocator reader proof requires a configured test database")
		}
		t.Skip("store allocator reader proof requires a configured test database")
	}
	config, err := pgx.ParseConfig(base)
	if err != nil || config.Database == "" {
		t.Fatal("invalid test database configuration")
	}
	t.Setenv("WITSELF_TEST_REQUIRE_DATABASE", "1")
	t.Setenv("WITSELF_SYNC_HARNESS_DB", "")
	t.Setenv("WITSELF_TEST_DISPOSABLE_CLUSTER", "")

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	binary := filepath.Join(t.TempDir(), "storealloc")
	if err := exec.CommandContext(ctx, "go", "build", "-o", binary, "../storealloc").Run(); err != nil {
		t.Fatal("build store allocator for reader proof")
	}

	for workers := 2; workers <= 4; workers++ {
		t.Run(strconv.Itoa(workers), func(t *testing.T) {
			dir := t.TempDir()
			drop := func() {
				t.Helper()
				dropCtx, cancelDrop := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancelDrop()
				if output, err := exec.CommandContext(dropCtx, binary, "drop", "-dir", dir).CombinedOutput(); err != nil || len(output) != 0 {
					t.Error("allocator drop must be silent and succeed")
				}
			}
			t.Cleanup(drop)
			if output, err := exec.CommandContext(ctx, binary, "create", "-dir", dir, "-workers", strconv.Itoa(workers)).CombinedOutput(); err != nil || len(output) != 0 {
				t.Fatal("allocator create must be silent and succeed")
			}

			path := filepath.Join(dir, "allocation")
			names, err := readAllocation(path, workers)
			if err != nil || len(names) != workers-1 {
				t.Fatal("runner reader rejected allocator output")
			}
			envs, err := allocationEnvironments(routeOptions{workers: workers, allocation: path})
			if err != nil || len(envs) != workers {
				t.Fatal("runner refused allocator slot environments")
			}
			receipt, err := os.ReadFile(filepath.Join(dir, "receipt"))
			if err != nil {
				t.Fatal("read allocator receipt")
			}
			var expectedReceipt strings.Builder
			expectedReceipt.WriteString("store-allocation-receipt v1\n")
			for i, name := range names {
				derived := testenv.PostgresDatabaseName(name, storePackage)
				fmt.Fprintf(&expectedReceipt, "slot %d %s %s created\n", i+1, name, derived)
				var slotDSN string
				for _, entry := range envs[i+1] {
					key, value, ok := strings.Cut(entry, "=")
					if ok && key == runnerDatabaseEnv {
						slotDSN = value
						break
					}
				}
				if slotDSN == "" {
					t.Fatalf("runner slot %d has no database address", i+1)
				}
				connection, err := pgx.Connect(ctx, slotDSN)
				if err != nil {
					t.Fatalf("runner slot %d cannot connect to its database", i+1)
				}
				var actual string
				queryErr := connection.QueryRow(ctx, "SELECT current_database()").Scan(&actual)
				closeErr := connection.Close(ctx)
				if queryErr != nil || closeErr != nil || actual != name {
					t.Fatalf("runner slot %d did not use its allocated database", i+1)
				}
			}
			if string(receipt) != expectedReceipt.String() {
				t.Fatal("receipt derivation disagrees with the runner's store package identity")
			}
			drop()
			for _, name := range []string{"receipt", "allocation"} {
				if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
					t.Error("allocator drop must remove each published file")
				}
			}
		})
	}
}
