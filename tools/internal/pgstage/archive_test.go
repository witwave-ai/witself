package pgstage

import (
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/tools/internal/elffixture"
)

type archiveFixture struct {
	root     string
	stage    string
	out      string
	mapping  stageMapping
	contents map[string]string
}

// linkedSpec describes an x86-64 little-endian ELF member with the one
// approved runpath.
func linkedSpec(kind elf.Type, soname string, needed ...string) elffixture.Spec {
	return elffixture.Spec{Class: elf.ELFCLASS64, Data: elf.ELFDATA2LSB, Machine: elf.EM_X86_64, Type: kind,
		Needed: needed, Soname: soname, Runpath: []string{requiredRunpath}}
}

// fixtureProgramNeeds gives every program its own needed list, so no two
// program members share bytes. postgres keeps the list fixtureProgram names.
var fixtureProgramNeeds = map[string][]string{
	"createdb":       {"libpq.so.5", "libc.so.6", "libm.so.6"},
	"initdb":         {"libpq.so.5", "libm.so.6", "libc.so.6"},
	"pg_controldata": {"libc.so.6"},
	"pg_ctl":         {"libpq.so.5", "libpthread.so.0", "libc.so.6"},
	"postgres":       {"libpq.so.5", "libc.so.6"},
	"psql":           {"libpq.so.5", "libdl.so.2", "librt.so.1", "libc.so.6"},
}

func fixtureProgramFor(program string) elffixture.Spec {
	return linkedSpec(elf.ET_DYN, "", slices.Clone(fixtureProgramNeeds[program])...)
}

func fixtureProgram() elffixture.Spec { return fixtureProgramFor("postgres") }

func fixtureLibrary() elffixture.Spec { return linkedSpec(elf.ET_DYN, "libpq.so.5", "libc.so.6") }

func fixtureReceiver() elffixture.Spec {
	return linkedSpec(elf.ET_DYN, "libpqwalreceiver.so", "libpq.so.5", "libc.so.6")
}

func elfMember(t *testing.T, spec elffixture.Spec) string {
	t.Helper()
	raw, err := elffixture.Build(spec)
	if err != nil {
		t.Fatal("build ELF fixture")
	}
	return string(raw)
}

func stageAssemblyHost() bool {
	return runtime.GOOS == "linux" && runtime.GOARCH == "amd64"
}

func archiveFixtureFor(t *testing.T) archiveFixture {
	t.Helper()
	root := t.TempDir()
	f := archiveFixture{
		root: root, stage: filepath.Join(root, "stage tree"),
		out: filepath.Join(root, "output", archiveName),
		mapping: stageMapping{Role: "postgresql", Major: 16, Minor: 16,
			Target: stageTarget{Goos: "linux", Goarch: "amd64", LibcFloor: "glibc-2.35"},
			Aliases: []stageAlias{
				{Path: "postgresql/lib/libpq.so.5", Target: "postgresql/lib/libpq.so.5.16"},
				{Path: "postgresql/share/timezone/GMT", Target: "postgresql/share/timezone/UTC"},
			}},
		contents: make(map[string]string),
	}
	mustArchiveMkdir(t, f.stage)
	mustArchiveMkdir(t, filepath.Dir(f.out))
	for _, program := range programs {
		f.add(t, "postgresql/bin/"+program, "0755", elfMember(t, fixtureProgramFor(program)))
	}
	f.add(t, "postgresql/lib/libpq.so.5", "0755", elfMember(t, fixtureLibrary()))
	f.add(t, "postgresql/lib/libpq.so.5.16", "0755", elfMember(t, fixtureLibrary()))
	f.add(t, "postgresql/lib/libpqwalreceiver.so", "0755", elfMember(t, fixtureReceiver()))
	f.add(t, "postgresql/share/postgres.bki", "0644", "catalog")
	f.add(t, "postgresql/share/timezone/GMT", "0644", "timezone")
	f.add(t, "postgresql/share/timezone/UTC", "0644", "timezone")
	f.add(t, "postgresql/share/timezone/other", "0644", "different timezone")
	for _, name := range approvedStageNotices {
		name = "postgresql/share/licenses/" + name
		f.mapping.Notices = append(f.mapping.Notices, name)
		f.add(t, name, "0644", "notice "+name)
	}
	f.writeMapping(t)
	return f
}

func (f *archiveFixture) add(t *testing.T, name, mode, content string) {
	t.Helper()
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	row := stageMember{Path: name, Source: "members/" + name, Mode: mode, Size: uint64(len(content)), SHA256: sum}
	f.mapping.Members = append(f.mapping.Members, row)
	filename := filepath.Join(f.stage, filepath.FromSlash(row.Source))
	mustArchiveMkdir(t, filepath.Dir(filename))
	perm, err := strconv.ParseUint(mode, 8, 32)
	if err != nil {
		t.Fatal("fixture mode")
	}
	mustArchiveWrite(t, filename, []byte(content), fs.FileMode(perm))
	f.contents[name] = content
}

func (f archiveFixture) manifest() string { return filepath.Join(f.stage, "stage.json") }

func (f archiveFixture) writeMapping(t *testing.T) {
	t.Helper()
	raw, err := json.Marshal(f.mapping)
	if err != nil {
		t.Fatal("encode fixture mapping")
	}
	mustArchiveWrite(t, f.manifest(), raw, 0o600)
}

func mustArchiveMkdir(t *testing.T, name string) {
	t.Helper()
	if err := os.MkdirAll(name, 0o700); err != nil {
		t.Fatal("create fixture directory")
	}
}

