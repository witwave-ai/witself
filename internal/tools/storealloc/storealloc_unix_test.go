//go:build unix && !aix

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/witwave-ai/witself/internal/testenv"
	"golang.org/x/sys/unix"
)

const (
	receiptHeaderFixture    = "store-allocation-receipt v1\n"
	allocationHeaderFixture = "store-runner-allocation v1\n"
	storeIdentityFixture    = "github.com/witwave-ai/witself/internal/store"
	failurePrefixFixture    = "store-allocation: FAIL "
	fixtureUser             = "alloc_user_sentinel"
	fixturePassword         = "alloc_credential_sentinel"
	fixtureDSN              = "host=127.0.0.1 dbname=alloc_primary_fixture user=" + fixtureUser + " password=" + fixturePassword + " sslmode=disable"
)

var fixtureEntropy = []byte{1, 35, 69, 103, 137, 171}

type testCatalog struct {
	catalog
	existsFunc func(context.Context, string) (bool, error)
	createFunc func(context.Context, string) error
	dropFunc   func(context.Context, string) error
	lockFunc   func(context.Context, string) error
}

func (c testCatalog) lock(ctx context.Context, name string) error {
	if c.lockFunc != nil {
		return c.lockFunc(ctx, name)
	}
	if c.catalog != nil {
		return c.catalog.lock(ctx, name)
	}
	return nil
}

func (c testCatalog) exists(ctx context.Context, name string) (bool, error) {
	if c.existsFunc != nil {
		return c.existsFunc(ctx, name)
	}
	if c.catalog == nil {
		return false, errors.New("unexpected lookup")
	}
	return c.catalog.exists(ctx, name)
}

func (c testCatalog) create(ctx context.Context, name string) error {
	if c.createFunc != nil {
		return c.createFunc(ctx, name)
	}
	if c.catalog == nil {
		return errors.New("unexpected create")
	}
	return c.catalog.create(ctx, name)
}

func (c testCatalog) drop(ctx context.Context, name string) error {
	if c.dropFunc != nil {
		return c.dropFunc(ctx, name)
	}
	if c.catalog == nil {
		return errors.New("unexpected drop")
	}
	return c.catalog.drop(ctx, name)
}

func (c testCatalog) close(ctx context.Context) {
	if c.catalog != nil {
		c.catalog.close(ctx)
	}
}

func testAllocator(t *testing.T, overrides map[string]string) allocator {
	t.Helper()
	return allocator{
		random: bytes.NewReader(fixtureEntropy),
		getenv: func(name string) string {
			if value, ok := overrides[name]; ok {
				return value
			}
			switch name {
			case "WITSELF_TEST_DATABASE_URL":
				return fixtureDSN
			case "WITSELF_TEST_REQUIRE_DATABASE":
				return "1"
			default:
				return ""
			}
		},
		openCatalog: func(context.Context, string) (catalog, error) {
			t.Error("must not open the catalog")
			return nil, errors.New("unexpected catalog")
		},
		probe: func(context.Context, string) error {
			t.Error("must not probe a worker database")
			return errors.New("unexpected probe")
		},
	}
}

func assertCommand(t *testing.T, a allocator, reason string, args ...string) {
	t.Helper()
	var output bytes.Buffer
	status := command(t.Context(), args, &output, a)
	if reason == "" {
		if status != 0 || output.Len() != 0 {
			t.Fatal("expected silent success")
		}
		return
	}
	if status != 1 || output.String() != failurePrefixFixture+reason+"\n" {
		t.Errorf("expected status 1 and exactly %q", failurePrefixFixture+reason)
	}
}

func assertFile(t *testing.T, dir, name, contents string) {
	t.Helper()
	path := filepath.Join(dir, name)
	file, err := os.Lstat(path)
	if err != nil || !file.Mode().IsRegular() || file.Mode().Perm() != 0600 {
		t.Fatalf("%s must be a regular 0600 file", name)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != contents {
		t.Fatalf("%s does not contain the expected names and states", name)
	}
}

func assertAbsent(t *testing.T, dir, name string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
		t.Errorf("%s must be absent", name)
	}
}

func assertEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Error("the allocation directory must be empty")
	}
}

func writeFixture(t *testing.T, dir, name, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
		t.Fatalf("write %s fixture", name)
	}
}

func baseFixture(slot int) string {
	return fmt.Sprintf("witself_sw_0123456789ab_%d", slot)
}

