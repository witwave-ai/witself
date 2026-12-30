package main

import (
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/install"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/version"
)

func TestLocalInstallOwnRelease(t *testing.T) {
	const fixtures = "../../internal/localcell/trust/testdata"
	rootPEM, err := os.ReadFile(filepath.Join(fixtures, "keys", "TEST-ONLY-root-a.public.pem"))
	if err != nil {
		t.Fatal("cannot read the public trust fixture")
	}
	block, rest := pem.Decode(rootPEM)
	if block == nil || block.Type != "TEST-ONLY PUBLIC KEY" || len(block.Headers) != 0 || len(rest) != 0 {
		t.Fatal("invalid public trust fixture PEM")
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	key, ok := parsed.(*rsa.PublicKey)
	if err != nil || !ok {
		t.Fatal("public trust fixture is not an RSA public key")
	}
	root, err := trust.PublicKeyFromRSA(key)
	if err != nil {
		t.Fatal("cannot prepare the public trust fixture")
	}
	for _, tc := range []struct{ label, reason, detail string }{
		{"1.2.2", "set_refused", "wrong_tag"},
		{"1.2.4", "set_refused", "wrong_tag"},
		{"1.2.3 ", "set_refused", "wrong_tag"},
		{"1.2.3-rc.1", "set_refused", "wrong_tag"},
		{"1.2.3", "archive_refused", ""},
		{"dev", "archive_refused", ""},
	} {
		t.Run(tc.label, func(t *testing.T) {
			short, err := os.MkdirTemp("/tmp", "li-")
			if err != nil {
				t.Fatal("cannot create a short parent for the installation path")
			}
			t.Cleanup(func() { liMust(t, os.RemoveAll(short)) })
			t.Setenv("TMPDIR", short)
			t.Setenv("GOTMPDIR", "")
			f := liSetup(t)
			f.a = localCellAdapter()
			original := version.Version
			version.Version = tc.label
			t.Cleanup(func() { version.Version = original })

			for _, doc := range []struct{ source, destination string }{
				{"positive-built-dist.json", "component-set.json"},
				{"positive-built-dist.json.sig.json", "component-set.json.sig.json"},
				{"setup-delegation.json", "delegation.json"},
				{"setup-delegation.json.sig.json", "delegation.json.sig.json"},
			} {
				data, err := os.ReadFile(filepath.Join(fixtures, "vectors", doc.source))
				if err != nil {
					t.Fatalf("cannot read signed fixture %s", doc.source)
				}
				if err := os.WriteFile(filepath.Join(f.dir, doc.destination), data, 0600); err != nil {
					t.Fatalf("cannot write staged fixture %s", doc.destination)
				}
			}
			before := lcaTree(t, f.parent)
			out, stderr, code := capturePlanCLI(t, func() int {
				return localInstallCommand(t.Context(), f.args("install", "test"), f.a, []trust.PublicKey{root}, os.Stdout)
			})
			got := liReceipt(t, code, out, stderr, 1)
			want := localCellReceipt{Operation: "install", Outcome: "refused", Reason: tc.reason, SetReason: tc.detail}
			if got != want {
				t.Fatalf("install receipt differs: got %q/%q/%q/%q (message present %t), want %q/%q/%q/%q and no message or extra fields",
					got.Operation, got.Outcome, got.Reason, got.SetReason, got.Message != "", want.Operation, want.Outcome, want.Reason, want.SetReason)
			}
			if !maps.Equal(before, lcaTree(t, f.parent)) {
				t.Fatal("install release check changed the root or home parent")
			}
		})
	}
}

func TestLocalInstallPhysicalLimit(t *testing.T) {
	f := liSetup(t)
	parent, err := filepath.EvalSymlinks(f.parent)
	liMust(t, err)
	// The spelling supplied to the CLI stays short. Only the resolved path
	// reaches the boundary, with a multibyte character in the last component.
	padding := 86 - len(parent) - len("//é")
	if padding < 1 {
		t.Fatal("temporary parent is too long for the 86-byte installation path fixture")
	}
	target := filepath.Join(parent, strings.Repeat("x", padding))
	liMust(t, os.Mkdir(target, 0700))
	alias := filepath.Join(parent, "a")
	liMust(t, os.Symlink(target, alias))
	before := lcaTree(t, parent)
	for _, tc := range []struct{ name, reason, detail, message string }{
		{"é", "set_refused", "set_unreadable", ""},
		{"éx", "request_invalid", "", "The installation path is too long: it can have at most 86 bytes after links are resolved."},
		{"$x", "request_invalid", "", ""},
	} {
		f.root = filepath.Join(alias, tc.name)
		out, stderr, code := capturePlanCLI(t, func() int {
			return run(append([]string{"local", "install"}, f.args("install", "test")...))
		})
		liExpect(t, liReceipt(t, code, out, stderr, 1), localCellReceipt{
			Operation: "install", Outcome: "refused", Reason: tc.reason, SetReason: tc.detail, Message: tc.message,
		})
		if !maps.Equal(before, lcaTree(t, parent)) {
			t.Fatal("path refusal changed the root or home")
		}
	}
}

func TestLocalInstallBeforeMarker(t *testing.T) {
	f := liSetup(t)
	f.a = localCellAdapter()
	liMust(t, os.MkdirAll(filepath.Join(f.root, "payload"), 0700))
	before := lcaTree(t, f.parent)
	if f.call(t.Context(), t, "status", "", 1).Reason != "not_installed" {
		t.Fatal("missing marker was treated as an installation")
	}
	if !maps.Equal(before, lcaTree(t, f.parent)) {
		t.Fatal("status changed the root or home")
	}
	got := f.call(t.Context(), t, "install", "test", 1)
	if got.Reason != "unreadable" || !strings.Contains(got.Message, "no installer is running, move this directory aside") {
		t.Fatal("missing guidance for an interrupted installation without an ID")
	}
	if !maps.Equal(before, lcaTree(t, f.parent)) {
		t.Fatal("refusal changed the root or home")
	}
}

const (
	interruptedInstallChild = "WITSELF_TEST_INTERRUPTED_INSTALL_CHILD"
	interruptedInstallName  = "selected"
	interruptedSiblingName  = "neighbor"
	interruptedInstallPort  = 16002
	interruptedInstallURL   = "http://127.0.0.1:16002"
)

func TestLocalInstallInterruptedAfterSave(t *testing.T) {
	if row := os.Getenv(interruptedInstallChild); row != "" {
		runInterruptedInstallChild(t, row)
		return
	}
	for _, row := range []string{"kept", "before-save", "matching-manifest"} {
		t.Run(row, func(t *testing.T) {
			f, sibling := interruptedInstallFixture(t, row)
			siblingDir := filepath.Join(f.parent, "sibling")
			siblingFile, err := local.TokenPath(interruptedSiblingName)
			liMust(t, err)
			siblingFiles := filepath.Dir(siblingFile)
			beforeDir, beforeSibling := lcaTree(t, siblingDir), lcaTree(t, siblingFiles)

			interrupt := parkInterruptedInstall(t, f, row)
			checkCut := func() local.Account {
				s, err := f.a.status(t.Context(), f.root)
				if err != nil {
					t.Fatal("real status failed at the install cut")
				}
				checkInterruptedInstallStatus(t, row, s)
				account := interruptedInstallAccount(s.Endpoint)
				missing := checkInterruptedInstallSignIn(t, account, sibling)
				if row == "before-save" {
					if missing != interruptedBindingMissing|interruptedOperatorMissing|interruptedAgentMissing {
						t.Fatal("before-save control did not reject the missing binding and both missing files")
					}
				} else if missing != 0 {
					t.Fatal("post-save cut is missing durable sign-in evidence")
				}
				if !maps.Equal(beforeDir, lcaTree(t, siblingDir)) ||
					!maps.Equal(beforeSibling, lcaTree(t, siblingFiles)) {
					t.Fatal("sibling evidence changed at the install cut")
				}
				return account
			}
			account := checkCut()
			atCut := lcaTree(t, f.parent)
			interrupt()
			checkCut()
			if !maps.Equal(atCut, lcaTree(t, f.parent)) {
				t.Fatal("the fixture changed across interruption")
			}
			if row == "before-save" {
				return
			}

			removeInterruptedInstall(t, f, row, account.Route.Endpoint)
			missing := checkInterruptedInstallSignIn(t, account, sibling)
			if row == "kept" {
				for path := range atCut {
					if path == f.root || strings.HasPrefix(path, f.root+string(filepath.Separator)) {
						delete(atCut, path)
					}
				}
				if missing != 0 || !maps.Equal(atCut, lcaTree(t, f.parent)) {
					t.Fatal("removal without manifest ownership changed preserved evidence")
				}
			} else {
				if missing != interruptedBindingMissing|interruptedOperatorMissing|interruptedAgentMissing {
					t.Fatal("matching manifest removal left selected sign-in evidence")
				}
				if !maps.Equal(beforeDir, lcaTree(t, siblingDir)) ||
					!maps.Equal(beforeSibling, lcaTree(t, siblingFiles)) {
					t.Fatal("matching manifest removal changed sibling evidence")
				}
			}
		})
	}
}

func interruptedInstallAccount(endpoint string) local.Account {
	return local.Account{ID: liAccount, Route: &local.Route{Kind: "local", Endpoint: endpoint}}
}

func interruptedManifestAccount(row string) string {
	if row == "matching-manifest" {
		return liAccount
	}
	return ""
}

func interruptedInstallFixture(t *testing.T, row string) (liFixture, local.Account) {
	t.Helper()
	temp, err := filepath.EvalSymlinks(os.TempDir())
	liMust(t, err)
	// The test name in t.TempDir would consume the Unix control socket budget.
	parent, err := os.MkdirTemp(temp, "li-half-")
	liMust(t, err)
	f := liFixture{
		parent: parent, home: filepath.Join(parent, "wit"), root: filepath.Join(parent, "cell"),
		dir: filepath.Join(parent, "set"), a: localCellAdapter(),
	}
	original := interruptedInstallPrivateDir(t, parent)
	t.Cleanup(func() {
		if !t.Failed() {
			if !os.SameFile(original, interruptedInstallPrivateDir(t, parent)) {
				t.Fatal("disposable fixture ownership changed")
			}
			liMust(t, os.RemoveAll(parent))
		}
	})
	if len(f.root) > install.MaxRootBytes {
		t.Fatal("disposable fixture exceeds the installation root limit")
	}
	for _, dir := range []string{f.home, f.dir, filepath.Join(parent, "home"), filepath.Join(parent, "dsh"), filepath.Join(parent, "sibling")} {
		liMust(t, os.Mkdir(dir, 0700))
	}
	t.Setenv("HOME", filepath.Join(parent, "home"))
	t.Setenv("DSH_HOME", filepath.Join(parent, "dsh"))
	t.Setenv("WITSELF_HOME", f.home)
	t.Setenv("WITSELF_RUNTIME", "local")
	liMust(t, trust.CreateInstallation(t.Context(), f.root, liID))
	manifest, err := json.Marshal(localcell.Manifest{
		LayoutVersion: localcell.LayoutVersion, InstallationID: liID, AccountID: interruptedManifestAccount(row),
		Database: "witself", Role: "localcell", Installed: true,
		PostgreSQLVersion: "16.1", ServerVersion: "1.2.3", WorkerVersion: "1.2.3",
		Ports: localcell.Ports{Postgres: 16001, ServerAPI: interruptedInstallPort, ServerHealth: 16003,
			ServerMetrics: 16004, WorkerHealth: 16005, WorkerMetrics: 16006},
	})
	liMust(t, err)
	liMust(t, os.MkdirAll(filepath.Join(f.root, "pg"), 0700))
	liMust(t, os.WriteFile(filepath.Join(f.root, "pg", "PG_VERSION"), []byte("16\n"), 0600))
	liMust(t, os.MkdirAll(filepath.Join(f.root, "run"), 0700))
	liMust(t, os.WriteFile(filepath.Join(f.root, "manifest.json"), append(manifest, '\n'), 0600))
	liMust(t, os.WriteFile(filepath.Join(f.root, ".owner.lock"), nil, 0600))
	liMust(t, os.WriteFile(filepath.Join(f.root, "run", "operation.lock"), nil, 0600))
	liMust(t, os.WriteFile(filepath.Join(parent, "sibling", "sentinel"), []byte("sibling directory\n"), 0600))
	sibling := local.Account{ID: "acc_zzzzzzzzzzzzzzzz", Route: &local.Route{Kind: "local", Endpoint: "http://127.0.0.1:16012"}}
	liMust(t, local.SaveLocalSignIn(interruptedSiblingName, sibling, liOperator+"-sibling", liAgent+"-sibling"))
	return f, sibling
}

func interruptedInstallPrivateDir(t *testing.T, path string) os.FileInfo {
	t.Helper()
	physical, err := filepath.EvalSymlinks(path)
	liMust(t, err)
	info, err := os.Lstat(path)
	liMust(t, err)
	if physical != path || info.Mode() != os.ModeDir|0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		t.Fatal("disposable fixture directory is not physical and private")
	}
	return info
}

