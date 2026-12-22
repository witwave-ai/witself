//go:build linux || darwin

package localcell

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// initdb runs postgres through a shell. Cancel all three together, then
// check the group after Run has reaped its leader and joined Cancel.
func (c *Cell) prepareInitDB(cmd *exec.Cmd) func() error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var deadline time.Time
	cmd.Cancel = func() error {
		if c.beforeInitDBKill != nil {
			c.beforeInitDBKill(cmd.Process.Pid)
		}
		deadline = time.Now().Add(c.initdbGroupWait)
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			// Wait may already have reaped a successful initdb.
			return os.ErrProcessDone
		}
		return err
	}
	return func() error {
		if deadline.IsZero() {
			return nil
		}
		for {
			if errors.Is(syscall.Kill(-cmd.Process.Pid, 0), syscall.ESRCH) {
				return nil
			}
			left := time.Until(deadline)
			if left <= 0 {
				return fixedCause("initdb process group did not exit")
			}
			time.Sleep(min(left, 25*time.Millisecond))
		}
	}
}
