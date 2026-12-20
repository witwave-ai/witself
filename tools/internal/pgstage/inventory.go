package pgstage

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const (
	programRole  = "program"
	libraryRole  = "library"
	catalogRole  = "catalog"
	timezoneRole = "timezone"
	noticeRole   = "notice"
	dataRole     = "data"
	runtimeCap   = 1 << 30
)

const (
	snowballNoticeSource = "notice/snowball-2.2.0/COPYING"
	snowballNoticeMember = "postgresql/share/licenses/third-party/snowball-2.2.0/COPYING"
)

var outsideNotices = map[string]string{
	snowballNoticeMember: snowballNoticeSource,
	"postgresql/share/licenses/third-party/boost-1.0/LICENSE_1_0.txt": "notice/boost-1.0/LICENSE_1_0.txt",
	"postgresql/share/licenses/third-party/icu-79.1/LICENSE":          "notice/icu-79.1/LICENSE",
}

var programs = [...]string{"createdb", "initdb", "pg_controldata", "pg_ctl", "postgres", "psql"}

type mappedMember struct {
	Entry  trust.InventoryEntry `json:"entry"`
	Role   string               `json:"role"`
	Source string               `json:"source"`
}

type runtimeInventory struct {
	Members []mappedMember `json:"members"`
	Bytes   uint64         `json:"bytes"`
}

type materializedAlias struct {
	Source       string               `json:"source"`
	Kind         string               `json:"kind"`
	Target       string               `json:"target"`
	TargetMember string               `json:"target_member"`
	Entry        trust.InventoryEntry `json:"entry"`
}

func memberBytes(members []mappedMember) (uint64, error) {
	if len(members) == 0 || len(members) > trust.MaxInventoryEntries {
		return 0, errors.New("inventory member cap")
	}
	var total uint64
	for _, member := range members {
		if member.Entry.Size > trust.MaxArchiveBytes-total {
			return 0, errors.New("inventory byte cap")
		}
		total += member.Entry.Size
	}
	return total, nil
}

func checkNativeInventorySize(bytes uint64) error {
	if bytes > runtimeCap {
		return errors.New("native runtime byte cap")
	}
	return nil
}

func (inv runtimeInventory) ordered() []mappedMember {
	members := slices.Clone(inv.Members)
	slices.SortFunc(members, func(a, b mappedMember) int {
		return strings.Compare(a.Entry.Path, b.Entry.Path)
	})
	return members
}

func validMapping(member mappedMember) bool {
	name := member.Entry.Path
	switch member.Role {
	case programRole:
		return path.Dir(name) == "postgresql/bin" && slices.Contains(programs[:], path.Base(name))
	case libraryRole:
		return strings.HasPrefix(name, "postgresql/lib/")
	case catalogRole:
		return strings.HasPrefix(name, "postgresql/share/") && !strings.HasPrefix(name, "postgresql/share/licenses/")
	case timezoneRole:
		return strings.HasPrefix(name, "postgresql/share/timezone/")
	case noticeRole:
		if source, outside := outsideNotices[name]; outside {
			return member.Source == source
		}
		return strings.HasPrefix(member.Source, "source/") && strings.HasPrefix(name, "postgresql/share/licenses/") &&
			strings.TrimPrefix(name, "postgresql/share/licenses/") == strings.TrimPrefix(member.Source, "source/")
	case dataRole:
		return strings.HasPrefix(name, "postgresql/share/") &&
			!strings.HasPrefix(name, "postgresql/share/timezone/") && !strings.HasPrefix(name, "postgresql/share/licenses/")
	}
	return false
}

func validateInventory(inv runtimeInventory, aliases []materializedAlias) error {
	total, err := memberBytes(inv.Members)
	if err != nil {
		return err
	}
	if inv.Bytes != total {
		return errors.New("inventory byte disagreement")
	}
	byName := make(map[string]mappedMember, len(inv.Members))
	sources := make(map[string]bool, len(inv.Members))
	for _, member := range inv.Members {
		entry := member.Entry
		if !trust.ValidPath(entry.Path) || !trust.ValidPath(member.Source) || member.Source == "" {
			return errors.New("missing or invalid source mapping")
		}
		if _, duplicate := byName[entry.Path]; duplicate || sources[member.Source] {
			return errors.New("duplicate member or source mapping")
		}
		if !validMapping(member) {
			return errors.New("unexplained member")
		}
		if member.Role != noticeRole && member.Source != "stage/"+entry.Path ||
			member.Role == noticeRole && !strings.HasPrefix(member.Source, "source/") && member.Source != outsideNotices[entry.Path] {
			return errors.New("missing or invalid source mapping")
		}
		if !digestPattern.MatchString(entry.SHA256) ||
			entry.Mode != "0644" && entry.Mode != "0755" || entry.Executable != (entry.Mode == "0755") ||
			member.Role == programRole && !entry.Executable {
			return errors.New("inventory digest or mode")
		}
		byName[entry.Path], sources[member.Source] = member, true
	}
	for _, program := range programs {
		if byName["postgresql/bin/"+program].Role != programRole {
			return errors.New("missing program")
		}
	}
	mandatory := [...]struct{ name, role string }{
		{"postgresql/lib/libpq.so.5", libraryRole},
		{"postgresql/lib/libpqwalreceiver.so", libraryRole},
		{"postgresql/share/postgres.bki", catalogRole},
		{"postgresql/share/timezone/UTC", timezoneRole},
		{"postgresql/share/licenses/COPYRIGHT", noticeRole},
	}
	for _, required := range mandatory {
		if byName[required.name].Role != required.role {
			return fmt.Errorf("missing %s", required.role)
		}
	}
	return validateAliases(aliases, byName)
}

