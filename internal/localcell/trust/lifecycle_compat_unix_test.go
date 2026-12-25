//go:build linux || darwin

package trust

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestInstallationWriterCompatibility(t *testing.T) {
	root, first, _ := handoffSupersededFixture(t)
	if err := fixtureRetire(t.Context(), root, first.Name, func(context.Context, string) (bool, error) { return false, nil }); err != nil {
		t.Fatal("retirement failed")
	}
	receipt := channelTestReceipt(root, "shell")
	receipt.OwnedPaths = nil
	receipt.InstallingIdentity = "123"
	if err := WriteChannelReceipt(t.Context(), root, receipt); err != nil {
		t.Fatal("receipt refused")
	}
	// Preserve every name, mode and byte except the machine-specific identity
	// fields. The original lifecycle predates the marker and persistent fences.
	tree := installationSnapshot(t, root)
	sum := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(tree)) {
		if name == installationMarker || strings.HasSuffix(name, ".lock") {
			continue
		}
		e := tree[name]
		if name == "payload/handoff.json" {
			// Through the version 2 codec: the struct's own JSON form
			// leaves out the claim, the own revision, the update binding
			// and the staging anchor.
			j, err := decodeHandoffJournal([]byte(e.data))
			if err != nil {
				t.Fatal("invalid journal")
			}
			for _, r := range j.Generations {
				if a := r.Receipt; a != nil {
					a.Host = ""
					a.Identity.Device = 0
					a.Identity.Inode = 0
				}
			}
			b, err := encodeHandoffJournal(j)
			if err != nil {
				t.Fatal("cannot normalize journal")
			}
			e.data = string(b)
		}
		_, _ = fmt.Fprintf(sum, "%q %o %q\n", name, e.mode, e.data)
	}
	// LC-JOURNAL-SWAP1 computed this hash on darwin/arm64 (Go 1.27.5). With
	// the identity fields above cleared, no input is meant to differ between
	// platforms; this test's run on Linux is what proves that.
	if got := base64.StdEncoding.EncodeToString(sum.Sum(nil)); got != "i+JKXeIwMz25vkcvGAlxQoomI+2Vq0LCj4bnmS0zYSk=" {
		t.Fatalf("lifecycle differs: %s", got)
	}
}
