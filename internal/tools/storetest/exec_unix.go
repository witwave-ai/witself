//go:build !windows

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const storePackage = "github.com/witwave-ai/witself/internal/store"

func runExec(args []string) int {
	options, binary, err := routeArgs(args)
	if err != nil {
		return execFailure(2, err)
	}
	if hasModfileFlag(os.Getenv("GOFLAGS")) {
		return execFailure(2, failf("module: -modfile is unsupported in GOFLAGS"))
	}
	pkg, err := packageAtWorkingDirectory()
	if err != nil {
		return execFailure(2, err)
	}
	inParts := options.parts != "" && pkg == partsPackage
	if pkg != options.target && !inParts {
		_ = syscall.Exec(binary[0], binary, os.Environ())
		return execFailure(2, failf("cannot exec test binary"))
	}
	if inParts {
		return runParts(options.parts, binary)
	}
	return runRouted(options, binary)
}

func hasModfileFlag(flags string) bool {
	const spaces = " \t\r\n"
	for flags = strings.TrimLeft(flags, spaces); flags != ""; flags = strings.TrimLeft(flags, spaces) {
		var field string
		// cmd/go permits single or double quotes around an entire GOFLAGS field.
		if flags[0] == '\'' || flags[0] == '"' {
			var closed bool
			field, flags, closed = strings.Cut(flags[1:], flags[:1])
			if !closed {
				return false
			}
		} else if end := strings.IndexAny(flags, spaces); end >= 0 {
			field, flags = flags[:end], flags[end:]
		} else {
			field, flags = flags, ""
		}
		name, _, _ := strings.Cut(field, "=")
		if name == "-modfile" || name == "--modfile" {
			return true
		}
	}
	return false
}

type routeOptions struct {
	target, converter, allocation, parts string
	workers                              int
}

func routeArgs(args []string) (routeOptions, []string, error) {
	const usage = "usage: [-route import-path] [-converter absolute-path] test-binary [test-flags]"
	options := routeOptions{target: storePackage}
	for len(args) > 0 {
		switch args[0] {
		case "-route":
			if len(args) < 3 || args[1] == "" {
				return routeOptions{}, nil, failf(usage)
			}
			options.target = args[1]
		case "-converter":
			if len(args) < 3 {
				return routeOptions{}, nil, failf(usage)
			}
			if !executableConverter(args[1]) {
				return routeOptions{}, nil, failf("converter: path must be an absolute executable regular file")
			}
			options.converter = args[1]
		case "-workers":
			if len(args) < 2 {
				return routeOptions{}, nil, failf("invalid worker count")
			}
			count, err := strconv.ParseUint(args[1], 10, 8)
			if err != nil || count < 1 || count > 4 {
				return routeOptions{}, nil, failf("invalid worker count")
			}
			options.workers = int(count)
		case "-allocation":
			if len(args) < 2 || !filepath.IsAbs(args[1]) {
				return routeOptions{}, nil, failf("allocation: path must be absolute")
			}
			options.allocation = args[1]
		case "-parts":
			if len(args) < 2 || !filepath.IsAbs(args[1]) {
				return routeOptions{}, nil, failf("parts: path must be absolute")
			}
			options.parts = args[1]
		default:
			if options.workers == 0 {
				options.workers = 1
			}
			if options.workers == 1 && options.allocation != "" {
				return routeOptions{}, nil, failf("allocation is only supported with more than one worker")
			}
			if options.workers > 1 && options.allocation == "" {
				return routeOptions{}, nil, failf("allocation is required for several workers")
			}
			return options, args, nil
		}
		args = args[2:]
	}
	return routeOptions{}, nil, failf(usage)
}

