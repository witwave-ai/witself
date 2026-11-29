//go:build !windows

package main

import (
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

func TestExecTermSignalsOnlyDirectWorker(t *testing.T) {
	const fatal = "TERM did not reach only the direct worker as it does under plain go test"
	for _, routed := range []bool{false, true} {
		f, coord := newHostileFixture(t, "f3-direct-term")
		started := startHostile(t, f, routed, fatal, f2TimeoutFlag)
		ids := processReceipt(t, coord, started, routed, fatal)
		ids.cleanupWorker(t)
		descendant, err := strconv.Atoi(string(readProcessFile(t, filepath.Join(coord, "term-descendant"), fatal)))
		if err != nil || descendant <= 1 || descendant == ids.worker || descendant == ids.runner {
			t.Fatal(fatal)
		}
		fixturePIDs{worker: descendant}.cleanupWorker(t)
		pid := ids.worker
		if routed {
			pid = ids.runner
		}
		signalRecorded(t, pid, syscall.SIGTERM, fatal)
		awaitFixtureEvidence(t, coord, "direct-term", "worker", fatal)
		awaitFixtureEvidence(t, coord, "direct-term-complete", "descendant survived", fatal)
		if !started.result(t, fatal).packageStatus(1, hostileImport) {
			t.Fatal(fatal)
		}
		f.checkScratch(t, fatal)
	}
}
