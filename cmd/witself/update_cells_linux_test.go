package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/install"
)

// The command asks the real search. The record of this cell is damaged, and a
// cell that cannot be read is still named.
func TestUpdateFindsARegisteredCell(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("the renderer refuses the user number 0")
	}
	dir := updateTestDirectory(t)
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	const id = "lc_abcdefghijklmnop"
	root := filepath.Join(dir, "cell")
	unit, err := localcell.RenderSystemdUserUnit(localcell.ServiceDescriptor{
		InstallationID: id, UID: strconv.Itoa(os.Getuid()), Root: root,
		Runtime: "local", Scope: "user", Adapter: "systemd-user",
		Payload: localcell.ServicePayload{Host: filepath.Join(root, "witself-service-host"), Generation: "fixture"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string][]byte{
		filepath.Join(root, ".witself-installation.json"):                              []byte("{}"),
		filepath.Join(dir, "config", "systemd", "user", "witself-cell-"+id+".service"): unit,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want := []install.RegisteredCell{{Root: root}}
	if got := newProgramUpdater().cells(t.Context()); !slices.Equal(got, want) {
		t.Fatalf("registered cells %+v, want %+v", got, want)
	}
}
