//go:build !windows

package main

import (
	"errors"
	"os"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/witwave-ai/witself/internal/local"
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
	set := make(chan error, 1)
	go func() {
		pipe, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			set <- err
			return
		}
		err = local.SetRoute(connectionRouteAccount, &local.Route{Kind: "local", Endpoint: "http://127.0.0.1:1"})
		_, writeErr := pipe.WriteString("synthetic-local-server-token\n")
		set <- errors.Join(err, writeErr, pipe.Close())
	}()
	_, _, token, err := resolveHostedOperator(connectionRouteAccount)
	if setErr := <-set; setErr != nil {
		t.Fatal(setErr)
	}
	if !errors.Is(err, errLocalRoute) || token != "" {
		t.Fatal("a token read after the route was set was returned for the hosted service")
	}
}
