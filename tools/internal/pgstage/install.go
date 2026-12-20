package pgstage

import (
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const (
	timezoneCount = 598
	excluded      = "exclude"
)

// The SDK and tools are accounted for even though they are never shipped.
//
//go:embed install.txt
var installTable string

func installRoles() (map[string]string, error) {
	roles := map[string]string{}
	for _, name := range programs {
		roles["postgresql/bin/"+name] = programRole
	}
	for line := range strings.Lines(installTable) {
		role, name, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || roles[name] != "" || !trust.ValidPath(name) || role != excluded && role != stageMemberRole(name) {
			return nil, errors.New("invalid install table")
		}
		roles[name] = role
	}
	return roles, nil
}

type rawFile struct {
	info         fs.FileInfo
	digest, link string
}

type rawTree map[string]rawFile

func (r rawTree) equal(other rawTree) bool {
	return maps.EqualFunc(r, other, func(a, b rawFile) bool {
		return sameStageObject(a.info, b.info) && a.digest == b.digest && a.link == b.link
	})
}

// Walk the complete DESTDIR, including excluded objects and directories.
// Only names below the logical prefix are eligible for selection.
func scanInstall(stage string) (rawTree, error) {
	tree := rawTree{}
	err := filepath.WalkDir(stage, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(stage, file)
		if err != nil {
			return err
		}
		if rel == "." || rel == "witself-logical-prefix" {
			if !info.IsDir() {
				return errStageTree
			}
			tree[rel] = rawFile{info: info}
			return nil
		}
		name, ok := strings.CutPrefix(rel, "witself-logical-prefix/")
		if !ok || !trust.ValidPath(name) || strings.ContainsAny(name, "\t\n\r") || name != "postgresql" && !strings.HasPrefix(name, "postgresql/") {
			return errStageTree
		}
		item := rawFile{info: info}
		switch {
		case info.IsDir():
		case info.Mode().IsRegular():
			f, err := os.Open(file)
			if err != nil {
				return err
			}
			_, item.digest, err = readStagePayload(f, info.Size(), false)
			if err := errors.Join(err, f.Close()); err != nil {
				return err
			}
		case info.Mode()&os.ModeSymlink != 0:
			item.link, err = os.Readlink(file)
			if err != nil {
				return err
			}
		default:
			return errStageTree
		}
		tree[name] = item
		return nil
	})
	return tree, err
}

func (r rawTree) selectFiles(roles map[string]string, zones int) (map[string]string, error) {
	selected := map[string]string{}
	dirs := map[string]bool{".": true, "witself-logical-prefix": true}
	count := 0
	for name, f := range r {
		if f.info.IsDir() {
			continue
		}
		role, known := roles[name]
		if strings.HasPrefix(name, "postgresql/share/timezone/") {
			role = timezoneRole
			count++
		} else if !known {
			return nil, fmt.Errorf("unknown install file %s", name)
		}
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			dirs[dir] = true
		}
		if role != excluded {
			selected[name] = role
		}
	}
	for name := range roles {
		if f, ok := r[name]; !ok || f.info.IsDir() {
			return nil, fmt.Errorf("missing install file %s", name)
		}
	}
	if count != zones {
		return nil, errors.New("timezone count mismatch")
	}
	for name, f := range r {
		if f.info.IsDir() && !dirs[name] {
			return nil, fmt.Errorf("unknown install directory %s", name)
		}
	}
	return selected, nil
}

type inode struct{ device, number uint64 }

func fileID(info fs.FileInfo) inode {
	s := stageStat(info)
	return inode{s.FieldByName("Dev").Uint(), s.FieldByName("Ino").Uint()}
}

func entryFor(name, role, digest string, size int64) trust.InventoryEntry {
	e := trust.InventoryEntry{Path: name, Mode: "0644", SHA256: digest, Size: uint64(size)}
	if role == programRole || role == libraryRole {
		e.Mode = "0755"
		e.Executable = true
	}
	return e
}

// Project aliases before creating members. Group *all* regular files so
// that links to excluded files or outside DESTDIR cannot disappear.
func (r rawTree) project(selected map[string]string) (aliasRecord, error) {
	groups := map[inode][]string{}
	for name, item := range r {
		if item.info.Mode().IsRegular() && !singleStageFile(item.info) {
			key := fileID(item.info)
			groups[key] = append(groups[key], name)
		}
	}
	targets := map[string]string{}
	for _, names := range groups {
		first := slices.Min(names)
		if uint64(len(names)) != stageStat(r[first].info).FieldByName("Nlink").Uint() {
			return aliasRecord{}, errors.New("hard link outside stage")
		}
		for _, name := range names {
			if (selected[name] == "") != (selected[first] == "") {
				return aliasRecord{}, errors.New("hard link crosses selection")
			}
			if name != first {
				targets[name] = first
			}
		}
	}
	result := aliasRecord{Aliases: []materializedAlias{}}
	for _, name := range slices.Sorted(maps.Keys(selected)) {
		target := targets[name]
		kind, text := "hardlink", "stage/"+target
		if link := r[name].link; link != "" {
			if path.IsAbs(link) || strings.ContainsAny(link, "\\:") {
				return result, errors.New("invalid symbolic link")
			}
			kind, text, target = "symlink", link, path.Join(path.Dir(name), link)
		} else if target == "" {
			continue
		}
		role := selected[name]
		if target == name || selected[target] != role || role != libraryRole && role != timezoneRole || targets[target] != "" || !r[target].info.Mode().IsRegular() {
			return result, errors.New("invalid alias target")
		}
		t := r[target]
		result.Aliases = append(result.Aliases, materializedAlias{Source: "stage/" + name, Kind: kind, Target: text, TargetMember: target, Entry: entryFor(name, role, t.digest, t.info.Size())})
	}
	return result, nil
}

// Observe links again in byte order while opening the files to copy. This
// pass has no access to the projection or its inode groups.
func copySource(root *os.Root, name string, first map[inode]string) ([]byte, materializedAlias, error) {
	var alias materializedAlias
	info, err := root.Lstat(name)
	if err != nil {
		return nil, alias, err
	}
	original := name
	if info.Mode()&os.ModeSymlink != 0 {
		text, err := root.Readlink(name)
		if err != nil || path.IsAbs(text) {
			return nil, alias, errStageAlias
		}
		original = path.Join(path.Dir(name), text)
		if !trust.ValidPath(original) {
			return nil, alias, errStageAlias
		}
		alias = materializedAlias{Kind: "symlink", Target: text, TargetMember: original}
	} else if info.Mode().IsRegular() && !singleStageFile(info) {
		key := fileID(info)
		if target, ok := first[key]; ok {
			alias = materializedAlias{Kind: "hardlink", Target: "stage/" + target, TargetMember: target}
		} else {
			first[key] = name
		}
	}
	originalInfo, err := root.Lstat(original)
	if err != nil || !originalInfo.Mode().IsRegular() {
		return nil, alias, errStageAlias
	}
	data, err := root.ReadFile(original)
	return data, alias, err
}