func derivedFixture(slot int) string {
	return testenv.PostgresDatabaseName(baseFixture(slot), storeIdentityFixture)
}

func receiptFixture(states ...string) string {
	var receipt strings.Builder
	receipt.WriteString(receiptHeaderFixture)
	for i, state := range states {
		fmt.Fprintf(&receipt, "slot %d %s %s %s\n", i+1, baseFixture(i+1), derivedFixture(i+1), state)
	}
	return receipt.String()
}

func allocationFixture(workers int) string {
	var allocation strings.Builder
	allocation.WriteString(allocationHeaderFixture)
	for slot := 1; slot < workers; slot++ {
		fmt.Fprintf(&allocation, "slot %d %s\n", slot, baseFixture(slot))
	}
	return allocation.String()
}

func TestStoreallocNoWork(t *testing.T) {
	dir := t.TempDir()
	a := testAllocator(t, nil)
	a.getenv = func(string) string {
		t.Error("the database environment must not be read")
		return ""
	}
	a.random = strings.NewReader("")
	assertCommand(t, a, "", "create", "-dir", dir, "-workers", "1")
	assertEmpty(t, dir)
	assertCommand(t, a, "", "drop", "-dir", dir)
	assertEmpty(t, dir)
	writeFixture(t, dir, "allocation", "unowned file\n")
	assertCommand(t, a, "", "drop", "-dir", dir)
	assertFile(t, dir, "allocation", "unowned file\n")
}

func TestStoreallocRefusesBeforeReserving(t *testing.T) {
	for _, test := range []struct {
		name, variable, value, reason string
	}{
		{"missing-base", "WITSELF_TEST_DATABASE_URL", "", "missing WITSELF_TEST_DATABASE_URL"},
		{"database-optional", "WITSELF_TEST_REQUIRE_DATABASE", "true", "requires WITSELF_TEST_REQUIRE_DATABASE=1"},
		{"harness-pinned", "WITSELF_SYNC_HARNESS_DB", "fixed_fixture", "does not support WITSELF_SYNC_HARNESS_DB"},
		{"disposable", "WITSELF_TEST_DISPOSABLE_CLUSTER", "1", "does not support WITSELF_TEST_DISPOSABLE_CLUSTER=1"},
		{"malformed-base", "WITSELF_TEST_DATABASE_URL", "malformed_" + fixturePassword, "invalid base database configuration"},
		{"no-database-name", "WITSELF_TEST_DATABASE_URL", strings.Replace(fixtureDSN, "dbname=alloc_primary_fixture", "dbname=''", 1), "invalid base database configuration"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			a := testAllocator(t, map[string]string{test.variable: test.value})
			assertCommand(t, a, test.reason, "create", "-dir", dir, "-workers", "2")
			assertEmpty(t, dir)
		})
	}
}

func TestStoreallocRefusesBadArgumentsAndDirectory(t *testing.T) {
	dir := t.TempDir()
	for _, test := range []struct {
		name string
		args []string
	}{
		{"missing-command", nil},
		{"unknown-command", []string{"destroy", "-dir", dir}},
		{"missing-directory", []string{"create", "-workers", "1"}},
		{"relative-directory", []string{"create", "-dir", "relative", "-workers", "1"}},
		{"missing-workers", []string{"create", "-dir", dir}},
		{"zero-workers", []string{"create", "-dir", dir, "-workers", "0"}},
		{"five-workers", []string{"create", "-dir", dir, "-workers", "5"}},
		{"nonnumeric-workers", []string{"create", "-dir", dir, "-workers", fixturePassword}},
		{"extra-argument", []string{"drop", "-dir", dir, fixturePassword}},
		{"drop-workers", []string{"drop", "-dir", dir, "-workers", "1"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			assertCommand(t, testAllocator(t, nil), "invalid arguments", test.args...)
		})
	}
	assertEmpty(t, dir)
	a := testAllocator(t, nil)
	assertCommand(t, a, "directory unavailable", "create", "-dir", filepath.Join(dir, "missing"), "-workers", "2")
	writeFixture(t, dir, "not-a-directory", "marker")
	assertCommand(t, a, "directory unavailable", "drop", "-dir", filepath.Join(dir, "not-a-directory"))
}

