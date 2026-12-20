package main

import (
	"bytes"
	"debug/buildinfo"
	"debug/elf"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/tools/internal/privatezip"
)

func TestReleaseSequence(t *testing.T) {
	for tag, want := range map[string]uint64{
		"v0.0.1": 1, "v0.0.350": 350, "v0.1.0": 1_000_000, "v1.2.3": 1_000_002_000_003,
		"v0.999999.0": 999_999_000_000, "v0.0.999999": 999_999, "v0.999999.999999": 999_999_999_999,
		"v18446744.0.0": 18_446_744_000_000_000_000, "v18446744.73709.551615": math.MaxUint64,
		"v18446744.73709.551616": 0, "v18446745.0.0": 0, "v18446744073709551616.0.0": 0,
		"v1.1000000.0": 0, "v1.0.1000000": 0, "v0.0.0": 0, "1.2.3": 0, "v1.2": 0, "v1.2.3.4": 0,
		"v01.2.3": 0, "v1.02.3": 0, "v1.2.03": 0, "v1.2.3-rc.1": 0, "v1.2.3+build": 0, "v1.2.-1": 0,
	} {
		if releaseSequence(tag) != want {
			t.Fatal("release sequence or refusal differs")
		}
	}
}

func TestSetLimits(t *testing.T) {
	cmd := newSetCommand()
	if !cmd.fitsTwoGenerations(1<<30) || cmd.fitsTwoGenerations(1<<30+1) || cmd.fitsTwoGenerations(math.MaxUint64) {
		t.Fatal("two generation limit changed")
	}
	if checkDocument(t.Context(), []byte("{}"), nil) != "document" {
		t.Fatal("invalid document reached the archive check")
	}
	if compareDocument([]byte("a"), []byte("b")) != "document" || compareDocument([]byte("a"), []byte("a")) != "" {
		t.Fatal("rebuilt bytes were not compared exactly")
	}
}

func TestSetLinkerVersion(t *testing.T) {
	good := setVersionSymbol + "1.2.3"
	for _, flags := range []string{"-X " + good, "-X=" + good, "-s -w -X '" + good + "'", "-X other.name=1 -X " + good, " \t-X " + good} {
		if !hasVersion(flags, "1.2.3") {
			t.Fatal("linker assignment missed")
		}
	}
	for _, flags := range []string{"", good, "-s -w", "-X", "-X other." + good, "-X " + good + "0",
		"example.com/other=-X " + good, "example.com/other=" + setLinkFlags, "  example.com/other=-s -X " + good,
		"-X " + good + " -X " + good, "-X " + good + " -X " + good + "4", "-extldflags 'other -X " + good + " extra'"} {
		if hasVersion(flags, "1.2.3") {
			t.Fatal("unrelated or ambiguous linker flags accepted")
		}
	}
}

func TestSetLinkerFlagAllowlist(t *testing.T) {
	const prefix = "github.com/witwave-ai/witself/internal/version."
	const version = setVersionSymbol + "1.2.3"
	const release = "-s -w -X " + version + " -X " + prefix + "Commit=ab123cd -X " + prefix + "Date=2026-01-02T03:04:05Z"
	for _, tc := range []struct {
		flags string
		want  bool
	}{
		{release, true},
		{"--s --w --X " + version, true},
		{"-w --X=" + version + "  ", true},
		{"-s -X=" + version, true},
		{"-extldflags -X " + version, false},
		{"-unknown -X " + version, false},
		{"-X " + version + " --unknown", false},
		{"-X " + version + " word", false},
		{"-s=true -X " + version, false},
		{"-X " + version + " -X", false},
		{"-X " + version + " -X -s", false},
		{"-X " + version + " -X=other", false},
		{"-X " + version + " 'unterminated", false},
		{"-X \"a.b= -X " + version + " -X c.d=\"", false},
	} {
		if got := hasVersion(tc.flags, "1.2.3"); got != tc.want {
			t.Errorf("hasVersion(%q) = %t, want %t", tc.flags, got, tc.want)
		}
	}
}