func parkInterruptedInstall(t *testing.T, f liFixture, row string) func() {
	t.Helper()
	barrier, signalBarrier, err := os.Pipe()
	liMust(t, err)
	t.Cleanup(func() { _ = barrier.Close(); _ = signalBarrier.Close() })
	park, keepParked, err := os.Pipe()
	liMust(t, err)
	t.Cleanup(func() { _ = park.Close(); _ = keepParked.Close() })
	executable, err := os.Executable()
	liMust(t, err)
	cmd := exec.Command(executable, "-test.run=^TestLocalInstallInterruptedAfterSave$", "-test.timeout=20s")
	cmd.Dir = f.parent
	cmd.Env = []string{
		interruptedInstallChild + "=" + row, "TMPDIR=" + filepath.Dir(f.parent),
		"HOME=" + filepath.Join(f.parent, "home"), "DSH_HOME=" + filepath.Join(f.parent, "dsh"),
		"WITSELF_HOME=" + f.home, "WITSELF_RUNTIME=local",
	}
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	cmd.Stdin, cmd.ExtraFiles = park, []*os.File{signalBarrier}
	cmd.WaitDelay = 3 * time.Second
	liMust(t, cmd.Start())
	joined := false
	interrupt := func(check bool) {
		if joined {
			return
		}
		signalErr := cmd.Process.Signal(syscall.SIGKILL)
		if signalErr != nil {
			// Release our pipe if the signal failed. The child cannot resume the command.
			_ = keepParked.Close()
		}
		waitErr := cmd.Wait()
		joined = true
		if signalErr != nil && !errors.Is(signalErr, os.ErrProcessDone) {
			t.Error("could not signal the owned install child")
		}
		if check {
			if cmd.ProcessState == nil {
				t.Fatal("install child process state was unavailable after joining")
			}
			s, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
			if signalErr != nil || waitErr == nil || !ok || !s.Signaled() || s.Signal() != syscall.SIGKILL {
				t.Fatal("install child did not terminate by the intended signal")
			}
			if out.Len() != 0 || stderr.Len() != 0 {
				t.Fatal("interrupted install emitted unexpected output")
			}
		}
	}
	t.Cleanup(func() { interrupt(false) })
	liMust(t, park.Close())
	liMust(t, signalBarrier.Close())
	liMust(t, barrier.SetReadDeadline(time.Now().Add(10*time.Second)))
	_, err = keepParked.Write([]byte{1})
	liMust(t, err)
	var ready [1]byte
	if _, err := io.ReadFull(barrier, ready[:]); err != nil || ready[0] != 1 {
		t.Fatal("install child did not reach the protected barrier")
	}
	return func() { interrupt(true) }
}

