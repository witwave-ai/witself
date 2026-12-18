// Package elffixture builds minimal ELF files in memory. It exists only to
// build test inputs: no program imports it, and nothing it builds can run.
package elffixture

import (
	"bytes"
	"compress/zlib"
	"debug/elf"
	"encoding/binary"
	"errors"
	"math"
)

// Spec describes one ELF file. Each string in Needed, Runpath and Rpath
// becomes its own dynamic entry, in order. An empty Soname writes no soname
// entry.
//
// CompressedStrings and CompressedDynamic, when not zero, store the dynamic
// string table or the dynamic section compressed, as debug/elf reads one: the
// section carries SHF_COMPRESSED and not SHF_ALLOC, and holds a compression
// header that declares this many bytes followed by a zlib stream of exactly
// that many bytes, the section's content and then zero bytes. A declared
// size below the content's is refused. Zero stores the section plainly.
//
// ZdebugStrings and ZdebugDynamic, when not zero, store the same section in
// the other form debug/elf inflates: the section is named .zdebug_dynstr or
// .zdebug_dynamic, keeps its plain flags (no SHF_COMPRESSED), and holds the
// four bytes ZLIB, this many bytes as a big-endian 64-bit size, and a zlib
// stream of exactly that many bytes, the section's content and then zero
// bytes. A declared size below the content's is refused, and so is one
// section given both forms.
type Spec struct {
	Class   elf.Class
	Data    elf.Data
	Machine elf.Machine
	Type    elf.Type
	Needed  []string
	Soname  string
	Runpath []string
	Rpath   []string

	CompressedStrings uint64
	CompressedDynamic uint64

	ZdebugStrings uint64
	ZdebugDynamic uint64
}

// sizes holds the per-class header, section header and dynamic entry sizes,
// and the word size that aligns a compression header.
type sizes struct {
	header, program, section, dynamic, word int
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
		size = sizes{header: 64, program: 56, section: 64, dynamic: 16, word: 8}
	case elf.ELFCLASS32:
		size = sizes{header: 52, program: 32, section: 40, dynamic: 8, word: 4}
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

	type section struct {
		name, kind     uint32
		flags          elf.SectionFlag
		offset, length int
		link           uint32
		align, entsize int
	}
	dynstr := section{name: dynstrName, kind: uint32(elf.SHT_STRTAB), flags: elf.SHF_ALLOC, align: 1}
	dynsec := section{name: dynamicName, kind: uint32(elf.SHT_DYNAMIC), flags: elf.SHF_ALLOC | elf.SHF_WRITE,
		link: 1, align: 8, entsize: size.dynamic}
	stored := [2][]byte{strtab, dynamic.Bytes()}
	for i, row := range []struct {
		section          *section
		declared, zdebug uint64
		zdebugName       string
	}{
		{&dynstr, spec.CompressedStrings, spec.ZdebugStrings, ".zdebug_dynstr"},
		{&dynsec, spec.CompressedDynamic, spec.ZdebugDynamic, ".zdebug_dynamic"},
	} {
		var err error
		if row.zdebug != 0 {
			if row.declared != 0 {
				return nil, errors.New("one section given both compressed forms")
			}
			if stored[i], err = zdebugStored(stored[i], row.zdebug); err != nil {
				return nil, err
			}
			// The new name is appended to the section name table, so a spec
			// without this form keeps its bytes.
			row.section.name = uint32(len(names))
			names = append(names, row.zdebugName+"\x00"...)
			continue
		}
		if row.declared == 0 {
			continue
		}
		stored[i], err = compressed(spec.Class, order, stored[i], row.declared, uint64(row.section.align))
		if err != nil {
			return nil, err
		}
		// debug/elf inflates only a compressed section that is not
		// allocated; the section is aligned for its compression header.
		row.section.flags = row.section.flags&^elf.SHF_ALLOC | elf.SHF_COMPRESSED
		row.section.align = size.word
	}

	strtabOffset := size.header
	dynamicOffset := align(strtabOffset+len(stored[0]), 8)
	namesOffset := dynamicOffset + len(stored[1])
	sectionOffset := align(namesOffset+len(names), 8)
	dynstr.offset, dynstr.length = strtabOffset, len(stored[0])
	dynsec.offset, dynsec.length = dynamicOffset, len(stored[1])

	sections := []section{
		{},
		dynstr,
		dynsec,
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
	out.Write(stored[0])
	pad(out, dynamicOffset)
	out.Write(stored[1])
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

// compressed returns an ELF compression header that declares size bytes of
// the given alignment, followed by a zlib stream of content and then zero
// bytes up to size.
func compressed(class elf.Class, order binary.ByteOrder, content []byte, size, alignment uint64) ([]byte, error) {
	out := new(bytes.Buffer)
	var err error
	if class == elf.ELFCLASS64 {
		err = binary.Write(out, order, elf.Chdr64{Type: uint32(elf.COMPRESS_ZLIB), Size: size, Addralign: alignment})
	} else {
		if size > math.MaxUint32 {
			return nil, errors.New("declared compressed size exceeds the ELF class")
		}
		err = binary.Write(out, order, elf.Chdr32{Type: uint32(elf.COMPRESS_ZLIB), Size: uint32(size), Addralign: uint32(alignment)})
	}
	if err != nil {
		return nil, err
	}
	return deflate(out, content, size)
}

// zdebugStored returns the four bytes ZLIB and size as a big-endian 64-bit
// number, followed by a zlib stream of content and then zero bytes up to
// size: what debug/elf inflates in a section without SHF_COMPRESSED whose
// name begins .zdebug.
func zdebugStored(content []byte, size uint64) ([]byte, error) {
	out := bytes.NewBufferString("ZLIB")
	if err := binary.Write(out, binary.BigEndian, size); err != nil {
		return nil, err
	}
	return deflate(out, content, size)
}

// deflate appends to out a zlib stream of content and then zero bytes up to
// size, and returns out's bytes. The zero bytes are streamed, never held.
func deflate(out *bytes.Buffer, content []byte, size uint64) ([]byte, error) {
	if size < uint64(len(content)) {
		return nil, errors.New("declared compressed size below the section content")
	}
	stream, err := zlib.NewWriterLevel(out, zlib.BestSpeed)
	if err != nil {
		return nil, err
	}
	if _, err := stream.Write(content); err != nil {
		return nil, err
	}
	zeros := make([]byte, 64<<10)
	for left := size - uint64(len(content)); left > 0; {
		n := min(left, uint64(len(zeros)))
		if _, err := stream.Write(zeros[:n]); err != nil {
			return nil, err
		}
		left -= n
	}
	if err := stream.Close(); err != nil {
		return nil, err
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
