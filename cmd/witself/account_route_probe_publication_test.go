package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"os"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/local"
)

func TestAccountRouteProbePublication(t *testing.T) {
	const (
		account  = "local-test"
		watchdog = 10 * time.Second
	)
	for _, tc := range []struct {
		name       string
		response   string
		wantStderr string
	}{
		{"refusal", `{"schema_version":"other"}`, "witself: local connection route version probe requires witself.v0\n"},
		{"deadline", "", "witself: local connection route version probe failed\n"},
		{"success", `{"schema_version":"witself.v0"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configPath, _ := routeCLIConfig(t)
			var requestsA, requestsB atomic.Int32
			routeA, serverA := startAccountRouteProbeServer(t, func(w http.ResponseWriter, _ *http.Request) {
				requestsA.Add(1)
				w.WriteHeader(http.StatusBadRequest)
			})
			if err := local.SetRoute(account, &routeA); err != nil {
				t.Fatal("could not seed the previous connection route")
			}
			baseline, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal("could not read the seeded config")
			}
			oldName, oldAccount, err := local.ResolveAccount(account)
			if err != nil || oldName != account || oldAccount.ID != "acc_synthetic" || oldAccount.Email != "private@example.invalid" {
				t.Fatal("seeded config did not resolve the expected synthetic identity")
			}
			if oldAccount.Route == nil || *oldAccount.Route != routeA {
				t.Fatal("seeded config did not resolve the previous route")
			}

			type observation struct {
				unchangedConfig  bool
				unchangedAccount bool
				validRequest     bool
			}
			observed := make(chan observation, 1)
			canceled := make(chan bool, 1)
			routeB, serverB := startAccountRouteProbeServer(t, func(w http.ResponseWriter, r *http.Request) {
				if requestsB.Add(1) != 1 {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				// The handler reads from disk before it lets the probe proceed.
				during, readErr := os.ReadFile(configPath)
				name, resolved, resolveErr := local.ResolveAccount(account)
				observed <- observation{
					unchangedConfig:  readErr == nil && bytes.Equal(during, baseline),
					unchangedAccount: resolveErr == nil && name == oldName && reflect.DeepEqual(resolved, oldAccount),
					validRequest:     r.Method == http.MethodGet && r.RequestURI == "/v1/version" && len(r.Header.Values("Authorization")) == 0,
				}

				if tc.response != "" {
					_, _ = w.Write([]byte(tc.response))
					return
				}
				select {
				case <-r.Context().Done():
					canceled <- true
				case <-time.After(watchdog):
					canceled <- false
				}
			})
			stdout, stderr, code := capturePlanCLI(t, func() int {
				return accountCmd([]string{"route", "set", "--local-endpoint", routeB.Endpoint, account})
			})

			var mid observation
			select {
			case mid = <-observed:
			case <-time.After(watchdog):
				t.Fatal("during-probe disk observation did not arrive")
			}
			if !mid.unchangedConfig || !mid.unchangedAccount {
				t.Fatal("during probe, the config and resolved account must still reflect route A")
			}
			if routeA == routeB || !mid.validRequest {
				t.Fatal("probe fixtures or version request did not match the expected contract")
			}
			if tc.response == "" {
				select {
				case ok := <-canceled:
					if !ok {
						t.Fatal("probe watchdog fired before request context cancellation")
					}
				case <-time.After(watchdog):
					t.Fatal("probe handler did not report request context cancellation")
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), watchdog)
			defer cancel()
			for _, server := range []*http.Server{serverA, serverB} {
				if err := server.Shutdown(ctx); err != nil {
					t.Fatal("probe fixture did not shut down")
				}
			}
			if requestsA.Load() != 0 || requestsB.Load() != 1 {
				t.Fatal("expected one request to the candidate route and none to the previous route")
			}

			after, readErr := os.ReadFile(configPath)
			name, resolved, resolveErr := local.ResolveAccount(account)
			if tc.wantStderr != "" {
				if code != 1 || stdout != "" || stderr != tc.wantStderr {
					t.Fatal("route set did not return the expected probe failure")
				}
				if readErr != nil || !bytes.Equal(after, baseline) || resolveErr != nil || name != oldName || !reflect.DeepEqual(resolved, oldAccount) {
					t.Fatal("failed probe must preserve the config and resolved route A")
				}
				return
			}
			if code != 0 || stdout != "connection route set\n" || stderr != routeRestartNote {
				t.Fatal("route set did not return the expected success")
			}
			wantAccount := oldAccount
			wantAccount.Route = &routeB
			if readErr != nil || bytes.Equal(after, baseline) || resolveErr != nil || name != oldName || !reflect.DeepEqual(resolved, wantAccount) {
				t.Fatal("successful probe did not persist and resolve route B")
			}
		})
	}
}

func startAccountRouteProbeServer(t *testing.T, handler http.HandlerFunc) (local.Route, *http.Server) {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("could not start an IPv4 loopback probe fixture")
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	t.Cleanup(func() {
		_ = server.Close()
		_ = listener.Close()
	})
	go func() { _ = server.Serve(listener) }()
	return local.Route{Kind: "local", Endpoint: "http://" + listener.Addr().String()}, server
}
