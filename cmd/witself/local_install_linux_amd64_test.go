package main

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalInstallPhysicalLimit(t *testing.T) {
	f := liSetup(t)
	parent, err := filepath.EvalSymlinks(f.parent)
	liMust(t, err)
	// The spelling supplied to the CLI stays short. Only the resolved path
	// reaches the boundary, with a multibyte character in the last component.
	padding := 86 - len(parent) - len("//é")
	if padding < 1 {
		t.Fatal("temporary parent is too long for the 86-byte installation path fixture")
	}
	target := filepath.Join(parent, strings.Repeat("x", padding))
	liMust(t, os.Mkdir(target, 0700))
	alias := filepath.Join(parent, "a")
	liMust(t, os.Symlink(target, alias))
	before := lcaTree(t, parent)
	for _, tc := range []struct{ name, reason, detail, message string }{
		{"é", "set_refused", "no_trust_root", liNoTrust},
		{"éx", "request_invalid", "", "The installation path is too long: it can have at most 86 bytes after links are resolved."},
		{"$x", "request_invalid", "", ""},
	} {
		f.root = filepath.Join(alias, tc.name)
		out, stderr, code := capturePlanCLI(t, func() int {
			return run(append([]string{"local", "install"}, f.args("install", "test")...))
		})
		liExpect(t, liReceipt(t, code, out, stderr, 1), localCellReceipt{
			Operation: "install", Outcome: "refused", Reason: tc.reason, SetReason: tc.detail, Message: tc.message,
		})
		if !maps.Equal(before, lcaTree(t, parent)) {
			t.Fatal("path refusal changed the root or home")
		}
	}
}

func TestLocalInstallBeforeMarker(t *testing.T) {
	f := liSetup(t)
	f.a = localCellAdapter()
	liMust(t, os.MkdirAll(filepath.Join(f.root, "payload"), 0700))
	before := lcaTree(t, f.parent)
	if f.call(t.Context(), t, "status", "", 1).Reason != "not_installed" {
		t.Fatal("missing marker was treated as an installation")
	}
	if !maps.Equal(before, lcaTree(t, f.parent)) {
		t.Fatal("status changed the root or home")
	}
	got := f.call(t.Context(), t, "install", "test", 1)
	if got.Reason != "unreadable" || !strings.Contains(got.Message, "no installer is running, move this directory aside") {
		t.Fatal("missing guidance for an interrupted installation without an ID")
	}
	if !maps.Equal(before, lcaTree(t, f.parent)) {
		t.Fatal("refusal changed the root or home")
	}
}
