package pgstage

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/tools/internal/elffixture"
	"github.com/witwave-ai/witself/tools/internal/privatezip"
)

const (
	stageProgramMember  = "postgresql/bin/postgres"
	stageReceiverMember = "postgresql/lib/libpqwalreceiver.so"
	stageScript         = "#!/bin/sh\nexec true\n"
)

// replace gives one member new bytes and records them in stage.json.
func (f *archiveFixture) replace(t *testing.T, name, content string) {
	t.Helper()
	i := slices.IndexFunc(f.mapping.Members, func(row stageMember) bool { return row.Path == name })
	if i < 0 {
		t.Fatal("fixture member to replace is missing")
	}
	row := &f.mapping.Members[i]
	perm, err := strconv.ParseUint(row.Mode, 8, 32)
	if err != nil {
		t.Fatal("fixture mode")
	}
	mustArchiveWrite(t, filepath.Join(f.stage, filepath.FromSlash(row.Source)), []byte(content), fs.FileMode(perm))
	row.Size, row.SHA256 = uint64(len(content)), fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	f.contents[name] = content
	f.writeMapping(t)
}

// changeMember rebuilds one ELF member from its fixture description.
func changeMember(name string, base func() elffixture.Spec, change func(*elffixture.Spec)) func(*testing.T, *archiveFixture) {
	return func(t *testing.T, f *archiveFixture) {
		spec := base()
		change(&spec)
		f.replace(t, name, elfMember(t, spec))
	}
}

func changeProgram(change func(*elffixture.Spec)) func(*testing.T, *archiveFixture) {
	return changeMember(stageProgramMember, fixtureProgram, change)
}

func changeReceiver(change func(*elffixture.Spec)) func(*testing.T, *archiveFixture) {
	return changeMember(stageReceiverMember, fixtureReceiver, change)
}

func expectLinkingRefusal(t *testing.T, f archiveFixture, rule string) {
	t.Helper()
	err := PackagePostgresql(t.Context(), f.stage, f.out)
	if !stageAssemblyHost() {
		wantError(t, "off-host refusal", err, "archive publication refused")
	} else {
		if !errors.Is(err, errStageLinking) {
			t.Fatalf("expected the linking refusal, got %v", err)
		}
		wantError(t, "named linking rule", err, "stage program or library linking: "+rule)
	}
	requireArchiveDirectory(t, filepath.Dir(f.out), nil)
}

// checkArchivedBytes opens the published archive and compares every member's
// bytes with the fixture's.
func checkArchivedBytes(t *testing.T, f archiveFixture) {
	t.Helper()
	reader, err := zip.OpenReader(f.out)
	mustArchiveFS(t, err)
	defer func() { _ = reader.Close() }()
	if len(reader.File) != len(f.contents) {
		t.Fatal("archive member census differs from the fixture")
	}
	for _, file := range reader.File {
		want, ok := f.contents[file.Name]
		if !ok {
			t.Fatal("archive member is not a fixture member")
		}
		opened, err := file.Open()
		mustArchiveFS(t, err)
		got, err := io.ReadAll(opened)
		mustArchiveFS(t, errors.Join(err, opened.Close()))
		if !bytes.Equal(got, []byte(want)) {
			t.Fatalf("archive member bytes differ: %s", file.Name)
		}
	}
}

func expectLinkingAccepted(t *testing.T, f archiveFixture) {
	t.Helper()
	if !stageAssemblyHost() {
		expectArchiveRefusal(t, f, "archive publication refused")
		return
	}
	checkStageRoundTrip(t, f)
	checkArchivedBytes(t, f)
}

