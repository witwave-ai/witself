//go:build !linux && !darwin

package trust

import "context"

// CreateInstallation refuses platforms without installation support.
func CreateInstallation(context.Context, string, string) error {
	return ReasonInstallationInvalid
}

type writerSession struct{}

func openWriterSession(context.Context, string) (*writerSession, error) {
	return nil, ReasonInstallationInvalid
}

func (*writerSession) revalidate(context.Context) error { return ReasonInstallationInvalid }
func (*writerSession) close() error                     { return ReasonInstallationInvalid }
