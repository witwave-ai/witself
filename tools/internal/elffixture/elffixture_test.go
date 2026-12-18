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
