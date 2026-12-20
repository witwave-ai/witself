//go:build linux || darwin

package localcell

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestHoldForRemoval(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cell, err := New(Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	hold, err := cell.HoldForRemoval(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := hold.Close(); err != nil {
		t.Fatal(err)
	}
	if names, err := os.ReadDir(root); err != nil || len(names) != 0 {
		t.Fatal("hold created files")
	}
	lock, err := acquireLock(ctx, root, true)
	if err != nil {
		t.Fatal(err)
	}
	if h, err := cell.HoldForRemoval(ctx); h != nil || !errors.Is(err, ErrLocked) {
		t.Fatal("hold missed cell owner")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cell.path("pg"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, component := range []string{"server", "worker", "postgres", "postmaster", "invalid", "mismatched"} {
		t.Run(component, func(t *testing.T) {
			path := cell.path("run", "server.json")
			var err error
			switch component {
			case "postmaster":
				path = cell.path("pg", "postmaster.pid")
				err = os.WriteFile(path, fmt.Appendf(nil, "%d\n%s\n1\n", os.Getpid(), cell.path("pg")), 0600)
			case "invalid":
				err = os.WriteFile(path, []byte("{"), 0600)
			case "mismatched":
				err = writeAtomic(path, ProcessRecord{Root: root, Component: "worker", PID: 99999999, StartTime: "wrong"}, nil)
			default:
				path = cell.path("run", component+".json")
				err = writeAtomic(path, ProcessRecord{Root: root, Component: component, PID: os.Getpid(), StartTime: "wrong"}, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			if h, err := cell.HoldForRemoval(ctx); h != nil || !errors.Is(err, ErrCellNotStopped) {
				t.Fatal("accepted live or unreadable child")
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			h, err := cell.HoldForRemoval(ctx)
			if err != nil {
				t.Fatal("refusal retained locks")
			}
			if _, err := acquireLock(ctx, root, false); !errors.Is(err, ErrLocked) {
				t.Fatal("hold released early")
			}
			if err := h.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
