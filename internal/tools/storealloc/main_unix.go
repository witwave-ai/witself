//go:build unix && !aix

// Command storealloc provisions secondary PostgreSQL databases for storetest.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/witwave-ai/witself/internal/testenv"
)

const (
	storePackage  = "github.com/witwave-ai/witself/internal/store"
	databaseEnv   = "WITSELF_TEST_DATABASE_URL"
	requiredEnv   = "WITSELF_TEST_REQUIRE_DATABASE"
	harnessEnv    = "WITSELF_SYNC_HARNESS_DB"
	disposableEnv = "WITSELF_TEST_DISPOSABLE_CLUSTER"
)

var basePattern = regexp.MustCompile(`^witself_sw_[0-9a-f]{12}_[1-3]$`)

type catalog interface {
	lock(context.Context, string) error
	exists(context.Context, string) (bool, error)
	create(context.Context, string) error
	drop(context.Context, string) error
	close(context.Context)
}

type allocator struct {
	random      io.Reader
	getenv      func(string) string
	openCatalog func(context.Context, string) (catalog, error)
	probe       func(context.Context, string) error
}

type reservation struct {
	base    string
	derived string
	created bool
}

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	status := command(ctx, os.Args[1:], os.Stderr, systemAllocator())
	cancel()
	os.Exit(status)
}

func command(ctx context.Context, args []string, stderr io.Writer, a allocator) int {
	if failure := a.run(ctx, args); failure != "" {
		_, _ = fmt.Fprintln(stderr, "store-allocation: FAIL "+failure)
		return 1
	}
	return 0
}

func (a allocator) run(ctx context.Context, args []string) string {
	dir, workers, ok := arguments(args)
	if !ok {
		return "invalid arguments"
	}
	directory, err := lockDirectory(dir)
	if err != nil {
		return "directory unavailable"
	}
	defer func() { _ = directory.Close() }()

	switch workers {
	case 0:
		return a.drop(ctx, dir)
	case 1:
		return ""
	default:
		return a.create(ctx, dir, workers)
	}
}

// Workers zero denotes drop. Create always requires an explicit worker count.
func arguments(args []string) (string, int, bool) {
	if len(args) < 3 || (args[0] != "create" && args[0] != "drop") {
		return "", 0, false
	}
	command := args[0]
	args = args[1:]
	var dir string
	var workers int
	for len(args) >= 2 {
		switch args[0] {
		case "-dir":
			if dir != "" || !filepath.IsAbs(args[1]) {
				return "", 0, false
			}
			dir = args[1]
		case "-workers":
			if command != "create" || workers != 0 || len(args[1]) != 1 || args[1][0] < '1' || args[1][0] > '4' {
				return "", 0, false
			}
			workers = int(args[1][0] - '0')
		default:
			return "", 0, false
		}
		args = args[2:]
	}
	return dir, workers, len(args) == 0 && dir != "" && (command == "drop" || workers != 0)
}

func (a allocator) create(ctx context.Context, dir string, workers int) string {
	dsn := a.getenv(databaseEnv)
	switch {
	case dsn == "":
		return "missing WITSELF_TEST_DATABASE_URL"
	case a.getenv(requiredEnv) != "1":
		return "requires WITSELF_TEST_REQUIRE_DATABASE=1"
	case a.getenv(harnessEnv) != "":
		return "does not support WITSELF_SYNC_HARNESS_DB"
	case a.getenv(disposableEnv) == "1":
		return "does not support WITSELF_TEST_DISPOSABLE_CLUSTER=1"
	}
	primary, ok := primaryDatabase(dsn)
	if !ok {
		return "invalid base database configuration"
	}
	if !unused(dir) {
		return "allocation directory already in use"
	}
	var entropy [6]byte
	if _, err := io.ReadFull(a.random, entropy[:]); err != nil {
		return "cannot generate database names"
	}
	slots := namesForRun(hex.EncodeToString(entropy[:]), workers)
	if !disjoint(slots, primary) {
		return "database name already exists"
	}
	db, err := a.openCatalog(ctx, dsn)
	if err != nil {
		return "cannot connect to catalog"
	}
	defer db.close(ctx)
	if err := db.lock(ctx, slots[0].base); err != nil {
		return "cannot lock reservation"
	}
	for _, slot := range slots {
		for _, name := range []string{slot.base, slot.derived} {
			exists, err := db.exists(ctx, name)
			if err != nil {
				return "cannot check database names"
			}
			if exists {
				return "database name already exists"
			}
		}
	}
	if err := writeReceipt(dir, slots); err != nil {
		return "cannot write receipt"
	}
	for i, slot := range slots {
		if err := db.create(ctx, slot.base); err != nil {
			return "cannot create database"
		}
		slots[i].created = true
		if err := writeReceipt(dir, slots); err != nil {
			return "cannot write receipt"
		}
		workerDSN, err := testenv.PostgresDSNWithDatabase(dsn, slot.base)
		if err != nil || a.probe(ctx, workerDSN) != nil {
			return "cannot connect to worker database"
		}
	}
	if err := writeAllocation(dir, slots); err != nil {
		return "cannot write allocation"
	}
	return ""
}

