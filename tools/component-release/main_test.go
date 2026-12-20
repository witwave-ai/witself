package main

import (
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/tools/internal/elffixture"
)

func TestPostgresqlCommand(t *testing.T) {
	stage, out := commandFixture(t)
	for _, args := range [][]string{
		{"postgresql", "--stage", stage, "--out", out},
		{"postgresql", "--out", out, "--stage", stage},
	} {
		if parsedStage, parsedOut, ok := postgresqlArgs(args); !ok || parsedStage != stage || parsedOut != out {
			t.Fatal("documented command flags were not parsed")
		}
		if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
			assertCommandRefused(t, args)
			assertEmptyCommandDestination(t, out)
			continue
		}
		var stderr bytes.Buffer
		if result := run(args, &stderr); result != 0 || stderr.Len() != 0 {
			t.Fatal("documented command did not succeed silently")
		}
		archive, entries, err := trust.InspectArchive(t.Context(), out, "zip")
		if err != nil || archive.Name != filepath.Base(out) || len(entries) != 83 {
			t.Fatal("documented command did not produce an inspectable archive")
		}
		commandFileCheck(t, os.Remove(out))
	}
}

func TestPostgresqlCommandRefusals(t *testing.T) {
	for _, row := range []struct {
		name   string
		args   func(stage, out string, good []string) []string
		parsed bool
	}{
		{"duplicate_stage", func(stage, out string, _ []string) []string {
			return []string{"postgresql", "--stage", stage, "--stage", stage, "--out", out}
		}, false},
		{"duplicate_out", func(stage, out string, _ []string) []string {
			return []string{"postgresql", "--stage", stage, "--out", out, "--out", out}
		}, false},
		{"stage_in_both_slots", func(stage, out string, _ []string) []string {
			return []string{"postgresql", "--stage", stage, "--stage", out}
		}, false},
		{"out_in_both_slots", func(stage, out string, _ []string) []string {
			return []string{"postgresql", "--out", stage, "--out", out}
		}, false},
		{"missing_operation", func(_, _ string, good []string) []string {
			return good[1:]
		}, false},
		{"unknown_subcommand_postgresql_only", func(stage, out string, _ []string) []string {
			return []string{"other", "--stage", stage, "--out", out}
		}, false},
		{"repeated_operation", func(_, _ string, good []string) []string {
			return append([]string{"postgresql"}, good...)
		}, false},
		{"operation_as_trailer", func(_, _ string, good []string) []string {
			return append(append([]string(nil), good...), "postgresql")
		}, false},
		{"unknown_flag", func(stage, out string, _ []string) []string {
			return []string{"postgresql", "--input", stage, "--out", out}
		}, false},
		{"additional_flag", func(_, _ string, good []string) []string {
			return append(append([]string(nil), good...), "--target", "linux")
		}, false},
		{"mode_switch", func(_, _ string, good []string) []string {
			return append(append([]string(nil), good...), "--release")
		}, false},
		{"short_flag", func(stage, out string, _ []string) []string {
			return []string{"postgresql", "-stage", stage, "--out", out}
		}, false},
		{"attached_value", func(stage, out string, _ []string) []string {
			return []string{"postgresql", "--stage=" + stage, "--out", out}
		}, false},
		{"missing_both_flags", func(_, _ string, good []string) []string {
			return good[:1]
		}, false},
		{"missing_stage_flag", func(_, out string, _ []string) []string {
			return []string{"postgresql", "--out", out}
		}, false},
		{"missing_out_flag", func(_, _ string, good []string) []string {
			return good[:3]
		}, false},
		{"missing_stage_value", func(_, out string, _ []string) []string {
			return []string{"postgresql", "--stage", "--out", out}
		}, false},
		{"missing_out_value", func(_, _ string, good []string) []string {
			return good[:4]
		}, false},
		{"empty_stage_value", func(_, out string, _ []string) []string {
			return []string{"postgresql", "--stage", "", "--out", out}
		}, false},
		{"empty_out_value", func(stage, _ string, _ []string) []string {
			return []string{"postgresql", "--stage", stage, "--out", ""}
		}, false},
		{"flag_as_value", func(_, out string, _ []string) []string {
			return []string{"postgresql", "--stage", "--out", "--out", out}
		}, false},
		{"positional_value", func(stage, out string, _ []string) []string {
			return []string{"postgresql", stage, "--out", out}
		}, false},
		{"trailing_arg", func(_, _ string, good []string) []string {
			return append(append([]string(nil), good...), "stray")
		}, false},
		{"argument_separator", func(_, _ string, good []string) []string {
			return append(append([]string(nil), good...), "--")
		}, false},
		{"wrong_case", func(stage, out string, _ []string) []string {
			return []string{"postgresql", "--Stage", stage, "--out", out}
		}, false},
		{"missing_stage", func(stage, out string, _ []string) []string {
			return []string{"postgresql", "--stage", filepath.Join(stage, "absent"), "--out", out}
		}, true},
		{"wrong_output_basename", func(stage, out string, _ []string) []string {
			return []string{"postgresql", "--stage", stage, "--out", out + ".other"}
		}, true},
		{"no_arguments", func(_, _ string, _ []string) []string { return nil }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			stage, out := commandFixture(t)
			good := []string{"postgresql", "--stage", stage, "--out", out}
			args := row.args(stage, out, good)
			switch row.name {
			case "unknown_subcommand_postgresql_only", "missing_operation", "no_arguments":
				var stderr bytes.Buffer
				if run(args, &stderr) != 1 || stderr.String() != "component-release: unknown operation refused\n" {
					t.Fatal("expected unknown operation refusal")
				}
			default:
				assertCommandRefused(t, args)
			}
			assertEmptyCommandDestination(t, out)
			if _, _, ok := postgresqlArgs(args); ok != row.parsed {
				t.Fatal("command flag parsing did not match the refusal fixture")
			}
		})
	}

	t.Run("occupied_destination", func(t *testing.T) {
		stage, out := commandFixture(t)
		good := []string{"postgresql", "--stage", stage, "--out", out}
		commandFileCheck(t, os.WriteFile(out, []byte("existing"), 0o640))
		before, err := os.Lstat(out)
		commandFileCheck(t, err)
		assertCommandRefused(t, good)
		after, err := os.Lstat(out)
		commandFileCheck(t, err)
		raw, err := os.ReadFile(out)
		commandFileCheck(t, err)
		entries, err := os.ReadDir(filepath.Dir(out))
		if err != nil || len(entries) != 1 || !os.SameFile(before, after) ||
			before.Mode() != after.Mode() || string(raw) != "existing" {
			t.Fatal("refused command altered occupied destination")
		}
	})

	t.Run("program_not_elf", func(t *testing.T) {
		stage, out := commandStage(t, func(program string) string {
			if program == "postgres" {
				return "#!/bin/sh\nexec true\n"
			}
			return commandProgram(t, program)
		})
		assertCommandRefused(t, []string{"postgresql", "--stage", stage, "--out", out})
		assertEmptyCommandDestination(t, out)
	})
}