func TestStoreallocDoesNotReplaceUnclearedState(t *testing.T) {
	for _, name := range []string{"receipt", "allocation"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			const marker = "uncleared state\n"
			writeFixture(t, dir, name, marker)
			a := testAllocator(t, nil)
			assertCommand(t, a, "allocation directory already in use", "create", "-dir", dir, "-workers", "2")
			assertFile(t, dir, name, marker)
		})
	}
}

func TestStoreallocNamesAreNotReservedOnPreparationFailure(t *testing.T) {
	detail := errors.New(fixtureDSN)
	for _, test := range []struct {
		name, reason string
		prepare      func(*allocator)
	}{
		{"entropy", "cannot generate database names", func(a *allocator) {
			a.random = strings.NewReader("short")
		}},
		{"catalog", "cannot connect to catalog", func(a *allocator) {
			a.openCatalog = func(context.Context, string) (catalog, error) { return nil, detail }
		}},
		{"catalog-query", "cannot check database names", func(a *allocator) {
			a.openCatalog = func(context.Context, string) (catalog, error) {
				return testCatalog{existsFunc: func(context.Context, string) (bool, error) {
					return false, detail
				}}, nil
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			a := testAllocator(t, nil)
			test.prepare(&a)
			assertCommand(t, a, test.reason, "create", "-dir", dir, "-workers", "2")
			assertEmpty(t, dir)
		})
	}
}

func TestStoreallocSixBytesOfSystemEntropyAndNamesOnly(t *testing.T) {
	if systemAllocator().random != rand.Reader {
		t.Fatal("the system allocator must use the system random reader")
	}
	dir := t.TempDir()
	dsn := fixtureDSN + " application_name=storealloc_probe_fixture"
	a := testAllocator(t, map[string]string{"WITSELF_TEST_DATABASE_URL": dsn})
	var created []string
	a.openCatalog = func(context.Context, string) (catalog, error) {
		return testCatalog{
			existsFunc: func(context.Context, string) (bool, error) { return false, nil },
			createFunc: func(_ context.Context, name string) error {
				created = append(created, name)
				return nil
			},
		}, nil
	}
	var probes []string
	a.probe = func(_ context.Context, dsn string) error {
		config, err := pgx.ParseConfig(dsn)
		if err != nil || config.Host != "127.0.0.1" || config.User != fixtureUser || config.Password != fixturePassword ||
			config.RuntimeParams["application_name"] != "storealloc_probe_fixture" || config.TLSConfig != nil {
			t.Error("worker probe must change only the database in the address")
			return errors.New("wrong probe address")
		}
		probes = append(probes, config.Database)
		return nil
	}
	assertCommand(t, a, "", "create", "-dir", dir, "-workers", "4")
	want := []string{baseFixture(1), baseFixture(2), baseFixture(3)}
	if !slices.Equal(created, want) || !slices.Equal(probes, want) {
		t.Error("create and probe must use the three slot names sharing one 12-hex run nonce")
	}
	assertFile(t, dir, "receipt", receiptFixture("created", "created", "created"))
	assertFile(t, dir, "allocation", allocationFixture(4))
}

func TestStoreallocChecksAllNamesBeforeCreating(t *testing.T) {
	for _, name := range []string{baseFixture(2), derivedFixture(2)} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			a := testAllocator(t, nil)
			a.openCatalog = func(context.Context, string) (catalog, error) {
				return testCatalog{
					existsFunc: func(_ context.Context, candidate string) (bool, error) {
						return candidate == name, nil
					},
					createFunc: func(context.Context, string) error {
						t.Error("must not create a database when a reserved candidate already exists")
						return errors.New("unexpected creation")
					},
				}, nil
			}
			assertCommand(t, a, "database name already exists", "create", "-dir", dir, "-workers", "3")
			assertEmpty(t, dir)
		})
	}
}

func TestStoreallocDropsExactlyTheReservedNames(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			dir := t.TempDir()
			writeFixture(t, dir, "receipt", receiptFixture("created", "reserved"))
			writeFixture(t, dir, "allocation", allocationFixture(3))
			a := testAllocator(t, nil)
			var names []string
			a.openCatalog = func(context.Context, string) (catalog, error) {
				return testCatalog{dropFunc: func(_ context.Context, name string) error {
					names = append(names, name)
					if fail && name == baseFixture(1) {
						return errors.New(fixtureDSN)
					}
					return nil
				}}, nil
			}
			if fail {
				assertCommand(t, a, "cannot drop databases", "drop", "-dir", dir)
				assertFile(t, dir, "receipt", receiptFixture("created", "reserved"))
				assertFile(t, dir, "allocation", allocationFixture(3))
			} else {
				assertCommand(t, a, "", "drop", "-dir", dir)
				assertEmpty(t, dir)
			}
			want := []string{baseFixture(1), baseFixture(2), derivedFixture(1), derivedFixture(2)}
			slices.Sort(names)
			slices.Sort(want)
			if !slices.Equal(names, want) {
				t.Error("drop must attempt every reserved base and derived name exactly once")
			}
		})
	}
}

