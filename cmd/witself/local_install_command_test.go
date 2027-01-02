package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/localcell/install"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/store"
	"github.com/witwave-ai/witself/internal/version"
)

const (
	liID           = "lc_abcdefghijklmnop"
	liAccount      = "acc_abcdefghijklmnop"
	liEndpoint     = "http://127.0.0.1:23456"
	liOperator     = "witself_opr_recognizable"
	liAgent        = "witself_agt_recognizable"
	liNoTrust      = "This program holds no production trust root, so it cannot install."
	liTaken        = "Choose another name for --account. If an earlier installation with this name was cut off, witself account forget frees the name."
	liUnavailable  = "The local Witself directory is not private, or its configuration cannot be read."
	liNotSaved     = "The cell is installed, but its sign-in could not be saved. Remove it with witself local remove and this installation ID, then install again."
	liAbsent       = "No local account has this name. If the sign-in was saved under another name, delete it with witself account forget."
	liNoManifest   = "The cell could no longer name its account, so the sign-in was kept. If it was this installation's, delete it with witself account forget."
	liKept         = "The local account was kept: it changed while the removal ran, or it is not this installation's."
	liMismatch     = "The local account cannot be matched to this installation. To remove the installation and keep the account, give --account an unused name."
	liNotCleared   = "The installation is removed, but its sign-in may still be here. Delete it with witself account forget."
	liNotInstalled = "There is no installation at this root. If it was removed and its sign-in is still here, delete that with witself account forget."
	liRetry        = "Nothing was deleted, but the service may already be stopped or unregistered. Run the same command again."
	liFailed       = "The root may hold an unfinished installation, or a finished one without sign-in. Get its ID with witself local status, remove it with witself local remove, then install again. If status says not_installed, no installation was completed; the directory may still hold parts of one. Use another root, or move it aside."
	liRemoveFailed = "Something may already be deleted. Run the same command again."
	liOffline      = "The systemd user manager could not be reached, so removal checked only the unit folders this login searches. A unit registered from a configuration folder this login does not search would stay behind. It cannot start this or another installation. To remove it, run systemctl --user disable witself-cell-" + liID + ".service and delete its unit file."
)

type liFixture struct {
	parent, home, root, dir string
	a                       localCellActions
}

func liMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal("fixture operation failed")
	}
}

func liSetup(t *testing.T) liFixture {
	t.Helper()
	p := t.TempDir()
	f := liFixture{p, filepath.Join(p, ".witself"), filepath.Join(p, "cell"), filepath.Join(p, "set"), localCellAdapter()}
	t.Setenv("WITSELF_HOME", f.home)
	t.Setenv("DSH_HOME", t.TempDir())
	t.Setenv("WITSELF_RUNTIME", "initial")
	liMust(t, os.Mkdir(f.dir, 0700))
	f.a.install = func(_ context.Context, req install.Request) (localInstallResult, error) {
		if req.Root != f.root || req.SetDir != f.dir || !req.Clock.Trusted || req.Clock.Now.Location() != time.UTC || !req.Expiry.Equal(req.Clock.Now.Add(time.Hour).Truncate(time.Microsecond)) || len(req.Roots) != 1 {
			t.Error("installation request differs")
		}
		when := time.Date(2026, 1, 2, 3, 4, 5, 123000000, time.FixedZone("test", 3600))
		return localInstallResult{installationID: liID, accountID: liAccount, realmID: "realm", operatorID: "operator", agentID: "agent",
			admission: when, deadline: when.Add(time.Hour), operatorToken: func() string { return liOperator }, agentToken: func() string { return liAgent }}, nil
	}
	f.a.status = func(_ context.Context, root string) (install.StatusResult, error) {
		if root != f.root {
			t.Error("wrong root")
		}
		return install.StatusResult{InstallationID: liID, State: "stopped", Endpoint: liEndpoint, AccountID: liAccount}, nil
	}
	f.a.remove = func(_ context.Context, req install.RemoveRequest) (install.RemoveResult, error) {
		if req.Root != f.root || req.InstallationID != liID || os.Getenv("WITSELF_RUNTIME") != "local" {
			t.Error("wrong remove request or runtime")
		}
		return install.RemoveResult{AccountID: liAccount}, nil
	}
	return f
}

func (f liFixture) args(verb, name string) []string {
	args := []string{"--root", f.root}
	switch verb {
	case "install":
		return append(args, "--set", f.dir, "--expires-in", "1h", "--account", name)
	case "remove":
		return append(args, "--installation-id", liID, "--account", name)
	}
	return args
}

func liCommand(verb string) localCellCommand {
	switch verb {
	case "install":
		return localInstallCommand
	case "status":
		return localStatusCommand
	default:
		return localRemoveCommand
	}
}

func liReceipt(t *testing.T, code int, out, stderr string, want int) localCellReceipt {
	t.Helper()
	for _, secret := range []string{liOperator, liAgent} {
		if strings.Contains(out+stderr, secret) {
			t.Fatal("credential exposed on command stream")
		}
	}
	if code != want || stderr != "" || strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, "\n") {
		t.Fatalf("expected exit %d, one receipt and no diagnostic, got exit %d", want, code)
	}
	var receipt localCellReceipt
	if json.Unmarshal([]byte(out), &receipt) != nil {
		t.Fatal("invalid receipt")
	}
	fields := strings.Fields("operation outcome reason set_reason installation_id state ready endpoint account account_id realm realm_id operator_id agent agent_id admitted_at sign_in_expires_at sign_in update_operation update_outcome update_reason message")
	decoder := json.NewDecoder(strings.NewReader(out))
	if _, err := decoder.Token(); err != nil {
		t.Fatal("missing JSON object")
	}
	previous := -1
	for decoder.More() {
		key, err := decoder.Token()
		name, ok := key.(string)
		index := slices.Index(fields, name)
		if err != nil || !ok || index <= previous || decoder.Decode(new(json.RawMessage)) != nil {
			t.Fatal("unexpected or out-of-order receipt key")
		}
		previous = index
	}
	raw, err := json.Marshal(receipt)
	if err != nil || string(raw)+"\n" != out {
		t.Fatal("unexpected fields or formatting")
	}
	return receipt
}

func (f liFixture) call(ctx context.Context, t *testing.T, verb, name string, want int) localCellReceipt {
	t.Helper()
	out, stderr, code := capturePlanCLI(t, func() int {
		return liCommand(verb)(ctx, f.args(verb, name), f.a, []trust.PublicKey{{}}, os.Stdout)
	})
	r := liReceipt(t, code, out, stderr, want)
	if r.Operation != verb {
		t.Fatal("wrong operation")
	}
	return r
}

func liExpect(t *testing.T, got, want localCellReceipt) {
	t.Helper()
	if got != want {
		t.Fatalf("receipt differs, expected %s %s %s %s", want.Operation, want.Outcome, want.Reason, want.SignIn)
	}
}

func TestLocalInstallReleased(t *testing.T) {
	f := liSetup(t)
	before := lcaTree(t, f.parent)
	out, stderr, code := capturePlanCLI(t, func() int { return run(append([]string{"local", "install"}, f.args("install", "test")...)) })
	r := liReceipt(t, code, out, stderr, 1)
	want := localCellReceipt{Operation: "install", Outcome: "refused", Reason: "unsupported"}
	if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
		want.Reason, want.SetReason = "set_refused", "set_unreadable"
	}
	liExpect(t, r, want)
	if !maps.Equal(before, lcaTree(t, f.parent)) {
		t.Fatal("release changed home or root parent")
	}
}

func TestLocalInstallReleaseTag(t *testing.T) {
	for _, tc := range []struct{ name, label, tag string }{
		{"1.2.3", "1.2.3", "v1.2.3"},
		{"dev", "dev", ""},
		{"empty", "", "v"},
		{"1.2.3-rc.1", "1.2.3-rc.1", "v1.2.3-rc.1"},
		{"1.2.4-SNAPSHOT-0123abc", "1.2.4-SNAPSHOT-0123abc", "v1.2.4-SNAPSHOT-0123abc"},
		{"v1.2.3", "v1.2.3", "vv1.2.3"},
		{"devel", "devel", "vdevel"},
		{"DEV", "DEV", "vDEV"},
		{"dev_space", "dev ", "vdev "},
		{"1.2.3_space", "1.2.3 ", "v1.2.3 "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := version.Version
			version.Version = tc.label
			t.Cleanup(func() { version.Version = original })
			f := liSetup(t)
			var request install.Request
			var calls int
			f.a.install = func(_ context.Context, req install.Request) (localInstallResult, error) {
				request = req
				calls++
				return localInstallResult{}, &install.Error{Reason: install.Cancelled}
			}
			f.call(t.Context(), t, "install", "test", 1)
			if calls != 1 {
				t.Fatalf("install adapter calls = %d, want 1", calls)
			}
			if request.ReleaseTag != tc.tag {
				t.Fatalf("install request ReleaseTag = %q, want %q", request.ReleaseTag, tc.tag)
			}
		})
	}
}

func TestLocalInstallReleaseStamp(t *testing.T) {
	raw, err := os.ReadFile("../../.goreleaser.yaml")
	if err != nil {
		t.Fatal("cannot read the release build configuration")
	}
	config := strings.ReplaceAll(string(raw), "\r\n", "\n")
	_, builds, ok := strings.Cut("\n"+config, "\nbuilds:\n")
	if !ok {
		t.Fatal("release build configuration is missing builds:")
	}
	_, witself, ok := strings.Cut("\n"+builds, "\n  - id: witself\n")
	if !ok {
		t.Fatal("builds has no witself entry")
	}
	entry, _, ok := strings.Cut(witself, "\n  - id: ")
	if !ok {
		t.Fatal("witself entry has no following build ID")
	}
	const stamp = "      - -X github.com/witwave-ai/witself/internal/version.Version={{ .Version }}"
	if count := strings.Count("\n"+entry+"\n", "\n"+stamp+"\n"); count != 1 {
		t.Fatalf("witself build .Version stamp lines = %d, want 1", count)
	}
	if count := strings.Count(entry, "internal/version.Version="); count != 1 {
		t.Fatalf("witself build version assignments = %d, want 1", count)
	}
}

