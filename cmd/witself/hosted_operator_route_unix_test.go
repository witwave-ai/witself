//go:build !windows

package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

// The route is set after the first look at the binding and before the token
// arrives, so the token already belongs to the local server.
func TestHostedOperatorRouteSetDuringTokenRead(t *testing.T) {
	connectionRouteTestHome(t, nil)
	path, err := local.TokenPath(connectionRouteAccount)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	set, returned := make(chan error, 1), make(chan struct{})
	// The open succeeds only while the pipe has a reader.
	openPipe := func() (*os.File, error) {
		for {
			pipe, err := os.OpenFile(path, os.O_WRONLY|unix.O_NONBLOCK, 0)
			if !errors.Is(err, unix.ENXIO) {
				return pipe, err
			}
			select {
			case <-returned:
				return nil, err
			case <-time.After(time.Millisecond):
			}
		}
	}
	go func() {
		pipe, err := openPipe()
		if err != nil {
			set <- err
			return
		}
		err = local.SetRoute(connectionRouteAccount, &local.Route{Kind: "local", Endpoint: "http://127.0.0.1:1"})
		_, writeErr := pipe.WriteString("synthetic-local-server-token\n")
		set <- errors.Join(err, writeErr, pipe.Close())
		// macOS can lose the end of file of a single close, so repeat it.
		for {
			again, err := openPipe()
			if err != nil {
				return
			}
			_ = again.Close()
		}
	}()
	_, _, token, err := resolveHostedOperator(connectionRouteAccount)
	close(returned)
	if setErr := <-set; setErr != nil {
		t.Fatal(setErr)
	}
	if !errors.Is(err, errLocalRoute) || token != "" {
		t.Fatal("a token read after the route was set was returned for the hosted service")
	}
}

// The writer can open the FIFO only once the resolver has read the binding
// and opened the credential. Publish a new binding before supplying any bytes.
func changeDuringGuardRead(t *testing.T, path, credential string, change func() error, run func()) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(path, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		var sent bool
		var result error
		defer func() { finished <- result }()
		for {
			select {
			case <-done:
				if !sent {
					result = errors.New("credential was never opened")
				}
				return
			default:
			}
			pipe, err := os.OpenFile(path, os.O_WRONLY|unix.O_NONBLOCK, 0)
			if errors.Is(err, unix.ENXIO) {
				time.Sleep(time.Millisecond)
				continue
			}
			if err != nil {
				result = err
				return
			}
			if !sent {
				result = change()
				_, err = pipe.WriteString(credential)
				result = errors.Join(result, err)
				sent = true
			}
			// Repeat the close for macOS until the reader observes EOF.
			result = errors.Join(result, pipe.Close())
			time.Sleep(time.Millisecond)
		}
	}()
	defer func() {
		close(done)
		if err := <-finished; err != nil {
			t.Error(err)
		}
	}()
	run()
}

func TestRouteGuardConnectionRead(t *testing.T) {
	for _, resolver := range []string{"connect", "agent", "domain", "hook", "console"} {
		for _, change := range []string{"route", "id"} {
			t.Run(resolver+"/"+change, func(t *testing.T) {
				cfg := setupRouteRuntime(t)
				p := newGuardPair(t, cfg)
				path, err := local.TokenPath(cfg.Account)
				if err != nil {
					t.Fatal(err)
				}
				if resolver == "agent" || resolver == "hook" {
					path = writeGuardAgent(t, cfg, p.hosted.credential)
				}
				if resolver == "domain" {
					t.Setenv("WITSELF_TOKEN", p.routed.credential)
				}
				replace := func() error {
					if change == "route" {
						return local.SetRoute(cfg.Account, p.routed.route())
					}
					home, err := local.Home()
					if err != nil {
						return err
					}
					data, err := json.Marshal(local.Config{Accounts: map[string]local.Account{cfg.Account: {ID: "acc_replacement"}}})
					if err != nil {
						return err
					}
					return os.WriteFile(filepath.Join(home, "config.json"), data, 0600)
				}
				lookups := int32(0)
				changeDuringGuardRead(t, path, p.routed.credential, replace, func() {
					var endpoint, credential string
					var err error
					switch resolver {
					case "connect":
						endpoint, credential, err = connect(t.Context(), cfg.Account, "", "")
					case "domain":
						endpoint, credential, err = connectDomain(t.Context(), cfg.Account, "", "")
					case "agent":
						var conn agentConnection
						conn, err = connectAgent(t.Context(), cfg.Account, cfg.Realm, cfg.Agent, "", "")
						endpoint, credential = conn.Endpoint, conn.Token
					case "hook":
						source := installedHydrationSource{cfg: cfg}
						_, err = source.Self(t.Context(), client.SelfOptions{})
					case "console":
						identity := client.SelfIdentity{AccountID: cfg.AccountID, RealmID: "realm_guard", RealmName: cfg.Realm, AgentID: cfg.AgentID, AgentName: cfg.Agent}
						conn := agentConnection{Endpoint: p.hosted.url, Token: rand.Text(), AccountID: cfg.AccountID, AccountName: cfg.Account, RealmName: cfg.Realm, AgentName: cfg.Agent}
						if resolveAccountConsoleManager(t.Context(), conn, identity, false, connectionLocate) != nil {
							t.Error("the console trusts a manager token read after the change")
						}
						lookups = 1
						return
					}
					if err == nil || err.Error() != "the local account changed while the command started; run it again" || endpoint != "" || credential != "" {
						t.Error("expected empty connection and retry refusal after credential read")
					}
				})
				p.require(t, 0, 0, lookups)
			})
		}
	}
}

