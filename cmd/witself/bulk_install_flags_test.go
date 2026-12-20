package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

func TestBulkInstallFlagRefusals(t *testing.T) {
	bulkRouteCatalog(t)
	f, p := routeInstallFixture(t)
	if err := transcriptcapture.SaveConfig(f.cfg); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{
			"routing", []string{"codex,claude-code,antigravity", "--routing-only", "--agent", f.cfg.Agent},
			[]string{"--routing-only conflicts with --agent", "--routing-only conflicts with --agent", "--routing-only is not supported for antigravity"},
		},
		{
			"capture", []string{"codex,openclaw", "--capture", "invalid"},
			[]string{"capture mode must be", "--capture is not supported for openclaw"},
		},
		{
			"user hooks", []string{"antigravity,openclaw", "--user-hooks=false"},
			[]string{"--user-hooks is not supported for antigravity", "--user-hooks is not supported for openclaw"},
		},
		{
			"managed hooks", []string{"cursor,openclaw", "--managed-hooks"},
			[]string{"use user-scoped hooks", "--managed-hooks is not supported for openclaw"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unchanged := assertHomeUnchanged(t, f.root)
			preview := bulkRouteResults(t, append(tc.args, "--dry-run"), 2)
			unchanged()
			p.require(t, 0, 0, 0)
			apply := bulkRouteResults(t, tc.args, 2)
			unchanged()
			p.require(t, 0, 0, 0)
			if !preview.DryRun || apply.DryRun || len(preview.Results) != len(tc.want) || len(apply.Results) != len(tc.want) ||
				preview.Summary.Failed != len(tc.want) || preview.Summary != apply.Summary {
				t.Fatal("preview and apply must both refuse every target")
			}
			for i, name := range strings.Split(tc.args[0], ",") {
				before, after := preview.Results[i], apply.Results[i]
				if before.Runtime != name || after.Runtime != name || before.Result != "would refuse" || after.Result != "failed" ||
					!strings.Contains(before.Detail, tc.want[i]) || before.Detail != after.Detail {
					t.Errorf("%s missing matching refusal with reason %q", name, tc.want[i])
				}
			}
		})
	}

	// Remove the conflicting selector and refresh only the supported runtimes.
	// Bulk output options do not conflict with --routing-only.
	args := []string{"codex,claude-code", "--routing-only"}
	unchanged := assertHomeUnchanged(t, f.root)
	preview := bulkRouteResults(t, append(args, "--dry-run"), 0)
	unchanged()
	p.require(t, 0, 0, 0)
	apply := bulkRouteResults(t, args, 0)
	p.require(t, 0, 0, 0)
	if preview.Summary.Succeeded != 2 || apply.Summary.Succeeded != 2 {
		t.Fatal("routing-only refresh failed after removing the conflicting option")
	}
}

func TestBulkInstallHookFlagsPerRuntime(t *testing.T) {
	bulkRouteCatalog(t)
	f, p := routeInstallFixture(t)
	probeRuntimeForIntegrationCatalog = func(runtime string) integrationDetection {
		switch runtime {
		case transcriptcapture.RuntimeCodex, transcriptcapture.RuntimeCursor, transcriptcapture.RuntimeOpenClaw:
			return integrationDetection{State: integrationDetectionAvailable}
		}
		return integrationDetection{State: integrationDetectionNotFound}
	}
	for _, tc := range []struct {
		target string
		code   int
		want   [][]string
	}{
		{"codex,cursor,openclaw", 2, [][]string{{"codex", "--managed-hooks=true"}}},
		{"all", 0, [][]string{{"codex", "--managed-hooks"}, {"cursor", "--managed-hooks=false"}, {"openclaw"}}},
	} {
		calls := 0
		installOneIntegration = func(args []string) int {
			if calls >= len(tc.want) || !slices.Equal(args, tc.want[calls]) {
				t.Fatal("installer received unexpected runtime or hook flags")
			}
			calls++
			return 0
		}
		args := []string{tc.target, "--managed-hooks"}
		unchanged := assertHomeUnchanged(t, f.root)
		preview := bulkRouteResults(t, append(args, "--dry-run"), tc.code)
		unchanged()
		p.require(t, 0, 0, 0)
		if calls != 0 || preview.Summary.Succeeded != len(tc.want) {
			t.Fatal("preview did not respect per-runtime hook support")
		}
		apply := bulkRouteResults(t, args, tc.code)
		unchanged()
		p.require(t, 0, 0, 0)
		if calls != len(tc.want) || preview.Summary != apply.Summary {
			t.Fatal("apply did not forward the planned hook options")
		}
	}
}