func assertEmptyCommandDestination(t *testing.T, out string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(out))
	if err != nil || len(entries) != 0 {
		t.Fatal("refused command changed destination directory")
	}
}

func assertCommandRefused(t *testing.T, args []string) {
	t.Helper()
	var stderr bytes.Buffer
	if run(args, &stderr) != 1 || stderr.String() != "component-release: postgresql operation refused\n" {
		t.Fatal("expected fixed value-free refusal")
	}
}

func commandFileCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal("command fixture filesystem operation failed")
	}
}

// commandELF builds an x86-64 shared object with the bundled runpath.
func commandELF(t *testing.T, soname string, needed ...string) string {
	t.Helper()
	raw, err := elffixture.Build(elffixture.Spec{Class: elf.ELFCLASS64, Data: elf.ELFDATA2LSB, Machine: elf.EM_X86_64,
		Type: elf.ET_DYN, Needed: needed, Soname: soname, Runpath: []string{"$ORIGIN/../lib"}})
	commandFileCheck(t, err)
	return string(raw)
}

// commandProgramNeeds gives every program its own needed list, so no two
// program members share bytes.
var commandProgramNeeds = map[string][]string{
	"createdb":       {"libpq.so.5", "libc.so.6", "libm.so.6"},
	"initdb":         {"libpq.so.5", "libm.so.6", "libc.so.6"},
	"pg_controldata": {"libc.so.6"},
	"pg_ctl":         {"libpq.so.5", "libpthread.so.0", "libc.so.6"},
	"postgres":       {"libpq.so.5", "libc.so.6"},
	"psql":           {"libpq.so.5", "libdl.so.2", "librt.so.1", "libc.so.6"},
}

