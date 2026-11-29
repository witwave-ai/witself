package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
)

var (
	vetFixtureOnce sync.Once
	vetFixtureErr  error
)

func copyProcessFixture(t *testing.T, root string) {
	t.Helper()
	if err := os.CopyFS(root, os.DirFS(filepath.Join("testdata", "fixture"))); err != nil {
		t.Fatal("copy store-runner fixture into its temporary module")
	}
	// Check the first copy before any fixture can run, including under -shuffle.
	vetFixtureOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), processLimit)
		defer cancel()
		cmd := exec.CommandContext(ctx, fixtureGo(), "vet", "./...")
		cmd.Dir = root
		cmd.Env = append(cmd.Environ(), "GOFLAGS=-mod=readonly", "GOPROXY=off", "GOTOOLCHAIN=local", "GOWORK=off")
		vetFixtureErr = cmd.Run()
	})
	if vetFixtureErr != nil {
		t.Fatal("copied fixture module packages must pass go vet")
	}
}

func TestExecFixturePackagesVet(t *testing.T) {
	copyProcessFixture(t, filepath.Join(t.TempDir(), "fixture"))
}