func mustArchiveWrite(t *testing.T, name string, raw []byte, mode fs.FileMode) {
	t.Helper()
	if err := os.WriteFile(name, raw, mode); err != nil {
		t.Fatal("write fixture file")
	}
	if err := os.Chmod(name, mode); err != nil {
		t.Fatal("set fixture mode")
	}
}

func mustArchiveRead(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal("read fixture file")
	}
	return raw
}

func expectArchiveRefusal(t *testing.T, f archiveFixture, check string) {
	t.Helper()
	if !stageAssemblyHost() {
		check = "archive publication refused"
	}
	wantError(t, "named stage check", PackagePostgresql(t.Context(), f.stage, f.out), check)
	requireArchiveDirectory(t, filepath.Dir(f.out), nil)
}

func expectMappingRefusal(t *testing.T, f archiveFixture, check string) {
	t.Helper()
	expectArchiveRefusal(t, f, check)
	mapping, err := decodeStageMapping(mustArchiveRead(t, f.manifest()))
	if err == nil {
		_, err = validateStageMapping(mapping)
	}
	wantError(t, "named mapping check", err, check)
}

func requireArchiveDirectory(t *testing.T, directory string, want []string) {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal("output directory read")
	}
	seen := make([]string, 0, len(entries))
	for _, entry := range entries {
		seen = append(seen, entry.Name())
	}
	if !slices.Equal(seen, want) {
		t.Fatal("output directory changed unexpectedly")
	}
}

