//go:build windows

package main

import (
	"bytes"
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// openTerminalFiles opens the keyboard and the screen of the console that the
// process belongs to, whatever its standard streams are. The console takes its
// settings only through a handle that can read and write.
func openTerminalFiles() (in, out *os.File, err error) {
	if !consoleIsSeen() {
		return nil, nil, errors.New("nobody can see the console of this process")
	}
	in, err = os.OpenFile("CONIN$", os.O_RDWR, 0)
	if err != nil {
		return nil, nil, err
	}
	out, err = os.OpenFile("CONOUT$", os.O_RDWR, 0)
	if err != nil {
		_ = in.Close()
		return nil, nil, err
	}
	return in, out, nil
}

var (
	getConsoleWindow      = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetConsoleWindow")
	setConsoleCtrlHandler = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetConsoleCtrlHandler")
)

// consoleIsSeen reports whether a person can see the console of the process. A
// tool often starts a program with a console that has no window or a hidden one.
// The console of a terminal such as Windows Terminal has a window of another
// class, which can be hidden too, because the terminal draws the text itself.
func consoleIsSeen() bool {
	handle, _, _ := getConsoleWindow.Call()
	window := windows.HWND(handle)
	if window == 0 {
		return false
	}
	if windows.IsWindowVisible(window) { // Also when it is minimised.
		return true
	}
	class := make([]uint16, 64)
	n, err := windows.GetClassName(window, &class[0], int32(len(class)))
	return err == nil && windows.UTF16ToString(class[:n]) != "ConsoleWindowClass"
}

// readHiddenLine reads one line without showing it. The console itself edits the
// line, so that Backspace takes away a whole character and not one of its bytes.
func readHiddenLine(in *os.File) ([]byte, error) {
	console := windows.Handle(in.Fd())
	var mode uint32
	if err := windows.GetConsoleMode(console, &mode); err != nil {
		return nil, err
	}
	// Control-C ends the process without its deferred calls, so a handler puts the
	// mode back and passes the event on.
	restore := windows.NewCallback(func(uint32) uintptr {
		_ = windows.SetConsoleMode(console, mode)
		return 0
	})
	_, _, _ = setConsoleCtrlHandler.Call(restore, 1)
	defer func() {
		_ = windows.SetConsoleMode(console, mode)
		_, _, _ = setConsoleCtrlHandler.Call(restore, 0)
	}()
	hidden := mode&^windows.ENABLE_ECHO_INPUT | windows.ENABLE_LINE_INPUT | windows.ENABLE_PROCESSED_INPUT
	if err := windows.SetConsoleMode(console, hidden); err != nil {
		return nil, err
	}
	buffer := make([]byte, 4096)
	defer clear(buffer)
	var line []byte
	for !bytes.HasSuffix(line, []byte("\n")) {
		n, err := in.Read(buffer) // It asks ReadConsoleW and returns UTF-8.
		if err != nil {
			clear(line)
			time.Sleep(2 * time.Second) // Control-C ends the read first and the process a moment later.
			return nil, err
		}
		line = append(line, buffer[:n]...)
	}
	return bytes.TrimRight(line, "\r\n"), nil
}
