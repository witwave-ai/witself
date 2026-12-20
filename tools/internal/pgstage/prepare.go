package pgstage

import (
	"bytes"
	"debug/elf"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func hardening(data []byte, role, name string) error {
	f, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	relro, stack := false, false
	for _, p := range f.Progs {
		if p.Flags&(elf.PF_W|elf.PF_X) == elf.PF_W|elf.PF_X {
			return errors.New("writable executable segment")
		}
		switch p.Type {
		case elf.PT_GNU_RELRO:
			relro = p.Memsz > 0
		case elf.PT_GNU_STACK:
			if p.Flags&elf.PF_X != 0 {
				return errors.New("executable stack")
			}
			stack = true
		}
	}
	if !relro || !stack {
		return errors.New("missing RELRO or stack header")
	}
	if role != programRole {
		return nil
	}
	if compressedDynamic(f) {
		return errors.New("compressed dynamic section")
	}
	flags, err := f.DynValue(elf.DT_FLAGS_1)
	if err != nil || len(flags) != 1 || f.Type != elf.ET_DYN || flags[0]&uint64(elf.DF_1_PIE) == 0 {
		return errors.New("program is not PIE")
	}
	if flags[0]&uint64(elf.DF_1_NOW) == 0 {
		return errors.New("missing immediate binding")
	}
	if name == "postgresql/bin/postgres" {
		symbols, err := f.ImportedSymbols()
		if err != nil || !slices.ContainsFunc(symbols, func(s elf.ImportedSymbol) bool { return s.Name == "__stack_chk_fail" }) {
			return errors.New("missing stack protector import")
		}
	}
	return nil
}

func noticeBytes(out string, n notice) ([]byte, error) {
	file, ok := strings.CutPrefix(n.Source, "source/")
	base := "source"
	if !ok {
		base = "downloads"
		file = licenseFiles[n.Source]
	}
	resolved, err := relativeArtifact(filepath.Join(out, base), file)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(resolved)
	if err != nil {
		return nil, err
	}
	data := raw
	if n.Spans != nil {
		data = nil
		for _, span := range n.Spans {
			if span[0] < 0 || span[0] >= span[1] || span[1] > len(raw) {
				return nil, errors.New("notice range outside source")
			}
			data = append(data, raw[span[0]:span[1]]...)
		}
	}
	if len(data) == 0 || uint64(len(data)) != n.Size || stageDigest(data) != n.SHA256 {
		return nil, errors.New("notice size or digest mismatch")
	}
	return data, nil
}

type preparation struct {
	roles   map[string]string
	zones   int
	notices []notice
	build   buildRecord
	version func(string) (string, error)
}

func (p preparation) run(out string) error {
	stage, art, packer := filepath.Join(out, "stage"), filepath.Join(out, "artifacts"), filepath.Join(out, "packer-stage")
	before, err := scanInstall(stage)
	if err != nil {
		return err
	}
	selected, err := before.selectFiles(p.roles, p.zones)
	if err != nil {
		return err
	}
	projection, err := before.project(selected)
	if err != nil {
		return err
	}
	for _, dir := range []string{art, packer, filepath.Join(out, "prefix-a"), filepath.Join(out, "prefix b")} {
		if err := os.Mkdir(dir, 0700); err != nil {
			return err
		}
	}
	if err := writeRecord(filepath.Join(art, "source-aliases.json"), projection); err != nil {
		return err
	}
	root, err := os.OpenRoot(filepath.Join(stage, "witself-logical-prefix"))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	table := map[string]notice{}
	for _, n := range p.notices {
		name := licenseRoot + n.Path
		if selected[name] != "" || !validMapping(mappedNotice(name, n.Source)) {
			return errStageNotice
		}
		table[name] = n
		selected[name] = noticeRole
	}
	stageMap := stageMapping{Role: pgRole, Major: sourceMajor, Minor: uint64(p.build.CurrentMinor), Target: linuxAMD64Stage, Aliases: []stageAlias{}}
	copied := aliasRecord{Aliases: []materializedAlias{}}
	first := map[inode]string{}
	for _, name := range slices.Sorted(maps.Keys(selected)) {
		role := selected[name]
		var data []byte
		var alias materializedAlias
		if role == noticeRole {
			data, err = noticeBytes(out, table[name])
			stageMap.Notices = append(stageMap.Notices, name)
		} else {
			data, alias, err = copySource(root, name, first)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if bytes.Contains(data, []byte(out)) {
			return errors.New("output path in member")
		}
		if role == programRole || role == libraryRole {
			if err := hardening(data, role, name); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		entry := entryFor(name, role, stageDigest(data), int64(len(data)))
		if role != noticeRole {
			original := name
			if alias.Kind == "symlink" {
				original = alias.TargetMember
			}
			if before[original].digest != entry.SHA256 {
				return errors.New("raw file digest changed")
			}
		}
		file := filepath.Join(packer, "members", name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			return err
		}
		if err := writeNew(file, data, stageFileMode(entry)); err != nil {
			return err
		}
		info, err := checkMember(file, entry)
		if err != nil || !singleStageFile(info) {
			return errStageIdentity
		}
		stageMap.Members = append(stageMap.Members, stageMember{Path: name, Source: "members/" + name, Mode: entry.Mode, Size: entry.Size, SHA256: entry.SHA256})
		if alias.Kind != "" {
			alias.Entry, alias.Source = entry, "stage/"+name
			copied.Aliases = append(copied.Aliases, alias)
			stageMap.Aliases = append(stageMap.Aliases, stageAlias{Path: name, Target: alias.TargetMember})
		}
	}
	if err := checkAliasAgreement(projection.Aliases, copied.Aliases); err != nil {
		return err
	}
	inv, err := validateStageMapping(stageMap)
	if err != nil {
		return err
	}
	if err := checkELFClosure(filepath.Join(packer, "members"), inv); err != nil {
		return err
	}
	p.build.Versions = map[string]string{}
	for _, program := range programs {
		version, err := p.version(filepath.Join(packer, "members/postgresql/bin", program))
		if err != nil {
			return err
		}
		p.build.Versions[program] = version
	}
	if err := p.build.validate(); err != nil {
		return err
	}
	after, err := scanInstall(stage)
	if err != nil || !before.equal(after) {
		return errors.New("raw stage changed during copy")
	}
	if err := writeRecord(filepath.Join(packer, "stage.json"), stageMap); err != nil {
		return err
	}
	for name, record := range map[string]any{"aliases.json": copied, "inventory.json": inv, "build.json": p.build} {
		if err := writeRecord(filepath.Join(art, name), record); err != nil {
			return err
		}
	}
	return checkPrepared(out)
}

func mappedNotice(name, source string) mappedMember {
	m := mappedMember{Role: noticeRole, Source: source}
	m.Entry.Path = name
	return m
}

// Check the records as written. Neither the packer nor the native tests
// alone can detect disagreement across this boundary.
func checkPrepared(out string) error {
	art := filepath.Join(out, "artifacts")
	raw, err := os.ReadFile(filepath.Join(out, "packer-stage/stage.json"))
	if err != nil {
		return err
	}
	stage, err := decodeStageMapping(raw)
	if err != nil {
		return err
	}
	got, err := validateStageMapping(stage)
	if err != nil {
		return err
	}
	inv, err := readRecord[runtimeInventory](filepath.Join(art, "inventory.json"))
	if err != nil || inv.Bytes != got.Bytes || !slices.Equal(inv.Members, got.Members) {
		return errors.New("stage inventory mismatch")
	}
	source, err := readRecord[aliasRecord](filepath.Join(art, "source-aliases.json"))
	if err != nil {
		return err
	}
	copies, err := readRecord[aliasRecord](filepath.Join(art, "aliases.json"))
	if err != nil {
		return err
	}
	if err := checkAliasAgreement(source.Aliases, copies.Aliases); err != nil {
		return err
	}
	if err := validateInventory(inv, copies.Aliases); err != nil {
		return err
	}
	pairs := map[string]string{}
	for _, a := range copies.Aliases {
		pairs[a.Entry.Path] = a.TargetMember
	}
	if len(pairs) != len(stage.Aliases) {
		return errStageAlias
	}
	for _, a := range stage.Aliases {
		if pairs[a.Path] != a.Target {
			return errStageAlias
		}
	}
	return nil
}