func (a allocator) drop(ctx context.Context, dir string) string {
	slots, err := readReceipt(dir)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		return "invalid receipt"
	}
	dsn := a.getenv(databaseEnv)
	if dsn == "" {
		return "missing WITSELF_TEST_DATABASE_URL"
	}
	primary, ok := primaryDatabase(dsn)
	if !ok {
		return "invalid base database configuration"
	}
	if !disjoint(slots, primary) {
		return "invalid receipt"
	}
	db, err := a.openCatalog(ctx, dsn)
	if err != nil {
		return "cannot connect to catalog"
	}
	defer db.close(ctx)
	// A killed process releases the directory lock immediately. The server
	// session keeps this lock until any in-flight CREATE DATABASE has settled.
	if err := db.lock(ctx, slots[0].base); err != nil {
		return "cannot lock reservation"
	}

	// A reserved base can exist even without the created mark if create was
	// killed between the DDL and the receipt update. Derived names belong to
	// the same reservation and may have been created by the package helper.
	failed := false
	for _, slot := range slots {
		for _, name := range []string{slot.derived, slot.base} {
			if db.drop(ctx, name) != nil {
				failed = true
			}
		}
	}
	if failed {
		return "cannot drop databases"
	}
	for _, file := range []string{allocationFile, receiptFile} {
		if err := os.Remove(filepath.Join(dir, file)); err != nil && !os.IsNotExist(err) {
			return "cannot remove allocation files"
		}
	}
	return ""
}

func primaryDatabase(dsn string) (string, bool) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return "", false
	}
	return cfg.Database, cfg.Database != ""
}

func namesForRun(nonce string, workers int) []reservation {
	slots := make([]reservation, workers-1)
	for i := range slots {
		base := "witself_sw_" + nonce + "_" + strconv.Itoa(i+1)
		slots[i] = reservation{base: base, derived: testenv.PostgresDatabaseName(base, storePackage)}
	}
	return slots
}

func disjoint(slots []reservation, primary string) bool {
	used := map[string]bool{primary: true, testenv.PostgresDatabaseName(primary, storePackage): true}
	for _, slot := range slots {
		for _, name := range []string{slot.base, slot.derived} {
			if used[name] {
				return false
			}
			used[name] = true
		}
	}
	return true
}

func systemAllocator() allocator {
	return allocator{
		random: rand.Reader,
		getenv: os.Getenv,
		openCatalog: func(ctx context.Context, dsn string) (catalog, error) {
			conn, err := pgx.Connect(ctx, dsn)
			if err != nil {
				return nil, err
			}
			return postgresCatalog{conn}, nil
		},
		probe: func(ctx context.Context, dsn string) error {
			conn, err := pgx.Connect(ctx, dsn)
			if err != nil {
				return err
			}
			return conn.Close(ctx)
		},
	}
}

type postgresCatalog struct{ *pgx.Conn }

func (db postgresCatalog) lock(ctx context.Context, base string) error {
	_, err := db.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, base)
	return err
}

func (db postgresCatalog) exists(ctx context.Context, name string) (bool, error) {
	var exists bool
	err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&exists)
	return exists, err
}

func (db postgresCatalog) create(ctx context.Context, name string) error {
	_, err := db.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()+" TEMPLATE template0")
	return err
}

func (db postgresCatalog) drop(ctx context.Context, name string) error {
	_, err := db.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize())
	return err
}

func (db postgresCatalog) close(ctx context.Context) {
	_ = db.Close(ctx)
}
