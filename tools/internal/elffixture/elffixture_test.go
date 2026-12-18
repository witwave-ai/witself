package elffixture

import (
	"bytes"
	"debug/elf"
	"slices"
	"testing"
)

func readBack(t *testing.T, spec Spec) *elf.File {
	t.Helper()
	raw, err := Build(spec)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	f, err := elf.NewFile(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if f.Class != spec.Class || f.Data != spec.Data || f.Machine != spec.Machine || f.Type != spec.Type {
		t.Fatal("read back header differs from the description")
	}
	soname := []string(nil)
	if spec.Soname != "" {
		soname = []string{spec.Soname}
	}
	for _, row := range []struct {
		tag  elf.DynTag
		want []string
	}{
		{elf.DT_NEEDED, spec.Needed}, {elf.DT_SONAME, soname},
		{elf.DT_RUNPATH, spec.Runpath}, {elf.DT_RPATH, spec.Rpath},
	} {
		got, err := f.DynString(row.tag)
		if err != nil || !slices.Equal(got, row.want) {
			t.Fatalf("read back %v: got %q, want %q", row.tag, got, row.want)
		}
	}
	return f
}

func TestBuildReadsBack(t *testing.T) {
	t.Run("program", func(t *testing.T) {
		readBack(t, Spec{Class: elf.ELFCLASS64, Data: elf.ELFDATA2LSB, Machine: elf.EM_X86_64, Type: elf.ET_DYN,
			Needed: []string{"libpq.so.5", "libc.so.6"}, Runpath: []string{"$ORIGIN/../lib"}})
	})
	t.Run("library", func(t *testing.T) {
		readBack(t, Spec{Class: elf.ELFCLASS64, Data: elf.ELFDATA2LSB, Machine: elf.EM_X86_64, Type: elf.ET_DYN,
			Needed: []string{"libc.so.6"}, Soname: "libpq.so.5", Runpath: []string{"$ORIGIN/../lib"}})
	})
	t.Run("every_entry_kind_repeated", func(t *testing.T) {
		readBack(t, Spec{Class: elf.ELFCLASS64, Data: elf.ELFDATA2LSB, Machine: elf.EM_X86_64, Type: elf.ET_EXEC,
			Needed: []string{"a", "b", "c"}, Soname: "s", Runpath: []string{"r1", "r2"}, Rpath: []string{"p1", "p2"}})
	})
	t.Run("no_dynamic_strings", func(t *testing.T) {
		readBack(t, Spec{Class: elf.ELFCLASS64, Data: elf.ELFDATA2LSB, Machine: elf.EM_X86_64, Type: elf.ET_REL})
	})
	t.Run("class_32", func(t *testing.T) {
		readBack(t, Spec{Class: elf.ELFCLASS32, Data: elf.ELFDATA2LSB, Machine: elf.EM_386, Type: elf.ET_DYN,
			Needed: []string{"libc.so.6"}, Runpath: []string{"$ORIGIN/../lib"}})
	})
	t.Run("big_endian", func(t *testing.T) {
		readBack(t, Spec{Class: elf.ELFCLASS64, Data: elf.ELFDATA2MSB, Machine: elf.EM_X86_64, Type: elf.ET_DYN,
			Needed: []string{"libc.so.6"}, Runpath: []string{"$ORIGIN/../lib"}})
	})
	t.Run("big_endian_class_32", func(t *testing.T) {
		readBack(t, Spec{Class: elf.ELFCLASS32, Data: elf.ELFDATA2MSB, Machine: elf.EM_PPC, Type: elf.ET_EXEC,
			Needed: []string{"libc.so.6"}, Rpath: []string{"/lib"}})
	})
	t.Run("deterministic", func(t *testing.T) {
		spec := Spec{Class: elf.ELFCLASS64, Data: elf.ELFDATA2LSB, Machine: elf.EM_X86_64, Type: elf.ET_DYN,
			Needed: []string{"libc.so.6"}, Runpath: []string{"$ORIGIN/../lib"}}
		first, err := Build(spec)
		if err != nil {
			t.Fatal(err)
		}
		second, err := Build(spec)
		if err != nil || !bytes.Equal(first, second) || string(first[:4]) != elf.ELFMAG {
			t.Fatal("the same description built different bytes")
		}
	})
	t.Run("compressed", func(t *testing.T) {
		program := Spec{Class: elf.ELFCLASS64, Data: elf.ELFDATA2LSB, Machine: elf.EM_X86_64, Type: elf.ET_DYN,
			Needed: []string{"libpq.so.5", "libc.so.6"}, Runpath: []string{"$ORIGIN/../lib"}}
		class32 := program
		class32.Class, class32.Machine = elf.ELFCLASS32, elf.EM_386
		bigEndian := program
		bigEndian.Data = elf.ELFDATA2MSB
		for _, row := range []struct {
			name              string
			base              Spec
			strings, dynamic  uint64
			section           string
			declared, alignTo uint64
			inflate           bool
		}{
			{"strings", program, 1 << 20, 0, ".dynstr", 1 << 20, 1, true},
			{"strings_64MiB", program, 64 << 20, 0, ".dynstr", 64 << 20, 1, false},
			{"dynamic", program, 0, 1 << 20, ".dynamic", 1 << 20, 8, true},
			{"strings_class_32", class32, 4096, 0, ".dynstr", 4096, 1, true},
			{"dynamic_big_endian", bigEndian, 0, 4096, ".dynamic", 4096, 8, true},
		} {
			t.Run(row.name, func(t *testing.T) {
				plain := readBack(t, row.base).Section(row.section)
				content, err := plain.Data()
				if err != nil {
					t.Fatal(err)
				}
				spec := row.base
				spec.CompressedStrings, spec.CompressedDynamic = row.strings, row.dynamic
				raw, err := Build(spec)
				if err != nil {
					t.Fatal(err)
				}
				f, err := elf.NewFile(bytes.NewReader(raw))
				if err != nil {
					t.Fatalf("read back: %v", err)
				}
				s := f.Section(row.section)
				if s == nil || s.Flags&elf.SHF_COMPRESSED == 0 || s.Flags&elf.SHF_ALLOC != 0 ||
					s.Size != row.declared || s.Addralign != row.alignTo || s.FileSize >= 1<<17 {
					t.Fatalf("read back %s is not the declared compressed section", row.section)
				}
				for _, other := range f.Sections {
					if other != s && other.Flags&elf.SHF_COMPRESSED != 0 {
						t.Fatalf("%s is compressed too", other.Name)
					}
				}
				if !row.inflate {
					return
				}
				// The stream inflates to the declared size: the section's
				// plain content, then zero bytes.
				data, err := s.Data()
				if err != nil || uint64(len(data)) != row.declared || !bytes.Equal(data[:len(content)], content) ||
					bytes.ContainsFunc(data[len(content):], func(r rune) bool { return r != 0 }) {
					t.Fatalf("compressed %s does not inflate to its content and zero bytes", row.section)
				}
				readBack(t, spec)
			})
		}
		short := program
		short.CompressedStrings = 1
		if raw, err := Build(short); err == nil || raw != nil {
			t.Fatal("a declared size below the section content was built")
		}
		wide := class32
		wide.CompressedDynamic = 1 << 32
		if raw, err := Build(wide); err == nil || raw != nil {
			t.Fatal("a declared size beyond the 32-bit class was built")
		}
	})
	t.Run("unsupported_identification", func(t *testing.T) {
		for _, spec := range []Spec{
			{Class: elf.ELFCLASSNONE, Data: elf.ELFDATA2LSB},
			{Class: elf.ELFCLASS64, Data: elf.ELFDATANONE},
		} {
			if raw, err := Build(spec); err == nil || raw != nil {
				t.Fatal("an unsupported class or byte order was built")
			}
		}
	})
}