func TestPostgres16ELFFixtureReadsBack(t *testing.T) {
	tree := t.TempDir()
	write := func(name, content string) {
		filename := filepath.Join(tree, filepath.FromSlash(name))
		mustArchiveMkdir(t, filepath.Dir(filename))
		mustArchiveWrite(t, filename, []byte(content), 0o755)
	}
	write(stageProgramMember, elfMember(t, fixtureProgram()))
	write("postgresql/lib/libpq.so.5", elfMember(t, fixtureLibrary()))
	for _, row := range []struct {
		name, role string
		want       elfLinks
	}{
		{stageProgramMember, programRole, elfLinks{Runpath: []string{requiredRunpath}, Needed: []string{"libpq.so.5", "libc.so.6"}}},
		{"postgresql/lib/libpq.so.5", libraryRole, elfLinks{Runpath: []string{requiredRunpath}, Needed: []string{"libc.so.6"},
			Soname: []string{"libpq.so.5"}}},
	} {
		links, err := inspectELF(filepath.Join(tree, filepath.FromSlash(row.name)), row.role)
		if err != nil || !sameLinks(links, row.want) {
			t.Fatalf("fixture %s read back as %+v, %v", row.role, links, err)
		}
	}
	inv := runtimeInventory{Members: []mappedMember{
		{Role: programRole, Entry: trust.InventoryEntry{Path: stageProgramMember}},
		{Role: libraryRole, Entry: trust.InventoryEntry{Path: "postgresql/lib/libpq.so.5"}},
	}}
	if err := checkELFClosure(tree, inv); err != nil {
		t.Fatalf("fixture closure: %v", err)
	}
}

func sameLinks(a, b elfLinks) bool {
	return slices.Equal(a.Runpath, b.Runpath) && slices.Equal(a.Rpath, b.Rpath) &&
		slices.Equal(a.Needed, b.Needed) && slices.Equal(a.Soname, b.Soname)
}

func TestPostgres16StageLinkingRefusals(t *testing.T) {
	for _, row := range []struct {
		name, rule string
		change     func(*testing.T, *archiveFixture)
	}{
		{"program_not_elf", "program or library is not ELF", func(t *testing.T, f *archiveFixture) {
			f.replace(t, stageProgramMember, stageScript)
		}},
		{"program_magic_prefix_only", "program or library is not ELF", func(t *testing.T, f *archiveFixture) {
			f.replace(t, stageProgramMember, elf.ELFMAG[:3])
		}},
		{"library_not_elf", "program or library is not ELF", func(t *testing.T, f *archiveFixture) {
			f.replace(t, stageReceiverMember, "INPUT(libpq.so.5)\n")
		}},
		{"class_32", "unexpected ELF type or architecture", changeProgram(func(s *elffixture.Spec) { s.Class = elf.ELFCLASS32 })},
		{"other_machine", "unexpected ELF type or architecture", changeProgram(func(s *elffixture.Spec) { s.Machine = elf.EM_AARCH64 })},
		{"big_endian", "unexpected ELF type or architecture", changeProgram(func(s *elffixture.Spec) { s.Data = elf.ELFDATA2MSB })},
		{"unreadable_elf", "unexpected ELF type or architecture", func(t *testing.T, f *archiveFixture) {
			f.replace(t, stageProgramMember, elf.ELFMAG+"\x02\x01\x01")
		}},
		{"library_executable_type", "ELF member role mismatch", changeReceiver(func(s *elffixture.Spec) { s.Type = elf.ET_EXEC })},
		{"program_relocatable_type", "ELF member role mismatch", changeProgram(func(s *elffixture.Spec) { s.Type = elf.ET_REL })},
		{"data_member_elf", "ELF member role mismatch", func(t *testing.T, f *archiveFixture) {
			f.add(t, "postgresql/share/extension/plpgsql.so", "0644", elfMember(t, fixtureLibrary()))
			f.writeMapping(t)
		}},
		{"catalog_member_elf", "ELF member role mismatch", func(t *testing.T, f *archiveFixture) {
			f.replace(t, "postgresql/share/postgres.bki", elfMember(t, fixtureLibrary()))
		}},
		{"legacy_rpath", "legacy ELF rpath present", changeProgram(func(s *elffixture.Spec) { s.Rpath = []string{requiredRunpath} })},
		{"no_runpath", "ELF runpath entry count", changeProgram(func(s *elffixture.Spec) { s.Runpath = nil })},
		{"library_no_runpath", "ELF runpath entry count", changeReceiver(func(s *elffixture.Spec) { s.Runpath = nil })},
		{"two_runpath_entries", "ELF runpath entry count", changeProgram(func(s *elffixture.Spec) {
			s.Runpath = []string{requiredRunpath, requiredRunpath}
		})},
		{"absolute_runpath_element", "absolute ELF runpath entry", changeProgram(func(s *elffixture.Spec) {
			s.Runpath = []string{requiredRunpath + ":/usr/lib"}
		})},
		{"other_relative_runpath", "unexpected relative ELF runpath", changeProgram(func(s *elffixture.Spec) {
			s.Runpath = []string{"$ORIGIN/lib"}
		})},
		{"needed_not_bundled_or_system", "ELF dependency closure mismatch", changeProgram(func(s *elffixture.Spec) {
			s.Needed = append(s.Needed, "libssl.so.3")
		})},
		{"library_needed_not_bundled_or_system", "ELF dependency closure mismatch", changeReceiver(func(s *elffixture.Spec) {
			s.Needed = append(s.Needed, "libkrb5.so.3")
		})},
		{"needed_names_non_library_member", "ELF dependency closure mismatch", func(t *testing.T, f *archiveFixture) {
			f.add(t, "postgresql/share/libextra.so.1", "0644", "data member")
			changeProgram(func(s *elffixture.Spec) { s.Needed = append(s.Needed, "libextra.so.1") })(t, f)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := archiveFixtureFor(t)
			row.change(t, &f)
			expectLinkingRefusal(t, f, row.rule)
		})
	}
}