func TestPostgres16StageMapping(t *testing.T) {
	t.Run("alias_unequal_content", func(t *testing.T) {
		f := archiveFixtureFor(t)
		f.mapping.Aliases[1].Target = "postgresql/share/timezone/other"
		f.writeMapping(t)
		expectMappingRefusal(t, f, "unapproved alias mapping")
	})
	t.Run("digest_drift", func(t *testing.T) {
		f := archiveFixtureFor(t)
		var filename = filepath.Join(f.stage, filepath.FromSlash(f.mapping.Members[0].Source))
		drifted := mustArchiveRead(t, filename)
		drifted[len(drifted)-1] ^= 1
		mustArchiveWrite(t, filename, drifted, 0o755)
		expectArchiveRefusal(t, f, "stage member digest")
	})

	for _, row := range []struct {
		name, want string
		change     func(*stageMapping)
	}{
		{"role", "stage role or version", func(s *stageMapping) { s.Role = "server" }},
		{"major", "stage role or version", func(s *stageMapping) { s.Major++ }},
		{"minor", "stage role or version", func(s *stageMapping) { s.Minor++ }},
		{"goos", "stage target", func(s *stageMapping) { s.Target.Goos = "darwin" }},
		{"goarch", "stage target", func(s *stageMapping) { s.Target.Goarch = "arm64" }},
		{"libc_floor", "stage target", func(s *stageMapping) { s.Target.LibcFloor = "glibc-2.39" }},
		{"path", "stage member mapping", func(s *stageMapping) { s.Members[0].Path = "postgresql/bin/../createdb" }},
		{"absolute_path", "stage member mapping", func(s *stageMapping) { s.Members[0].Path = "/postgresql/bin/createdb" }},
		{"unapproved_program", "stage member mapping", func(s *stageMapping) {
			s.Members[0].Path, s.Members[0].Source = "postgresql/bin/arbitrary", "members/postgresql/bin/arbitrary"
		}},
		{"source", "stage member mapping", func(s *stageMapping) { s.Members[0].Source = "stage/postgresql/bin/createdb" }},
		{"source_escape", "stage member mapping", func(s *stageMapping) { s.Members[0].Source = "members/../stage.json" }},
		{"mode", "stage member mode", func(s *stageMapping) { s.Members[0].Mode = "0644" }},
		{"mode_escalation", "stage member mode", func(s *stageMapping) { s.Members[9].Mode = "0755" }},
		{"size", "stage member size", func(s *stageMapping) { s.Members[0].Size++ }},
		{"digest_spelling", "stage member digest", func(s *stageMapping) { s.Members[0].SHA256 = strings.Repeat("A", 64) }},
		{"duplicate_member", "stage member mapping", func(s *stageMapping) { s.Members = append(s.Members, s.Members[0]) }},
		{"missing_program", "missing program", func(s *stageMapping) { s.Members = s.Members[1:] }},
		{"missing_alias_target", "stage alias mapping", func(s *stageMapping) { s.Aliases[1].Target = "postgresql/share/timezone/missing" }},
		{"missing_alias_member", "stage alias mapping", func(s *stageMapping) { s.Aliases[1].Path = "postgresql/share/timezone/missing" }},
		{"alias_escape", "stage alias mapping", func(s *stageMapping) { s.Aliases[1].Target = "../UTC" }},
		{"alias_cycle", "stage alias mapping", func(s *stageMapping) {
			s.Aliases = append(s.Aliases, stageAlias{Path: s.Aliases[1].Target, Target: s.Aliases[1].Path})
		}},
		{"alias_self", "stage alias mapping", func(s *stageMapping) { s.Aliases[1].Target = s.Aliases[1].Path }},
		{"alias_duplicate", "stage alias mapping", func(s *stageMapping) { s.Aliases = append(s.Aliases, s.Aliases[1]) }},
		{"alias_wrong_role", "unapproved alias mapping", func(s *stageMapping) {
			s.Aliases = append(s.Aliases, stageAlias{Path: s.Members[1].Path, Target: s.Members[2].Path})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := archiveFixtureFor(t)
			row.change(&f.mapping)
			f.writeMapping(t)
			if row.name == "size" {
				_, err := validateStageMapping(f.mapping)
				mustArchiveFS(t, err)
				expectArchiveRefusal(t, f, row.want)
			} else {
				expectMappingRefusal(t, f, row.want)
			}
		})
	}

	// The createdb member's anchor carries its size, computed from its own
	// fixture description.
	createdb := `"source":"members/postgresql/bin/createdb","mode":"0755",`
	createdbSize := `"size":` + strconv.Itoa(len(elfMember(t, fixtureProgramFor("createdb")))) + `,`
	for _, row := range []struct{ name, old, replacement string }{
		{"unknown_top", `"role":"postgresql"`, `"proof":"postgresql","role":"postgresql"`},
		{"duplicate_top", `"role":"postgresql"`, `"role":"postgresql","role":"postgresql"`},
		{"missing_top", `"role":"postgresql",`, ""},
		{"unknown_target", `"goos":"linux"`, `"build_host":"linux","goos":"linux"`},
		{"duplicate_target", `"goos":"linux"`, `"goos":"linux","goos":"linux"`},
		{"missing_target_field", `"goos":"linux",`, ""},
		{"null_target", `"target":`, "null"},
		{"unknown_member", `"source":"members/postgresql/bin/createdb"`, `"source_metadata":"unused","source":"members/postgresql/bin/createdb"`},
		{"duplicate_member_field", `"source":"members/postgresql/bin/createdb"`, `"source":"members/postgresql/bin/createdb","source":"members/postgresql/bin/createdb"`},
		{"missing_member_field", createdb + createdbSize, createdb},
		{"unknown_alias", `"target":"postgresql/lib/libpq.so.5.16"`, `"kind":"hardlink","target":"postgresql/lib/libpq.so.5.16"`},
		{"duplicate_alias_field", `"target":"postgresql/lib/libpq.so.5.16"`, `"target":"postgresql/lib/libpq.so.5.16","target":"postgresql/lib/libpq.so.5.16"`},
		{"missing_alias_field", `,"target":"postgresql/lib/libpq.so.5.16"`, ""},
		{"integer_fraction", `"major":16`, `"major":16.0`},
		{"integer_exponent", `"major":16`, `"major":16e0`},
		{"integer_string", `"minor":16`, `"minor":"16"`},
		{"integer_negative", createdb + createdbSize, createdb + `"size":-1,`},
		{"integer_leading_zero", createdb + createdbSize, createdb + `"size":0` + strings.TrimPrefix(createdbSize, `"size":`)},
		{"integer_overflow", createdb + createdbSize, createdb + `"size":18446744073709551616,`},
		{"null_list", `"aliases":`, "null"},
		{"null_string", `"role":"postgresql"`, `"role":null`},
		{"non_utf8", `"role":"postgresql"`, "\"role\":\"\xff\""},
		{"unpaired_surrogate", `"role":"postgresql"`, `"role":"\ud800"`},
		{"concatenated_objects", "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := archiveFixtureFor(t)
			raw := string(mustArchiveRead(t, f.manifest()))
			mapping, err := decodeStageMapping([]byte(raw))
			mustArchiveFS(t, err)
			_, err = validateStageMapping(mapping)
			mustArchiveFS(t, err)

			old, replacement := row.old, row.replacement
			if row.name == "null_target" || row.name == "null_list" {
				var fields map[string]json.RawMessage
				mustArchiveFS(t, json.Unmarshal([]byte(raw), &fields))
				key := "target"
				if row.name == "null_list" {
					key = "aliases"
				}
				if len(fields[key]) == 0 {
					t.Fatal("null fixture value missing")
				}
				old += string(fields[key])
				replacement = row.old + replacement
			}
			changed := raw + raw
			if row.name != "concatenated_objects" {
				if strings.Count(raw, old) != 1 {
					t.Fatal("mutation fixture anchor is not unique")
				}
				changed = strings.Replace(raw, old, replacement, 1)
			}
			validJSON := row.name != "concatenated_objects" && row.name != "integer_leading_zero"
			if changed == raw || json.Valid([]byte(changed)) != validJSON ||
				utf8.ValidString(changed) != (row.name != "non_utf8") {
				t.Fatal("mutation fixture shape differs from the intended fault")
			}
			mustArchiveWrite(t, f.manifest(), []byte(changed), 0o600)
			expectMappingRefusal(t, f, "stage JSON shape")
		})
	}

	for _, row := range []struct {
		name, want string
		change     func(*testing.T, archiveFixture, string)
	}{
		{"extra_file", "closed stage tree", func(t *testing.T, f archiveFixture, _ string) {
			mustArchiveWrite(t, filepath.Join(f.stage, "extra"), nil, 0o600)
		}},
		{"extra_directory", "closed stage tree", func(t *testing.T, f archiveFixture, _ string) {
			mustArchiveMkdir(t, filepath.Join(f.stage, "members", "absent"))
		}},
		{"missing_file", "closed stage tree", func(t *testing.T, _ archiveFixture, file string) { mustArchiveFS(t, os.Remove(file)) }},
		{"filesystem_mode", "stage member mode", func(t *testing.T, _ archiveFixture, file string) { mustArchiveFS(t, os.Chmod(file, 0o644)) }},
		{"filesystem_size", "stage member size", func(t *testing.T, _ archiveFixture, file string) { mustArchiveWrite(t, file, nil, 0o755) }},
		{"hardlink_to_input", "stage object identity", func(t *testing.T, f archiveFixture, file string) {
			mustArchiveFS(t, os.Link(file, filepath.Join(f.root, "linked")))
		}},
		{"member_symlink", "stage object identity", func(t *testing.T, f archiveFixture, file string) {
			other := filepath.Join(f.root, "original")
			mustArchiveFS(t, os.Rename(file, other))
			mustArchiveFS(t, os.Symlink(other, file))
		}},
		{"stage_root_symlink", "closed stage tree", func(t *testing.T, f archiveFixture, _ string) {
			other := filepath.Join(f.root, "real stage")
			mustArchiveFS(t, os.Rename(f.stage, other))
			mustArchiveFS(t, os.Symlink(other, f.stage))
		}},
		{"ancestor_symlink", "closed stage tree", func(t *testing.T, f archiveFixture, _ string) {
			dir := filepath.Join(f.stage, "members")
			other := filepath.Join(f.root, "real members")
			mustArchiveFS(t, os.Rename(dir, other))
			mustArchiveFS(t, os.Symlink(other, dir))
		}},
		{"alias_is_filesystem_link", "stage object identity", func(t *testing.T, f archiveFixture, _ string) {
			alias := f.mapping.Aliases[0]
			dir := filepath.Join(f.stage, "members")
			first, second := filepath.Join(dir, alias.Path), filepath.Join(dir, alias.Target)
			mustArchiveFS(t, os.Remove(first))
			mustArchiveFS(t, os.Link(second, first))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := archiveFixtureFor(t)
			switch row.name {
			case "hardlink_to_input", "member_symlink", "stage_root_symlink", "ancestor_symlink", "alias_is_filesystem_link":
				if !stageAssemblyHost() {
					expectArchiveRefusal(t, f, row.want)
					return
				}
			}
			row.change(t, f, filepath.Join(f.stage, filepath.FromSlash(f.mapping.Members[0].Source)))
			expectArchiveRefusal(t, f, row.want)
		})
	}
}