func TestLocalCellInvocation(t *testing.T) {
	for _, tc := range []struct {
		args string
		want bool
	}{
		{"", false}, {"local", false}, {"local install", true}, {"local install --bad", true}, {"local status --help", true},
		{"local remove --root", true}, {"local repair", true}, {"local checkpoint repair-journal", true}, {"local checkpoint inspect", false},
		{"local checkpoint", false}, {"other install", false}, {"local other", false}, {"install", false},
	} {
		if localCellInvocation(strings.Fields(tc.args)) != tc.want {
			t.Errorf("wrong startup decision for %q", tc.args)
		}
	}
}

func TestLocalInstallUsage(t *testing.T) {
	for _, verb := range []string{"install", "status", "remove"} {
		t.Run(verb, func(t *testing.T) {
			f := liSetup(t)
			before := lcaTree(t, f.parent)
			stdout, help, exit := capturePlanCLI(t, func() int { return run([]string{"local", verb, "--help"}) })
			if exit != 0 || stdout != "" || !strings.Contains(help, "usage: witself local "+verb+" ") {
				t.Fatal("wrong command route")
			}
			args := f.args(verb, "test")
			cases := [][]string{nil, append(slices.Clone(args), "argument"), append(slices.Clone(args), "--trust-root", "bad"), {"--root"}}
			for i := 0; i < len(args); i += 2 {
				cases = append(cases, slices.Delete(slices.Clone(args), i, i+2))
				values := []string{""}
				switch args[i] {
				case "--root", "--set":
					values = append(values, "relative")
				case "--expires-in":
					values = append(values, "0", "-1s", "24h1ns", "bad")
				}
				for _, value := range values {
					bad := slices.Clone(args)
					bad[i+1] = value
					cases = append(cases, bad)
				}
			}
			for _, bad := range append(cases, []string{"--help"}) {
				want := 2
				if slices.Contains(bad, "--help") {
					want = 0
				}
				out, stderr, code := capturePlanCLI(t, func() int { return liCommand(verb)(t.Context(), bad, localCellActions{}, nil, os.Stdout) })
				if code != want || out != "" || stderr == "" {
					t.Fatal("usage or help contract differs")
				}
				if want == 0 && verb == "remove" && (!strings.Contains(stderr, "checkpoints") || !strings.Contains(stderr, "same host and in the same login")) {
					t.Fatal("missing removal warning")
				}
			}
			if !maps.Equal(before, lcaTree(t, f.parent)) || os.Getenv("WITSELF_RUNTIME") != "initial" {
				t.Fatal("usage changed state")
			}
		})
	}
}

func liPrivateParents(t *testing.T, base, relative string) string {
	t.Helper()
	path := base
	parts := strings.Split(relative, "/")
	for _, part := range parts[:len(parts)-1] {
		path = filepath.Join(path, part)
		liMust(t, lcaPrivateDir(path))
	}
	return filepath.Join(path, parts[len(parts)-1])
}

func TestLocalInstallNameFirst(t *testing.T) {
	check := func(t *testing.T, f liFixture, name, reason, message string) {
		t.Helper()
		before := lcaTree(t, f.parent)
		f.a.install = func(context.Context, install.Request) (localInstallResult, error) {
			t.Error("install called before name was free")
			return localInstallResult{}, errors.New("unexpected")
		}
		liExpect(t, f.call(t.Context(), t, "install", name, 1), localCellReceipt{Operation: "install", Outcome: "refused", Reason: reason, Message: message})
		if !maps.Equal(before, lcaTree(t, f.parent)) {
			t.Fatal("name refusal changed files")
		}
	}
	t.Run("invalid", func(t *testing.T) {
		f := liSetup(t)
		f.a.free = nil
		check(t, f, "../bad", "request_invalid", "")
	})
	for _, test := range []string{"bound", "invalid-route"} {
		t.Run(test, func(t *testing.T) {
			f := liSetup(t)
			path := liPrivateParents(t, f.parent, ".witself/config.json")
			if test == "bound" {
				liMust(t, lcaPrivateFile(path, []byte(`{"accounts":{"test":{"id":"old"}}}`)))
				check(t, f, "test", "name_taken", liTaken)
			} else {
				liMust(t, lcaPrivateFile(path, []byte(`{"accounts":{"other":{"route":{"kind":"bad"}}}}`)))
				check(t, f, "test", "sign_in_unavailable", liUnavailable)
			}
		})
	}
	for _, rel := range []string{"test.token", "test/owner.token", "test/agents/a.token", "test/realms/default/agents/default.token", "test/realms/another/agents/a.token", "test/realms/x/agents/.account-token-1.tmp"} {
		for _, kind := range []string{"file", "link"} {
			if kind == "link" && runtime.GOOS == "windows" {
				continue
			}
			t.Run(rel+"/"+kind, func(t *testing.T) {
				f := liSetup(t)
				path := liPrivateParents(t, f.parent, ".witself/tokens/accounts/"+rel)
				if kind == "file" {
					liMust(t, lcaPrivateFile(path, nil))
				} else {
					liMust(t, os.Symlink("missing", path))
				}
				check(t, f, "test", "name_taken", liTaken)
			})
		}
	}
	if runtime.GOOS == "windows" {
		return
	}
	for _, rel := range []string{"", "journal", "journal/account-provision", "tokens", "tokens/accounts", "tokens/accounts/test", "tokens/accounts/test/realms", "tokens/accounts/test/realms/default", "tokens/accounts/test/realms/default/agents"} {
		for _, kind := range []string{"public", "link"} {
			t.Run(kind+"/"+rel, func(t *testing.T) {
				f := liSetup(t)
				path := filepath.Join(f.home, rel)
				liMust(t, os.MkdirAll(filepath.Dir(path), 0700))
				if kind == "public" {
					liMust(t, os.Mkdir(path, 0700))
					liMust(t, os.Chmod(path, 0755))
				} else {
					liMust(t, os.Symlink(f.dir, path))
				}
				check(t, f, "test", "sign_in_unavailable", liUnavailable)
			})
		}
	}
}

