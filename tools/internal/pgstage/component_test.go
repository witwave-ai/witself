package pgstage

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func fixtureArchive() trust.Archive {
	return trust.Archive{Name: archiveName, Format: "zip", SHA256: strings.Repeat("0", 64), Size: trust.MaxArchiveBytes}
}

func TestPostgres16ComponentSet(t *testing.T) {
	inv := fixtureInventory([]byte("catalog"))
	current, err := declaredComponent(inv, fixtureArchive(), schemaTarget)
	if err != nil {
		t.Fatal(err)
	}
	if current.Role != "postgresql" || current.Version != "16.16" || current.PostgreSQL.Version != "16.16" ||
		current.PostgreSQL.Distribution != "postgresql-source" || current.PostgreSQL.Build != "000000000000" ||
		current.PostgreSQL.Major != 16 || current.PostgreSQL.DataLayoutVersion != 1 ||
		current.Schema != (trust.Schema{Target: 101, AcceptedMin: 101, AcceptedMax: 101}) ||
		current.Archive.Name != "postgresql-16.16-linux-amd64.zip" || current.Archive.Format != "zip" {
		t.Fatal("fixed component release fields mismatch")
	}
	platform := trust.Platform{OS: "linux", Arch: "amd64", MinOS: "22.04", GlibcFloor: "2.35", Components: []trust.Component{current}}
	if err := validatePlatformDraft([]trust.Platform{platform}, inv, schemaTarget); err != nil {
		t.Fatal(err)
	}
	wantError(t, "platform count", validatePlatformDraft([]trust.Platform{platform, platform}, inv, schemaTarget), "component platform count mismatch")
	rows := []struct {
		edit   func(*trust.Component)
		reason string
	}{
		{func(c *trust.Component) { c.Version = "16.15" }, "PostgreSQL release mismatch"},
		{func(c *trust.Component) { c.Role = "server" }, "component role mismatch"},
		{func(c *trust.Component) { c.PostgreSQL.RuntimeLibraries = nil }, "runtime library equality mismatch"},
		{func(c *trust.Component) { c.Inventory[0].Path = "postgresql/bin/other" }, "component inventory disagreement"},
		{func(c *trust.Component) { c.Schema.AcceptedMax++ }, "component schema mismatch"},
	}
	executed := 0
	for _, row := range rows {
		draft, err := declaredComponent(inv, fixtureArchive(), schemaTarget)
		if err != nil {
			t.Fatal(err)
		}
		row.edit(&draft)
		platform.Components = []trust.Component{draft}
		wantError(t, "locked release declaration", validatePlatformDraft([]trust.Platform{platform}, inv, schemaTarget), row.reason)
		executed++
	}
	if executed != 5 {
		t.Fatal("component refusal census")
	}
}

func TestPostgres16ArchiveFit(t *testing.T) {
	base := fixtureInventory(nil)
	for i := len(base.Members); i < trust.MaxInventoryEntries; i++ {
		base.Members = append(base.Members, fixtureMember(fmt.Sprintf("postgresql/share/declared-%04d", i), dataRole, nil))
	}
	base.Members[0].Entry.Size = trust.MaxArchiveBytes
	base.Bytes = trust.MaxArchiveBytes
	if err := validateWriterIndependentCaps(base, trust.MaxArchiveBytes); err != nil {
		t.Fatal(err)
	}
	full := base
	full.Members = append(slices.Clone(base.Members), fixtureMember("postgresql/share/overflow", dataRole, nil))
	wantError(t, "member cap", validateWriterIndependentCaps(full, trust.MaxArchiveBytes), "inventory member cap")
	wantError(t, "declared archive cap", validateWriterIndependentCaps(base, trust.MaxArchiveBytes+1), "declared archive byte cap")
	tooWide := base
	tooWide.Members = slices.Clone(base.Members)
	tooWide.Members[0].Entry.Size++
	tooWide.Bytes++
	wantError(t, "declared member bytes cap", validateWriterIndependentCaps(tooWide, trust.MaxArchiveBytes), "inventory byte cap")

	if err := checkNativeInventorySize(runtimeCap); err != nil {
		t.Fatal(err)
	}
	wantError(t, "actual native inventory cap", checkNativeInventorySize(runtimeCap+1), "native runtime byte cap")

	small := fixtureInventory([]byte("catalog"))
	compact := func(inv runtimeInventory) []byte {
		t.Helper()
		c, err := declaredComponent(inv, fixtureArchive(), schemaTarget)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(c)
		if err != nil || uint64(len(raw)) != countComponent(c) || len(c.Inventory) != len(inv.Members) {
			t.Fatal("independent compact cap fixture agreement")
		}
		return raw
	}
	first := compact(small)
	slices.Reverse(small.Members)
	if !bytes.Equal(first, compact(small)) {
		t.Fatal("input order changed compact bytes")
	}

	if _, err := stageZIPAdd(22, 1024, trust.MaxArchiveBytes-(22+92+2*1024)); err != nil {
		t.Fatal("exact stored ZIP size and name caps rejected")
	}
	_, err := stageZIPAdd(22, 1024, trust.MaxArchiveBytes-(22+92+2*1024)+1)
	wantError(t, "next stored ZIP byte", err, "stage ZIP byte cap")
	_, err = stageZIPAdd(22, 1025, 0)
	wantError(t, "next stored ZIP name byte", err, "stage ZIP byte cap")
	if err := checkStageComponentSize(componentLimit, componentLimit); err != nil {
		t.Fatal("exact measured component cap rejected")
	}
	wantError(t, "next measured component byte", checkStageComponentSize(componentLimit+1, componentLimit+1), "stage compact component fit")
	wantError(t, "disagreeing measurements", checkStageComponentSize(componentLimit, componentLimit-1), "stage compact component fit")

	f := archiveFixtureFor(t)
	inv, err := validateStageMapping(f.mapping)
	mustArchiveFS(t, err)
	measured, err := stageArchiveLength(inv)
	mustArchiveFS(t, err)
	var before []byte
	if stageAssemblyHost() {
		before, _ = checkStageRoundTrip(t, f)
		if measured != uint64(len(before)) {
			t.Fatal("completed writer length differs from the stored ZIP budget")
		}
		mustArchiveFS(t, os.Remove(f.out))
	} else {
		expectArchiveRefusal(t, f, "archive publication refused")
	}
	slices.Reverse(f.mapping.Members)
	slices.Reverse(f.mapping.Aliases)
	slices.Reverse(f.mapping.Notices)
	f.writeMapping(t)
	reordered, err := validateStageMapping(f.mapping)
	mustArchiveFS(t, err)
	reorderedSize, err := stageArchiveLength(reordered)
	mustArchiveFS(t, err)
	if measured != reorderedSize {
		t.Fatal("input order changed the stored ZIP budget")
	}
	if stageAssemblyHost() {
		after, _ := checkStageRoundTrip(t, f)
		if !bytes.Equal(before, after) {
			t.Fatal("input order changed inspected archive bytes")
		}
		mustArchiveFS(t, os.Remove(f.out))
	} else {
		expectArchiveRefusal(t, f, "archive publication refused")
	}
	f.mapping.Target.LibcFloor = "glibc-2.39"
	f.writeMapping(t)
	expectMappingRefusal(t, f, "stage target")
	f.mapping.Target = linuxAMD64Stage
	f.mapping.Members[0].Source = "members/../postgresql"
	f.writeMapping(t)
	expectMappingRefusal(t, f, "stage member mapping")
}