func executableConverter(path string) bool {
	if !filepath.IsAbs(path) {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && unix.Access(path, unix.X_OK) == nil
}

func execFailure(status int, err error) int {
	fmt.Fprintln(os.Stderr, err)
	return status
}

type workerPlan struct {
	workerLocation
	names     []string
	selection string
}

type workerRow struct {
	workerPlan
	wall   time.Duration
	status int
}

type routedRun struct {
	*runControl
	stdout, stderr    *consumerOutput
	converter         string
	pkg, binary       string
	flags             TestFlags
	deadline          time.Time
	scratch           string
	seed              int64
	workers           int
	workerEnvs        [][]string
	names, benchmarks []string
	assignment        storePlan
	observations      []workerObservations
	rows              []workerRow
	ledger            Ledger
	workerProfile     Profile
	errs              []error
}

func runRouted(options routeOptions, binary []string) int {
	started := time.Now()
	flags, err := ParseFlags(binary[1:])
	if err != nil {
		return execFailure(2, err)
	}
	var workerEnvs [][]string
	if options.workers > 1 {
		workerEnvs, err = allocationEnvironments(options)
		if err != nil {
			return execFailure(2, err)
		}
	}
	control, look := interruptionContext(testDelay(flags.Timeout))
	defer func() {
		look()
		control.stopTimer()
	}()
	run := routedRun{
		runControl: control, pkg: options.target, converter: options.converter, binary: binary[0], flags: flags,
		workers: options.workers, workerEnvs: workerEnvs,
	}
	run.stdout, err = newConsumerOutput(os.Stdout, control)
	if err != nil {
		return execFailure(1, failf("output: cannot open standard output"))
	}
	defer func() { _ = run.stdout.file.Close() }()
	run.stderr, err = newConsumerOutput(os.Stderr, control)
	if err != nil {
		return execFailure(1, failf("output: cannot open standard error"))
	}
	defer func() { _ = run.stderr.file.Close() }()
	if flags.Timeout > 0 {
		run.deadline = started.Add(flags.Timeout)
	}
	run.seed = shuffleSeed(flags.Shuffle, started)
	run.scratch, err = os.MkdirTemp("", "store-runner-")
	if err != nil {
		return execFailure(1, failf("cannot create scratch directory"))
	}
	run.record(run.run())
	if err := os.RemoveAll(run.scratch); err != nil {
		run.record(failf("cannot remove scratch directory"))
	}
	return run.finish(look)
}

func shuffleSeed(flag string, now time.Time) int64 {
	if flag == "on" {
		return now.UnixNano()
	}
	seed, _ := strconv.ParseInt(flag, 10, 64)
	return seed
}

func (r *routedRun) record(err error) {
	if err != nil && !errors.Is(err, context.Canceled) {
		r.errs = append(r.errs, err)
	}
}

func (r *routedRun) run() error {
	if r.converter == "" {
		if err := r.resolveConverter(); err != nil {
			return err
		}
	}
	if err := r.listTests(); err != nil {
		return err
	}
	var denominator Profile
	if r.flags.CoverProfile != "" {
		var err error
		denominator, err = r.denominator()
		if err != nil {
			return err
		}
	}

	assignment, err := plan(r.names, r.workers)
	if err != nil {
		return err
	}
	r.assignment = assignment
	if r.workers > 1 {
		r.runFanout(denominator)
		return nil
	}
	r.runSingleWorker(denominator)
	return nil
}

func (r *routedRun) workerEnv(worker workerLocation) []string {
	if worker.phase == "parallel" && worker.index > 0 {
		return r.workerEnvs[worker.index]
	}
	return os.Environ()
}

func (r *routedRun) child(phase string, inherited []string, args ...string) (*exec.Cmd, string, error) {
	if r.ctx.Err() != nil {
		return nil, "", r.ctx.Err()
	}
	if !r.deadline.IsZero() && !time.Now().Before(r.deadline) {
		return nil, "", failf("%s: deadline exceeded", phase)
	}
	dir := filepath.Join(r.scratch, phase)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, "", failf("%s: cannot create coverage directory", phase)
	}
	if r.flags.GoCoverDir != "" || r.flags.CoverProfile != "" {
		args = append(args, "-test.gocoverdir="+dir)
	}
	cmd := exec.Command(r.binary, args...)
	cmd.Env = append(inherited, "GOCOVERDIR="+dir)
	return cmd, dir, nil
}

func (r *routedRun) resolveConverter() error {
	cmd := exec.Command("go", "tool", "-n", "test2json")
	var pathOutput boundedListing
	child, err := startProcess(cmd, r.runControl, &pathOutput, io.Discard, true)
	if err == nil {
		// The fallback budget includes output held open by the Go tool's descendants.
		child.deadlineDuringDrain = true
		result := child.wait(r.deadline, r.delay)
		if result.status == 0 && !result.expired && !result.ioFailed && !pathOutput.oversized {
			path := strings.TrimSuffix(pathOutput.buffer.String(), "\n")
			if !strings.ContainsAny(path, "\r\n") && executableConverter(path) {
				r.converter = path
				return nil
			}
		}
	}
	if r.ctx.Err() != nil {
		return r.ctx.Err()
	}
	return failf("converter: cannot resolve test2json")
}

func (r *routedRun) captureSilence() time.Duration {
	if r.flags.Timeout == 0 {
		return 0
	}
	return r.delay
}

