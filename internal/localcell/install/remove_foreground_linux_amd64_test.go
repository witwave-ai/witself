package install

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/localcell"
)

func TestRemoveForegroundSignIn(t *testing.T) {
	// The build makes this test's first TempDir, before serviceFixture can
	// shorten the parent, and local start refuses a root that is too long.
	shortRootParent(t)
	cli := buildServiceBinary(t, "witself")
	r, _ := serviceFixture(t)
	removeLogin(t, r.Root)
	t.Setenv("XDG_RUNTIME_DIR", "")
	cell, err := localcell.New(localcell.Config{Root: r.Root})
	removeMust(t, err)
	state, err := cell.Inspect(t.Context())
	removeMust(t, err)
	state.Manifest.AccountID = "acc_abcdefghijklmnop"
	removeJSON(t, r.Root, "manifest.json", state.Manifest)
	// The foreground launch prepares a real descriptor and execs a host
	// that exits immediately without contacting a manager.
	removeStageHost(t, r.Root, fixtureBytes(t, "/bin/true"))
	s := managedService{t: t, cli: cli, root: r.Root, id: r.InstallationID}
	account := local.Account{ID: state.Manifest.AccountID, Route: &local.Route{Kind: "local", Endpoint: s.local(0, "status").Endpoint}}
	removeMust(t, local.SaveLocalSignIn("test", account, "witself_opr_fixture", "witself_agt_fixture"))
	s.command(0, "local", "start", "--root", r.Root)
	d, err := cell.ServiceDescriptor()
	if err != nil || d.Adapter != "systemd-user" {
		t.Fatal("foreground launch did not prepare a systemd descriptor")
	}
	got := s.local(0, "remove", "--installation-id", r.InstallationID, "--account", "test")
	if got.SignIn != "cleared" || local.LocalSignInFree("test") != nil {
		t.Fatal("matching sign-in survived removal")
	}
	managedAbsent(t, r.Root)
}

func TestRemoveOfflineChildReceipt(t *testing.T) {
	shortRootParent(t)
	cli := buildServiceBinary(t, "witself")
	r, _ := serviceFixture(t)
	removeLogin(t, r.Root)
	t.Setenv("XDG_RUNTIME_DIR", "")
	removeServiceRecord(t, r.Root, "systemd-user")
	pid := removeChild(t)
	start, _ := removeChildIdentity(t, pid)
	removeProcess(t, r.Root, "server", pid, start)
	s := managedService{t: t, cli: cli, root: r.Root, id: r.InstallationID}
	parent := filepath.Dir(r.Root)
	before := removeSnapshot(t, parent)
	got := s.local(1, "remove", "--installation-id", r.InstallationID, "--account", "test")
	if got.Outcome != "failed" || got.Reason != "busy" || got.Message != "A process of this installation is still running. Start it with witself local start, stop it with Ctrl-C, then remove it. If it cannot be started, run the removal from a login where the systemd user manager is available." {
		t.Fatal("missing live child guidance")
	}
	if !maps.Equal(before, removeSnapshot(t, parent)) {
		t.Fatal("busy removal changed the cell or login")
	}
}

func TestRemoveHostReceipt(t *testing.T) {
	cli := buildServiceBinary(t, "witself")
	for _, scenario := range []string{"running", "missing", "unmatched"} {
		t.Run(scenario, func(t *testing.T) {
			r, _ := serviceFixture(t)
			removeLogin(t, r.Root)
			t.Setenv("XDG_RUNTIME_DIR", "")
			removeServiceRecord(t, r.Root, "systemd-user")
			pid := removeChild(t)
			start, _ := removeChildIdentity(t, pid)
			var want string
			switch scenario {
			case "running":
				removeHeld(t, r.Root, ".service-host.lock")
				want = runningHostMessage
			case "missing":
				removeMust(t, os.Remove(filepath.Join(r.Root, ".service-host.lock")))
				want = "The host lock file is missing. Retry removal from a login where the systemd user manager is available."
			case "unmatched":
				start = "unrelated"
				want = unverifiedProcessMessage
			}
			removeProcess(t, r.Root, "server", pid, start)
			checkBusyReceipt(t.Context(), t, cli, r, want)
		})
	}
}

const (
	runningHostMessage       = "This installation is running. Stop it with Ctrl-C in its terminal or through its service manager before removing it."
	unverifiedProcessMessage = "A process with a number this installation recorded is running, but it cannot be identified as this installation's. Check that process before removing."
)

func checkBusyReceipt(ctx context.Context, t *testing.T, cli string, r RemoveRequest, want string) {
	t.Helper()
	parent := filepath.Dir(r.Root)
	before := serviceTree(t, parent)
	ctx, cancel := context.WithTimeout(ctx, 8*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, "local", "remove", "--root", r.Root, "--installation-id", r.InstallationID, "--account", "test")
	cmd.WaitDelay = serviceExecPipeWait
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if ctx.Err() != nil || err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || stderr.Len() != 0 {
		t.Fatal("remove did not exit 1 with a receipt")
	}
	var got managedReceipt
	if bytes.Count(raw, []byte("\n")) != 1 || json.Unmarshal(raw, &got) != nil || got.Operation != "remove" || got.InstallationID != "" ||
		got.Outcome != "failed" || got.Reason != "busy" || got.Message != want {
		t.Fatal("wrong busy guidance")
	}
	if !maps.Equal(before, serviceTree(t, parent)) {
		t.Fatal("busy removal changed the cell or login")
	}
}
