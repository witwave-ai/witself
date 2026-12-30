package localcell

import (
	"context"
	"fmt"
	"strings"
	"syscall"
	"time"
)

// PostStartChildExitForTest reads the existing launch observer only after a
// failed status probe. It does not poll readiness or start another reaper.
func (c *Cell) PostStartChildExitForTest(component string, process ProcessState) string {
	if process.Alive || (component != "server" && component != "worker") {
		return ""
	}
	prefix := "post_start_child=" + component
	c.childrenMu.Lock()
	observation := c.children[component]
	matches := process.PID > 1 && observation != nil && observation.pid == process.PID
	c.childrenMu.Unlock()
	if !matches {
		return prefix + " exit_class=unobserved"
	}

	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-observation.done:
	case <-timer.C:
		return prefix + " exit_class=wait_pending"
	}
	if observation.status == nil {
		return prefix + " exit_class=status_unavailable"
	}

	logClass := postStartChildLogClass(component, c.lastValueFreeDiagnostic(context.Background(), component, observation.logOffset))
	if status, ok := observation.status.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return fmt.Sprintf("%s exit_class=signaled signal=%d log_class=%s", prefix, status.Signal(), logClass)
	}
	return fmt.Sprintf("%s exit_class=exited exit_code=%d log_class=%s", prefix, observation.status.ExitCode(), logClass)
}

func postStartChildLogClass(component, diagnostic string) string {
	switch {
	case diagnostic == "witself-"+component+": listener bind failed: address in use":
		return "bind_address_in_use"
	case diagnostic == "witself-"+component+": listener bind failed: other":
		return "bind_other"
	case strings.HasPrefix(diagnostic, "witself-server: migration wait exceeded "):
		return "migration_timeout"
	case strings.HasPrefix(diagnostic, "witself-worker: worker job restart limit exceeded: "):
		return "worker_restart_limit"
	default:
		return "none"
	}
}
