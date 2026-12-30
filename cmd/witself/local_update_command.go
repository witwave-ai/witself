package main

import (
	"encoding/json"
	"io"
	"path/filepath"
	"slices"
	"strings"
)

const localUpdateUsage = "usage: witself local update apply --root=ABSOLUTE_PATH [--set-dir=DIRECTORY] [--json]\n" +
	"       witself local update discard --root=ABSOLUTE_PATH --confirm=discard-update [--json]\n"

const (
	localUpdateInvalid      = "local_update_arguments_invalid"
	localUpdateNeedsConfirm = "local_update_confirmation_required"
	localUpdateHelp         = "help"
)

// The intent describes the invocation. Only the adapter can observe a pending
// update and decide whether an invocation with a set directory must be refused.
type localUpdateRequest struct {
	operation, root, setDir, confirm, releaseTag, intent string
}

type localUpdateReceipt struct {
	Operation string `json:"operation"`
	Outcome   string `json:"outcome"`
	Reason    string `json:"reason,omitempty"`
	Usage     string `json:"usage"`
}

func localUpdateParse(args []string) (localUpdateRequest, bool, string) {
	var r localUpdateRequest
	jsonOutput := len(args) != 0 && args[0] == "--json"
	if jsonOutput {
		args = args[1:]
	}
	if len(args) != 0 && slices.Contains([]string{"apply", "discard"}, args[0]) {
		r.operation, args = args[0], args[1:]
	}

	// Continue past invalid words so a later --json still selects the error
	// format. Flag-like values require the unambiguous --flag=value spelling.
	seen := make(map[*string]bool)
	var invalid, help bool
flags:
	for len(args) != 0 {
		arg := args[0]
		args = args[1:]
		switch arg {
		case "--":
			invalid = invalid || len(args) != 0
			break flags
		case "--json":
			jsonOutput = true
			continue
		case "--help", "-h":
			help = true
			continue
		}
		name, value, hasValue := strings.Cut(arg, "=")
		var target *string
		switch name {
		case "--root", "-root":
			target = &r.root
		case "--set-dir", "-set-dir":
			if r.operation == "apply" {
				target = &r.setDir
			}
		case "--confirm", "-confirm":
			if r.operation == "discard" {
				target = &r.confirm
			}
		}
		if target == nil || seen[target] {
			invalid = true
			continue
		}
		if !hasValue {
			if len(args) == 0 || (strings.HasPrefix(args[0], "-") && args[0] != "-") {
				invalid = true
				continue
			}
			value, args = args[0], args[1:]
		}
		seen[target], *target = true, value
	}
	if invalid {
		return r, jsonOutput, localUpdateInvalid
	}
	if help {
		return r, jsonOutput, localUpdateHelp
	}
	if r.operation == "" || !filepath.IsAbs(r.root) {
		return r, jsonOutput, localUpdateInvalid
	}
	if r.operation == "discard" {
		switch r.confirm {
		case "":
			return r, jsonOutput, localUpdateNeedsConfirm
		case "discard-update":
		default:
			return r, jsonOutput, localUpdateInvalid
		}
	} else {
		r.intent = "continue"
		if seen[&r.setDir] {
			if r.setDir == "" {
				return r, jsonOutput, localUpdateInvalid
			}
			r.intent = "start"
		}
	}
	r.releaseTag = localReleaseTag()
	return r, jsonOutput, ""
}

func localUpdateCommand(args []string, adapter func(localUpdateRequest, bool) int, stdout, stderr io.Writer) int {
	r, jsonOutput, reason := localUpdateParse(args)
	if reason == "" {
		return adapter(r, jsonOutput)
	}

	code := 2
	receipt := localUpdateReceipt{Operation: r.operation, Outcome: "refused", Reason: reason, Usage: localUpdateUsage}
	if receipt.Operation == "" {
		receipt.Operation = "unknown"
	}
	if reason == localUpdateHelp {
		receipt.Outcome, receipt.Reason, code = "help", "", 0
	}
	if !jsonOutput {
		_, _ = io.WriteString(stderr, receipt.Usage)
	} else if json.NewEncoder(stdout).Encode(receipt) != nil {
		_, _ = io.WriteString(stderr, "local_update_output_failed\n")
		return 1
	}
	return code
}
