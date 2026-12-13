package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const bundleRoleCount = 5

type bundleArchiveInput struct {
	role string
	path string
}

func fixtureRebuild(args []string, out io.Writer) error {
	f := flags("fixture-rebuild")
	var recipes, targets, archives repeated
	f.Var(&recipes, "recipe", "reviewed unsigned component set")
	f.Var(&targets, "target", "os/arch")
	f.Var(&archives, "archive", "role=path")
	if f.Parse(args) != nil || f.NArg() != 0 || len(recipes) != 1 || recipes[0] == "" ||
		len(targets) != 1 || targets[0] == "" {
		return errors.New("invalid_arguments")
	}
	inputs := make([]bundleArchiveInput, 0, len(archives))
	for _, archive := range archives {
		role, path, ok := strings.Cut(archive, "=")
		if !ok || role == "" || path == "" {
			return errors.New("invalid_arguments")
		}
		inputs = append(inputs, bundleArchiveInput{role, path})
	}
	if !bundleRegularFile(recipes[0]) {
		return errors.New("input_unavailable")
	}
	raw, err := readBounded(recipes[0], trust.MaxComponentSetBytes)
	if err != nil {
		return err
	}
	return rebuildBundle(context.Background(), raw, targets[0], inputs, out)
}

// rebuildBundle checks caller-owned immutable archives against a reviewed recipe.
// The writer receives the complete unsigned document only after every check passes.
func rebuildBundle(ctx context.Context, raw []byte, target string, inputs []bundleArchiveInput, out io.Writer) error {
	recipe, err := trust.ParseComponentSet(raw)
	if err != nil {
		return err
	}
	expected, err := json.Marshal(recipe)
	if err != nil {
		return errors.New("bundle_encoding_failed")
	}
	// All v1 top-level fields are required. Reject fields the v1 parser ignores.
	var declared, known map[string]json.RawMessage
	if json.Unmarshal(raw, &declared) != nil || json.Unmarshal(expected, &known) != nil || len(declared) != len(known) {
		return errors.New("recipe_unknown_field")
	}
	if len(recipe.Platforms) != 1 || target != recipe.Platforms[0].OS+"/"+recipe.Platforms[0].Arch {
		return errors.New("recipe_target_mismatch")
	}
	if len(recipe.Rollback.AllowedTargets) != 0 {
		return errors.New("recipe_rollback_unsupported")
	}
	components := recipe.Platforms[0].Components
	if err := checkBundleProfile(components); err != nil {
		return err
	}
	paths := make(map[string]string, bundleRoleCount)
	if len(inputs) != bundleRoleCount {
		return errors.New("archive_selection_mismatch")
	}
	for _, input := range inputs {
		if input.path == "" || paths[input.role] != "" {
			return errors.New("archive_selection_mismatch")
		}
		paths[input.role] = input.path
	}
	for _, component := range components {
		if paths[component.Role] == "" {
			return errors.New("archive_selection_mismatch")
		}
		if filepath.Base(paths[component.Role]) != component.Archive.Name {
			return errors.New("archive_name_mismatch")
		}
	}
	for i, component := range components {
		observed, err := inspectBundleComponent(ctx, paths[component.Role], component)
		if err != nil {
			return err
		}
		components[i] = observed
	}
	emitted, err := json.Marshal(recipe)
	if err != nil {
		return errors.New("bundle_encoding_failed")
	}
	if _, err := trust.ParseComponentSet(emitted); err != nil || !bytes.Equal(emitted, expected) {
		return errors.New("bundle_agreement_failed")
	}
	n, err := out.Write(emitted)
	if err == nil && n != len(emitted) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return bundleWriteError{err}
	}
	return nil
}

func checkBundleProfile(components []trust.Component) error {
	// V1 already requires the four singleton roles and at least one worker.
	if len(components) != bundleRoleCount {
		return errors.New("recipe_roles_mismatch")
	}
	schema := components[0].Schema.Target
	for _, component := range components {
		// V1 already requires each role's target to be within its own interval.
		if component.Schema.Target != schema {
			return errors.New("recipe_schema_mismatch")
		}
		if !slices.ContainsFunc(component.Inventory, func(entry trust.InventoryEntry) bool { return entry.Executable }) {
			return errors.New("recipe_executable_missing")
		}
		if pg := component.PostgreSQL; pg != nil {
			paths := make(map[string]bool, len(component.Inventory))
			for _, entry := range component.Inventory {
				paths[entry.Path] = true
			}
			for _, lib := range pg.RuntimeLibraries {
				if !paths[lib] {
					return errors.New("recipe_library_missing")
				}
			}
		}
	}
	return nil
}

func inspectBundleComponent(ctx context.Context, path string, expected trust.Component) (trust.Component, error) {
	if !bundleRegularFile(path) {
		return trust.Component{}, errors.New("archive_inspection_failed")
	}
	archive, inventory, err := trust.InspectArchive(ctx, path, expected.Archive.Format)
	if err != nil {
		return trust.Component{}, errors.New("archive_inspection_failed")
	}
	if archive != expected.Archive {
		return trust.Component{}, errors.New("archive_metadata_mismatch")
	}
	entries := make(map[string]trust.InventoryEntry, len(inventory))
	for _, entry := range inventory {
		entries[entry.Path] = entry
	}
	ordered := make([]trust.InventoryEntry, 0, len(expected.Inventory))
	if len(inventory) != len(expected.Inventory) {
		return trust.Component{}, errors.New("archive_inventory_mismatch")
	}
	for _, entry := range expected.Inventory {
		observed := entries[entry.Path]
		if observed != entry {
			return trust.Component{}, errors.New("archive_inventory_mismatch")
		}
		ordered = append(ordered, observed)
	}
	expected.Archive, expected.Inventory = archive, ordered
	return expected, nil
}

func bundleRegularFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

type bundleWriteError struct{ cause error }

func (e bundleWriteError) Error() string { return "bundle_output_unavailable" }
func (e bundleWriteError) Unwrap() error { return e.cause }