func runInterruptedInstallChild(t *testing.T, row string) {
	t.Helper()
	parent, err := os.Getwd()
	liMust(t, err)
	f := liFixture{parent: parent, home: filepath.Join(parent, "wit"), root: filepath.Join(parent, "cell"),
		dir: filepath.Join(parent, "set"), a: localCellAdapter()}
	if (row != "kept" && row != "before-save" && row != "matching-manifest") ||
		filepath.Dir(parent) != os.Getenv("TMPDIR") || !strings.HasPrefix(filepath.Base(parent), "li-half-") ||
		len(f.root) > install.MaxRootBytes || os.Getenv("WITSELF_HOME") != f.home ||
		os.Getenv("HOME") != filepath.Join(parent, "home") || os.Getenv("DSH_HOME") != filepath.Join(parent, "dsh") ||
		os.Getenv("WITSELF_RUNTIME") != "local" {
		t.Fatal("install child fixture guard failed")
	}
	for _, dir := range []string{parent, f.home, f.root, f.dir, os.Getenv("HOME"), os.Getenv("DSH_HOME")} {
		interruptedInstallPrivateDir(t, dir)
	}
	barrier := os.NewFile(3, "interrupted install barrier")
	if barrier == nil {
		t.Fatal("install child barrier is missing")
	}
	defer func() { _ = barrier.Close() }()
	for _, fd := range []*os.File{os.Stdin, barrier} {
		info, err := fd.Stat()
		if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
			t.Fatal("install child pipe guard failed")
		}
	}
	var start [1]byte
	if _, err := io.ReadFull(os.Stdin, start[:]); err != nil || start[0] != 1 {
		t.Fatal("install child did not receive its parent handshake")
	}
	park := func() {
		_, err := barrier.Write([]byte{1})
		liMust(t, err)
		_, _ = io.ReadFull(os.Stdin, start[:])
		t.Fatal("install child park ended without interruption")
	}

	realStatus, realSave := f.a.status, f.a.save
	installed, saved := false, false
	var first install.StatusResult
	statusCalls := 0
	f.a.install = func(_ context.Context, r install.Request) (localInstallResult, error) {
		if installed || r.Root != f.root || r.SetDir != f.dir {
			t.Fatal("unexpected synthetic install request")
		}
		installed = true
		return localInstallResult{installationID: liID, accountID: liAccount, admission: r.Clock.Now, deadline: r.Expiry,
			operatorToken: func() string { return liOperator }, agentToken: func() string { return liAgent }}, nil
	}
	f.a.status = func(ctx context.Context, root string) (install.StatusResult, error) {
		if !installed || root != f.root {
			t.Fatal("unexpected install status request")
		}
		statusCalls++
		if statusCalls == 2 && saved && row != "before-save" {
			park()
		}
		if statusCalls != 1 {
			t.Fatal("unexpected install status order")
		}
		s, err := realStatus(ctx, root)
		liMust(t, err)
		checkInterruptedInstallStatus(t, row, s)
		first = s
		return s, err
	}
	f.a.save = func(ctx context.Context, name string, account local.Account, operator, agent string) error {
		if saved || statusCalls != 1 || name != interruptedInstallName || operator != liOperator || agent != liAgent ||
			!reflect.DeepEqual(account, interruptedInstallAccount(first.Endpoint)) {
			t.Fatal("install saver input did not match the first status")
		}
		if row == "before-save" {
			park()
		}
		err := realSave(ctx, name, account, operator, agent)
		liMust(t, err)
		saved = true
		return err
	}
	localInstallCommand(t.Context(), f.args("install", interruptedInstallName), f.a, nil, os.Stdout)
	t.Fatal("install command returned before interruption")
}

