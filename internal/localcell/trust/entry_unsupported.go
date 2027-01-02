//go:build !linux && !darwin

package trust

import "context"

func readRunningHostEntry(string) (installationEntryFound, error) {
	return installationEntryFound{}, ReasonWrongPlatform
}

// Republish refuses targets without installation sessions.
func Republish(context.Context, string, string, func(context.Context) error) (RepublishResult, error) {
	return RepublishResult{}, ReasonWrongPlatform
}

func serviceBindingReferences(string, string) error {
	return ReasonWrongPlatform
}

func installationEntryReferences(*writerSession, string) error {
	return ReasonWrongPlatform
}