func (r *routedRun) listTests() (err error) {
	cmd, _, err := r.child("list", os.Environ(), "-test.list", ".*")
	if err != nil {
		return err
	}
	var stdout, stderr bootstrapOutput
	defer func() {
		if err != nil {
			stdout.show(r.stderr)
			stderr.show(r.stderr)
		}
	}()
	var listing boundedListing
	child, err := startProcess(cmd, r.runControl, io.MultiWriter(&stdout, &listing), &stderr, true)
	if err != nil {
		return failf("list: cannot start test binary")
	}
	result := child.wait(r.deadline, r.captureSilence())
	if r.ctx.Err() != nil {
		return r.ctx.Err()
	}
	if result.expired {
		return failf("list: deadline exceeded")
	}
	if result.ioFailed || listing.oversized {
		return failf("list: cannot read test names")
	}
	r.names, r.benchmarks, err = ParseList(listing.buffer.Bytes(), result.status)
	return err
}

func (r *routedRun) denominator() (_ Profile, err error) {
	path := filepath.Join(r.scratch, "denominator.cover")
	cmd, _, err := r.child("denominator", os.Environ(), "-test.run=^$", "-test.coverprofile="+path)
	if err != nil {
		return Profile{}, err
	}
	var output bootstrapOutput
	defer func() {
		if err != nil {
			output.show(r.stderr)
		}
	}()
	child, err := startProcess(cmd, r.runControl, &output, nil, true)
	if err != nil {
		return Profile{}, failf("coverage: cannot start denominator run")
	}
	result := child.wait(r.deadline, r.captureSilence())
	if r.ctx.Err() != nil {
		return Profile{}, r.ctx.Err()
	}
	switch {
	case result.expired:
		return Profile{}, failf("denominator: deadline exceeded")
	case result.status != 0:
		return Profile{}, failf("coverage: denominator exited %d", result.status)
	case result.ioFailed:
		return Profile{}, failf("coverage: cannot read denominator output")
	}
	return readProfile(path, "denominator")
}

func readProfile(path, role string) (Profile, error) {
	bytes, err := os.ReadFile(path)
	if err != nil {
		return Profile{}, failf("coverage: cannot read %s profile", role)
	}
	return ParseProfile(bytes)
}

func (r *routedRun) finish(look func() os.Signal) int {
	status := 0
	var wall time.Duration
	for _, row := range r.rows {
		wall += row.wall
		if status == 0 {
			status = row.status
		}
	}
	if len(r.ledger.listed) == 0 && len(r.names) != 0 {
		r.ledger = NewAccounting(r.pkg, r.names, r.seed).ledger
	}
	statements, covered := r.workerProfile.Totals()
	text := FormatLedger(r.ledger, r.seed, wall, len(r.workerProfile.Blocks), statements, covered)
	fileText, accountingErr := r.fileLedger(text)
	r.record(accountingErr)
	if path := os.Getenv("WITSELF_STORE_TEST_LEDGER"); path != "" {
		if err := publishAtomic(path, []byte(fileText)); err != nil {
			r.record(failf("ledger: cannot publish file"))
		}
	}
	if sig := look(); sig != nil {
		missing := len(r.names) - r.ledger.Top.pass - r.ledger.Top.skip - r.ledger.Top.fail
		r.record(failf("interrupted by %s; %d results missing", sig, missing))
		if r.workers <= 1 {
			status = 1
		}
	}
	failures := errors.Join(r.errs...)
	if failures != nil && status == 0 {
		status = 1
	}
	if failures != nil {
		_, _ = fmt.Fprintln(r.stderr, failures)
	}
	if r.flags.Test2JSON || status != 0 {
		_, _ = fmt.Fprint(r.stdout, text)
	}
	if r.ctx.Err() != nil && (r.workers <= 1 || status == 0) {
		return 1
	}
	return status
}

func (r *routedRun) fileLedger(summary string) (string, error) {
	var text strings.Builder
	fmt.Fprintf(&text, "package %s\n", r.pkg)
	text.WriteString(summary)
	for _, name := range r.benchmarks {
		fmt.Fprintf(&text, "benchmark %s: not run\n", safeName(name))
	}
	for _, row := range r.rows {
		if r.workers > 1 {
			fmt.Fprintf(&text, "worker %s %d: wall=%s exit=%d names=", row.phase, row.index, row.wall, row.status)
		} else {
			fmt.Fprintf(&text, "worker %d: wall=%s exit=%d names=", row.index, row.wall, row.status)
		}
		for i, name := range row.names {
			if i != 0 {
				text.WriteByte(',')
			}
			text.WriteString(safeName(name))
		}
		text.WriteByte('\n')
	}
	valid := len(r.errs) == 0
	if r.workers > 1 {
		valid = valid && r.ledger.Top.fail+r.ledger.Sub.fail == 0 && r.ctx.Err() == nil
	}
	err := writeAccounting(&text, r.names, r.assignment, r.observations, valid)
	return text.String(), err
}