func TestPostgres16StageLinkingAccepted(t *testing.T) {
	t.Run("valid_stage", func(t *testing.T) {
		expectLinkingAccepted(t, archiveFixtureFor(t))
	})
	t.Run("needed_bundled_library", func(t *testing.T) {
		f := archiveFixtureFor(t)
		changeProgram(func(s *elffixture.Spec) { s.Needed = []string{"libpqwalreceiver.so"} })(t, &f)
		expectLinkingAccepted(t, f)
	})
	for _, name := range []string{"ld-linux-x86-64.so.2", "libc.so.6", "libdl.so.2", "libgcc_s.so.1", "libm.so.6", "libpthread.so.0", "librt.so.1"} {
		t.Run("needed_system_"+name, func(t *testing.T) {
			f := archiveFixtureFor(t)
			changeProgram(func(s *elffixture.Spec) { s.Needed = []string{name} })(t, &f)
			expectLinkingAccepted(t, f)
		})
	}
	t.Run("program_executable_type", func(t *testing.T) {
		f := archiveFixtureFor(t)
		changeProgram(func(s *elffixture.Spec) { s.Type = elf.ET_EXEC })(t, &f)
		expectLinkingAccepted(t, f)
	})
}

func TestPostgres16StageLinkingPrecedence(t *testing.T) {
	brokenProgram := func(t *testing.T) archiveFixture {
		t.Helper()
		f := archiveFixtureFor(t)
		f.replace(t, stageProgramMember, stageScript)
		return f
	}
	t.Run("digest", func(t *testing.T) {
		f := brokenProgram(t)
		filename := filepath.Join(f.stage, "members", filepath.FromSlash(stageProgramMember))
		drifted := mustArchiveRead(t, filename)
		drifted[len(drifted)-1] ^= 1
		mustArchiveWrite(t, filename, drifted, 0o755)
		expectArchiveRefusal(t, f, "stage member digest")
	})
	t.Run("occupied_destination", func(t *testing.T) {
		f := brokenProgram(t)
		mustArchiveWrite(t, f.out, []byte("existing archive"), 0o640)
		before, err := os.Lstat(f.out)
		mustArchiveFS(t, err)
		wantError(t, "occupied destination", PackagePostgresql(t.Context(), f.stage, f.out), "archive publication refused")
		checkOccupiedArchive(t, f.out, before, "existing archive")
	})
	t.Run("closed_tree", func(t *testing.T) {
		f := brokenProgram(t)
		mustArchiveWrite(t, filepath.Join(f.stage, "extra"), nil, 0o600)
		expectArchiveRefusal(t, f, "closed stage tree")
	})
	t.Run("mapping", func(t *testing.T) {
		f := brokenProgram(t)
		f.mapping.Role = "server"
		f.writeMapping(t)
		expectMappingRefusal(t, f, "stage role or version")
	})
}

