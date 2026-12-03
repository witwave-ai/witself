package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestExecFanoutClosesSpoolDescriptors(t *testing.T) {
	if argv := os.Getenv("FANOUT_DESCRIPTOR_PROBE"); argv != "" {
		// The probe runs the fan-out fixture's runner in this process, with the fixture's weight table.
		replaceStoreWeights(t, weightTable(fanoutNames()))
		checkFanoutSpoolDescriptors(t, argv)
		return
	}
	fixture := newFanoutFixture(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal("locate descriptor probe executable")
	}
	for _, tc := range []struct {
		name         string
		workers      int
		spoolFailure bool
	}{{"1", 1, false}, {"2", 2, false}, {"exclusive-spool-failure", 2, true}} {
		t.Run(tc.name, func(t *testing.T) {
			run := newFanoutRun(t, fixture)
			run.workers = tc.workers
			var launch *exec.Cmd
			if tc.workers == 1 {
				launch = run.command(t)
			} else {
				launch = run.fanoutCommand(t)
			}
			argv, err := json.Marshal(launch.Args[1:])
			if err != nil {
				t.Fatal(err)
			}
			probe := exec.CommandContext(t.Context(), self, "-test.run=^TestExecFanoutClosesSpoolDescriptors$")
			probe.Dir = launch.Dir
			probe.Env = append(launch.Env, "FANOUT_DESCRIPTOR_PROBE="+string(argv))
			if tc.spoolFailure {
				probe.Env = append(probe.Env, "FANOUT_EXCLUSIVE_SPOOL_FAILURE=1")
			}
			if output, err := probe.CombinedOutput(); err != nil {
				t.Fatalf("descriptor probe failed: %v\n%s", err, output)
			}
		})
	}
}

func checkFanoutSpoolDescriptors(t *testing.T, argv string) {
	t.Helper()
	var args []string
	if err := json.Unmarshal([]byte(argv), &args); err != nil {
		t.Fatal("decode descriptor probe arguments")
	}
	options, argvBinary, err := routeArgs(args)
	if err != nil {
		t.Fatal(err)
	}
	flags, err := ParseFlags(argvBinary[1:])
	if err != nil {
		t.Fatal(err)
	}
	var workerEnvs [][]string
	if options.workers > 1 {
		workerEnvs, err = allocationEnvironments(options)
		if err != nil {
			t.Fatal(err)
		}
	}
	control, look := interruptionContext(testDelay(flags.Timeout))
	t.Cleanup(func() { _ = look() })
	scratch := t.TempDir()
	var spoolFault <-chan error
	if os.Getenv("FANOUT_EXCLUSIVE_SPOOL_FAILURE") == "1" {
		flags.CoverProfile = ""
		options.converter, spoolFault = fixtureFanoutSpoolFault(t, options.converter, scratch)
	}
	started := time.Now()
	run := routedRun{
		runControl: control, stdout: &consumerOutput{file: os.Stdout, control: control}, stderr: &consumerOutput{file: os.Stderr, control: control},
		pkg: options.target, converter: options.converter, binary: argvBinary[0], flags: flags,
		workers: options.workers, workerEnvs: workerEnvs, deadline: started.Add(flags.Timeout), scratch: scratch,
		seed: shuffleSeed(flags.Shuffle, started),
	}
	if err := run.run(); err != nil {
		t.Fatal(err)
	}
	runErr := errors.Join(run.errs...)
	if spoolFault != nil {
		if err := <-spoolFault; err != nil {
			t.Fatal(err)
		}
		const diagnostic = "store-runner: FAIL worker exclusive/0 output: cannot write spool"
		if len(run.errs) == 0 || run.errs[0].Error() != diagnostic {
			t.Fatalf("exclusive spool write returned %v, want %q", runErr, diagnostic)
		}
		if len(run.rows) != 1 || run.rows[0].phase != "exclusive" {
			t.Fatal("a failed exclusive spool allowed a parallel worker to start")
		}
	} else if runErr != nil {
		t.Fatal(runErr)
	}
	const fdDir = "/proc/self/fd"
	fds, err := os.ReadDir(fdDir)
	if err != nil {
		t.Fatal("list descriptor probe file descriptors")
	}
	for _, fd := range fds {
		if path, err := os.Readlink(filepath.Join(fdDir, fd.Name())); err == nil && strings.HasPrefix(path, scratch+string(os.PathSeparator)) {
			t.Fatal("runner scratch retains an open worker spool descriptor")
		}
	}
}

func fixtureFanoutSpoolFault(t *testing.T, converter, scratch string) (string, <-chan error) {
	t.Helper()
	ready := filepath.Join(t.TempDir(), "ready")
	wrapper := filepath.Join(t.TempDir(), "wait-converter")
	const script = `#!/bin/sh
while [ ! -f "$FANOUT_SPOOL_READY" ]; do sleep 0.01; done
exec "$FANOUT_SPOOL_CONVERTER" "$@"
`
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FANOUT_SPOOL_READY", ready)
	t.Setenv("FANOUT_SPOOL_CONVERTER", converter)
	result := make(chan error, 1)
	go func() {
		full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
		if err != nil {
			result <- errors.New("could not open spool fault sink")
			return
		}
		defer func() { _ = full.Close() }()
		result <- replaceFixtureSpool(t.Context(), int(full.Fd()), scratch, ready)
	}()
	return wrapper, result
}

func replaceFixtureSpool(ctx context.Context, full int, scratch, ready string) error {
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	retry := time.NewTicker(time.Millisecond)
	defer retry.Stop()
	const fdDir = "/proc/self/fd"
	for {
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			return errors.New("could not list descriptor probe file descriptors")
		}
		for _, fd := range fds {
			path, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil || filepath.Dir(path) != scratch || !strings.HasPrefix(filepath.Base(path), "output-") {
				continue
			}
			number, err := strconv.Atoi(fd.Name())
			if err != nil || syscall.Dup3(full, number, syscall.O_CLOEXEC) != nil {
				return errors.New("could not install exclusive spool write failure")
			}
			return os.WriteFile(ready, nil, 0o600)
		}
		select {
		case <-retry.C:
		case <-timeout.C:
			return errors.New("exclusive worker did not open its spool")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