func expectSetRefusal(t *testing.T, where string, result int, stderr *bytes.Buffer) {
	t.Helper()
	if result != 1 || stderr.String() != "component-release: set refused: "+where+"\n" {
		t.Fatal("missing or incorrect set refusal")
	}
}

func (files setFiles) refuse(t *testing.T, where string) {
	t.Helper()
	var stderr bytes.Buffer
	expectSetRefusal(t, where, run(files.args(), &stderr), &stderr)
	assertEmptyCommandDestination(t, files["--out"])
}

func (f setFixture) arguments(t *testing.T) {
	good := f.files.fresh(t)
	args := good.args()
	for i := 1; i < len(args); i += 2 {
		for _, bad := range [][]string{
			slices.Delete(slices.Clone(args), i, i+2), append(slices.Clone(args), args[i:i+2]...),
			slices.Replace(slices.Clone(args), i, i+1, "--unknown"),
			slices.Replace(slices.Clone(args), i, i+1, args[1+(i+1)%(len(args)-1)]),
			slices.Replace(slices.Clone(args), i+1, i+2, ""),
		} {
			var stderr bytes.Buffer
			expectSetRefusal(t, "arguments", run(bad, &stderr), &stderr)
		}
	}
	for _, bad := range [][]string{args[:len(args)-1], append(slices.Clone(args), "extra")} {
		var stderr bytes.Buffer
		expectSetRefusal(t, "arguments", run(bad, &stderr), &stderr)
	}
	assertEmptyCommandDestination(t, good["--out"])
	for flag, value := range good {
		if !filepath.IsAbs(value) {
			continue
		}
		for _, bad := range []string{filepath.Base(value), filepath.Dir(value) + string(os.PathSeparator) + "." + string(os.PathSeparator) + filepath.Base(value)} {
			files := good.fresh(t)
			files[flag] = bad
			var stderr bytes.Buffer
			expectSetRefusal(t, "arguments", run(files.args(), &stderr), &stderr)
		}
	}
	for _, row := range []struct{ flag, value string }{
		{"--out", good["--out"] + ".extra"}, {"--tag", "v1.2.3-rc.1"}, {"--tag", "v0.0.0"}, {"--tag", "v1.0.1000000"},
		{"--commit", strings.Repeat("A", 40)}, {"--commit", strings.Repeat("a", 39)}, {"--commit", strings.Repeat("z", 40)},
		{"--issued-at", "2026-01-01T00:00:00.0Z"}, {"--issued-at", "2026-01-01T00:00:00+00:00"},
		{"--expires-at", "2026-02-30T00:00:00Z"}, {"--expires-at", setStart}, {"--issued-at", "2026-03-01T00:00:00Z"},
		{"--sbom", good["--license"]}, {"--license", good["--app"]}, {"--sbom", good["--worker"]},
		{"--sbom", filepath.Join(t.TempDir(), "LICENSE")},
	} {
		files := good.fresh(t)
		files[row.flag] = row.value
		files.refuse(t, "arguments")
	}
	for _, flag := range []string{"--sbom", "--license"} {
		for _, name := range []string{"component-set-checksums.txt", "component-set-checksums.txt.sigstore.json"} {
			t.Run(strings.TrimPrefix(flag, "--")+"/"+name, func(t *testing.T) {
				files := good.fresh(t)
				body := readFixture(t, files[flag])
				files.replace(t, flag, name, body)
				files.refuse(t, "arguments")
				files.replace(t, flag, strings.ToUpper(name), body)
				setSuccess(t, files.args(), files["--out"])
			})
		}
	}
}

func (f setFixture) toolBuild(t *testing.T) {
	commit := f.files["--commit"]
	for _, row := range []struct {
		revision, modified string
		ok                 bool
	}{
		{strings.Repeat("0", 40), "false", false}, {commit, "true", false}, {commit, "", false}, {commit, "false", true},
	} {
		cmd := newSetCommand()
		cmd.tool = &debug.BuildInfo{GoVersion: "fixture", Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: row.revision}, {Key: "vcs.modified", Value: row.modified},
		}}
		files := f.files.fresh(t)
		var stderr bytes.Buffer
		result := cmd.run(files.args()[1:], &stderr, publisher{removeScratch: os.Remove})
		if !row.ok {
			expectSetRefusal(t, "arguments", result, &stderr)
			assertEmptyCommandDestination(t, files["--out"])
			continue
		}
		var info setInfo
		if result != 0 || stderr.Len() != 0 || json.Unmarshal(readFixture(t, files["--out"]+".info.json"), &info) != nil ||
			info.GoVersion != "fixture" || info.VCSRevision != commit {
			t.Fatal("tool identity missing from record")
		}
	}
}

