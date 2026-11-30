//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestExecTERMShowsFailureWithHeldWorkerPipe(t *testing.T) {
	const fatal = "the held worker pipe lost the TERM failure or prevented bounded shutdown and cleanup"
	const diagnostic = "store-runner: FAIL interrupted by terminated; 0 results missing"
	location := regexp.MustCompile(`(?m)^ +direct_signal_test\.go:[0-9]+: fixture failed after SIGTERM$`)
	for _, routed := range []bool{false, true} {
		f, coord := newHostileFixture(t, "f6-term-held-pipe")
		f.env = append(f.env, "STORE_FIXTURE_HOLD="+(7*f2Delay/10).String())
		if routed {
			converter := hostileScript(t, `#!/bin/sh
printf '%s' "$$" >"$STORE_FIXTURE_COORD/held-converter"
exec "$STORE_FIXTURE_STOCK_CONVERTER" "$@"
`, fatal)
			f.execOptions = []string{"-route", f.route, "-converter", converter}
			f.env = append(f.env, "STORE_FIXTURE_STOCK_CONVERTER="+fixtureConverterPath(t, fatal))
		}
		run := startHostile(t, f, routed, fatal, f2TimeoutFlag)
		ids := processReceipt(t, coord, run, routed, fatal)
		ids.cleanupWorker(t)
		holder := trackFixturePipeHolder(t, coord, fatal)
		target := ids.worker
		var converter int
		if routed {
			target = ids.runner
			fixturePIDs{worker: ids.runner}.cleanupWorker(t)
			awaitHostile(t, f2Delay/2, func() bool {
				data, err := os.ReadFile(filepath.Join(coord, "held-converter"))
				if err != nil {
					return false
				}
				converter, err = strconv.Atoi(string(data))
				return err == nil && converter > 1
			}, fatal)
			fixturePIDs{worker: converter}.cleanupWorker(t)
		}
		started := time.Now()
		signalRecorded(t, target, syscall.SIGTERM, fatal)
		result := run.result(t, fatal)
		elapsed := time.Since(started)
		frame := strings.Index(result.output, "--- FAIL: TestFixture")
		failure := location.FindStringIndex(result.output)
		cut := strings.Index(result.output, diagnostic)
		if !result.packageStatus(1, hostileImport) || frame < 0 || failure == nil ||
			strings.Contains(result.output, f2HolderTail) == routed || !workerDead(ids.worker) ||
			(routed && (cut < frame || cut < failure[1] || elapsed >= f2Delay ||
				strings.Contains(result.output, "converter: ") || !workerDead(ids.runner) || !workerDead(converter))) {
			result.log(t, "held worker output")
			t.Logf("time since TERM: %s", elapsed)
			t.Fatal(fatal)
		}
		awaitHostile(t, f2Delay, func() bool { return workerDead(holder) }, fatal)
		f.checkScratch(t, fatal)
	}
}
