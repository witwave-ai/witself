package main

import "testing"

func TestHostEntryWindowsRefusal(t *testing.T) {
	host := buildHost(t)
	fixture, _ := stageHost(t, host, false)
	before := fixtureTree(t, fixture.root)
	for _, row := range []struct {
		name string
		args []string
	}{
		{"windows_internal_stop", []string{"--localcell-internal-stop", fixture.root, "server", "123", "identity"}},
		{"windows_unix_helper", []string{"--localcell-internal-exec", fixture.root, "server", fixture.server}},
		{"windows_version", []string{"--version"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			assertHostResult(t, runHost(t, host, "local", row.args...), 3, "", invalidArguments)
			assertNoHostRecords(t, fixture.root)
			assertFixtureTree(t, fixture.root, before)
		})
	}
}