func TestStoreallocReservationLockFailures(t *testing.T) {
	dir := t.TempDir()
	a := testAllocator(t, nil)
	a.openCatalog = func(context.Context, string) (catalog, error) {
		return testCatalog{lockFunc: func(_ context.Context, name string) error {
			if name != baseFixture(1) {
				t.Error("the reservation lock must use the first reserved name")
			}
			return errors.New(fixtureDSN)
		}}, nil
	}
	assertCommand(t, a, "cannot lock reservation", "create", "-dir", dir, "-workers", "2")
	assertEmpty(t, dir)
	writeFixture(t, dir, "receipt", receiptFixture("reserved"))
	assertCommand(t, a, "cannot lock reservation", "drop", "-dir", dir)
	assertFile(t, dir, "receipt", receiptFixture("reserved"))
}

func TestStoreallocRejectsForgedReceiptsBeforeCatalogAccess(t *testing.T) {
	valid := receiptFixture("created", "reserved")
	otherBase := "witself_sw_0123456789ac_2"
	otherDerived := testenv.PostgresDatabaseName(otherBase, storeIdentityFixture)
	mixed := strings.NewReplacer(derivedFixture(2), otherDerived, baseFixture(2), otherBase).Replace(valid)
	badNonce := receiptHeaderFixture
	for i := 1; i <= 2; i++ {
		name := fmt.Sprintf("witself_sw_0123456789ag_%d", i)
		badNonce += fmt.Sprintf("slot %d %s %s reserved\n", i, name, testenv.PostgresDatabaseName(name, storeIdentityFixture))
	}
	for _, test := range []struct {
		name, contents string
	}{
		{"unowned-base", strings.Replace(valid, baseFixture(2), "unowned_fixture", 1)},
		{"unowned-derived", strings.Replace(valid, derivedFixture(2), "unowned_fixture", 1)},
		{"mismatched-derived", strings.Replace(valid, derivedFixture(2), derivedFixture(3), 1)},
		{"wrong-slot-index", strings.Replace(valid, "slot 2", "slot 3", 1)},
		{"mixed-runs", mixed},
		{"mixed-run-base", strings.Replace(valid, baseFixture(2), otherBase, 1)},
		{"unknown-state", strings.Replace(valid, "created", "issued", 1)},
		{"wrong-header", strings.Replace(valid, "v1", "v2", 1)},
		{"extra-row", valid + "extra\n"},
		{"no-final-newline", strings.TrimSuffix(valid, "\n")},
		{"nul", valid + "\x00"},
		{"carriage-return", strings.ReplaceAll(valid, "\n", "\r\n")},
		{"no-slots", receiptHeaderFixture},
		{"too-many-slots", receiptFixture("created", "created", "created", "created")},
		{"not-hex", badNonce},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFixture(t, dir, "receipt", test.contents)
			writeFixture(t, dir, "allocation", allocationFixture(3))
			assertCommand(t, testAllocator(t, nil), "invalid receipt", "drop", "-dir", dir)
			assertFile(t, dir, "receipt", test.contents)
			assertFile(t, dir, "allocation", allocationFixture(3))
		})
	}
}

func TestStoreallocReceiptMustBeRegular(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "other", receiptFixture("created"))
	if err := os.Symlink("other", filepath.Join(dir, "receipt")); err != nil {
		t.Fatal("prepare a receipt symlink")
	}
	assertCommand(t, testAllocator(t, nil), "invalid receipt", "drop", "-dir", dir)
	assertFile(t, dir, "other", receiptFixture("created"))
}

func TestStoreallocReceiptMustBePrivate(t *testing.T) {
	dir := t.TempDir()
	writeFixture(t, dir, "receipt", receiptFixture("created"))
	if err := os.Chmod(filepath.Join(dir, "receipt"), 0644); err != nil {
		t.Fatal("prepare a non-private receipt")
	}
	assertCommand(t, testAllocator(t, nil), "invalid receipt", "drop", "-dir", dir)
}

