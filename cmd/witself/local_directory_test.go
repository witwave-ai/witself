package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/install"
)

func TestLocalDirectoryAdvice(t *testing.T) {
	const mode = `The group or others can write to $HOME/.config/systemd. After checking the path, run chmod go-w -- "${HOME:?}/.config/systemd" then try again.`
	const owner = "You do not own $XDG_CONFIG_HOME/systemd/user/default.target.wants. Check that you are using the right login and configuration directory. Ask the owner for help."
	const partial = "Something may already be deleted. Run the same command again."
	owned := localcell.ServiceDirectoryAdvice{Directory: localcell.ServiceSystemd, Owned: true}
	foreign := localcell.ServiceDirectoryAdvice{Directory: localcell.ServiceEnablement, Custom: true}
	for _, tc := range []struct {
		name, verb, outcome, reason string
		advice                      localcell.ServiceDirectoryAdvice
		message                     string
	}{
		{"register", "register", "refused", "service_conflict", owned, mode},
		{"register-changed", "register", "failed", "service_conflict", foreign, owner},
		{"start", "start", "refused", "service_conflict", owned, "The service or its program could not be matched to this installation."},
		{"cancel", "register", "refused", "cancelled", owned, ""},
		{"remove", "remove", "refused", "service_conflict", foreign, owner},
		{"partial", "remove", "failed", "failed", owned, partial + " " + mode},
		{"busy", "remove", "failed", "busy", owned, "This installation is running. Stop it with Ctrl-C in its terminal or through its service manager before removing it."},
		{"plain", "remove", "refused", "service_conflict", localcell.ServiceDirectoryAdvice{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := liSetup(t)
			t.Setenv("HOME", f.parent)
			t.Setenv("XDG_CONFIG_HOME", f.parent+"/private-dir-$(echo x)\n")
			calls := 0
			f.a.remove = func(context.Context, install.RemoveRequest) (install.RemoveResult, error) {
				calls++
				return install.RemoveResult{DirectoryAdvice: tc.advice, HostRunning: tc.name == "busy"}, fmt.Errorf("private-dir: %w", install.RemoveReason(tc.reason))
			}
			call := func(context.Context, string) (install.ServiceResult, error) {
				calls++
				return install.ServiceResult{InstallationID: liID, MayHaveChanged: tc.name == "register-changed", DirectoryAdvice: tc.advice}, fmt.Errorf("private-dir: %w", install.ServiceReason(tc.reason))
			}
			f.a.register, f.a.start = call, call
			stdout, stderr, code := capturePlanCLI(t, func() int {
				args := f.args(tc.verb, "test")
				if tc.verb == "remove" {
					return localRemoveCommand(t.Context(), args, f.a, nil, os.Stdout)
				}
				return localServiceCommand(tc.verb, args, f.a, os.Stdout)
			})
			if code != 1 || calls != 1 || stderr != "" {
				t.Fatal("wrong exit, dispatch or diagnostic stream")
			}
			if tc.name == "partial" && !strings.Contains(stdout, partial) {
				t.Fatal("failed removal must retain the partial deletion warning")
			}
			want := `{"operation":"` + tc.verb + `","outcome":"` + tc.outcome + `","reason":"` + tc.reason + `"`
			if tc.verb != "remove" {
				want += `,"installation_id":"` + liID + `"`
			}
			if tc.message != "" {
				quoted, err := json.Marshal(tc.message)
				liMust(t, err)
				want += `,"message":` + string(quoted)
			}
			if stdout != want+"}\n" {
				t.Fatal("directory advice changed receipt fields, message or privacy")
			}
		})
	}
}
