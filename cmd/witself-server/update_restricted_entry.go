package main

import (
	"github.com/witwave-ai/witself/internal/localcell/update/probe"
	"github.com/witwave-ai/witself/internal/store"
)

func readServerProgramOrder(args []string) func() *probe.Request {
	return probe.ProgramOrderReader(args)
}

func runServerEntry(restricted func() *probe.Request, ordinary func() int) int {
	return probe.RunEntry(updateProbeServerRole, store.SchemaVersion, store.SyncSchemaVersion, restricted, ordinary)
}
