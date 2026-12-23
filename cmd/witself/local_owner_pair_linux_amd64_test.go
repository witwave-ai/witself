//go:build linux && amd64

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func TestLocalOwnerPair(t *testing.T) {
	for _, state := range []string{"S1", "S2", "S3", "S4"} {
		t.Run(state, func(t *testing.T) {
			for _, row := range []struct{ name, existing string }{
				{"status", ""},
				{"remove", "S3"},
				{"start", ""},
				{"register", ""},
				{"repair", ""},
				{"checkpoint-inspect", "S1"},
				{"checkpoint-create", ""},
				{"checkpoint-delete", "S1"},
				{"checkpoint-repair-journal", ""},
			} {
				if state == row.existing {
					continue
				}
				t.Run(row.name, func(t *testing.T) {
					parent, root := ownerPairFixture(t, state)
					args, wantCode, want := ownerPairInvocation(state, row.name, root)
					before := ownerPairTree(t, parent)

					stdout, stderr, code := ownerPairRun(t, args)
					got := ownerPairDecode(t, stdout)
					if code != wantCode {
						t.Errorf("exit = %d, want %d", code, wantCode)
					}
					if len(stderr) != 0 {
						t.Error("unexpected stderr")
					}
					for _, field := range slices.Sorted(maps.Keys(want)) {
						if !ownerPairEqualJSON(got[field], want[field]) {
							t.Errorf("receipt field %s: got %s", field, ownerPairReceiptDiagnostic(got[field]))
						}
					}
					if len(got) != len(want) {
						t.Errorf("receipt field count = %d, want %d", len(got), len(want))
					}
					ownerPairCompareTree(t, before, ownerPairTree(t, parent))
				})
			}
		})
	}
}

func ownerPairInvocation(state, name, root string) ([]string, int, map[string]any) {
	operation, checkpoint := strings.CutPrefix(name, "checkpoint-")
	args := []string{"local"}
	if checkpoint {
		args = append(args, "checkpoint")
	}
	args = append(args, operation, "--root", root)
	receipt := map[string]any{"operation": operation, "outcome": "refused"}
	if !checkpoint {
		switch operation {
		case "remove":
			args = append(args, "--installation-id", ownerPairInstallation, "--account", "owner-pair-unused")
			receipt["message"] = "There is no installation at this root. If it was removed and its sign-in is still here, delete that with witself account forget."
			receipt["reason"] = "not_installed"
		case "repair":
			if state == "S3" {
				receipt["outcome"], receipt["reason"] = "succeeded", "none"
				receipt["installation_id"] = ownerPairInstallation
				receipt["message"] = "No fault was recorded when this command read the records last, and it did not clear one. " + "Nothing was changed."
				return args, 0, receipt
			}
			receipt["reason"], receipt["record"] = "state_unreadable", "installation"
			receipt["message"] = "Nothing was changed. " + "The record named here is missing, cannot be read, does not match this installation, or cannot be advanced. This command does not replace it."
		default:
			receipt["reason"] = "not_installed"
			if state == "S3" {
				receipt["installation_id"] = ownerPairInstallation
				if operation == "status" {
					delete(receipt, "reason")
					receipt["outcome"], receipt["state"], receipt["ready"] = "succeeded", "unfinished", false
					return args, 0, receipt
				}
				receipt["reason"], receipt["message"] = "unfinished", "Installation, removal or update is unfinished. Check witself local status."
			}
		}
		return args, 1, receipt
	}

	args = append(args, "--checkpoint-mode", "cold-v1")
	receipt["verification"], receipt["notice"] = "not_performed", lcNotice
	listed := map[string]any{"status": "listed", "count": 0, "unknown_count": 0}
	identity := map[string]any{"class": "local_checkpoint_identity_mismatch", "cleanup_incomplete": false}
	switch operation {
	case "inspect":
		receipt["outcome"], receipt["after"] = "succeeded", listed
		return args, 0, receipt
	case "create":
		args = append(args, "--installation-id", ownerPairInstallation, "--pgbin", filepath.Join(filepath.Dir(root), "no-postgres"))
		receipt["before"], receipt["failure"] = listed, identity
		return args, 2, receipt
	case "delete":
		const target = "ckpt_abcdefghijklmnop"
		args = append(args, "--checkpoint-id", target)
		receipt["outcome"], receipt["failure"] = "failed", identity
		receipt["before"], receipt["after"] = listed, listed
		receipt["target"], receipt["presence"] = target, "absent"
		return args, 1, receipt
	case "repair-journal":
		args = append(args, "--confirm", "discard-tail")
		if state == "S4" {
			receipt["outcome"], receipt["journal_status"] = "succeeded", "absent"
			return args, 0, receipt
		}
		receipt["outcome"] = "failed"
		receipt["failure"] = map[string]any{"class": "local_checkpoint_state_unsupported", "cleanup_incomplete": false}
	}
	return args, 1, receipt
}

