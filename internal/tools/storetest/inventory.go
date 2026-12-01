package main

type inventoryEntry struct {
	name   string
	reason string
}

var exclusiveStoreTests = []inventoryEntry{
	{"TestSyncCaptureStaleSnapshots", "waits on the shared xmin horizon"},
	{"TestSyncCaptureCapabilityEnableFencesOldSnapshots", "waits on the shared xmin horizon"},
	{"TestSyncCaptureInheritedHorizonSnapshot", "waits on the shared xmin horizon"},
	{"TestSyncCaptureRawMissingControlSnapshots", "waits on the shared xmin horizon"},
	{"TestSyncCaptureTruncateStaleSnapshot", "waits on the shared xmin horizon"},
	{"TestImportPeakMemory", "samples process memory"},
	{"TestSyncCaptureFixtureProbeDeadline", "measures a real fixture deadline"},
	{"TestFounderMemoryBounds", "checks memory thresholds under the protected schedule"},
	{"TestImportPeakMemoryGateIsWired", "checks the memory proof caller contract under the protected schedule"},
	{"TestSyncPrincipalFixtureProvisioningPostgres", "uses fixed shared fixture roles on a checked derived target"},
	{"TestSyncPrincipalDProcedureContract", "manipulates named roles on a checked disposable target"},
}

var pinnedStoreTest = inventoryEntry{"TestCaptureMixMatrix", "uses the original database target as policy input"}
