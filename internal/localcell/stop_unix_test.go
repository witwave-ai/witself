//go:build linux || darwin

package localcell

import (
	"context"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestUnixPostgresStopCompletion(t *testing.T) {
	for _, name := range []string{"exit", "timeout", "unknown"} {
		t.Run(name, func(t *testing.T) {
			c, _ := unitCell(t)
			c.cfg.Binaries.PostgresDir = c.cfg.Root
			// pg_ctl can report success while the postmaster is still exiting.
			if err := os.WriteFile(c.path("pg_ctl"), []byte("#!/bin/sh\n: > stopped\n"), 0700); err != nil {
				t.Fatal(err)
			}
			child := exec.CommandContext(t.Context(), "/bin/sh", "-c", "read held")
			child.Env = []string{}
			release, err := child.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = release.Close(); _ = child.Wait() }()
			state := ProcessState{PID: child.Process.Pid, Alive: true, Matches: true}
			if name == "unknown" {
				state = ProcessState{}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- c.stopPostgres(ctx, state) }()
			for {
				if _, err := os.Stat(c.path("stopped")); err == nil {
					break
				}
				if ctx.Err() != nil {
					t.Fatal("pg_ctl did not run")
				}
				time.Sleep(time.Millisecond)
			}
			if name == "exit" {
				select {
				case <-done:
					t.Fatal("stop returned while postmaster held open")
				case <-time.After(100 * time.Millisecond):
				}
				_ = release.Close()
			}
			err = <-done
			if name == "timeout" {
				if ctx.Err() != nil {
					t.Fatal("stop exceeded the cell deadline")
				}
				if err == nil || err.Error() != "PostgreSQL did not exit after stop" {
					t.Fatalf("missing postmaster exit timeout: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUnixPostgresStopReusedPID(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := waitPostgresExit(ctx, os.Getpid(), "previous identity"); err != nil {
		t.Fatal("waited for a different process")
	}
}

func TestUnixPostgresStopCommandFailure(t *testing.T) {
	c, _ := unitCell(t)
	c.cfg.Binaries.PostgresDir = t.TempDir() // No pg_ctl.
	state := ProcessState{PID: os.Getpid(), Alive: true, Matches: true}
	if err := c.stopPostgres(t.Context(), state); err != fixedCause("PostgreSQL command could not start") {
		t.Fatalf("lost pg_ctl failure: %v", err)
	}
}
