package main

import (
	"github.com/witwave-ai/witself/internal/localcell/update/probe"
	"github.com/witwave-ai/witself/internal/store"
)

func readWorkerProgramOrder(args []string) func() *probe.Request {
	return probe.ProgramOrderReader(args)
}

func runWorkerEntry(restricted func() *probe.Request, ordinary func() int) int {
	return probe.RunEntry(probe.WorkerRole, store.SchemaVersion, store.SyncSchemaVersion, restricted, ordinary)
}
