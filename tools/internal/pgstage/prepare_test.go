//go:build linux && amd64

package pgstage

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/witwave-ai/witself/tools/internal/elffixture"
)

// Add the headers, dynamic flags and undefined symbol needed to inspect
// hardening. The fixture still has no executable instructions.
func hardenedFixture(t *testing.T, spec elffixture.Spec, defect string) []byte {
	t.Helper()
	if defect == "compressed" {
		spec.CompressedDynamic = 4096
	}
	raw := []byte(elfMember(t, spec))
	order := binary.LittleEndian
	var h elf.Header64
	mustArchiveFS(t, binary.Read(bytes.NewReader(raw), order, &h))
	sections := make([]elf.Section64, h.Shnum)
	mustArchiveFS(t, binary.Read(bytes.NewReader(raw[h.Shoff:]), order, &sections))
	body := bytes.NewBuffer(bytes.Clone(raw[:h.Shoff]))
	add := func(v any) uint64 {
		offset := uint64(body.Len())
		mustArchiveFS(t, binary.Write(body, order, v))
		return offset
	}
	flags := elf.DF_1_NOW | elf.DF_1_PIE
	if spec.Soname != "" {
		flags &^= elf.DF_1_PIE
	}
	stackType := elf.PT_GNU_STACK
	stack := elf.PF_R
	relro := elf.PT_GNU_RELRO
	symbol := "__stack_chk_fail"
	switch defect {
	case "exec":
		h.Type = uint16(elf.ET_EXEC)
	case "pie":
		flags &^= elf.DF_1_PIE
	case "now":
		flags &^= elf.DF_1_NOW
	case "relro":
		relro = elf.PT_NULL
	case "no stack":
		stackType = elf.PT_NULL
	case "stack":
		stack |= elf.PF_X
	case "wx":
		stack |= elf.PF_W | elf.PF_X
	case "protector":
		symbol = "other"
	}
	headers := []elf.Prog64{{Type: uint32(relro), Memsz: 1}, {Type: uint32(stackType), Flags: uint32(stack)}}
	if defect == "rwx load" {
		headers = append(headers, elf.Prog64{Type: uint32(elf.PT_LOAD), Flags: uint32(elf.PF_R | elf.PF_W | elf.PF_X), Memsz: 1})
	}
	h.Phoff = add(headers)
	h.Phnum = uint16(len(headers))
	str := &sections[1]
	stringsData := bytes.Clone(raw[str.Off : str.Off+str.Size])
	index := uint32(len(stringsData))
	stringsData = append(stringsData, []byte(symbol+"\x00")...)
	str.Off = add(stringsData)
	str.Size = uint64(len(stringsData))
	if defect != "compressed" && defect != "no flags" {
		dyn := &sections[2]
		dyn.Off = add(raw[dyn.Off : dyn.Off+dyn.Size-16])
		entry := elf.Dyn64{Tag: int64(elf.DT_FLAGS_1), Val: uint64(flags)}
		add(entry)
		dyn.Size += 16
		if defect == "duplicate flags" {
			add(entry)
			dyn.Size += 16
		}
		add(elf.Dyn64{})
	}
	sym := []elf.Sym64{{}, {Name: index, Info: elf.ST_INFO(elf.STB_GLOBAL, elf.STT_FUNC)}}
	sections = append(sections, elf.Section64{Type: uint32(elf.SHT_DYNSYM), Link: 1, Off: add(sym), Size: uint64(binary.Size(sym)), Entsize: 24})
	h.Shnum++
	h.Shoff = add(sections)
	_, err := binary.Encode(body.Bytes(), order, h)
	mustArchiveFS(t, err)
	return body.Bytes()
}

const rawPrefix = "stage/witself-logical-prefix/postgresql/"

