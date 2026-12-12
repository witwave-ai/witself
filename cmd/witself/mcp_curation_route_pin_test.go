package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/witwave-ai/witself/internal/client"
	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/transcriptcapture"
)

const curationRouteChangedMessage = "the account's connection route changed after this client started and the client must be restarted before curating"

func TestMCPCurationRoutePin(t *testing.T) {
	t.Run("hosted_then_local", func(t *testing.T) {
		fixture := newCurationRouteFixture(t)
		backend := fixture.start(t)
		fixture.requirePreflight(t, backend, "hosted startup", 1, 0, 1)
		fixture.setRoute(t, 1)
		_, err := backend.GetMemoryCurationPreflight(t.Context())
		fixture.requireRefusal(t, err, "hosted-to-local change")

		session := mcpToolMatrixSession(t, backend, "", mcpServerOptions{Profile: mcpProfileFull}, mcpToolMatrixHooks{})
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "witself.memory.curation.preflight"})
		if err != nil || result == nil || !result.IsError || mcpAlignmentErrorText(result) != curationRouteChangedMessage {
			t.Error("hosted-to-local change: expected the restart message in the MCP tool error")
		}
		fixture.requireRequests(t, "refused MCP tool", 0, 0, 0)
	})

	t.Run("local_then_cleared", func(t *testing.T) {
		fixture := newCurationRouteFixture(t)
		fixture.setRoute(t, 1)
		backend := fixture.start(t)
		if err := local.SetRoute(fixture.cfg.Account, nil); err != nil {
			t.Fatal("could not clear the test route")
		}
		_, err := backend.GetMemoryCurationPreflight(t.Context())
		fixture.requireRefusal(t, err, "cleared local route")
	})

	t.Run("local_then_other", func(t *testing.T) {
		fixture := newCurationRouteFixture(t)
		fixture.setRoute(t, 0)
		backend := fixture.start(t)
		fixture.setRoute(t, 1)
		_, err := backend.GetMemoryCurationPreflight(t.Context())
		fixture.requireRefusal(t, err, "different local endpoint")
	})

	t.Run("same_values", func(t *testing.T) {
		t.Run("rewritten_local", func(t *testing.T) {
			fixture := newCurationRouteFixture(t)
			fixture.setRoute(t, 1)
			backend := fixture.start(t)
			fixture.setRoute(t, 1)
			fixture.requirePreflight(t, backend, "rewritten local route", 0, 1, 0)
		})
		t.Run("both_absent", func(t *testing.T) {
			fixture := newCurationRouteFixture(t)
			backend := fixture.start(t)
			fixture.requirePreflight(t, backend, "both routes absent", 1, 0, 1)
		})
	})

	t.Run("kind_differs", func(t *testing.T) {
		fixture := newCurationRouteFixture(t)
		fixture.setRoute(t, 1)
		backend := fixture.start(t)
		// The store only accepts the local kind, so construct the differing pin directly.
		backend.route = &local.Route{Kind: "different", Endpoint: fixture.endpoints[1]}
		_, err := backend.GetMemoryCurationPreflight(t.Context())
		fixture.requireRefusal(t, err, "different route kind")
	})

	t.Run("restart_adopts", func(t *testing.T) {
		fixture := newCurationRouteFixture(t)
		fixture.setRoute(t, 0)
		oldBackend := fixture.start(t)
		fixture.setRoute(t, 1)
		newBackend := fixture.start(t)
		fixture.requirePreflight(t, newBackend, "restarted backend", 0, 1, 0)
		_, err := oldBackend.GetMemoryCurationPreflight(t.Context())
		fixture.requireRefusal(t, err, "backend started before the change")
	})

	t.Run("no_pin", func(t *testing.T) {
		fixture := newCurationRouteFixture(t)
		fixture.cfg.Endpoint = fixture.endpoints[0]
		backend := fixture.start(t)
		if backend.routeSnapshot {
			t.Error("explicit endpoint: unexpected route snapshot")
		}
		fixture.setRoute(t, 1)
		fixture.requirePreflight(t, backend, "explicit endpoint", 1, 0, 0)
	})

	t.Run("account_unavailable", func(t *testing.T) {
		fixture := newCurationRouteFixture(t)
		fixture.setRoute(t, 0)
		backend := fixture.start(t)
		t.Setenv("WITSELF_HOME", t.TempDir())

		_, _, want := local.ResolveAccount(fixture.cfg.Account)
		if want == nil {
			t.Fatal("expected lookup to fail in the empty home")
		}
		_, err := backend.GetMemoryCurationPreflight(t.Context())
		if !reflect.DeepEqual(err, want) || errors.Is(err, errMCPCurationRouteChanged) {
			t.Error("account unavailable: expected the original lookup error")
		}
		fixture.requireRequests(t, "account unavailable", 0, 0, 0)
	})

	t.Run("file_only", func(t *testing.T) {
		fixture := newCurationRouteFixture(t)
		fixture.setRoute(t, 0)
		path, err := local.AgentTokenPath(fixture.cfg.Account, fixture.cfg.Realm, fixture.cfg.Agent)
		if err != nil {
			t.Fatal("could not resolve the fixture credential file")
		}
		fixture.cfg.TokenFile = path
		backend := fixture.start(t)
		if backend.routeSnapshot || backend.route != nil {
			t.Error("file only: unexpected route snapshot")
		}
		const want = "--token-file needs --endpoint (or use --account/--agent to resolve managed credentials)"
		_, err = backend.GetMemoryCurationPreflight(t.Context())
		if err == nil || err.Error() != want {
			t.Error("file only: expected the existing missing endpoint error")
		}
		fixture.requireRequests(t, "file only", 0, 0, 0)
	})

	t.Run("shared_connection", func(t *testing.T) {
		for _, row := range []struct {
			name      string
			directory int32
		}{
			{name: "local"},
			{name: "hosted", directory: 1},
		} {
			t.Run(row.name, func(t *testing.T) {
				fixture := newCurationRouteFixture(t)
				if row.directory == 0 {
					fixture.setRoute(t, 0)
				}
				backend := fixture.start(t)
				fixture.setRoute(t, 1)
				conn, err := backend.connectRoute(t.Context())
				if err != nil {
					t.Error("shared connection: expected a connection")
				} else if _, err := client.GetMemoryCurationPreflight(t.Context(), conn.Endpoint, conn.Token); err != nil {
					t.Error("shared connection: expected successful preflight")
				}
				fixture.requireRequests(t, "shared connection", 1, 0, row.directory)
			})
		}
	})

	t.Run("every_operation", func(t *testing.T) {
		fixture := newCurationRouteFixture(t)
		fixture.setRoute(t, 0)
		var backend witselfMCPCurationBackend = fixture.start(t)
		fixture.setRoute(t, 1)
		ctx := t.Context()
		operations := map[string]func() error{
			"GetMemoryCurationPreflight": func() error {
				return curationOperationError(backend.GetMemoryCurationPreflight(ctx))
			},
			"ListMemoryCurationRequests": func() error {
				return curationOperationError(backend.ListMemoryCurationRequests(ctx, client.MemoryCurationRequestListOptions{}))
			},
			"GetMemoryCurationRequest": func() error {
				return curationOperationError(backend.GetMemoryCurationRequest(ctx, ""))
			},
			"RequestMemoryCuration": func() error {
				return curationOperationError(backend.RequestMemoryCuration(ctx, client.RequestMemoryCurationInput{}))
			},
			"StartMemoryCuration": func() error {
				return curationOperationError(backend.StartMemoryCuration(ctx, client.StartMemoryCurationInput{}))
			},
			"GetMemoryCurationRun": func() error {
				return curationOperationError(backend.GetMemoryCurationRun(ctx, ""))
			},
			"GetMemoryCurationRunInputs": func() error {
				return curationOperationError(backend.GetMemoryCurationRunInputs(ctx, "", client.MemoryCurationRunInputOptions{}))
			},
			"GetMemoryCurationPlan": func() error {
				return curationOperationError(backend.GetMemoryCurationPlan(ctx, "", 1))
			},
			"RenewMemoryCuration": func() error {
				return curationOperationError(backend.RenewMemoryCuration(ctx, client.RenewMemoryCurationInput{}))
			},
			"PlanMemoryCuration": func() error {
				return curationOperationError(backend.PlanMemoryCuration(ctx, client.PlanMemoryCurationInput{}))
			},
			"ApplyMemoryCuration": func() error {
				return curationOperationError(backend.ApplyMemoryCuration(ctx, client.ApplyMemoryCurationInput{}))
			},
			"CancelMemoryCuration": func() error {
				return curationOperationError(backend.CancelMemoryCuration(ctx, client.FinishMemoryCurationInput{}))
			},
			"AbandonMemoryCuration": func() error {
				return curationOperationError(backend.AbandonMemoryCuration(ctx, client.FinishMemoryCurationInput{}))
			},
			"RollbackMemoryCuration": func() error {
				return curationOperationError(backend.RollbackMemoryCuration(ctx, client.RollbackMemoryCurationInput{}))
			},
			"GetMemoryCurationStatus": func() error {
				return curationOperationError(backend.GetMemoryCurationStatus(ctx, ""))
			},
		}
		interfaceType := reflect.TypeFor[witselfMCPCurationBackend]()
		if len(operations) != interfaceType.NumMethod() {
			t.Fatalf("curation operation count differs from interface, got %d, want %d", len(operations), interfaceType.NumMethod())
		}
		for method := range interfaceType.Methods() {
			operation, ok := operations[method.Name]
			if !ok {
				t.Fatalf("curation operation missing for %s", method.Name)
			}
			t.Run(method.Name, func(t *testing.T) {
				fixture.requireRefusal(t, operation(), method.Name)
			})
		}
	})

	t.Run("ordinary_tool_keeps_pin", func(t *testing.T) {
		fixture := newCurationRouteFixture(t)
		fixture.setRoute(t, 0)
		backend := fixture.start(t)
		fixture.setRoute(t, 1)
		if _, err := backend.connect(t.Context()); err != nil {
			t.Error("ordinary tool: expected successful identity check")
		}
		fixture.requireRequests(t, "ordinary tool retained the startup route", 1, 0, 0)
	})

	t.Run("one_choice", testMCPCurationSharedConnection)
	t.Run("connection_boundary", testMCPCurationConnectionBoundary)
}

