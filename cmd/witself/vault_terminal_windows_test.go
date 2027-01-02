//go:build windows

package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	vaultTerminalTestPrompt = "Type the passphrase: "
	vaultTerminalTestKeys   = "gel\u00fc\b\u00f6st \u20ac 1+2\r" // The first umlaut is a mistake.
	vaultTerminalTestTyped  = "gel\u00f6st \u20ac 1+2"
	vaultTerminalTestPiped  = "from the standard input\r\n"
	vaultTerminalTestShown  = "pairing-secret"
)

// The parent looks at what its children say on their standard streams, which
// are pipes, as under an AI tool. A "shell" stands for the program in a terminal
// that starts such a tool.
func TestVaultTerminalWindows(t *testing.T) {
	switch os.Getenv("WITSELF_TEST_VAULT_TERMINAL_CHILD") {
	case "unseen":
		vaultTerminalTestUnseen(t)
		return
	case "with_console":
		vaultTerminalTestWithConsole(t)
		return
	case "shell":
		vaultTerminalTestShell(t)
		return
	case "interrupted":
		terminal, err := openVaultTerminal()
		if err == nil {
			_, err = terminal.readSecret(vaultTerminalTestPrompt)
		}
		fmt.Println("the prompt returned:", err)
		return
	}
	for _, test := range []struct {
		name       string
		console    bool
		attributes syscall.SysProcAttr
	}{
		{"without_console", false, syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS}},
		{"without_window", true, syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}},
		{"hidden_window", true, syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE, HideWindow: true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			cmd := vaultTerminalTestCommand(t, "unseen")
			cmd.SysProcAttr = &test.attributes
			out, err := cmd.CombinedOutput()
			want := fmt.Sprintf("refused, console %t, left: %s", test.console, vaultTerminalTestPiped)
			if err != nil || !strings.Contains(string(out), want) {
				t.Fatalf("the child ended with %v and without %q:\n%s", err, want, out)
			}
		})
	}
	for _, test := range []struct {
		name string
		show uint16
	}{{"window", windows.SW_SHOWNOACTIVATE}, {"minimised_window", windows.SW_SHOWMINNOACTIVE}} {
		t.Run(test.name, func(t *testing.T) {
			report := vaultTerminalTestPrepareShell(t, "with_console")
			// A login over ssh has a desktop of its own, where no window is shown.
			desktop, err := windows.UTF16PtrFromString(`WinSta0\Default`)
			if err != nil {
				t.Fatal(err)
			}
			start := windows.StartupInfoEx{StartupInfo: windows.StartupInfo{Desktop: desktop, Flags: windows.STARTF_USESHOWWINDOW, ShowWindow: test.show}}
			code := vaultTerminalTestWait(t, vaultTerminalTestStart(t, windows.CREATE_NEW_CONSOLE, &start))
			if windows.NTStatus(code) == windows.STATUS_DLL_INIT_FAILED {
				t.Skip("this login cannot show a window")
			}
			vaultTerminalTestCheckReport(t, code, report)
		})
	}
	t.Run("pseudo_console", func(t *testing.T) {
		report := vaultTerminalTestPrepareShell(t, "with_console")
		code, _ := vaultTerminalTestPseudoConsole(t, func([]byte, *os.File) {})
		vaultTerminalTestCheckReport(t, code, report)
	})
	t.Run("control_c", vaultTerminalTestControlC)
}

func vaultTerminalTestCommand(t *testing.T, child string) *exec.Cmd {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestVaultTerminalWindows$", "-test.timeout=20s")
	cmd.Env = append(os.Environ(), "WITSELF_TEST_VAULT_TERMINAL_CHILD="+child)
	cmd.Stdin, cmd.WaitDelay = strings.NewReader(vaultTerminalTestPiped), 10*time.Second
	return cmd
}

