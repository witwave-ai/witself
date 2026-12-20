//go:build !linux && !darwin

package trust

import (
	"context"
	"runtime"
)

// CreateInstallation refuses platforms without installation support.
func CreateInstallation(context.Context, string, string) error {
	return ReasonInstallationInvalid
}

type writerSession struct {
	root    string
	failed  error
	observe func(string)
}

func readInstallation(root string, _ func(installationID string) error) error {
	// Windows always refuses the directory check before installation lookup.
	if runtime.GOOS == "windows" {
		return privateDirectory(root, false)
	}
	return ReasonInstallationInvalid
}

func openWriterSession(context.Context, string) (*writerSession, error) {
	return nil, ReasonInstallationInvalid
}

func (*writerSession) revalidate(context.Context) error { return ReasonInstallationInvalid }
func (*writerSession) close() error                     { return ReasonInstallationInvalid }
