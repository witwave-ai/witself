package main

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func TestBundlePrivatePair(t *testing.T) {
	t.Run("pair", func(t *testing.T) {
		first := newBundlePrivateFixture(t)
		second := newBundlePrivateFixture(t)
		slices.Reverse(second.inputs)
		if !bytes.Equal(first.server.raw, second.server.raw) || !bytes.Equal(first.worker.raw, second.worker.raw) {
			t.Fatal("private ZIP bytes varied across roots")
		}
		if bytes.Equal(first.server.raw, first.worker.raw) || first.server.member.Size != first.worker.member.Size ||
			first.server.member.SHA256 == first.worker.member.SHA256 {
			t.Fatal("private ZIPs must have distinct bytes and distinct equal-length payloads")
		}

		want := testJSON(t, first.recipe)
		writeBundlePrivateRecipe(t, first.dir, append(bytes.Clone(want), '\n'))
		writeBundlePrivateRecipe(t, second.dir, testJSON(t, second.recipe))
		defer bundleUnchanged(t, first.dir)()
		defer bundleUnchanged(t, second.dir)()

		for _, fixture := range []bundlePrivateFixture{first, second} {
			var out bytes.Buffer
			if run(bundleArgs(fixture.dir, fixture.inputs), &out) != nil {
				t.Fatal("fixture rebuild refused the private ZIP pair")
			}
			if !bytes.Equal(out.Bytes(), want) {
				t.Fatal("private pair output differs from the expected serialized recipe")
			}
			parsed := parseBundlePrivateRecipe(t, out.Bytes())
			checkBundlePrivateMetadata(t, bundlePrivateComponent(t, parsed, "server"), fixture.server)
			worker := bundlePrivateComponent(t, parsed, "worker")
			checkBundlePrivateMetadata(t, worker, fixture.worker)
			if !slices.Equal(worker.DependsOn, []string{"server", "app"}) {
				t.Fatal("private worker dependency edges changed")
			}
		}
	})

	t.Run("swapped", func(t *testing.T) {
		fixture := newBundlePrivateFixture(t)
		rawRecipe := testJSON(t, fixture.recipe)
		parsed := parseBundlePrivateRecipe(t, rawRecipe)
		checkBundlePrivateMetadata(t, bundlePrivateComponent(t, parsed, "server"), fixture.server)
		writeBundlePrivateRecipe(t, fixture.dir, rawRecipe)
		testWrite(t, fixture.server.path, fixture.worker.raw)
		defer bundleUnchanged(t, fixture.dir)()
		observedArchive, observedInventory := inspectBundlePrivateZIP(t, fixture.server.path)

		var out bytes.Buffer
		err := run(bundleArgs(fixture.dir, fixture.inputs), &out)
		if err == nil {
			t.Fatal("swapped private ZIP was accepted")
		}
		bundleRefusal(t, "archive_metadata_mismatch", err, &out)

		wantSubstitute := fixture.worker.archive
		wantSubstitute.Name = fixture.server.archive.Name
		if observedArchive != wantSubstitute || observedArchive.Size != fixture.server.archive.Size ||
			observedArchive.SHA256 == fixture.server.archive.SHA256 ||
			!slices.Equal(observedInventory, []trust.InventoryEntry{fixture.worker.member}) {
			t.Fatal("substituted private ZIP did not preserve the worker envelope under the server basename")
		}
	})

	t.Run("member_drift", func(t *testing.T) {
		fixture := newBundlePrivateFixture(t)
		goodRecipe := testJSON(t, fixture.recipe)
		server := bundlePrivateComponent(t, fixture.recipe, "server")
		server.Inventory[0].SHA256 = fixture.worker.member.SHA256
		rawRecipe := testJSON(t, fixture.recipe)
		writeBundlePrivateRecipe(t, fixture.dir, rawRecipe)
		defer bundleUnchanged(t, fixture.dir)()
		parsed := parseBundlePrivateRecipe(t, rawRecipe)
		declared := bundlePrivateComponent(t, parsed, "server")
		observedArchive, observedInventory := inspectBundlePrivateZIP(t, fixture.server.path)
		if declared.Archive != fixture.server.archive || observedArchive != fixture.server.archive ||
			!slices.Equal(observedInventory, []trust.InventoryEntry{fixture.server.member}) {
			t.Fatal("declared member drift changed the archive envelope or actual member")
		}

		var out bytes.Buffer
		err := run(bundleArgs(fixture.dir, fixture.inputs), &out)
		if err == nil {
			t.Fatal("private member digest drift was accepted")
		}
		bundleRefusal(t, "archive_inventory_mismatch", err, &out)

		wantMember := fixture.server.member
		wantMember.SHA256 = fixture.worker.member.SHA256
		if wantMember == fixture.server.member || !slices.Equal(declared.Inventory, []trust.InventoryEntry{wantMember}) {
			t.Fatal("private member declaration did not differ by only the expected digest")
		}
		declared.Inventory[0].SHA256 = fixture.server.member.SHA256
		if !bytes.Equal(testJSON(t, parsed), goodRecipe) {
			t.Fatal("other recipe fields changed during private member drift")
		}
	})
}

type bundlePrivateFixture struct {
	dir    string
	recipe trust.ComponentSet
	inputs []bundleArchiveInput
	server bundlePrivateZIP
	worker bundlePrivateZIP
}