// vaultTerminalTestPrepareShell makes the next start of this program a shell that
// starts child, and returns the file for what child says.
func vaultTerminalTestPrepareShell(t *testing.T, child string) (report string) {
	t.Helper()
	report = filepath.Join(t.TempDir(), "report")
	t.Setenv("WITSELF_TEST_VAULT_TERMINAL_CHILD", "shell")
	t.Setenv("WITSELF_TEST_VAULT_TERMINAL_SHELL_CHILD", child)
	t.Setenv("WITSELF_TEST_VAULT_TERMINAL_REPORT", report)
	return report
}

func vaultTerminalTestCheckReport(t *testing.T, code uint32, report string) {
	t.Helper()
	raw, err := os.ReadFile(report)
	if err != nil || code != 0 {
		t.Errorf("the shell ended with %d, %v", code, err)
	}
	for _, secret := range []string{vaultTerminalTestPrompt, vaultTerminalTestTyped, vaultTerminalTestShown} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("%q went to the standard output", secret)
		}
	}
	if want := "read what was typed, left: " + vaultTerminalTestPiped; !strings.Contains(string(raw), want) {
		t.Errorf("the child did not say %q:\n%s", want, raw)
	}
}

func vaultTerminalTestUnseen(t *testing.T) {
	terminal, err := openVaultTerminal()
	if terminal != nil || err == nil {
		t.Fatal("a console that nobody sees counts as a terminal")
	}
	console, err := os.OpenFile("CONIN$", os.O_RDWR, 0)
	_ = console.Close()
	left, readErr := io.ReadAll(os.Stdin)
	if readErr != nil {
		t.Fatal(readErr)
	}
	fmt.Printf("refused, console %t, left: %s", err == nil, left)
}

func vaultTerminalTestWithConsole(t *testing.T) {
	terminal, err := openVaultTerminal()
	if err != nil {
		t.Fatal(err)
	}
	defer terminal.Close()
	console := windows.Handle(terminal.in.Fd())
	normal := vaultTerminalTestMode(t, console)
	// Another program can leave the console without its line editing.
	bare := normal &^ (windows.ENABLE_ECHO_INPUT | windows.ENABLE_LINE_INPUT | windows.ENABLE_PROCESSED_INPUT)
	for _, mode := range []uint32{bare, normal} {
		if err := windows.SetConsoleMode(console, mode); err != nil {
			t.Fatal(err)
		}
		vaultTerminalTestType(t, vaultTerminalTestKeys)
		typed, err := terminal.readSecret(vaultTerminalTestPrompt)
		if err != nil || string(typed) != vaultTerminalTestTyped {
			t.Fatalf("mode %#x: read %d bytes, %v, want the %d that were typed", mode, len(typed), err, len(vaultTerminalTestTyped))
		}
		if after := vaultTerminalTestMode(t, console); after != mode {
			t.Fatalf("the command left the console in mode %#x, want %#x", after, mode)
		}
	}
	if err := terminal.showPairingSecret("enrollment", vaultTerminalTestShown, "code"); err != nil {
		t.Fatal(err)
	}
	screen := vaultTerminalTestScreen(t)
	for _, text := range []string{strings.TrimSpace(vaultTerminalTestPrompt), vaultTerminalTestShown} {
		if !strings.Contains(screen, text) {
			t.Error("a text for the person is not on the screen of the console")
		}
	}
	if strings.Contains(screen, "gel") || strings.Contains(screen, "1+2") {
		t.Error("the console shows the typed characters")
	}
	// After the prompts nothing of them may change the console any more.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt)
	_, _, _ = setConsoleCtrlHandler.Call(0, 0) // The login can have switched Control-C off.
	if err := windows.GenerateConsoleCtrlEvent(windows.CTRL_C_EVENT, 0); err != nil {
		t.Fatal(err)
	}
	select {
	case <-signals:
	case <-time.After(20 * time.Second):
		t.Fatal("Control-C did not arrive")
	}
	if after := vaultTerminalTestMode(t, console); after != normal {
		t.Errorf("a later Control-C set the console to mode %#x, want %#x", after, normal)
	}
	left, err := io.ReadAll(os.Stdin)
	if err != nil {
		t.Fatal(err)
	}
	if !t.Failed() {
		fmt.Printf("read what was typed, left: %s", left)
	}
}

