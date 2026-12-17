package pgstage

import (
	"debug/elf"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const libpqName = "libpq.so.5"

func extractedTree(prefix string) string {
	return filepath.Join(prefix, "payload", generation, "postgresql")
}

func verifyEmptyEnvVersions(t *testing.T, tree string) {
	t.Helper()
	for _, program := range programs {
		cmd := exec.CommandContext(t.Context(), filepath.Join(tree, "postgresql", "bin", program), "--version")
		cmd.Env = []string{}
		out, err := cmd.Output()
		if err != nil || strings.TrimSpace(string(out)) != program+" (PostgreSQL) "+sourceVersion {
			t.Fatal("relocated version mismatch")
		}
	}
}

func elfInterpreter(filename string) (string, error) {
	f, err := elf.Open(filename)
	if err != nil {
		return "", errors.New("relocation interpreter open failed")
	}
	defer func() { _ = f.Close() }()
	for _, p := range f.Progs {
		if p.Type != elf.PT_INTERP {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(p.Open(), 4096))
		system := strings.TrimSuffix(string(data), "\x00")
		if err != nil || !strings.HasSuffix(string(data), "\x00") ||
			(system != "/lib64/ld-linux-x86-64.so.2" && system != "/lib/x86_64-linux-gnu/ld-linux-x86-64.so.2") {
			return "", errors.New("unexpected relocation interpreter")
		}
		return system, nil
	}
	return "", errors.New("missing relocation interpreter")
}

type libraryResolution struct {
	origin  string
	missing bool
}

func lookupLibPQ(text string) libraryResolution {
	for line := range strings.SplitSeq(text, "\n") {
		start := libpqName + " => "
		if !strings.HasPrefix(strings.TrimSpace(line), start) {
			continue
		}
		origin := strings.TrimPrefix(strings.TrimSpace(line), start)
		if origin == "not found" {
			return libraryResolution{missing: true}
		}
		if i := strings.LastIndex(origin, " ("); i >= 0 {
			return libraryResolution{origin: origin[:i]}
		}
	}
	return libraryResolution{}
}

func loaderResult(t *testing.T, loader, filename string) (libraryResolution, error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), loader, "--list", filename)
	cmd.Env = []string{}
	out, err := cmd.CombinedOutput()
	result := lookupLibPQ(string(out))
	if err != nil && strings.Contains(string(out), libpqName+": cannot open shared object file") {
		result.missing = true
	}
	return result, err
}

func checkRelocatedOrigins(t *testing.T, tree string, n nativeInputs) string {
	t.Helper()
	versionedLib := filepath.Join(tree, "postgresql", "lib", libpqName)
	loader, err := elfInterpreter(filepath.Join(tree, "postgresql", "bin", "postgres"))
	if err != nil {
		t.Fatal(err)
	}
	users, nonusers := 0, 0
	for _, m := range n.inventory.Members {
		if m.Role != programRole && m.Role != libraryRole {
			continue
		}
		member := filepath.Join(tree, filepath.FromSlash(m.Entry.Path))
		resolved, err := loaderResult(t, loader, member)
		if err != nil || resolved.missing {
			t.Fatal("relocated ELF loader failed")
		}
		if resolved.origin == "" {
			nonusers++
			continue
		}
		if err := requireLibraryOrigin(resolved.origin, versionedLib); err != nil {
			t.Fatal(err)
		}
		users++
	}
	if users == 0 || nonusers == 0 {
		t.Fatal("relocated libpq user distinction missing")
	}
	return loader
}

func duplicateWithoutLibPQ(t *testing.T, tree string, n nativeInputs) string {
	t.Helper()
	copyRoot := t.TempDir()
	for _, m := range n.inventory.Members {
		if m.Entry.Path == "postgresql/lib/"+libpqName {
			continue
		}
		name := filepath.FromSlash(m.Entry.Path)
		source := filepath.Join(tree, name)
		target := filepath.Join(copyRoot, name)
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			t.Fatal("duplicate parent creation failed")
		}
		b, err := os.ReadFile(source)
		if err != nil {
			t.Fatal("duplicate member read failed")
		}
		mode := os.FileMode(0o644)
		if m.Entry.Executable {
			mode = 0o755
		}
		if err := os.WriteFile(target, b, mode); err != nil {
			t.Fatal("duplicate member write failed")
		}
	}
	return copyRoot
}

func prepareRelocation(t *testing.T, prefix string) string {
	t.Helper()
	payload := filepath.Join(prefix, "payload")
	err := os.Mkdir(payload, 0o700)
	if errors.Is(err, os.ErrExist) {
		info, err := os.Lstat(payload)
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
			t.Fatal("existing relocation payload directory mismatch")
		}
	} else if err != nil {
		t.Fatal("relocation payload creation failed")
	}
	if err := os.Mkdir(filepath.Join(payload, generation), 0o700); err != nil {
		t.Fatal("relocation generation creation failed")
	}
	tree := extractedTree(prefix)
	if err := requireAbsentPrefix(tree); err != nil {
		t.Fatal("relocation extraction leaf exists")
	}
	return tree
}

func TestPostgres16Relocation(t *testing.T) {
	n := selectedArtifacts(t, phaseB)
	if os.Getenv(requireNativeKey) != "1" {
		t.Fatal("relocation requires native proof selection")
	}
	component := verifiedArchive(t, n)
	var tree, loader string
	for _, p := range n.selection.Relocation.Prefixes {
		tree = prepareRelocation(t, p)
		extractVerifiedMembers(t, n, component, tree)
		verifyEmptyEnvVersions(t, tree)
		loader = checkRelocatedOrigins(t, tree, n)
	}

	duplicate := duplicateWithoutLibPQ(t, tree, n)
	resolved, err := loaderResult(t, loader, filepath.Join(duplicate, "postgresql", "bin", "psql"))
	if n.build.SystemLibPQ == "absent" {
		if err == nil || !resolved.missing || resolved.origin != "" {
			t.Fatal("system libpq absence was not verified")
		}
		_, _ = os.Stderr.WriteString("NOT RUN TestPostgres16Relocation: system libpq absent in declared floor builder\n")
		return
	}
	if err != nil || resolved.missing || !filepath.IsAbs(resolved.origin) {
		t.Fatal("system libpq origin discrimination unavailable")
	}
	if err := requireLibraryOrigin(resolved.origin, filepath.Join(duplicate, "postgresql", "lib", libpqName)); err == nil ||
		err.Error() != "wrong libpq origin" || strings.HasPrefix(resolved.origin, duplicate+string(filepath.Separator)) {
		t.Fatal("omitted library did not fail for wrong libpq origin")
	}
}