func commandProgram(t *testing.T, program string) string {
	t.Helper()
	needed, ok := commandProgramNeeds[program]
	if !ok {
		t.Fatal("command fixture program has no needed list")
	}
	return commandELF(t, "", needed...)
}

func commandFixture(t *testing.T) (stage, out string) {
	t.Helper()
	return commandStage(t, func(program string) string { return commandProgram(t, program) })
}

// TestCommandFixtureMemberBytes keeps every program member's bytes its own,
// so a change that exchanges two programs' bytes cannot pass the command's
// success row unseen. The two libpq names keep equal bytes for their alias.
func TestCommandFixtureMemberBytes(t *testing.T) {
	stage, _ := commandFixture(t)
	read := func(name string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(stage, "members", filepath.FromSlash(name)))
		commandFileCheck(t, err)
		return string(raw)
	}
	seen := make(map[string]string, len(commandProgramNeeds))
	for program := range commandProgramNeeds {
		content := read("postgresql/bin/" + program)
		if other, shared := seen[content]; shared {
			t.Fatalf("programs %s and %s share bytes", other, program)
		}
		seen[content] = program
	}
	if len(seen) != 6 || read("postgresql/lib/libpq.so.5") != read("postgresql/lib/libpq.so.5.16") {
		t.Fatal("command fixture program census or libpq alias bytes changed")
	}
}