func TestStoreallocReceiptWriteFailurePrecedesDDL(t *testing.T) {
	dir := t.TempDir()
	a := testAllocator(t, nil)
	a.openCatalog = func(context.Context, string) (catalog, error) {
		if err := os.Mkdir(filepath.Join(dir, "receipt"), 0700); err != nil {
			t.Fatal("block writing the receipt")
		}
		return testCatalog{
			existsFunc: func(context.Context, string) (bool, error) { return false, nil },
			createFunc: func(context.Context, string) error {
				t.Error("must not create a database without a receipt")
				return errors.New("unexpected create")
			},
		}, nil
	}
	assertCommand(t, a, "cannot write receipt", "create", "-dir", dir, "-workers", "2")
	assertAbsent(t, dir, "allocation")
}

func TestStoreallocCleanupConfigurationFailuresKeepReceipt(t *testing.T) {
	for _, test := range []struct {
		name, base, reason string
	}{
		{"missing-base", "", "missing WITSELF_TEST_DATABASE_URL"},
		{"invalid-base", "broken_" + fixturePassword, "invalid base database configuration"},
		{"catalog-denied", fixtureDSN, "cannot connect to catalog"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFixture(t, dir, "receipt", receiptFixture("created"))
			writeFixture(t, dir, "allocation", allocationFixture(2))
			a := testAllocator(t, map[string]string{"WITSELF_TEST_DATABASE_URL": test.base})
			if test.name == "catalog-denied" {
				a.openCatalog = func(context.Context, string) (catalog, error) { return nil, errors.New(fixtureDSN) }
			}
			assertCommand(t, a, test.reason, "drop", "-dir", dir)
			assertFile(t, dir, "receipt", receiptFixture("created"))
			assertFile(t, dir, "allocation", allocationFixture(2))
		})
	}
}

func TestStoreallocPublishesPrivateAtomicFiles(t *testing.T) {
	dir := os.Getenv("STOREALLOC_ATOMIC_TEST_DIR")
	if dir == "" {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal("resolve store allocator test executable")
		}
		child := exec.CommandContext(t.Context(), exe, "-test.run=^TestStoreallocPublishesPrivateAtomicFiles$")
		child.Env = append(os.Environ(), "STOREALLOC_ATOMIC_TEST_DIR="+t.TempDir())
		if output, err := child.CombinedOutput(); err != nil {
			// The child assertions print only fixed test messages. Suppress its
			// success output so cmd/go reports the parent test process's coverage.
			t.Fatalf("atomic publication failed under restrictive umask\n%s", output)
		}
		return
	}
	oldMask := unix.Umask(0777)
	defer unix.Umask(oldMask)
	for _, name := range []string{"receipt", "allocation"} {
		if err := publish(dir, name, "old contents\n"); err != nil {
			t.Fatal("publish initial file")
		}
		assertFile(t, dir, name, "old contents\n")
		previous, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			t.Fatal("open published file before replacing it")
		}
		if err := publish(dir, name, "new contents\n"); err != nil {
			_ = previous.Close()
			t.Fatal("publish replacement file")
		}
		data, err := io.ReadAll(previous)
		closeErr := previous.Close()
		if err != nil || closeErr != nil || string(data) != "old contents\n" {
			t.Fatal("publication must replace the file without altering earlier readers")
		}
		assertFile(t, dir, name, "new contents\n")
	}
}

func TestStoreallocUsesOnlyOrdinaryQuotedDrop(t *testing.T) {
	// A forced-drop mutant must be caught without executing it against a server.
	fset := token.NewFileSet()
	source, err := parser.ParseFile(fset, "main_unix.go", nil, 0)
	if err != nil {
		t.Fatal("parse the allocator source")
	}
	for _, decl := range source.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "drop" || fn.Recv == nil {
			continue
		}
		receiver, ok := fn.Recv.List[0].Type.(*ast.Ident)
		if !ok || receiver.Name != "postgresCatalog" {
			continue
		}
		var body bytes.Buffer
		const want = "{\n\t_, err := db.Exec(ctx, \"DROP DATABASE IF EXISTS \"+pgx.Identifier{name}.Sanitize())\n\treturn err\n}"
		if format.Node(&body, fset, fn.Body) == nil && body.String() == want {
			return
		}
	}
	t.Fatal("cleanup must issue exactly one ordinary, identifier-quoted DROP DATABASE IF EXISTS and no session termination")
}
