package pgstage

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func fixtureBuild() buildRecord {
	zero := 0
	disabled := false
	b := buildRecord{
		Builder: "native", Glibc: "2.39", ISA: "x86_64-linux-gnu", SourceName: sourceName, SourceSHA256: sourceSHA256,
		SourceDateEpoch: 1794256078, CompilerVersion: "fixture", ToolVersions: map[string]string{"gcc": "fixture"},
		Packages: map[string]string{"libc6": "fixture"}, WindowsLocator: windowsFixture, CurrentMinor: 16, ICU: &disabled,
		SystemLibPQ: "present", Versions: make(map[string]string),
		Layout: layoutRecord{
			Version: 1, PositiveExit: &zero, RepeatExit: &zero, CC: "/usr/bin/gcc", CFlags: []string{"-O2"},
			CPPFlags: []string{}, Defines: []string{}, Configure: "--without-icu --disable-rpath",
			ConfigHeaderSHA256: strings.Repeat("a", 64), ProbeSHA256: strings.Repeat("b", 64),
			Values: make(map[string]json.RawMessage), Headers: make(map[string]string), Controls: make(map[string]layoutControl),
			ConfiguredMacros: map[string]uint64{"BLCKSZ": 8192, "RELSEG_SIZE": 131072, "XLOG_BLCKSZ": 8192, "MAXIMUM_ALIGNOF": 8, "SIZEOF_VOID_P": 8},
		},
	}
	for _, name := range programs {
		b.Versions[name] = sourceVersion
	}
	diagnosticLines := map[string]int{
		"PG_CONTROL_VERSION": 6, "CATALOG_VERSION_NO": 7, "BLCKSZ": 8,
		"RELSEG_SIZE": 9, "XLOG_BLCKSZ": 10, "NAMEDATALEN": 11,
		"INDEX_MAX_KEYS": 12, "MAXIMUM_ALIGNOF": 13, "TOAST_MAX_CHUNK_SIZE": 14,
		"LOBLKSIZE": 15, "FLOATFORMAT_VALUE": 16, "USE_FLOAT8_BYVAL": 19,
	}
	for _, m := range layoutV1 {
		b.Layout.Values[m.macro] = json.RawMessage(m.value)
		b.Layout.Headers[m.macro] = m.header
		diagnostic := `static assertion failed: "layout v1 ` + m.macro + `"`
		if m.macro == "USE_FLOAT8_BYVAL" {
			diagnostic = `#error "layout v1 USE_FLOAT8_BYVAL"`
		}
		b.Layout.Controls[m.macro] = layoutControl{Exit: 1, Line: diagnosticLines[m.macro], Diagnostic: diagnostic}
	}
	return b
}

func writeGuardRecord(t *testing.T, root, name string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal("fixture record encoding failed")
	}
	if err := os.WriteFile(filepath.Join(root, name), raw, 0o600); err != nil {
		t.Fatal("fixture record write failed")
	}
}

func guardRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal("guard root resolution failed")
	}
	return root
}

type guardCase struct {
	test                   string
	root                   string
	native, floor          bool
	status, reason, stderr string
}

func executeGuard(t *testing.T, c guardCase) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal("guard test binary unavailable")
	}
	cmd := exec.CommandContext(t.Context(), binary, "-test.v", "-test.count=1", "-test.run", "^"+regexp.QuoteMeta(c.test)+"$")
	private := t.TempDir()
	cmd.Env = []string{"HOME=" + private, "USERPROFILE=" + private, "XDG_CONFIG_HOME=" + private, "WITSELF_HOME=" + private,
		"TMPDIR=" + private, "TMP=" + private, "TEMP=" + private}
	if system, ok := os.LookupEnv("SystemRoot"); ok {
		cmd.Env = append(cmd.Env, "SystemRoot="+system)
	}
	if c.root != "" {
		cmd.Env = append(cmd.Env, selectorKey+"="+c.root)
	}
	if c.native {
		cmd.Env = append(cmd.Env, requireNativeKey+"=1")
	}
	if c.floor {
		cmd.Env = append(cmd.Env, requireFloorKey+"=1")
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	output := stdout.String()
	trace := regexp.MustCompile(`(?m)^--- (?:PASS|FAIL|SKIP): .*$`).FindAllString(output, -1)
	expected := regexp.MustCompile(`^--- ` + c.status + `: ` + regexp.QuoteMeta(c.test) + ` \([0-9.]+s\)$`)
	matched := len(trace) == 1 && expected.MatchString(trace[0])
	if !matched || !strings.Contains(output, c.reason) || stderr.String() != c.stderr {
		t.Fatalf("%s guard did not produce scoped %s for %s", c.test, c.status, c.reason)
	}
	if c.status == "SKIP" {
		if err != nil {
			t.Fatalf("%s skip had a nonzero exit", c.test)
		}
	} else {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatalf("%s refusal did not exit one", c.test)
		}
	}
}

