package main

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/dashboard"
	"github.com/witwave-ai/witself/internal/local"
)

func TestAccountConsolePublishedRoute(t *testing.T) {
	const selected = "selected"
	const role = "account_admin"
	ctx := context.Background()
	identity := consoleTestIdentity()
	wantManager := client.AccountConsoleIdentity{
		AccountID:  identity.AccountID,
		OperatorID: "op_route_verified",
		Role:       role,
	}

	type fixture struct {
		originA, originB      string
		requestsA, requestsB  *atomic.Int32
		directoryCalls, reads *int
		locate                accountLocator
		saved                 agentConnection
		managerA              *dashboard.AccountManager
	}

	checkSelection := func(t *testing.T, stage string, conn agentConnection, origin string) {
		t.Helper()
		if conn.AccountName != selected {
			t.Fatalf("%s: selection name", stage)
		}
		if conn.AccountID != identity.AccountID {
			t.Fatalf("%s: selection account", stage)
		}
		if conn.Endpoint != origin {
			t.Fatalf("%s: selection endpoint", stage)
		}
	}
	checkManager := func(t *testing.T, stage string, manager *dashboard.AccountManager, origin string) {
		t.Helper()
		if manager == nil {
			t.Fatalf("%s: manager presence", stage)
		}
		if manager.Endpoint != origin {
			t.Fatalf("%s: manager origin", stage)
		}
		if manager.Identity != wantManager {
			t.Fatalf("%s: manager identity", stage)
		}
	}
	checkCounts := func(t *testing.T, stage string, f fixture, directory, reads int, requestsA, requestsB int32) {
		t.Helper()
		if *f.directoryCalls != directory {
			t.Fatalf("%s: directory calls", stage)
		}
		if *f.reads != reads {
			t.Fatalf("%s: second reads", stage)
		}
		if f.requestsA.Load() != requestsA {
			t.Fatalf("%s: cell A requests", stage)
		}
		if f.requestsB.Load() != requestsB {
			t.Fatalf("%s: cell B requests", stage)
		}
	}
	connect := func(t *testing.T, stage, origin string, locate accountLocator) agentConnection {
		t.Helper()
		conn, err := connectAgentWithLocator(ctx, selected, identity.RealmName, identity.AgentName, "", "", locate)
		if err != nil {
			t.Fatalf("%s: named connection", stage)
		}
		checkSelection(t, stage, conn, origin)
		return conn
	}
	setup := func(t *testing.T) fixture {
		t.Helper()
		consoleTestHome(t)
		t.Setenv("WITSELF_ACCOUNT", "default")
		cellA, requestsA := accountConsoleRouteCell(t, "operator", identity.AccountID, role)
		cellB, requestsB := accountConsoleRouteCell(t, "operator", identity.AccountID, role)
		if !strings.HasPrefix(cellA.URL, "http://127.0.0.1:") ||
			!strings.HasPrefix(cellB.URL, "http://127.0.0.1:") || cellA.URL == cellB.URL {
			t.Fatal("expected two distinct IPv4 loopback fixtures")
		}
		accountConsoleRouteSave(t, selected, &local.Route{Kind: "local", Endpoint: cellA.URL}, accountFakeBearer)
		calls := new(int)
		f := fixture{
			originA:        cellA.URL,
			originB:        cellB.URL,
			requestsA:      requestsA,
			requestsB:      requestsB,
			directoryCalls: calls,
			reads:          accountConsoleRouteCountReads(t),
			locate:         accountConsoleRouteBlackhole(calls),
		}
		f.saved = connect(t, "initial A", f.originA, f.locate)
		f.managerA = resolveAccountConsoleManager(ctx, f.saved, identity, false, f.locate)
		checkManager(t, "initial A", f.managerA, f.originA)
		checkCounts(t, "initial A", f, 0, 1, 1, 0)
		return f
	}
	observeB := func(t *testing.T, stage, origin string) {
		t.Helper()
		name, account, err := local.ResolveAccount(selected)
		if err != nil || name != selected || account.ID != identity.AccountID {
			t.Fatalf("%s: named metadata", stage)
		}
		if account.Route == nil || account.Route.Kind != "local" || account.Route.Endpoint != origin {
			t.Fatalf("%s: local route to B", stage)
		}
	}

	t.Run("replace", func(t *testing.T) {
		f := setup(t)
		if err := local.SetRoute(selected, &local.Route{Kind: "local", Endpoint: f.originB}); err != nil {
			t.Fatal("replace publication failed")
		}
		observeB(t, "replace publication", f.originB)

		if resolveAccountConsoleManager(ctx, f.saved, identity, false, f.locate) != nil {
			t.Fatal("replace: old selection refusal")
		}
		checkCounts(t, "replace old selection", f, 0, 1, 1, 0)

		fresh := connect(t, "replace fresh B", f.originB, f.locate)
		manager := resolveAccountConsoleManager(ctx, fresh, identity, false, f.locate)
		checkManager(t, "replace fresh B", manager, f.originB)
		checkCounts(t, "replace fresh B", f, 0, 2, 1, 1)
		checkSelection(t, "replace saved A", f.saved, f.originA)
		checkManager(t, "replace saved A", f.managerA, f.originA)

		if resolveAccountConsoleManager(ctx, f.saved, identity, false, f.locate) != nil {
			t.Fatal("replace: repeated old selection refusal")
		}
		checkCounts(t, "replace repeated old selection", f, 0, 2, 1, 1)
	})

	t.Run("clear", func(t *testing.T) {
		f := setup(t)
		if err := local.SetRoute(selected, nil); err != nil {
			t.Fatal("clear publication failed")
		}
		name, account, err := local.ResolveAccount(selected)
		if err != nil || name != selected || account.ID != identity.AccountID {
			t.Fatal("clear publication: named metadata")
		}
		if account.Route != nil {
			t.Fatal("clear publication: route empty")
		}

		if resolveAccountConsoleManager(ctx, f.saved, identity, false, f.locate) != nil {
			t.Fatal("clear: old selection refusal")
		}
		checkCounts(t, "clear old selection", f, 1, 1, 1, 0)

		if err := local.SetRoute(selected, &local.Route{Kind: "local", Endpoint: f.originB}); err != nil {
			t.Fatal("republish B failed")
		}
		observeB(t, "republish B", f.originB)
		fresh := connect(t, "clear fresh B", f.originB, f.locate)
		manager := resolveAccountConsoleManager(ctx, fresh, identity, false, f.locate)
		checkManager(t, "clear fresh B", manager, f.originB)
		checkCounts(t, "clear fresh B", f, 1, 2, 1, 1)
		checkSelection(t, "clear saved A", f.saved, f.originA)
		checkManager(t, "clear saved A", f.managerA, f.originA)
	})
}