func TestLocalInstallReasons(t *testing.T) {
	for _, tc := range []struct {
		reason  install.Reason
		set     trust.Reason
		message string
		tooLong bool
	}{
		{install.Unsupported, "", "", false}, {install.RequestInvalid, "", "", false},
		{install.RequestInvalid, "", "The installation path is too long: it can have at most 86 bytes after links are resolved.", true},
		{install.SetRefused, trust.ReasonNoTrustRoot, liNoTrust, false},
		{install.SetRefused, install.SetUnreadable, "", false}, {install.SetRefused, trust.ReasonRoles, "", false},
		{install.ArchiveRefused, "", "", false}, {install.PrerequisiteMissing, "", "", false},
		{install.AlreadyInstalled, "", "This root already holds an installation. If another witself local install is still running, wait until it ends. If nobody can sign in, get the ID with witself local status, remove it with witself local remove, then install again.", false},
		{install.Unreadable, "", "This root cannot be used. It must be absent, or an empty directory that you own with mode 0700, and not a link. If it has content, it may still hold an installation, so do not delete it before you know what it is. If an earlier installation of this path was interrupted before it printed an ID, and no installer is running, move this directory aside and install again.", false},
		{install.Unfinished, "", "An earlier installation or removal did not finish, or one is still running. If none is running, get its ID with witself local status, remove it with witself local remove, then install again.", false},
		{install.Busy, "", "", false}, {install.Cancelled, "", "", false}, {install.Failed, "", liFailed, false},
	} {
		t.Run("install/"+string(tc.reason), func(t *testing.T) {
			f := liSetup(t)
			before := lcaTree(t, f.parent)
			f.a.install = func(context.Context, install.Request) (localInstallResult, error) {
				return localInstallResult{}, &install.Error{Reason: tc.reason, SetReason: tc.set, RootTooLong: tc.tooLong}
			}
			outcome := "refused"
			if tc.reason == install.Failed {
				outcome = "failed"
			}
			liExpect(t, f.call(t.Context(), t, "install", "test", 1), localCellReceipt{Operation: "install", Outcome: outcome, Reason: string(tc.reason), SetReason: string(tc.set), Message: tc.message})
			if !maps.Equal(before, lcaTree(t, f.parent)) {
				t.Fatal("installation refusal changed the root or home")
			}
		})
	}
	// Every reason of the set check is a refusal with its own word. A forgotten
	// one would tell the user that a root may hold an unfinished installation.
	source, err := os.ReadFile(filepath.Join("..", "..", "internal", "localcell", "trust", "types.go"))
	liMust(t, err)
	words := regexp.MustCompile(`(?m)^\tReason\w+\s+Reason = "(\w+)"`).FindAllSubmatch(source, -1)
	if len(words) < 39 {
		t.Fatal("cannot list the reasons of the set check")
	}
	for _, word := range words {
		reason := trust.Reason(word[1])
		if reason == trust.ReasonAccepted || reason == trust.ReasonNoTrustRoot {
			continue
		}
		t.Run("set/"+string(reason), func(t *testing.T) {
			f := liSetup(t)
			f.a.install = func(context.Context, install.Request) (localInstallResult, error) {
				return localInstallResult{}, &install.Error{Reason: install.SetRefused, SetReason: reason}
			}
			liExpect(t, f.call(t.Context(), t, "install", "test", 1), localCellReceipt{Operation: "install", Outcome: "refused", Reason: "set_refused", SetReason: string(reason)})
		})
	}
	for _, reason := range []install.StatusReason{install.StatusUnsupported, install.StatusRequestInvalid, install.StatusNotInstalled, install.StatusUnreadable, install.StatusCancelled} {
		for _, verb := range []string{"status", "remove"} {
			t.Run(verb+"/status/"+string(reason), func(t *testing.T) {
				f := liSetup(t)
				f.a.status = func(context.Context, string) (install.StatusResult, error) { return install.StatusResult{}, reason }
				f.a.remove = nil
				want := localCellReceipt{Operation: verb, Outcome: "refused", Reason: string(reason)}
				if reason == install.StatusNotInstalled && verb == "remove" {
					want.Message = liNotInstalled
				}
				liExpect(t, f.call(t.Context(), t, verb, "test", 1), want)
				if os.Getenv("WITSELF_RUNTIME") != "initial" {
					t.Fatal("runtime changed before removal")
				}
			})
		}
	}
	for _, reason := range []install.RemoveReason{install.RemoveUnsupported, install.RemoveRequestInvalid, install.RemoveNotInstalled, install.RemoveOtherInstallation, install.RemoveForeignContent, install.RemoveUnreadable, install.RemoveUnfinished, install.RemoveManagerUnavailable, install.RemoveBindingUnreadable, install.RemoveServiceConflict, install.RemoveBusy, install.RemoveCancelled, install.RemoveFailed} {
		t.Run("remove/"+string(reason), func(t *testing.T) {
			f := liSetup(t)
			liSave(t, "test")
			before := lcaTree(t, f.parent)
			f.a.remove = func(context.Context, install.RemoveRequest) (install.RemoveResult, error) {
				return install.RemoveResult{}, reason
			}
			want := localCellReceipt{Operation: "remove", Outcome: "refused", Reason: string(reason)}
			switch reason {
			case install.RemoveNotInstalled:
				want.Message = liNotInstalled
			case install.RemoveManagerUnavailable:
				want.Message = "The systemd user manager of this login cannot be reached, and a unit for this installation may exist. Run the removal from a login where systemctl --user show --property=Version works."
			case install.RemoveUnfinished:
				want.Message = "Another operation on this cell did not finish, so nothing was removed."
			case install.RemoveBindingUnreadable:
				want.Message = liBindingUnreadable
			case install.RemoveBusy, install.RemoveCancelled:
				want.Outcome, want.Message = "failed", liRetry
			case install.RemoveFailed:
				want.Outcome, want.Message = "failed", liRemoveFailed
			}
			liExpect(t, f.call(t.Context(), t, "remove", "test", 1), want)
			if !maps.Equal(before, lcaTree(t, f.parent)) {
				t.Fatal("unsuccessful remove changed sign-in")
			}
		})
	}
	for _, state := range []string{"stopped", "busy", "unfinished", "interrupted", "faulted", "running", "partial"} {
		t.Run("status/"+state, func(t *testing.T) {
			f := liSetup(t)
			ready := state == "running"
			endpoint := liEndpoint
			if state == "unfinished" {
				endpoint = ""
			}
			f.a.status = func(context.Context, string) (install.StatusResult, error) {
				return install.StatusResult{State: state, Ready: ready, Endpoint: endpoint, InstallationID: liID, AccountID: liAccount}, nil
			}
			r := f.call(t.Context(), t, "status", "", 0)
			if r.Ready == nil || *r.Ready != ready {
				t.Fatal("readiness missing or wrong")
			}
			// Only a fault has advice. Every other state keeps its receipt.
			want := localCellReceipt{Operation: "status", Outcome: "succeeded", Ready: r.Ready, State: state, InstallationID: liID, Endpoint: endpoint}
			if state == "faulted" {
				want.Message = localFaultAdvice(install.RepairSupported)
			}
			liExpect(t, r, want)
		})
	}
}

// liStatusLine gives the one printed line without reading it.
func (f liFixture) liStatusLine(t *testing.T, want int) string {
	t.Helper()
	out, stderr, code := capturePlanCLI(t, func() int { return localStatusCommand(t.Context(), f.args("status", ""), f.a, nil, os.Stdout) })
	if code != want || stderr != "" {
		t.Fatalf("expected exit %d and no diagnostic, got exit %d", want, code)
	}
	return out
}

