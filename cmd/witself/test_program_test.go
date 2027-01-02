package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	testProgramFirstLine = "#!/bin/sh\n"
	testProgramStartEnv  = "WITSELF_TEST_PROGRAM_START"
)

// The shell is looked up before any test replaces PATH.
var testProgramShell = findTestProgramShell()

// writeTestProgram makes the "#!/bin/sh" script a program that the product can
// start as the command of a provider, and returns the path to start. Always
// use the returned path: on Windows it ends in .exe.
//
//	cli := writeTestProgram(t, filepath.Join(home, "codex"), "#!/bin/sh\nexit 0\n")
//	t.Setenv("CODEX_CLI_PATH", cli)
//
// Call it again with the same path, or with the returned one, to change the
// script, also while the program runs.
//
// Windows starts no scripts. There the program is this test binary under
// another name, the script lies beside it with ".sh" added to the name, and
// TestMain runs it with the sh.exe of Git for Windows, which must be installed;
// one start takes about 0.1 s. The script sees the same arguments, $0, $PWD,
// input, output, folder, environment and exit code as on the other systems, and
// the tools of /bin and /usr/bin come first in its PATH. What differs there:
//   - A path in "$1" or a variable keeps its backslashes. Quote it, print it
//     with printf instead of echo, and read a line with "read -r".
//   - pwd, and $PWD after a cd, print the form /c/Users/x.
//   - providerCommandContext ends the program together with the shell and all
//     that it started. After a plain Kill they run on until the script ends.
//
// The program shares its content and its access rights with the running test
// binary, so a test never writes to it and never changes its mode. Removing it
// is fine once it has ended.
func writeTestProgram(t testing.TB, path, script string) string {
	t.Helper()
	body, ok := strings.CutPrefix(script, testProgramFirstLine)
	if !ok {
		t.Fatalf("the script of %s does not start with #!/bin/sh", path)
	}
	if runtime.GOOS != "windows" {
		if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if testProgramShell == "" {
		t.Fatal(`Git for Windows was not found: its usr\bin\sh.exe runs the scripts of these tests`)
	}
	if !strings.EqualFold(filepath.Ext(path), ".exe") {
		path += ".exe"
	}
	// As on the other systems, the first line names the shell to start.
	if err := os.WriteFile(path+".sh", []byte("#!"+testProgramShell+"\n"+body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := placeTestBinary(path); err != nil {
		t.Fatal(err)
	}
	// Windows cannot remove a program that runs, and t.TempDir does not wait.
	t.Cleanup(func() {
		deadline := time.Now().Add(15 * time.Second)
		for {
			err := os.Remove(path)
			if err == nil || errors.Is(err, fs.ErrNotExist) {
				return
			}
			if time.Now().After(deadline) {
				t.Errorf("the program still runs after the test: %v", err)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
	return path
}

// placeTestBinary links this test binary to path. Another drive needs a copy,
// whose first start can take many seconds because of the virus scan. A program
// that is already there stays, it may be running.
func placeTestBinary(path string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	want, err := os.Stat(self)
	if err != nil {
		return err
	}
	if have, err := os.Stat(path); err == nil && have.Size() == want.Size() {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if os.Link(self, path) == nil {
		return nil
	}
	raw, err := os.ReadFile(self)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o700)
}

func findTestProgramShell() string {
	if runtime.GOOS != "windows" {
		return ""
	}
	var folders []string
	if git, err := exec.LookPath("git"); err == nil {
		// git.exe lies in cmd, bin or mingw64\bin of the installation.
		folder := filepath.Dir(git)
		folders = append(folders, filepath.Dir(folder), filepath.Dir(filepath.Dir(folder)))
	}
	if programs := os.Getenv("ProgramFiles"); programs != "" {
		folders = append(folders, filepath.Join(programs, "Git"))
	}
	for _, folder := range folders {
		shell := filepath.Join(folder, "usr", "bin", "sh.exe")
		if info, err := os.Stat(shell); err == nil && info.Mode().IsRegular() {
			return shell
		}
	}
	return ""
}

// runTestProgram runs the script beside this binary, if there is one, and
// returns its exit code. Without a script it lets TestMain go on only under the
// name that go test gives, so that a stand-in never runs the tests.
func runTestProgram() (code int, ran bool) {
	if runtime.GOOS != "windows" {
		return 0, false
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 126, true
	}
	script, err := os.ReadFile(self + ".sh")
	if errors.Is(err, fs.ErrNotExist) && (os.Getenv("CURATOR_TEST_PROCESS") != "" || strings.HasSuffix(strings.ToLower(self), ".test.exe")) {
		return 0, false
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s is neither named *.test.exe nor a program with a script: %v\n", self, err)
		return 126, true
	}
	shell, _, _ := strings.Cut(strings.TrimPrefix(string(script), "#!"), "\n")
	code, err = startTestProgram(self, shell)
	if err != nil {
		fmt.Fprintf(os.Stderr, "run the script of %s: %v\n", self, err)
		return 126, true
	}
	return code, true
}

func startTestProgram(self, shell string) (int, error) {
	// The shell of Git expands and unquotes the arguments of a Windows caller,
	// and rewrites some variables, so a small file sets both as they are.
	start, err := os.CreateTemp(filepath.Dir(self), filepath.Base(self)+".*.start")
	if err != nil {
		return 0, err
	}
	defer func() { _ = os.Remove(start.Name()) }()
	var text strings.Builder
	fmt.Fprintf(&text, "unset %s\nBASH_ARGV0=%s\n", testProgramStartEnv, shellQuote(self))
	for _, name := range []string{"HOME", "TMPDIR", "TMP", "TEMP"} {
		if value, ok := os.LookupEnv(name); ok {
			fmt.Fprintf(&text, "export %s=%s\n", name, shellQuote(value))
		} else {
			fmt.Fprintf(&text, "unset %s\n", name)
		}
	}
	if folder, err := os.Getwd(); err == nil {
		fmt.Fprintf(&text, "PWD=%s\n", shellQuote(folder))
	}
	text.WriteString("PATH=/usr/bin${PATH:+:$PATH}\nset --")
	for _, arg := range os.Args[1:] {
		text.WriteString(" " + shellQuote(arg))
	}
	fmt.Fprintf(&text, "\n. %s\n", shellQuote(filepath.ToSlash(self)+".sh"))
	_, err = start.WriteString(text.String())
	if err := errors.Join(err, start.Close()); err != nil {
		return 0, err
	}

	cmd := exec.Command(shell, "-c", `. "$`+testProgramStartEnv+`"`)
	cmd.Args[0] = "sh"
	cmd.Env = append(os.Environ(), testProgramStartEnv+"="+filepath.ToSlash(start.Name()))
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), nil
	}
	return 0, err
}

// shellQuote writes a carriage return as an escape, because the shell of Git
// drops one that stands in a script.
func shellQuote(value string) string {
	return "'" + strings.NewReplacer("'", `'\''`, "\r", `'$'\r''`).Replace(value) + "'"
}

func TestProgramScript(t *testing.T) {
	run := func(t *testing.T, input, program string, args ...string) (output, problems string, code int) {
		t.Helper()
		cmd := exec.Command(program, args...)
		var stdout, stderr bytes.Buffer
		cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(input), &stdout, &stderr
		cmd.Dir = t.TempDir()
		// A star must not become the names of these files.
		for _, name := range []string{"one", "two"} {
			if err := os.WriteFile(filepath.Join(cmd.Dir, name), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		var exit *exec.ExitError
		if err := cmd.Run(); err != nil && !errors.As(err, &exit) {
			t.Fatal(err)
		}
		return stdout.String(), stderr.String(), cmd.ProcessState.ExitCode()
	}

	t.Run("arguments", func(t *testing.T) {
		program := writeTestProgram(t, filepath.Join(t.TempDir(), "with space"), testProgramFirstLine+"printf '[%s]\\n' \"$#\" \"$@\"\n")
		for _, args := range [][]string{
			nil,
			{""},
			{"-test.run=.", "-test.v", "--version"},
			{
				"", "a  b", `say "x y"`, `"`, `it's`, `''`, `C:\new folder\t\`, `\\`, `{"k":["C:\\a b",null]}`, "*", "?ne", "[ot]*", "{a,b}", "~",
				"%PATH%", "100%", "$HOME `date` $(date)", "a=b", "@one", "/bin/x", "--dir=/opt/x:/opt/y", "a\nb\n", "a\r\nb\r", "\t", "é 日本", "#", "!", "^", "&|<>();", "",
			},
		} {
			want := fmt.Sprintf("[%d]\n", len(args))
			for _, arg := range args {
				want += "[" + arg + "]\n"
			}
			if output, problems, code := run(t, "", program, args...); output != want || problems != "" || code != 0 {
				t.Errorf("output = %q, want %q; stderr %q, code %d", output, want, problems, code)
			}
		}
	})

	t.Run("names and folder", func(t *testing.T) {
		program := writeTestProgram(t, filepath.Join(t.TempDir(), "named"), testProgramFirstLine+"printf '%s\\n' \"$0\" \"$PWD\" \"$HOME\" \"$TMPDIR\" \"$STAND_IN_JSON\"; /bin/cat one; [ -f two ]\n")
		folder, home, temp, value := t.TempDir(), t.TempDir(), t.TempDir(), `{"path":"C:\\a b"}`
		t.Setenv("TMPDIR", temp)
		t.Setenv("STAND_IN_JSON", value)
		setTestHome(t, home)
		for name, text := range map[string]string{"one": "here\n", "two": ""} {
			if err := os.WriteFile(filepath.Join(folder, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command(program)
		cmd.Dir = folder
		output, err := cmd.CombinedOutput()
		if want := strings.Join([]string{program, folder, home, temp, value, "here\n"}, "\n"); err != nil || string(output) != want {
			t.Fatalf("output = %q, %v; want %q", output, err, want)
		}
	})

	t.Run("paths and tools", func(t *testing.T) {
		folder := filepath.Join(t.TempDir(), "a folder")
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		log := filepath.Join(folder, "log")
		t.Setenv("STAND_IN_LOG", log)
		t.Setenv("STAND_IN_GONE", filepath.Join(folder, "gone"))
		// Only the program's own folder is left in PATH, as in many tests.
		t.Setenv("PATH", folder)
		program := writeTestProgram(t, filepath.Join(folder, "tools"), testProgramFirstLine+`
[ -f "$STAND_IN_LOG" ] && exit 9
: > "$STAND_IN_GONE"
[ -f "$STAND_IN_GONE" ] || exit 8
/bin/rm -f "$STAND_IN_GONE"
[ -e "$STAND_IN_GONE" ] && exit 7
printf '%s\n' "first $1" > "$STAND_IN_LOG"
/bin/cat >> "$STAND_IN_LOG" <<'END'
second \n "line"
END
/usr/bin/awk 'BEGIN { print "third" }' >> "$STAND_IN_LOG"
/usr/bin/grep -q 'second' "$STAND_IN_LOG" || exit 6
/bin/mkdir "$STAND_IN_GONE" || exit 5
while read -r line; do printf '<%s>\n' "$line"; done < "$STAND_IN_LOG"
/bin/cat "$1"
`)
		if found, err := exec.LookPath("tools"); err != nil || found != program {
			t.Fatalf("program in PATH = %q, %v; want %q", found, err, program)
		}
		text := "first " + log + "\nsecond \\n \"line\"\nthird\n"
		want := "<first " + log + ">\n<second \\n \"line\">\n<third>\n" + text
		if output, problems, code := run(t, "", program, log); output != want || problems != "" || code != 0 {
			t.Fatalf("output = %q, want %q; stderr %q, code %d", output, want, problems, code)
		}
		if raw, err := os.ReadFile(log); err != nil || string(raw) != text {
			t.Fatalf("log = %q, %v; want %q", raw, err, text)
		}
	})

	t.Run("exit codes", func(t *testing.T) {
		program := writeTestProgram(t, filepath.Join(t.TempDir(), "codes"), testProgramFirstLine+"if [ \"$1\" = last ]; then [ -f missing ]; else exit \"$1\"; fi\n")
		for arg, want := range map[string]int{"0": 0, "1": 1, "19": 19, "255": 255, "last": 1} {
			if output, problems, code := run(t, "", program, arg); code != want || output != "" || problems != "" {
				t.Errorf("code for %s = %d, want %d; output %q, stderr %q", arg, code, want, output, problems)
			}
		}
	})

	t.Run("large input and output", func(t *testing.T) {
		program := writeTestProgram(t, filepath.Join(t.TempDir(), "large"), testProgramFirstLine+
			"/bin/cat\n/usr/bin/awk 'BEGIN { for (i = 0; i < 30000; i++) print \"0123456789\" }' >&2\n")
		input := strings.Repeat("a line\nwith a return\r\n\x00\x1a\xff", 20000)
		output, problems, code := run(t, input, program)
		if output != input || problems != strings.Repeat("0123456789\n", 30000) || code != 0 {
			t.Fatalf("output of %d bytes, want %d; stderr of %d bytes; code %d", len(output), len(input), len(problems), code)
		}
	})

	t.Run("replaced while it runs", func(t *testing.T) {
		folder := t.TempDir()
		path, release := filepath.Join(folder, "changing"), filepath.Join(folder, "release")
		program := writeTestProgram(t, path, testProgramFirstLine+"echo first; while [ ! -f \"$1\" ]; do /bin/sleep 0.05; done; exit 3\n")
		cmd := exec.Command(program, release)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		started := make([]byte, len("first\n"))
		_, readErr := stdout.Read(started)
		second := writeTestProgram(t, path, testProgramFirstLine+"echo second\n")
		third := writeTestProgram(t, second, testProgramFirstLine+"echo third\n")
		output, problems, code := run(t, "", third)
		if err := os.WriteFile(release, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		var exit *exec.ExitError
		if err := cmd.Wait(); !errors.As(err, &exit) || exit.ExitCode() != 3 || readErr != nil || string(started) != "first\n" {
			t.Errorf("first program said %q, %v, and ended with %v, want exit status 3", started, readErr, err)
		}
		if second != program || third != program || output != "third\n" || problems != "" || code != 0 {
			t.Errorf("programs %q, output %q, stderr %q, code %d", []string{program, second, third}, output, problems, code)
		}
	})

	// The folders of these tests are removed while a program still runs in them.
	t.Run("still running", func(t *testing.T) {
		for _, test := range []struct {
			name, script string
			kill         bool
		}{
			{"the program", "echo up; /bin/sleep 1\n", false},
			{"what it starts", "echo up; /bin/sleep 1 >/dev/null 2>&1 &\n", false},
			{"killed", "echo up; /bin/sleep 1\n", true},
		} {
			t.Run(test.name, func(t *testing.T) {
				cmd := exec.Command(writeTestProgram(t, filepath.Join(t.TempDir(), "slow"), testProgramFirstLine+test.script))
				cmd.Dir = t.TempDir()
				stdout, err := cmd.StdoutPipe()
				if err != nil {
					t.Fatal(err)
				}
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				if n, err := stdout.Read(make([]byte, 8)); n != len("up\n") || err != nil {
					t.Fatalf("read %d bytes, %v", n, err)
				}
				if test.kill {
					if err := cmd.Process.Kill(); err != nil {
						t.Fatal(err)
					}
				}
				go func() { _ = cmd.Wait() }()
			})
		}
	})

	if runtime.GOOS != "windows" {
		return // Elsewhere the script is the program.
	}
	t.Run("no script no tests", func(t *testing.T) {
		program := writeTestProgram(t, filepath.Join(t.TempDir(), "empty"), testProgramFirstLine)
		if err := os.Remove(program + ".sh"); err != nil {
			t.Fatal(err)
		}
		if output, problems, code := run(t, "", program, "-test.run=^TestCuratorRuntimeBindingForPlatform$", "-test.v"); output != "" || code != 126 {
			t.Fatalf("output = %q, stderr %q, code %d; want code 126 and no test", output, problems, code)
		}
	})
}
