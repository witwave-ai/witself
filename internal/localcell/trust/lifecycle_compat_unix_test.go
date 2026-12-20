//go:build linux || darwin

package trust

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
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
			var j HandoffJournal
			if json.Unmarshal([]byte(e.data), &j) != nil {
				t.Fatal("invalid journal")
			}
			for _, r := range j.Generations {
				if a := r.Receipt; a != nil {
					a.Host = ""
					a.Identity.Device = 0
					a.Identity.Inode = 0
				}
			}
			b, err := json.Marshal(j)
			if err != nil {
				t.Fatal("cannot normalize journal")
			}
			e.data = string(b)
		}
		_, _ = fmt.Fprintf(sum, "%q %o %q\n", name, e.mode, e.data)
	}
	if got := base64.StdEncoding.EncodeToString(sum.Sum(nil)); got != "6FMMHj4cCgr8YYNowVBaTLpqbqxJhq1SIckolFmqr/8=" {
		t.Fatalf("lifecycle differs: %s", got)
	}
}
