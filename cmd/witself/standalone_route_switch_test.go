package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/memoryhydration"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

func TestStandaloneRouteSwitch(t *testing.T) {
	t.Run("mcp-snapshot", func(t *testing.T) {
		cfg := setupRouteRuntime(t)
		serverA := newRouteRuntimeServer(t)
		serverB := newRouteRuntimeServer(t)
		directoryCalls := blackholeRouteDirectory(t)
		if err := transcriptcapture.SaveConfig(cfg); err != nil {
			t.Fatal("save fixture config failed")
		}
		event := transcriptcapture.Event{Runtime: cfg.Runtime, HookEvent: memoryhydration.EventSessionStart}

		checkCounts := func(stage string, want [5]int32) {
			t.Helper()
			got := [5]int32{
				serverA.selfCalls.Load(), serverA.transcriptCalls.Load(),
				serverB.selfCalls.Load(), serverB.transcriptCalls.Load(),
				directoryCalls.Load(),
			}
			if got != want {
				t.Fatalf("%s: counts (A self, A transcript, B self, B transcript, directory) = %v, want %v", stage, got, want)
			}
		}

		if err := local.SetRoute(cfg.Account, &local.Route{Kind: "local", Endpoint: serverA.URL}); err != nil {
			t.Fatal("publish route A failed")
		}
		clientA := startRouteMCP(t, cfg)
		checkCounts("A start", [5]int32{0, 0, 0, 0, 0})

		firstOutput, err := automaticHydrationHook(context.Background(), event)
		if err != nil || !json.Valid(firstOutput) || !strings.Contains(string(firstOutput), "WITSELF_AUTOMATIC_CONTEXT_V1") {
			t.Fatal("first hook: expected valid hydration output")
		}
		checkCounts("first hook", [5]int32{1, 0, 0, 0, 0})

		callRouteMCP(t, clientA, "witself.transcript.list", false)
		checkCounts("A before switch", [5]int32{2, 1, 0, 0, 0})

		if err := local.SetRoute(cfg.Account, &local.Route{Kind: "local", Endpoint: serverB.URL}); err != nil {
			t.Fatal("publish route B failed")
		}
		clientB := startRouteMCP(t, cfg)
		checkCounts("B start", [5]int32{2, 1, 0, 0, 0})

		secondOutput, err := automaticHydrationHook(context.Background(), event)
		if err != nil || !json.Valid(secondOutput) || !strings.Contains(string(secondOutput), "WITSELF_AUTOMATIC_CONTEXT_V1") {
			t.Fatal("second hook: expected valid hydration output")
		}
		checkCounts("second hook", [5]int32{2, 1, 1, 0, 0})

		callRouteMCP(t, clientA, "witself.transcript.list", false)
		checkCounts("old A after both live", [5]int32{3, 2, 1, 0, 0})

		callRouteMCP(t, clientB, "witself.transcript.list", false)
		checkCounts("new B", [5]int32{3, 2, 2, 1, 0})

		if err := local.SetRoute(cfg.Account, nil); err != nil {
			t.Fatal("clear route failed")
		}
		clearedOutput, err := automaticHydrationHook(context.Background(), event)
		if err == nil || len(clearedOutput) != 0 {
			t.Fatal("cleared hook: expected an error and empty output")
		}
		checkCounts("cleared hook", [5]int32{3, 2, 2, 1, 1})

		callRouteMCP(t, clientB, "witself.transcript.list", false)
		checkCounts("B after clear", [5]int32{3, 2, 3, 2, 1})

		callRouteMCP(t, clientA, "witself.transcript.list", false)
		checkCounts("A after clear", [5]int32{4, 3, 3, 2, 1})
	})
}