func syntheticInstall(t *testing.T) (string, preparation) {
	t.Helper()
	out := t.TempDir()
	p := preparation{roles: map[string]string{}, zones: 2, build: fixtureBuild(), version: func(string) (string, error) { return sourceVersion, nil }}
	put := func(file string, data []byte) {
		dest := filepath.Join(out, file)
		mustArchiveFS(t, os.MkdirAll(filepath.Dir(dest), 0700))
		mustArchiveFS(t, os.WriteFile(dest, data, 0644))
	}
	member := func(file, role string, data []byte) {
		p.roles["postgresql/"+file] = role
		put(rawPrefix+file, data)
	}
	for _, program := range programs {
		member("bin/"+program, programRole, hardenedFixture(t, fixtureProgramFor(program), ""))
	}
	member("lib/libpq.so.5.16", libraryRole, hardenedFixture(t, fixtureLibrary(), ""))
	member("lib/libpqwalreceiver.so", libraryRole, hardenedFixture(t, fixtureReceiver(), ""))
	member("share/postgres.bki", catalogRole, []byte("catalog"))
	member("bin/pg_dump", excluded, []byte("ignored"))
	p.roles["postgresql/lib/libpq.so.5"] = libraryRole
	mustArchiveFS(t, os.Symlink("libpq.so.5.16", filepath.Join(out, rawPrefix, "lib/libpq.so.5")))
	put(rawPrefix+"share/timezone/UTC", []byte("zone"))
	zone := filepath.Join(out, rawPrefix, "share/timezone")
	mustArchiveFS(t, os.Link(filepath.Join(zone, "UTC"), filepath.Join(zone, "GMT")))
	for _, path := range approvedStageNotices {
		n := notice{Path: path, Source: "source/" + path, Spans: [][2]int{{0, 2}, {4, 6}}, Size: 4, SHA256: stageDigest([]byte("abcd"))}
		file := n.Source
		if source, ok := outsideNotices[licenseRoot+path]; ok {
			n.Source = source
			file = "downloads/" + licenseFiles[source]
		}
		put(file, []byte("abXXcd"))
		p.notices = append(p.notices, n)
	}
	return out, p
}

func TestPreparePackageAndLoad(t *testing.T) {
	out, p := syntheticInstall(t)
	mustArchiveFS(t, p.run(out))
	art := filepath.Join(out, "artifacts")
	archive := filepath.Join(art, archiveName)
	mustArchiveFS(t, PackagePostgresql(t.Context(), filepath.Join(out, "packer-stage"), archive))
	mustArchiveFS(t, Index(out))
	n, err := loadNativeInputs(art, phaseB)
	mustArchiveFS(t, err)
	if n.selection.Relocation.SelectedBin != filepath.Join(out, "prefix b/payload/stable-1-0123456789abcdef/postgresql/postgresql/bin") {
		t.Fatal("wrong relocated bin")
	}
	if len(n.aliases) != 2 || n.aliases[0].Target != "libpq.so.5.16" ||
		n.aliases[0].Kind != "symlink" || n.aliases[1].Kind != "hardlink" || n.aliases[1].Target != "stage/postgresql/share/timezone/GMT" {
		t.Fatal("wrong materialized aliases")
	}
	for _, member := range n.inventory.Members {
		info, err := checkMember(filepath.Join(out, "packer-stage/members", member.Entry.Path), member.Entry)
		if err != nil || !singleStageFile(info) {
			t.Fatal("copy is not independent")
		}
	}
	data, err := os.ReadFile(archive)
	mustArchiveFS(t, err)
	copyFile := filepath.Join(out, "copy")
	for _, size := range []int{len(data), len(data) - 1, len(data)} {
		if size < len(data) {
			data[0] ^= 1
		}
		mustArchiveFS(t, os.WriteFile(copyFile, data[:size], 0600))
		var receipt bytes.Buffer
		err := VerifyCopy(out, copyFile, &receipt)
		if data[0] == 'P' {
			if err != nil || receipt.String() != fmt.Sprintf("%s %d %s\n", archiveName, len(data), stageDigest(data)) {
				t.Fatal("incorrect receipt")
			}
		} else if err == nil || receipt.Len() != 0 {
			t.Fatal("published changed archive")
		}
	}
}

