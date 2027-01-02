//go:build windows

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeBatchClient writes client.cmd, which hands its arguments on as the files
// of npm do, to a program that prints each of them on a line of its own.
func writeBatchClient(t *testing.T, folder string) string {
	t.Helper()
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	writeTestProgram(t, filepath.Join(folder, "program"), "#!/bin/sh\nprintf '[%s]\\n' \"$@\"\n")
	return writeBatchFile(t, filepath.Join(folder, "client.cmd"), "@\"%~dp0program.exe\" %*\r\n")
}

func writeBatchFile(t *testing.T, path, text string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// runClient also fails the test when an argument started a command of its own,
// which writes the file "second".
func runClient(t *testing.T, client string, args ...string) (output, problems string, err error) {
	t.Helper()
	cmd := providerCommandContext(context.Background(), client, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr, cmd.Dir = &stdout, &stderr, t.TempDir()
	err = cmd.Run()
	if _, missing := os.Stat(filepath.Join(cmd.Dir, "second")); missing == nil {
		t.Errorf("an argument of %q started a second command", args)
	}
	return stdout.String(), stderr.String(), err
}

var secondCommandArguments = []string{
	"&echo x>second", `"&echo x>second&"`, `" & echo x>second & "`, `\"&echo x>second&\"`, `^"&echo x>second&^"`, ">second",
	"%CMDCMDLINE:~-1%&echo x>second", "%CMDCMDLINE:~-1%&echo x>second&%CMDCMDLINE:~-1%", "!CMDCMDLINE:~-1!&echo x>second",
}

func TestBatchFileHandsArgumentsOn(t *testing.T) {
	args := append([]string{
		"mcp", "", "a b", "a\tb", " ", `{"command":"C:\\Users\\John Smith\\w.exe","args":["a b","c & d"]}`, `say "x y" & z`, `a\" b\\"`,
		"a&b", "a|b", "<a>", "100%", "%PATH%", "!PATH!", "^", "(a)", "a,b;c=d", "*", `C:\dir\`, `C:\a dir\`, `\\`, "é 日本",
	}, secondCommandArguments...)
	want := "[" + strings.Join(args, "]\n[") + "]\n"
	for name, folder := range map[string]string{"plain": "plain", "space": "John Smith", "signs": "A & B (%PATH%) ^ !"} {
		t.Run(name, func(t *testing.T) {
			output, problems, err := runClient(t, writeBatchClient(t, filepath.Join(t.TempDir(), folder)), args...)
			if err != nil || output != want || problems != "" {
				t.Errorf("the program received\n%swant\n%sstderr %q, %v", output, want, problems, err)
			}
		})
	}
}

// A batch file that uses call reads the line again and can change an argument
// with a %, but no argument starts a second command there either.
func TestBatchFileWithCallStartsNoSecondCommand(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "John Smith")
	writeBatchClient(t, folder)
	outer := writeBatchFile(t, filepath.Join(folder, "outer.cmd"), "@call \"%~dp0client.cmd\" %*\r\n")
	if output, problems, err := runClient(t, outer, "mcp", "a b"); err != nil || output != "[mcp]\n[a b]\n" {
		t.Fatalf("output %q, stderr %q, %v", output, problems, err)
	}
	for _, arg := range secondCommandArguments {
		_, _, _ = runClient(t, outer, arg)
	}
}

func TestBatchFileRefusesWhatItCannotHandOn(t *testing.T) {
	client := writeBatchClient(t, t.TempDir())
	for arg, reason := range map[string]string{
		"a\n&echo x>second": "line break", "a\r&echo x>second": "line break", `5" disk`: "unpaired quotation mark",
	} {
		output, _, err := runClient(t, client, "mcp", arg)
		if err == nil || !strings.Contains(err.Error(), "client.cmd is a batch file") || !strings.Contains(err.Error(), reason) || output != "" {
			t.Errorf("start with %q = %v, output %q; want a refusal that names the %s", arg, err, output, reason)
		}
	}
}

func TestBatchFileIsKnownByEveryName(t *testing.T) {
	folder := t.TempDir()
	client := writeBatchClient(t, folder)
	old := writeBatchFile(t, filepath.Join(folder, "old.BAT"), "@\"%~dp0program.exe\" %*\r\n")
	for _, name := range []string{client, strings.TrimSuffix(client, ".cmd"), client + " ", client + ". .", old} {
		if output, problems, err := runClient(t, name, ">second"); err != nil || output != "[>second]\n" {
			t.Errorf("start %q: output %q, stderr %q, %v", filepath.Base(name), output, problems, err)
		}
	}
	program := filepath.Join(folder, "program.exe")
	if cmd := providerCommandContext(context.Background(), program, "a b"); cmd.Path != program || cmd.SysProcAttr != nil || cmd.Err != nil {
		t.Errorf("a program that is no batch file starts as %q with %+v, %v", cmd.Path, cmd.SysProcAttr, cmd.Err)
	}
}
