// Package elffixture builds minimal ELF files in memory. It exists only to
// build test inputs: no program imports it, and nothing it builds can run.
package elffixture

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"errors"
)

// Spec describes one ELF file. Each string in Needed, Runpath and Rpath
// becomes its own dynamic entry, in order. An empty Soname writes no soname
// entry.
type Spec struct {
	Class   elf.Class
	Data    elf.Data
	Machine elf.Machine
	Type    elf.Type
	Needed  []string
	Soname  string
	Runpath []string
	Rpath   []string
}

// sizes holds the per-class header, section header and dynamic entry sizes.
type sizes struct {
	header, program, section, dynamic int
}

// Build returns an ELF file with a header, a dynamic string table, a dynamic
// section and the section headers debug/elf needs to read the dynamic
// strings. It has no program headers and no code.
func Build(spec Spec) ([]byte, error) {
	var order binary.ByteOrder
	switch spec.Data {
	case elf.ELFDATA2LSB:
		order = binary.LittleEndian
	case elf.ELFDATA2MSB:
		order = binary.BigEndian
	default:
		return nil, errors.New("unsupported ELF byte order")
	}
	var size sizes
	switch spec.Class {
	case elf.ELFCLASS64:
		size = sizes{header: 64, program: 56, section: 64, dynamic: 16}
	case elf.ELFCLASS32:
		size = sizes{header: 52, program: 32, section: 40, dynamic: 8}
	default:
		return nil, errors.New("unsupported ELF class")
	}

	strtab := []byte{0}
	add := func(value string) uint64 {
		offset := uint64(len(strtab))
		strtab = append(append(strtab, value...), 0)
		return offset
	}
	type entry struct {
		tag   elf.DynTag
		value uint64
	}
	var entries []entry
	for _, name := range spec.Needed {
		entries = append(entries, entry{elf.DT_NEEDED, add(name)})
	}
	if spec.Soname != "" {
		entries = append(entries, entry{elf.DT_SONAME, add(spec.Soname)})
	}
	for _, value := range spec.Runpath {
		entries = append(entries, entry{elf.DT_RUNPATH, add(value)})
	}
	for _, value := range spec.Rpath {
		entries = append(entries, entry{elf.DT_RPATH, add(value)})
	}
	entries = append(entries, entry{elf.DT_NULL, 0})

	dynamic := new(bytes.Buffer)
	for _, e := range entries {
		var err error
		if spec.Class == elf.ELFCLASS64 {
			err = binary.Write(dynamic, order, elf.Dyn64{Tag: int64(e.tag), Val: e.value})
		} else {
			err = binary.Write(dynamic, order, elf.Dyn32{Tag: int32(e.tag), Val: uint32(e.value)})
		}
		if err != nil {
			return nil, err
		}
	}
	names := []byte("\x00.dynstr\x00.dynamic\x00.shstrtab\x00")
	const dynstrName, dynamicName, shstrtabName = 1, 9, 18

	strtabOffset := size.header
	dynamicOffset := align(strtabOffset+len(strtab), 8)
	namesOffset := dynamicOffset + dynamic.Len()
	sectionOffset := align(namesOffset+len(names), 8)

	type section struct {
		name, kind     uint32
		flags          elf.SectionFlag
		offset, length int
		link           uint32
		align, entsize int
	}
	sections := []section{
		{},
		{name: dynstrName, kind: uint32(elf.SHT_STRTAB), flags: elf.SHF_ALLOC, offset: strtabOffset, length: len(strtab), align: 1},
		{name: dynamicName, kind: uint32(elf.SHT_DYNAMIC), flags: elf.SHF_ALLOC | elf.SHF_WRITE, offset: dynamicOffset,
			length: dynamic.Len(), link: 1, align: 8, entsize: size.dynamic},
		{name: shstrtabName, kind: uint32(elf.SHT_STRTAB), offset: namesOffset, length: len(names), align: 1},
	}

	var ident [elf.EI_NIDENT]byte
	copy(ident[:], elf.ELFMAG)
	ident[elf.EI_CLASS] = byte(spec.Class)
	ident[elf.EI_DATA] = byte(spec.Data)
	ident[elf.EI_VERSION] = byte(elf.EV_CURRENT)
	ident[elf.EI_OSABI] = byte(elf.ELFOSABI_NONE)

	out := new(bytes.Buffer)
	var err error
	if spec.Class == elf.ELFCLASS64 {
		err = binary.Write(out, order, elf.Header64{
			Ident: ident, Type: uint16(spec.Type), Machine: uint16(spec.Machine), Version: uint32(elf.EV_CURRENT),
			Shoff: uint64(sectionOffset), Ehsize: uint16(size.header), Phentsize: uint16(size.program),
			Shentsize: uint16(size.section), Shnum: uint16(len(sections)), Shstrndx: uint16(len(sections) - 1),
		})
	} else {
		err = binary.Write(out, order, elf.Header32{
			Ident: ident, Type: uint16(spec.Type), Machine: uint16(spec.Machine), Version: uint32(elf.EV_CURRENT),
			Shoff: uint32(sectionOffset), Ehsize: uint16(size.header), Phentsize: uint16(size.program),
			Shentsize: uint16(size.section), Shnum: uint16(len(sections)), Shstrndx: uint16(len(sections) - 1),
		})
	}
	if err != nil {
		return nil, err
	}
	out.Write(strtab)
	pad(out, dynamicOffset)
	out.Write(dynamic.Bytes())
	out.Write(names)
	pad(out, sectionOffset)
	for _, s := range sections {
		if spec.Class == elf.ELFCLASS64 {
			err = binary.Write(out, order, elf.Section64{
				Name: s.name, Type: s.kind, Flags: uint64(s.flags), Off: uint64(s.offset), Size: uint64(s.length),
				Link: s.link, Addralign: uint64(s.align), Entsize: uint64(s.entsize),
			})
		} else {
			err = binary.Write(out, order, elf.Section32{
				Name: s.name, Type: s.kind, Flags: uint32(s.flags), Off: uint32(s.offset), Size: uint32(s.length),
				Link: s.link, Addralign: uint32(s.align), Entsize: uint32(s.entsize),
			})
		}
		if err != nil {
			return nil, err
		}
	}
	return out.Bytes(), nil
}

func align(offset, to int) int {
	return (offset + to - 1) / to * to
}

func pad(out *bytes.Buffer, offset int) {
	for out.Len() < offset {
		out.WriteByte(0)
	}
}