type bundlePrivateZIP struct {
	path    string
	raw     []byte
	archive trust.Archive
	member  trust.InventoryEntry
}

func newBundlePrivateFixture(t *testing.T) bundlePrivateFixture {
	t.Helper()
	dir, recipe, inputs := bundleFixture(t)
	recipe.Platforms[0].GlibcFloor = "2.35"
	fixture := bundlePrivateFixture{dir: dir, recipe: recipe, inputs: inputs}
	fixture.server = replaceBundlePrivateZIP(t, fixture, "server", "server/bin/run", "server\n")
	fixture.worker = replaceBundlePrivateZIP(t, fixture, "worker", "worker/bin/run", "worker\n")
	return fixture
}

func replaceBundlePrivateZIP(t *testing.T, fixture bundlePrivateFixture, role, memberPath, payload string) bundlePrivateZIP {
	t.Helper()
	component := bundlePrivateComponent(t, fixture.recipe, role)
	if len(component.Inventory) != 1 || component.Inventory[0].Path != memberPath {
		t.Fatal("private executable path disagrees with the seed")
	}
	input := slices.IndexFunc(fixture.inputs, func(input bundleArchiveInput) bool { return input.role == role })
	if input < 0 {
		t.Fatal("private archive input missing from the seed")
	}
	name := role + ".zip"
	path := filepath.Join(fixture.dir, name)
	member := trust.InventoryEntry{
		Path: memberPath, Size: uint64(len(payload)), SHA256: bundleDigest([]byte(payload)), Mode: "0755", Executable: true,
	}
	bundleZIP(t, path, []trust.InventoryEntry{member}, payload)
	raw := testRead(t, path)
	checkBundlePrivateEnvelope(t, raw, member)
	archive := trust.Archive{Name: name, Format: "zip", Size: uint64(len(raw)), SHA256: bundleDigest(raw)}

	if os.Remove(fixture.inputs[input].path) != nil {
		t.Fatal("could not remove the replaced seed archive")
	}
	fixture.inputs[input].path = path
	component.Archive = archive
	component.Inventory = []trust.InventoryEntry{member}
	return bundlePrivateZIP{path: path, raw: raw, archive: archive, member: member}
}

func checkBundlePrivateEnvelope(t *testing.T, raw []byte, want trust.InventoryEntry) {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil || len(archive.File) != 1 {
		t.Fatal("private ZIP must contain exactly one readable member")
	}
	file := archive.File[0]
	// bundleZIP leaves the two DOS timestamp fields at a fixed zero value.
	if file.Name != want.Path || file.Method != zip.Store || file.CreatorVersion>>8 != 3 || file.Mode() != 0755 ||
		file.ReaderVersion != 20 || file.Flags&1 != 0 || len(file.Extra) != 0 ||
		file.ModifiedDate != 0 || file.ModifiedTime != 0 ||
		uint64(file.CompressedSize) != want.Size || uint64(file.UncompressedSize) != want.Size ||
		file.CompressedSize64 != want.Size || file.UncompressedSize64 != want.Size {
		t.Fatal("private ZIP member envelope differs from the expected stored Unix executable")
	}
	reader, err := file.Open()
	if err != nil {
		t.Fatal("private ZIP member could not be opened")
	}
	body, readErr := io.ReadAll(reader)
	closeErr := reader.Close()
	if readErr != nil || closeErr != nil || uint64(len(body)) != want.Size || bundleDigest(body) != want.SHA256 {
		t.Fatal("private ZIP member content differs from the expected payload")
	}
}

func writeBundlePrivateRecipe(t *testing.T, dir string, raw []byte) {
	t.Helper()
	testWrite(t, filepath.Join(dir, "recipe.json"), raw)
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 6 {
		t.Fatal("private fixture must contain the recipe and five input archives")
	}
}

func parseBundlePrivateRecipe(t *testing.T, raw []byte) trust.ComponentSet {
	t.Helper()
	recipe, err := trust.ParseComponentSet(raw)
	if err != nil || len(recipe.Platforms) != 1 {
		t.Fatal("private bundle recipe did not parse as a single platform")
	}
	platform := recipe.Platforms[0]
	if platform.OS != "linux" || platform.Arch != "amd64" || platform.GlibcFloor != "2.35" {
		t.Fatal("private bundle recipe target differs from Linux amd64 glibc 2.35")
	}
	return recipe
}

func bundlePrivateComponent(t *testing.T, recipe trust.ComponentSet, role string) *trust.Component {
	t.Helper()
	components := recipe.Platforms[0].Components
	index := slices.IndexFunc(components, func(component trust.Component) bool { return component.Role == role })
	if index < 0 {
		t.Fatal("private component missing from recipe")
	}
	return &components[index]
}

func checkBundlePrivateMetadata(t *testing.T, component *trust.Component, want bundlePrivateZIP) {
	t.Helper()
	if component.Archive != want.archive || !slices.Equal(component.Inventory, []trust.InventoryEntry{want.member}) {
		t.Fatal("private recipe archive or member metadata differs from independent expectations")
	}
}

func inspectBundlePrivateZIP(t *testing.T, path string) (trust.Archive, []trust.InventoryEntry) {
	t.Helper()
	archive, inventory, err := trust.InspectArchive(context.Background(), path, "zip")
	if err != nil {
		t.Fatal("private ZIP could not be inspected")
	}
	return archive, inventory
}
