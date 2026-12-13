package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const standaloneExitBudget = 5 * time.Second

type standaloneProcess struct {
	process     *os.Process
	published   <-chan string
	done        chan struct{}
	state       *os.ProcessState
	outputDone  chan struct{}
	launched    time.Time
	naturalExit standaloneRestartExit
}

func startStandaloneProcess(t *testing.T, cmd *exec.Cmd, publish func(string) string) *standaloneProcess {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal("open private child publication pipe")
	}
	cmd.Stderr = writer
	launched := time.Now()
	if err := cmd.Start(); err != nil {
		_ = reader.Close()
		_ = writer.Close()
		t.Fatal("start owned child")
	}
	_ = writer.Close()
	lines := make(chan string, 2)
	child := &standaloneProcess{
		process: cmd.Process, published: lines,
		done: make(chan struct{}), outputDone: make(chan struct{}),
		launched: launched,
	}
	go func() {
		defer close(child.outputDone)
		defer close(lines)
		scan := bufio.NewScanner(reader)
		for scan.Scan() {
			if value := publish(scan.Text()); value != "" {
				select {
				case lines <- value:
				default:
					return
				}
			}
		}
	}()
	go func() {
		_ = cmd.Wait()
		child.state = cmd.ProcessState
		close(child.done)
	}()
	t.Cleanup(func() {
		state, err := child.stop(false)
		_ = reader.Close()
		<-child.outputDone
		if err != nil || state == nil || state.Pid() != child.process.Pid {
			t.Error("cleanup did not acknowledge child exit")
		}
	})
	return child
}

func (p *standaloneProcess) wait(ctx context.Context) (*os.ProcessState, error) {
	select {
	case <-p.done:
		return p.state, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// The two product binaries and fake each run directly and spawn no children.
// Only the os.Process returned by Start is eligible for a signal.
func (p *standaloneProcess) stop(graceful bool) (*os.ProcessState, error) {
	select {
	case <-p.done:
		return p.state, nil
	default:
	}
	if graceful {
		ctx, cancel := context.WithTimeout(context.Background(), standaloneExitBudget)
		defer cancel()
		if err := p.process.Signal(os.Interrupt); err == nil || errors.Is(err, os.ErrProcessDone) {
			if state, err := p.wait(ctx); err == nil {
				return state, nil
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), standaloneExitBudget)
	defer cancel()
	return p.killAndWait(ctx)
}

func (p *standaloneProcess) killAndWait(ctx context.Context) (*os.ProcessState, error) {
	if err := p.process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return nil, err
	}
	return p.wait(ctx)
}

var (
	errStandaloneNoPublication  = errors.New("child closed readiness publication")
	errStandaloneBadPublication = errors.New("unexpected fixture readiness")
)

func (p *standaloneProcess) awaitStartup(ctx context.Context, observe func(context.Context, <-chan string) error) (*os.ProcessState, error) {
	if err := observe(ctx, p.published); err != nil {
		// A closed publication pipe can indicate a natural startup refusal.
		if errors.Is(err, errStandaloneNoPublication) {
			ctx, cancel := context.WithTimeout(context.Background(), standaloneExitBudget)
			defer cancel()
			if state, waitErr := p.wait(ctx); waitErr == nil {
				p.naturalExit = standaloneRestartProcessExit(state)
				return state, err
			}
		}
		state, _ := p.stop(false)
		return state, err
	}
	return nil, nil
}

func standalonePublication(ctx context.Context, published <-chan string) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case value, ok := <-published:
		if !ok {
			return "", errStandaloneNoPublication
		}
		return value, nil
	}
}

func standaloneChildEnv(root string) []string {
	return []string{
		"HOME=" + root, "USERPROFILE=" + root, "WITSELF_HOME=" + root,
		"XDG_CONFIG_HOME=" + root, "TMPDIR=" + root, "TMP=" + root, "TEMP=" + root,
	}
}

