package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/install"
)

func TestLocalServiceAdapter(t *testing.T) {
	a := localCellAdapter()
	if reflect.ValueOf(a.start).Pointer() != reflect.ValueOf(install.Start).Pointer() ||
		reflect.ValueOf(a.register).Pointer() != reflect.ValueOf(install.Register).Pointer() {
		t.Fatal("local service adapter must bind start to Start and register to Register")
	}
}

func TestLocalPostgresEnvironment(t *testing.T) {
	const fixture = "WITSELF_TEST_CLI_POSTGRES_ENVIRONMENT"
	if mode := os.Getenv(fixture); mode != "" {
		_, service := os.LookupEnv("PGSERVICE")
		_, file := os.LookupEnv("PGSERVICEFILE")
		if service != (mode == "polluted") || file != service {
			t.Fatal("wrong starting PostgreSQL environment")
		}
		_, _, code := capturePlanCLI(t, func() int { return run([]string{"version"}) })
		_, serviceAfterVersion := os.LookupEnv("PGSERVICE")
		_, fileAfterVersion := os.LookupEnv("PGSERVICEFILE")
		if code != 0 || serviceAfterVersion != service || fileAfterVersion != file {
			t.Fatal("the version command changed the PostgreSQL environment")
		}
		stdout, stderr, code := capturePlanCLI(t, func() int { return run([]string{"local", "start", "--help"}) })
		if code != 0 || stdout != "" || !strings.HasPrefix(stderr, "usage: witself local start ") {
			t.Fatal("local start help returned an unexpected result")
		}
		for _, name := range []string{"PGSERVICE", "PGSERVICEFILE"} {
			if _, present := os.LookupEnv(name); present {
				t.Fatalf("local command retained %s", name)
			}
		}
		return
	}
	liSetup(t)
	executable, err := os.Executable()
	liMust(t, err)
	for _, mode := range []string{"clean", "polluted"} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestLocalPostgresEnvironment$")
			cmd.Env = []string{fixture + "=" + mode}
			for _, entry := range os.Environ() {
				name, _, _ := strings.Cut(entry, "=")
				if !strings.HasPrefix(strings.ToUpper(name), "PG") {
					cmd.Env = append(cmd.Env, entry)
				}
			}
			if mode == "polluted" {
				cmd.Env = append(cmd.Env, "PGSERVICE=missing-cell-service", "PGSERVICEFILE="+filepath.Join(t.TempDir(), "missing.conf"))
			}
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("CLI subprocess failed: %v\n%s", err, output)
			}
		})
	}
}