func vaultTerminalTestMode(t *testing.T, console windows.Handle) uint32 {
	t.Helper()
	var mode uint32
	if err := windows.GetConsoleMode(console, &mode); err != nil {
		t.Fatal(err)
	}
	return mode
}

// vaultTerminalTestControlC presses Control-C in a pseudo console, as Windows
// Terminal does. Only a pressed key also ends the read of the line.
func vaultTerminalTestControlC(t *testing.T) {
	report, pressed := vaultTerminalTestPrepareShell(t, "interrupted"), false
	code, shown := vaultTerminalTestPseudoConsole(t, func(shown []byte, keyboard *os.File) {
		if !pressed && bytes.Contains(shown, []byte("passphrase:")) {
			time.Sleep(200 * time.Millisecond) // The prompt comes just before the read.
			if _, err := keyboard.WriteString("secret\x03"); err != nil {
				t.Error(err)
			}
			pressed = true
		}
	})
	if code != 0 || bytes.Contains(shown, []byte("secret")) {
		t.Errorf("the shell ended with %d and this screen:\n%q", code, shown)
	}
	if raw, err := os.ReadFile(report); err != nil || len(raw) != 0 {
		t.Errorf("the command said %q, want the silent end by Control-C: %v", raw, err)
	}
}

// vaultTerminalTestPseudoConsole starts the shell in a pseudo console and shows
// its screen to look until it ends.
func vaultTerminalTestPseudoConsole(t *testing.T, look func(shown []byte, keyboard *os.File)) (code uint32, shown []byte) {
	t.Helper()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var keys, typing, screen, drawing, console windows.Handle
	check(windows.CreatePipe(&keys, &typing, nil, 0))
	check(windows.CreatePipe(&screen, &drawing, nil, 0))
	check(windows.CreatePseudoConsole(windows.Coord{X: 80, Y: 25}, keys, drawing, 0, &console))
	check(windows.CloseHandle(keys))
	check(windows.CloseHandle(drawing))
	list, err := windows.NewProcThreadAttributeList(1)
	check(err)
	defer list.Delete()
	check(list.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE,
		*(*unsafe.Pointer)(unsafe.Pointer(&console)), unsafe.Sizeof(console)))
	start := windows.StartupInfoEx{ProcThreadAttributeList: list.List()}
	start.Flags = windows.STARTF_USESTDHANDLES
	shell := vaultTerminalTestStart(t, windows.EXTENDED_STARTUPINFO_PRESENT, &start)
	ended := make(chan uint32, 1)
	go func() {
		ended <- vaultTerminalTestWait(t, shell)
		windows.ClosePseudoConsole(console) // This ends what still runs in it, and the loop below.
	}()
	keyboard, output := os.NewFile(uintptr(typing), "keyboard"), os.NewFile(uintptr(screen), "screen")
	defer func() { _, _ = keyboard.Close(), output.Close() }()
	for buffer := make([]byte, 4096); err == nil; {
		var n int
		n, err = output.Read(buffer)
		shown = append(shown, buffer[:n]...)
		look(shown, keyboard)
	}
	return <-ended, shown
}

// vaultTerminalTestStart starts this program without the standard streams of the
// parent. exec.Cmd knows neither a pseudo console nor a desktop.
func vaultTerminalTestStart(t *testing.T, flags uint32, start *windows.StartupInfoEx) windows.Handle {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command, err := windows.UTF16PtrFromString(windows.ComposeCommandLine([]string{exe, "-test.run=^TestVaultTerminalWindows$"}))
	if err != nil {
		t.Fatal(err)
	}
	start.Cb = uint32(unsafe.Sizeof(start.StartupInfo))
	if flags&windows.EXTENDED_STARTUPINFO_PRESENT != 0 {
		start.Cb = uint32(unsafe.Sizeof(*start))
	}
	var started windows.ProcessInformation
	if err := windows.CreateProcess(nil, command, nil, nil, false, flags, nil, nil, &start.StartupInfo, &started); err != nil {
		t.Fatal(err)
	}
	_ = windows.CloseHandle(started.Thread)
	return started.Process
}