func mustArchiveFS(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal("fixture filesystem operation failed")
	}
}

func TestLibpqFileTracksMajor(t *testing.T) {
	if libpqFile("16.17") != "postgresql/lib/libpq.so.5.16" || stageMemberRole("postgresql/lib/libpq.so.5.17") != "" {
		t.Fatal("libpq file must follow the major release")
	}
}

func TestPostgres16RequiredNotices(t *testing.T) {
	f := archiveFixtureFor(t)
	required := slices.Clone(f.mapping.Notices)
	sum := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(required, "\n")+"\n")))
	if len(required) != 72 || !strings.HasPrefix(sum, "09df55bc84c5") ||
		!slices.Contains(required, "postgresql/share/licenses/COPYRIGHT") || !slices.Contains(required, snowballNoticeMember) {
		t.Fatal("approved notice census or fingerprint changed")
	}
	checkJointOmission := func(t *testing.T, omitted string) {
		t.Helper()
		f := archiveFixtureFor(t)
		baselineMembers := len(f.mapping.Members)
		f.mapping.Notices = slices.DeleteFunc(f.mapping.Notices, func(name string) bool { return name == omitted })
		f.mapping.Members = slices.DeleteFunc(f.mapping.Members, func(row stageMember) bool { return row.Path == omitted })
		if len(f.mapping.Notices) != len(required)-1 || len(f.mapping.Members) != baselineMembers-1 {
			t.Fatal("joint omission did not remove exactly one notice and member")
		}
		file := filepath.Join(f.stage, "members", filepath.FromSlash(omitted))
		mustArchiveFS(t, os.Remove(file))
		dir := filepath.Dir(file)
		for dir != filepath.Join(f.stage, "members", "postgresql", "share", "licenses") {
			rows, err := os.ReadDir(dir)
			mustArchiveFS(t, err)
			if len(rows) != 0 {
				break
			}
			mustArchiveFS(t, os.Remove(dir))
			dir = filepath.Dir(dir)
		}
		f.writeMapping(t)
		expectMappingRefusal(t, f, "required notice set")
	}
	// Keep the independent Snowball refusal first for the omission control.
	t.Run("omitted_from_list_mapping_and_stage", func(t *testing.T) {
		checkJointOmission(t, snowballNoticeMember)
	})
	for i, name := range required {
		t.Run(fmt.Sprintf("omit_%02d", i+1), func(t *testing.T) {
			f := archiveFixtureFor(t)
			f.mapping.Notices = slices.DeleteFunc(f.mapping.Notices, func(candidate string) bool { return candidate == name })
			if len(f.mapping.Notices) != len(required)-1 {
				t.Fatal("declaration omission did not remove exactly one notice")
			}
			f.writeMapping(t)
			expectMappingRefusal(t, f, "required notice set")
		})
		if name != snowballNoticeMember {
			t.Run(fmt.Sprintf("omit_joint_%02d", i+1), func(t *testing.T) {
				checkJointOmission(t, name)
			})
		}
	}
	t.Run("duplicate", func(t *testing.T) {
		f.mapping.Notices = append(slices.Clone(required[:len(required)-1]), required[0])
		f.writeMapping(t)
		expectMappingRefusal(t, f, "required notice set")
	})
	t.Run("extra_materialized_notice", func(t *testing.T) {
		f := archiveFixtureFor(t)
		f.add(t, "postgresql/share/licenses/unapproved/COPYING", "0644", "synthetic notice")
		f.writeMapping(t)
		expectMappingRefusal(t, f, "required notice set")
	})
}

