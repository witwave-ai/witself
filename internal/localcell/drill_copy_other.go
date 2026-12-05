//go:build !linux && !windows

package localcell

import (
	"context"
	"os"
)

const drillCopySupported = false

func drillCopyOpen(context.Context, *os.Root, string, bool) (*os.File, error) {
	return nil, drillStorageError{reason: "unsupported_fs"}
}

func drillCopySingleLink(*os.File) bool { return false }