func validateAliases(aliases []materializedAlias, members map[string]mappedMember) error {
	if aliases == nil {
		return errors.New("missing alias record")
	}
	seen := make(map[string]bool, len(aliases))
	for _, alias := range aliases {
		name := alias.Entry.Path
		member, present := members[name]
		target, targetPresent := members[alias.TargetMember]
		if !present || !targetPresent || seen[name] || name == alias.TargetMember ||
			(member.Role != timezoneRole && member.Role != libraryRole) || member.Role != target.Role ||
			alias.Entry != member.Entry || alias.Source != member.Source ||
			alias.Entry.Size != target.Entry.Size || alias.Entry.Mode != target.Entry.Mode || alias.Entry.SHA256 != target.Entry.SHA256 {
			return errors.New("unapproved alias mapping")
		}
		switch alias.Kind {
		case "hardlink":
			if alias.Target != target.Source {
				return errors.New("unapproved hardlink target")
			}
		case "symlink":
			if alias.Target == "" || path.IsAbs(alias.Target) || strings.ContainsAny(alias.Target, "\\:\x00") ||
				path.Clean(path.Join(path.Dir(alias.Source), alias.Target)) != target.Source {
				return errors.New("unapproved symlink target")
			}
		default:
			return errors.New("unapproved alias type")
		}
		seen[name] = true
	}
	return nil
}

func checkAliasAgreement(expected, actual []materializedAlias) error {
	if expected == nil || actual == nil {
		return errors.New("missing or null alias list")
	}
	missing := make(map[string]materializedAlias, len(expected))
	for _, row := range expected {
		name := row.Entry.Path
		if _, exists := missing[name]; exists {
			return errors.New("duplicate source alias member")
		}
		missing[name] = row
	}
	for _, row := range actual {
		name := row.Entry.Path
		want, exists := missing[name]
		if !exists {
			return errors.New("extra or duplicate materialized alias member")
		}
		if want != row {
			return errors.New("source and materialized alias row mismatch")
		}
		delete(missing, name)
	}
	if len(missing) != 0 {
		return errors.New("missing materialized alias member")
	}
	return nil
}

func checkMember(filename string, entry trust.InventoryEntry) (os.FileInfo, error) {
	before, err := os.Lstat(filename)
	if err != nil || !before.Mode().IsRegular() {
		return nil, errors.New("member type mismatch")
	}
	if uint64(before.Size()) != entry.Size {
		return nil, errors.New("member size mismatch")
	}
	mode := fs.FileMode(0o644)
	if entry.Executable {
		mode = 0o755
	}
	if runtime.GOOS != "windows" && before.Mode() != mode {
		return nil, errors.New("member mode mismatch")
	}
	file, err := os.Open(filename)
	if err != nil {
		return nil, errors.New("member open failed")
	}
	defer func() { _ = file.Close() }()
	digest := sha256.New()
	after, err := file.Stat()
	if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() || before.Mode() != after.Mode() {
		return nil, errors.New("member identity mismatch")
	}
	n, err := io.Copy(digest, io.LimitReader(file, before.Size()+1))
	if err != nil || n != before.Size() {
		return nil, errors.New("member read mismatch")
	}
	if fmt.Sprintf("%x", digest.Sum(nil)) != entry.SHA256 {
		return nil, errors.New("member digest mismatch")
	}
	current, err := os.Lstat(filename)
	if err != nil || !os.SameFile(before, current) || before.Mode() != current.Mode() ||
		before.Size() != current.Size() || before.ModTime() != current.ModTime() {
		return nil, errors.New("member identity mismatch")
	}
	return before, nil
}

func recheckMappedTree(dir string, inv runtimeInventory) error {
	expected := make(map[string]trust.InventoryEntry, len(inv.Members))
	for _, member := range inv.Members {
		expected[member.Entry.Path] = member.Entry
	}
	seen := make([]os.FileInfo, 0, len(expected))
	err := filepath.WalkDir(dir, func(filename string, d fs.DirEntry, err error) error {
		if err != nil {
			return errors.New("member walk failed")
		}
		if d.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(dir, filename)
		if err != nil {
			return errors.New("member path mismatch")
		}
		name := filepath.ToSlash(relative)
		entry, ok := expected[name]
		if !ok {
			return errors.New("member path mismatch")
		}
		info, err := checkMember(filename, entry)
		if err != nil {
			return err
		}
		for _, previous := range seen {
			if os.SameFile(info, previous) {
				return errors.New("members must be independently materialized")
			}
		}
		seen = append(seen, info)
		delete(expected, name)
		return nil
	})
	if err != nil {
		return err
	}
	if len(expected) != 0 {
		return errors.New("member path mismatch")
	}
	return nil
}
