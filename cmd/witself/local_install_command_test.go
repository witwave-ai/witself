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
)

const (
	liID           = "lc_abcdefghijklmnop"
	liAccount      = "acc_abcdefghijklmnop"
	liEndpoint     = "http://127.0.0.1:23456"
	liOperator     = "witself_opr_recognizable"
	liAgent        = "witself_agt_recognizable"
	liNoTrust      = "This program holds no production trust root, so it cannot install."
	liTaken        = "Choose another name for --account."
	liUnavailable  = "The local Witself directory is not private, or its configuration cannot be read."
	liNotSaved     = "The cell is installed, but its sign-in could not be saved. Remove it with witself local remove and this installation ID, then install again."
	liAbsent       = "No local account has this name. If the sign-in was saved under another name, delete it with witself account forget."
	liNoManifest   = "The cell could no longer name its account, so the sign-in was kept. If it was this installation's, delete it with witself account forget."
	liKept         = "The local account was kept: it changed while the removal ran, or it is not this installation's."
	liMismatch     = "The local account cannot be matched to this installation. To remove the installation and keep the account, give --account an unused name."
	liNotCleared   = "The installation is removed, but its sign-in may still be here. Delete it with witself account forget."
	liNotInstalled = "There is no installation at this root. If it was removed and its sign-in is still here, delete that with witself account forget."
	liRetry        = "Nothing was deleted, but the service may already be stopped or unregistered. Run the same command again."
	liFailed       = "The root may hold an unfinished installation, or a finished one without sign-in. Get its ID with witself local status, remove it with witself local remove, then install again. If status says not_installed, nothing was installed: use another root."
	liRemoveFailed = "Something may already be deleted. Run the same command again."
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
	fields := strings.Fields("operation outcome reason set_reason installation_id state ready endpoint account account_id realm realm_id operator_id agent agent_id admitted_at sign_in_expires_at sign_in message")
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
		want.Reason, want.SetReason, want.Message = "set_refused", "no_trust_root", liNoTrust
	}
	liExpect(t, r, want)
	if !maps.Equal(before, lcaTree(t, f.parent)) {
		t.Fatal("release changed home or root parent")
	}
}

func TestLocalCellInvocation(t *testing.T) {
	for _, tc := range []struct {
		args string
		want bool
	}{
		{"", false}, {"local", false}, {"local install", true}, {"local install --bad", true}, {"local status --help", true},
		{"local remove --root", true}, {"local checkpoint repair-journal", true}, {"local checkpoint inspect", false},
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
	for _, rel := range []string{"test.token", "test/owner.token", "test/agents/a.token", "test/realms/default/agents/default.token", "test/realms/another/agents/a.token", "test/realms/x/agents/.account-token-a.tmp"} {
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
	}{
		{install.Unsupported, "", ""}, {install.RequestInvalid, "", ""}, {install.SetRefused, trust.ReasonNoTrustRoot, liNoTrust},
		{install.SetRefused, install.SetUnreadable, ""}, {install.SetRefused, trust.ReasonRoles, ""},
		{install.ArchiveRefused, "", ""}, {install.PrerequisiteMissing, "", ""},
		{install.AlreadyInstalled, "", "This root already holds an installation. If nobody can sign in to it, get its ID with witself local status, remove it with witself local remove, then install again."},
		{install.Unreadable, "", "This root cannot be used. It must be absent, or an empty directory that you own with mode 0700, and not a link. If it has content, it may still hold an installation, so do not delete it before you know what it is."},
		{install.Unfinished, "", "An earlier installation or removal did not finish, or one is still running. If none is running, get its ID with witself local status, remove it with witself local remove, then install again."},
		{install.Busy, "", ""}, {install.Cancelled, "", ""}, {install.Failed, "", liFailed},
	} {
		t.Run("install/"+string(tc.reason), func(t *testing.T) {
			f := liSetup(t)
			f.a.install = func(context.Context, install.Request) (localInstallResult, error) {
				return localInstallResult{}, &install.Error{Reason: tc.reason, SetReason: tc.set}
			}
			outcome := "refused"
			if tc.reason == install.Failed {
				outcome = "failed"
			}
			liExpect(t, f.call(t.Context(), t, "install", "test", 1), localCellReceipt{Operation: "install", Outcome: outcome, Reason: string(tc.reason), SetReason: string(tc.set), Message: tc.message})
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
	for _, reason := range []install.RemoveReason{install.RemoveUnsupported, install.RemoveRequestInvalid, install.RemoveNotInstalled, install.RemoveOtherInstallation, install.RemoveForeignContent, install.RemoveUnreadable, install.RemoveUnfinished, install.RemoveManagerUnavailable, install.RemoveServiceConflict, install.RemoveBusy, install.RemoveCancelled, install.RemoveFailed} {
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
			case install.RemoveUnfinished:
				want.Message = "Another operation on this cell did not finish, so nothing was removed."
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
	for _, state := range []string{"stopped", "busy", "unfinished", "interrupted", "running", "partial"} {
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
			liExpect(t, r, localCellReceipt{Operation: "status", Outcome: "succeeded", Ready: r.Ready, State: state, InstallationID: liID, Endpoint: endpoint})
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
				f.a.delete = func(string) error { return err }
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

func TestLocalRemove(t *testing.T) {
	for _, test := range []string{"invalid", "read", "wrong-id", "hosted", "other-account", "other-endpoint", "missing", "cancelled",
		"clear", "clear-empty-result", "clear-moved-port", "clear-endpoint", "absent", "no-manifest", "changed", "appeared", "changed-id", "read-again", "delete"} {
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
				if test == "read" || test == "read-again" && loads == 2 {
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
				f.a.delete = func(string) error { return errors.New(liOperator) }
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
			if test == "no-manifest" {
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
		files := []string{"realms/other/agents/sample.token", "realms/other/agents/.account-token-a.tmp", "agents/old.token", "agents/.account-token-b.tmp"}
		if !only {
			files = append(files, ".account-token-c.tmp")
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
			liMust(t, os.WriteFile(filepath.Join(dir, ".account-token-a.tmp"), []byte("fixture"), 0600))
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
