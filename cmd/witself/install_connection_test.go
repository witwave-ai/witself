package main

import (
	"crypto/rand"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

// Include directory entries and link targets. Do not follow a link outside
// the fixture, or print the file contents in a failure report.
func assertHomeUnchanged(t *testing.T, home string) func() {
	t.Helper()
	snapshot := func() map[string]string {
		t.Helper()
		tree := make(map[string]string)
		err := filepath.WalkDir(home, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			var data string
			switch {
			case entry.Type().IsRegular():
				var b []byte
				b, err = os.ReadFile(path)
				data = string(b)
			case entry.Type()&os.ModeSymlink != 0:
				data, err = os.Readlink(path)
			}
			tree[path] = entry.Type().String() + data
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return tree
	}
	before := snapshot()
	return func() {
		t.Helper()
		if !reflect.DeepEqual(before, snapshot()) {
			t.Error("refusal changed the home")
		}
	}
}

func routeInstallFixture(t *testing.T) (genericProviderTestFixture, *guardPair) {
	t.Helper()
	f := newGenericProviderTestFixture(t, transcriptcapture.RuntimeCodex)
	t.Setenv("DSH_HOME", t.TempDir())
	t.Setenv("WITSELF_ACCOUNT", "")
	f.cfg.AccountID = connectionRouteID
	p := newGuardPair(t, f.cfg)
	if err := local.Save(f.cfg.Account, local.Account{ID: f.cfg.AccountID, Route: p.routed.route()}, rand.Text()); err != nil {
		t.Fatal(err)
	}
	writeGuardAgent(t, f.cfg, p.routed.credential)
	return f, p
}

func saveInstallFixture(t *testing.T, cfg transcriptcapture.Config) {
	t.Helper()
	if err := transcriptcapture.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	binding, err := genericMCPBindingFromConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := addGenericMCPUnchecked(cfg.RuntimeCLICommand, cfg, binding); err != nil {
		t.Fatal(err)
	}
}

func TestInstallCredentialRefusals(t *testing.T) {
	for _, tc := range []string{"account", "link", "link-parent", "foreign", "file-only", "changed-endpoint", "drop-with-foreign", "missing"} {
		t.Run(tc, func(t *testing.T) {
			f, p := routeInstallFixture(t)
			cfg := f.cfg
			managed := writeGuardAgent(t, cfg, p.routed.credential)
			file := filepath.Join(f.root, "external")
			args := []string{cfg.Runtime, "--user-hooks"}
			want := "Use --account " + cfg.Account + " and omit --token-file and --endpoint to follow its route"
			switch tc {
			case "account", "link", "link-parent", "foreign":
				endpoint := p.routed.url
				if tc == "foreign" {
					endpoint = p.hosted.url
				}
				switch tc {
				case "link":
					if err := os.Symlink(managed, file); err != nil {
						t.Fatal(err)
					}
				case "link-parent":
					if err := os.Symlink(filepath.Dir(managed), file); err != nil {
						t.Fatal(err)
					}
					file = filepath.Join(file, filepath.Base(managed))
				default:
					file = managed
				}
				args = append(args, "--endpoint", endpoint, "--token-file", file)
			default:
				cfg.Endpoint, cfg.TokenFile = p.routed.url, file
				if tc != "missing" {
					if err := os.WriteFile(file, []byte(p.routed.credential), 0600); err != nil {
						t.Fatal(err)
					}
				}
				switch tc {
				case "file-only":
					cfg.TokenFile = ""
					args = append(args, "--token-file", file)
					want = "give --endpoint"
				case "changed-endpoint":
					args = append(args, "--endpoint", p.hosted.url)
					want = "also give --token-file"
				case "drop-with-foreign":
					args = append(args, "--endpoint", p.hosted.url, "--token-file=")
					want = "omit --endpoint"
				case "missing":
					want = "--token-file="
				}
				saveInstallFixture(t, cfg)
			}
			defer assertHomeUnchanged(t, f.witselfHome)()
			_, stderr, code := capturePlanCLI(t, func() int { return installCmd(args) })
			p.require(t, 0, 0, 0)
			if code == 0 || !strings.Contains(stderr, want) || strings.Contains(stderr, "--account/--agent") {
				t.Fatalf("wrong refusal, exit %d", code)
			}
		})
	}
}

func TestVerifyManagedBinding(t *testing.T) {
	for _, tc := range []string{"rebound", "forgotten", "linked", "wrong-name"} {
		t.Run(tc, func(t *testing.T) {
			f, p := routeInstallFixture(t)
			cfg := f.cfg
			_, _, code := capturePlanCLI(t, func() int {
				return installCmd([]string{cfg.Runtime, "--user-hooks", "--agent", cfg.Agent})
			})
			installed, err := transcriptcapture.LoadConfig(cfg.Runtime)
			if code != 0 || err != nil {
				t.Fatalf("initial install exit %d", code)
			}
			cfg = installed
			p.require(t, 0, 1, 0)
			want := errInstalledEndpoint
			switch tc {
			case "rebound":
				cfg.AccountID = "acc_former"
			case "forgotten":
				if err := local.Delete(cfg.Account); err != nil {
					t.Fatal(err)
				}
				_, _, want = local.ResolveAccount(cfg.Account)
			case "linked", "wrong-name":
				owner := cfg
				if tc == "wrong-name" {
					owner.Account = "other"
				}
				cfg.Endpoint, cfg.TokenFile = p.hosted.url, filepath.Join(f.root, "alias")
				if err := os.Symlink(writeGuardAgent(t, owner, p.routed.credential), cfg.TokenFile); err != nil {
					t.Fatal(err)
				}
				want = fmt.Errorf("token file for --account %s: %w", owner.Account, errInstalledEndpoint)
				if tc == "wrong-name" {
					want = savedPairOwnerError(owner.Account)
					cfg.Endpoint = p.routed.url
				}
			}
			if err := transcriptcapture.SaveConfig(cfg); err != nil {
				t.Fatal(err)
			}
			defer assertHomeUnchanged(t, f.witselfHome)()
			status := verifyInstalledIntegration(cfg.Runtime, integrationPlatformStatus{SupportedOnPlatform: true}, cfg)
			_, err = (&installedHydrationSource{cfg: cfg}).Self(t.Context(), client.SelfOptions{})
			p.require(t, 0, 1, 0)
			if want == nil || err == nil || status.State != integrationVerificationDrifted ||
				status.Message != want.Error() || err.Error() != status.Message {
				t.Errorf("hook and verify must give the same drift reason, got %s", status.State)
			}
		})
	}
}

func TestRouteAdviceEquivalence(t *testing.T) {
	f, p := routeInstallFixture(t)
	cfg := f.cfg
	cfg.Endpoint = p.routed.url + "/"
	saveInstallFixture(t, cfg)
	set := []string{"set", "--local-endpoint", p.routed.url, cfg.Account}
	if _, stderr, code := capturePlanCLI(t, func() int { return accountRouteCmd(set) }); code != 0 || stderr != routeRestartNote {
		t.Error("equivalent route caused a reinstall notice")
	}
	if _, stderr, code := capturePlanCLI(t, func() int { return installCmd([]string{cfg.Runtime, "--user-hooks"}) }); code != 0 || strings.Contains(stderr, "earlier installation") {
		t.Error("equivalent saved address was treated as conflicting")
	}
	p.require(t, 0, 2, 0)
	cfg.TokenFile = writeGuardAgent(t, cfg, p.routed.credential)
	cfg.Endpoint = p.hosted.url
	if err := transcriptcapture.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code := capturePlanCLI(t, func() int { return accountRouteCmd(set) }); code != 0 || !strings.Contains(stderr, "--token-file=") {
		t.Error("missing advice for a managed file")
	}
	clearRoute := func() int { return accountRouteCmd([]string{"clear", cfg.Account}) }
	if _, stderr, code := capturePlanCLI(t, clearRoute); code != 0 || !strings.Contains(stderr, "--endpoint=") {
		t.Error("missing advice when clearing a route")
	}
	defer assertHomeUnchanged(t, f.witselfHome)()
	if _, stderr, code := capturePlanCLI(t, clearRoute); code != 0 || stderr != "" {
		t.Error("clearing an absent route printed advice")
	}
	p.require(t, 0, 3, 0)
}

func TestInstallNewAccountDropsAgent(t *testing.T) {
	f, p := routeInstallFixture(t)
	cfg := f.cfg
	cfg.Account, cfg.Agent, cfg.AgentName = "earlier", "old-agent", "old-agent"
	cfg.Endpoint, cfg.TokenFile = p.hosted.url, filepath.Join(f.root, "independent")
	if err := os.WriteFile(cfg.TokenFile, []byte(p.hosted.credential), 0600); err != nil {
		t.Fatal(err)
	}
	saveInstallFixture(t, cfg)
	_, _, code := capturePlanCLI(t, func() int {
		return installCmd([]string{cfg.Runtime, "--user-hooks", "--account", f.cfg.Account})
	})
	got, err := transcriptcapture.LoadConfig(cfg.Runtime)
	if code != 0 || err != nil || got.Agent != f.cfg.Agent || got.Account != f.cfg.Account || got.TokenFile != "" || got.Endpoint != "" {
		t.Fatalf("new account did not select its own agent, exit %d", code)
	}
	p.require(t, 0, 1, 0)
}

func TestInstallClearedRouteHint(t *testing.T) {
	for _, tc := range []string{"unauthorized", "forbidden", "explicit"} {
		t.Run(tc, func(t *testing.T) {
			f, p := routeInstallFixture(t)
			cfg := f.cfg
			if err := local.SetRoute(cfg.Account, nil); err != nil {
				t.Fatal(err)
			}
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				if tc == "forbidden" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.WriteHeader(http.StatusUnauthorized)
			}))
			defer server.Close()
			cfg.Endpoint = server.URL
			saveInstallFixture(t, cfg)
			// Existing installs have the persistent operation lock files.
			release, err := acquireRuntimeIntegrationOperationLock(cfg.Runtime)
			if err != nil {
				t.Fatal(err)
			}
			release()
			args := []string{cfg.Runtime, "--user-hooks"}
			if tc == "explicit" {
				args = append(args, "--endpoint", server.URL)
			}
			defer assertHomeUnchanged(t, f.witselfHome)()
			_, stderr, code := capturePlanCLI(t, func() int { return installCmd(args) })
			p.require(t, 0, 0, 0)
			const hint = "If this address was a local route that was cleared, run the install again with --endpoint="
			if code != 1 || requests.Load() != 1 || strings.Contains(stderr, hint) != (tc == "unauthorized") {
				t.Errorf("wrong loopback recovery advice, exit %d, requests %d", code, requests.Load())
			}
		})
	}
}
