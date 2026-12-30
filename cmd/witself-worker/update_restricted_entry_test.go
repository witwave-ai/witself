package main

import (
	"bytes"
	"context"
	"errors"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/probe"
)

const workerOrderEnv = "WITSELF_LOCALCELL_UPDATE_ORDER"
const workerOrderWord = "--localcell-update-probe"
const workerMigrationChild = "WITSELF_TEST_WORKER_MIGRATION_ORDER"

func TestWorkerRefusesMigrationOrder(t *testing.T) {
	if os.Getenv(workerMigrationChild) == "1" {
		status := runWorkerEntry(readWorkerProgramOrder([]string{workerOrderWord}), func() int { return 27 })
		if status != 1 || os.Getenv(workerOrderEnv) != "" {
			os.Exit(2)
		}
		endpoint := os.NewFile(3, "fixture endpoint")
		if _, err := endpoint.Write([]byte("untouched")); err != nil || endpoint.Close() != nil {
			os.Exit(3)
		}
		os.Exit(0)
	}
	if runtime.GOOS != "linux" {
		t.Skip("requires the Linux inherited descriptor reader")
	}
	binding := workerProbeBinding()
	binding.Process.Role, binding.Candidate.Role = probe.MigratorRole, "witself_sync_migrator"
	grant := probe.Grant{Binding: binding, Expires: time.Now().Add(time.Minute)}
	schemas := update.Schemas{Core: 51, Sync: 1}
	_, childEnv, _, err := probe.BuildMigrationOrder(grant, grant.Expires.Add(time.Minute), probe.ProgramConnection{
		Directory: "/private-fixture", Device: 1, Inode: 1, Socket: ".s.PGSQL.5432", Password: []byte("fixture"),
		PostmasterPID: 1, PostmasterCreation: "fixture-start", PostmasterStart: 1,
	}, update.MigrationRange{From: schemas, To: schemas, Approval: update.MigrationNone}, []string{
		workerMigrationChild + "=1", "WITSELF_HOME=" + t.TempDir(),
	})
	if err != nil {
		t.Fatal("could not build the valid migration order")
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal("could not create the inherited descriptor fixture")
	}
	defer func() { _ = reader.Close(); _ = writer.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWorkerRefusesMigrationOrder$")
	child.Env, child.ExtraFiles = childEnv, []*os.File{writer}
	if err := child.Run(); err != nil {
		t.Fatal("worker did not refuse before touching the inherited descriptor")
	}
	_ = writer.Close()
	wire, err := io.ReadAll(reader)
	if err != nil || strings.TrimSpace(string(wire)) != "untouched" {
		t.Fatal("worker touched the inherited descriptor")
	}
}

func TestUpdateRestrictedWorkerEntrySource(t *testing.T) {
	files := token.NewFileSet()
	source, err := parser.ParseFile(files, "main.go", nil, 0)
	if err != nil {
		t.Fatal("could not parse the worker entry declaration")
	}
	var mainDecl *ast.FuncDecl
	for _, declaration := range source.Decls {
		if fn, ok := declaration.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "main" {
			mainDecl = fn
			break
		}
	}
	const want = `func main() {
	os.Exit(runWorkerEntry(readWorkerProgramOrder(os.Args[1:]), func() int {
		return run(os.Args[1:])
	}))
}`
	var actual bytes.Buffer
	if mainDecl == nil || format.Node(&actual, files, mainDecl) != nil || actual.String() != want {
		t.Fatal("worker main must immediately select the program order and pass unchanged ordinary arguments lazily")
	}
}

func TestUpdateRestrictedWorkerOrderRefusal(t *testing.T) {
	ordinary := localWorkerValues(t)
	ordinary["WITSELF_HOME"] = t.TempDir()
	ordinary["WITSELF_LOCAL_SYNC_SCHEMA"] = "1"
	ordinary["WITSELF_LOCAL_MANAGED_PRINCIPALS"] = "1"
	ordinary["WITSELF_LOCAL_SHUTDOWN_DESCRIPTOR"] = filepath.Join(ordinary["WITSELF_LOCAL_SPOOL_DIR"], "worker.json")
	if cfg, _, err := workerConfigFromEnv(mapLookup(ordinary), nil); err != nil || !cfg.ManagedPrincipals {
		t.Fatal("ordinary worker fixture did not provide valid local startup configuration")
	}
	for name, value := range ordinary {
		t.Setenv(name, value)
	}
	t.Setenv(workerOrderEnv, "foreign order")
	status := runWorkerEntry(readWorkerProgramOrder([]string{workerOrderWord}), func() int {
		t.Fatal("restricted worker refusal reached ordinary startup")
		return 27
	})
	if status != 1 {
		t.Fatalf("restricted worker refusal status=%d, want 1", status)
	}
	if _, present := os.LookupEnv(workerOrderEnv); present {
		t.Fatal("restricted worker selection left the order in the environment")
	}
}

func TestUpdateRestrictedWorkerEntry(t *testing.T) {
	t.Setenv("WITSELF_RUNTIME", "local")
	t.Setenv("WITSELF_DATABASE_URL", "postgresql://probe-fixture@127.0.0.1:1/ordinary")
	t.Setenv("WITSELF_HOME", t.TempDir())
	savedArgs := os.Args
	t.Cleanup(func() { os.Args = savedArgs })

	for _, row := range []struct {
		name string
		args []string
	}{
		{"serve", []string{"witself-worker", "serve"}},
		{"receipt_replay", []string{"witself-worker", "agent-email", "receipt-replay"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			os.Args = row.args
			binding := workerProbeBinding()
			var suppliers, takes, acquisitions int
			request := &probe.Request{
				Deadline:     time.Now().Add(time.Minute),
				HoldDeadline: time.Now().Add(2 * time.Minute),
				Binding:      binding,
				Process:      binding.Process,
				Channel: probe.Channel{
					TakeGrant: func(context.Context) (probe.Grant, error) {
						takes++
						return probe.Grant{Binding: binding, Expires: time.Now().Add(time.Minute)}, nil
					},
					CheckCurrent: func(context.Context, probe.Binding) bool {
						t.Fatal("failed worker probe checked attempt currency")
						return false
					},
					SendAnswer: func(context.Context, probe.Answer) error {
						t.Fatal("failed worker probe attempted to send proof")
						return nil
					},
					NextRequest: func(context.Context) (probe.HoldRequest, error) {
						t.Fatal("failed worker probe entered the hold")
						return probe.HoldRequest{}, nil
					},
					SendSample: func(context.Context, probe.Sample) error {
						t.Fatal("failed worker probe attempted to send a sample")
						return nil
					},
				},
			}
			ordinary := func() int {
				t.Fatal("private worker request reached ordinary startup")
				return 27
			}
			selectRequest := func() *probe.Request { suppliers++; return request }
			if status := runWorkerEntry(selectRequest, ordinary); status != 1 || suppliers != 1 || takes != 0 {
				t.Fatalf("incomplete worker request: status=%d suppliers=%d takes=%d, want 1, 1, 0", status, suppliers, takes)
			}
			request.Acquire = func(context.Context) (probe.Session, error) {
				acquisitions++
				return probe.Session{}, errors.New("fixture acquisition failure")
			}
			if status := runWorkerEntry(selectRequest, ordinary); status != 1 || suppliers != 2 || takes != 1 || acquisitions != 1 {
				t.Fatalf("complete worker request: status=%d suppliers=%d takes=%d acquisitions=%d, want 1, 2, 1, 1", status, suppliers, takes, acquisitions)
			}
			binding.Process.Role = probe.ServerRole
			request.Binding, request.Process = binding, binding.Process
			if status := runWorkerEntry(selectRequest, ordinary); status != 1 || suppliers != 3 || takes != 1 || acquisitions != 1 {
				t.Fatalf("server grant at worker entry: status=%d suppliers=%d takes=%d acquisitions=%d, want 1, 3, 1, 1", status, suppliers, takes, acquisitions)
			}
		})
	}
}

func workerProbeBinding() probe.Binding {
	process := probe.Process{Role: probe.WorkerRole, Image: "fixture-image", Instance: "fixture-process"}
	return probe.Binding{
		Installation: "fixture-installation", Operation: "fixture-operation", Attempt: "attempt_abcdefghijklmnop",
		Challenge: "fixture-challenge", Generation: 2, Process: process,
		Candidate: probe.Candidate{
			Identity: "fixture-candidate", Database: "probe_fixture", Role: "probe_fixture",
			DefaultAccount: "fixture-account", Marker: "update-ABCDEFGHIJKLMNOPQRSTUVWXYZ",
		},
	}
}
