package localcell

import (
	"context"
	"os"

	"github.com/witwave-ai/witself/internal/runtimeconfig"
	"golang.org/x/sys/windows"
)

const drillCopySupported = true

func drillCopyOpen(ctx context.Context, root *os.Root, name string, write bool) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if write {
		return runtimeconfig.WindowsPrivateBeneathWriter(root, name)
	}
	return drillPlatformOpen(root, name, false)
}

func drillCopySingleLink(f *os.File) bool {
	var info windows.ByHandleFileInformation
	return windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info) == nil && info.NumberOfLinks == 1
}