func curationOperationError[T any](_ T, err error) error {
	return err
}

// The boundary check and the shared connection probes are separate. No committed
// test writes the route between the comparison and the connection in one call.
func testMCPCurationConnectionBoundary(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "mcp_memory_curation.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal("could not parse the curation source")
	}
	for _, decl := range file.Decls {
		method, ok := decl.(*ast.FuncDecl)
		if ok && method.Name.Name == "curationConnection" && method.Recv != nil {
			checkMCPCurationConnectionBody(t, method)
			return
		}
	}
	t.Fatal("curation connection method is missing")
}

func checkMCPCurationConnectionBody(t *testing.T, method *ast.FuncDecl) {
	fields := method.Recv.List
	if method.Body == nil || len(fields) != 1 || len(fields[0].Names) != 1 || fields[0].Names[0].Name != "b" {
		t.Fatal("curation connection: expected a named receiver matching the statement contract")
	}
	receiver := fields[0].Names[0].Name
	checkMCPCurationReceiverWrites(t, method.Body, receiver)

	statements := method.Body.List
	comparison, preflight := -1, -1
	for i, stmt := range statements {
		switch stmt := stmt.(type) {
		case *ast.IfStmt:
			if curationSelector(stmt.Cond, receiver, "routeSnapshot") {
				if comparison != -1 || !curationComparisonEndsGuard(stmt) {
					t.Fatal("curation connection: route comparison must end the snapshot guard")
				}
				comparison = i
			}
		case *ast.AssignStmt:
			if len(stmt.Rhs) == 1 {
				if call, ok := stmt.Rhs[0].(*ast.CallExpr); ok && curationSelector(call.Fun, "client", "GetMemoryCurationPreflight") {
					if preflight != -1 {
						t.Fatal("curation connection: expected one preflight statement")
					}
					preflight = i
				}
			}
		}
	}
	if comparison == -1 || preflight <= comparison {
		t.Fatal("curation connection: expected snapshot comparison before preflight")
	}

	var printed bytes.Buffer
	// An empty file set erases original layout. Comments were omitted at parse time.
	positions := token.NewFileSet()
	for _, stmt := range statements[comparison+1 : preflight] {
		if err := printer.Fprint(&printed, positions, stmt); err != nil {
			t.Fatal("could not print a curation connection statement")
		}
		printed.WriteByte('\n')
	}
	const want = `conn, err := b.connectRoute(ctx)
if err != nil {
	return agentConnection{}, client.MemoryCurationPreflight{}, err
}
`
	if printed.String() != want {
		t.Error("curation connection: expected only the receiver connection and its immediate error guard before preflight")
	}
}

