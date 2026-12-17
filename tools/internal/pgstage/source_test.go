package pgstage

import (
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

const windowsFixture = "https://example.invalid/postgresql-16.15-1-windows-x64-binaries.zip"

func wantError(t *testing.T, label string, err error, want string) {
	t.Helper()
	if err == nil || err.Error() != want {
		t.Fatalf("%s: expected %s, got %v", label, want, err)
	}
}

func TestPostgres16SourcePin(t *testing.T) {
	want := fmt.Sprintf("%x", sha256.Sum256([]byte("approved fixture")))
	wantError(t, "wrong digest before extraction", verifySourceDigest(strings.NewReader("altered fixture"), want), "source digest mismatch")
	if err := verifySourceDigest(strings.NewReader("approved fixture"), want); err != nil {
		t.Fatal(err)
	}
	release, err := sourceRelease(sourceName, windowsFixture, "x86_64-linux-gnu", 16)
	if err != nil || release != sourceVersion {
		t.Fatal("approved source release rejected")
	}
	cases := []struct{ name, locator, isa, want string }{
		{"postgresql-16.15.tar.bz2", windowsFixture, "x86_64-linux-gnu", "source release is not current"},
		{"postgresql-16.14.tar.bz2", windowsFixture, "x86_64-linux-gnu", "source release below Windows"},
		{sourceName, "https://example.invalid/postgresql-16.15-windows-x64-binaries.zip", "x86_64-linux-gnu", "invalid Windows release locator"},
		{sourceName, windowsFixture, "aarch64-linux-gnu", "unexpected compiler target"},
	}
	executed := 0
	for _, row := range cases {
		_, err := sourceRelease(row.name, row.locator, row.isa, 16)
		wantError(t, "source input refusal", err, row.want)
		executed++
	}
	if executed != 4 {
		t.Fatal("source refusal case census")
	}
	prefix := t.TempDir()
	wantError(t, "existing prefix", requireAbsentPrefix(prefix), "logical prefix is not absent")
	if err := requireAbsentPrefix(filepath.Join(prefix, "absent")); err != nil {
		t.Fatal(err)
	}
	record := buildRecord{Builder: "floor", Glibc: "2.35", ISA: "x86_64-linux-gnu", ImageDigest: "sha256:" + strings.Repeat("a", 64), PackageSnapshot: "snapshot", Packages: map[string]string{"libc6": "2.35"}}
	if !floorBuilder(record, "2.35") || floorBuilder(record, "2.39") {
		t.Fatal("floor live glibc admission")
	}
	record.Glibc = "2.39"
	if floorBuilder(record, "2.35") || floorBuilder(record, "2.39") {
		t.Fatal("newer builder gained floor credit")
	}
}