func TestPrepareRefusals(t *testing.T) {
	for _, r := range []struct{ name, want string }{
		{"unknown", "unknown install file"}, {"missing", "missing install file"}, {"excluded missing", "missing install file"},
		{"597", "timezone count mismatch"}, {"599", "timezone count mismatch"},
		{"cross", "hard link crosses selection"}, {"outside", "hard link outside stage"},
		{"absolute", "invalid symbolic link"}, {"escape", "invalid alias target"}, {"chain", "invalid alias target"},
		{"digest", "notice size or digest mismatch"}, {"span", "notice range outside source"},
		{"path", "output path in member"}, {"changed", "raw stage changed during copy"},
		{"version", "program version mismatch"},
		{"program path", "output path in member"}, {"library path", "output path in member"},
		{"empty directory", "unknown install directory"},
		{"fifo", "closed stage tree"}, {"backslash", "closed stage tree"}, {"newline", "closed stage tree"},
		{"outside prefix", "closed stage tree"}, {"beside postgresql", "closed stage tree"}, {"linked prefix", "closed stage tree"},
		{"exec", "program is not PIE"}, {"pie", "program is not PIE"}, {"now", "missing immediate binding"},
		{"relro", "missing RELRO"}, {"stack", "executable stack"}, {"wx", "writable executable segment"},
		{"protector", "missing stack protector import"},
		{"library now", "missing immediate binding"},
		{"no flags", "missing immediate binding"}, {"library no flags", "missing immediate binding"},
		{"duplicate flags", "missing immediate binding"}, {"library duplicate flags", "missing immediate binding"},
		{"compressed", "compressed dynamic section"}, {"library compressed", "compressed dynamic section"},
		{"no stack", "missing RELRO or stack header"}, {"library no stack", "missing RELRO or stack header"},
		{"rwx load", "writable executable segment"}, {"library rwx load", "writable executable segment"},
		{"library relro", "missing RELRO"}, {"library stack", "executable stack"}, {"library wx", "writable executable segment"},
	} {
		t.Run(r.name, func(t *testing.T) {
			out, p := syntheticInstall(t)
			root := filepath.Join(out, rawPrefix)
			write := func(name string, data []byte) { mustArchiveFS(t, os.WriteFile(filepath.Join(root, name), data, 0644)) }
			remove := func(name string) { mustArchiveFS(t, os.Remove(filepath.Join(root, name))) }
			switch r.name {
			case "unknown":
				write("bin/unknown", nil)
			case "empty directory":
				mustArchiveFS(t, os.Mkdir(filepath.Join(root, "empty"), 0700))
			case "fifo":
				mustArchiveFS(t, syscall.Mkfifo(filepath.Join(root, "share/timezone/pipe"), 0600))
			case "backslash":
				write(`share/timezone/bad\name`, nil)
			case "newline":
				write("share/timezone/bad\nname", nil)
			case "outside prefix":
				dir := filepath.Join(out, "stage/postgresql/share/timezone")
				mustArchiveFS(t, os.MkdirAll(dir, 0700))
				mustArchiveFS(t, os.WriteFile(filepath.Join(dir, "UTC"), []byte("zone"), 0644))
			case "beside postgresql":
				write("../other", nil)
			case "linked prefix":
				prefix := filepath.Dir(root)
				other := filepath.Join(out, "other")
				mustArchiveFS(t, os.Rename(prefix, other))
				mustArchiveFS(t, os.Symlink(other, prefix))
			case "missing":
				remove("bin/initdb")
			case "excluded missing":
				remove("bin/pg_dump")
			case "597", "599":
				p.zones = timezoneCount
				limit := 597
				if r.name == "599" {
					limit = 599
				}
				for i := 2; i < limit; i++ {
					write(fmt.Sprintf("share/timezone/Zone%d", i), nil)
				}
			case "cross":
				remove("bin/pg_dump")
				mustArchiveFS(t, os.Link(filepath.Join(root, "share/timezone/UTC"), filepath.Join(root, "bin/pg_dump")))
			case "outside":
				mustArchiveFS(t, os.Link(filepath.Join(root, "share/timezone/UTC"), filepath.Join(out, "outside")))
			case "absolute", "escape", "chain":
				target := map[string]string{"absolute": "/lib/libpq.so.5.16", "escape": "../../../out", "chain": "libpq.so.5"}[r.name]
				remove("lib/libpq.so.5")
				mustArchiveFS(t, os.Symlink(target, filepath.Join(root, "lib/libpq.so.5")))
			case "digest":
				p.notices[0].SHA256 = stageDigest([]byte("xxxx"))
			case "span":
				p.notices[0].Spans[1][1]++
			case "path":
				write("share/postgres.bki", []byte(out))
			case "changed":
				p.version = func(string) (string, error) { write("bin/pg_dump", []byte("changed")); return sourceVersion, nil }
			case "version":
				p.version = func(string) (string, error) { return "16.15", nil }
			default:
				file, spec := "bin/postgres", fixtureProgram()
				defect, library := strings.CutPrefix(r.name, "library ")
				if library {
					file, spec = "lib/libpqwalreceiver.so", fixtureReceiver()
				}
				if r.name == "program path" || r.name == "library path" {
					raw, err := os.ReadFile(filepath.Join(root, file))
					mustArchiveFS(t, err)
					write(file, append(raw, out...))
				} else {
					write(file, hardenedFixture(t, spec, defect))
				}
			}
			err := p.run(out)
			if strings.HasPrefix(r.name, "library ") && r.name != "library path" {
				r.want = "postgresql/lib/libpqwalreceiver.so: " + r.want
			}
			if err == nil || !strings.Contains(err.Error(), r.want) {
				t.Fatalf("expected %s, got %v", r.want, err)
			}
		})
	}
}

