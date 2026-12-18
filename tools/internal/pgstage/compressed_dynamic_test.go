package pgstage

import (
	"bytes"
	"debug/elf"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"github.com/witwave-ai/witself/tools/internal/elffixture"
)

// compressedDeclared is the size each compressed member's header declares.
const compressedDeclared = 64 << 20

const compressedRule = "compressed ELF dynamic section"

// compressedBuild builds a member once: each declares 64 MiB, which takes a
// noticeable time to deflate under the race detector.
func compressedBuild(base func() elffixture.Spec, change func(*elffixture.Spec)) func() ([]byte, error) {
	return sync.OnceValues(func() ([]byte, error) {
		spec := base()
		change(&spec)
		return elffixture.Build(spec)
	})
}

var (
	compressedProgramStrings = compressedBuild(fixtureProgram, func(s *elffixture.Spec) { s.CompressedStrings = compressedDeclared })
	compressedProgramDynamic = compressedBuild(fixtureProgram, func(s *elffixture.Spec) { s.CompressedDynamic = compressedDeclared })
	compressedLibraryStrings = compressedBuild(fixtureReceiver, func(s *elffixture.Spec) { s.CompressedStrings = compressedDeclared })
)

func compressedMember(t *testing.T, build func() ([]byte, error)) string {
	t.Helper()
	raw, err := build()
	if err != nil {
		t.Fatal("build compressed ELF fixture")
	}
	return string(raw)
}

// TestPostgres16CompressedDynamicSection refuses a program or library whose
// dynamic section, or the string table that section links, is stored
// compressed. debug/elf inflates such a section to the size its header
// declares on every dynamic string read; each member here is otherwise valid,
// is small on disk and declares 64 MiB.
func TestPostgres16CompressedDynamicSection(t *testing.T) {
	members := []struct {
		name, section, role, stageName string
		content                        string
	}{
		{"program_strings", ".dynstr", programRole, stageProgramMember, compressedMember(t, compressedProgramStrings)},
		{"program_dynamic", ".dynamic", programRole, stageProgramMember, compressedMember(t, compressedProgramDynamic)},
		{"library_strings", ".dynstr", libraryRole, stageReceiverMember, compressedMember(t, compressedLibraryStrings)},
	}
	t.Run("members_declare_64MiB", func(t *testing.T) {
		for _, member := range members {
			f, err := elf.NewFile(bytes.NewReader([]byte(member.content)))
			if err != nil {
				t.Fatalf("%s: %v", member.name, err)
			}
			s := f.Section(member.section)
			if len(member.content) >= 1<<17 || s == nil || s.Flags&elf.SHF_COMPRESSED == 0 || s.Size != compressedDeclared {
				t.Fatalf("%s is not a small member declaring 64 MiB", member.name)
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
	t.Run("path_and_byte_forms", func(t *testing.T) {
		dir := t.TempDir()
		for _, member := range members {
			filename := filepath.Join(dir, member.name)
			mustArchiveWrite(t, filename, []byte(member.content), 0o755)
			fromPath, pathErr := inspectELF(filename, member.role)
			fromBytes, bytesErr := inspectELFData([]byte(member.content), member.role)
			if !sameLinks(fromPath, elfLinks{}) || !sameLinks(fromBytes, elfLinks{}) {
				t.Fatalf("%s: a refused member returned links", member.name)
			}
			wantError(t, member.name+" path form", pathErr, compressedRule)
			wantError(t, member.name+" byte form", bytesErr, compressedRule)
		}
	})
	// The class, machine, byte-order, role and type checks still come first.
	t.Run("earlier_checks_first", func(t *testing.T) {
		small := func(change func(*elffixture.Spec)) []byte {
			spec := fixtureProgram()
			spec.CompressedStrings = 4096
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
			{"small_declared_size", programRole, compressedRule, small(func(*elffixture.Spec) {})},
		} {
			_, err := inspectELFData(row.content, row.role)
			wantError(t, row.name, err, row.want)
		}
	})
	t.Run("allocation_bound", func(t *testing.T) {
		dir := t.TempDir()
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
				t.Logf("%s, %s form: judging allocated %d bytes", member.name, form.name, allocated)
				if err == nil || allocated >= 8<<20 {
					t.Fatalf("%s, %s form: judging allocated %d bytes, refusal %v", member.name, form.name, allocated, err)
				}
			}
		}
	})
}