// No shipped program asks for the last update, so its line has the bytes that
// it always had. An answer without words adds none either.
func TestLocalStatusWithoutUpdate(t *testing.T) {
	if localCellAdapter().updateStatus != nil {
		t.Fatal("the shipped status asks for the last update")
	}
	for _, tc := range []struct {
		name string
		s    install.StatusResult
		err  error
		exit int
		line string
	}{
		{"running", install.StatusResult{InstallationID: liID, AccountID: liAccount, State: "running", Ready: true, Endpoint: liEndpoint}, nil, 0,
			`{"operation":"status","outcome":"succeeded","installation_id":"lc_abcdefghijklmnop","state":"running","ready":true,"endpoint":"http://127.0.0.1:23456"}`},
		{"unreadable", install.StatusResult{}, install.StatusUnreadable, 1,
			`{"operation":"status","outcome":"refused","reason":"unreadable"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := liSetup(t)
			f.a.status = func(context.Context, string) (install.StatusResult, error) { return tc.s, tc.err }
			if got := f.liStatusLine(t, tc.exit); got != tc.line+"\n" {
				t.Errorf("without the member the line is %s", got)
			}
			calls := 0
			f.a.updateStatus = func(context.Context, string, string, bool) localStatusUpdate { calls++; return localStatusUpdate{} }
			if got := f.liStatusLine(t, tc.exit); got != tc.line+"\n" || calls != 1 {
				t.Errorf("after %d answers without words the line is %s", calls, got)
			}
		})
	}
}

func TestLocalStatusUpdate(t *testing.T) {
	const message = "What stands. What comes next."
	last := localStatusUpdate{operation: "update_one", outcome: "unfinished", reason: "busy", message: message}
	for _, tc := range []struct {
		name         string
		s            install.StatusResult
		err          error
		last         localStatusUpdate
		asked        bool // With the ID and the word of s.
		busy         bool
		outcome      string
		reason, note string
		exit         int
	}{
		{"stopped", install.StatusResult{InstallationID: liID, State: "stopped"}, nil, last, true, false, "succeeded", "", message, 0},
		{"busy", install.StatusResult{InstallationID: liID, State: "busy"}, nil, last, true, true, "succeeded", "", message, 0},
		{"unfinished", install.StatusResult{InstallationID: liID, State: "unfinished"}, nil, last, true, false, "succeeded", "", message, 0},
		{"running", install.StatusResult{InstallationID: liID, State: "running"}, nil, localStatusUpdate{operation: "update_one", outcome: "updated"}, true, false, "succeeded", "", "", 0},
		{"faulted", install.StatusResult{InstallationID: liID, State: "faulted"}, nil, last, true, false, "succeeded", "", localFaultAdvice(install.RepairSupported) + " " + message, 0},
		{"unreadable", install.StatusResult{}, install.StatusUnreadable, last, true, false, "refused", "unreadable", message, 1},
		{"not_installed", install.StatusResult{}, install.StatusNotInstalled, last, false, false, "refused", "not_installed", "", 1},
		{"unsupported", install.StatusResult{}, install.StatusUnsupported, last, false, false, "refused", "unsupported", "", 1},
		{"request_invalid", install.StatusResult{}, install.StatusRequestInvalid, last, false, false, "refused", "request_invalid", "", 1},
		{"cancelled", install.StatusResult{}, install.StatusCancelled, last, false, false, "refused", "cancelled", "", 1},
		{"foreign_error", install.StatusResult{}, errors.New("foreign"), last, false, false, "failed", "failed", "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := liSetup(t)
			f.a.status = func(context.Context, string) (install.StatusResult, error) { return tc.s, tc.err }
			calls := 0
			f.a.updateStatus = func(ctx context.Context, root, installation string, busy bool) localStatusUpdate {
				calls++
				if ctx != t.Context() || root != f.root || installation != tc.s.InstallationID || busy != tc.busy {
					t.Errorf("asked with the ID %q and busy %t, want %q and %t and this root", installation, busy, tc.s.InstallationID, tc.busy)
				}
				return tc.last
			}
			got := f.call(t.Context(), t, "status", "", tc.exit)
			want := localCellReceipt{Operation: "status", Outcome: tc.outcome, Reason: tc.reason, InstallationID: tc.s.InstallationID, State: tc.s.State, Message: tc.note}
			if tc.err == nil {
				if got.Ready == nil || *got.Ready {
					t.Fatal("readiness missing or wrong")
				}
				want.Ready = got.Ready
			}
			wantCalls := 0
			if tc.asked {
				wantCalls = 1
				want.UpdateOperation, want.UpdateOutcome, want.UpdateReason = tc.last.operation, tc.last.outcome, tc.last.reason
			}
			if calls != wantCalls {
				t.Errorf("asked %d times, want %d", calls, wantCalls)
			}
			liExpect(t, got, want)
		})
	}
}

// The two tokens look alike to the compiler. Swapping them would lose both.
func TestLocalInstalledResult(t *testing.T) {
	secret := func(value string) (token install.Token) {
		field := reflect.ValueOf(&token).Elem().Field(0)
		reflect.NewAt(field.Type(), field.Addr().UnsafePointer()).Elem().Set(reflect.ValueOf(&value))
		return token
	}
	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	got := localInstalled(install.Result{
		InstallationID: "installation", AccountID: "account", RealmID: "realm", OperatorID: "operator", AgentID: "agent",
		Window:        store.InstallationWindow{Admission: when, Deadline: when.Add(time.Hour)},
		OperatorToken: secret(liOperator), AgentToken: secret(liAgent),
	})
	if got.installationID != "installation" || got.accountID != "account" || got.realmID != "realm" || got.operatorID != "operator" || got.agentID != "agent" ||
		!got.admission.Equal(when) || !got.deadline.Equal(when.Add(time.Hour)) || got.operatorToken() != liOperator || got.agentToken() != liAgent {
		t.Fatal("the result of the installation was mixed up")
	}
}

type liFull struct{}

func (liFull) Write([]byte) (int, error) { return 0, errors.New("no space") }

func TestLocalInstallLimits(t *testing.T) {
	f := liSetup(t)
	original := f.a.install
	f.a.install = func(ctx context.Context, req install.Request) (localInstallResult, error) {
		if !req.Expiry.Equal(req.Clock.Now.Add(24 * time.Hour).Truncate(time.Microsecond)) {
			t.Error("the longest lifetime was changed")
		}
		req.Expiry = req.Clock.Now.Add(time.Hour).Truncate(time.Microsecond)
		return original(ctx, req)
	}
	args := f.args("install", "test")
	args[slices.Index(args, "1h")] = "24h"
	if code := localInstallCommand(t.Context(), args, f.a, []trust.PublicKey{{}}, liFull{}); code != 1 {
		t.Fatal("a lost receipt was reported as success")
	}
	liConnected(t)
}

func TestLocalInstallTokensStayInside(t *testing.T) {
	for _, step := range []string{"free", "install", "reason", "set", "status", "id", "save", "success", "load", "remove", "delete", "observe"} {
		t.Run(step, func(t *testing.T) {
			f := liSetup(t)
			secret := liOperator + " " + liAgent
			err := errors.New(secret)
			verb, code := "install", 1
			reveals := 0
			original := f.a.install
			f.a.install = func(ctx context.Context, req install.Request) (localInstallResult, error) {
				got, e := original(ctx, req)
				got.operatorToken = func() string { reveals++; return liOperator }
				got.agentToken = func() string { reveals++; return liAgent }
				switch step {
				case "install":
					e = err
				case "reason":
					e = &install.Error{Reason: install.Reason(secret)}
				case "set":
					e = &install.Error{Reason: install.SetRefused, SetReason: trust.Reason(secret)}
				}
				return got, e
			}
			switch step {
			case "free":
				f.a.free = func(string) error { return err }
			case "observe", "status":
				if step == "observe" {
					verb = "status"
				}
				f.a.status = func(context.Context, string) (install.StatusResult, error) { return install.StatusResult{}, err }
			case "id":
				f.a.status = func(context.Context, string) (install.StatusResult, error) {
					return install.StatusResult{InstallationID: "other"}, nil
				}
			case "save":
				f.a.save = func(context.Context, string, local.Account, string, string) error { return err }
			case "success":
				code = 0
			case "load":
				verb = "remove"
				f.a.load = func() (*local.Config, error) { return nil, err }
			case "remove":
				verb = "remove"
				f.a.remove = func(context.Context, install.RemoveRequest) (install.RemoveResult, error) {
					return install.RemoveResult{}, err
				}
			case "delete":
				verb = "remove"
				liSave(t, "test")
				f.a.deleteIf = func(string, func(local.Account) bool) error { return err }
			}
			r := f.call(t.Context(), t, verb, "test", code)
			wantReveals := 0
			if step == "save" || step == "success" {
				wantReveals = 2
			}
			if reveals != wantReveals {
				t.Fatal("tokens revealed outside save")
			}
			switch step {
			case "success":
				liExpect(t, r, localCellReceipt{Operation: "install", Outcome: "succeeded", InstallationID: liID, Endpoint: liEndpoint, Account: "test", AccountID: liAccount, Realm: "default", RealmID: "realm", OperatorID: "operator", Agent: "default", AgentID: "agent", AdmittedAt: "2026-01-02T02:04:05.123Z", SignInExpiresAt: "2026-01-02T03:04:05.123Z"})
			case "status", "save", "id":
				liExpect(t, r, localCellReceipt{Operation: "install", Outcome: "failed", Reason: "sign_in_not_saved", InstallationID: liID, Message: liNotSaved})
			case "install", "reason", "set", "observe", "remove":
				if r.Outcome != "failed" || r.Reason != "failed" {
					t.Fatal("unknown error did not fail closed")
				}
			}
		})
	}
}

func TestLocalInstallSignal(t *testing.T) {
	if os.Getenv("WITSELF_TEST_INSTALL_SIGNAL") == "child" {
		f := liSetup(t)
		self, err := os.FindProcess(os.Getpid())
		liMust(t, err)
		stop := map[string]os.Signal{"interrupt": os.Interrupt, "terminate": syscall.SIGTERM, "hangup": syscall.SIGHUP}[os.Getenv("WITSELF_TEST_INSTALL_STOP")]
		code := runLocalCell(func(ctx context.Context, args []string, _ localCellActions, _ []trust.PublicKey, _ io.Writer) int {
			original, save := f.a.install, f.a.save
			f.a.install = func(ctx context.Context, req install.Request) (localInstallResult, error) {
				liMust(t, self.Signal(stop))
				select {
				case <-ctx.Done():
				case <-time.After(5 * time.Second):
					t.Fatal("signal did not cancel install")
				}
				return original(ctx, req)
			}
			f.a.save = func(ctx context.Context, name string, account local.Account, op, agent string) error {
				liMust(t, self.Signal(stop))
				time.Sleep(100 * time.Millisecond)
				return save(ctx, name, account, op, agent)
			}
			return localInstallCommand(ctx, args, f.a, []trust.PublicKey{{}}, io.Discard)
		}, f.args("install", "test"))
		if code != 0 {
			t.Fatal("sign-in did not finish after second signal")
		}
		liConnected(t)
		return
	}
	for _, stage := range []string{"install", "status", "save"} {
		t.Run(stage, func(t *testing.T) {
			f := liSetup(t)
			parent, cancel := context.WithCancel(t.Context())
			defer cancel()
			original, status, save := f.a.install, f.a.status, f.a.save
			f.a.install = func(ctx context.Context, req install.Request) (localInstallResult, error) {
				if stage == "install" {
					cancel()
				}
				return original(ctx, req)
			}
			f.a.status = func(ctx context.Context, root string) (install.StatusResult, error) {
				if stage == "status" {
					cancel()
				}
				if ctx.Err() != nil {
					t.Error("status saw cancelled context")
				}
				return status(ctx, root)
			}
			f.a.save = func(ctx context.Context, name string, account local.Account, op, agent string) error {
				if stage == "save" {
					cancel()
				}
				if ctx.Err() != nil {
					t.Error("save saw cancelled context")
				}
				return save(ctx, name, account, op, agent)
			}
			f.call(parent, t, "install", "test", 0)
			liConnected(t)
		})
	}
	if runtime.GOOS != "windows" {
		for _, stop := range []string{"interrupt", "terminate", "hangup"} {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestLocalInstallSignal$", "-test.timeout=15s")
			cmd.Env = append(os.Environ(), "WITSELF_TEST_INSTALL_SIGNAL=child", "WITSELF_TEST_INSTALL_STOP="+stop)
			if cmd.Run() != nil {
				t.Errorf("child did not survive two signals (%s) through save", stop)
			}
		}
	}
}

func liConnected(t *testing.T) {
	t.Helper()
	old := connectionLocate
	connectionLocate = func(context.Context, string, string) (string, string, error) {
		t.Fatal("local sign-in used directory lookup")
		return "", "", nil
	}
	defer func() { connectionLocate = old }()
	ep, op, err := connect(t.Context(), "test", "", "")
	if err != nil || ep != liEndpoint || op != liOperator {
		t.Fatal("operator connection differs")
	}
	conn, err := connectAgent(t.Context(), "test", "default", "default", "", "")
	if err != nil || conn.Endpoint != liEndpoint || conn.Token != liAgent || conn.AccountID != liAccount {
		t.Fatal("agent connection differs")
	}
}

func TestLocalInstallSignInWorks(t *testing.T) {
	f := liSetup(t)
	f.call(t.Context(), t, "install", "test", 0)
	liConnected(t)
}

func liSave(t *testing.T, name string) {
	t.Helper()
	liMust(t, local.SaveLocalSignIn(name, local.Account{ID: liAccount, Route: &local.Route{Kind: "local", Endpoint: liEndpoint}}, liOperator, liAgent))
}

func TestLocalInstallSaveFails(t *testing.T) {
	for _, taken := range []bool{false, true} {
		f := liSetup(t)
		remove := f.a.remove
		f.a.remove = nil
		f.a.save = func(context.Context, string, local.Account, string, string) error { return errors.New(liOperator) }
		got := f.call(t.Context(), t, "install", "test", 1)
		liExpect(t, got, localCellReceipt{Operation: "install", Outcome: "failed", Reason: "sign_in_not_saved", InstallationID: liID, Message: liNotSaved})
		name := "test"
		if taken {
			liMust(t, local.Save(name, local.Account{ID: "another"}, liOperator))
			liExpect(t, f.call(t.Context(), t, "remove", name, 1), localCellReceipt{Operation: "remove", Outcome: "refused", Reason: "account_mismatch", Message: liMismatch})
			name = "unused"
		}
		f.a.remove = remove
		liExpect(t, f.call(t.Context(), t, "remove", name, 0), localCellReceipt{Operation: "remove", Outcome: "succeeded", SignIn: "absent", Message: liAbsent})
	}
}

func TestLocalRemoveUnfinishedReusedPort(t *testing.T) {
	const name = "kept"
	const unfinishedID = "lc_ponmlkjihgfedcba"
	installed := liSetup(t)
	unfinished := installed
	unfinished.root = filepath.Join(installed.parent, "unfinished")

	// The first manifest reserves a port but has no provisioned account.
	var manifest install.StatusResult
	unfinished.a.install = func(_ context.Context, req install.Request) (localInstallResult, error) {
		if req.Root != unfinished.root {
			t.Fatal("wrong installation root")
		}
		manifest = install.StatusResult{InstallationID: unfinishedID, State: "unfinished", Endpoint: liEndpoint}
		return localInstallResult{}, &install.Error{Reason: install.Failed}
	}
	liExpect(t, unfinished.call(t.Context(), t, "install", name, 1),
		localCellReceipt{Operation: "install", Outcome: "failed", Reason: "failed", Message: liFailed})
	liMust(t, local.LocalSignInFree(name))

	// A different root can now take both the name and the port.
	saved := installed.call(t.Context(), t, "install", name, 0)
	if saved.InstallationID == manifest.InstallationID || saved.Endpoint != manifest.Endpoint || saved.AccountID != liAccount {
		t.Fatal("expected a different installation on the same port")
	}
	_, account, operator, err := local.Resolve(name)
	if err != nil || account.ID != saved.AccountID || account.Route == nil || account.Route.Endpoint != saved.Endpoint || operator != liOperator {
		t.Fatal("missing binding or operator sign-in")
	}
	agent, _, err := local.ReadAgentToken(name, "default", "default")
	if err != nil || agent != liAgent {
		t.Fatal("missing default agent sign-in")
	}
	before := lcaTree(t, installed.home)

	unfinished.a.status = func(_ context.Context, root string) (install.StatusResult, error) {
		if root != unfinished.root {
			t.Fatal("wrong status root")
		}
		return manifest, nil
	}
	removed := 0
	unfinished.a.remove = func(_ context.Context, req install.RemoveRequest) (install.RemoveResult, error) {
		if req.Root != unfinished.root || req.InstallationID != manifest.InstallationID {
			t.Fatal("wrong installation removed")
		}
		removed++
		return install.RemoveResult{}, nil
	}
	args := []string{"--root", unfinished.root, "--installation-id", unfinishedID, "--account", name}
	out, stderr, code := capturePlanCLI(t, func() int {
		return localRemoveCommand(t.Context(), args, unfinished.a, nil, os.Stdout)
	})
	got := liReceipt(t, code, out, stderr, 0)
	if removed != 1 {
		t.Fatal("expected one removal of the unfinished installation")
	}
	if !maps.Equal(before, lcaTree(t, installed.home)) {
		t.Fatal("removing the unfinished installation changed the saved binding or credentials")
	}
	liExpect(t, got, localCellReceipt{Operation: "remove", Outcome: "succeeded", SignIn: "kept", Message: liNoManifest})
}

func TestLocalRemoveInstalledSignIn(t *testing.T) {
	for _, tc := range []struct {
		name, statusID, resultID, signIn, message string
	}{
		{"before-first-start", "", "", "kept", liNoManifest},
		{"after-first-start", liAccount, liAccount, "cleared", ""},
		{"id-from-removal", "", liAccount, "cleared", ""},
		{"other-id-from-removal", "", "another", "kept", liKept},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := liSetup(t)
			// Provisioning returns the ID before the first start records it.
			status := install.StatusResult{InstallationID: liID, State: "stopped", Endpoint: liEndpoint}
			f.a.status = func(context.Context, string) (install.StatusResult, error) { return status, nil }
			saved := f.call(t.Context(), t, "install", "test", 0)
			if saved.AccountID != liAccount {
				t.Fatal("missing provisioned account")
			}
			liConnected(t)
			before := lcaTree(t, f.home)
			status.AccountID = tc.statusID
			f.a.remove = func(context.Context, install.RemoveRequest) (install.RemoveResult, error) {
				return install.RemoveResult{AccountID: tc.resultID}, nil
			}
			got := f.call(t.Context(), t, "remove", "test", 0)
			liExpect(t, got, localCellReceipt{Operation: "remove", Outcome: "succeeded", SignIn: tc.signIn, Message: tc.message})
			if tc.signIn == "cleared" {
				liMust(t, local.LocalSignInFree("test"))
			} else if !maps.Equal(before, lcaTree(t, f.home)) {
				t.Fatal("kept sign-in changed")
			}
		})
	}
}

func TestLocalRemove(t *testing.T) {
	for _, test := range []string{"invalid", "read", "wrong-id", "hosted", "other-account", "other-endpoint", "missing", "cancelled",
		"clear", "clear-empty-result", "clear-moved-port", "clear-endpoint", "absent", "no-manifest", "changed", "appeared", "changed-id", "read-again", "delete",
		"offline", "offline-no-manifest", "offline-read-again"} {
		t.Run(test, func(t *testing.T) {
			f := liSetup(t)
			name := "test"
			liSave(t, "other")
			other := filepath.Join(f.home, "tokens", "accounts", "other")
			unrelated := lcaTree(t, other)
			switch test {
			case "hosted":
				liMust(t, local.Save(name, local.Account{ID: liAccount}, liOperator))
			case "absent", "appeared":
			default:
				liSave(t, name)
			}
			before := lcaTree(t, f.parent)
			want := localCellReceipt{Operation: "remove", Outcome: "succeeded", SignIn: "cleared"}
			refuse := func(reason, message string) {
				want = localCellReceipt{Operation: "remove", Outcome: "refused", Reason: reason, Message: message}
			}
			result := install.RemoveResult{AccountID: liAccount}
			status := install.StatusResult{InstallationID: liID, AccountID: liAccount, Endpoint: liEndpoint}
			var statusErr error
			switch test {
			case "invalid":
				name = "BAD"
				refuse("request_invalid", "")
			case "read":
				refuse("sign_in_unavailable", liUnavailable)
			case "wrong-id":
				status.InstallationID = "other"
				refuse("other_installation", "")
			case "hosted":
				refuse("account_mismatch", liMismatch)
			case "other-account":
				status.AccountID = "different"
				refuse("account_mismatch", liMismatch)
			case "other-endpoint":
				status.AccountID, status.Endpoint = "", "http://127.0.0.1:4321"
				refuse("account_mismatch", liMismatch)
			case "missing":
				statusErr = install.StatusNotInstalled
				refuse("not_installed", liNotInstalled)
			case "cancelled":
				statusErr = install.StatusCancelled
				refuse("cancelled", "")
			case "clear-empty-result":
				result.AccountID = ""
			case "clear-moved-port":
				status.Endpoint = "http://127.0.0.1:1234"
			case "clear-endpoint":
				status.AccountID, result.AccountID = "", ""
				want.SignIn, want.Message = "kept", liNoManifest
			case "absent":
				want.SignIn, want.Message = "absent", liAbsent
			case "no-manifest":
				status.AccountID, status.Endpoint, result.AccountID = "", "", ""
				want.SignIn, want.Message = "kept", liNoManifest
			case "changed", "appeared", "changed-id":
				if test == "changed-id" {
					result.AccountID = "another"
				}
				want.SignIn, want.Message = "kept", liKept
			case "read-again", "delete":
				want = localCellReceipt{Operation: "remove", Outcome: "failed", Reason: "sign_in_not_cleared", Message: liNotCleared}
			case "offline":
				result.Offline = true
				want.Message = liOffline
			case "offline-no-manifest":
				result.Offline = true
				status.AccountID, status.Endpoint, result.AccountID = "", "", ""
				want.SignIn, want.Message = "kept", liNoManifest+" "+liOffline
			case "offline-read-again":
				result.Offline = true
				want = localCellReceipt{Operation: "remove", Outcome: "failed", Reason: "sign_in_not_cleared", Message: liNotCleared + " " + liOffline}
			}
			loads, removes := 0, 0
			f.a.load = func() (*local.Config, error) {
				loads++
				if loads == 1 && os.Getenv("WITSELF_RUNTIME") != "initial" {
					t.Error("runtime changed before load")
				}
				if test == "invalid" {
					t.Error("invalid name reached load")
				}
				if test == "read" || (test == "read-again" || test == "offline-read-again") && loads == 2 {
					return nil, errors.New(liAgent)
				}
				return local.Load()
			}
			f.a.status = func(context.Context, string) (install.StatusResult, error) {
				if loads != 1 || os.Getenv("WITSELF_RUNTIME") != "initial" {
					t.Error("status called out of order")
				}
				return status, statusErr
			}
			f.a.remove = func(_ context.Context, req install.RemoveRequest) (install.RemoveResult, error) {
				removes++
				if req.InstallationID != liID || req.Root != f.root || os.Getenv("WITSELF_RUNTIME") != "local" {
					t.Error("remove did not receive ID, root and local runtime")
				}
				if test == "changed" {
					liMust(t, local.SetRoute(name, &local.Route{Kind: "local", Endpoint: "http://127.0.0.1:3456"}))
				}
				if test == "appeared" {
					liSave(t, name)
				}
				return result, nil
			}
			if test == "delete" {
				f.a.deleteIf = func(string, func(local.Account) bool) error { return errors.New(liOperator) }
			}
			code := 1
			if want.Outcome == "succeeded" {
				code = 0
			}
			got := f.call(t.Context(), t, "remove", name, code)
			liExpect(t, got, want)
			if want.Outcome == "refused" {
				if removes != 0 || os.Getenv("WITSELF_RUNTIME") != "initial" || !maps.Equal(before, lcaTree(t, f.parent)) {
					t.Fatal("refusal changed state or ran remove")
				}
				return
			}
			if removes != 1 {
				t.Fatal("expected one removal")
			}
			wantLoads := 2
			if test == "no-manifest" || test == "clear-endpoint" || test == "offline-no-manifest" {
				wantLoads = 1
			}
			if loads != wantLoads {
				t.Fatal("wrong number of binding reads")
			}
			if !maps.Equal(unrelated, lcaTree(t, other)) {
				t.Fatal("unrelated tokens changed")
			}
			cfg, err := local.Load()
			liMust(t, err)
			if cfg.Accounts["other"].ID != liAccount {
				t.Fatal("unrelated binding changed")
			}
			_, exists := cfg.Accounts[name]
			if want.SignIn == "cleared" || want.SignIn == "absent" {
				if exists {
					t.Fatal("binding remains")
				}
				if _, err := os.Lstat(filepath.Join(f.home, "tokens", "accounts", name)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("account directory remains")
				}
			} else if !exists || !local.AgentTokensLeft(name) {
				t.Fatal("kept sign-in lost")
			}
		})
	}
}

// The answers of a removal that has to stop programs without their host.
const (
	liProcessRunning    = "A process of this installation is still running. Start it with witself local start, stop it with Ctrl-C, then remove it."
	liManagerCanStop    = "A process of this installation is still running. Start it with witself local start, stop it with Ctrl-C, then remove it. If it cannot be started, run the removal from a login where the systemd user manager is available."
	liBindingRepair     = "PostgreSQL of this installation may still be running. The record binding.json is missing or damaged. It is one of the records removal uses to choose the programs that stop PostgreSQL. Nothing was changed. Run witself local repair, then run this command again. If this command then says the same, make sure that the PostgreSQL process is this installation's, end it by hand, and then run this command again."
	liBindingByHand     = "PostgreSQL of this installation may still be running. The record binding.json is missing or damaged. It is one of the records removal uses to choose the programs that stop PostgreSQL. Nothing was changed. Make sure that the PostgreSQL process is this installation's, end it by hand, and then run this command again."
	liBindingUnreadable = "The installation's record binding.json in the folder service is not a private file of this user, or it could not be read. Nothing was changed. Run this command again. If it says the same, remove the name binding.json by hand, and then run this command again."
)

// Each busy refusal names what removal saw, and only a verified process with a
// free host lock gets the start-then-Ctrl-C advice.
func TestLocalRemoveBusyAdvice(t *testing.T) {
	unusable := liBindingByHand
	if install.RepairSupported {
		unusable = liBindingRepair
	}
	for _, row := range []struct {
		name    string
		result  install.RemoveResult
		message string
	}{
		{"running", install.RemoveResult{HostRunning: true}, "This installation is running. Stop it with Ctrl-C in its terminal or through its service manager before removing it."},
		{"lock", install.RemoveResult{HostLockMissing: true}, "The host lock file is missing. Retry removal from a login where the systemd user manager is available."},
		{"record-lock", install.RemoveResult{RecordLockMissing: true}, "The host lock file is missing and the service descriptor is gone, so removal cannot rule out a running host. Nothing was deleted."},
		{"verified", install.RemoveResult{ProcessRunning: true}, "A process of this installation is still running. Start it with witself local start, stop it with Ctrl-C, then remove it."},
		{"manager", install.RemoveResult{ProcessRunning: true, ManagerCanStop: true}, liManagerCanStop},
		{"unverified", install.RemoveResult{ProcessUnverified: true}, "A process with a number this installation recorded is running, but it cannot be identified as this installation's. Check that process before removing."},
		{"binding", install.RemoveResult{BindingUnusable: true}, unusable},
		{"plain", install.RemoveResult{}, liRetry},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := liSetup(t)
			liSave(t, "test")
			f.a.status = func(context.Context, string) (install.StatusResult, error) {
				return install.StatusResult{InstallationID: liID, AccountID: liAccount, Endpoint: liEndpoint}, nil
			}
			f.a.remove = func(context.Context, install.RemoveRequest) (install.RemoveResult, error) {
				return row.result, install.RemoveBusy
			}
			before := lcaTree(t, f.parent)
			got := f.call(t.Context(), t, "remove", "test", 1)
			liExpect(t, got, localCellReceipt{Operation: "remove", Outcome: "failed", Reason: "busy", Message: row.message})
			if !maps.Equal(before, lcaTree(t, f.parent)) {
				t.Fatal("busy removal changed the sign-in")
			}
		})
	}
}

// TestLocalFaultRecoveryAdvice checks every message that leads to a repair, and
// that no other answer names one.
func TestLocalFaultRecoveryAdvice(t *testing.T) {
	const (
		cannot     = "The service cannot enter the running state."
		unhealthy  = "Witself could not confirm the host's health."
		repair     = " The service has a fault. When no service host is running, clear it with witself local repair and the same --root. If a host is still running, that command explains how to end it. Then run this command again."
		running    = "This installation is running. Stop it with Ctrl-C in its terminal or through its service manager before removing it."
		foreground = "If witself local start runs it in a terminal, press Ctrl-C there. If witself local start runs it without a terminal, have the program that started it end that host with a normal SIGTERM. "
		unit       = "witself-cell-" + liID + ".service"
	)
	none := func(t *testing.T) localCellActions {
		return localCellActions{
			start: func(context.Context, string) (install.ServiceResult, error) {
				t.Fatal("unexpected start")
				return install.ServiceResult{}, nil
			},
			register: func(context.Context, string) (install.ServiceResult, error) {
				t.Fatal("unexpected register")
				return install.ServiceResult{}, nil
			},
			repair: func(context.Context, string) install.RepairResult {
				t.Fatal("unexpected repair")
				return install.RepairResult{}
			},
			status: func(context.Context, string) (install.StatusResult, error) {
				t.Fatal("unexpected status")
				return install.StatusResult{}, nil
			},
			remove: func(context.Context, install.RemoveRequest) (install.RemoveResult, error) {
				t.Fatal("unexpected removal")
				return install.RemoveResult{}, nil
			},
		}
	}
	for _, verb := range []string{"start", "register"} {
		for _, tc := range []struct {
			name             string
			reason           install.ServiceReason
			faulted, changed bool
			outcome, message string
		}{
			{"unchanged", install.ServiceStateRefused, true, false, "refused", cannot + repair},
			{"prepared", install.ServiceStateRefused, true, true, "failed", cannot + repair},
			{"applied", install.ServiceRegisteredUnhealthy, true, true, "failed", unhealthy + repair},
			{"maintenance", install.ServiceStateRefused, false, true, "failed", cannot},
			{"no-evidence", install.ServiceRegisteredUnhealthy, false, true, "failed", unhealthy + wantServiceRepairHint},
			// A result that names another cause never leads to a repair.
			{"conflict", install.ServiceConflict, true, false, "refused", "The service or its program could not be matched to this installation."},
			{"busy", install.ServiceBusy, true, false, "refused", "The installation is busy. If a foreground host is running, end it before trying again."},
			{"cancelled", install.ServiceCancelled, true, true, "failed", ""},
			{"status-lost", install.ServiceStatusUnavailable, true, true, "failed", "The unit is registered, but the current endpoint could not be confirmed. Check witself local status before signing in."},
		} {
			t.Run(verb+"/"+tc.name, func(t *testing.T) {
				f, a, calls := liSetup(t), none(t), 0
				call := func(_ context.Context, root string) (install.ServiceResult, error) {
					calls++
					if root != f.root {
						t.Fatal("wrong root")
					}
					return install.ServiceResult{InstallationID: liID, Faulted: tc.faulted, MayHaveChanged: tc.changed}, tc.reason
				}
				if verb == "start" {
					a.start = call
				} else {
					a.register = call
				}
				out, stderr, code := capturePlanCLI(t, func() int { return localServiceCommand(verb, []string{"--root", f.root}, a, os.Stdout) })
				got := liReceipt(t, code, out, stderr, 1)
				if want := (localCellReceipt{Operation: verb, Outcome: tc.outcome, Reason: string(tc.reason), InstallationID: liID, Message: tc.message}); got != want {
					if !strings.Contains(tc.message, "repair") && strings.Contains(got.Message, "repair") {
						t.Fatalf("%s message contains wrong advice", tc.name)
					}
					t.Fatalf("launch message or outcome differs: %q", got.Message)
				}
				if calls != 1 {
					t.Fatalf("%d launches, want 1", calls)
				}
			})
		}
	}

	busy, unusable := running, liBindingByHand
	if install.RepairSupported {
		unusable = liBindingRepair
		busy = "A service host of this installation is still running, and the cell had a fault when this removal began. Check it with witself local status. If it still shows faulted, run witself local repair, which explains how to end the host. Then run witself local remove again."
	}
	for _, tc := range []struct {
		name, state, id string
		result          install.RemoveResult
		err             error
		reason, message string
		removals        int
	}{
		{"faulted-host", "faulted", liID, install.RemoveResult{HostRunning: true}, install.RemoveBusy, "busy", busy, 1},
		{"other-state", "running", liID, install.RemoveResult{HostRunning: true}, install.RemoveBusy, "busy", running, 1},
		{"old-fault-alone", "faulted", liID, install.RemoveResult{}, install.RemoveBusy, "busy", liRetry, 1},
		{"unverified", "faulted", liID, install.RemoveResult{ProcessUnverified: true}, install.RemoveBusy, "busy", "A process with a number this installation recorded is running, but it cannot be identified as this installation's. Check that process before removing.", 1},
		{"lock-missing", "faulted", liID, install.RemoveResult{HostLockMissing: true}, install.RemoveBusy, "busy", "The host lock file is missing. Retry removal from a login where the systemd user manager is available.", 1},
		{"replaced", "faulted", "lc_bbcdefghijklmnop", install.RemoveResult{HostRunning: true}, install.RemoveBusy, "other_installation", "", 0},
		{"replaced-later", "faulted", liID, install.RemoveResult{HostRunning: true}, install.RemoveOtherInstallation, "other_installation", "", 1},
		{"conflict", "faulted", liID, install.RemoveResult{HostRunning: true}, install.RemoveServiceConflict, "service_conflict", "", 1},
		{"cancelled", "faulted", liID, install.RemoveResult{HostRunning: true}, install.RemoveCancelled, "cancelled", "", 1},
		// A record that cannot name the programs leads to the repair, whatever the
		// cell's state is. No other new answer does.
		{"binding-stopped", "stopped", liID, install.RemoveResult{BindingUnusable: true}, install.RemoveBusy, "busy", unusable, 1},
		{"binding-faulted", "faulted", liID, install.RemoveResult{BindingUnusable: true}, install.RemoveBusy, "busy", unusable, 1},
		{"verified", "faulted", liID, install.RemoveResult{ProcessRunning: true}, install.RemoveBusy, "busy", liProcessRunning, 1},
		{"manager", "faulted", liID, install.RemoveResult{ProcessRunning: true, ManagerCanStop: true}, install.RemoveBusy, "busy", liManagerCanStop, 1},
		{"binding-unreadable", "faulted", liID, install.RemoveResult{}, install.RemoveBindingUnreadable, "service_binding_unreadable", liBindingUnreadable, 1},
		{"removed", "faulted", liID, install.RemoveResult{AccountID: liAccount}, nil, "", "", 1},
	} {
		t.Run("remove/"+tc.name, func(t *testing.T) {
			f := liSetup(t)
			liSave(t, "test")
			statuses, removals := 0, 0
			a := none(t)
			a.load, a.free, a.deleteIf = f.a.load, f.a.free, f.a.deleteIf
			a.status = func(context.Context, string) (install.StatusResult, error) {
				statuses++
				return install.StatusResult{InstallationID: tc.id, State: tc.state, AccountID: liAccount, Endpoint: liEndpoint}, nil
			}
			a.remove = func(context.Context, install.RemoveRequest) (install.RemoveResult, error) {
				removals++
				return tc.result, tc.err
			}
			f.a = a
			before := lcaTree(t, f.parent)
			if tc.err == nil {
				if got := f.call(t.Context(), t, "remove", "test", 0); got != (localCellReceipt{Operation: "remove", Outcome: "succeeded", SignIn: "cleared"}) {
					t.Fatal("a finished removal reports the earlier fault")
				}
			} else {
				got := f.call(t.Context(), t, "remove", "test", 1)
				if got.Reason != tc.reason || got.Outcome == "succeeded" || tc.message != "" && got.Message != tc.message {
					t.Fatalf("busy message or reason differs: %s %q", got.Reason, got.Message)
				}
				names := tc.name == "faulted-host" || strings.HasPrefix(tc.name, "binding-") && tc.result.BindingUnusable
				if strings.Contains(got.Message, "repair") != (names && install.RepairSupported) {
					t.Fatalf("%s message contains wrong advice", tc.name)
				}
				if install.RepairSupported && tc.name == "faulted-host" && (strings.Contains(got.Message, "Ctrl-C") || strings.Contains(got.Message, "systemctl")) {
					t.Fatal("removal names a command that stops the host")
				}
				if !maps.Equal(before, lcaTree(t, f.parent)) {
					t.Fatal("a refused removal changed the sign-in")
				}
			}
			if statuses != 1 || removals != tc.removals {
				t.Fatalf("%d status reads and %d removals", statuses, removals)
			}
		})
	}

	const drops = "Nothing was changed. A write of the service record was interrupted, and it is not this command's own. "
	for _, tc := range []struct {
		name    string
		result  install.RepairResult
		message string // the whole message, or the end of a pending one
	}{
		{"recorded", install.RepairResult{Reason: install.RepairHostRunning, Registration: install.RepairRegistered, Unit: unit, Marked: true},
			"Nothing was changed. A service host is running. " + foreground + "Only if the recorded unit runs this installation's host instead, run systemctl --user stop " + unit + ". This command did not ask the service manager, so check the unit first. Then run this command again."},
		{"none", install.RepairResult{Reason: install.RepairHostRunning, Registration: install.RepairUnregistered, Marked: true},
			"Nothing was changed. A service host is running. " + foreground + "Then run this command again."},
		{"unreadable", install.RepairResult{Reason: install.RepairHostRunning, Registration: install.RepairRegistrationUnreadable, Marked: true},
			"Nothing was changed. A service host is running. The registration record cannot be read, so no unit is named here. " + foreground + "Then run this command again."},
		{"pending-failures", install.RepairResult{Reason: install.RepairRecordWritePending, Failures: true},
			"It then requests running and starts a service host, which only reports the fault. End that host with Ctrl-C in its terminal, or without a terminal with a normal SIGTERM from the program that started it. Then run this command again."},
		{"pending-marked", install.RepairResult{Reason: install.RepairRecordWritePending, Marked: true},
			"It then refuses because of the fault. After that, run this command again."},
		{"maintenance", install.RepairResult{Reason: install.RepairMaintenance, Marked: true, Registration: install.RepairRegistered, Unit: unit},
			"Nothing was changed. The cell is under maintenance, which this command does not end."},
		{"replaced", install.RepairResult{Reason: install.RepairOperationOpen, Marked: true, Registration: install.RepairRegistered, Unit: unit},
			"Nothing was changed. While this command ran, a lock of this cell was held or no longer valid, or the records of this cell changed. Check witself local status before running this command again."},
	} {
		t.Run("repair/"+tc.name, func(t *testing.T) {
			f, a, calls := liSetup(t), none(t), 0
			tc.result.InstallationID = liID
			a.repair = func(context.Context, string) install.RepairResult {
				calls++
				return tc.result
			}
			out, stderr, code := capturePlanCLI(t, func() int { return localRepairCommand(t.Context(), []string{"--root", f.root}, a, nil, os.Stdout) })
			var got localRepairReceipt
			liMust(t, json.Unmarshal([]byte(out), &got))
			message := got.Message
			if strings.HasPrefix(tc.name, "pending-") {
				// The sentences between only describe witself local start.
				if !strings.HasPrefix(message, drops) {
					t.Fatal("the pending write is not named first")
				}
				message = message[max(0, len(message)-len(tc.message)):]
			}
			if message != tc.message {
				t.Fatalf("foreground advice differs: %q", got.Message)
			}
			if named := strings.Contains(got.Message, unit); named != (tc.name == "recorded") {
				t.Fatal("a unit is named without a matching record, or the recorded one is not")
			}
			if calls != 1 || code != 1 || stderr != "" || got.Outcome != "refused" || got.Reason != string(tc.result.Reason) {
				t.Fatalf("%d repairs, exit %d, %s %s", calls, code, got.Outcome, got.Reason)
			}
		})
	}
}

func TestAccountForgetAgentTokens(t *testing.T) {
	for _, only := range []bool{true, false} {
		f := liSetup(t)
		if !only {
			liSave(t, "test")
		}
		dir := filepath.Join(f.home, "tokens", "accounts", "test")
		write := func(path string) {
			liMust(t, os.MkdirAll(filepath.Dir(path), 0700))
			liMust(t, os.WriteFile(path, []byte("fixture"), 0600))
		}
		files := []string{"realms/other/agents/sample.token", "realms/other/agents/.account-token-1.tmp", "agents/old.token", "agents/.account-token-2.tmp"}
		if !only {
			files = append(files, ".account-token-3.tmp")
			write(dir + ".token")
		}
		for _, file := range files {
			write(filepath.Join(dir, file))
		}
		keep := []string{"operators/other.token", "other.token", "unknown", "agents/unknown", "realms/other/unknown"}
		for _, file := range keep {
			write(filepath.Join(dir, file))
		}
		external := t.TempDir()
		write(filepath.Join(external, "keep.token"))
		write(filepath.Join(external, "agents", "keep.token"))
		if runtime.GOOS != "windows" {
			liMust(t, os.Symlink(external, filepath.Join(dir, "realms", "link")))
			liMust(t, os.Mkdir(filepath.Join(dir, "realms", "third"), 0700))
			liMust(t, os.Symlink(external, filepath.Join(dir, "realms", "third", "agents")))
			liMust(t, os.Symlink(filepath.Join(external, "keep.token"), filepath.Join(dir, "agents", "link.token")))
		}
		args := []string{"account", "forget", "--account", "test"}
		before, outside := lcaTree(t, f.parent), lcaTree(t, external)
		_, msg, code := capturePlanCLI(t, func() int { return run(args) })
		if code != 2 || !strings.Contains(msg, "removes this machine's binding, operator token and agent tokens only") || !maps.Equal(before, lcaTree(t, f.parent)) {
			t.Fatal("forget confirmation changed files or omitted tokens")
		}
		if runtime.GOOS != "windows" {
			_, msg, code = capturePlanCLI(t, func() int { return run(append(args, "--yes")) })
			after := lcaTree(t, f.parent)
			lock := filepath.Join(f.home, "config.lock")
			if _, existed := before[lock]; !existed {
				if info, err := os.Lstat(lock); err == nil && info.Mode().IsRegular() && info.Size() == 0 {
					delete(after, lock)
				}
			}
			if code != 1 || !strings.Contains(msg, local.ErrTokenFolderUnsafe.Error()) || !maps.Equal(before, after) {
				t.Fatal("forget did not refuse linked directories unchanged")
			}
			liMust(t, os.Remove(filepath.Join(dir, "realms", "link")))
			liMust(t, os.Remove(filepath.Join(dir, "realms", "third", "agents")))
		}
		_, _, code = capturePlanCLI(t, func() int { return run(append(args, "--yes")) })
		if code != 0 {
			t.Fatal("forget rejected stranded credentials")
		}
		if !maps.Equal(outside, lcaTree(t, external)) {
			t.Fatal("followed directory link")
		}
		for _, file := range append(files, "realms/default", "owner.token", "agents/link.token") {
			if _, err := os.Lstat(filepath.Join(dir, file)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("credential or empty directory remains")
			}
		}
		if _, err := os.Lstat(dir + ".token"); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("flat token remains")
		}
		for _, file := range keep {
			if _, err := os.Lstat(filepath.Join(dir, file)); err != nil {
				t.Fatal("unrelated file removed")
			}
		}
		if local.AgentTokensLeft("test") {
			t.Fatal("agent credentials remain")
		}
	}
}

// The folder may have been moved to another disk behind a link. Forget must
// delete the tokens that every other command uses through that link.
func TestAccountForgetThroughLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege")
	}
	for _, link := range []string{"", "tokens", "tokens/accounts", "tokens/accounts/test"} {
		t.Run("home/"+link, func(t *testing.T) {
			f := liSetup(t)
			liSave(t, "test")
			dir := filepath.Join(f.home, "tokens", "accounts", "test")
			liMust(t, os.WriteFile(filepath.Join(dir, ".account-token-1.tmp"), []byte("fixture"), 0600))
			moved, path := filepath.Join(t.TempDir(), "moved"), filepath.Join(f.home, filepath.FromSlash(link))
			liMust(t, os.Rename(path, moved))
			liMust(t, os.Symlink(moved, path))
			if _, _, _, err := local.Resolve("test"); err != nil {
				t.Fatal("token is not usable through the link")
			}
			_, _, code := capturePlanCLI(t, func() int { return run([]string{"account", "forget", "--account", "test", "--yes"}) })
			if code != 0 {
				t.Fatal("forget failed")
			}
			liMust(t, filepath.WalkDir(moved, func(path string, _ os.DirEntry, err error) error {
				if strings.HasSuffix(path, ".token") || strings.HasSuffix(path, ".tmp") {
					t.Error("token stays behind the link")
				}
				return err
			}))
			if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Error("the account's empty directory or its link stays")
			}
			if err := local.Available("test"); err != nil {
				t.Fatal("name is not free again")
			}
		})
	}
}

func TestAccountForgetLinkedFolders(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege")
	}
	for _, name := range []string{"direct", "relative", "outside", "unbound-alias", "realms", "realms/default", "realms/default/agents", "agents", "loop", "file", "dangling"} {
		t.Run(name, func(t *testing.T) {
			f := liSetup(t)
			liSave(t, "test")
			liSave(t, "other")
			accounts := filepath.Join(f.home, "tokens", "accounts")
			dir, other := filepath.Join(accounts, "test"), filepath.Join(accounts, "other")
			outside := filepath.Join(f.parent, "outside")
			switch name {
			case "direct", "relative", "loop", "file", "dangling":
				liMust(t, os.Rename(dir, outside))
				target := other
				switch name {
				case "relative":
					liMust(t, os.Symlink(filepath.Join("tokens", "accounts", "other"), filepath.Join(f.home, "via")))
					target = "../../via"
				case "loop":
					target = "test"
				case "file":
					target = filepath.Join(other, "owner.token")
				case "dangling":
					target = "missing"
				}
				liMust(t, os.Symlink(target, dir))
			case "outside":
				liMust(t, os.Rename(dir, outside))
				liMust(t, os.Rename(other, filepath.Join(f.parent, "old")))
				liMust(t, os.Symlink(outside, dir))
				liMust(t, os.Symlink(outside, other))
			case "unbound-alias":
				liMust(t, os.Symlink("test", filepath.Join(accounts, "unknown")))
			default:
				linked := filepath.Join(dir, name)
				if name == "agents" {
					liMust(t, os.MkdirAll(outside, 0700))
					liMust(t, os.WriteFile(filepath.Join(outside, "old.token"), nil, 0600))
				} else {
					liMust(t, os.Rename(linked, outside))
				}
				liMust(t, os.Symlink(outside, linked))
			}
			snapshot := func() map[string]string {
				tree := lcaTree(t, f.parent)
				for path, item := range tree {
					if target, err := os.Readlink(path); err == nil {
						tree[path] = item + target
					}
				}
				return tree
			}
			before := snapshot()
			if name == "dangling" {
				liMust(t, local.Delete("test"))
				if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("dangling link remains")
				}
				return
			}
			if err := local.Delete("test"); !errors.Is(err, local.ErrTokenFolderUnsafe) || !maps.Equal(before, snapshot()) {
				t.Fatal("unsafe deletion was not refused unchanged")
			}
			_, msg, code := capturePlanCLI(t, func() int { return accountForget([]string{"--account", "test", "--yes"}) })
			want := "witself: "
			switch name {
			case "direct", "relative", "outside":
				want += `token folder entry "other": `
			case "unbound-alias":
				want += `token folder entry "unknown": `
			}
			if code != 1 || msg != want+local.ErrTokenFolderUnsafe.Error()+"\n" || !maps.Equal(before, snapshot()) {
				t.Fatal("forget did not explain refusal or changed files")
			}
			liExpect(t, f.call(t.Context(), t, "remove", "test", 1), localCellReceipt{Operation: "remove", Outcome: "failed", Reason: "sign_in_not_cleared", Message: liNotCleared})
			if !maps.Equal(before, snapshot()) {
				t.Fatal("remove changed shared sign-in")
			}
		})
	}
}

func TestAccountForgetRevokeAdvice(t *testing.T) {
	_ = liSetup(t)
	liSave(t, "local-1")
	_, msg, code := capturePlanCLI(t, func() int { return accountForget([]string{"--account", "local-1"}) })
	if code != 2 || !strings.Contains(msg, "`witself token revoke --account local-1 --operator --name NAME --yes`") {
		t.Fatal("revocation advice did not select the account")
	}
}

func TestLocalRemoveInterruptedSignIn(t *testing.T) {
	for _, cut := range []string{"agent", "operator", "agent-temp", "operator-temp"} {
		t.Run(cut, func(t *testing.T) {
			f := liSetup(t)
			dir := ".witself/tokens/accounts/test/"
			agents := dir + "realms/default/agents/"
			files := []string{agents + "default.token"}
			switch cut {
			case "operator":
				files = append(files, dir+"owner.token")
			case "agent-temp":
				files = []string{agents + ".account-token-123.tmp"}
			case "operator-temp":
				files = []string{dir + ".account-token-123.tmp"}
			}
			liPrivateParents(t, f.parent, files[0])
			for _, file := range files {
				liMust(t, lcaPrivateFile(filepath.Join(f.parent, file), []byte("fixture")))
			}
			before := lcaTree(t, f.parent)
			liExpect(t, f.call(t.Context(), t, "install", "test", 1), localCellReceipt{Operation: "install", Outcome: "refused", Reason: "name_taken", Message: liTaken})
			liExpect(t, f.call(t.Context(), t, "remove", "test", 0), localCellReceipt{Operation: "remove", Outcome: "succeeded", SignIn: "kept", Message: "Token files without a local account are still here under this name. If you do not need them, delete them with witself account forget."})
			if !maps.Equal(before, lcaTree(t, f.parent)) {
				t.Fatal("remove deleted unbound credentials")
			}
			_, _, code := capturePlanCLI(t, func() int { return accountForget([]string{"--account", "test", "--yes"}) })
			if code != 0 || local.LocalSignInFree("test") != nil {
				t.Fatal("forget did not free interrupted sign-in")
			}
			for _, file := range files {
				if _, err := os.Lstat(filepath.Join(f.parent, file)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("forget left a file")
				}
			}
		})
	}
}

func TestLocalInstallOvertaken(t *testing.T) {
	for _, when := range []string{"before-save", "after-save", "replaced", "delete-error", "unreadable", "rebound"} {
		t.Run(when, func(t *testing.T) {
			f := liSetup(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			save, status := f.a.save, f.a.status
			removed, saved, observed := false, false, false
			f.a.status = func(ctx context.Context, root string) (install.StatusResult, error) {
				if ctx.Err() != nil {
					t.Fatal("cancelled status")
				}
				if !saved {
					return status(ctx, root)
				}
				observed = true
				switch when {
				case "unreadable":
					return install.StatusResult{}, install.StatusUnreadable
				case "replaced":
					return install.StatusResult{InstallationID: "another"}, nil
				}
				return install.StatusResult{}, install.StatusNotInstalled
			}
			remove := func() {
				other := f
				other.a.status = status
				r := other.call(t.Context(), t, "remove", "test", 0)
				if r.SignIn != "absent" && r.SignIn != "cleared" {
					t.Fatal("removal did not finish")
				}
				removed = true
			}
			f.a.save = func(ctx context.Context, name string, account local.Account, op, agent string) error {
				cancel()
				if when == "before-save" || when == "rebound" {
					remove()
				}
				if err := save(ctx, name, account, op, agent); err != nil {
					return err
				}
				saved = true
				if when == "after-save" {
					remove()
				}
				if when == "rebound" {
					liMust(t, local.Delete(name))
					account.ID = "acc_bbcdefghijklmnop"
					liMust(t, save(ctx, name, account, op, agent))
				}
				return nil
			}
			if when == "delete-error" {
				f.a.deleteIf = func(string, func(local.Account) bool) error { return local.ErrTokenFolderUnsafe }
			}
			if when == "unreadable" {
				if f.call(ctx, t, "install", "test", 0).Outcome != "succeeded" || !observed {
					t.Fatal("missing or fatal inconclusive check")
				}
				liConnected(t)
				return
			}
			got := f.call(ctx, t, "install", "test", 1)
			if !observed || !removed && (when == "before-save" || when == "after-save") {
				t.Fatal("missed removal window")
			}
			want := localCellReceipt{Operation: "install", Outcome: "failed", Reason: "failed", InstallationID: liID, Message: "The installation was removed while this command ran, so its sign-in was deleted again."}
			switch when {
			case "delete-error":
				want.Reason, want.Message = "sign_in_not_cleared", liNotCleared
			case "rebound":
				cfg, err := local.Load()
				if err != nil || cfg.Accounts["test"].ID != "acc_bbcdefghijklmnop" || !local.AgentTokensLeft("test") {
					t.Fatal("new binding removed")
				}
			default:
				liMust(t, local.LocalSignInFree("test"))
			}
			liExpect(t, got, want)
		})
	}
}
