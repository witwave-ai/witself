// Command trust-ceremony prepares and checks offline authority documents
// using public keys and detached signatures.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

var (
	errInvalidArguments  = errors.New("invalid_arguments")
	errInputUnavailable  = errors.New("input_unavailable")
	errInputBound        = errors.New("input_bound")
	errOutputExists      = errors.New("output_exists_or_unavailable")
	errOutputUnavailable = errors.New("output_unavailable")
	errLabelMismatch     = errors.New("key_label_mismatch")
	errFixtureKey        = errors.New("fixture_key_forbidden")
	errRehearsalOnly     = errors.New("rehearsal_only")
	errInvalidClock      = errors.New("invalid_clock")
	errExpectation       = errors.New("expectation_mismatch")
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	for _, arg := range args {
		name, _, _ := strings.Cut(arg, "=")
		if name == "-production" || name == "--production" {
			return errors.New("production key generation is not authorized before S7-F2")
		}
	}
	if len(args) == 0 {
		return errors.New("subcommand_required")
	}
	switch args[0] {
	case "build-rotation":
		return buildDocument(args[1:], kindRotation)
	case "build-delegation":
		return buildDocument(args[1:], kindDelegation)
	case "assemble":
		return assemble(args[1:])
	case "verify-root-document":
		return verifyRootDocument(args[1:], out)
	default:
		return errors.New("unknown_subcommand")
	}
}

type options map[string][]string

func (o options) one(name string) string {
	if values := o[name]; len(values) > 0 {
		return values[0]
	}
	return ""
}

func parseFlags(name string, args, single, repeated, required []string) (options, error) {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	values := make(options)
	register := func(names []string, repeat bool) {
		for _, name := range names {
			flags.Func(name, "", func(value string) error {
				if value == "" || (!repeat && len(values[name]) != 0) {
					return errInvalidArguments
				}
				values[name] = append(values[name], value)
				return nil
			})
		}
	}
	register(single, false)
	register(repeated, true)
	// All flags take string values. A separate value may itself be "--".
	for i := 0; i < len(args); i++ {
		if args[i] == "--" || !strings.HasPrefix(args[i], "-") {
			return nil, errInvalidArguments
		}
		if !strings.Contains(args[i], "=") {
			i++
		}
	}
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return nil, errInvalidArguments
	}
	for _, name := range required {
		if len(values[name]) == 0 {
			return nil, errInvalidArguments
		}
	}
	return values, nil
}
