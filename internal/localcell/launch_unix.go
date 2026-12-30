//go:build !windows

package localcell

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
)

const childLaunchArgument = "--localcell-internal-exec"

// DispatchProcessHelper must be called from an executable initializer so exec
// stays on the initial OS thread. The harness and its test binary opt in.
// Importing localcell must never dispatch process arguments in hosted commands.
// The helper writes nothing: the start that created it holds the operation lock
// and publishes its process record. A helper that outlives that start therefore
// never replaces the record of a later one.
func DispatchProcessHelper() {
	if len(os.Args) != 5 || os.Args[1] != childLaunchArgument {
		return
	}
	root, component, binary := os.Args[2], os.Args[3], os.Args[4]
	if component != "server" && component != "worker" {
		os.Exit(125)
	}
	c, err := New(Config{Root: root})
	if err != nil || c.validateRoot(false) != nil {
		os.Exit(125)
	}
	// A crashed parent closes the pipe: the helper then exits without ever
	// starting a component. Publication must precede the parent's permission.
	var permit [1]byte
	if _, err := io.ReadFull(os.Stdin, permit[:]); err != nil || permit[0] != 1 {
		os.Exit(125)
	}
	if syscall.Exec(binary, []string{binary, "serve"}, os.Environ()) != nil {
		os.Exit(125)
	}
}

func childCommand(binary, root, component string) (*exec.Cmd, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, errors.New("cannot locate local cell launch helper")
	}
	return exec.Command(self, childLaunchArgument, root, component, binary), nil
}

func (c *Cell) launchChild(ctx context.Context, binary, component string, environment []string, log *os.File) error {
	// Deliberately not CommandContext: a successful Start transfers lifetime to
	// the persisted PID record, independent of the invoking harness's lifetime.
	cmd, err := childCommand(binary, c.cfg.Root, component)
	if err != nil {
		return err
	}
	cmd.Env, cmd.Dir = environment, c.cfg.Root
	cmd.Stdout, cmd.Stderr = log, log
	permit, err := cmd.StdinPipe()
	if err != nil {
		return errors.New("cannot create local cell launch handshake")
	}
	defer func() { _ = permit.Close() }()
	configureProcessCommand(cmd)
	if err := cmd.Start(); err != nil {
		return errors.New("cannot launch local cell component")
	}
	// Read before the observer can reap the child: until then its PID can name
	// no other process, neither in the record nor at the deadline.
	identity, alive, err := processIdentity(cmd.Process.Pid)
	_ = c.observeChildExit(component, cmd.Process.Pid, func() (*os.ProcessState, error) {
		err := cmd.Wait()
		return cmd.ProcessState, err
	})
	if err != nil || !alive {
		return errors.New("cannot identify launched local cell component")
	}
	launchCtx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	record := ProcessRecord{PID: cmd.Process.Pid, StartTime: identity, Root: c.cfg.Root, Component: component}
	if err := writeAtomic(c.path("run", component+".json"), record, nil); err != nil {
		return err
	}
	if launchCtx.Err() == nil {
		// Only the helper reads the pipe, so a refused write is its early end.
		// One that ends after the write is reported by the readiness wait.
		if _, err := permit.Write([]byte{1}); err != nil {
			return errors.New("local cell launch helper exited before publishing ownership")
		}
		return nil
	}
	current, alive, identityErr := processIdentity(cmd.Process.Pid)
	if identityErr == nil && alive && current == identity {
		_ = signalTerminate(cmd.Process.Pid)
	}
	return errors.New("local cell launch ownership deadline exceeded")
}