func TestPostgres16ArchivePublication(t *testing.T) {
	t.Run("inspected_round_trip", func(t *testing.T) {
		f := archiveFixtureFor(t)
		if !stageAssemblyHost() {
			expectArchiveRefusal(t, f, "archive publication refused")
			return
		}
		checkStageRoundTrip(t, f)
	})
	t.Run("occupied_destination", func(t *testing.T) {
		f := archiveFixtureFor(t)
		mustArchiveWrite(t, f.out, []byte("existing archive"), 0o640)
		before, err := os.Lstat(f.out)
		mustArchiveFS(t, err)
		wantError(t, "occupied destination", PackagePostgresql(t.Context(), f.stage, f.out), "archive publication refused")
		checkOccupiedArchive(t, f.out, before, "existing archive")
	})
	t.Run("occupied_symlink", func(t *testing.T) {
		f := archiveFixtureFor(t)
		if !stageAssemblyHost() {
			expectArchiveRefusal(t, f, "archive publication refused")
			return
		}
		target := filepath.Join(f.root, "target")
		mustArchiveWrite(t, target, []byte("untouched"), 0o640)
		before, err := os.Lstat(target)
		mustArchiveFS(t, err)
		mustArchiveFS(t, os.Symlink(target, f.out))
		held, err := os.Lstat(f.out)
		mustArchiveFS(t, err)
		wantError(t, "occupied linked destination", PackagePostgresql(t.Context(), f.stage, f.out), "archive publication refused")
		after, err := os.Lstat(f.out)
		mustArchiveFS(t, err)
		if !os.SameFile(held, after) || after.Mode()&os.ModeSymlink == 0 {
			t.Fatal("occupied destination link changed")
		}
		checkOccupiedArchive(t, target, before, "untouched")
		requireArchiveDirectory(t, filepath.Dir(f.out), []string{archiveName})
	})
	t.Run("output_parent_alias", func(t *testing.T) {
		f := archiveFixtureFor(t)
		if !stageAssemblyHost() {
			expectArchiveRefusal(t, f, "archive publication refused")
			return
		}
		alias := filepath.Join(f.root, "alias")
		mustArchiveFS(t, os.Symlink(filepath.Dir(f.out), alias))
		wantError(t, "linked destination parent", PackagePostgresql(t.Context(), f.stage, filepath.Join(alias, archiveName)), "archive publication refused")
		requireArchiveDirectory(t, filepath.Dir(f.out), nil)
	})
	t.Run("wrong_output_name", func(t *testing.T) {
		f := archiveFixtureFor(t)
		wantError(t, "noncanonical archive name", PackagePostgresql(t.Context(), f.stage, filepath.Join(filepath.Dir(f.out), "postgresql.zip")), "archive publication refused")
		requireArchiveDirectory(t, filepath.Dir(f.out), nil)
	})
	t.Run("destination_inside_input", func(t *testing.T) {
		f := archiveFixtureFor(t)
		wantError(t, "destination inside stage", PackagePostgresql(t.Context(), f.stage, filepath.Join(f.stage, archiveName)), "archive publication refused")
		requireArchiveDirectory(t, f.stage, []string{"members", "stage.json"})
	})
	t.Run("publication_race", func(t *testing.T) {
		f := archiveFixtureFor(t)
		if !stageAssemblyHost() {
			expectArchiveRefusal(t, f, "archive publication refused")
			return
		}
		raw, inv := checkStageRoundTrip(t, f)
		mustArchiveFS(t, os.Remove(f.out))
		dir := filepath.Dir(f.out)
		parent, err := openStageDirectory(dir)
		mustArchiveFS(t, err)
		defer closeStageFile(parent)
		var competitor fs.FileInfo
		err = publishStageArchive(t.Context(), parent, dir, raw, inv, func() error {
			mustArchiveWrite(t, f.out, []byte("competing archive"), 0o640)
			var err error
			competitor, err = os.Lstat(f.out)
			return err
		})
		wantError(t, "competing destination", err, "archive publication refused")
		checkOccupiedArchive(t, f.out, competitor, "competing archive")
	})
	t.Run("same_bytes_new_identity", func(t *testing.T) {
		f := archiveFixtureFor(t)
		if !stageAssemblyHost() {
			expectArchiveRefusal(t, f, "archive publication refused")
			return
		}
		inv, err := validateStageMapping(f.mapping)
		mustArchiveFS(t, err)
		dir, err := openStageDirectory(f.stage)
		mustArchiveFS(t, err)
		defer closeStageFile(dir)
		before, _, err := checkStageTree(t.Context(), dir, inv, nil)
		mustArchiveFS(t, err)
		member := filepath.Join(f.stage, f.mapping.Members[0].Source)
		raw := mustArchiveRead(t, member)
		replacement := filepath.Join(f.root, "replacement")
		mustArchiveWrite(t, replacement, raw, 0o755)
		mustArchiveFS(t, os.Rename(replacement, member))
		_, _, err = checkStageTree(t.Context(), dir, inv, &before)
		wantError(t, "identical bytes cannot replace an input object", err, "stage object identity")
		requireArchiveDirectory(t, filepath.Dir(f.out), nil)
	})
	t.Run("short_and_failed_writes", func(t *testing.T) {
		for _, writer := range []io.Writer{fixtureWrite{1, nil}, fixtureWrite{0, io.ErrClosedPipe}} {
			if !errors.Is(writeStageBytes(writer, []byte("archive")), errArchivePublication) {
				t.Fatal("short or failed write was accepted")
			}
		}
	})
}

