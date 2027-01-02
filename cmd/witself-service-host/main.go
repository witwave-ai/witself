// Command witself-service-host provides the local cell service entry point.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/hostentry"
	"github.com/witwave-ai/witself/internal/version"
)

func main() {
	localcell.DispatchUpdateProcessHelper(context.Background())
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

const internalExecArgument = "--localcell-internal-exec"
const handoverMarker = "WITSELF_HOST_HANDOVER"

func run(args []string, stdout, stderr io.Writer) int {
	key := handoverMarker
	value, marked := os.LookupEnv(key)
	if marked && (os.Unsetenv(key) != nil || value != "1") {
		pipe := make(chan os.Signal, 1)
		signal.Notify(pipe, syscall.SIGPIPE)
		defer signal.Stop(pipe)
		_, _ = fmt.Fprintln(stderr, "witself-service-host: start refused: handover_marker")
		return 6
	}
	if len(args) != 0 {
		switch {
		case runtime.GOOS != "windows" && len(args) == 1 && args[0] == "--version":
			_, _ = fmt.Fprintln(stdout, version.String(hostentry.BinaryName))
			return 0
		case runtime.GOOS == "darwin" && len(args) == 4 && args[0] == internalExecArgument:
			return 125
		default:
			_, _ = fmt.Fprintln(stderr, "witself-service-host: invalid arguments")
			return 3
		}
	}
	if os.Getenv("WITSELF_RUNTIME") != "local" {
		_, _ = fmt.Fprintln(stderr, "witself-service-host: local runtime required")
		return 4
	}
	localcell.ClearPostgresEnvironment()
	return launch(stderr, marked)
}