func TestPostgres16PublicationPathRefusals(t *testing.T) {
	for _, perm := range []fs.FileMode{0o750, 0o755, 0o770} {
		t.Run("output_parent_"+strconv.FormatUint(uint64(perm), 8), func(t *testing.T) {
			f := archiveFixtureFor(t)
			dir := filepath.Dir(f.out)
			mustArchiveFS(t, os.Chmod(dir, perm))
			err := PackagePostgresql(t.Context(), f.stage, f.out)
			if !errors.Is(err, errArchivePublication) {
				t.Fatalf("non-private output parent: %v", err)
			}
			requireArchiveDirectory(t, dir, nil)
		})
	}
	t.Run("stage_parent_element", func(t *testing.T) {
		f := archiveFixtureFor(t)
		stage := filepath.ToSlash(f.root) + "/output/../" + filepath.Base(f.stage)
		if path.Clean(stage) != filepath.ToSlash(f.stage) {
			t.Fatal("stage path fixture does not name the stage")
		}
		err := PackagePostgresql(t.Context(), stage, f.out)
		want := errStageTree
		if !stageAssemblyHost() {
			want = errArchivePublication
		}
		if !errors.Is(err, want) {
			t.Fatalf("stage path with a parent element: %v", err)
		}
		requireArchiveDirectory(t, filepath.Dir(f.out), nil)
	})
	t.Run("output_parent_element", func(t *testing.T) {
		f := archiveFixtureFor(t)
		out := filepath.ToSlash(f.root) + "/" + filepath.Base(f.stage) + "/../output/" + archiveName
		if path.Clean(out) != filepath.ToSlash(f.out) {
			t.Fatal("output path fixture does not name the destination")
		}
		if err := PackagePostgresql(t.Context(), f.stage, out); !errors.Is(err, errArchivePublication) {
			t.Fatalf("output path with a parent element: %v", err)
		}
		requireArchiveDirectory(t, filepath.Dir(f.out), nil)
		requireArchiveDirectory(t, f.stage, []string{"members", "stage.json"})
	})
}