func curationComparisonEndsGuard(snapshot *ast.IfStmt) bool {
	last := len(snapshot.Body.List) - 1
	if last < 0 || snapshot.Else != nil {
		return false
	}
	comparison, ok := snapshot.Body.List[last].(*ast.IfStmt)
	if !ok || comparison.Else != nil || len(comparison.Body.List) != 1 {
		return false
	}
	result, ok := comparison.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(result.Results) != 3 {
		return false
	}
	refusal, ok := result.Results[2].(*ast.Ident)
	return ok && refusal.Name == "errMCPCurationRouteChanged"
}

func curationSelector(expr ast.Expr, base, field string) bool {
	selector, ok := expr.(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != field {
		return false
	}
	ident, ok := selector.X.(*ast.Ident)
	return ok && ident.Name == base
}

func checkMCPCurationReceiverWrites(t *testing.T, body *ast.BlockStmt, receiver string) {
	for node := range ast.Preorder(body) {
		var targets []ast.Expr
		switch node := node.(type) {
		case *ast.AssignStmt:
			targets = node.Lhs
		case *ast.IncDecStmt:
			targets = []ast.Expr{node.X}
		case *ast.RangeStmt:
			targets = []ast.Expr{node.Key, node.Value}
		case *ast.UnaryExpr:
			if node.Op == token.AND && curationReceiverTarget(node.X, receiver) {
				t.Error("curation connection: the receiver or its fields must not be addressed")
			}
		}
		for _, target := range targets {
			if curationReceiverTarget(target, receiver) {
				t.Error("curation connection: the receiver or its fields must not be assigned")
			}
		}
	}
}

func curationReceiverTarget(expr ast.Expr, receiver string) bool {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return expr.Name == receiver
	case *ast.SelectorExpr:
		return curationReceiverTarget(expr.X, receiver)
	case *ast.IndexExpr:
		return curationReceiverTarget(expr.X, receiver)
	case *ast.StarExpr:
		return curationReceiverTarget(expr.X, receiver)
	default:
		return false
	}
}