func TestPreparedRecordDisagreement(t *testing.T) {
	for _, r := range []struct{ file, want string }{
		{"source-aliases.json", "extra or duplicate materialized alias member"},
		{"aliases.json", "missing materialized alias member"},
		{"stage.json", "stage alias mapping"},
		{"inventory.json", "stage inventory mismatch"},
		{"catalog role", "stage inventory mismatch"},
	} {
		t.Run(r.file, func(t *testing.T) {
			out, p := syntheticInstall(t)
			mustArchiveFS(t, p.run(out))
			art := filepath.Join(out, "artifacts")
			file := filepath.Join(art, r.file)
			switch r.file {
			case "stage.json":
				dir := filepath.Join(out, "packer-stage")
				m, err := readRecord[stageMapping](filepath.Join(dir, r.file))
				mustArchiveFS(t, err)
				m.Aliases = m.Aliases[1:]
				writeGuardRecord(t, dir, r.file, m)
			case "inventory.json", "catalog role":
				inv, err := readRecord[runtimeInventory](filepath.Join(art, "inventory.json"))
				mustArchiveFS(t, err)
				if r.file == "catalog role" {
					for i, m := range inv.Members {
						if m.Entry.Path == "postgresql/share/postgres.bki" {
							inv.Members[i].Role = dataRole
						}
					}
				} else {
					inv.Bytes++
				}
				writeGuardRecord(t, art, "inventory.json", inv)
			default:
				a, err := readRecord[aliasRecord](file)
				mustArchiveFS(t, err)
				a.Aliases = a.Aliases[1:]
				writeGuardRecord(t, art, r.file, a)
			}
			if err := checkPrepared(out); err == nil || err.Error() != r.want {
				t.Fatalf("expected %s, got %v", r.want, err)
			}
		})
	}
}

