package main

import (
	"github.com/witwave-ai/witself/internal/localcell/update/probe"
	"github.com/witwave-ai/witself/internal/store"
)

func readServerProgramOrder(args []string) func() (*probe.Request, *probe.MigrationRequest) {
	return probe.ServerProgramOrderReader(args)
}

func runServerEntry(order any, ordinary func() int) int {
	restricted, proof := order.(func() *probe.Request)
	if read, server := order.(func() (*probe.Request, *probe.MigrationRequest)); server {
		if read == nil {
			return ordinary()
		}
		request, migration := read()
		if migration != nil {
			return migration.Run(runRestrictedMigration)
		}
		restricted = func() *probe.Request { return request }
	} else if order != nil && !proof {
		return 1
	}
	return probe.RunEntry(updateProbeServerRole, store.SchemaVersion, store.SyncSchemaVersion, restricted, ordinary)
}