func checkInterruptedInstallStatus(t *testing.T, row string, s install.StatusResult) {
	t.Helper()
	if s.InstallationID != liID || s.AccountID != interruptedManifestAccount(row) ||
		s.Endpoint != interruptedInstallURL || s.State != "stopped" || s.Ready {
		t.Fatal("real status did not match the stopped installation fixture")
	}
}

const (
	interruptedBindingMissing = 1 << iota
	interruptedOperatorMissing
	interruptedAgentMissing
)

func checkInterruptedInstallSignIn(t *testing.T, selected, sibling local.Account) int {
	t.Helper()
	cfg, err := local.Load()
	liMust(t, err)
	if !reflect.DeepEqual(cfg.Accounts[interruptedSiblingName], sibling) {
		t.Fatal("sibling account binding changed")
	}
	account, bound := cfg.Accounts[interruptedInstallName]
	missing := 0
	expectedAccounts := 1
	if !bound {
		missing = interruptedBindingMissing
	} else {
		expectedAccounts++
		if !reflect.DeepEqual(account, selected) {
			t.Fatal("selected account binding differs from the install status")
		}
	}
	if len(cfg.Accounts) != expectedAccounts {
		t.Fatal("unexpected accounts in disposable configuration")
	}
	home, err := local.Home()
	liMust(t, err)
	if interruptedInstallFileMissing(t, filepath.Join(home, "config.json"), "") {
		t.Fatal("private configuration disappeared")
	}
	for _, item := range []struct {
		name, operator, agent string
		operatorBit, agentBit int
	}{
		{interruptedInstallName, liOperator, liAgent, interruptedOperatorMissing, interruptedAgentMissing},
		{interruptedSiblingName, liOperator + "-sibling", liAgent + "-sibling", 0, 0},
	} {
		op, err := local.TokenPath(item.name)
		liMust(t, err)
		agent, err := local.AgentTokenPath(item.name, "default", "default")
		liMust(t, err)
		if interruptedInstallFileMissing(t, op, item.operator+"\n") {
			if item.operatorBit == 0 {
				t.Fatal("sibling operator file disappeared")
			}
			missing |= item.operatorBit
		}
		if interruptedInstallFileMissing(t, agent, item.agent+"\n") {
			if item.agentBit == 0 {
				t.Fatal("sibling agent file disappeared")
			}
			missing |= item.agentBit
		}
	}
	return missing
}