func (f setFixture) authority(t *testing.T) {
	for flag, value := range map[string]string{"--issued-at": "2025-12-31T23:59:59Z", "--expires-at": "2026-02-01T00:00:01Z"} {
		files := f.files.fresh(t)
		files[flag] = value
		files.refuse(t, "authority")
	}
	files := f.files.fresh(t)
	files.put(t, "--delegation", "authority.json", []byte("{}"))
	files.refuse(t, "authority")
	t.Run("wrong_kind", func(t *testing.T) {
		files := f.files.fresh(t)
		raw := bytes.Replace(readFixture(t, files["--delegation"]), []byte(`"kind":"delegation"`), []byte(`"kind":"root_rotation"`), 1)
		files.put(t, "--delegation", "authority.json", raw)
		files.refuse(t, "authority")
	})
	files = f.files.fresh(t)
	files["--issued-at"] = "2026-01-02T00:00:00Z"
	files["--expires-at"] = "2026-01-03T00:00:00Z"
	delegation := bytes.Replace(readFixture(t, files["--delegation"]), []byte(`"root_sequence":1`), []byte(`"root_sequence":8`), 1)
	files.put(t, "--delegation", "authority.json", delegation)
	doc, err := trust.ParseComponentSet(setSuccess(t, files.args(), files["--out"]))
	if err != nil || doc.RootSequence != 8 || doc.IssuedAt != files["--issued-at"] || doc.ExpiresAt != files["--expires-at"] {
		t.Fatal("authority sequences or requested interval changed")
	}
}

func (f setFixture) inputs(t *testing.T) {
	t.Run("at_limits", func(t *testing.T) {
		files := f.files.fresh(t)
		for _, flag := range []string{"--sbom", "--license"} {
			files.put(t, flag, filepath.Base(files[flag]), nil)
			commandFileCheck(t, os.Truncate(files[flag], 64<<20))
		}
		const limit = 1 << 20
		var sums strings.Builder
		sums.WriteString(strings.Join(files.sums(t), ""))
		// Leave room for a final line whose filename fills the remaining bytes.
		prefix := fixtureSum(nil) + "  other-"
		for i := 0; sums.Len() < limit-256; i++ {
			fmt.Fprintf(&sums, "%s%d\n", prefix, i)
		}
		sums.WriteString(prefix)
		sums.WriteString(strings.Repeat("z", limit-sums.Len()-1))
		sums.WriteByte('\n')
		files.put(t, "--checksums", "component-set-checksums.txt", []byte(sums.String()))
		setSuccess(t, files.args(), files["--out"])
	})
	t.Run("generation_limit", f.generationLimit)
	for flag, limit := range map[string]int64{"--checksums": 1 << 20, "--delegation": 16384, "--sbom": 64 << 20, "--license": 64 << 20} {
		t.Run(strings.TrimPrefix(flag, "--"), func(t *testing.T) {
			files := f.files.fresh(t)
			name := filepath.Base(files[flag])
			files[flag] = filepath.Join(t.TempDir(), name)
			path := files[flag]
			files.refuse(t, "input")
			writeFixture(t, path, nil)
			files.refuse(t, "input")
			commandFileCheck(t, os.Truncate(path, limit+1))
			files.refuse(t, "input")
			commandFileCheck(t, os.Remove(path))
			commandFileCheck(t, os.Mkdir(path, 0700))
			files.refuse(t, "input")
			commandFileCheck(t, os.Remove(path))
			if err := os.Symlink(f.files[flag], path); err == nil {
				files.refuse(t, "input")
			} else if os.PathSeparator != '\\' {
				t.Fatal("could not prepare link fixture")
			}
		})
	}
}

