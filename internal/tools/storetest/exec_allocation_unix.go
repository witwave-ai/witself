//go:build !windows

package main

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/witwave-ai/witself/internal/testenv"
	"golang.org/x/sys/unix"
)

const runnerDatabaseEnv = "WITSELF_TEST_DATABASE_URL"

func readAllocation(path string, workers int) ([]string, error) {
	const limit = 4096
	// Opening a FIFO for inspection must not wait for a writer.
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, failf("allocation: cannot read file")
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, failf("allocation: must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, failf("allocation: cannot read file")
	}
	if len(data) > limit {
		return nil, failf("allocation: exceeds 4096 bytes")
	}
	if strings.ContainsAny(string(data), "\x00\r") {
		return nil, failf("allocation: invalid bytes")
	}
	rows := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if rows[0] != "store-runner-allocation v1" {
		return nil, failf("allocation: invalid header")
	}
	if len(rows) != workers {
		return nil, failf("allocation: wrong number of slot rows")
	}
	for slot := 1; slot < workers; slot++ {
		name, ok := strings.CutPrefix(rows[slot], fmt.Sprintf("slot %d ", slot))
		if !ok {
			return nil, failf("allocation: invalid slot row")
		}
		rows[slot] = name
	}
	return rows[1:], nil
}

func allocationEnvironments(options routeOptions) ([][]string, error) {
	names, err := readAllocation(options.allocation, options.workers)
	if err != nil {
		return nil, err
	}
	base := os.Getenv(runnerDatabaseEnv)
	if base == "" {
		return nil, failf("several workers require WITSELF_TEST_DATABASE_URL")
	}
	if os.Getenv("WITSELF_TEST_REQUIRE_DATABASE") != "1" {
		return nil, failf("several workers require WITSELF_TEST_REQUIRE_DATABASE=1")
	}
	if os.Getenv("WITSELF_SYNC_HARNESS_DB") != "" {
		return nil, failf("several workers do not support WITSELF_SYNC_HARNESS_DB")
	}
	if os.Getenv("WITSELF_TEST_DISPOSABLE_CLUSTER") == "1" {
		return nil, failf("several workers do not support WITSELF_TEST_DISPOSABLE_CLUSTER=1")
	}
	// Match the package helper's effective database name, without opening a connection.
	config, err := pgx.ParseConfig(base)
	if err != nil || config.Database == "" {
		return nil, failf("invalid base database configuration")
	}
	used := map[string]bool{
		config.Database: true,
		testenv.PostgresDatabaseName(config.Database, options.target): true,
	}
	inherited := os.Environ()
	environments := make([][]string, options.workers)
	for i, name := range names {
		slot := i + 1
		dsn, err := testenv.PostgresDSNWithDatabase(base, name)
		derived := testenv.PostgresDatabaseName(name, options.target)
		if err != nil || used[name] || used[derived] || name == derived {
			return nil, failf("worker %d invalid database allocation", slot)
		}
		used[name], used[derived] = true, true
		environments[slot] = slices.Clone(inherited)
		for i, entry := range environments[slot] {
			if strings.HasPrefix(entry, runnerDatabaseEnv+"=") {
				environments[slot][i] = runnerDatabaseEnv + "=" + dsn
				break
			}
		}
	}
	return environments, nil
}
