package install

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

// Build inert executable members and use ephemeral signers so the test needs
// neither installed programs nor a signing identity on disk.
func removeStage(t *testing.T, root string) localcell.ServicePayload {
	t.Helper()
	return removeStageHost(t, root, []byte("fixture"))
}

func removeStageHost(t *testing.T, root string, image []byte) localcell.ServicePayload {
	t.Helper()
	return removeStageImages(t, root, map[string][]byte{"service_host/witself-service-host": image})
}

// removeStageImages stages and activates one generation. A member without an
// image of its own holds the fixture's bytes.
func removeStageImages(t *testing.T, root string, images map[string][]byte) localcell.ServicePayload {
	t.Helper()
	payload, _ := removeStageWithSuccessor(t, root, images)
	return payload
}

// removeStageWithSuccessor publishes the first entry and lets a test activate
// another signed generation without moving either projection.
func removeStageWithSuccessor(t *testing.T, root string, images map[string][]byte) (localcell.ServicePayload, func() localcell.ServicePayload) {
	t.Helper()
	raw, err := os.ReadFile("../trust/testdata/vectors/positive-built-dist.json")
	removeMust(t, err)
	set, err := trust.ParseComponentSet(raw)
	removeMust(t, err)
	platform := &set.Platforms[0]
	platform.Arch = runtime.GOARCH
	members := map[string][]string{
		"app":          {"app/witself"},
		"service_host": {"service_host/witself-service-host"},
		"server":       {"server/witself-server"},
		"worker":       {"worker/witself-worker"},
		"postgresql":   {"postgresql/bin/postgres", "postgresql/bin/initdb", "postgresql/bin/pg_ctl", "postgresql/bin/psql", "postgresql/bin/createdb", "postgresql/bin/pg_controldata"},
	}
	archives := make(map[string]string)
	dir := t.TempDir()
	for i := range platform.Components {
		component := &platform.Components[i]
		path := filepath.Join(dir, component.Role+".zip")
		file, err := os.Create(path)
		removeMust(t, err)
		archive := zip.NewWriter(file)
		for _, member := range members[component.Role] {
			header := &zip.FileHeader{Name: member, Method: zip.Store}
			header.SetMode(0755)
			writer, err := archive.CreateHeader(header)
			removeMust(t, err)
			body, ok := images[member]
			if !ok {
				body = []byte("fixture")
			}
			_, err = writer.Write(body)
			removeMust(t, err)
		}
		removeMust(t, archive.Close())
		removeMust(t, file.Close())
		component.Archive, component.Inventory, err = trust.InspectArchive(t.Context(), path, "zip")
		removeMust(t, err)
		component.Ownership.PrivatePayloadPaths = nil
		for _, entry := range component.Inventory {
			component.Ownership.PrivatePayloadPaths = append(component.Ownership.PrivatePayloadPaths, entry.Path)
		}
		archives[component.Role] = path
	}
	signer := func() (*rsa.PrivateKey, trust.PublicKey) {
		key, err := rsa.GenerateKey(rand.Reader, 3072)
		removeMust(t, err)
		public, err := trust.PublicKeyFromRSA(&key.PublicKey)
		removeMust(t, err)
		return key, public
	}
	authority, public := signer()
	release, delegated := signer()
	clock := trust.Clock{Now: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Trusted: true}
	state := trust.NewMemoryState()
	verifier := trust.NewVerifier(trust.Options{Roots: []trust.PublicKey{public}, State: state, Clock: clock, OS: runtime.GOOS, Arch: runtime.GOARCH})
	doc, err := json.Marshal(trust.Delegation{
		FormatVersion: 1, Critical: []string{}, Kind: "delegation", RootSequence: 1, DelegationSequence: 1,
		IssuedAt: "2026-01-01T00:00:00Z", ExpiresAt: "2030-01-01T00:00:00Z",
		Keys: []trust.PublicKey{delegated}, RevokedKeyIDs: []string{},
	})
	removeMust(t, err)
	envelope, err := trust.SignDocument(doc, "delegation", authority)
	removeMust(t, err)
	if out := verifier.VerifyDelegation(doc, envelope); !out.Accepted {
		t.Fatal(out.Reason)
	}
	activate := func() localcell.ServicePayload {
		t.Helper()
		doc, err := json.Marshal(set)
		removeMust(t, err)
		parsed, err := trust.ParseComponentSet(doc)
		removeMust(t, err)
		envelope, err := trust.SignDocument(doc, parsed.Kind, release)
		removeMust(t, err)
		components := parsed.Platforms[0].Components
		if out := verifier.AcceptSet(doc, envelope, components); !out.Accepted {
			t.Fatal(out.Reason)
		}
		generation, err := trust.StageGeneration(t.Context(), verifier, state, trust.VerifiedSet{Document: doc, Envelope: envelope}, components, archives, root)
		removeMust(t, err)
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(root, "payload", generation.Name), 0700) })
		payload, _, err := trust.Activate(t.Context(), root, generation.Name, clock)
		removeMust(t, err)
		return payload
	}
	payload := activate()
	removal, err := trust.OpenRemoval(root)
	removeMust(t, err)
	id := removal.ID()
	removeMust(t, removal.Close())
	_, err = trust.Republish(t.Context(), root, id, func(context.Context) error { return nil })
	removeMust(t, err)
	want, err := filepath.Rel(root, payload.Host)
	removeMust(t, err)
	if text, err := os.Readlink(filepath.Join(root, "witself-service-host")); err != nil || text != want {
		t.Fatal("staged entry does not name the staged host member")
	}
	return payload, func() localcell.ServicePayload {
		set.ReleaseSequence++
		set.ReleaseTag = fmt.Sprintf("v1.3.%d", set.ReleaseSequence)
		return activate()
	}
}

func TestRemoveConfig(t *testing.T) {
	r, _ := removeFixture(t)
	d := localcell.ServiceDescriptor{Root: r.Root, Payload: removeStage(t, r.Root)}
	want := filepath.Join(r.Root, "payload", d.Payload.Generation, "postgresql/postgresql/bin")
	if cfg := removeGenerationConfig(d.Root, d.Payload.Generation); cfg.Binaries.PostgresDir != want || cfg.Timeout != 60*time.Second {
		t.Fatal("missing checked PostgreSQL directory or timeout")
	}
	program := filepath.Join(want, "pg_ctl")
	info, err := os.Stat(program)
	removeMust(t, err)
	removeMust(t, os.Chmod(program, 0700))
	removeMust(t, os.WriteFile(program, []byte("Fixture"), 0700))
	removeMust(t, os.Chmod(program, info.Mode()))
	if _, err := trust.LoadGeneration(r.Root, d.Payload.Generation); err != nil {
		t.Fatal("byte change also invalidated generation metadata")
	}
	if cfg := removeGenerationConfig(d.Root, d.Payload.Generation); cfg.Binaries != (localcell.Binaries{}) {
		t.Fatal("changed byte admitted unchecked programs")
	}
}
