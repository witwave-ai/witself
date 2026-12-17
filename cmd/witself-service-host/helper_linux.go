package main

import (
	"os"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/hostentry"
)

func init() {
	if len(os.Args) != 5 || os.Args[1] != internalExecArgument {
		return
	}
	executable, err := os.Executable()
	if err != nil || !boundHelper(executable, os.Args[2], os.Args[3], os.Args[4]) {
		os.Exit(125)
	}
	localcell.DispatchProcessHelper()
}

func boundHelper(executable, root, component, binary string) bool {
	expectedRoot, generation, ok := hostentry.ExecutableLayout(executable)
	if !ok || root != expectedRoot {
		return false
	}
	expected := hostentry.ComponentBinary(expectedRoot, generation, component)
	return expected != "" && binary == expected
}
