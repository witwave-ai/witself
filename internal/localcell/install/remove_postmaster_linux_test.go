package install

import (
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
)

// Check the same incarnation before the fixture's cleanup kills and reaps it.
func removalBystander(t *testing.T) int {
	t.Helper()
	pid := removeChild(t)
	start, alive := removeChildIdentity(t, pid)
	if !alive {
		t.Fatal("bystander did not start")
	}
	t.Cleanup(func() {
		if after, alive := removeChildIdentity(t, pid); !alive || after != start {
			t.Error("removal disturbed a foreign process")
		}
	})
	return pid
}

func exitedRemovalPID(t *testing.T) int {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/bin/true")
	cmd.Env = []string{}
	removeMust(t, cmd.Run())
	return cmd.ProcessState.Pid()
}

func TestRemoveStandaloneBackend(t *testing.T) {
	for _, phase := range []string{"unfinished", "stopped"} {
		for _, owner := range []string{"dead", "live", "wrong_directory", "zero", "minus_one"} {
			t.Run(phase+"/"+owner, func(t *testing.T) {
				r, _ := removeFixture(t)
				refusal := RemoveBusy
				if phase == "unfinished" {
					removeOpenOperation(t, r.Root, "install")
					refusal = RemoveFailed
				}
				pid, dir := -exitedRemovalPID(t), filepath.Join(r.Root, "pg")
				switch owner {
				case "live":
					pid = -removalBystander(t)
				case "wrong_directory":
					dir = t.TempDir()
				case "zero":
					pid = 0
				case "minus_one":
					pid = -1
				}
				removeWrite(t, r.Root, "pg/postmaster.pid", fmt.Appendf(nil, "%d\n%s\n1\n", pid, dir))
				s, err := Status(t.Context(), r.Root)
				if err != nil || s.State != phase || s.InstallationID != r.InstallationID {
					t.Fatalf("status = %q, %v", s.State, err)
				}
				if owner == "dead" {
					removeGone(t, r, "account")
				} else {
					removeUnchanged(t.Context(), t, r, refusal, "account")
				}
			})
		}
	}
}

func TestRemoveOldPostmaster(t *testing.T) {
	for _, name := range []string{"matching_start", "invalid_start", "zero_start", "different_pid", "foreign_start"} {
		t.Run(name, func(t *testing.T) {
			r, _ := removeFixture(t)
			pid := removalBystander(t)
			removeProcess(t, r.Root, "postgres", pid, "linux:previous:1")
			epoch := strconv.FormatInt(time.Now().Unix(), 10)
			switch name {
			case "invalid_start":
				epoch = "invalid"
			case "zero_start":
				epoch = "0"
			case "different_pid":
				pid = removalBystander(t)
				// A distinct start must not mask a missing PID comparison.
				epoch = "1"
			case "foreign_start":
				epoch = "1"
			}
			removeWrite(t, r.Root, "pg/postmaster.pid", fmt.Appendf(nil, "%d\n%s\n%s\n", pid, filepath.Join(r.Root, "pg"), epoch))
			if name == "foreign_start" {
				removeGone(t, r, "account")
			} else {
				removeUnchanged(t.Context(), t, r, RemoveBusy, "account")
			}
		})
	}
}

func TestRemoveMixedBoots(t *testing.T) {
	for _, layout := range []string{"two_old", "current_and_old", "unrecorded_postmaster"} {
		for _, state := range []string{"dead", "live"} {
			t.Run(layout+"/"+state, func(t *testing.T) {
				r, _ := removeFixture(t)
				removeProcess(t, r.Root, "server", exitedRemovalPID(t), "linux:previous:1")
				pid := exitedRemovalPID(t)
				if state == "live" {
					pid = removalBystander(t)
				}
				switch layout {
				case "two_old":
					removeProcess(t, r.Root, "worker", pid, "linux:older:1")
				case "current_and_old":
					start, _ := removeChildIdentity(t, removalBystander(t))
					removeProcess(t, r.Root, "worker", pid, start)
				case "unrecorded_postmaster":
					removeProcess(t, r.Root, "postmaster", pid, "")
				}
				c, err := localcell.New(localcell.Config{Root: r.Root})
				removeMust(t, err)
				first, err := c.Inspect(t.Context())
				removeMust(t, err)
				before := removeSnapshot(t, r.Root)
				err = c.ReconcileRemovalBoot(t.Context(), first)
				if !maps.Equal(before, removeSnapshot(t, r.Root)) {
					t.Fatal("mixed boot proof changed the tree")
				}
				if state == "live" {
					if !errors.Is(err, localcell.ErrCellNotStopped) {
						t.Fatalf("live PID passed reconciliation: %v", err)
					}
					removeUnchanged(t.Context(), t, r, RemoveBusy, "account")
				} else {
					removeMust(t, err)
					removeGone(t, r, "account")
				}
			})
		}
	}
}