// TestPostgres16FixtureMemberBytes keeps every program member's bytes its own,
// so a change that exchanges two programs' bytes cannot pass the round trip
// unseen. The two libpq names keep equal bytes for their alias.
func TestPostgres16FixtureMemberBytes(t *testing.T) {
	f := archiveFixtureFor(t)
	seen := make(map[string]string, len(programs))
	for _, program := range programs {
		content, ok := f.contents["postgresql/bin/"+program]
		if !ok || len(fixtureProgramNeeds[program]) == 0 {
			t.Fatalf("program %s has no fixture description", program)
		}
		if other, shared := seen[content]; shared {
			t.Fatalf("programs %s and %s share bytes", other, program)
		}
		seen[content] = program
		if _, err := inspectELFData([]byte(content), programRole); err != nil {
			t.Fatalf("program %s is not a valid member: %v", program, err)
		}
	}
	if len(fixtureProgramNeeds) != len(programs) ||
		f.contents["postgresql/lib/libpq.so.5"] != f.contents["postgresql/lib/libpq.so.5.16"] {
		t.Fatal("fixture program census or libpq alias bytes changed")
	}
}

type fixtureWrite struct {
	n   int
	err error
}

func (f fixtureWrite) Write([]byte) (int, error) { return f.n, f.err }

func checkOccupiedArchive(t *testing.T, name string, before fs.FileInfo, content string) {
	t.Helper()
	after, err := os.Lstat(name)
	mustArchiveFS(t, err)
	if before == nil || !os.SameFile(before, after) || before.Mode() != after.Mode() ||
		string(mustArchiveRead(t, name)) != content {
		t.Fatal("destination object changed")
	}
	if filepath.Base(name) == archiveName {
		requireArchiveDirectory(t, filepath.Dir(name), []string{archiveName})
	}
}

func checkStageRoundTrip(t *testing.T, f archiveFixture) ([]byte, runtimeInventory) {
	t.Helper()
	if err := PackagePostgresql(t.Context(), f.stage, f.out); err != nil {
		t.Fatalf("round-trip publication failed: %v", err)
	}
	raw := mustArchiveRead(t, f.out)
	actual, entries, err := trust.InspectArchive(t.Context(), f.out, "zip")
	if err != nil || actual.Name != archiveName || actual.Size != uint64(len(raw)) ||
		actual.SHA256 != fmt.Sprintf("%x", sha256.Sum256(raw)) || len(entries) != len(f.mapping.Members) {
		t.Fatal("round-trip archive identity")
	}
	inv, err := validateStageMapping(f.mapping)
	mustArchiveFS(t, err)
	rows := slices.Clone(f.mapping.Members)
	slices.SortFunc(rows, func(a, b stageMember) int { return strings.Compare(a.Path, b.Path) })
	size := uint64(22)
	for i, row := range rows {
		want := trust.InventoryEntry{Path: row.Path, Size: row.Size, SHA256: row.SHA256, Mode: row.Mode, Executable: row.Mode == "0755"}
		if entries[i] != want {
			t.Fatalf("round-trip inventory row %d", i)
		}
		size += 92 + 2*uint64(len(row.Path)) + row.Size
	}
	if size != actual.Size {
		t.Fatal("round-trip stored ZIP size")
	}
	info, err := os.Lstat(f.out)
	mustArchiveFS(t, err)
	if !singleStageFile(info) || info.Mode() != 0o600 {
		t.Fatal("round-trip archive custody")
	}
	requireArchiveDirectory(t, filepath.Dir(f.out), []string{archiveName})
	return bytes.Clone(raw), inv
}

