package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const (
	fixtureTarget = "linux/amd64"
	fixtureBody   = "fixture\n"
)

func bundleDigest(b []byte) string {
	digest := sha256.Sum256(b)
	return hex.EncodeToString(digest[:])
}

func bundleZIP(t *testing.T, path string, entries []trust.InventoryEntry, body string) {
	t.Helper()
	var archive bytes.Buffer
	zw := zip.NewWriter(&archive)
	for _, entry := range entries {
		header := &zip.FileHeader{Name: entry.Path, Method: zip.Store}
		if entry.Executable {
			header.SetMode(0755)
		} else {
			header.SetMode(0644)
		}
		w, err := zw.CreateHeader(header)
		if err != nil {
			t.Fatal("cannot create synthetic ZIP entry")
		}
		if _, err := io.WriteString(w, body); err != nil {
			t.Fatal("cannot write synthetic ZIP entry")
		}
	}
	if zw.Close() != nil {
		t.Fatal("cannot finish synthetic ZIP")
	}
	testWrite(t, path, archive.Bytes())
}

func bundleFixture(t *testing.T) (string, trust.ComponentSet, []bundleArchiveInput) {
	t.Helper()
	dir := t.TempDir()
	platform := trust.Platform{OS: "linux", Arch: "amd64", MinOS: "synthetic", GlibcFloor: "2.28"}
	var inputs []bundleArchiveInput
	for _, role := range []string{"worker", "app", "postgresql", "service_host", "server"} {
		exe := trust.InventoryEntry{Path: role + "/bin/run", Size: uint64(len(fixtureBody)), SHA256: bundleDigest([]byte(fixtureBody)), Mode: "0755", Executable: true}
		c := trust.Component{
			Role: role, Version: "synthetic", Inventory: []trust.InventoryEntry{exe},
			DependsOn: []string{}, RequiredExtensions: []trust.Extension{},
			Schema:    trust.Schema{Target: 4, AcceptedMin: 3, AcceptedMax: 5},
			Ownership: trust.Ownership{PackageOwnedPaths: []string{exe.Path}, PrivatePayloadPaths: []string{}},
		}
		format := "tar.gz"
		if role == "worker" {
			c.DependsOn = []string{"server", "app"}
		}
		if role == "postgresql" {
			lib := exe
			lib.Path, lib.Mode, lib.Executable = role+"/lib/runtime.so", "0644", false
			c.Inventory = []trust.InventoryEntry{lib, exe}
			c.Ownership.PrivatePayloadPaths = []string{lib.Path}
			c.Version, format = "16.0", "zip"
			c.PostgreSQL = &trust.PostgreSQL{Major: 16, Version: c.Version, Distribution: "synthetic", Build: "synthetic", RuntimeLibraries: []string{lib.Path}, DataLayoutVersion: 1}
		}
		name := role + "." + format
		path := filepath.Join(dir, name)
		if format == "zip" {
			bundleZIP(t, path, c.Inventory, fixtureBody)
		} else {
			makeToolArchive(t, path, exe.Path)
		}
		raw := testRead(t, path)
		c.Archive = trust.Archive{Name: name, Format: format, Size: uint64(len(raw)), SHA256: bundleDigest(raw)}
		inputs = append(inputs, bundleArchiveInput{role, path})
		platform.Components = append(platform.Components, c)
	}
	return dir, trust.ComponentSet{
		FormatVersion: 1, Kind: "component_set", Critical: []string{},
		RootSequence: 1, DelegationSequence: 1, ReleaseSequence: 2, ReleaseTag: "v1.2.3", Channel: "stable",
		IssuedAt: "2026-10-27T00:00:00Z", ExpiresAt: "2026-10-28T00:00:00Z",
		Source:     trust.Source{Repository: "synthetic", Commit: strings.Repeat("1", 40)},
		Provenance: trust.Provenance{ChecksumsSHA256: bundleDigest([]byte("synthetic")), SigstoreBundle: "provenance.json"},
		License:    "LICENSE", SBOM: "sbom.json", Rollback: trust.Rollback{AllowedTargets: []uint64{}},
		Platforms: []trust.Platform{platform},
	}, inputs
}

func bundleArgs(dir string, inputs []bundleArchiveInput) []string {
	args := []string{"fixture-rebuild", "--recipe", filepath.Join(dir, "recipe.json"), "--target", fixtureTarget}
	for _, input := range inputs {
		args = append(args, "--archive", input.role+"="+input.path)
	}
	return args
}

