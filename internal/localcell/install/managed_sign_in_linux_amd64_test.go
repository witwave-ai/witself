package install

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func TestManagedSignIn(t *testing.T) {
	pg := os.Getenv("WITSELF_LOCALCELL_PGBIN")
	if pg == "" {
		_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: no PostgreSQL binaries\n", t.Name())
		t.Skip("no PostgreSQL binaries")
	}
	req, _ := fixture(t, pg)
	home := filepath.Join(t.TempDir(), ".witself")
	t.Setenv("WITSELF_HOME", home)
	t.Setenv("WITSELF_RUNTIME", "local")
	ctx := t.Context()
	got, err := Install(ctx, req)
	removeMust(t, err)
	s, err := Status(ctx, req.Root)
	if err != nil || s.State != "stopped" || s.InstallationID != got.InstallationID {
		t.Fatal("installed cell is not stopped")
	}
	account := local.Account{ID: got.AccountID, Route: &local.Route{Kind: "local", Endpoint: s.Endpoint}}
	removeMust(t, local.SaveLocalSignIn("test", account, got.OperatorToken.Reveal(), got.AgentToken.Reveal()))
	journal, err := trust.InspectHandoff(ctx, req.Root)
	if err != nil || len(journal.Generations) != 1 {
		t.Fatal("missing generation")
	}
	var generation trust.Generation
	for name := range journal.Generations {
		generation, err = trust.LoadGeneration(req.Root, name)
		removeMust(t, err)
	}
	cfg, err := configuration(req.Root, generation)
	removeMust(t, err)
	cell, err := localcell.New(cfg)
	removeMust(t, err)
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = cell.Stop(c)
	})
	binary := filepath.Join(t.TempDir(), "witself")
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, "./cmd/witself")
	build.Dir = "../../.."
	if build.Run() != nil {
		t.Fatal("cannot build witself")
	}
	t.Setenv("HOME", t.TempDir())
	check := func(want string, args ...string) {
		t.Helper()
		command := exec.CommandContext(ctx, binary, args...)
		out, err := command.Output()
		if err != nil || !bytes.Contains(out, []byte(want)) {
			t.Fatalf("%s %s failed", args[0], args[1])
		}
	}
	for _, value := range []string{"first", "second"} {
		removeMust(t, cell.Start(ctx))
		status, err := Status(ctx, req.Root)
		if err != nil || status.Endpoint != s.Endpoint || status.AccountID != got.AccountID || status.State != "running" || !status.Ready {
			t.Fatal("started cell or route differs")
		}
		check("default", "realm", "list", "--account", "test", "--json")
		flags := []string{"--account", "test", "--realm", "default", "--agent", "default", "--json", "test/color"}
		check(value, append(append([]string{"fact", "set"}, flags...), value)...)
		check(value, append([]string{"fact", "get"}, flags...)...)
		removeMust(t, cell.Stop(ctx))
	}
}