func testMCPCurationSharedConnection(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal("could not list the package directory")
	}
	files := token.NewFileSet()
	calls := map[string]int{"connectAgent": 0, "connectAgentWithRouteSnapshot": 0}
	for _, entry := range entries {
		path := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("could not parse %s", path)
		}
		// An MCP file is read whole; any other file only in the backend's methods.
		var shared *ast.BlockStmt
		var scopes []ast.Node
		whole := strings.HasPrefix(path, "mcp")
		if whole {
			scopes = []ast.Node{file}
		}
		for _, declaration := range file.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Body == nil {
				continue
			}
			receiver := fn.Recv.List[0].Type
			if star, ok := receiver.(*ast.StarExpr); ok {
				receiver = star.X
			}
			if name, ok := receiver.(*ast.Ident); !ok || name.Name != "configuredMCPBackend" {
				continue
			}
			if fn.Name.Name == "connectRoute" {
				shared = fn.Body
			}
			if !whole {
				scopes = append(scopes, fn.Body)
			}
		}
		for _, scope := range scopes {
			ast.Inspect(scope, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				name, ok := call.Fun.(*ast.Ident)
				if !ok {
					return true
				}
				if _, watched := calls[name.Name]; watched {
					calls[name.Name]++
					if shared == nil || call.Pos() < shared.Pos() || call.End() > shared.End() {
						t.Errorf("connection choice outside shared method at %s", files.PositionFor(call.Pos(), false))
					}
				}
				return true
			})
		}
	}
	for name, count := range calls {
		if count != 1 {
			t.Errorf("expected exactly one %s call, got %d", name, count)
		}
	}
}

