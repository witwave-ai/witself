package pgstage

import (
	"bytes"
	"debug/elf"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/tools/internal/elffixture"
	"github.com/witwave-ai/witself/tools/internal/privatezip"
)

func sameError(a, b error) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Error() == b.Error()
}

func TestPostgres16ELFByteForms(t *testing.T) {
	t.Run("fixture_reads_back", func(t *testing.T) {
		links, err := inspectELFData([]byte(elfMember(t, fixtureLibrary())), libraryRole)
		want := elfLinks{Runpath: []string{requiredRunpath}, Needed: []string{"libc.so.6"}, Soname: []string{"libpq.so.5"}}
		if err != nil || !sameLinks(links, want) {
			t.Fatalf("fixture library read back as %+v, %v", links, err)
		}
	})

	// Every row is judged through a file and through its bytes; both forms
	// must give the same links and the same refusal text.
	program := func(change func(*elffixture.Spec)) string {
		spec := fixtureProgram()
		change(&spec)
		return elfMember(t, spec)
	}
	valid := elfMember(t, fixtureProgram())
	library := elfMember(t, fixtureLibrary())
	rows := []struct{ name, content, role string }{
		{"valid_program", valid, programRole},
		{"valid_library", library, libraryRole},
		{"empty_program", "", programRole},
		{"empty_data", "", dataRole},
		{"one_byte", elf.ELFMAG[:1], programRole},
		{"two_bytes", elf.ELFMAG[:2], libraryRole},
		{"three_bytes", elf.ELFMAG[:3], programRole},
		{"magic_only", elf.ELFMAG, programRole},
		{"magic_only_data", elf.ELFMAG, dataRole},
		{"script", stageScript, programRole},
		{"text_data", "text", dataRole},
		{"class_32", program(func(s *elffixture.Spec) { s.Class = elf.ELFCLASS32 }), programRole},
		{"other_machine", program(func(s *elffixture.Spec) { s.Machine = elf.EM_AARCH64 }), programRole},
		{"big_endian", program(func(s *elffixture.Spec) { s.Data = elf.ELFDATA2MSB }), programRole},
		{"relocatable_program", program(func(s *elffixture.Spec) { s.Type = elf.ET_REL }), programRole},
		{"executable_library", program(func(s *elffixture.Spec) { s.Type = elf.ET_EXEC }), libraryRole},
		{"elf_data", library, dataRole},
		{"elf_notice", library, noticeRole},
		{"elf_no_role", library, ""},
		{"rpath", program(func(s *elffixture.Spec) { s.Rpath = []string{requiredRunpath} }), programRole},
		{"no_runpath", program(func(s *elffixture.Spec) { s.Runpath = nil }), programRole},
		{"absolute_runpath", program(func(s *elffixture.Spec) { s.Runpath = []string{"/usr/lib"} }), libraryRole},
		{"compressed_strings", compressedMember(t, compressedProgramStrings), programRole},
		{"compressed_dynamic", compressedMember(t, compressedProgramDynamic), programRole},
		{"compressed_library_strings", compressedMember(t, compressedLibraryStrings), libraryRole},
		{"compressed_strings_data", compressedMember(t, compressedProgramStrings), dataRole},
		{"zdebug_strings", compressedMember(t, zdebugProgramStrings), programRole},
		{"zdebug_dynamic", compressedMember(t, zdebugProgramDynamic), programRole},
		{"zdebug_library_strings", compressedMember(t, zdebugLibraryStrings), libraryRole},
		{"zdebug_strings_data", compressedMember(t, zdebugProgramStrings), dataRole},
	}
	t.Run("member_forms_agree", func(t *testing.T) {
		dir := t.TempDir()
		accepted, refused := 0, 0
		for _, row := range rows {
			filename := filepath.Join(dir, row.name)
			mustArchiveWrite(t, filename, []byte(row.content), 0o644)
			fromPath, pathErr := inspectELF(filename, row.role)
			fromBytes, bytesErr := inspectELFData([]byte(row.content), row.role)
			if !sameError(pathErr, bytesErr) || !sameLinks(fromPath, fromBytes) {
				t.Fatalf("%s: path form %+v, %v; byte form %+v, %v", row.name, fromPath, pathErr, fromBytes, bytesErr)
			}
			if bytesErr == nil {
				accepted++
			} else {
				refused++
			}
		}
		if accepted == 0 || refused == 0 {
			t.Fatal("form agreement rows do not cover both outcomes")
		}
	})

	t.Run("closure_forms_agree", func(t *testing.T) {
		for _, needed := range []string{"libpq.so.5", "libc.so.6", "libssl.so.3", "postgres.bki"} {
			tree := t.TempDir()
			members := []struct{ name, role, content string }{
				{stageProgramMember, programRole, program(func(s *elffixture.Spec) { s.Needed = []string{needed} })},
				{"postgresql/lib/libpq.so.5", libraryRole, library},
				{"postgresql/share/postgres.bki", catalogRole, "catalog"},
			}
			inv := runtimeInventory{}
			links := make([]elfLinks, 0, len(members))
			for _, member := range members {
				filename := filepath.Join(tree, filepath.FromSlash(member.name))
				mustArchiveMkdir(t, filepath.Dir(filename))
				mustArchiveWrite(t, filename, []byte(member.content), 0o644)
				inv.Members = append(inv.Members, mappedMember{Role: member.role, Entry: trust.InventoryEntry{Path: member.name}})
				judged, err := inspectELFData([]byte(member.content), member.role)
				mustArchiveFS(t, err)
				links = append(links, judged)
			}
			if !sameError(checkELFClosure(tree, inv), checkELFLinkClosure(inv, links)) {
				t.Fatalf("closure forms disagree for %s", needed)
			}
		}
	})

	t.Run("library_below_lib_subdirectory", func(t *testing.T) {
		for _, row := range []struct {
			library string
			want    error
		}{
			{"postgresql/lib/libx.so", nil},
			{"postgresql/lib/private/libx.so", errors.New("ELF dependency closure mismatch")},
		} {
			inv := runtimeInventory{Members: []mappedMember{
				{Role: libraryRole, Entry: trust.InventoryEntry{Path: row.library}},
				{Role: programRole, Entry: trust.InventoryEntry{Path: stageProgramMember}},
			}}
			links := []elfLinks{{Runpath: []string{requiredRunpath}}, {Runpath: []string{requiredRunpath}, Needed: []string{"libx.so"}}}
			if err := checkELFLinkClosure(inv, links); !sameError(err, row.want) {
				t.Fatalf("%s: got %v, want %v", row.library, err, row.want)
			}
		}
	})

	t.Run("closure_count_disagreement", func(t *testing.T) {
		inv := runtimeInventory{Members: []mappedMember{{Role: programRole, Entry: trust.InventoryEntry{Path: stageProgramMember}}}}
		wantError(t, "closure count", checkELFLinkClosure(inv, nil), "ELF dependency closure mismatch")
	})
}