func TestPostgres16AliasRecordShape(t *testing.T) {
	const executable = `,"executable":false`
	for _, row := range []struct {
		name, field, replacement string
		materialized, encoding   bool
	}{
		{name: "source_missing_executable", field: executable},
		{name: "materialized_missing_executable", field: executable, materialized: true},
		{name: "missing_aliases", field: `"aliases":`, replacement: ""},
		{name: "missing_source", field: `"source":"stage/postgresql/share/timezone/GMT",`},
		{name: "missing_kind", field: `"kind":"hardlink",`},
		{name: "missing_target", field: `"target":"stage/postgresql/share/timezone/UTC",`},
		{name: "missing_target_member", field: `"target_member":"postgresql/share/timezone/UTC",`},
		{name: "missing_entry", field: `,"entry":`},
		{name: "missing_path", field: `"path":"postgresql/share/timezone/GMT",`},
		{name: "missing_zero_size", field: `"size":0,`},
		{name: "missing_sha256", field: `"sha256":`},
		{name: "missing_mode", field: `,"mode":"0644"`},
		{name: "null_aliases", field: `"aliases":`, replacement: `"aliases":null`},
		{name: "null_row", field: "row", replacement: "null"},
		{name: "null_entry", field: `,"entry":`, replacement: `,"entry":null`},
		{name: "null_string", field: `"kind":"hardlink"`, replacement: `"kind":null`},
		{name: "null_size", field: `"size":0`, replacement: `"size":null`},
		{name: "null_executable", field: executable, replacement: `,"executable":null`},
		{name: "bad_size_type", field: `"size":0`, replacement: `"size":"0"`},
		{name: "size_overflow", field: `"size":0`, replacement: `"size":18446744073709551616`},
		{name: "bad_executable_type", field: executable, replacement: `,"executable":0`},
		{name: "unknown_top", field: `"aliases":`, replacement: `"extra":0,"aliases":`},
		{name: "unknown_row", field: `"kind":"hardlink"`, replacement: `"kind":"hardlink","extra":0`},
		{name: "unknown_entry", field: executable, replacement: executable + `,"extra":0`},
		{name: "case_variant", field: executable, replacement: `,"Executable":false`},
		{name: "duplicate_top", field: `"aliases":`, replacement: `"aliases":[],"aliases":`, encoding: true},
		{name: "duplicate_row", field: `"kind":"hardlink"`, replacement: `"kind":"hardlink","kind":"hardlink"`, encoding: true},
		{name: "duplicate_entry", field: executable, replacement: executable + executable, encoding: true},
		{name: "escaped_duplicate_entry", field: executable, replacement: executable + `,"execut\u0061ble":false`, encoding: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, valid := aliasRecordFixture(t)
			changed := changeAliasRecord(t, valid, row.field, row.replacement)
			var decoded aliasRecord
			wantError(t, "alias record shape check", decoded.UnmarshalJSON(changed), "invalid alias record shape")
			if decoded.Aliases != nil {
				t.Fatal("partially decoded alias record")
			}
			name := "source-aliases.json"
			if row.materialized {
				name = "aliases.json"
			}
			mustArchiveWrite(t, filepath.Join(root, name), changed, 0o600)
			_, err := loadNativeInputs(root, phaseA)
			want := "invalid artifact record fields"
			if row.encoding {
				want = "invalid artifact record encoding"
			}
			wantError(t, "native alias record refusal", err, want)
		})
	}
	t.Run("complete_pair", func(t *testing.T) {
		root, _ := aliasRecordFixture(t)
		inputs, err := loadNativeInputs(root, phaseA)
		mustArchiveFS(t, err)
		if len(inputs.aliases) != 1 || inputs.aliases[0].Entry.Executable || inputs.aliases[0].Entry.Size != 0 {
			t.Fatal("complete zero-size non-executable alias changed")
		}
	})
	t.Run("complete_pair_disagrees", func(t *testing.T) {
		root, valid := aliasRecordFixture(t)
		changed := changeAliasRecord(t, valid, `"source":"stage/postgresql/share/timezone/GMT",`,
			`"source":"stage/postgresql/share/timezone/other",`)
		mustArchiveWrite(t, filepath.Join(root, "source-aliases.json"), changed, 0o600)
		_, err := loadNativeInputs(root, phaseA)
		wantError(t, "native alias agreement", err, "source and materialized alias row mismatch")
	})
}

func aliasRecordFixture(t *testing.T) (string, []byte) {
	t.Helper()
	root := guardRoot(t)
	catalog := []byte("catalog")
	inv := fixtureInventory(catalog)
	alias := fixtureMember("postgresql/share/timezone/GMT", timezoneRole, nil)
	inv.Members = append(inv.Members, alias)
	inv.Members = inv.ordered()
	writeFixtureTree(t, filepath.Join(root, "members"), inv, catalog)
	writeGuardRecord(t, root, artifactIndex, guardShape(phaseA))
	writeGuardRecord(t, root, "build.json", fixtureBuild())
	writeGuardRecord(t, root, "inventory.json", inv)
	target := "postgresql/share/timezone/UTC"
	record := aliasRecord{Aliases: []materializedAlias{{Source: alias.Source, Kind: "hardlink", Target: "stage/" + target,
		TargetMember: target, Entry: alias.Entry}}}
	raw, err := json.Marshal(record)
	mustArchiveFS(t, err)
	mustArchiveWrite(t, filepath.Join(root, "aliases.json"), raw, 0o600)
	mustArchiveWrite(t, filepath.Join(root, "source-aliases.json"), raw, 0o600)
	return root, raw
}

func changeAliasRecord(t *testing.T, raw []byte, field, replacement string) []byte {
	t.Helper()
	if field == "row" {
		field = string(raw[len(`{"aliases":[`) : len(raw)-len(`]}`)])
	}
	if field == `"aliases":` || field == `,"entry":` || field == `"sha256":` {
		if !strings.HasSuffix(replacement, ":") {
			var value json.RawMessage
			rest := bytes.SplitN(raw, []byte(field), 2)
			if len(rest) != 2 {
				t.Fatal("alias fixture is missing the field anchor")
			}
			mustArchiveFS(t, json.NewDecoder(bytes.NewReader(rest[1])).Decode(&value))
			field += string(value)
			if strings.HasPrefix(field, `"sha256":`) {
				field += ","
			}
		}
	}
	if bytes.Count(raw, []byte(field)) != 1 {
		t.Fatal("alias fixture does not have one field anchor")
	}
	changed := bytes.Replace(raw, []byte(field), []byte(replacement), 1)
	if bytes.Equal(raw, changed) || !json.Valid(changed) {
		t.Fatal("alias fixture did not produce one valid JSON fault")
	}
	return changed
}

