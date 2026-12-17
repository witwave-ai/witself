package main

import (
	"bytes"
	"crypto/sha256"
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

func TestBundlePrivateWriterBoundary(t *testing.T) {
	for _, row := range []struct {
		name, role, path, diagnostic string
	}{
		{"server_root", "server", "server", "server executable writer accepted the bare role path"},
		{"server_prefix", "server", "serverx/bin/run", "server executable writer accepted a lookalike role prefix"},
		{"worker_root", "worker", "worker", "worker executable writer accepted the bare role path"},
		{"worker_prefix", "worker", "workerx/bin/run", "worker executable writer accepted a lookalike role prefix"},
		{"double_slash", "server", "server//run", "server executable writer accepted an empty path component"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if raw, err := privatezip.Executable(row.role, row.path, []byte("fixture\n")); raw != nil || err == nil {
				t.Fatal(row.diagnostic)
			}
		})
	}

	for _, row := range []struct {
		role string
		want [sha256.Size]byte
	}{
		{"server", [sha256.Size]byte{
			0x8a, 0xa1, 0x30, 0x70, 0x41, 0x14, 0x1f, 0x30,
			0xfd, 0x79, 0xbe, 0x16, 0xa5, 0xc2, 0xf1, 0x10,
			0xd2, 0x41, 0x36, 0x69, 0xe3, 0x20, 0x48, 0x7b,
			0x82, 0x1a, 0x30, 0x4e, 0x35, 0xb1, 0x83, 0xb3,
		}},
		{"worker", [sha256.Size]byte{
			0x10, 0x7e, 0x46, 0x9d, 0x60, 0x31, 0xdc, 0x8f,
			0x33, 0xac, 0x3a, 0x16, 0x13, 0x5a, 0x97, 0x5f,
			0x70, 0x01, 0xb4, 0x95, 0x03, 0x89, 0x13, 0xd5,
			0xad, 0xb1, 0x78, 0x00, 0xf8, 0x85, 0x1c, 0xba,
		}},
	} {
		t.Run(row.role+"_golden", func(t *testing.T) {
			fixture := newBundlePrivateFixture(t)
			oracle := fixture.server
			if row.role == "worker" {
				oracle = fixture.worker
			}
			if sha256.Sum256(oracle.raw) != row.want {
				t.Fatalf("%s independent fixture ZIP differs from the golden", row.role)
			}
			raw, err := privatezip.Executable(row.role, oracle.member.Path, []byte(row.role+"\n"))
			if err != nil {
				t.Fatalf("%s executable writer refused the golden input", row.role)
			}
			if sha256.Sum256(raw) != row.want {
				t.Fatalf("%s executable ZIP differs from the golden", row.role)
			}
		})
	}
}
