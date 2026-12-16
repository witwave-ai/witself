package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func TestBundleAdapterParity(t *testing.T) {
	callCommand := func(t *testing.T, dir string, inputs []bundleArchiveInput, out *bytes.Buffer) error {
		t.Helper()
		args := bundleArgs(dir, inputs)
		before := slices.Clone(args)
		err := run(args, out)
		if !slices.Equal(args, before) {
			t.Fatal("fixture command changed its argument slice")
		}
		return err
	}
	callAssembler := func(t *testing.T, raw []byte, inputs []bundleArchiveInput, out *bytes.Buffer) error {
		t.Helper()
		beforeRaw := bytes.Clone(raw)
		beforeInputs := slices.Clone(inputs)
		err := rebuildBundle(context.Background(), raw, fixtureTarget, inputs, out)
		if !bytes.Equal(raw, beforeRaw) || !slices.Equal(inputs, beforeInputs) {
			t.Fatal("direct assembler changed its recipe bytes or archive input slice")
		}
		return err
	}

	t.Run("all_orders", func(t *testing.T) {
		const roleCount = 5
		dir, recipe, inputs := bundleFixture(t)
		recipe.Platforms[0].GlibcFloor = "2.35"
		const checksumDocument = "{\"format\":\"synthetic-checksums\",\"entries\":[]}\n"
		digest := sha256.Sum256([]byte(checksumDocument))
		recipe.Provenance.ChecksumsSHA256 = hex.EncodeToString(digest[:])
		expected := testJSON(t, recipe)
		var formatted bytes.Buffer
		if err := json.Indent(&formatted, expected, "", "  "); err != nil {
			t.Fatal("cannot indent the synthetic recipe")
		}
		formatted.WriteString("\n \t\r\n")
		raw := formatted.Bytes()
		testWrite(t, filepath.Join(dir, "recipe.json"), raw)
		unchanged := bundleUnchanged(t, dir)
		t.Cleanup(unchanged)

		paths := make(map[string]string, roleCount)
		for _, input := range inputs {
			paths[input.role] = input.path
		}
		if len(inputs) != roleCount || len(paths) != roleCount {
			t.Fatal("expected five distinct fixture roles")
		}
		seen := make(map[[roleCount]string]bool)
		var positionCounts [roleCount]map[string]int
		for i := range positionCounts {
			positionCounts[i] = make(map[string]int, roleCount)
		}

		checkOutput := func(name string, err error, out *bytes.Buffer) {
			t.Helper()
			if err != nil {
				t.Fatalf("%s order %d expected success", name, len(seen))
			}
			if !bytes.Equal(out.Bytes(), expected) {
				t.Fatalf("%s order %d expected exact compact recipe bytes", name, len(seen))
			}
			parsed, err := trust.ParseComponentSet(out.Bytes())
			if err != nil || !bytes.Equal(testJSON(t, parsed), expected) {
				t.Fatalf("%s order %d expected all fixture metadata", name, len(seen))
			}
		}
		checkOrder := func(order []bundleArchiveInput) {
			var roles [roleCount]string
			for position, input := range order {
				if path, ok := paths[input.role]; !ok || path != input.path {
					t.Fatal("permutation changed a fixture role-to-path assignment")
				}
				roles[position] = input.role
				positionCounts[position][input.role]++
			}
			if seen[roles] {
				t.Fatal("permutation repeated a fixture order")
			}
			seen[roles] = true

			var commandOut, directOut bytes.Buffer
			commandErr := callCommand(t, dir, order, &commandOut)
			unchanged()
			checkOutput("command", commandErr, &commandOut)
			directErr := callAssembler(t, raw, order, &directOut)
			unchanged()
			checkOutput("direct assembler", directErr, &directOut)
		}
		order := slices.Clone(inputs)
		var visitOrders func(int)
		visitOrders = func(position int) {
			if position == len(order) {
				checkOrder(order)
				return
			}
			for i := position; i < len(order); i++ {
				order[position], order[i] = order[i], order[position]
				visitOrders(position + 1)
				order[position], order[i] = order[i], order[position]
			}
		}
		visitOrders(0)
		if len(seen) != 120 {
			t.Fatal("expected 120 distinct fixture orders")
		}
		for position, counts := range positionCounts {
			for role := range paths {
				if counts[role] != 24 {
					t.Fatalf("expected each role 24 times at position %d", position+1)
				}
			}
		}
	})

	t.Run("stale_recipe", func(t *testing.T) {
		dir, recipe, inputs := bundleFixture(t)
		components := recipe.Platforms[0].Components
		last := &components[len(components)-1]
		correctDigest := last.Archive.SHA256
		last.Archive.SHA256 = bundleDigest([]byte("stale archive declaration"))
		if last.Archive.SHA256 == correctDigest {
			t.Fatal("expected a different declared archive digest")
		}
		staleRecipe := testJSON(t, recipe)
		last.Archive.SHA256 = correctDigest
		if _, err := trust.ParseComponentSet(staleRecipe); err != nil {
			t.Fatal("expected a valid component set with a stale archive declaration")
		}
		testWrite(t, filepath.Join(dir, "recipe.json"), staleRecipe)
		unchanged := bundleUnchanged(t, dir)
		t.Cleanup(unchanged)

		var commandOut, directOut bytes.Buffer
		commandErr := callCommand(t, dir, inputs, &commandOut)
		unchanged()
		if commandErr == nil || commandErr.Error() != "archive_metadata_mismatch" || commandOut.Len() != 0 {
			t.Fatal("command stale recipe expected archive_metadata_mismatch and zero output")
		}
		directErr := callAssembler(t, staleRecipe, inputs, &directOut)
		unchanged()
		if directErr == nil || directErr.Error() != "archive_metadata_mismatch" || directOut.Len() != 0 {
			t.Fatal("direct stale recipe expected archive_metadata_mismatch and zero output")
		}
	})

	t.Run("missing_archive", func(t *testing.T) {
		dir, recipe, inputs := bundleFixture(t)
		raw := testJSON(t, recipe)
		testWrite(t, filepath.Join(dir, "recipe.json"), raw)
		unchanged := bundleUnchanged(t, dir)
		t.Cleanup(unchanged)

		before := slices.Clone(inputs)
		selected := inputs[:len(inputs)-1]
		var commandOut, directOut bytes.Buffer
		directErr := callAssembler(t, raw, selected, &directOut)
		unchanged()
		if !slices.Equal(inputs, before) {
			t.Fatal("direct assembler changed the complete archive input slice")
		}
		if directErr == nil || directErr.Error() != "archive_selection_mismatch" || directOut.Len() != 0 {
			t.Fatal("direct missing archive expected archive_selection_mismatch and zero output")
		}
		commandErr := callCommand(t, dir, selected, &commandOut)
		unchanged()
		if !slices.Equal(inputs, before) {
			t.Fatal("fixture command changed the complete archive input slice")
		}
		if commandErr == nil || commandErr.Error() != "archive_selection_mismatch" || commandOut.Len() != 0 {
			t.Fatal("command missing archive expected archive_selection_mismatch and zero output")
		}
	})
}
