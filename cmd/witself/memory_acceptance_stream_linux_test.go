package main

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
	"golang.org/x/sys/unix"
)

func TestAcceptanceOneShotPeer(t *testing.T) {
	f := newGenericProviderTestFixture(t, transcriptcapture.RuntimeCodex)
	t.Setenv("DSH_HOME", t.TempDir())
	t.Setenv("WITSELF_ACCOUNT", "")
	cfg := f.cfg
	cfg.AccountID = connectionRouteID
	cell := newAcceptanceEndpointServer(t, cfg)
	blackholeRouteDirectory(t)
	if err := local.Save(cfg.Account, local.Account{ID: cfg.AccountID, Route: &local.Route{Kind: "local", Endpoint: cell.url}}, rand.Text()); err != nil {
		t.Fatal(err)
	}
	writeGuardAgent(t, cfg, cell.subject)
	peer := cfg
	peer.Agent = "peer"
	writeGuardAgent(t, peer, cell.peer)
	if _, _, code := capturePlanCLI(t, func() int { return run([]string{"install", cfg.Runtime, "--user-hooks", "--agent", cfg.Agent}) }); code != 0 {
		t.Fatalf("fixture install exit %d", code)
	}

	for _, mode := range []string{"managed", "file", "initial"} {
		t.Run(mode, func(t *testing.T) {
			statePath := filepath.Join(t.TempDir(), "acceptance.json")
			prepare := func(extra ...string) string {
				t.Helper()
				before := cell.peers.Load()
				args := []string{"memory", "acceptance", "prepare", "--runtime", cfg.Runtime, "--state", statePath}
				_, stderr, code := capturePlanCLI(t, func() int { return run(append(args, extra...)) })
				if code != 0 || cell.peers.Load() <= before {
					t.Fatalf("prepare exit %d, requests to peer %d", code, cell.peers.Load()-before)
				}
				return stderr
			}

			start := []string{"--peer-agent", "peer", "--rehearsal"}
			var file, endpoint string
			if mode == "file" {
				file, endpoint = filepath.Join(t.TempDir(), "peer"), cell.url
				if err := os.WriteFile(file, []byte(cell.peer), 0600); err != nil {
					t.Fatal(err)
				}
				start = append(start, "--peer-token-file", file)
			}
			if mode != "initial" {
				prepare(start...)
				start = nil
			}

			// A closed low descriptor can be reused by the next capturePlanCLI
			// pipe, which would make a broken resume hang instead of failing.
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = reader.Close() }()
			if _, err := fmt.Fprintln(writer, cell.peer); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			fd, err := unix.FcntlInt(reader.Fd(), unix.F_DUPFD_CLOEXEC, 128)
			if err != nil {
				t.Fatal(err)
			}
			path := fmt.Sprintf("/dev/fd/%d", fd)
			stderr := prepare(append(start, "--peer-token-file", path)...)
			if err := unix.Close(fd); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(stderr, "peer token stream once") || strings.Contains(stderr, cell.peer) {
				t.Error("expected a one-use notice without the credential")
			}
			state, err := readAcceptanceState(statePath)
			if err != nil || state.PeerTokenFile != file || state.PeerTokenEndpoint != endpoint {
				t.Error("one-use stream changed the recorded peer file or endpoint")
			}
			prepare()
		})
	}
}
