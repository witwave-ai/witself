package pgstage

import (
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
	if n != len(header) || string(header) != elf.ELFMAG {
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
	return readELFLinks(f)
}

func checkELFClosure(tree string, inv runtimeInventory) error {
	libraries := make(map[string]bool)
	members := make([]elfLinks, 0, len(inv.Members))
	for _, member := range inv.Members {
		links, err := inspectELF(filepath.Join(tree, filepath.FromSlash(member.Entry.Path)), member.Role)
		if err != nil {
			return err
		}
		if member.Role == libraryRole && filepath.ToSlash(filepath.Dir(member.Entry.Path)) == "postgresql/lib" {
			libraries[filepath.Base(member.Entry.Path)] = true
		}
		members = append(members, links)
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