func bundleUnchanged(t *testing.T, dir string) func() {
	t.Helper()
	snapshot := func() map[string][sha256.Size]byte {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal("cannot inspect synthetic directory")
		}
		files := make(map[string][sha256.Size]byte, len(entries))
		for _, entry := range entries {
			if !entry.Type().IsRegular() {
				t.Fatal("unexpected fixture directory entry")
			}
			files[entry.Name()] = sha256.Sum256(testRead(t, filepath.Join(dir, entry.Name())))
		}
		return files
	}
	before := snapshot()
	return func() {
		t.Helper()
		if !maps.Equal(before, snapshot()) {
			t.Error("source changed or incidental file published")
		}
	}
}

func bundleRefusal(t *testing.T, want string, err error, out *bytes.Buffer) {
	t.Helper()
	if err == nil || err.Error() != want || out.Len() != 0 {
		t.Fatal("expected refusal and zero output: " + want)
	}
}

func TestBundleRecipeDeterministic(t *testing.T) {
	dir, recipe, inputs := bundleFixture(t)
	otherDir, otherRecipe, otherInputs := bundleFixture(t)
	expected := testJSON(t, recipe)
	testWrite(t, filepath.Join(dir, "recipe.json"), append(bytes.Clone(expected), '\n'))
	testWrite(t, filepath.Join(otherDir, "recipe.json"), testJSON(t, otherRecipe))
	defer bundleUnchanged(t, dir)()
	defer bundleUnchanged(t, otherDir)()
	slices.Reverse(otherInputs)
	var first, second bytes.Buffer
	if run(bundleArgs(dir, inputs), &first) != nil || run(bundleArgs(otherDir, otherInputs), &second) != nil {
		t.Fatal("fixture dispatch failed")
	}
	if !bytes.Equal(first.Bytes(), second.Bytes()) || !bytes.Equal(first.Bytes(), expected) {
		t.Fatal("complete output differs across input orders or from the reviewed recipe")
	}
	parsed, err := trust.ParseComponentSet(first.Bytes())
	if err != nil || !bytes.Equal(testJSON(t, parsed), expected) {
		t.Fatal("emitted v1 fields differ from independent expectations")
	}
	for i, component := range parsed.Platforms[0].Components {
		archive, inventory, err := trust.InspectArchive(context.Background(), inputs[i].path, component.Archive.Format)
		slices.SortFunc(inventory, func(a, b trust.InventoryEntry) int { return strings.Compare(a.Path, b.Path) })
		want := slices.Clone(component.Inventory)
		slices.SortFunc(want, func(a, b trust.InventoryEntry) int { return strings.Compare(a.Path, b.Path) })
		if err != nil || archive != component.Archive || !slices.Equal(inventory, want) {
			t.Fatal("observed archive or inventory differs from emitted fields")
		}
	}
}

