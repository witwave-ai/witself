//go:build !linux && !darwin

package localcell

import "os/exec"

// There is no process group to end here, so the test barrier stays unused.
func (c *Cell) prepareInitDB(*exec.Cmd) func() error {
	_ = c.beforeInitDBKill
	return nil
}
