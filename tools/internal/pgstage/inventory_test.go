package pgstage

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func fixtureMember(name, role string, data []byte) mappedMember {
	mode := "0644"
	if role == programRole {
		mode = "0755"
	}
	source := "stage/" + name
	if role == noticeRole {
		source = "source/" + strings.TrimPrefix(name, "postgresql/share/licenses/")
	}
	return mappedMember{Role: role, Source: source, Entry: trust.InventoryEntry{
		Path: name, Size: uint64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data)), Mode: mode, Executable: mode == "0755",
	}}
}

func fixtureInventory(data []byte) runtimeInventory {
	members := make([]mappedMember, 0, 11)
	for _, name := range programs {
		members = append(members, fixtureMember("postgresql/bin/"+name, programRole, nil))
	}
	for _, x := range []struct{ name, role string }{
		{"postgresql/lib/libpq.so.5", libraryRole},
		{"postgresql/lib/libpqwalreceiver.so", libraryRole},
		{"postgresql/share/postgres.bki", catalogRole},
		{"postgresql/share/timezone/UTC", timezoneRole},
		{"postgresql/share/licenses/COPYRIGHT", noticeRole},
	} {
		content := []byte(nil)
		if x.role == catalogRole {
			content = data
		}
		members = append(members, fixtureMember(x.name, x.role, content))
	}
	return runtimeInventory{Members: members, Bytes: uint64(len(data))}
}

func fixtureTimezoneAlias(inv *runtimeInventory, kind string) materializedAlias {
	target := "postgresql/share/timezone/UTC"
	member := fixtureMember("postgresql/share/timezone/GMT", timezoneRole, nil)
	inv.Members = append(inv.Members, member)
	reference := "stage/" + target
	if kind == "symlink" {
		reference = "UTC"
	}
	return materializedAlias{Source: member.Source, Kind: kind, Target: reference, TargetMember: target, Entry: member.Entry}
}

func writeFixtureTree(t *testing.T, tree string, inv runtimeInventory, catalog []byte) {
	t.Helper()
	for _, member := range inv.Members {
		name := filepath.Join(tree, filepath.FromSlash(member.Entry.Path))
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal("fixture parent creation failed")
		}
		var data []byte
		if member.Role == catalogRole {
			data = catalog
		}
		mode := os.FileMode(0o644)
		if member.Entry.Executable {
			mode = 0o755
		}
		if err := os.WriteFile(name, data, mode); err != nil {
			t.Fatal("fixture member write failed")
		}
		if err := os.Chmod(name, mode); err != nil {
			t.Fatal("fixture member mode failed")
		}
	}
}

func TestPostgres16RuntimeInventory(t *testing.T) {
	valid := fixtureInventory(nil)
	if err := validateInventory(valid, []materializedAlias{}); err != nil {
		t.Fatal(err)
	}
	omissions := []struct{ suffix, want string }{
		{"/pg_ctl", "missing program"},
		{"/libpq.so.5", "missing library"},
		{"/postgres.bki", "missing catalog"},
		{"/UTC", "missing timezone"},
		{"/COPYRIGHT", "missing notice"},
	}
	executed := 0
	for _, row := range omissions {
		inv := fixtureInventory(nil)
		inv.Members = slices.DeleteFunc(inv.Members, func(m mappedMember) bool { return strings.HasSuffix(m.Entry.Path, row.suffix) })
		if len(inv.Members) != len(valid.Members)-1 {
			t.Fatal("inventory fixture omission did not execute")
		}
		wantError(t, "required member omission", validateInventory(inv, []materializedAlias{}), row.want)
		executed++
	}
	if executed != 5 {
		t.Fatal("required inventory omission census")
	}

	inv := fixtureInventory(nil)
	inv.Members = append(inv.Members, inv.Members[0])
	wantError(t, "duplicate target", validateInventory(inv, []materializedAlias{}), "duplicate member or source mapping")
	inv = fixtureInventory(nil)
	inv.Members = append(inv.Members, fixtureMember("postgresql/bin/pg_config", programRole, nil))
	wantError(t, "unexplained program", validateInventory(inv, []materializedAlias{}), "unexplained member")
	inv = fixtureInventory(nil)
	inv.Members[0].Source = ""
	wantError(t, "missing source mapping", validateInventory(inv, []materializedAlias{}), "missing or invalid source mapping")
	inv = fixtureInventory(nil)
	inv.Members[0].Entry.Mode = "0644"
	wantError(t, "mode drift", validateInventory(inv, []materializedAlias{}), "inventory digest or mode")

	projection := []materializedAlias{{
		Source:       "stage/postgresql/share/timezone/GMT",
		Kind:         "symlink",
		Target:       "UTC",
		TargetMember: "postgresql/share/timezone/UTC",
		Entry:        fixtureMember("postgresql/share/timezone/GMT", timezoneRole, nil).Entry,
	}}
	accepted := 0
	for _, kind := range []string{"hardlink", "symlink"} {
		inv = fixtureInventory(nil)
		alias := fixtureTimezoneAlias(&inv, kind)
		if err := validateInventory(inv, []materializedAlias{alias}); err != nil {
			t.Fatal(err)
		}
		if kind == "symlink" {
			if err := checkAliasAgreement(projection, []materializedAlias{alias}); err != nil {
				t.Fatal(err)
			}
		}
		accepted++
	}
	if accepted != 2 {
		t.Fatal("timezone alias admission census")
	}
	alias := fixtureTimezoneAlias(&valid, "symlink")
	alias.Target = "../../bin/postgres"
	wantError(t, "alias escaping role", validateInventory(valid, []materializedAlias{alias}), "unapproved symlink target")
	alias.Target = "UTC"
	wantError(t, "duplicate alias target declaration", validateInventory(valid, []materializedAlias{alias, alias}), "unapproved alias mapping")

	tree := t.TempDir()
	writeFixtureTree(t, tree, valid, nil)
	actual := []materializedAlias{alias}
	wantError(t, "dropped materialized alias", checkAliasAgreement(projection, actual[:0]), "missing materialized alias member")
	if runtime.GOOS != "windows" {
		if err := recheckMappedTree(tree, valid); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(tree, "postgresql", "share", "timezone")
		destination := filepath.Join(p, "GMT")
		if err := os.Remove(destination); err != nil {
			t.Fatal("fixture alias removal failed")
		}
		if err := os.Symlink("UTC", destination); err != nil {
			t.Fatal("fixture symbolic link failed")
		}
		wantError(t, "unmaterialized symbolic link", recheckMappedTree(tree, valid), "member type mismatch")
		if err := os.Remove(destination); err != nil {
			t.Fatal("fixture alias removal failed")
		}
		if err := os.Link(filepath.Join(p, "UTC"), destination); err != nil {
			t.Fatal("fixture hard link failed")
		}
		wantError(t, "unmaterialized hard link", recheckMappedTree(tree, valid), "members must be independently materialized")
	}
}
