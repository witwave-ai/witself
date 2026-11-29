package main

import (
	"context"
	"fmt"
	"os"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestExecWorkerReadsControllingTerminal(t *testing.T) {
	const fatal = "routed worker could not read the byte plain go test read from its controlling terminal"
	f := newJobFixture(t, "terminal")
	for _, routed := range []bool{false, true} {
		master, slave := newFixtureTerminal(t)
		ctx, cancel := context.WithTimeout(context.Background(), processLimit)
		cmd := f.command(ctx, routed, jobPackage, f2TimeoutFlag)
		cmd.Stdin = slave
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
		if _, err := master.WriteString("x\n"); err != nil {
			cancel()
			t.Fatal(fatal)
		}
		output, err := cmd.CombinedOutput()
		cancel()
		if !completedProcess(output, err).packageStatus(0, jobImport) {
			t.Fatal(fatal)
		}
		f.checkScratch(t, fatal)
	}
}

func newFixtureTerminal(t *testing.T) (master, slave *os.File) {
	t.Helper()
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Skipf("NOT RUN cannot open a private pseudo-terminal (%v)", err)
	}
	master = os.NewFile(uintptr(fd), "fixture PTY master")
	t.Cleanup(func() { _ = master.Close() })
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		t.Skipf("NOT RUN cannot unlock the private pseudo-terminal (%v)", err)
	}
	number, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		t.Skipf("NOT RUN cannot identify the private pseudo-terminal slave (%v)", err)
	}
	slave, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skipf("NOT RUN cannot open the private pseudo-terminal slave (%v)", err)
	}
	t.Cleanup(func() { _ = slave.Close() })
	return master, slave
}