func (f setFixture) generationLimit(t *testing.T) {
	_, want := f.expected(t, f.files)
	cmd := newSetCommand()
	cmd.generationLimit = want.UnpackedBytes
	files := f.files.fresh(t)
	var stderr bytes.Buffer
	pub := publisher{removeScratch: os.Remove}
	if cmd.run(files.args()[1:], &stderr, pub) != 0 || stderr.Len() != 0 {
		t.Fatal("set refused at the exact generation limit")
	}
	if _, err := trust.ParseComponentSet(readFixture(t, files["--out"])); err != nil {
		t.Fatal("invalid set at the generation limit")
	}
	var info setInfo
	commandFileCheck(t, json.Unmarshal(readFixture(t, files["--out"]+".info.json"), &info))
	if info.UnpackedBytes != want.UnpackedBytes || info.TwoGenerationRemainingBytes != 0 {
		t.Fatal("incorrect remaining bytes at the generation limit")
	}
	cmd.generationLimit--
	files = f.files.fresh(t)
	result := cmd.run(files.args()[1:], &stderr, pub)
	expectSetRefusal(t, "document", result, &stderr)
	assertEmptyCommandDestination(t, files["--out"])
}

func (f setFixture) archives(t *testing.T) {
	t.Run("swapped", func(t *testing.T) {
		files := f.files.fresh(t)
		files.put(t, "--server", setCases[3].name, readFixture(t, f.files["--server"]))
		files.put(t, "--worker", setCases[2].name, readFixture(t, f.files["--worker"]))
		files.rehash(t)
		files.refuse(t, "archive")
	})
	for _, c := range setCases {
		t.Run(c.role, func(t *testing.T) {
			files := f.files.fresh(t)
			name := strings.Replace(c.name, "1.2.3", "1.2.4", 1)
			if c.role == "postgresql" {
				name = "postgresql-16.15-linux-amd64.zip"
			}
			files.replace(t, c.flag, name, readFixture(t, files[c.flag]))
			files.refuse(t, "archive")
			files.put(t, c.flag, c.name, []byte("broken"))
			files.refuse(t, "archive")
			commandFileCheck(t, os.Remove(files[c.flag]))
			files.refuse(t, "archive")
		})
	}
	programs := setCases[:4]
	for i, c := range programs {
		prefix := strings.TrimSuffix(c.member, c.program)
		for _, kind := range []string{"extra", "member", "mode", "role"} {
			t.Run(c.role+"/"+kind, func(t *testing.T) {
				files := f.files.fresh(t)
				members := []privatezip.Member{{Name: c.member, Mode: 0755, Data: f.programs[c.role]}}
				where := "archive"
				switch kind {
				case "extra":
					members = append(members, privatezip.Member{Name: prefix + "z", Mode: 0644, Data: []byte("extra")})
				case "member":
					members[0].Name = prefix + "other"
				case "mode":
					members[0].Mode = 0644
				case "role":
					members[0].Data = f.programs[programs[(i+1)%len(programs)].role]
					where = "program"
				}
				files.replace(t, c.flag, c.name, setProgramArchive(t, c.role, members))
				files.refuse(t, where)
				if where == "archive" {
					o, ok := parseSetArgs(files.args()[1:])
					if _, reason := o.inspectComponent(t.Context(), i, trust.Schema{}); !ok || reason != "archive" {
						t.Fatal("unexpected inventory passed first inspection")
					}
				}
			})
		}
	}
}