func ownerPairRun(t *testing.T, args []string) ([]byte, []byte, int) {
	t.Helper()
	dir := t.TempDir()
	out, err := os.CreateTemp(dir, "stdout")
	if err != nil {
		t.Fatal("cannot set up CLI stdout")
	}
	defer func() {
		if err := out.Close(); err != nil {
			t.Error("close owner-pair stdout fixture")
		}
	}()
	stderr, err := os.CreateTemp(dir, "stderr")
	if err != nil {
		t.Fatal("cannot set up CLI stderr")
	}
	defer func() {
		if err := stderr.Close(); err != nil {
			t.Error("close owner-pair stderr fixture")
		}
	}()
	code := func() int {
		oldOut, oldErr := os.Stdout, os.Stderr
		os.Stdout, os.Stderr = out, stderr
		defer func() { os.Stdout, os.Stderr = oldOut, oldErr }()
		return run(args)
	}()
	stdoutBytes, stdoutErr := os.ReadFile(out.Name())
	stderrBytes, stderrErr := os.ReadFile(stderr.Name())
	if stdoutErr != nil || stderrErr != nil {
		t.Fatal("cannot read captured CLI streams")
	}
	return stdoutBytes, stderrBytes, code
}

func ownerPairDecode(t *testing.T, output []byte) map[string]any {
	t.Helper()
	if bytes.Count(output, []byte{'\n'}) != 1 || !bytes.HasPrefix(output, []byte{'{'}) ||
		!bytes.HasSuffix(output, []byte("}\n")) || !lcaUniqueKeys(json.NewDecoder(bytes.NewReader(output))) {
		t.Fatal("stdout is not one JSON receipt with unique keys")
	}
	var receipt map[string]any
	decoder := json.NewDecoder(bytes.NewReader(output))
	decoder.UseNumber()
	if decoder.Decode(&receipt) != nil || decoder.Decode(new(any)) != io.EOF {
		t.Fatal("stdout contains malformed or extra JSON")
	}
	return receipt
}

func ownerPairEqualJSON(got, want any) bool {
	actual, actualErr := json.Marshal(got)
	expected, expectedErr := json.Marshal(want)
	return actualErr == nil && expectedErr == nil && bytes.Equal(actual, expected)
}

func ownerPairReceiptDiagnostic(value any) string {
	switch v := value.(type) {
	case nil:
		return "<absent or null>"
	case string:
		switch v {
		case "status", "remove", "start", "register", "repair", "inspect", "create", "delete", "repair-journal",
			"refused", "failed", "succeeded", "not_installed", "unfinished", "ready",
			"state_unreadable", "installation", "none", "absent", "present", "unknown", "not_performed",
			"listed", "busy", "unowned", "unavailable", "local_checkpoint_identity_mismatch", "local_checkpoint_state_unsupported":
			return v
		}
	case map[string]any:
		if status, ok := v["status"]; ok {
			return "status " + ownerPairReceiptDiagnostic(status)
		}
		if class, ok := v["class"]; ok {
			return "class " + ownerPairReceiptDiagnostic(class)
		}
	}
	return "<different value>"
}

const ownerPairInstallation = "lc_owner_pair"

