package localcell

import (
	"fmt"
	"os"
	"testing"
)

func TestInspectOldBootJournalHint(t *testing.T) {
	c, _ := unitCell(t)
	locklessLock(t, c, ".owner.lock", false)
	repairSeed(t, c, "{")
	if obs, err := c.Inspect(t.Context()); err != nil || !obs.CheckpointJournalRepairSuggested {
		t.Fatal("torn journal alone did not qualify for repair")
	}
	child := signalSafetyChild(t)
	record := ProcessRecord{Root: c.cfg.Root, Component: "server", PID: child.PID, StartTime: "linux:previous:1"}
	if err := writeAtomic(c.path("run", "server.json"), record, nil); err != nil {
		t.Fatal(err)
	}
	obs, err := c.Inspect(t.Context())
	if err != nil || obs.Processes["server"].Alive || obs.CheckpointJournalRepairSuggested {
		t.Fatal("live bystander must block repair advice without counting as a running server")
	}
	requireSafetyChildAlive(t, child)
}

func TestObserveStandaloneLock(t *testing.T) {
	c, _ := unitCell(t)
	if err := os.Mkdir(c.path("pg"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"-2147483647", "-9223372036854775808"} {
		checkpointWrite(t, c, "pg/postmaster.pid", fmt.Sprintf("%s\n%s\n1\n", line, c.path("pg")))
		pid, absent, err := c.observePostmaster(t.Context())
		if pid != 0 || absent || (err == nil) != (line == "-2147483647") {
			t.Fatalf("wrong standalone observation for %s", line)
		}
	}
}