func TestStandaloneProcessHarness(t *testing.T) {
	const marker = "standalone-process-fixture"
	args := os.Args[1:]
	for i, arg := range args {
		if arg == "--" && i+2 < len(args) && args[i+1] == marker {
			standaloneFakeProcess(args[i+2], args[i+3:])
			return
		}
	}

	executable, err := os.Executable()
	if err != nil {
		t.Fatal("resolve current test executable")
	}
	t.Setenv("STANDALONE_FIXTURE_PARENT_ONLY", "private fixture marker")
	fake := func(t *testing.T, args ...string) (*standaloneProcess, *os.File) {
		t.Helper()
		root := t.TempDir()
		cmd := exec.Command(executable, append([]string{"-test.run=^TestStandaloneProcessHarness$", "--", marker, root}, args...)...)
		cmd.Dir, cmd.Env = root, standaloneChildEnv(root)
		reader, writer, err := os.Pipe()
		if err != nil {
			t.Fatal("open private fake control pipe")
		}
		t.Cleanup(func() {
			_ = reader.Close()
			_ = writer.Close()
		})
		cmd.Stdin = reader
		child := startStandaloneProcess(t, cmd, func(line string) string {
			value, tagged := strings.CutPrefix(line, "fixture: ")
			if !tagged {
				return ""
			}
			return value
		})
		_ = reader.Close()
		return child, writer
	}
	published := func(ctx context.Context, lines <-chan string) error {
		value, err := standalonePublication(ctx, lines)
		if err == nil && value != "ready" {
			return errStandaloneBadPublication
		}
		return err
	}

	t.Run("arguments", func(t *testing.T) {
		p, writer := fake(t, "arguments", "two words", "literal $(not-a-command);*")
		ctx, cancel := context.WithTimeout(t.Context(), standaloneExitBudget)
		defer cancel()
		if _, err := p.awaitStartup(ctx, published); err != nil {
			t.Fatal("child arguments, directory or environment lost isolation")
		}
		if writer.Close() != nil {
			t.Fatal("close fake control pipe")
		}
		state, err := p.wait(ctx)
		if err != nil || state == nil || !state.Success() || state.Pid() != p.process.Pid {
			t.Fatal("argument fixture did not exit normally")
		}
	})

	t.Run("reap", func(t *testing.T) {
		p, _ := fake(t, "hold")
		ctx, cancel := context.WithTimeout(t.Context(), standaloneExitBudget)
		defer cancel()
		if _, err := standalonePublication(ctx, p.published); err != nil {
			t.Fatal("cancellation fixture did not start")
		}
		startup, abort := context.WithCancel(t.Context())
		abort()
		state, err := p.awaitStartup(startup, published)
		if !errors.Is(err, context.Canceled) {
			t.Fatal("startup did not report cancellation")
		}
		if state == nil || state.Success() || state.Pid() != p.process.Pid {
			t.Fatal("canceled child has no acknowledged process exit")
		}
	})

	t.Run("startup-refusal", func(t *testing.T) {
		p, _ := fake(t, "fail")
		ctx, cancel := context.WithTimeout(t.Context(), standaloneExitBudget)
		defer cancel()
		state, err := p.awaitStartup(ctx, published)
		if !errors.Is(err, errStandaloneNoPublication) || state == nil || state.ExitCode() != 19 || state.Pid() != p.process.Pid {
			t.Fatal("failed startup lost its natural exit acknowledgement")
		}
	})

	t.Run("failed-readiness", func(t *testing.T) {
		p, _ := fake(t, "hold")
		ctx, cancel := context.WithTimeout(t.Context(), standaloneExitBudget)
		defer cancel()
		state, err := p.awaitStartup(ctx, published)
		if !errors.Is(err, errStandaloneBadPublication) || state == nil || state.Success() || state.Pid() != p.process.Pid {
			t.Fatal("rejected readiness did not reap the owned child")
		}
	})

	t.Run("timed-out-startup", func(t *testing.T) {
		p, _ := fake(t, "hold")
		ctx, cancel := context.WithTimeout(t.Context(), standaloneExitBudget)
		defer cancel()
		if _, err := standalonePublication(ctx, p.published); err != nil {
			t.Fatal("timeout fixture did not start")
		}
		startup, expire := context.WithTimeout(ctx, 20*time.Millisecond)
		defer expire()
		state, err := p.awaitStartup(startup, published)
		if !errors.Is(err, context.DeadlineExceeded) || state == nil || state.Success() || state.Pid() != p.process.Pid {
			t.Fatal("startup deadline did not reap the owned child")
		}
	})
}

func standaloneFakeProcess(root string, args []string) {
	if reflect.DeepEqual(args, []string{"arguments", "two words", "literal $(not-a-command);*"}) {
		// Stat only the fixture root supplied by the parent and the current directory.
		_, inherited := os.LookupEnv("STANDALONE_FIXTURE_PARENT_ONLY")
		if !filepath.IsAbs(root) || os.Getenv("HOME") != root || os.Getenv("USERPROFILE") != root || inherited {
			os.Exit(17)
		}
		home, homeErr := os.Stat(root)
		cwd, cwdErr := os.Stat(".")
		if homeErr != nil || cwdErr != nil || !home.IsDir() || !os.SameFile(home, cwd) {
			os.Exit(17)
		}
		_, _ = io.WriteString(os.Stderr, "fixture: ready\n")
	} else if reflect.DeepEqual(args, []string{"hold"}) {
		_, _ = io.WriteString(os.Stderr, "fixture: entered\n")
	} else {
		if _, err := io.WriteString(os.Stderr, "synthetic startup refusal\n"); err != nil {
			os.Exit(17)
		}
		os.Exit(19)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}