func TestLocalServiceUsage(t *testing.T) {
	if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
		// Pin the temporary parent before liSetup so a long outer path cannot
		// exceed the Linux Unix socket path limit before the service refusal.
		tmpParent, err := os.MkdirTemp("/tmp", "wls-")
		if err != nil {
			t.Fatalf("create short temporary parent: %v", err)
		}
		t.Cleanup(func() {
			if err := os.RemoveAll(tmpParent); err != nil {
				t.Errorf("remove short temporary parent: %v", err)
			}
		})
		t.Setenv("TMPDIR", tmpParent)
		t.Setenv("GOTMPDIR", "")
	}
	f := liSetup(t)
	binary := filepath.Join(t.TempDir(), "witself.exe")
	liMust(t, exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".").Run())
	state := filepath.Join(f.home, "message-runners", "codex", "state.json")
	liMust(t, os.MkdirAll(filepath.Dir(state), 0700))
	liMust(t, os.WriteFile(state, []byte(`{"schema":"witself.message-runner-state.v1","notifications":[]}`), 0600))
	for _, verb := range []string{"start", "register"} {
		usage := "usage: witself local " + verb + " --root PATH\n  -root value\n    \tabsolute installation path\n"
		for _, tc := range []struct {
			args   []string
			code   int
			prefix string
		}{
			{nil, 2, ""}, {[]string{"--root"}, 2, "flag needs an argument: -root\n"},
			{[]string{"--root="}, 2, ""}, {[]string{"--root", "relative"}, 2, ""},
			{[]string{"--root", f.root, "extra"}, 2, ""}, {[]string{"extra"}, 2, ""},
			{[]string{"--root", f.root, "--root=" + f.root}, 2, fmt.Sprintf("invalid value %q for flag -root: supply --root only once\n", f.root)},
			{[]string{"--host"}, 2, "flag provided but not defined: -host\n"},
			{[]string{"-h"}, 0, ""}, {[]string{"--help"}, 0, ""},
		} {
			args := append([]string{"local", verb}, tc.args...)
			for _, call := range []func() int{
				func() int { return run(args) },
				func() int { return localServiceCommand(verb, tc.args, localCellActions{}, os.Stdout) },
			} {
				stdout, stderr, code := capturePlanCLI(t, call)
				if stdout != "" || stderr != tc.prefix+usage || code != tc.code || os.Getenv("WITSELF_RUNTIME") != "initial" {
					t.Fatalf("%s invalid invocation or help changed streams or exit (code %d, stderr length %d, expected %d)", verb, code, len(stderr), len(tc.prefix+usage))
				}
			}
		}
		reason := "unsupported"
		if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
			reason = "not_installed"
		}
		want := `{"operation":"` + verb + `","outcome":"refused","reason":"` + reason + `"}` + "\n"
		for _, arg := range []string{"--help", "--bad", "--root=" + f.root} {
			cmd := exec.CommandContext(t.Context(), binary, "local", verb, arg)
			cmd.Env = append(os.Environ(), "HOME="+f.parent, "XDG_CONFIG_HOME="+f.dir)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			_ = cmd.Run()
			if _, err := os.Lstat(state); cmd.ProcessState == nil || err != nil || !localCellInvocation([]string{"local", verb, arg}) {
				t.Fatal("startup touched cleanup fixture")
			}
			switch arg {
			case "--help":
				if cmd.ProcessState.ExitCode() != 0 || stdout.Len() != 0 || stderr.String() != usage {
					t.Fatal("built help")
				}
			case "--bad":
				if cmd.ProcessState.ExitCode() != 2 || stdout.Len() != 0 || stderr.String() != "flag provided but not defined: -bad\n"+usage {
					t.Fatal("built usage")
				}
			default:
				if cmd.ProcessState.ExitCode() != 1 || stderr.Len() != 0 || stdout.String() != want {
					t.Fatal("built refusal")
				}
			}
		}
	}
}

const wantServiceRepairHint = " If the cell is stopped, witself local repair with the same --root may fix this. Then run this command again."

func assertLocalNoEarlierBuild(t *testing.T, verb, row, output string) {
	t.Helper()
	if strings.Contains(strings.ToLower(output), "earlier build") {
		t.Fatalf("%s %s speaks of an earlier build", verb, row)
	}
}