// TestPostgres16StageIdentityBeforeLinking calls the check PackagePostgresql
// makes between the first tree check and the archive. A stage.json that is not
// the object or the bytes the manifest was first read from is refused as an
// identity fault, even when the postgres member also breaks a linking rule.
func TestPostgres16StageIdentityBeforeLinking(t *testing.T) {
	type firstRead struct {
		manifest []byte
		info     fs.FileInfo
		inv      runtimeInventory
		snapshot stageSnapshot
		members  []privatezip.Member
	}
	// readFirst reads stage.json as PackagePostgresql first reads it, lets
	// between act on the stage, and then runs the first tree check.
	readFirst := func(t *testing.T, f archiveFixture, between func()) firstRead {
		t.Helper()
		dir, err := openStageDirectory(f.stage)
		mustArchiveFS(t, err)
		defer closeStageFile(dir)
		var r firstRead
		r.manifest, r.info, err = readStageFile(dir, "stage.json", stageManifestLimit, nil, nil)
		mustArchiveFS(t, err)
		mapping, err := decodeStageMapping(r.manifest)
		mustArchiveFS(t, err)
		r.inv, err = validateStageMapping(mapping)
		mustArchiveFS(t, err)
		between()
		r.snapshot, r.members, err = checkStageTree(t.Context(), dir, r.inv, nil)
		mustArchiveFS(t, err)
		return r
	}
	sameObject := func(r firstRead) bool { return sameStageObject(r.info, r.snapshot.objects["stage.json"]) }
	brokenStage := func(t *testing.T) archiveFixture {
		t.Helper()
		f := archiveFixtureFor(t)
		f.replace(t, stageProgramMember, stageScript)
		return f
	}
	const linkingRule = "stage program or library linking: program or library is not ELF"
	expectIdentity := func(t *testing.T, r firstRead, manifest []byte) {
		t.Helper()
		err := checkStageSnapshot(r.info, manifest, r.snapshot, r.inv, r.members)
		if !errors.Is(err, errStageIdentity) || errors.Is(err, errStageLinking) {
			t.Fatalf("expected the identity refusal, got %v", err)
		}
		// The members alone break the linking rule.
		wantError(t, "members alone", checkStageLinking(r.inv, r.members), linkingRule)
	}

	t.Run("matching_identity_valid", func(t *testing.T) {
		f := archiveFixtureFor(t)
		if !stageAssemblyHost() {
			expectArchiveRefusal(t, f, "archive publication refused")
			return
		}
		r := readFirst(t, f, func() {})
		if err := checkStageSnapshot(r.info, r.manifest, r.snapshot, r.inv, r.members); err != nil {
			t.Fatalf("valid first reads refused: %v", err)
		}
	})
	t.Run("matching_identity_linking_break", func(t *testing.T) {
		f := brokenStage(t)
		if !stageAssemblyHost() {
			expectArchiveRefusal(t, f, "archive publication refused")
			return
		}
		r := readFirst(t, f, func() {})
		if !sameObject(r) || !bytes.Equal(r.manifest, r.snapshot.manifest) {
			t.Fatal("first reads do not match")
		}
		err := checkStageSnapshot(r.info, r.manifest, r.snapshot, r.inv, r.members)
		if !errors.Is(err, errStageLinking) {
			t.Fatalf("expected the linking refusal, got %v", err)
		}
		wantError(t, "named linking rule", err, linkingRule)
	})
	t.Run("replaced_object_linking_break", func(t *testing.T) {
		f := brokenStage(t)
		if !stageAssemblyHost() {
			expectArchiveRefusal(t, f, "archive publication refused")
			return
		}
		// An identical copy, created while the first file still exists,
		// replaces stage.json after its first read.
		r := readFirst(t, f, func() {
			copied := filepath.Join(f.root, "stage.json copy")
			mustArchiveWrite(t, copied, mustArchiveRead(t, f.manifest()), 0o600)
			mustArchiveFS(t, os.Rename(copied, f.manifest()))
		})
		if sameObject(r) || !bytes.Equal(r.manifest, r.snapshot.manifest) {
			t.Fatal("fixture is not another object with the same bytes")
		}
		expectIdentity(t, r, r.manifest)
	})
	t.Run("other_bytes_linking_break", func(t *testing.T) {
		f := brokenStage(t)
		if !stageAssemblyHost() {
			expectArchiveRefusal(t, f, "archive publication refused")
			return
		}
		// The bytes come from a second stage's real stage.json, which records
		// a different catalog member; the object is the first stage's own.
		other := archiveFixtureFor(t)
		other.replace(t, "postgresql/share/postgres.bki", "other catalog")
		otherManifest := readFirst(t, other, func() {}).manifest
		r := readFirst(t, f, func() {})
		if !sameObject(r) || bytes.Equal(otherManifest, r.snapshot.manifest) {
			t.Fatal("fixture is not the same object with other bytes")
		}
		expectIdentity(t, r, otherManifest)
	})
}
