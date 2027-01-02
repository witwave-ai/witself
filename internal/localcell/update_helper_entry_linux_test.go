package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

func TestUpdateHelperRealPrograms(t *testing.T) {
	for _, name := range []string{"witself", "witself-service-host"} {
		t.Run(name, func(t *testing.T) {
			binary := filepath.Join(t.TempDir(), name)
			build := exec.CommandContext(t.Context(), "go", "build", "-p=2", "-buildvcs=false", "-o", binary, "./cmd/"+name)
			build.Dir = "../.."
			if output, err := build.CombinedOutput(); err != nil {
				diagnostic := regexp.MustCompile(`[[:xdigit:]]{64,}`).ReplaceAllString(err.Error()+"\n"+string(output), "<hex>")
				t.Fatalf("build real command: %s", diagnostic)
			}
			f := newUpdateProcessFixture(t)
			updateHoldCheck(t, f.store.beginUpdatePermit(t.Context(), f.intent))
			checkRealUpdateHelperRefusals(t, binary, f)
			t.Run("permitted_exec", func(t *testing.T) {
				checkRealUpdateHelperExec(t, binary, f)
			})
		})
	}
}

func checkRealUpdateHelperExec(t *testing.T, binary string, f updateProcessFixture) {
	t.Helper()
	child, input, _ := startRawUpdateProcess(t, binary, f)
	intent, err := json.Marshal(f.intent)
	updateHoldCheck(t, err)
	binding, err := f.store.writeUpdatePermit(t.Context(), f.intent, updatePermitBinding{
		Intent: updateProgressDigest(intent), PID: child.PID, Identity: child.Identity,
	})
	updateHoldCheck(t, err)
	permission, err := f.store.writeUpdatePermit(t.Context(), f.intent, updatePermitPermission{Binding: binding})
	updateHoldCheck(t, err)
	args, err := buildUpdateProcessArgv(f.program(), f.args()[1:])
	updateHoldCheck(t, err)
	packet, err := json.Marshal(updateProcessGrant{Permission: permission, Args: args, Env: f.environment()})
	updateHoldCheck(t, err)
	_, err = input.Write(packet)
	updateHoldCheck(t, err)
	updateHoldCheck(t, input.Close())
	effect := waitUpdateProcessEffect(t, f.marker())
	if effect.PID != child.PID {
		t.Fatal("admitted program did not replace the real helper in the same process")
	}
	if !effect.Program {
		t.Fatal("admitted program did not receive its absolute path at argv[0]")
	}
	if !effect.Arguments {
		t.Fatal("admitted program did not receive the whole argument tail in order")
	}
	if !effect.Env || !effect.clean() {
		t.Fatal("admitted program did not receive the private environment and closed helper pipes")
	}
}

