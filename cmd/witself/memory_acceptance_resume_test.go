package main

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/runtimeacceptance"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

func TestAcceptanceResumeAddsPeerFile(t *testing.T) {
	f := newGenericProviderTestFixture(t, transcriptcapture.RuntimeCodex)
	t.Setenv("DSH_HOME", t.TempDir())
	t.Setenv("WITSELF_ACCOUNT", "")
	cfg := f.cfg
	cfg.AccountID = connectionRouteID
	cell := newAcceptanceEndpointServer(t, cfg)
	lookups := blackholeRouteDirectory(t)
	if err := local.Save(cfg.Account, local.Account{ID: cfg.AccountID, Route: &local.Route{Kind: "local", Endpoint: cell.url}}, rand.Text()); err != nil {
		t.Fatal(err)
	}
	writeGuardAgent(t, cfg, cell.subject)
	if _, _, code := capturePlanCLI(t, func() int { return run([]string{"install", cfg.Runtime, "--user-hooks"}) }); code != 0 {
		t.Fatalf("fixture install exited %d", code)
	}
	peer := cfg
	peer.Agent = "peer"
	managed := writeGuardAgent(t, peer, cell.peer)
	path := filepath.Join(f.witselfHome, "acceptance.json")
	prepare := func(extra ...string) (int, string) {
		args := []string{"memory", "acceptance", "prepare", "--runtime", cfg.Runtime, "--state", path}
		_, stderr, code := capturePlanCLI(t, func() int { return run(append(args, extra...)) })
		return code, stderr
	}
	if code, stderr := prepare("--peer-agent", "peer", "--rehearsal"); code != 0 {
		t.Fatalf("initial preparation exited %d: %s", code, stderr)
	}
	initial, err := readAcceptanceState(path)
	if err != nil || initial.PeerTokenFile != "" || initial.PeerTokenEndpoint != "" {
		t.Fatal("expected a prepared run without an explicit peer file")
	}
	file := filepath.Join(f.witselfHome, "peer")
	if err := os.Rename(managed, file); err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{runtimeacceptance.PhaseReady, runtimeacceptance.PhasePreparing} {
		t.Run(phase, func(t *testing.T) {
			state := initial
			state.Phase = phase
			if phase == runtimeacceptance.PhasePreparing {
				state.Fixtures.PeerMemoryID = ""
			}
			if err := state.write(path); err != nil {
				t.Fatal(err)
			}
			before := cell.peers.Load()
			if code, stderr := prepare("--peer-token-file", file); code != 0 {
				t.Fatalf("resume with first peer file exited %d: %s", code, stderr)
			}
			saved, err := readAcceptanceState(path)
			if err != nil || saved.Phase != runtimeacceptance.PhaseReady || saved.PeerTokenFile != file || saved.PeerTokenEndpoint != cell.url {
				t.Fatal("resume did not persist the peer file and endpoint together")
			}
			if code, _ := prepare(); code != 0 || cell.peers.Load() < before+2 || lookups.Load() != 0 {
				t.Error("later resume did not reuse the recorded file on the subject server")
			}
		})
	}
}