func TestBundleRecipeRejectsUnselectedInput(t *testing.T) {
	dir, recipe, inputs := bundleFixture(t)
	raw := testJSON(t, recipe)
	testWrite(t, filepath.Join(dir, "recipe.json"), raw)
	args := bundleArgs(dir, inputs)
	for _, row := range []struct {
		name, want string
		extra      []string
	}{
		{"duplicate recipe", "invalid_arguments", []string{"--recipe=unselected"}},
		{"duplicate target", "invalid_arguments", []string{"--target=" + fixtureTarget}},
		{"positional", "invalid_arguments", []string{"unselected"}},
		{"output path", "invalid_arguments", []string{"--out=unselected"}},
		{"bad archive", "invalid_arguments", []string{"--archive=missing-separator"}},
		{"empty archive path", "invalid_arguments", []string{"--archive=app="}},
		{"production first", "production key generation is not authorized before S7-F2", []string{"unselected", "--production"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			defer bundleUnchanged(t, dir)()
			var out bytes.Buffer
			err := run(append(slices.Clone(args), row.extra...), &out)
			bundleRefusal(t, row.want, err, &out)
		})
	}
	for _, row := range []struct {
		name, target, want string
		edit               func([]bundleArchiveInput) []bundleArchiveInput
	}{
		{"wrong target", "linux/arm64", "recipe_target_mismatch", nil},
		{"omission", fixtureTarget, "archive_selection_mismatch", func(in []bundleArchiveInput) []bundleArchiveInput { return in[1:] }},
		{"duplicate role", fixtureTarget, "archive_selection_mismatch", func(in []bundleArchiveInput) []bundleArchiveInput { in[1].role = in[0].role; return in }},
		{"extra", fixtureTarget, "archive_selection_mismatch", func(in []bundleArchiveInput) []bundleArchiveInput {
			return append(in, bundleArchiveInput{"extension", in[0].path})
		}},
		{"substituted role", fixtureTarget, "archive_selection_mismatch", func(in []bundleArchiveInput) []bundleArchiveInput { in[0].role = "extension"; return in }},
		{"duplicate name", fixtureTarget, "archive_name_mismatch", func(in []bundleArchiveInput) []bundleArchiveInput { in[1].path = in[0].path; return in }},
		{"swapped", fixtureTarget, "archive_name_mismatch", func(in []bundleArchiveInput) []bundleArchiveInput {
			in[0].path, in[1].path = in[1].path, in[0].path
			return in
		}},
		{"missing file", fixtureTarget, "archive_inspection_failed", func(in []bundleArchiveInput) []bundleArchiveInput {
			in[0].path = filepath.Join(dir, "absent", filepath.Base(in[0].path))
			return in
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			defer bundleUnchanged(t, dir)()
			selected := slices.Clone(inputs)
			if row.edit != nil {
				selected = row.edit(selected)
			}
			var out bytes.Buffer
			err := rebuildBundle(context.Background(), raw, row.target, selected, &out)
			bundleRefusal(t, row.want, err, &out)
		})
	}
	t.Run("changed archive", func(t *testing.T) {
		changedDir, _, changed := bundleFixture(t)
		bundleZIP(t, changed[2].path, recipe.Platforms[0].Components[2].Inventory, "changed\n")
		defer bundleUnchanged(t, changedDir)()
		var out bytes.Buffer
		err := rebuildBundle(context.Background(), raw, fixtureTarget, changed, &out)
		bundleRefusal(t, "archive_metadata_mismatch", err, &out)
	})
	t.Run("archive identity agrees but inventory differs", func(t *testing.T) {
		changedDir, changedRecipe, changed := bundleFixture(t)
		pg := &changedRecipe.Platforms[0].Components[2]
		bundleZIP(t, changed[2].path, pg.Inventory, "changed\n")
		observed := testRead(t, changed[2].path)
		pg.Archive.Size, pg.Archive.SHA256 = uint64(len(observed)), bundleDigest(observed)
		mismatch := testJSON(t, changedRecipe)
		defer bundleUnchanged(t, dir)()
		defer bundleUnchanged(t, changedDir)()
		var out bytes.Buffer
		bundleRefusal(t, "archive_metadata_mismatch", rebuildBundle(context.Background(), mismatch, fixtureTarget, inputs, &out), &out)
		bundleRefusal(t, "archive_inventory_mismatch", rebuildBundle(context.Background(), mismatch, fixtureTarget, changed, &out), &out)
	})
}

func TestBundleRecipeRequiresDependencyCoverage(t *testing.T) {
	for _, row := range []struct {
		name, want string
		validV1    bool
		edit       func([]trust.Component)
	}{
		{"absent declared library", "recipe_library_missing", true, func(c []trust.Component) { c[2].PostgreSQL.RuntimeLibraries = []string{c[1].Inventory[0].Path} }},
		{"missing executable", "recipe_executable_missing", true, func(c []trust.Component) { c[0].Inventory[0].Mode, c[0].Inventory[0].Executable = "0644", false }},
		{"malformed executable", string(trust.ReasonMode), false, func(c []trust.Component) { c[0].Inventory[0].Mode = "0644" }},
		{"missing dependency role", string(trust.ReasonRoles), false, func(c []trust.Component) { c[0].DependsOn = []string{"extension"} }},
		{"incompatible schema", "recipe_schema_mismatch", true, func(c []trust.Component) { c[0].Schema = trust.Schema{Target: 6, AcceptedMin: 6, AcceptedMax: 7} }},
		{"invalid schema range", string(trust.ReasonSchema), false, func(c []trust.Component) { c[0].Schema.AcceptedMax = 3 }},
		{"postgres version mismatch", string(trust.ReasonPostgreSQL), false, func(c []trust.Component) { c[2].PostgreSQL.Version = "16.1" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir, recipe, inputs := bundleFixture(t)
			row.edit(recipe.Platforms[0].Components)
			checkBundleRecipeRefusal(t, dir, testJSON(t, recipe), inputs, row.want, row.validV1)
		})
	}
}