func (f setFixture) programsRefused(t *testing.T) {
	c := setCases[3]
	// Edit one setting at a time. A build without VCS stamping omits both VCS keys.
	for _, row := range []struct{ name, from, to string }{
		{"missing_vcs.revision", "vcs.revision=", "zcs.revision="},
		{"missing_vcs.modified", "vcs.modified=", "zcs.modified="},
		{"missing_-ldflags", "-ldflags=", "zldflags="},
		{"wrong_goos", "GOOS=linux\n", "GOOS=linus\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			program := slices.Clone(f.programs["worker"])
			binary, err := elf.NewFile(bytes.NewReader(program))
			commandFileCheck(t, err)
			section := binary.Section(".go.buildinfo")
			if section == nil {
				t.Fatal("missing Go build information")
			}
			data := program[section.Offset : section.Offset+section.Size]
			offset := bytes.Index(data, []byte(row.from))
			if offset < 0 || len(row.from) != len(row.to) {
				t.Fatal("missing original setting")
			}
			copy(data[offset:], row.to)
			info, err := buildinfo.Read(bytes.NewReader(program))
			commandFileCheck(t, err)
			for _, setting := range info.Settings {
				if strings.HasPrefix(setting.Key+"="+setting.Value+"\n", row.from) {
					t.Fatal("build setting was still present")
				}
			}
			files := f.files.fresh(t)
			files.replace(t, c.flag, c.name, setZip(t, "worker", privatezip.Member{Name: c.member, Mode: 0755, Data: program}))
			files.refuse(t, "program")
		})
	}
	for _, kind := range []string{"no_revision", "wrong_version", "no_version", "modified", "other_commit"} {
		t.Run(kind, func(t *testing.T) {
			flags := setLinkFlags
			switch kind {
			case "wrong_version":
				flags = strings.Replace(flags, "1.2.3", "1.2.34", 1)
			case "no_version":
				flags = "-s -w"
			case "modified":
				change := filepath.Join(f.root, "untracked")
				writeFixture(t, change, []byte("dirty"))
				defer func() { commandFileCheck(t, os.Remove(change)) }()
			case "other_commit":
				f.git(t, "commit refs/heads/main\ncommitter Fixture <fixture@example.invalid> 1700000001 +0000\ndata 4\nnext\nfrom refs/heads/main^0\n\ndone\n", "fast-import", "--quiet")
			}
			program := f.build(t, c.program, flags, kind != "no_revision")
			bi, err := buildinfo.Read(bytes.NewReader(program))
			commandFileCheck(t, err)
			settings := map[string]string{}
			for _, s := range bi.Settings {
				settings[s.Key] = s.Value
			}
			if (settings["vcs.revision"] == "") != (kind == "no_revision") ||
				(settings["vcs.revision"] == f.files["--commit"]) != (kind != "other_commit" && kind != "no_revision") ||
				(settings["vcs.modified"] == "true") != (kind == "modified") || settings["-ldflags"] != flags {
				t.Fatal("unexpected fixture build settings")
			}
			files := f.files.fresh(t)
			files.replace(t, c.flag, c.name, setZip(t, "worker", privatezip.Member{Name: c.member, Mode: 0755, Data: program}))
			files.refuse(t, "program")
		})
	}
}

func (f setFixture) postgresRefused(t *testing.T) {
	for _, kind := range []string{"unknown", "mandatory", "notice", "extra_notice", "library_mode", "data_mode", "document_size"} {
		t.Run(kind, func(t *testing.T) {
			members := slices.Clone(f.postgres)
			where := "postgresql"
			switch kind {
			case "unknown":
				members = append(members, privatezip.Member{Name: "postgresql/other", Mode: 0644})
			case "mandatory":
				members = slices.DeleteFunc(members, func(m privatezip.Member) bool { return m.Name == "postgresql/bin/createdb" })
			case "notice":
				members = slices.DeleteFunc(members, func(m privatezip.Member) bool { return m.Name == "postgresql/share/licenses/src/common/f2s.c" })
			case "extra_notice":
				members = append(members, privatezip.Member{Name: "postgresql/share/licenses/other", Mode: 0644})
			case "library_mode":
				for i, m := range members {
					if m.Name == "postgresql/lib/libpq.so.5" {
						members[i].Mode = 0644
					}
				}
			case "data_mode":
				members = append(members, privatezip.Member{Name: "postgresql/share/extra", Mode: 0755})
			case "document_size":
				for i := 0; i < 350; i++ {
					members = append(members, privatezip.Member{Name: "postgresql/share/" + strings.Repeat("a", 350) + string(rune(0x4e00+i)), Mode: 0644})
				}
				where = "document"
			}
			files := f.files.fresh(t)
			files.replace(t, "--postgresql", setCases[4].name, setZip(t, "postgresql", members...))
			files.refuse(t, where)
		})
	}
}