type curationRouteFixture struct {
	cfg       transcriptcapture.Config
	endpoints [2]string
	requests  [2]atomic.Int32
	lookups   atomic.Int32
}

func newCurationRouteFixture(t *testing.T) *curationRouteFixture {
	t.Helper()
	fixture := &curationRouteFixture{cfg: offlineReadMCPConfig(t)}
	cfg := fixture.cfg
	for i := range fixture.endpoints {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal("could not bind an IPv4 loopback test server")
		}
		server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fixture.requests[i].Add(1)
			var response any
			switch r.URL.Path {
			case "/v1/memory-curation-preflight":
				response = client.MemoryCurationPreflight{
					Principal: client.MemoryCurationPreflightPrincipal{
						AccountID: cfg.AccountID, RealmID: cfg.RealmID,
						AgentID: cfg.AgentID, AgentName: cfg.AgentName,
					},
					Credential: client.MemoryCurationPreflightCredential{AccessProfile: mcpProfileFull},
				}
			case "/v1/self":
				response = client.SelfDigest{Identity: client.SelfIdentity{
					AccountID: cfg.AccountID, RealmID: cfg.RealmID, RealmName: cfg.Realm,
					AgentID: cfg.AgentID, AgentName: cfg.AgentName,
				}}
			default:
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(response); err != nil {
				t.Error("could not write test response")
			}
		})}}
		server.Start()
		t.Cleanup(server.Close)
		fixture.endpoints[i] = server.URL
	}

	connectionRouteTestLocator(t, func(context.Context, string, string) (string, string, error) {
		fixture.lookups.Add(1)
		return "", fixture.endpoints[0], nil
	})
	previous := http.DefaultTransport
	guard := &offlineReadMCPTransport{
		allowed:   map[string]bool{fixture.endpoints[0]: true, fixture.endpoints[1]: true},
		transport: &http.Transport{},
	}
	http.DefaultTransport = guard
	t.Cleanup(func() {
		http.DefaultTransport = previous
		guard.transport.CloseIdleConnections()
		if guard.denied.Load() != 0 {
			t.Error("a request to an origin outside the test servers was attempted")
		}
	})
	return fixture
}

func (f *curationRouteFixture) start(t *testing.T) configuredMCPBackend {
	t.Helper()
	backend, err := newConfiguredMCPBackend(f.cfg, mcpProfileFull)
	if err != nil {
		t.Fatal("could not start the configured MCP backend")
	}
	return backend
}

func (f *curationRouteFixture) setRoute(t *testing.T, server int) {
	t.Helper()
	if err := local.SetRoute(f.cfg.Account, &local.Route{Kind: "local", Endpoint: f.endpoints[server]}); err != nil {
		t.Fatal("could not set the test route")
	}
}

func (f *curationRouteFixture) requirePreflight(t *testing.T, backend configuredMCPBackend, label string, first, second, directory int32) {
	t.Helper()
	if _, err := backend.GetMemoryCurationPreflight(t.Context()); err != nil {
		t.Errorf("%s: expected successful preflight", label)
	}
	f.requireRequests(t, label, first, second, directory)
}

func (f *curationRouteFixture) requireRefusal(t *testing.T, err error, label string) {
	t.Helper()
	if !errors.Is(err, errMCPCurationRouteChanged) || err.Error() != curationRouteChangedMessage {
		t.Errorf("%s: expected typed route refusal", label)
	}
	f.requireRequests(t, label, 0, 0, 0)
}

func (f *curationRouteFixture) requireRequests(t *testing.T, label string, first, second, directory int32) {
	t.Helper()
	got := [3]int32{f.requests[0].Swap(0), f.requests[1].Swap(0), f.lookups.Swap(0)}
	if want := [3]int32{first, second, directory}; got != want {
		t.Errorf("%s: unexpected server and directory request counts, got %v, want %v", label, got, want)
	}
}
