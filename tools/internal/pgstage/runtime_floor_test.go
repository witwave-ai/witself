package pgstage

import (
	"debug/elf"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func floorUnavailable(t *testing.T, reason string) {
	t.Helper()
	if os.Getenv(requireFloorKey) == "1" {
		t.Fatal(reason)
	}
	_, _ = os.Stderr.WriteString("NOT RUN TestPostgres16RuntimeFloor: not a glibc 2.35 floor build\n")
	t.Skip("not a glibc 2.35 floor build")
}

func liveGlibc(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return ""
	}
	cmd := exec.CommandContext(t.Context(), "/usr/bin/getconf", "GNU_LIBC_VERSION")
	cmd.Env = []string{}
	report, err := cmd.Output()
	if err != nil {
		return ""
	}
	match := glibcBanner.FindStringSubmatch(string(report))
	if match == nil {
		return ""
	}
	return match[1]
}

func verifyLivePackages(t *testing.T, b buildRecord) {
	t.Helper()
	for name, want := range b.Packages {
		cmd := exec.CommandContext(t.Context(), "/usr/bin/dpkg-query", "--show", "--showformat=${Version}", "--", name)
		cmd.Env = []string{}
		got, err := cmd.Output()
		if err != nil || string(got) != want {
			t.Fatal("floor builder package version mismatch")
		}
	}
}

func validateGLIBCSymbols(filename string) error {
	f, err := elf.Open(filename)
	if err != nil {
		return errors.New("floor ELF open failed")
	}
	defer func() { _ = f.Close() }()
	symbols, err := f.ImportedSymbols()
	if err != nil {
		return errors.New("floor ELF imports unavailable")
	}
	for _, s := range symbols {
		if !strings.HasPrefix(s.Version, "GLIBC_") {
			continue
		}
		parts := strings.Split(strings.TrimPrefix(s.Version, "GLIBC_"), ".")
		if len(parts) < 2 {
			return errors.New("unexpected GLIBC import version")
		}
		major, err1 := strconv.Atoi(parts[0])
		minor, err2 := strconv.Atoi(parts[1])
		if err1 != nil || err2 != nil || major != 2 || minor > 35 {
			return errors.New("ELF import exceeds glibc 2.35 ceiling")
		}
		if minor == 35 && len(parts) > 2 && parts[2] != "0" {
			return errors.New("ELF import exceeds glibc 2.35 ceiling")
		}
	}
	return nil
}

func TestPostgres16RuntimeFloor(t *testing.T) {
	root := os.Getenv(selectorKey)
	if root == "" {
		floorUnavailable(t, "missing floor build record")
	}
	index, err := readRecord[artifactSelection](filepath.Join(root, artifactIndex))
	if err != nil || index.Build == "" {
		floorUnavailable(t, "missing floor build record")
	}
	b, err := readBuild(root, index.Build)
	if err != nil {
		floorUnavailable(t, "missing floor build record")
	}
	if !floorBuilder(b, "2.35") || !floorBuilder(b, liveGlibc(t)) {
		floorUnavailable(t, "floor builder glibc or provenance mismatch")
	}
	n, err := loadNativeInputs(root, phaseB)
	if err != nil {
		t.Fatal(err)
	}
	verifyLivePackages(t, b)
	tree := filepath.Join(t.TempDir(), "postgresql")
	extractVerifiedMembers(t, n, verifiedArchive(t, n), tree)
	if err := checkELFClosure(tree, n.inventory); err != nil {
		t.Fatal(err)
	}
	for _, member := range n.inventory.Members {
		if member.Role != programRole && member.Role != libraryRole {
			continue
		}
		if err := validateGLIBCSymbols(filepath.Join(tree, filepath.FromSlash(member.Entry.Path))); err != nil {
			t.Fatal(fmt.Errorf("floor symbol check failed: %w", err))
		}
	}
}
