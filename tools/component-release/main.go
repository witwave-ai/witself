// Command component-release packages offline component release artifacts.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/witwave-ai/witself/tools/internal/pgstage"
)

const commandRefusal = "component-release: postgresql operation refused"

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

func run(args []string, stderr io.Writer) int {
	stage, out, ok := postgresqlArgs(args)
	if !ok || pgstage.PackagePostgresql(context.Background(), stage, out) != nil {
		_, _ = fmt.Fprintln(stderr, commandRefusal)
		return 1
	}
	return 0
}

func postgresqlArgs(args []string) (stage, out string, ok bool) {
	if len(args)%2 != 1 || args[0] != "postgresql" {
		return "", "", false
	}
	for i := 1; i < len(args); i += 2 {
		value := args[i+1]
		if value == "" || strings.HasPrefix(value, "-") {
			return "", "", false
		}
		switch args[i] {
		case "--stage":
			if stage != "" {
				return "", "", false
			}
			stage = value
		case "--out":
			if out != "" {
				return "", "", false
			}
			out = value
		default:
			return "", "", false
		}
	}
	return stage, out, stage != "" && out != ""
}