func ownerPairFixture(t *testing.T, state string) (parent, root string) {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	t.Setenv("WITSELF_RUNTIME", "owner-pair-test")

	base, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		t.Fatal("fixture temp directory is unavailable")
	}
	// MkdirTemp adds up to ten decimal digits. Keep the service socket
	// address within its Linux limit even with a long caller-supplied TMPDIR.
	if len(filepath.Join(base, "p0123456789", "r", "service", "control.sock")) > 107 {
		base, err = filepath.EvalSymlinks("/tmp")
		if err != nil {
			t.Fatal("short fixture temp directory is unavailable")
		}
	}
	parent, err = os.MkdirTemp(base, "p")
	if err != nil {
		t.Fatal("cannot create fixture parent")
	}
	binding := ownerPairPrivateDirectory(t, parent)
	t.Cleanup(func() {
		now, err := os.Lstat(parent)
		if err != nil || !os.SameFile(binding, now) {
			t.Error("fixture parent changed identity before cleanup")
			return
		}
		if os.RemoveAll(parent) != nil {
			t.Error("cannot clean fixture parent")
		}
	})
	root = filepath.Join(parent, "r")
	if len(filepath.Join(root, "service", "control.sock")) > 107 {
		t.Fatal("fixture service socket would exceed its address limit")
	}
	if os.Mkdir(root, 0700) != nil {
		t.Fatal("cannot create fixture root")
	}
	ownerPairPrivateDirectory(t, root)
	ownerPairWrite(t, filepath.Join(parent, "sibling"), "sibling sentinel")
	switch state {
	case "S1":
	case "S2":
		ownerPairWrite(t, filepath.Join(root, "unrelated"), "unrelated data")
	case "S3":
		if trust.CreateInstallation(t.Context(), root, ownerPairInstallation) != nil {
			t.Fatal("cannot publish fixture installation marker and fences")
		}
	case "S4":
		owner := filepath.Join(root, ".owner.lock")
		ownerPairWrite(t, owner, "")
		// Hold a reference without taking a lock so unlink-and-create cannot
		// recycle the original inode before the comparison.
		file, err := os.OpenFile(owner, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			t.Fatal("cannot retain the fixture owner lock inode")
		}
		t.Cleanup(func() {
			if file.Close() != nil {
				t.Error("cannot close the fixture owner lock reference")
			}
		})
	default:
		t.Fatal("unknown fixture state")
	}
	return parent, root
}

func ownerPairPrivateDirectory(t *testing.T, path string) fs.FileInfo {
	t.Helper()
	physical, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(path) || physical != path {
		t.Fatal("fixture directory is not physical and absolute")
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode() != fs.ModeDir|0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		t.Fatal("fixture directory lacks private mode or ownership")
	}
	return info
}

func ownerPairWrite(t *testing.T, path, body string) {
	t.Helper()
	if os.WriteFile(path, []byte(body), 0600) != nil {
		t.Fatal("cannot write private fixture file")
	}
}

type ownerPairEntry struct {
	info fs.FileInfo
	body string
}

func ownerPairTree(t *testing.T, parent string) map[string]ownerPairEntry {
	t.Helper()
	tree := make(map[string]ownerPairEntry)
	err := filepath.WalkDir(parent, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		label, err := filepath.Rel(parent, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		item := ownerPairEntry{info: info}
		switch {
		case info.Mode().IsRegular():
			file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
			if err != nil {
				return err
			}
			data, readErr := io.ReadAll(file)
			if err := errors.Join(readErr, file.Close()); err != nil {
				return err
			}
			item.body = string(data)
		case info.Mode()&fs.ModeSymlink != 0:
			item.body, err = os.Readlink(path)
			if err != nil {
				return err
			}
		}
		tree[label] = item
		return nil
	})
	if err != nil {
		t.Fatal("cannot snapshot the fixture tree")
	}
	return tree
}

func ownerPairCompareTree(t *testing.T, before, after map[string]ownerPairEntry) {
	t.Helper()
	for _, label := range slices.Sorted(maps.Keys(after)) {
		if _, ok := before[label]; !ok {
			t.Fatalf("fixture tree added %s", ownerPairLabel(label))
		}
	}
	for _, label := range slices.Sorted(maps.Keys(before)) {
		previous := before[label]
		current, ok := after[label]
		if !ok {
			t.Fatalf("fixture tree removed %s", ownerPairLabel(label))
		}
		if previous.info.Mode() != current.info.Mode() || previous.info.Size() != current.info.Size() ||
			!os.SameFile(previous.info, current.info) || previous.body != current.body {
			t.Fatalf("fixture tree changed %s", ownerPairLabel(label))
		}
	}
}

func ownerPairLabel(label string) string {
	switch label {
	case ".", "sibling", "r", "r/unrelated", "r/.owner.lock", "r/.service-host.lock",
		"r/run", "r/run/operation.lock", "r/owner-pair-extra":
		return label
	default:
		return "<other fixture entry>"
	}
}
