package pgstage

import (
	"bytes"
	"debug/elf"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const requiredRunpath = "$ORIGIN/../lib"

type elfLinks struct {
	Runpath []string
	Rpath   []string
	Needed  []string
	Soname  []string
}

func validateRunpath(links elfLinks) error {
	if len(links.Rpath) != 0 {
		return errors.New("legacy ELF rpath present")
	}
	if len(links.Runpath) != 1 {
		return errors.New("ELF runpath entry count")
	}
	for _, entry := range strings.Split(links.Runpath[0], ":") {
		if strings.HasPrefix(entry, "/") {
			return errors.New("absolute ELF runpath entry")
		}
	}
	if links.Runpath[0] != requiredRunpath {
		return errors.New("unexpected relative ELF runpath")
	}
	return nil
}

func readELFLinks(f *elf.File) (elfLinks, error) {
	var links elfLinks
	for _, k := range []struct {
		tag    elf.DynTag
		values *[]string
	}{
		{elf.DT_RUNPATH, &links.Runpath}, {elf.DT_RPATH, &links.Rpath},
		{elf.DT_NEEDED, &links.Needed}, {elf.DT_SONAME, &links.Soname},
	} {
		values, err := f.DynString(k.tag)
		if err != nil {
			return elfLinks{}, errors.New("ELF dynamic string read failed")
		}
		*k.values = values
	}
	return links, validateRunpath(links)
}

func inspectELF(filename string, role string) (elfLinks, error) {
	file, err := os.Open(filename)
	if err != nil {
		return elfLinks{}, errors.New("ELF member open failed")
	}
	defer func() { _ = file.Close() }()
	header := make([]byte, 4)
	n, err := io.ReadFull(file, header)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return elfLinks{}, errors.New("ELF header read failed")
	}
	return judgeELF(header[:n], file, role)
}

// inspectELFData applies the member rules of inspectELF to the member's
// bytes themselves.
func inspectELFData(data []byte, role string) (elfLinks, error) {
	return judgeELF(data[:min(len(data), len(elf.ELFMAG))], bytes.NewReader(data), role)
}

// judgeELF applies the member rules after the first four bytes were read:
// header holds those bytes (fewer for a shorter member) and file reads the
// whole member.
func judgeELF(header []byte, file io.ReaderAt, role string) (elfLinks, error) {
	if string(header) != elf.ELFMAG {
		if role == programRole || role == libraryRole {
			return elfLinks{}, errors.New("program or library is not ELF")
		}
		return elfLinks{}, nil
	}
	f, err := elf.NewFile(file)
	if err != nil || f.Class != elf.ELFCLASS64 || f.Machine != elf.EM_X86_64 || f.Data != elf.ELFDATA2LSB {
		return elfLinks{}, errors.New("unexpected ELF type or architecture")
	}
	defer func() { _ = f.Close() }()
	if role == programRole && f.Type != elf.ET_EXEC && f.Type != elf.ET_DYN ||
		role == libraryRole && f.Type != elf.ET_DYN ||
		role != programRole && role != libraryRole {
		return elfLinks{}, errors.New("ELF member role mismatch")
	}
	if compressedDynamic(f) {
		return elfLinks{}, errors.New("compressed ELF dynamic section")
	}
	return readELFLinks(f)
}

// compressedDynamic reports whether the dynamic section that DynString reads,
// or the string table its link names, may be stored compressed. debug/elf
// inflates such a section to the size it declares on every dynamic string
// read, so it is refused before any dynamic entry or string is read.
//
// debug/elf has two spellings of a compressed section. One carries
// SHF_COMPRESSED and a compression header. The other has no such flag: its
// name begins .zdebug and its data begins with ZLIB and a big-endian 64-bit
// size. The second is judged by the name alone and no section data is read,
// so a .zdebug section is refused whether or not it begins with ZLIB. That is
// stricter than debug/elf's own test, on purpose.
func compressedDynamic(f *elf.File) bool {
	dynamic := f.SectionByType(elf.SHT_DYNAMIC)
	if dynamic == nil {
		return false
	}
	compressed := func(s *elf.Section) bool {
		return s.Flags&elf.SHF_COMPRESSED != 0 || strings.HasPrefix(s.Name, ".zdebug")
	}
	if compressed(dynamic) {
		return true
	}
	// A link outside 1..len-1 names no string table; DynString refuses it
	// without reading.
	link := dynamic.Link
	return link > 0 && int(link) < len(f.Sections) && compressed(f.Sections[link])
}

func checkELFClosure(tree string, inv runtimeInventory) error {
	members := make([]elfLinks, 0, len(inv.Members))
	for _, member := range inv.Members {
		links, err := inspectELF(filepath.Join(tree, filepath.FromSlash(member.Entry.Path)), member.Role)
		if err != nil {
			return err
		}
		members = append(members, links)
	}
	return checkELFLinkClosure(inv, members)
}

// checkELFLinkClosure takes the links of every inventory member, in the
// inventory's order, and accepts a needed name only if it is a library member
// directly under postgresql/lib or an approved system library.
func checkELFLinkClosure(inv runtimeInventory, members []elfLinks) error {
	if len(members) != len(inv.Members) {
		return errors.New("ELF dependency closure mismatch")
	}
	libraries := make(map[string]bool)
	for _, member := range inv.Members {
		if member.Role == libraryRole && filepath.ToSlash(filepath.Dir(member.Entry.Path)) == "postgresql/lib" {
			libraries[filepath.Base(member.Entry.Path)] = true
		}
	}
	system := []string{"ld-linux-x86-64.so.2", "libc.so.6", "libdl.so.2", "libgcc_s.so.1", "libm.so.6", "libpthread.so.0", "librt.so.1"}
	for _, links := range members {
		for _, needed := range links.Needed {
			if !libraries[needed] && !slices.Contains(system, needed) {
				return errors.New("ELF dependency closure mismatch")
			}
		}
	}
	return nil
}

func requireLibraryOrigin(resolved, expected string) error {
	if !filepath.IsAbs(resolved) || filepath.Clean(resolved) != filepath.Clean(expected) {
		return errors.New("wrong libpq origin")
	}
	return nil
}