func TestPostgres16ArchiveCustody(t *testing.T) {
	t.Run("candidate_rebound", func(t *testing.T) {
		var replacement, displaced string
		var replacementInfo, originalInfo fs.FileInfo
		var archive []byte
		f, ran := runArchiveCustody(t, func(f archiveFixture, scratch string, raw []byte) error {
			archive = raw
			replacement = filepath.Join(scratch, archiveName)
			displaced = filepath.Join(f.root, "displaced archive")
			originalInfo = archiveObject(t, replacement)
			mustArchiveFS(t, os.Rename(replacement, displaced))
			mustArchiveWrite(t, replacement, raw, 0o600)
			replacementInfo = archiveObject(t, replacement)
			return nil
		})
		if ran {
			checkCustodyFile(t, replacement, replacementInfo, archive)
			checkCustodyFile(t, displaced, originalInfo, archive)
			requireArchiveDirectory(t, filepath.Dir(replacement), []string{archiveName})
			requireArchiveDirectory(t, filepath.Dir(f.out), []string{filepath.Base(filepath.Dir(replacement))})
		}
	})
	t.Run("scratch_rebound", func(t *testing.T) {
		var replacement, displaced string
		var replacementInfo, originalInfo, markerInfo fs.FileInfo
		marker := []byte("unrelated contents")
		f, ran := runArchiveCustody(t, func(f archiveFixture, scratch string, _ []byte) error {
			replacement = scratch
			displaced = filepath.Join(f.root, "displaced directory")
			originalInfo = archiveObject(t, scratch)
			mustArchiveFS(t, os.Rename(scratch, displaced))
			mustArchiveMkdir(t, scratch)
			mustArchiveWrite(t, filepath.Join(scratch, "marker"), marker, 0o640)
			replacementInfo = archiveObject(t, scratch)
			markerInfo = archiveObject(t, filepath.Join(scratch, "marker"))
			return nil
		})
		if ran {
			checkCustodyObject(t, replacement, replacementInfo)
			checkCustodyObject(t, displaced, originalInfo)
			checkCustodyFile(t, filepath.Join(replacement, "marker"), markerInfo, marker)
			requireArchiveDirectory(t, replacement, []string{"marker"})
			requireArchiveDirectory(t, displaced, nil)
			requireArchiveDirectory(t, filepath.Dir(f.out), []string{filepath.Base(replacement)})
		}
	})
	t.Run("inspected_candidate_changed", func(t *testing.T) {
		var candidate string
		var before fs.FileInfo
		var changed []byte
		f, ran := runArchiveCustody(t, func(_ archiveFixture, scratch string, raw []byte) error {
			candidate = filepath.Join(scratch, archiveName)
			before = archiveObject(t, candidate)
			changed = bytes.Clone(raw)
			changed[0] ^= 1
			mustArchiveWrite(t, candidate, changed, before.Mode())
			modified := before.ModTime().Add(-time.Hour)
			mustArchiveFS(t, os.Chtimes(candidate, modified, modified))
			return nil
		})
		if ran {
			checkCustodyFile(t, candidate, before, changed)
			requireArchiveDirectory(t, filepath.Dir(candidate), []string{archiveName})
			requireArchiveDirectory(t, filepath.Dir(f.out), []string{filepath.Base(filepath.Dir(candidate))})
		}
	})
	t.Run("undisturbed_cleanup", func(t *testing.T) {
		f, ran := runArchiveCustody(t, func(_ archiveFixture, _ string, _ []byte) error {
			return errArchivePublication
		})
		if ran {
			requireArchiveDirectory(t, filepath.Dir(f.out), nil)
		}
	})
}

func runArchiveCustody(t *testing.T, change func(archiveFixture, string, []byte) error) (archiveFixture, bool) {
	t.Helper()
	f := archiveFixtureFor(t)
	if !stageAssemblyHost() {
		expectArchiveRefusal(t, f, "archive publication refused")
		return f, false
	}
	raw, inv := checkStageRoundTrip(t, f)
	mustArchiveFS(t, os.Remove(f.out))
	parentPath := filepath.Dir(f.out)
	parent, err := openStageDirectory(parentPath)
	mustArchiveFS(t, err)
	defer closeStageFile(parent)
	unrelated := filepath.Join(f.root, "unrelated")
	contents := []byte("untouched fixture")
	mustArchiveWrite(t, unrelated, contents, 0o640)
	before := archiveObject(t, unrelated)
	err = publishStageArchive(t.Context(), parent, parentPath, raw, inv, func() error {
		entries, err := os.ReadDir(parentPath)
		mustArchiveFS(t, err)
		if len(entries) != 1 || !entries[0].IsDir() || !strings.HasPrefix(entries[0].Name(), ".component-release-") {
			t.Fatal("expected a private scratch directory at recheck")
		}
		return change(f, filepath.Join(parentPath, entries[0].Name()), raw)
	})
	wantError(t, "archive custody refusal", err, "archive publication refused")
	if _, err := os.Lstat(f.out); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("archive destination was published after custody loss")
	}
	checkCustodyFile(t, unrelated, before, contents)
	return f, true
}

func archiveObject(t *testing.T, name string) fs.FileInfo {
	t.Helper()
	info, err := os.Lstat(name)
	if err != nil {
		t.Fatal("protected custody object is missing")
	}
	return info
}

func checkCustodyObject(t *testing.T, name string, before fs.FileInfo) {
	t.Helper()
	after := archiveObject(t, name)
	if !os.SameFile(before, after) || before.Mode() != after.Mode() {
		t.Fatal("protected custody object identity or mode changed")
	}
}

func checkCustodyFile(t *testing.T, name string, before fs.FileInfo, raw []byte) {
	t.Helper()
	checkCustodyObject(t, name, before)
	if !bytes.Equal(mustArchiveRead(t, name), raw) {
		t.Fatal("protected custody file bytes changed")
	}
}

func TestPostgres16ManifestSize(t *testing.T) {
	t.Run("exact_limit", func(t *testing.T) {
		if err := checkStageReadSize(8_388_608, stageManifestLimit, nil); err != nil {
			t.Fatal("exact stage manifest limit refused")
		}
	})
	t.Run("next_byte", func(t *testing.T) {
		wantError(t, "stage manifest size guard", checkStageReadSize(8_388_609, stageManifestLimit, nil), "stage member size")
	})
}
