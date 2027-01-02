package processtree

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

// useBatchCommandLine makes cmd start a .cmd or .bat file through cmd.exe with a
// line of its own. In the line of os/exec cmd.exe loses the quotes around a
// folder with a space, and an & in an argument can start a second command.
func useBatchCommandLine(cmd *exec.Cmd, args []string) {
	program, err := exec.LookPath(cmd.Path)
	if err != nil {
		return // The start of cmd reports it.
	}
	// Windows starts a batch file also when spaces and dots follow its name.
	batch := strings.TrimRight(program, " .")
	if extension := strings.ToLower(filepath.Ext(batch)); extension != ".cmd" && extension != ".bat" {
		return
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		cmd.Err = err
		return
	}
	line, err := batchCommandLine(batch, args)
	cmd.Path, cmd.Err = filepath.Join(system, "cmd.exe"), err
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: line}
}

// Batch files that compare %1 with a word see these arguments without quotes.
var plainBatchArgument = regexp.MustCompile(`^[\w./:\\@-]+$`)

// batchCommandLine returns the line for cmd.exe with which a batch file that
// hands on %* gives its program exactly these arguments. A \" keeps the program
// inside its quotes but takes cmd.exe out of them, so from there a blank gets
// the quotes of the program and everything else those of cmd.exe.
func batchCommandLine(batch string, args []string) (string, error) {
	var line strings.Builder
	// With /s cmd.exe removes exactly the first and the last quotation mark.
	line.WriteString(`cmd.exe /e:on /v:off /s /c "`)
	for index, arg := range append([]string{batch}, args...) {
		if strings.ContainsAny(arg, "\r\n") {
			return "", fmt.Errorf("%s is a batch file, and Windows cannot pass a line break on to it", filepath.Base(batch))
		}
		if strings.Count(arg, `"`)%2 != 0 {
			return "", fmt.Errorf("%s is a batch file, and Windows cannot safely pass an unpaired quotation mark on to it", filepath.Base(batch))
		}
		if index > 0 {
			line.WriteByte(' ')
			if plainBatchArgument.MatchString(arg) {
				line.WriteString(arg)
				continue
			}
		}
		inShell, inProgram, backslashes := false, false, 0
		quote := func() {
			// The program halves the backslashes before a quotation mark.
			line.WriteString(strings.Repeat(`\`, backslashes) + `"`)
			inShell, inProgram, backslashes = !inShell, !inProgram, 0
		}
		quote()
		for _, char := range []byte(arg) {
			if blank := char == ' ' || char == '\t'; blank && !inProgram || !blank && !inShell {
				quote()
			}
			switch char {
			case '"':
				line.WriteString(strings.Repeat(`\`, backslashes+1) + `"`)
				inShell = !inShell
			case '%':
				// %cd:~,% is always empty and parts this % from a name behind it.
				line.WriteString(`%%cd:~,%`)
			default:
				line.WriteByte(char)
			}
			if char == '\\' {
				backslashes++
			} else {
				backslashes = 0
			}
		}
		if inProgram {
			quote()
		}
	}
	line.WriteByte('"')
	return line.String(), nil
}
