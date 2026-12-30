package trust

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestManagedInstallation(t *testing.T) {
	root := channelTestRoot(t)
	uid, foreign := "1000", "1001"
	if runtime.GOOS == "windows" {
		uid, foreign = "S-1-5-21-1", "S-1-5-21-2"
	}
	base := channelTestReceipt(root, "unmanaged")
	base.InstallingIdentity = uid
	base.OwnedPaths = nil

	cases := []struct {
		name   string
		change func(*ChannelReceipt)
		want   error
	}{
		{"first_revision", func(*ChannelReceipt) {}, nil},
		{"later_revision", func(r *ChannelReceipt) { r.Revision = 2 }, nil},
		{"zero_revision", func(r *ChannelReceipt) { r.Revision = 0 }, ReasonChannelReceiptInvalid},
		{"undeclared", func(r *ChannelReceipt) { *r = ChannelReceipt{Channel: "unmanaged"} }, ReasonChannelReceiptInvalid},
		{"absent", func(r *ChannelReceipt) { *r = ChannelReceipt{} }, ReasonChannelReceiptInvalid},
		{"shell", func(r *ChannelReceipt) { r.Channel = "shell" }, ReasonChannelActionRequired},
		{"homebrew", func(r *ChannelReceipt) { r.Channel = "homebrew" }, ReasonChannelActionRequired},
		{"linux_package", func(r *ChannelReceipt) { r.Channel = "linux_package" }, ReasonChannelActionRequired},
		{"msi", func(r *ChannelReceipt) { r.Channel = "msi" }, ReasonChannelActionRequired},
		{"unknown_channel", func(r *ChannelReceipt) { r.Channel = "unknown" }, ReasonChannelReceiptInvalid},
		{"owned_path", func(r *ChannelReceipt) { r.OwnedPaths = []string{filepath.Join(root, "owned")} }, ReasonChannelReceiptInvalid},
		{"foreign_installer", func(r *ChannelReceipt) { r.InstallingIdentity = foreign }, ReasonChannelReceiptInvalid},
		{"missing_set", func(r *ChannelReceipt) { r.ComponentSet = nil }, ReasonChannelReceiptInvalid},
		{"invalid_digest", func(r *ChannelReceipt) { r.ComponentSet.ManifestDigest = "invalid" }, ReasonChannelReceiptInvalid},
		{"missing_set_channel", func(r *ChannelReceipt) { r.ComponentSet.Channel = "" }, ReasonChannelReceiptInvalid},
		{"zero_set_sequence", func(r *ChannelReceipt) { r.ComponentSet.Sequence = 0 }, ReasonChannelReceiptInvalid},
		{"missing_set_tag", func(r *ChannelReceipt) { r.ComponentSet.Tag = "" }, ReasonChannelReceiptInvalid},
		{"missing_declaration_time", func(r *ChannelReceipt) { r.DeclaredAt = time.Time{} }, ReasonChannelReceiptInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			receipt := base
			identity := *base.ComponentSet
			receipt.ComponentSet = &identity
			tc.change(&receipt)
			if got := ManagedInstallation(receipt, uid); got != tc.want {
				t.Fatalf("ManagedInstallation returned %v, want %v", got, tc.want)
			}
		})
	}
}

func TestManagedInstallationAcceptsDifferentSelectedGeneration(t *testing.T) {
	receipt := channelTestReceipt(channelTestRoot(t), "unmanaged")
	receipt.OwnedPaths = nil
	selected := Generation{ManifestDigest: strings.Repeat("b", 64), Channel: "stable", Sequence: 2, Tag: "v2"}
	selectedSet := ComponentSetIdentity{
		ManifestDigest: selected.ManifestDigest, Channel: selected.Channel, Sequence: selected.Sequence, Tag: selected.Tag,
	}
	if *receipt.ComponentSet == selectedSet {
		t.Fatal("fixture must have a different installation origin and selected generation")
	}
	if err := ManagedInstallation(receipt, receipt.InstallingIdentity); err != nil {
		t.Fatalf("installation from a different generation refused: %v", err)
	}
}

func TestManagedInstallationLeavesUnmanagedAdapterRefused(t *testing.T) {
	root := channelTestRoot(t)
	receipt := channelTestReceipt(root, "unmanaged")
	receipt.OwnedPaths = nil
	if err := ManagedInstallation(receipt, receipt.InstallingIdentity); err != nil {
		t.Fatalf("fixture did not qualify as a managed installation: %v", err)
	}
	layout := channelTestLayout(root)
	adapter := NewChannelAdapter(receipt.Channel, layout)
	decision, err := adapter.PreflightUpdate(t.Context(), receipt, ChannelCandidate{
		WritePaths: []string{filepath.Join(layout.PayloadRoot, "new-generation", "host")},
	})
	if err != nil || decision != (PreflightDecision{Reason: ReasonChannelActionRequired}) {
		t.Fatalf("unmanaged adapter preflight returned %+v, %v", decision, err)
	}
}