func smokeFixture(t *testing.T, out string) {
	t.Helper()
	s := guardShape(phaseB)
	for _, dir := range []string{"prefix-a", "prefix b"} {
		prefix := filepath.Join(out, dir)
		mustArchiveFS(t, os.Mkdir(prefix, 0700))
		s.Relocation.Prefixes = append(s.Relocation.Prefixes, prefix)
	}
	tree := extractedTree(s.Relocation.Prefixes[1])
	s.Relocation.Generation = generation
	s.Relocation.SelectedBin = filepath.Join(tree, "postgresql/bin")
	art := filepath.Join(out, "artifacts")
	mustArchiveFS(t, os.Mkdir(art, 0700))
	mustArchiveFS(t, os.WriteFile(filepath.Join(art, archiveName), []byte("a"), 0600))
	s.Archive.SHA256 = stageDigest([]byte("a"))
	writeGuardRecord(t, art, artifactIndex, s)
	writeGuardRecord(t, art, s.Build, fixtureBuild())
	for _, file := range []string{s.Aliases, "source-aliases.json"} {
		writeGuardRecord(t, art, file, aliasRecord{Aliases: []materializedAlias{}})
	}

	scripts := map[string]string{
		"postgres": "exit 1",
		"initdb": `mkdir "$2"
if [ "$scenario" = initdb ]; then
  trap 'echo ended >> events; exit 1' TERM
  kill -TERM "$PPID"
  while :; do sleep 0.1; done
fi`,
		"pg_ctl": `echo "$1" >> events
case "$1" in
  start) touch "$3/postmaster.pid"
    if [ "$scenario" = start ]; then kill -TERM "$PPID"; sleep 1; fi ;;
  stop) [ "$scenario" != stop ] && rm "$3/postmaster.pid" ;;
  *) exit 1 ;;
esac`,
		"createdb": `case "$scenario" in
  createdb) echo 'createdb diagnostic' >&2; exit 1 ;;
  extra) touch "$0.extra" ;;
  term) trap '' TERM; kill -TERM 0; exec sleep 5 ;;
esac`,
		"psql": `[ "$scenario" != psql ] || exit 1
while [ "$#" -gt 0 ] && [ "$1" != -c ]; do shift; done
case "$2" in
  *to_tsvector*EUC_JP*New_York*'LANGUAGE plpgsql;'*) echo sql >> events ;;
  *) exit 1 ;;
esac`,
		"pg_controldata": `case "$scenario" in
  running) echo 'Database cluster state: in production' ;;
  missing) echo 'No state' ;;
  *) echo 'Database cluster state: shut down' ;;
esac`,
	}
	inv := fixtureInventory(nil)
	writeFixtureTree(t, tree, inv, nil)
	for i, m := range inv.Members {
		if m.Role != programRole {
			continue
		}
		body, ok := scripts[filepath.Base(m.Entry.Path)]
		if !ok {
			t.Fatal("missing smoke program")
		}
		data := []byte("#!/bin/sh -eu\n" + body + "\n")
		mustArchiveFS(t, os.WriteFile(filepath.Join(tree, m.Entry.Path), data, 0755))
		inv.Members[i] = fixtureMember(m.Entry.Path, programRole, data)
		inv.Bytes += uint64(len(data))
	}
	inv.Members = inv.ordered()
	writeGuardRecord(t, art, s.Inventory, inv)
}

