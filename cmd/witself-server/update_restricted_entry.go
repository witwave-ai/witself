package main

import (
	"github.com/witwave-ai/witself/internal/localcell/update/probe"
	"github.com/witwave-ai/witself/internal/store"
)

func readServerProgramOrder(args []string) func() (*probe.Request, *probe.MigrationRequest) {
	return probe.ServerProgramOrderReader(args)
}

func runServerEntry(read func() (*probe.Request, *probe.MigrationRequest), ordinary func() int) int {
	var restricted func() *probe.Request
	if read != nil {
		request, migration := read()
		if migration != nil {
			return migration.Run(runRestrictedMigration)
		}
		restricted = func() *probe.Request { return request }
	}
	return probe.RunEntry(updateProbeServerRole, store.SchemaVersion, store.SyncSchemaVersion, restricted, ordinary)
}