func TestLocalServiceReceipts(t *testing.T) {
	f := liSetup(t)
	for _, verb := range []string{"start", "register"} {
		check := func(result install.ServiceResult, failure error, outcome, reason, message string) {
			t.Helper()
			var out bytes.Buffer
			calls := 0
			call := func(ctx context.Context, root string) (install.ServiceResult, error) {
				if ctx.Err() != nil || root != f.root || os.Getenv("WITSELF_RUNTIME") != "local" || out.Len() != 0 {
					t.Fatal("incorrect service call or premature receipt")
				}
				calls++
				return result, failure
			}
			a := localCellActions{}
			if verb == "start" {
				a.start = call
			} else {
				a.register = call
			}
			stdout, stderr, code := capturePlanCLI(t, func() int { return localServiceCommand(verb, []string{"--root", f.root}, a, &out) })
			assertLocalNoEarlierBuild(t, verb, reason, out.String())
			want := `{"operation":"` + verb + `","outcome":"` + outcome + `"`
			exit := 1
			if reason != "" {
				want += `,"reason":"` + reason + `"`
			}
			want += `,"installation_id":"` + liID + `"`
			if outcome == "succeeded" {
				exit = 0
				want += `,"state":"running","ready":true,"endpoint":"` + liEndpoint + `"`
			}
			if message != "" {
				data, _ := json.Marshal(message)
				want += `,"message":` + string(data)
			}
			if calls != 1 || stdout != "" || stderr != "" || code != exit || out.String() != want+"}\n" {
				t.Fatalf("%s %s %s receipt, stream or exit mismatch", verb, outcome, reason)
			}
		}
		for _, changed := range []bool{false, true} {
			result := install.ServiceResult{InstallationID: liID, Endpoint: liOperator, MayHaveChanged: changed}
			for reason, message := range map[string]string{
				"unsupported": "", "request_invalid": "", "not_installed": "", "unreadable": "", "cancelled": "", "failed": "",
				"unfinished":           "Installation, removal or update is unfinished. Check witself local status.",
				"busy":                 "The installation is busy. If a foreground host is running, end it before trying again.",
				"service_conflict":     "The service or its program could not be matched to this installation.",
				"state_refused":        "The service cannot enter the running state.",
				"manager_unavailable":  "The systemd user manager is unavailable. You can run witself local start in the foreground. You can remove a cell without the manager if it was never registered or its unit files are gone.",
				"registration_failed":  "Registration could not be confirmed. The unit may already exist.",
				"exec_failed":          "The service host could not be launched.",
				"registered_unhealthy": "Witself could not confirm the host's health.",
				"status_unavailable":   "The unit is registered, but the current endpoint could not be confirmed. Check witself local status before signing in.",
			} {
				outcome := "refused"
				if changed || reason == "failed" {
					outcome = "failed"
				}
				failure := fmt.Errorf("%s: %w", liOperator, install.ServiceReason(reason))
				for _, kind := range []install.ServiceDescriptorKind{
					install.ServiceDescriptorUnknown, install.ServiceDescriptorNone, install.ServiceDescriptorCut,
				} {
					for _, faulted := range []bool{false, true} {
						for _, directory := range []bool{false, true} {
							with := result
							with.DescriptorKind, with.Faulted = kind, faulted
							if directory {
								with.DirectoryAdvice = localcell.ServiceDirectoryAdvice{Directory: localcell.ServiceSystemd, Owned: true}
							}
							want := message
							switch {
							case directory && verb == "register" && reason == "service_conflict":
								want = with.DirectoryAdvice.Message()
							case faulted && (reason == "state_refused" || reason == "registered_unhealthy"):
								want += " The service has a fault. When no service host is running, clear it with witself local repair and the same --root. If a host is still running, that command explains how to end it. Then run this command again."
							case faulted:
							case reason == "exec_failed" || reason == "registered_unhealthy" ||
								reason == "service_conflict" && (kind == install.ServiceDescriptorNone || kind == install.ServiceDescriptorCut):
								want += wantServiceRepairHint
							}
							check(with, failure, outcome, reason, want)
						}
					}
				}
			}
			for _, err := range []error{errors.New(liAgent), install.ServiceReason(liOperator)} {
				check(result, err, "failed", "failed", "")
			}
			if verb == "start" {
				check(result, nil, "failed", "failed", "")
				continue
			}
			result.Endpoint, result.AlreadyHealthy = liEndpoint, !changed
			msg := "The unit is registered and healthy."
			if !changed {
				msg = "The unit was already registered and healthy."
			}
			check(result, nil, "succeeded", "", msg+" The saved route was not changed. Before using this account, compare witself account route show NAME with this endpoint. If different, run witself account route set --local-endpoint URL NAME with this endpoint.")
		}
	}
}

