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
	return runWithPublisher(args, stderr, publisher{removeScratch: os.Remove})
}

func runWithPublisher(args []string, stderr io.Writer, pub publisher) int {
	if len(args) != 0 && args[0] == "set" {
		return newSetCommand().run(args[1:], stderr, pub)
	}
	if len(args) != 0 && args[0] == "pairs" {
		return newPairsCommand().run(args[1:], stderr)
	}
	if len(args) == 0 || args[0] != "postgresql" {
		line := "component-release: unknown operation refused"
		if len(args) != 0 {
			if spec, ok := products[args[0]]; ok {
				if spec.release(args[1:], pub) {
					return 0
				}
				line = "component-release: " + args[0] + " refused"
			}
		}
		_, _ = fmt.Fprintln(stderr, line)
		return 1
	}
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