func vaultTerminalTestWait(t *testing.T, process windows.Handle) (code uint32) {
	defer func() { _ = windows.CloseHandle(process) }()
	if event, err := windows.WaitForSingleObject(process, 40_000); event != windows.WAIT_OBJECT_0 {
		t.Errorf("the shell still runs: %v", err)
		_ = windows.TerminateProcess(process, 1)
		return 1
	}
	if err := windows.GetExitCodeProcess(process, &code); err != nil {
		t.Error(err)
	}
	return code
}

// vaultTerminalTestShell starts the child with pipes and looks at what it leaves
// to the console.
func vaultTerminalTestShell(t *testing.T) {
	console, err := os.OpenFile("CONIN$", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = console.Close() }()
	normal := vaultTerminalTestMode(t, windows.Handle(console.Fd()))
	signal.Notify(make(chan os.Signal, 1), os.Interrupt) // A shell outlives Control-C.
	_, _, _ = setConsoleCtrlHandler.Call(0, 0)
	child := os.Getenv("WITSELF_TEST_VAULT_TERMINAL_SHELL_CHILD")
	cmd := vaultTerminalTestCommand(t, child)
	out, _ := cmd.CombinedOutput()
	if err := os.WriteFile(os.Getenv("WITSELF_TEST_VAULT_TERMINAL_REPORT"), out, 0o600); err != nil {
		t.Error(err)
	}
	if code := windows.NTStatus(cmd.ProcessState.ExitCode()); child == "interrupted" && code != windows.STATUS_CONTROL_C_EXIT {
		t.Errorf("the command ended with %#x, want the end by Control-C", uint32(code))
	}
	if after := vaultTerminalTestMode(t, windows.Handle(console.Fd())); after != normal {
		t.Errorf("the command left the console in mode %#x, want %#x", after, normal)
	}
}

var (
	vaultTerminalTestKernel     = windows.NewLazySystemDLL("kernel32.dll")
	vaultTerminalTestWriteInput = vaultTerminalTestKernel.NewProc("WriteConsoleInputW")
	vaultTerminalTestReadOutput = vaultTerminalTestKernel.NewProc("ReadConsoleOutputCharacterW")
)

// vaultTerminalTestType presses and releases a key for each character.
func vaultTerminalTestType(t *testing.T, text string) {
	t.Helper()
	// INPUT_RECORD with a KEY_EVENT_RECORD.
	type keyEvent struct {
		eventType                  uint16
		_                          uint16
		down                       int32
		repeat, key, scan, unicode uint16
		control                    uint32
	}
	var events []keyEvent
	for _, unit := range utf16.Encode([]rune(text)) {
		for _, down := range []int32{1, 0} {
			event := keyEvent{eventType: 1, down: down, repeat: 1, unicode: unit}
			if unit == '\r' || unit == '\b' {
				event.key = unit
			}
			events = append(events, event)
		}
	}
	input, err := os.OpenFile("CONIN$", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	var written uint32
	done, _, err := vaultTerminalTestWriteInput.Call(input.Fd(), uintptr(unsafe.Pointer(&events[0])),
		uintptr(len(events)), uintptr(unsafe.Pointer(&written)))
	if done == 0 || int(written) != len(events) {
		t.Fatalf("typed %d of %d key events: %v", written, len(events), err)
	}
}

func vaultTerminalTestScreen(t *testing.T) string {
	t.Helper()
	output, err := os.OpenFile("CONOUT$", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = output.Close() }()
	cells := make([]uint16, 4096)
	var read uint32
	done, _, err := vaultTerminalTestReadOutput.Call(output.Fd(), uintptr(unsafe.Pointer(&cells[0])),
		uintptr(len(cells)), 0, uintptr(unsafe.Pointer(&read)))
	if done == 0 {
		t.Fatalf("read the screen: %v", err)
	}
	return string(utf16.Decode(cells[:read]))
}