func commandStage(t *testing.T, program func(name string) string) (stage, out string) {
	t.Helper()
	root := t.TempDir()
	stage = filepath.Join(root, "stage with a space")
	dir := filepath.Join(root, "output")
	out = filepath.Join(dir, "postgresql-16.16-linux-amd64.zip")
	commandFileCheck(t, os.Mkdir(dir, 0o700))
	members := make([]map[string]any, 0, 83)
	var notices []string
	add := func(path, mode, payload string, perm fs.FileMode) {
		t.Helper()
		source := "members/" + path
		p := filepath.Join(stage, filepath.FromSlash(source))
		commandFileCheck(t, os.MkdirAll(filepath.Dir(p), 0o700))
		commandFileCheck(t, os.WriteFile(p, []byte(payload), perm))
		commandFileCheck(t, os.Chmod(p, perm))
		members = append(members, map[string]any{"path": path, "source": source, "mode": mode,
			"size": len(payload), "sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(payload)))})
	}
	for _, file := range []string{"createdb", "initdb", "pg_controldata", "pg_ctl", "postgres", "psql"} {
		add("postgresql/bin/"+file, "0755", program(file), 0o755)
	}
	libpq := commandELF(t, "libpq.so.5", "libc.so.6")
	add("postgresql/lib/libpq.so.5", "0755", libpq, 0o755)
	add("postgresql/lib/libpq.so.5.16", "0755", libpq, 0o755)
	add("postgresql/lib/libpqwalreceiver.so", "0755", commandELF(t, "libpqwalreceiver.so", "libpq.so.5", "libc.so.6"), 0o755)
	add("postgresql/share/postgres.bki", "0644", "catalog", 0o644)
	add("postgresql/share/timezone/UTC", "0644", "timezone", 0o644)
	for _, file := range strings.Fields(commandNotices) {
		name := "postgresql/share/licenses/" + file
		add(name, "0644", "synthetic notice", 0o644)
		notices = append(notices, name)
	}
	raw, err := json.Marshal(map[string]any{
		"role": "postgresql", "major": 16, "minor": 16,
		"target":  map[string]string{"goos": "linux", "goarch": "amd64", "libc_floor": "glibc-2.35"},
		"members": members, "notices": notices,
		"aliases": []map[string]string{{"path": "postgresql/lib/libpq.so.5", "target": "postgresql/lib/libpq.so.5.16"}},
	})
	commandFileCheck(t, err)
	commandFileCheck(t, os.WriteFile(filepath.Join(stage, "stage.json"), raw, 0o600))
	return stage, out
}

const commandNotices = `
COPYRIGHT
src/backend/bootstrap/bootparse.c
src/backend/bootstrap/bootparse.h
src/backend/lib/hyperloglog.c
src/backend/lib/rbtree.c
src/backend/optimizer/geqo/geqo_copy.c
src/backend/regex/COPYRIGHT
src/backend/regex/regc_color.c
src/backend/regex/regc_cvec.c
src/backend/regex/regc_lex.c
src/backend/regex/regc_locale.c
src/backend/regex/regc_nfa.c
src/backend/regex/regcomp.c
src/backend/regex/rege_dfa.c
src/backend/regex/regerror.c
src/backend/regex/regexec.c
src/backend/regex/regfree.c
src/backend/snowball/README
src/backend/utils/adt/cash.c
src/backend/utils/adt/geo_ops.c
src/backend/utils/adt/inet_cidr_ntop.c
src/backend/utils/adt/inet_net_pton.c
src/backend/utils/adt/like_match.c
src/backend/utils/adt/numutils.c
src/backend/utils/hash/dynahash.c
src/backend/utils/mb/README
src/backend/utils/mb/Unicode/euc-jis-2004-std.txt
src/backend/utils/mb/Unicode/sjis-0213-2004-std.txt
src/backend/utils/mb/conversion_procs/README.euc_jp
src/backend/utils/mb/conversion_procs/euc_tw_and_big5/big5.c
src/backend/utils/mb/wstrcmp.c
src/backend/utils/mb/wstrncmp.c
src/bin/pg_controldata/pg_controldata.c
src/common/d2s.c
src/common/d2s_full_table.h
src/common/d2s_intrinsics.h
src/common/f2s.c
src/common/hashfn.c
src/common/md5.c
src/common/md5_int.h
src/common/ryu_common.h
src/common/sha2.c
src/common/sha2_int.h
src/common/unicode/README
src/common/wchar.c
src/include/common/shortest_dec.h
src/include/lib/sort_template.h
src/include/regex/regcustom.h
src/include/regex/regex.h
src/include/regex/regguts.h
src/port/bsearch_arg.c
src/port/getopt.c
src/port/getopt_long.c
src/port/inet_aton.c
src/port/inet_net_ntop.c
src/port/mkdtemp.c
src/port/pgmkdirp.c
src/port/pqsignal.c
src/port/snprintf.c
src/port/strlcat.c
src/port/timingsafe_bcmp.c
src/timezone/README
src/timezone/data/tzdata.zi
src/timezone/localtime.c
src/timezone/private.h
src/timezone/strftime.c
src/timezone/tzfile.h
src/timezone/tznames/README
src/timezone/zic.c
third-party/boost-1.0/LICENSE_1_0.txt
third-party/icu-79.1/LICENSE
third-party/snowball-2.2.0/COPYING
`
