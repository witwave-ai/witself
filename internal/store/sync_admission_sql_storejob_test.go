package store

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// syncDStoreJobEnvironment replays the ordinary store job (ci.yml go-store and
// scripts/check-local.mjs): the package database is required and the disposable
// selector is absent. The database address is inherited unchanged; without the
// selector the restricted-role parent never opens it.
func syncDStoreJobEnvironment(environ []string) []string {
	settings := map[string]string{
		"WITSELF_TEST_REQUIRE_PACKAGE_DATABASE": "1",
		"WITSELF_TEST_REQUIRE_DATABASE":         "1",
	}
	out := make([]string, 0, len(environ)+len(settings))
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		if _, replaced := settings[name]; replaced || name == "WITSELF_TEST_DISPOSABLE_CLUSTER" {
			continue
		}
		out = append(out, entry)
	}
	for name, value := range settings {
		out = append(out, name+"="+value)
	}
	return out
}

// syncDStoreJobSettingReplay (A32) runs the restricted-role parent in a child
// test process with the ordinary store job's setting and requires that the
// parent and every BindSQL leaf report NOT RUN and that nothing fails.
func syncDStoreJobSettingReplay(t *testing.T) {
	environment := syncDStoreJobEnvironment(os.Environ())
	for _, entry := range environment {
		syncDAssert(t, !strings.HasPrefix(entry, "WITSELF_TEST_DISPOSABLE_CLUSTER="),
			"store job replay kept the disposable selector")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSyncPrincipalDProcedureContract$/^BindSQL$",
		"-test.v", "-test.count=1", "-test.shuffle=off")
	command.Env = environment
	output, err := command.CombinedOutput()
	syncDAssert(t, ctx.Err() == nil, "store job replay did not finish in time")
	var exitError *exec.ExitError
	syncDAssert(t, !errors.As(err, &exitError), "store job replay exited with a test failure")
	syncDAssert(t, err == nil, "store job replay could not run the test binary")
	text := strings.ReplaceAll(string(output), "\r\n", "\n")
	syncDAssert(t, !strings.Contains(text, "--- FAIL"), "store job replay reported a failed test")
	syncDAssert(t, strings.Contains(text, "\n--- SKIP: TestSyncPrincipalDProcedureContract ("),
		"store job replay did not skip the restricted-role parent")
	syncDAssert(t, strings.Contains(text, "--- SKIP: TestSyncPrincipalDProcedureContract/BindSQL ("),
		"store job replay did not skip the BindSQL group")
	syncDAssert(t, !strings.Contains(text, "TestSyncPrincipalDProcedureContract/StoreJobSetting"),
		"store job replay recursed into its own leaf")
	for _, path := range strings.Fields(syncDPrincipalLeafPaths) {
		syncDAssert(t, strings.Contains(text, "--- SKIP: "+path+" ("), "store job replay did not report a restricted-role leaf as NOT RUN")
	}
	// Every leaf, the BindSQL group and the parent skip with the NOT RUN reason.
	syncDAssert(t, strings.Count(text, "NOT RUN disposable_cluster_unavailable") >= len(strings.Fields(syncDPrincipalLeafPaths))+2,
		"store job replay skipped without the NOT RUN reason")
	// A test binary built with coverage prints one coverage line after PASS.
	tail := strings.TrimRight(text, "\n")
	if cut := strings.LastIndex(tail, "\n"); cut >= 0 && strings.HasPrefix(tail[cut+1:], "coverage: ") {
		tail = tail[:cut]
	}
	syncDAssert(t, strings.HasSuffix(tail, "\nPASS"), "store job replay did not end in PASS")
}