// Beside an open update three reasons lead to the update's status and, unless
// it is held, to the command that ends it. Nothing else changes a message.
func TestLocalServiceUpdateReceipts(t *testing.T) {
	f := liSetup(t)
	const look = "An update of this installation is not finished. Check witself local status with the same --root. It says how far the update came and what can be done."
	const run = " To finish the update or to take it back, run witself local update apply with the same --root and without --set."
	const runTag = " To finish the update or to take it back, run witself local update apply with the same --root and without --set, with the witself program of v0.0.2, because this program cannot read a record of the update."
	const unhealthy = "Witself could not confirm the host's health. "
	const busy = "An update of this installation is not finished, and another program is using the installation now. It can be the update itself, or a service host that finishes it. Check witself local status with the same --root. If that no longer says busy and the cell does not run, run this command again."
	receipt := func(t *testing.T, verb string, result install.ServiceResult, reason install.ServiceReason) string {
		t.Helper()
		call := func(context.Context, string) (install.ServiceResult, error) { return result, reason }
		var out bytes.Buffer
		if code := localServiceCommand(verb, []string{"--root", f.root}, localCellActions{start: call, register: call}, &out); code != 1 {
			t.Fatalf("exit %d, want 1", code)
		}
		return out.String()
	}
	for _, row := range []struct {
		name, reason  string
		held, program bool
		message       string
	}{
		{"unfinished", "unfinished", false, false, look + run},
		{"unfinished_program", "unfinished", false, true, look + runTag},
		{"unfinished_held", "unfinished", true, false, look},
		{"unfinished_held_program", "unfinished", true, true, look},
		{"unhealthy", "registered_unhealthy", false, false, unhealthy + look + run},
		{"unhealthy_program", "registered_unhealthy", false, true, unhealthy + look + runTag},
		{"unhealthy_held", "registered_unhealthy", true, false, unhealthy + look},
		{"unhealthy_held_program", "registered_unhealthy", true, true, unhealthy + look},
		{"busy", "busy", false, false, busy},
		{"busy_program", "busy", false, true, busy},
		{"busy_held", "busy", true, false, busy},
		{"busy_held_program", "busy", true, true, busy},
	} {
		for _, verb := range []string{"start", "register"} {
			for _, faulted := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/faulted=%t", row.name, verb, faulted), func(t *testing.T) {
					for changed, outcome := range map[bool]string{false: "refused", true: "failed"} {
						result := install.ServiceResult{
							InstallationID: liID, MayHaveChanged: changed, Faulted: faulted, DescriptorKind: install.ServiceDescriptorCut,
							UpdateOpen: true, UpdateHeld: row.held,
						}
						if row.program {
							result.UpdateProgram = "v0.0.2"
						}
						message, err := json.Marshal(row.message)
						liMust(t, err)
						want := `{"operation":"` + verb + `","outcome":"` + outcome + `","reason":"` + row.reason + `","installation_id":"` + liID + `","message":` + string(message) + "}\n"
						if got := receipt(t, verb, result, install.ServiceReason(row.reason)); got != want {
							t.Errorf("receipt = %s want %s", got, want)
						}
					}
				})
			}
		}
	}
	for reason := range localServiceMessages {
		t.Run("unchanged/"+string(reason), func(t *testing.T) {
			for _, verb := range []string{"start", "register"} {
				for _, faulted := range []bool{false, true} {
					today := install.ServiceResult{InstallationID: liID, Faulted: faulted, DescriptorKind: install.ServiceDescriptorCut}
					want := receipt(t, verb, today, reason)
					other := today
					other.UpdateHeld, other.UpdateProgram = true, "v0.0.2"
					if got := receipt(t, verb, other, reason); got != want {
						t.Errorf("without an open update the receipt is %s want %s", got, want)
					}
					switch reason {
					case install.ServiceUnfinished, install.ServiceBusy, install.ServiceRegisteredUnhealthy:
						continue
					}
					other.UpdateOpen = true
					if got := receipt(t, verb, other, reason); got != want {
						t.Errorf("beside an open update the receipt is %s want %s", got, want)
					}
				}
			}
		})
	}
}

func TestLocalRepairBuildAdvice(t *testing.T) {
	for _, reason := range localRepairReasons() {
		for _, cause := range []install.RepairEntryCause{
			install.RepairCauseNone, install.RepairCauseBusy, install.RepairCauseMaintenance, install.RepairCauseNothing,
			install.RepairCauseBlocked, install.RepairCauseReinstall, install.RepairCauseUnreadable, install.RepairCauseIncomplete,
		} {
			got := localRepairReceiptFor(install.RepairResult{Reason: reason, Entry: install.RepairEntry{Cause: cause}})
			assertLocalNoEarlierBuild(t, "repair", string(reason)+"/"+string(cause), got.Message)
		}
	}
}

func TestLocalServiceDescriptorKindJSON(t *testing.T) {
	want, err := json.Marshal(install.ServiceResult{InstallationID: liID})
	liMust(t, err)
	for _, kind := range []install.ServiceDescriptorKind{install.ServiceDescriptorNone, install.ServiceDescriptorCut} {
		got, err := json.Marshal(install.ServiceResult{InstallationID: liID, DescriptorKind: kind})
		liMust(t, err)
		if !bytes.Equal(got, want) {
			t.Fatal("initial descriptor kind changed the JSON form")
		}
	}
	got, err := json.Marshal(install.ServiceResult{InstallationID: liID, UpdateOpen: true, UpdateHeld: true, UpdateProgram: "v0.0.2"})
	liMust(t, err)
	if !bytes.Equal(got, want) {
		t.Fatal("the open update changed the JSON form")
	}
}