func guardShape(phase string) artifactSelection {
	s := artifactSelection{Phase: phase, Inventory: "inventory.json", Aliases: "aliases.json", Build: "build.json", SchemaTarget: schemaTarget}
	if phase == phaseA {
		s.Members = "members"
	} else {
		s.Archive = &archiveSelection{File: archiveName, Size: 1, SHA256: strings.Repeat("a", 64)}
		s.Relocation = &relocationSelection{}
	}
	return s
}

func TestPostgres16NativeInputGuards(t *testing.T) {
	rows := []struct{ test, phase string }{
		{"TestPostgres16StageMeasure", phaseA}, {"TestPostgres16NativeInventory", phaseB},
		{"TestPostgres16Relocation", phaseB}, {"TestPostgres16FunctionTree", phaseB},
	}
	var cases []guardCase
	for _, row := range rows {
		root := guardRoot(t)
		incomplete := guardRoot(t)
		writeGuardRecord(t, incomplete, artifactIndex, artifactSelection{Phase: row.phase})
		wrongPhase := phaseA
		if row.phase == phaseA {
			wrongPhase = phaseB
		}
		swapped := guardRoot(t)
		writeGuardRecord(t, swapped, artifactIndex, guardShape(wrongPhase))
		mismatch := guardRoot(t)
		s := guardShape(row.phase)
		s.SchemaTarget--
		writeGuardRecord(t, mismatch, artifactIndex, s)
		cases = append(cases,
			guardCase{test: row.test, status: "SKIP", reason: "no native PostgreSQL artifacts", stderr: "NOT RUN " + row.test + ": no native PostgreSQL artifacts\n"},
			guardCase{test: row.test, native: true, status: "FAIL", reason: "missing native artifact selection"},
			guardCase{test: row.test, root: filepath.Join(root, "absent"), native: true, status: "FAIL", reason: "missing native artifact directory"},
			guardCase{test: row.test, root: incomplete, native: true, status: "FAIL", reason: "incomplete native artifact index"},
			guardCase{test: row.test, root: swapped, native: true, status: "FAIL", reason: "native artifact phase mismatch"},
			guardCase{test: row.test, root: mismatch, native: true, status: "FAIL", reason: "release schema target mismatch"},
		)
	}
	const floor = "TestPostgres16RuntimeFloor"
	const floorSkip = "NOT RUN TestPostgres16RuntimeFloor: not a glibc 2.35 floor build\n"
	root := guardRoot(t)
	writeGuardRecord(t, root, artifactIndex, guardShape(phaseB))
	offFloor := guardRoot(t)
	writeGuardRecord(t, offFloor, artifactIndex, guardShape(phaseB))
	writeGuardRecord(t, offFloor, "build.json", fixtureBuild())
	cases = append(cases,
		guardCase{test: floor, native: true, status: "SKIP", reason: "not a glibc 2.35 floor build", stderr: floorSkip},
		guardCase{test: floor, floor: true, status: "FAIL", reason: "missing floor build record"},
		guardCase{test: floor, root: root, floor: true, status: "FAIL", reason: "missing floor build record"},
		guardCase{test: floor, root: offFloor, floor: true, status: "FAIL", reason: "floor builder glibc or provenance mismatch"},
		guardCase{test: floor, root: offFloor, native: true, status: "SKIP", reason: "not a glibc 2.35 floor build", stderr: floorSkip},
	)

	const stageTest = "TestPostgres16StageMeasure"
	for _, m := range layoutV1 {
		root := guardRoot(t)
		writeGuardRecord(t, root, artifactIndex, guardShape(phaseA))
		b := fixtureBuild()
		values := maps.Clone(b.Layout.Values)
		if m.value == "true" {
			values[m.macro] = json.RawMessage("false")
		} else {
			values[m.macro] = json.RawMessage("0")
		}
		b.Layout.Values = values
		writeGuardRecord(t, root, "build.json", b)
		cases = append(cases, guardCase{test: stageTest, root: root, native: true, status: "FAIL", reason: "layout value mismatch " + m.macro})
	}
	root = guardRoot(t)
	writeGuardRecord(t, root, artifactIndex, guardShape(phaseA))
	record := fixtureBuild()
	delete(record.Layout.Values, "BLCKSZ")
	writeGuardRecord(t, root, "build.json", record)
	cases = append(cases, guardCase{test: stageTest, root: root, native: true, status: "FAIL", reason: "missing layout value BLCKSZ"})

	root = guardRoot(t)
	writeGuardRecord(t, root, artifactIndex, guardShape(phaseA))
	record = fixtureBuild()
	control := record.Layout.Controls["BLCKSZ"]
	control.Line = 9
	record.Layout.Controls["BLCKSZ"] = control
	writeGuardRecord(t, root, "build.json", record)
	cases = append(cases, guardCase{test: stageTest, root: root, native: true, status: "FAIL", reason: "layout control missing or mismatched BLCKSZ"})

	root = guardRoot(t)
	writeGuardRecord(t, root, artifactIndex, guardShape(phaseA))
	record = fixtureBuild()
	record.Layout.Configure += ` '--with-blocksize=16'`
	writeGuardRecord(t, root, "build.json", record)
	cases = append(cases, guardCase{test: stageTest, root: root, native: true, status: "FAIL", reason: "layout configure size override"})

	for _, fault := range []string{"size", "digest", "path"} {
		root := guardRoot(t)
		writeGuardRecord(t, root, artifactIndex, guardShape(phaseA))
		writeGuardRecord(t, root, "build.json", fixtureBuild())
		writeGuardRecord(t, root, "aliases.json", aliasRecord{Aliases: []materializedAlias{}})
		writeGuardRecord(t, root, "source-aliases.json", aliasRecord{Aliases: []materializedAlias{}})
		inv := fixtureInventory([]byte("catalog"))
		inv.Members = append(inv.Members, fixtureMember("postgresql/share/guard-extra", dataRole, nil))
		inv.Members = inv.ordered()
		writeFixtureTree(t, filepath.Join(root, "members"), inv, []byte("catalog"))
		executed := 0
		for i := range inv.Members {
			m := &inv.Members[i]
			if m.Entry.Path != "postgresql/share/guard-extra" {
				continue
			}
			switch fault {
			case "size":
				m.Entry.Size++
				inv.Bytes++
			case "digest":
				m.Entry.SHA256 = strings.Repeat("c", 64)
			case "path":
				m.Entry.Path = "postgresql/share/guard-other"
				m.Source = "stage/" + m.Entry.Path
			}
			executed++
		}
		if executed != 1 {
			t.Fatal("native member guard mutation did not execute")
		}
		writeGuardRecord(t, root, "inventory.json", inv)
		cases = append(cases, guardCase{test: stageTest, root: root, native: true, status: "FAIL", reason: "member " + fault + " mismatch"})
	}
	if len(cases) != 47 {
		t.Fatal("native guard case census")
	}
	executed := 0
	skips := 0
	stageChecks, stageSkips := 0, 0
	for _, c := range cases {
		executeGuard(t, c)
		executed++
		if c.test == stageTest {
			stageChecks++
		}
		if c.status == "SKIP" {
			skips++
			if c.test == stageTest {
				stageSkips++
			}
		}
	}
	if executed != 47 || skips != 6 || stageChecks != 24 || stageSkips != 1 {
		t.Fatal("native guard execution census")
	}
}
