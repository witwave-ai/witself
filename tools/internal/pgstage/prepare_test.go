//go:build linux && amd64

package pgstage

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/tools/internal/elffixture"
)

// Add the headers, dynamic flags and undefined symbol needed to inspect
// hardening. The fixture still has no executable instructions.
func hardenedFixture(t *testing.T, spec elffixture.Spec, defect string) []byte {
	t.Helper()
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
	case "stack":
		stack |= elf.PF_X
	case "wx":
		stack |= elf.PF_W | elf.PF_X
	case "protector":
		symbol = "other"
	}
	h.Phoff = add([]elf.Prog64{{Type: uint32(relro), Memsz: 1}, {Type: uint32(elf.PT_GNU_STACK), Flags: uint32(stack)}})
	h.Phnum = 2
	str := &sections[1]
	stringsData := bytes.Clone(raw[str.Off : str.Off+str.Size])
	index := uint32(len(stringsData))
	stringsData = append(stringsData, []byte(symbol+"\x00")...)
	str.Off = add(stringsData)
	str.Size = uint64(len(stringsData))
	dyn := &sections[2]
	dyn.Off = add(raw[dyn.Off : dyn.Off+dyn.Size-16])
	add(elf.Dyn64{Tag: int64(elf.DT_FLAGS_1), Val: uint64(flags)})
	add(elf.Dyn64{})
	dyn.Size += 16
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
		{"exec", "program is not PIE"}, {"pie", "program is not PIE"}, {"now", "missing immediate binding"},
		{"relro", "missing RELRO"}, {"stack", "executable stack"}, {"wx", "writable executable segment"},
		{"protector", "missing stack protector import"},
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
			case "library relro", "library stack", "library wx":
				write("lib/libpqwalreceiver.so", hardenedFixture(t, fixtureReceiver(), strings.TrimPrefix(r.name, "library ")))
			default:
				write("bin/postgres", hardenedFixture(t, fixtureProgram(), r.name))
			}
			err := p.run(out)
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
			case "inventory.json":
				inv, err := readRecord[runtimeInventory](file)
				mustArchiveFS(t, err)
				inv.Bytes++
				writeGuardRecord(t, art, r.file, inv)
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