// TestPostgres16LinkingJudgesArchiveBytes shows that the linking check judges
// the member values the first tree check returns, and that those values are
// the bytes the archive is built from.
func TestPostgres16LinkingJudgesArchiveBytes(t *testing.T) {
	f := archiveFixtureFor(t)
	if !stageAssemblyHost() {
		expectArchiveRefusal(t, f, "archive publication refused")
		return
	}
	published, inv := checkStageRoundTrip(t, f)
	dir, err := openStageDirectory(f.stage)
	mustArchiveFS(t, err)
	defer closeStageFile(dir)
	_, members, err := checkStageTree(t.Context(), dir, inv, nil)
	mustArchiveFS(t, err)
	archived, err := privatezip.Archive(pgRole, members)
	if err != nil || !bytes.Equal(archived, published) {
		t.Fatal("the checked member values do not build the published archive")
	}
	if err := checkStageLinking(inv, members); err != nil {
		t.Fatalf("valid member values refused: %v", err)
	}

	member := slices.IndexFunc(members, func(m privatezip.Member) bool { return m.Name == stageProgramMember })
	if member < 0 {
		t.Fatal("program member missing from the checked values")
	}
	t.Run("value_judged_not_path", func(t *testing.T) {
		changed := slices.Clone(members)
		spec := fixtureProgram()
		spec.Machine = elf.EM_AARCH64
		changed[member].Data = []byte(elfMember(t, spec))
		err := checkStageLinking(inv, changed)
		if !errors.Is(err, errStageLinking) {
			t.Fatalf("changed value accepted while the stage file is valid: %v", err)
		}
		wantError(t, "changed value", err, "stage program or library linking: unexpected ELF type or architecture")
	})
	t.Run("path_not_reopened", func(t *testing.T) {
		filename := filepath.Join(f.stage, "members", filepath.FromSlash(stageProgramMember))
		mustArchiveWrite(t, filename, []byte(stageScript), 0o755)
		if err := checkStageLinking(inv, members); err != nil {
			t.Fatalf("a changed stage file reached the judged values: %v", err)
		}
	})
	t.Run("value_set_disagrees_with_inventory", func(t *testing.T) {
		extra := append(slices.Clone(members), privatezip.Member{Name: "postgresql/share/extra", Mode: 0o644, Data: []byte("x")})
		duplicate := append(slices.Clone(members), members[member])
		missing := slices.Delete(slices.Clone(members), member, member+1)
		for _, values := range [][]privatezip.Member{extra, duplicate, missing} {
			if err := checkStageLinking(inv, values); !errors.Is(err, errStageTree) || errors.Is(err, errStageLinking) {
				t.Fatalf("member value set disagreement: %v", err)
			}
		}
	})
}