func TestSmoke(t *testing.T) {
	// Run in a separate process group. The createdb stand-in signals its
	// whole group and ignores TERM itself, so cancellation must end it.
	if scenario := os.Getenv("PGSTAGE_SMOKE_SCENARIO"); scenario != "" {
		if syscall.Getpgrp() != os.Getpid() {
			t.Fatal("smoke helper needs its own process group")
		}
		out, err := os.Getwd()
		mustArchiveFS(t, err)
		t.Setenv("scenario", scenario)
		if err := Smoke(out); err != nil {
			t.Fatal(err)
		}
		return
	}
	const clean = "start\nsql\nstop\n"
	const interrupted = "start\nstop\n"
	for _, r := range []struct{ name, want, events string }{
		{"clean", "", clean},
		{"running", "cluster did not shut down cleanly", clean},
		{"missing", "cluster did not shut down cleanly", clean},
		{"psql", "psql failed", interrupted},
		{"createdb", "createdb failed", interrupted},
		{"stop", "pg_ctl failed", clean + "stop\n"},
		{"extra", "member path mismatch", clean},
		{"term", "createdb failed", interrupted},
		{"initdb", "initdb failed", "ended\n"},
		{"start", "context canceled", interrupted},
	} {
		t.Run(r.name, func(t *testing.T) {
			out := guardRoot(t)
			smokeFixture(t, out)
			binary, err := os.Executable()
			mustArchiveFS(t, err)
			cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestSmoke$")
			cmd.Dir = out
			cmd.Env = []string{"PATH=/bin:/usr/bin", "PGSTAGE_SMOKE_SCENARIO=" + r.name}
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			output, err := cmd.Output()
			if (err == nil) != (r.want == "") || !bytes.Contains(output, []byte(r.want)) {
				t.Fatalf("expected %q, got %v: %s", r.want, err, output)
			}
			if r.name == "createdb" && stderr.String() != "createdb diagnostic\n" {
				t.Fatal("missing createdb diagnostic")
			}
			if _, err := os.Lstat(filepath.Join(out, "data")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("smoke data area remains")
			}
			events, err := os.ReadFile(filepath.Join(out, "events"))
			mustArchiveFS(t, err)
			if string(events) != r.events {
				t.Fatalf("expected %q, got %q", r.events, events)
			}
		})
	}
}

func TestProbeRefusals(t *testing.T) {
	const block = "#define BLCKSZ 8192\n"
	const header = `#define RELSEG_SIZE 131072
#define XLOG_BLCKSZ 8192
#define MAXIMUM_ALIGNOF 8
#define SIZEOF_VOID_P 8
`
	const gcc = "/usr/bin/gcc"
	for _, r := range []struct{ name, cc, defines, want string }{
		{"two lines", gcc + "\nextra", block, "invalid pg_config output"},
		{"compiler", "/usr/bin/clang", block, "unexpected compiler"},
		{"missing", gcc, "", "missing or duplicate BLCKSZ"},
		{"duplicate", gcc, block + block, "missing or duplicate BLCKSZ"},
		{"icu", gcc, block + "#define USE_ICU 1\n", "disabled dependency enabled"},
	} {
		t.Run(r.name, func(t *testing.T) {
			source := t.TempDir()
			config := filepath.Join(source, "src/bin/pg_config/pg_config")
			include := filepath.Join(source, "src/include")
			mustArchiveFS(t, os.MkdirAll(filepath.Dir(config), 0700))
			mustArchiveFS(t, os.MkdirAll(include, 0700))
			program := "#!/bin/sh\ncase $1 in --cc) echo '" + r.cc + "' ;; *) echo ;; esac\n"
			mustArchiveFS(t, os.WriteFile(config, []byte(program), 0755))
			mustArchiveFS(t, os.WriteFile(filepath.Join(include, "pg_config.h"), []byte(header+r.defines), 0600))
			wantError(t, r.name, Probe(source, t.TempDir()), r.want)
		})
	}
}

func TestProgramVersion(t *testing.T) {
	file := filepath.Join(t.TempDir(), "postgres")
	mustArchiveFS(t, os.WriteFile(file, []byte("#!/bin/sh\necho 'psql (PostgreSQL) "+sourceVersion+"'\n"), 0755))
	_, err := programVersion(file)
	wantError(t, "foreign name", err, "program version unavailable")
}
