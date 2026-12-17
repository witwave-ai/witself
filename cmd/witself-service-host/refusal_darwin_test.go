package main

import "testing"

func TestHostEntryDarwinRefusal(t *testing.T) {
	fixture, _ := stageHost(t, buildHost(t), false)
	before := fixtureTree(t, fixture.root)
	t.Run("darwin_helper", func(t *testing.T) {
		assertNoHostRecords(t, fixture.root)
		result := runHost(t, fixture.host, "local", "--localcell-internal-exec", fixture.root, "server", fixture.server)
		assertHostResult(t, result, 125, "", "")
		assertNoHostRecords(t, fixture.root)
		assertFixtureTree(t, fixture.root, before)
	})
	t.Run("darwin_closed", func(t *testing.T) {
		assertHostResult(t, runHost(t, fixture.host, "local"), 5, "", admissionClosed)
		assertNoHostRecords(t, fixture.root)
		assertFixtureTree(t, fixture.root, before)
	})
}
