//go:build linux || darwin

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// When a printed command invokes this test binary, return its argv to
// the parent without starting the whole test suite recursively.
func init() {
	if os.Getenv("OWNER_ECHO_ARGUMENTS") == "yes" && len(os.Args) > 1 && (os.Args[1] == "rehearse" || os.Args[1] == "finish") {
		_, _ = os.Stdout.WriteString(strings.Join(os.Args, "\x00"))
		os.Exit(0)
	}
}

func TestPrintedCommands(t *testing.T) {
	exe, err := os.Executable()
	must(t, err)
	dir := filepath.Join(t.TempDir(), "owner's $folder")
	must(t, os.Mkdir(dir, 0700))
	if os.Getenv("OWNER_COMMAND_CHILD") != "yes" {
		// Exercise the executable path itself as well as the working directory.
		path := filepath.Join(dir, command)
		must(t, os.WriteFile(path, load(t, exe), 0700))
		cmd := exec.CommandContext(t.Context(), path, "-test.run=^TestPrintedCommands$")
		cmd.Env = append(os.Environ(), "OWNER_COMMAND_CHILD=yes", "GORACE=atexit_sleep_ms=0")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("command child failed: %v %s", err, output)
		}
		return
	}
	f := fixtureFor(t, 0)
	f.dir = dir
	f.buildCeremony()
	check := func(out, action string, extra ...string) string {
		t.Helper()
		_, line, ok := strings.Cut(out, "\nnext: ")
		line = strings.TrimSuffix(line, "\n")
		if !ok || !strings.HasPrefix(line, quote(exe)+" "+action+" ") || strings.Contains(line, "\n") {
			t.Fatal("missing absolute quoted command")
		}
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", line)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "OWNER_ECHO_ARGUMENTS=yes")
		data, err := cmd.Output()
		must(t, err)
		if !slices.Equal(strings.Split(string(data), "\x00"), append([]string{exe}, f.args(action, extra...)...)) {
			t.Fatal("printed command changed argv")
		}
		return line
	}
	run := func(step int) string {
		t.Helper()
		out, err := f.execute(f.step(step))
		must(t, err)
		return out
	}
	check(run(0), "rehearse")
	check(run(1), "rehearse", "--result", "/absolute/path/to/result.txt")
	check(run(2), "finish", "--signature", "/absolute/path/to/signature")
	value := testTag + ":" + sum(load(t, f.path("document", docFile)))
	publish := check(run(3), "finish", "--publish", value)
	for _, step := range []int{0, 2} {
		if check(run(step), "finish", "--publish", value) != publish {
			t.Fatal("lost publish confirmation")
		}
	}
	f.refuse("already_signed", f.step(3), "run "+publish)
	check(run(1), "rehearse", "--result", "/absolute/path/to/result.txt")
	check(run(4), "finish", "--result", "/absolute/path/to/result.txt")
	for _, name := range []string{"rehearsal", "published"} {
		must(t, os.Mkdir(f.path(name, "installed"), 0700))
		must(t, write(f.path(name, "result.txt"), []byte("old")))
		step, action := 1, "rehearse"
		if name == "published" {
			step, action = 4, "finish"
		}
		out := run(step)
		containsAll(t, out, "Remove "+quote(f.path(name, "installed"))+" first.", "Remove "+quote(f.path(name, "result.txt"))+" first.", "Copy "+quote(f.path(name)))
		check(out, action, "--result", "/absolute/path/to/result.txt")
	}
}

func TestKeptResults(t *testing.T) {
	f := fixtureFor(t, 0)
	f.buildCeremony()
	f.advance(0, 4)
	for _, row := range []struct {
		name, other string
		step        int
	}{
		{"rehearsal", "published", 2}, {"published", "rehearsal", 5},
	} {
		t.Run(row.name, func(t *testing.T) {
			g := f.clone(t)
			kept := g.path(row.name + "-result.txt")
			old := g.result(row.other)
			must(t, os.WriteFile(kept, old, 0600))
			g.refuse("result", g.step(row.step), quote(kept)+" was kept from an earlier check and does not fit; remove it and retry")
			if !matches(kept, old) {
				t.Fatal("overwrote earlier result")
			}
			must(t, os.Remove(kept))
			g.advance(row.step, row.step)
			if !matches(kept, g.result(row.name)) {
				t.Fatal("retry failed to retain the accepted result")
			}
		})
	}
}

func TestResultAdvice(t *testing.T) {
	f := fixtureFor(t, 0)
	f.advance(0, 1)
	result := f.result("rehearsal")
	path := filepath.Join(f.dir, "result.txt")
	args := f.args("rehearse", "--result", path)
	for _, bad := range [][]byte{
		append(slices.Clone(result), '\n'), result[:len(result)-1],
		bytes.ReplaceAll(result, []byte("\n"), []byte("\r\n")),
		append([]byte("\ufeff"), result...),
		bytes.Replace(result, []byte("today"), []byte("to\rday"), 1),
	} {
		must(t, os.WriteFile(path, bad, 0600))
		f.refuse("result", args, "not the eight lines that install-check.sh wrote", "copy the original file again without opening or converting it")
	}
	must(t, os.WriteFile(path, bytes.Replace(result, []byte("Linux x86_64"), []byte("Darwin arm64"), 1), 0600))
	f.refuse("result", args, "platform line", "Linux x86_64")
	f.advance(2, 2)
	for _, path := range []string{"relative", "/dir/", "/a//b", "/dir/../x"} {
		f.refuse("arguments", f.args("rehearse", "--result", path), "give --result a full path that begins with / and has no final slash, // or ..")
	}
}

func TestInstallCheckRefusals(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("NOT RUN: Linux installer check")
	}
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	dir := t.TempDir()
	t.Setenv("PATH", dir+":/usr/bin:/bin")
	script := filepath.Join(dir, "install-check.sh")
	must(t, write(script, installCheck))
	must(t, write(filepath.Join(dir, installer), []byte("exit 42\n")))
	run := func(platform, reason string) {
		t.Helper()
		uname := "#!/bin/sh\n[ \"$*\" = '-s -m' ] || exit 3\necho '" + platform + "'\n"
		must(t, os.WriteFile(filepath.Join(dir, "uname"), []byte(uname), 0700))
		got, err := exec.CommandContext(t.Context(), "sh", script, testTag).CombinedOutput()
		if err == nil || string(got) != reason+"\n" {
			t.Fatal("wrong installer refusal")
		}
	}
	run("Darwin arm64", "Run this check on Linux x86_64.")
	installed := filepath.Join(dir, "installed")
	if _, err := os.Stat(installed); !os.IsNotExist(err) {
		t.Fatal("created installed on the wrong system")
	}
	must(t, os.Mkdir(installed, 0700))
	run("Linux x86_64", "Remove the 'installed' directory here, or copy the original folder again.")
}
