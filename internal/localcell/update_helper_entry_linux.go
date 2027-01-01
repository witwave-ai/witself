package localcell

import (
	"context"
	"os"
)

// DispatchUpdateProcessHelper handles the private self-exec before ordinary startup.
func DispatchUpdateProcessHelper(ctx context.Context) {
	if len(os.Args) < 2 || os.Args[1] != updateProcessHelperArgument {
		return
	}
	if len(os.Args) == 5 {
		runUpdateProcessHelper(ctx, os.Args[2], os.Args[3], os.Args[4])
	}
	os.Exit(125)
}
