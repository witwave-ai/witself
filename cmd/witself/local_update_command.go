package main

import (
	"errors"
	"flag"
	"io"
	"path/filepath"
	"slices"
)

const localUpdateDiscardConfirmation = "discard-pending-update"

const localUpdateUsage = "usage: witself local update apply --root=PATH --set=DIR\n" +
	"       witself local update apply --root=PATH\n" +
	"       witself local update discard --root=PATH --operation=ID --confirm=" + localUpdateDiscardConfirmation + "\n" +
	"Updates the installation at PATH, not this program. PATH and DIR are absolute.\n" +
	"apply with --set starts an update to this program's own release, from the component set in DIR.\n" +
	"apply without --set continues the update that is pending. While one is pending, --set starts no other.\n" +
	"discard gives up the held update ID. The installed release stays.\n"

// The intent describes the invocation. While an update is pending, apply with
// a set directory finishes or aborts only that update.
type localUpdateRequest struct {
	operation, root, setDir, operationID, confirm, releaseTag, intent string
}

func localUpdateParse(args []string) (localUpdateRequest, error) {
	var r localUpdateRequest
	errInvalidArguments := errors.New("invalid local update arguments")
	if len(args) == 1 && slices.Contains([]string{"--help", "-h"}, args[0]) {
		return r, flag.ErrHelp
	}
	if len(args) == 0 || !slices.Contains([]string{"apply", "discard"}, args[0]) {
		return r, errInvalidArguments
	}
	r.operation = args[0]
	f := flag.NewFlagSet("local update", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	seen := make(map[*string]bool)
	register := func(target *string, name string) {
		f.Func(name, "", func(value string) error {
			if seen[target] {
				return errors.New("repeated flag")
			}
			seen[target], *target = true, value
			return nil
		})
	}
	register(&r.root, "root")
	if r.operation == "discard" {
		register(&r.operationID, "operation")
		register(&r.confirm, "confirm")
	} else {
		register(&r.setDir, "set")
	}
	if err := f.Parse(args[1:]); err != nil {
		return r, err
	}
	if f.NArg() != 0 || !filepath.IsAbs(r.root) {
		return r, errInvalidArguments
	}
	if r.operation == "discard" {
		if r.operationID == "" || r.confirm != localUpdateDiscardConfirmation {
			return r, errInvalidArguments
		}
	} else {
		r.intent = "continue"
		if seen[&r.setDir] {
			if !filepath.IsAbs(r.setDir) {
				return r, errInvalidArguments
			}
			r.intent = "start"
		}
	}
	r.releaseTag = localReleaseTag()
	return r, nil
}

func localUpdateCommand(args []string, adapter func(localUpdateRequest) int, stderr io.Writer) int {
	r, err := localUpdateParse(args)
	if err == nil {
		return adapter(r)
	}
	_, _ = io.WriteString(stderr, localUpdateUsage)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	return 2
}