func TestBundleRecipeRejectsUnsupportedRepresentation(t *testing.T) {
	for _, row := range []struct {
		name, want string
		validV1    bool
		edit       func(*trust.ComponentSet)
	}{
		{"absent target", string(trust.ReasonWrongPlatform), false, func(r *trust.ComponentSet) { r.Platforms = r.Platforms[:0] }},
		{"repeated target", string(trust.ReasonWrongPlatform), false, func(r *trust.ComponentSet) { r.Platforms = append(r.Platforms, r.Platforms[0]) }},
		{"other target", "recipe_target_mismatch", true, func(r *trust.ComponentSet) { r.Platforms[0].Arch = "arm64" }},
		{"additional target", "recipe_target_mismatch", true, func(r *trust.ComponentSet) {
			other := r.Platforms[0]
			other.Arch = "arm64"
			r.Platforms = append(r.Platforms, other)
		}},
		{"rollback", "recipe_rollback_unsupported", true, func(r *trust.ComponentSet) { r.Rollback.AllowedTargets = []uint64{1} }},
		{"missing worker", string(trust.ReasonRoles), false, func(r *trust.ComponentSet) { r.Platforms[0].Components = r.Platforms[0].Components[1:] }},
		{"archive size bound", string(trust.ReasonInventory), false, func(r *trust.ComponentSet) { r.Platforms[0].Components[0].Archive.Size = trust.MaxArchiveBytes + 1 }},
		{"compressed inventory bound", string(trust.ReasonInventory), false, func(r *trust.ComponentSet) {
			c := &r.Platforms[0].Components[0]
			c.Inventory[0].Size = c.Archive.Size + 1
		}},
		{"required extension", string(trust.ReasonExtensions), false, func(r *trust.ComponentSet) {
			r.Platforms[0].Components[0].RequiredExtensions = []trust.Extension{{Name: "synthetic", Version: "1", ABI: "synthetic"}}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir, recipe, inputs := bundleFixture(t)
			row.edit(&recipe)
			checkBundleRecipeRefusal(t, dir, testJSON(t, recipe), inputs, row.want, row.validV1)
		})
	}
	for _, role := range []string{"worker", "extension"} {
		t.Run("additional "+role, func(t *testing.T) {
			dir, recipe, inputs := bundleFixture(t)
			p := &recipe.Platforms[0]
			extra := p.Components[0]
			extra.Role, extra.Archive.Name = role, "additional.tar.gz"
			entry := extra.Inventory[0]
			entry.Path = "additional/bin/run"
			extra.Inventory = []trust.InventoryEntry{entry}
			extra.Ownership.PackageOwnedPaths = []string{entry.Path}
			p.Components = append(p.Components, extra)
			checkBundleRecipeRefusal(t, dir, testJSON(t, recipe), inputs, "recipe_roles_mismatch", true)
		})
	}
	t.Run("unknown top-level field", func(t *testing.T) {
		dir, recipe, inputs := bundleFixture(t)
		raw := testJSON(t, recipe)
		raw = append(raw[:len(raw)-1], []byte(`,"FORMAT_VERSION":1}`)...)
		checkBundleRecipeRefusal(t, dir, raw, inputs, "recipe_unknown_field", true)
	})
	t.Run("document bound", func(t *testing.T) {
		dir, _, inputs := bundleFixture(t)
		raw := bytes.Repeat([]byte(" "), trust.MaxComponentSetBytes+1)
		checkBundleRecipeRefusal(t, dir, raw, inputs, string(trust.ReasonDocumentTooLarge), false)
	})
}

func checkBundleRecipeRefusal(t *testing.T, dir string, raw []byte, inputs []bundleArchiveInput, want string, validV1 bool) {
	t.Helper()
	defer bundleUnchanged(t, dir)()
	_, v1err := trust.ParseComponentSet(raw)
	if validV1 && v1err != nil || !validV1 && (v1err == nil || v1err.Error() != want) {
		t.Fatal("unexpected v1 result before checking fixture refusal")
	}
	var out bytes.Buffer
	err := rebuildBundle(context.Background(), raw, fixtureTarget, inputs, &out)
	bundleRefusal(t, want, err, &out)
}

type bundleTestWriter func([]byte) (int, error)

func (w bundleTestWriter) Write(p []byte) (int, error) { return w(p) }

func TestBundleRecipeOutputFailure(t *testing.T) {
	dir, recipe, inputs := bundleFixture(t)
	raw := testJSON(t, recipe)
	writeFailure := errors.New("synthetic writer failure")
	for _, row := range []struct {
		name string
		err  error
		want error
	}{
		{"writer error", writeFailure, writeFailure},
		{"short write", nil, io.ErrShortWrite},
	} {
		t.Run(row.name, func(t *testing.T) {
			defer bundleUnchanged(t, dir)()
			calls := 0
			writer := bundleTestWriter(func(p []byte) (int, error) {
				calls++
				if !bytes.Equal(p, raw) {
					t.Fatal("writer received an incomplete or altered document")
				}
				return len(p) - 1, row.err
			})
			err := rebuildBundle(context.Background(), raw, fixtureTarget, inputs, writer)
			if calls != 1 || err == nil || err.Error() != "bundle_output_unavailable" || !errors.Is(err, row.want) {
				t.Fatal("writer failure was not propagated")
			}
		})
	}
}
