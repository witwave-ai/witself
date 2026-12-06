//go:build linux || darwin

package jobcontrol

import (
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"testing"
)

func TestSession(t *testing.T) {
	switch os.Getenv("STORE_FIXTURE_JOB_CONTROL") {
	case "identity":
		group, err := syscall.Getpgid(0)
		session, _, errno := syscall.Syscall(syscall.SYS_GETSID, 0, 0, 0)
		if err != nil || errno != 0 ||
			os.WriteFile(os.Getenv("STORE_FIXTURE_JOB_RECEIPT"), fmt.Appendf(nil, "%d %d", group, session), 0600) != nil {
			t.Fatal("fixture could not record its process group and session")
		}
	case "signal":
		expected, err := strconv.Atoi(os.Getenv("STORE_FIXTURE_JOB_GROUP"))
		group, groupErr := syscall.Getpgid(0)
		// Signal only the private group started by the harness.
		// SIGWINCH is ignored by default, including by a converter still starting.
		if err != nil || expected <= 1 || groupErr != nil || group != expected || syscall.Kill(-group, syscall.SIGWINCH) != nil {
			t.Fatal("fixture could not signal its private process group")
		}
	case "terminal":
		readTerminal(t)
	}
}

func readTerminal(t *testing.T) {
	t.Helper()
	// A background read fails with EIO when SIGTTIN is ignored, instead
	// of stopping the fixture before it can report a regression.
	signal.Ignore(syscall.SIGTTIN)
	terminal, err := os.Open("/dev/tty")
	if err != nil {
		t.Fatal("fixture could not open its controlling terminal")
	}
	defer func() { _ = terminal.Close() }()
	var value [1]byte
	if _, err := io.ReadFull(terminal, value[:]); err != nil || value[0] != 'x' {
		t.Fatal("fixture could not read the controlling terminal byte")
	}
}
