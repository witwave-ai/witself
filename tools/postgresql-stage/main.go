// Command postgresql-stage prepares and verifies Linux PostgreSQL build inputs.
package main

import (
	"errors"
	"fmt"
	"os"
	"runtime"

	"github.com/witwave-ai/witself/tools/internal/pgstage"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "postgresql-stage:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return errors.New("requires Linux amd64")
	}
	switch {
	case len(args) == 2 && args[0] == "plan":
		return pgstage.WritePlan(args[1], os.Stdout)
	case len(args) == 2 && args[0] == "packages":
		return pgstage.WritePackages(args[1], os.Stdout)
	case len(args) == 3 && args[0] == "probe":
		return pgstage.Probe(args[1], args[2])
	case len(args) == 5 && args[0] == "prepare":
		return pgstage.Prepare(args[1], args[2], args[3], args[4])
	case len(args) == 2 && args[0] == "index":
		return pgstage.Index(args[1])
	case len(args) == 2 && args[0] == "smoke":
		return pgstage.Smoke(args[1])
	case len(args) == 3 && args[0] == "verify":
		return pgstage.VerifyCopy(args[1], args[2], os.Stdout)
	default:
		return errors.New("invalid operation or arguments")
	}
}
