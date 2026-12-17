package main

import (
	"bytes"
	"testing"

	"github.com/witwave-ai/witself/tools/internal/privatezip"
)

func TestBundlePrivateWriter(t *testing.T) {
	t.Run("pair", func(t *testing.T) {
		fixtures := [2]bundlePrivateFixture{newBundlePrivateFixture(t), newBundlePrivateFixture(t)}
		orders := [2][2]int{{0, 1}, {1, 0}}
		var firstArchives [2][]byte
		for root, fixture := range fixtures {
			want := testJSON(t, fixture.recipe)
			rows := [...]struct {
				role    string
				payload string
				oracle  bundlePrivateZIP
			}{
				{"server", "server\n", fixture.server},
				{"worker", "worker\n", fixture.worker},
			}
			var archives [2][]byte
			for _, index := range orders[root] {
				row := rows[index]
				payload := []byte(row.payload)
				archive, err := privatezip.Executable(row.role, row.oracle.member.Path, payload)
				if err != nil {
					t.Fatal("private writer rejected a valid fixture")
				}
				if !bytes.Equal(payload, []byte(row.payload)) {
					t.Fatal("private writer changed the caller payload")
				}
				if !bytes.Equal(archive, row.oracle.raw) {
					t.Fatal("private writer archive differs from the independent fixture")
				}
				if root == 1 && !bytes.Equal(archive, firstArchives[index]) {
					t.Fatal("private writer archive changed with fixture order")
				}
				checkBundlePrivateEnvelope(t, archive, row.oracle.member)
				archives[index] = archive
				testWrite(t, row.oracle.path, archive)
			}
			if bytes.Equal(archives[0], archives[1]) {
				t.Fatal("private writer produced identical archives for both roles")
			}
			if root == 0 {
				firstArchives = archives
			}
			writeBundlePrivateRecipe(t, fixture.dir, want)
			defer bundleUnchanged(t, fixture.dir)()
			var out bytes.Buffer
			if run(bundleArgs(fixture.dir, fixture.inputs), &out) != nil {
				t.Fatal("bundle rebuild rejected the private writer pair")
			}
			if !bytes.Equal(out.Bytes(), want) {
				t.Fatal("bundle rebuild output differs from the independent compact recipe")
			}
			parsed := parseBundlePrivateRecipe(t, out.Bytes())
			checkBundlePrivateMetadata(t, bundlePrivateComponent(t, parsed, "server"), fixture.server)
			checkBundlePrivateMetadata(t, bundlePrivateComponent(t, parsed, "worker"), fixture.worker)
		}
	})

	t.Run("wrong_role", func(t *testing.T) {
		rows := []struct {
			role, name, diagnostic string
		}{
			{"server", "worker/bin/run", "private writer accepted a worker member for the server role"},
			{"worker", "server/bin/run", "private writer accepted a server member for the worker role"},
			{"extension", "extension/bin/run", "private writer accepted an unsupported role"},
		}
		for _, row := range rows {
			archive, err := privatezip.Executable(row.role, row.name, []byte("fixture\n"))
			if err == nil || len(archive) != 0 {
				t.Fatal(row.diagnostic)
			}
		}
	})

	t.Run("invalid_input", func(t *testing.T) {
		rows := []struct {
			name, payload, diagnostic string
		}{
			{"server/../run", "fixture\n", "private writer accepted a parent path segment"},
			{"server/", "fixture\n", "private writer accepted an empty member suffix"},
			{"server/bin/run", "", "private writer accepted an empty payload"},
		}
		for _, row := range rows {
			archive, err := privatezip.Executable("server", row.name, []byte(row.payload))
			if err == nil || len(archive) != 0 {
				t.Fatal(row.diagnostic)
			}
		}
	})
}
