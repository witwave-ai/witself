package pgstage

import (
	"debug/elf"
	"encoding/binary"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/tools/internal/elffixture"
)

// The three compressed members again, in the other form debug/elf inflates:
// the section is named .zdebug_dynstr or .zdebug_dynamic, carries no
// SHF_COMPRESSED, and begins with ZLIB and a big-endian declared size.
var (
	zdebugProgramStrings = compressedBuild(fixtureProgram, func(s *elffixture.Spec) { s.ZdebugStrings = compressedDeclared })
	zdebugProgramDynamic = compressedBuild(fixtureProgram, func(s *elffixture.Spec) { s.ZdebugDynamic = compressedDeclared })
	zdebugLibraryStrings = compressedBuild(fixtureReceiver, func(s *elffixture.Spec) { s.ZdebugStrings = compressedDeclared })
)

// renamedSection returns member with the section named from renamed to, a
// name of the same length. Nothing else in the member changes.
func renamedSection(t *testing.T, member, from, to string) string {
	t.Helper()
	old := "\x00" + from + "\x00"
	if len(from) != len(to) || strings.Count(member, old) != 1 {
		t.Fatal("the section to rename is not named exactly once")
	}
	return strings.Replace(member, old, "\x00"+to+"\x00", 1)
}

// TestPostgres16ZdebugDynamicSection refuses a program or library whose
// dynamic section, or the string table that section links, has a name that
// begins .zdebug. debug/elf inflates such a section without SHF_COMPRESSED,
// when it begins with ZLIB and a big-endian size, to that size on every
// dynamic string read. Each 64 MiB member here is otherwise valid and small on
// disk. The rule reads the name alone, so a .zdebug section without the magic
// is refused too.
func TestPostgres16ZdebugDynamicSection(t *testing.T) {
	members := []struct {
		name, section, role, stageName string
		content                        string
	}{
		{"program_strings", ".zdebug_dynstr", programRole, stageProgramMember, compressedMember(t, zdebugProgramStrings)},
		{"program_dynamic", ".zdebug_dynamic", programRole, stageProgramMember, compressedMember(t, zdebugProgramDynamic)},
		{"library_strings", ".zdebug_dynstr", libraryRole, stageReceiverMember, compressedMember(t, zdebugLibraryStrings)},
	}
	t.Run("members_declare_64MiB", func(t *testing.T) {
		for _, member := range members {
			f, err := elf.NewFile(strings.NewReader(member.content))
			if err != nil {
				t.Fatalf("%s: %v", member.name, err)
			}
			s := f.Section(member.section)
			header := make([]byte, 12)
			if len(member.content) >= 1<<17 || s == nil || s.Flags&elf.SHF_COMPRESSED != 0 {
				t.Fatalf("%s is not a small member whose %s lacks SHF_COMPRESSED", member.name, member.section)
			}
			if _, err := s.ReadAt(header, 0); err != nil || string(header[:4]) != "ZLIB" ||
				binary.BigEndian.Uint64(header[4:]) != compressedDeclared {
				t.Fatalf("%s does not declare 64 MiB", member.name)
			}
		}
	})
	for _, member := range members {
		t.Run(member.name+"_packaging", func(t *testing.T) {
			f := archiveFixtureFor(t)
			f.replace(t, member.stageName, member.content)
			expectLinkingRefusal(t, f, compressedRule)
		})
	}
	for _, member := range members {
		t.Run(member.name+"_path_and_byte_forms", func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), member.name)
			mustArchiveWrite(t, filename, []byte(member.content), 0o755)
			fromPath, pathErr := inspectELF(filename, member.role)
			fromBytes, bytesErr := inspectELFData([]byte(member.content), member.role)
			if !sameLinks(fromPath, elfLinks{}) || !sameLinks(fromBytes, elfLinks{}) {
				t.Fatalf("%s: a refused member returned links", member.name)
			}
			wantError(t, member.name+" path form", pathErr, compressedRule)
			wantError(t, member.name+" byte form", bytesErr, compressedRule)
		})
	}

	// debug/elf reads each of these as stored, without inflating it; the
	// rule refuses them by the name alone.
	valid := elfMember(t, fixtureProgram())
	magicless := func() string {
		spec := fixtureProgram()
		spec.ZdebugStrings = 4096
		raw := elfMember(t, spec)
		f, err := elf.NewFile(strings.NewReader(raw))
		if err != nil || f.Section(".zdebug_dynstr") == nil {
			t.Fatal("the small .zdebug member does not read back")
		}
		at := int(f.Section(".zdebug_dynstr").Offset)
		if raw[at:at+4] != "ZLIB" {
			t.Fatal("the small .zdebug member has no magic to remove")
		}
		return raw[:at] + "ZLIX" + raw[at+4:]
	}()
	for _, row := range []struct {
		name, section, content string
		readsAsStored          bool
	}{
		{"plain_strings_named_zdebug", ".zdebug", renamedSection(t, valid, ".dynstr", ".zdebug"), true},
		{"plain_dynamic_named_zdebug", ".zdebug_", renamedSection(t, valid, ".dynamic", ".zdebug_"), true},
		{"strings_magic_removed", ".zdebug_dynstr", magicless, false},
	} {
		t.Run("name_without_magic_"+row.name, func(t *testing.T) {
			f, err := elf.NewFile(strings.NewReader(row.content))
			if err != nil {
				t.Fatal(err)
			}
			s := f.Section(row.section)
			if s == nil || s.Flags&elf.SHF_COMPRESSED != 0 {
				t.Fatalf("%s is not a %s without SHF_COMPRESSED", row.name, row.section)
			}
			stored, err := s.Data()
			if err != nil || int64(len(stored)) != int64(s.FileSize) || strings.HasPrefix(string(stored), "ZLIB") {
				t.Fatalf("debug/elf does not read %s as stored", row.section)
			}
			if row.readsAsStored {
				// The member is otherwise the valid program, read as stored.
				needed, err := f.DynString(elf.DT_NEEDED)
				if err != nil || !slices.Equal(needed, fixtureProgram().Needed) {
					t.Fatalf("%s does not read back as the valid program", row.name)
				}
			}
			filename := filepath.Join(t.TempDir(), row.name)
			mustArchiveWrite(t, filename, []byte(row.content), 0o755)
			_, pathErr := inspectELF(filename, programRole)
			_, bytesErr := inspectELFData([]byte(row.content), programRole)
			wantError(t, row.name+" path form", pathErr, compressedRule)
			wantError(t, row.name+" byte form", bytesErr, compressedRule)
		})
	}

	// The class, machine, byte-order, role and type checks still come first.
	small := func(change func(*elffixture.Spec)) []byte {
		spec := fixtureProgram()
		spec.ZdebugStrings = 4096
		change(&spec)
		return []byte(elfMember(t, spec))
	}
	for _, row := range []struct {
		name, role, want string
		content          []byte
	}{
		{"data_role", dataRole, "ELF member role mismatch", []byte(members[0].content)},
		{"class_32", programRole, "unexpected ELF type or architecture",
			small(func(s *elffixture.Spec) { s.Class, s.Machine = elf.ELFCLASS32, elf.EM_386 })},
		{"other_machine", programRole, "unexpected ELF type or architecture",
			small(func(s *elffixture.Spec) { s.Machine = elf.EM_AARCH64 })},
		{"big_endian", programRole, "unexpected ELF type or architecture",
			small(func(s *elffixture.Spec) { s.Data = elf.ELFDATA2MSB })},
		{"relocatable_program", programRole, "ELF member role mismatch",
			small(func(s *elffixture.Spec) { s.Type = elf.ET_REL })},
		{"executable_library", libraryRole, "ELF member role mismatch",
			small(func(s *elffixture.Spec) { s.Type = elf.ET_EXEC })},
		{"small_declared_size", programRole, compressedRule, small(func(*elffixture.Spec) {})},
	} {
		t.Run("earlier_checks_first_"+row.name, func(t *testing.T) {
			_, err := inspectELFData(row.content, row.role)
			wantError(t, row.name, err, row.want)
		})
	}

	t.Run("allocation_bound", func(t *testing.T) {
		dir := t.TempDir()
		var total uint64
		for _, member := range members {
			filename := filepath.Join(dir, member.name)
			mustArchiveWrite(t, filename, []byte(member.content), 0o755)
			data := []byte(member.content)
			for _, form := range []struct {
				name  string
				judge func() error
			}{
				{"byte", func() error { _, err := inspectELFData(data, member.role); return err }},
				{"path", func() error { _, err := inspectELF(filename, member.role); return err }},
			} {
				var before, after runtime.MemStats
				runtime.GC()
				runtime.ReadMemStats(&before)
				err := form.judge()
				runtime.ReadMemStats(&after)
				allocated := after.TotalAlloc - before.TotalAlloc
				total += allocated
				t.Logf("%s, %s form: judging allocated %d bytes", member.name, form.name, allocated)
				if err == nil {
					t.Errorf("%s, %s form: accepted after allocating %d bytes", member.name, form.name, allocated)
				}
			}
		}
		t.Logf("judging every member in both forms allocated %d bytes in total", total)
		if total >= 8<<20 {
			t.Errorf("judging every member in both forms allocated %d bytes in total", total)
		}
	})
}
