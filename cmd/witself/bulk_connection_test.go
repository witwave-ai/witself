package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

func TestBulkClearEndpointOnlySelects(t *testing.T) {
	for _, group := range []string{"codex,cursor", "all"} {
		for _, destination := range []string{"directory", "route"} {
			t.Run(group+"/"+destination, func(t *testing.T) {
				bulkRouteCatalog(t)
				f, p := routeInstallFixture(t)
				cfg := f.cfg
				former := p.hosted
				if destination == "directory" {
					if err := local.SetRoute(cfg.Account, nil); err != nil {
						t.Fatal(err)
					}
					former = p.routed
					writeGuardAgent(t, cfg, p.hosted.credential)
				}
				cfg.Endpoint, cfg.TokenFile = former.url, filepath.Join(f.root, "independent")
				if err := os.WriteFile(cfg.TokenFile, []byte(former.credential), 0o600); err != nil {
					t.Fatal(err)
				}
				saveInstallFixture(t, cfg)

				args := []string{group, "--user-hooks", "--token-file=", "--endpoint", former.url}
				unchanged := assertHomeUnchanged(t, f.root)
				preview := bulkRouteResults(t, append(args, "--dry-run"), 0)
				unchanged()
				p.require(t, 0, 0, 0)
				if preview.Summary.Succeeded != 1 {
					t.Fatal("preview did not select exactly one installation")
				}
				report := bulkRouteResults(t, args, 0)
				if destination == "directory" {
					p.require(t, 1, 0, 1)
				} else {
					p.require(t, 0, 1, 0)
				}
				got, err := transcriptcapture.LoadConfig(cfg.Runtime)
				if report.Summary.Succeeded != 1 || err != nil || got.Endpoint != "" || got.TokenFile != "" || got.Account != cfg.Account {
					t.Fatal("selected pair did not return to its account")
				}
			})
		}
	}
}

func TestBulkPreviewAccountLookupDetail(t *testing.T) {
	for _, group := range []string{"codex,cursor", "all"} {
		t.Run(group, func(t *testing.T) {
			bulkRouteCatalog(t)
			f, p := routeInstallFixture(t)
			cfg := f.cfg
			cfg.Account = "missing"
			saveInstallFixture(t, cfg)
			unchanged := assertHomeUnchanged(t, f.root)
			report := bulkRouteResults(t, []string{group, "--dry-run", "--endpoint", p.routed.url}, 1)
			unchanged()
			p.require(t, 0, 0, 0)
			found := false
			for _, row := range report.Results {
				if row.Runtime == cfg.Runtime {
					found = row.Result == "would refuse" && strings.Contains(row.Detail, "no local account named \"missing\"") &&
						strings.Contains(row.Detail, "--endpoint") && strings.Contains(row.Detail, "--token-file")
				} else if strings.Contains(row.Detail, "missing") {
					t.Fatalf("account lookup error attributed to %s", row.Runtime)
				}
			}
			if !found {
				t.Fatal("preview lost the account lookup error or its recovery flags")
			}

			file := filepath.Join(f.root, "independent")
			if err := os.WriteFile(file, []byte(p.routed.credential), 0o600); err != nil {
				t.Fatal(err)
			}
			_, _, code := capturePlanCLI(t, func() int {
				return installCmd([]string{cfg.Runtime, "--user-hooks", "--endpoint", p.routed.url, "--token-file", file})
			})
			p.require(t, 0, 1, 0)
			if code != 0 {
				t.Fatalf("independent pair after lookup failure exited %d", code)
			}
		})
	}
}

func TestBulkNoMatchClearingAdvice(t *testing.T) {
	for _, group := range []string{"codex,cursor", "all"} {
		t.Run(group, func(t *testing.T) {
			bulkRouteCatalog(t)
			f, p := routeInstallFixture(t)
			cfg := f.cfg
			cfg.Endpoint, cfg.TokenFile = p.hosted.url, filepath.Join(f.root, "independent")
			if err := os.WriteFile(cfg.TokenFile, []byte(p.hosted.credential), 0o600); err != nil {
				t.Fatal(err)
			}
			saveInstallFixture(t, cfg)
			unchanged := assertHomeUnchanged(t, f.root)
			report := bulkRouteResults(t, []string{group, "--token-file=", "--endpoint", p.routed.url}, 1)
			unchanged()
			p.require(t, 0, 0, 0)
			var advice string
			for _, row := range report.Results {
				if row.Runtime == cfg.Runtime && row.Result == "skipped" {
					_, advice, _ = strings.Cut(row.Detail, "witself install "+cfg.Runtime+" ")
				}
			}
			if advice != "--token-file=" {
				t.Fatal("missing command to clear the skipped pair")
			}
			requireNamedReinstall(t, cfg, advice)
			p.require(t, 0, 1, 0)
		})
	}
}
