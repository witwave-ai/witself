//go:build !linux && !windows

package localcell

import (
	"context"
	"os"
)

func drillPlatformProcessPath(_ context.Context, _, _ string, _ *os.Root) (*os.File, error) {
	return nil, drillStartupError{reason: "unsupported_fs"}
}