func checkRealUpdateHelperRefusals(t *testing.T, binary string, f updateProcessFixture) {
	t.Helper()
	root, operation, attempt := f.store.cell.cfg.Root, f.intent.Scope.Operation, f.intent.Attempt
	values := []string{root, operation, attempt}
	before := updateHelperTree(t, root)
	for _, row := range []struct {
		name      string
		args      []string
		noInput   bool
		noReady   bool
		readyFile bool
	}{
		{name: "made_up_root", args: []string{filepath.Join(t.TempDir(), "absent"), operation, attempt}},
		{name: "made_up_operation", args: []string{root, "update_ffffffffffffffff", attempt}},
		{name: "made_up_attempt", args: []string{root, operation, "attempt_ffffffffffffffff"}},
		{name: "short", args: values[:2]},
		{name: "long", args: append(slices.Clone(values), "extra")},
		{name: "without_pipes", args: values, noInput: true, noReady: true},
		{name: "without_permit_pipe", args: values, noInput: true},
		{name: "without_ready_pipe", args: values, noReady: true},
		{name: "ready_descriptor_is_file", args: values, readyFile: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), updateProcessTestLimit)
			defer cancel()
			cmd := exec.CommandContext(ctx, binary, append([]string{updateProcessHelperArgument}, row.args...)...)
			home := t.TempDir()
			cmd.Env = []string{"HOME=" + home, "WITSELF_HOME=" + home, "DSH_HOME=" + home}
			cmd.Dir = f.store.cell.path("journal", "updates", operation)
			if !row.noInput {
				cmd.Stdin = bytes.NewReader(nil)
			}
			var ready, writer *os.File
			switch {
			case row.readyFile:
				file, err := os.CreateTemp(t.TempDir(), "ready")
				updateHoldCheck(t, err)
				defer func() { _ = file.Close() }()
				cmd.ExtraFiles = []*os.File{nil, file}
				ready = file
			case !row.noReady:
				var err error
				ready, writer, err = os.Pipe()
				updateHoldCheck(t, err)
				defer func() { _ = ready.Close(); _ = writer.Close() }()
				cmd.ExtraFiles = []*os.File{nil, writer}
			}
			output, err := cmd.CombinedOutput()
			var failure *exec.ExitError
			if !errors.As(err, &failure) || failure.ExitCode() != 125 {
				t.Fatalf("private invocation did not exit 125: %v", err)
			}
			if len(output) != 0 {
				t.Fatal("private invocation wrote to stdout or stderr")
			}
			switch {
			case writer != nil:
				updateHoldCheck(t, writer.Close())
			case row.readyFile:
				_, err := ready.Seek(0, io.SeekStart)
				updateHoldCheck(t, err)
			}
			if ready != nil {
				data, err := io.ReadAll(io.LimitReader(ready, 1))
				updateHoldCheck(t, err)
				if len(data) != 0 {
					t.Fatal("refused invocation wrote a readiness record")
				}
			}
			f.read(t, updatePermitIntentOnly)
			assertUpdateProcessNoEffect(t, f.marker())
			if !maps.Equal(before, updateHelperTree(t, root)) {
				t.Fatal("refused invocation changed the installation")
			}
			if row.args[0] != root {
				if _, err := os.Lstat(row.args[0]); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("refused invocation created the made-up installation")
				}
			}
			entries, err := os.ReadDir(home)
			updateHoldCheck(t, err)
			if len(entries) != 0 {
				t.Fatal("private invocation wrote to the ordinary command home")
			}
		})
	}
}

func updateHelperTree(t *testing.T, root string) map[string][3]int64 {
	t.Helper()
	tree := make(map[string][3]int64)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		tree[path] = [3]int64{int64(info.Mode()), info.Size(), info.ModTime().UnixNano()}
		return nil
	})
	updateHoldCheck(t, err)
	return tree
}

func TestBuildUpdateProcessArgv(t *testing.T) {
	path := "/installed/program"
	tail := []string{"--private-order", "", "two words"}
	t.Run("joins", func(t *testing.T) {
		got, err := buildUpdateProcessArgv(path, tail)
		if err != nil || !slices.Equal(got, append([]string{path}, tail...)) {
			t.Fatal("program path and argument tail were not joined in order")
		}
	})
	for _, row := range []struct{ name, path string }{
		{"relative", "installed/program"},
		{"unclean", "/installed/../program"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got, err := buildUpdateProcessArgv(row.path, tail); !errors.Is(err, errUpdateProcess) || got != nil {
				t.Fatal("invalid program path produced an argument vector")
			}
		})
	}
}

func TestLaunchUpdateProcessRefusesInvalidArgv(t *testing.T) {
	for _, row := range []struct{ name, path string }{
		{"empty", ""},
		{"relative", "candidate"},
		{"unclean", "/installed/../candidate"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateProcessFixture(t)
			var args []string
			if row.path != "" {
				args = append([]string{row.path}, f.args()[1:]...)
			}
			attempt := f.store.cell.path("journal", "updates", f.intent.Scope.Operation, "permits", f.intent.Attempt)
			assertAbsent := func() {
				t.Helper()
				if _, err := os.Lstat(attempt); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("invalid argument vector created an attempt directory")
				}
			}
			assertAbsent()
			p, err := launchUpdateProcess(t.Context(), f.store, f.intent, args, f.environment(), nil, nil)
			stopUpdateProcess(t, p)
			assertAbsent()
			if !errors.Is(err, errUpdateProcess) || p.PID != 0 || p.Handle != nil {
				t.Fatal("invalid argument vector reached process launch")
			}
		})
	}
}