func interruptedInstallFileMissing(t *testing.T, path, want string) bool {
	t.Helper()
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	liMust(t, err)
	if info.Mode() != 0600 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		t.Fatal("disposable private file has unexpected mode or owner")
	}
	physical, err := filepath.EvalSymlinks(path)
	liMust(t, err)
	if physical != path {
		t.Fatal("disposable private file resolved outside its fixture path")
	}
	if want != "" {
		data, err := os.ReadFile(path)
		liMust(t, err)
		if string(data) != want {
			t.Fatal("disposable private file has unexpected contents")
		}
	}
	return false
}

func removeInterruptedInstall(t *testing.T, f liFixture, row, endpoint string) {
	t.Helper()
	realStatus, realRemove := f.a.status, f.a.remove
	statusCalls, removeCalls := 0, 0
	f.a.status = func(ctx context.Context, root string) (install.StatusResult, error) {
		if root != f.root || statusCalls != 0 {
			t.Fatal("unexpected removal status request")
		}
		statusCalls++
		s, err := realStatus(ctx, root)
		if err != nil {
			t.Fatal("real status failed before removal")
		}
		checkInterruptedInstallStatus(t, row, s)
		if s.Endpoint != endpoint {
			t.Fatal("removal status disagreed with the saved endpoint")
		}
		return s, err
	}
	f.a.remove = func(ctx context.Context, req install.RemoveRequest) (install.RemoveResult, error) {
		if req.Root != f.root || req.InstallationID != liID || statusCalls != 1 || removeCalls != 0 {
			t.Fatal("unexpected real removal request")
		}
		removeCalls++
		got, err := realRemove(ctx, req)
		if err != nil {
			t.Fatal("real removal failed")
		}
		if got.AccountID != interruptedManifestAccount(row) {
			t.Fatal("raw removal account identity contradicts manifest ownership")
		}
		return got, err
	}
	var out bytes.Buffer
	code := localRemoveCommand(t.Context(), f.args("remove", interruptedInstallName), f.a, nil, &out)
	var receipt localCellReceipt
	want := "kept"
	if row == "matching-manifest" {
		want = "cleared"
	}
	if code != 0 || statusCalls != 1 || removeCalls != 1 || bytes.Count(out.Bytes(), []byte{'\n'}) != 1 ||
		!bytes.HasSuffix(out.Bytes(), []byte{'\n'}) || json.Unmarshal(out.Bytes(), &receipt) != nil ||
		receipt.Operation != "remove" || receipt.Outcome != "succeeded" || receipt.SignIn != want {
		t.Fatal("removal did not produce one successful receipt with the expected sign-in disposition")
	}
	if _, err := os.Lstat(f.root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the removed installation directory is still present")
	}
	if _, err := realStatus(t.Context(), f.root); !errors.Is(err, install.StatusNotInstalled) {
		t.Fatal("real status did not confirm the installation was absent")
	}
}