func TestRouteGuardMCPRead(t *testing.T) {
	cfg := setupRouteRuntime(t)
	t.Setenv("HOME", t.TempDir())
	p := newGuardPair(t, cfg)
	backend, err := newConfiguredMCPBackend(cfg, mcpProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	session := mcpToolMatrixSession(t, backend, "", mcpServerOptions{Profile: mcpProfileFull}, mcpToolMatrixHooks{})
	for _, row := range mcpToolMatrixRows() {
		if row.LocalOnly != "" {
			continue
		} // No token read.
		t.Run(row.Tool, func(t *testing.T) {
			if err := local.SetRoute(cfg.Account, nil); err != nil {
				t.Fatal(err)
			}
			path, err := local.AgentTokenPath(cfg.Account, cfg.Realm, cfg.Agent)
			if err != nil {
				t.Fatal(err)
			}
			changeDuringGuardRead(t, path, p.routed.credential, func() error {
				return local.SetRoute(cfg.Account, p.routed.route())
			}, func() { requireGuardToolRefusal(t, session, row) })
			p.require(t, 0, 0, 0)
		})
	}
}

// The provider program runs between the choice of the saved endpoint and the
// read of the token. An account replaced in that window must not be used.
func TestRouteGuardInstallWindow(t *testing.T) {
	for _, change := range []string{"none", "route", "id"} {
		t.Run(change, func(t *testing.T) {
			f := newGenericProviderTestFixture(t, transcriptcapture.RuntimeCodex)
			t.Setenv("DSH_HOME", t.TempDir())
			t.Setenv("WITSELF_ACCOUNT", "")
			cfg := f.cfg
			cfg.AccountID = connectionRouteID
			home, err := local.Home()
			if err != nil {
				t.Fatal(err)
			}
			replacement, cli := filepath.Join(f.root, "next.json"), filepath.Join(f.root, "provider.sh")
			script := fmt.Sprintf("#!/bin/sh\n[ ! -f '%[1]s' ] || cp '%[1]s' '%[2]s'\nexec '%[3]s' \"$@\"\n", replacement, filepath.Join(home, "config.json"), f.cli)
			if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			if err := configureGenericProviderBinding(&cfg, cli, f.witself); err != nil {
				t.Fatal(err)
			}
			p := newGuardPair(t, cfg)
			if err := local.Save(cfg.Account, local.Account{ID: cfg.AccountID}, rand.Text()); err != nil {
				t.Fatal(err)
			}
			next, credential := local.Account{ID: cfg.AccountID}, p.hosted.credential
			switch change {
			case "route":
				next.Route, credential = p.routed.route(), p.routed.credential
			case "id":
				next.ID, credential = "acc_replacement", p.routed.credential
			}
			writeGuardAgent(t, cfg, credential)
			previous := cfg
			previous.Endpoint = p.hosted.url
			if err := transcriptcapture.SaveConfig(previous); err != nil {
				t.Fatal(err)
			}
			binding, err := genericMCPBindingFromConfig(previous)
			if err != nil {
				t.Fatal(err)
			}
			if err := addGenericMCPUnchecked(cli, previous, binding); err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(local.Config{Accounts: map[string]local.Account{cfg.Account: next}})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(replacement, data, 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("CODEX_CLI_PATH", cli)
			_, stderr, code := capturePlanCLI(t, func() int { return installCmd([]string{cfg.Runtime, "--user-hooks"}) })
			if change == "none" {
				p.require(t, 1, 0, 1)
				if code != 0 {
					t.Fatalf("unchanged account refused: %s", stderr)
				}
				return
			}
			p.require(t, 0, 0, 1)
			if code != 1 || !strings.Contains(stderr, errConnectionChanged.Error()) {
				t.Fatalf("exit %d without the refusal", code)
			}
		})
	}
}
