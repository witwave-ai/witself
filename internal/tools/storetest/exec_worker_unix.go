//go:build !windows

package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

func workerSelection(names, all []string) (string, error) {
	if slices.Equal(names, all) {
		return "", nil
	}
	pattern, err := boundedRunPattern(names)
	if err != nil {
		return "", err
	}
	return "-test.run=" + pattern, nil
}

func (r *routedRun) workerCommand(worker workerPlan) (*exec.Cmd, string, error) {
	args := []string{"-test.v=test2json"}
	selection := worker.selection
	if r.workers <= 1 {
		var err error
		selection, err = workerSelection(worker.names, r.names)
		if err != nil {
			return nil, "", err
		}
	}
	if selection != "" {
		args = append(args, selection)
	}
	if r.flags.PanicOnExit0 {
		args = append(args, "-test.paniconexit0")
	}
	if r.flags.Shuffle != "" || r.workers > 1 {
		args = append(args, "-test.shuffle="+strconv.FormatInt(r.seed, 10))
	}
	if r.flags.Count != 0 {
		args = append(args, "-test.count=1")
	}
	timeout := "0"
	if !r.deadline.IsZero() {
		remaining := time.Until(r.deadline)
		if remaining <= 0 {
			return nil, "", r.workerDeadline(worker.workerLocation)
		}
		timeout = remaining.String()
	}
	args = append(args, "-test.timeout="+timeout)
	phase := "worker-" + strconv.Itoa(worker.index)
	if r.workers > 1 {
		phase = "worker-" + worker.phase + "-" + strconv.Itoa(worker.index)
	}
	profile := filepath.Join(r.scratch, phase+".cover")
	if r.flags.CoverProfile != "" {
		args = append(args, "-test.coverprofile="+profile)
	}
	cmd, _, err := r.child(phase, r.workerEnv(worker.workerLocation), args...)
	if err != nil && r.workers > 1 && !r.deadline.IsZero() && time.Until(r.deadline) <= 0 && r.ctx.Err() == nil {
		err = r.workerDeadline(worker.workerLocation)
	}
	return cmd, profile, err
}

func (r *routedRun) workerDeadline(worker workerLocation) error {
	if r.workers <= 1 {
		return failf("worker: deadline exceeded")
	}
	return failf("deadline exhausted before worker %s/%d started", worker.phase, worker.index)
}

type workerExecution struct {
	row          workerRow
	observations workerObservations
	transcript   workerTranscript
	ledger       Ledger
	profile      string
	percentage   string
	err          error
	unstarted    error
}

func (r *routedRun) runWorker(worker workerPlan) (execution workerExecution) {
	cmd, profile, err := r.workerCommand(worker)
	if err != nil {
		execution.unstarted = err
		return execution
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		execution.unstarted = failf("converter: cannot create pipe")
		return execution
	}
	defer func() { _ = reader.Close() }()
	defer func() { _ = writer.Close() }()
	events := eventStream{accounting: NewAccounting(r.pkg, worker.names, r.seed)}
	if r.flags.Shuffle == "" && r.workers <= 1 {
		events.accounting.seedText = ""
	}
	if !r.flags.Test2JSON || r.workers > 1 {
		events.renderer, err = newFailureRenderer(r.scratch)
		if err != nil {
			execution.unstarted = err
			return execution
		}
		execution.transcript = workerTranscript{workerLocation: worker.workerLocation, renderer: events.renderer}
		if r.workers > 1 {
			events.renderer.batch = true
			events.renderer.allOutput = r.flags.Test2JSON
			events.renderer.cover = r.flags.CoverProfile != ""
			events.renderer.seed = "-test.shuffle " + strconv.FormatInt(r.seed, 10) + "\n"
		}
	}
	converterCmd := exec.Command(r.converter, "-p", r.pkg)
	converterCmd.Stdin = reader
	converter, err := startProcess(converterCmd, r.runControl, &events, io.Discard, false)
	if err != nil {
		execution.unstarted = failf("converter: cannot start")
		if r.workers > 1 && errors.Is(err, context.Canceled) {
			execution.unstarted = err
		}
		return execution
	}
	_ = reader.Close()
	stopWrite := context.AfterFunc(r.output, func() { _ = writer.Close() })
	defer stopWrite()
	output := workerOutput{converter: writer, lastByte: '\n', delay: r.delay}
	if r.flags.Test2JSON && r.workers <= 1 {
		output.forward = r.stdout
	}
	result, wall, runErr := r.executeWorker(worker.workerLocation, cmd, &output)
	closing := closingLine(r.pkg, result.status, wall)
	if runErr == nil {
		execution.row = workerRow{worker, wall, result.status}
		if output.lastByte != '\n' {
			// Keep our summary separate from the worker's unchanged bytes.
			_, _ = output.Write([]byte{'\n'})
		}
		output.convert([]byte("\x16" + closing))
	}
	_ = writer.Close()
	converted := converter.wait(time.Now().Add(r.delay), r.delay)
	execution.err = converterFailure(converted, output.pipeErr)
	execution.observations = workerObservations{worker.workerLocation, events.observed}
	if runErr != nil {
		execution.unstarted = runErr
		return execution
	}
	var accountErr error
	execution.ledger, accountErr = events.finish(result.status, r.flags.Shuffle != "" || r.workers > 1)
	execution.err = errors.Join(execution.err, accountErr, workerFailure(result, &events, output.outputErr))
	execution.transcript.closing = closing
	execution.profile, execution.percentage = profile, events.percentage
	if r.workers > 1 {
		execution.percentage = events.renderer.workerPercentage(result.status)
	}
	return execution
}

func (r *routedRun) executeWorker(worker workerLocation, cmd *exec.Cmd, out *workerOutput) (processResult, time.Duration, error) {
	var prepare func() error
	var deadlineErr error
	if r.workers > 1 && !r.deadline.IsZero() {
		deadlineErr = r.workerDeadline(worker)
		prepare = func() error {
			remaining := time.Until(r.deadline)
			if remaining <= 0 {
				return deadlineErr
			}
			for index, arg := range cmd.Args {
				if strings.HasPrefix(arg, "-test.timeout=") {
					cmd.Args[index] = "-test.timeout=" + remaining.String()
					break
				}
			}
			return nil
		}
	}
	started := time.Now()
	child, err := startProcess(cmd, r.runControl, out, nil, true, prepare)
	if err != nil {
		if err == deadlineErr || r.workers > 1 && errors.Is(err, context.Canceled) {
			return processResult{}, 0, err
		}
		return processResult{}, 0, failf("worker: cannot start test binary")
	}
	// The test binary owns its timeout; cmd/go can still interrupt the runner.
	result := child.wait(time.Time{}, r.captureSilence())
	return result, time.Since(started), nil
}

func converterFailure(result processResult, pipeErr error) error {
	switch {
	case result.expired:
		return failf("converter: did not finish")
	case result.status != 0:
		return failf("converter: exited %d", result.status)
	case result.ioFailed || pipeErr != nil:
		return failf("converter: incomplete stream")
	default:
		return nil
	}
}

func workerFailure(result processResult, stream *eventStream, outputErr error) error {
	var observed error
	if result.status != 0 {
		switch {
		case result.signal != 0:
			observed = failf("worker ended by %s", result.signal)
		case result.status == 2 && stream.timeoutSeen:
			observed = failf("worker reported a test timeout")
		case result.status == 2 && stream.panicSeen:
			observed = failf("worker reported a panic")
		case stream.packageRace && !stream.accounting.outsideRace:
			observed = failf("worker reported a package-level race")
		}
	}
	if result.ioFailed || outputErr != nil {
		return errors.Join(observed, failf("output: cannot forward test output"))
	}
	return observed
}

func (r *routedRun) checkWorkerProfile(path string, denominator Profile, percentage string, abnormal bool) error {
	profile, err := validatedWorkerProfile(path, denominator, percentage, abnormal)
	if err != nil {
		return err
	}
	r.workerProfile = profile
	// A single worker publishes its original bytes, including for a valid
	// abnormal profile. The denominator was checked above.
	merged, err := MergeProfiles(profile, []workerCoverage{{id: "0", profile: profile}})
	if err != nil {
		return err
	}
	return r.publishWorkerProfile(merged)
}

func validatedWorkerProfile(path string, denominator Profile, percentage string, abnormal bool) (Profile, error) {
	profile, err := readProfile(path, "worker")
	if err != nil {
		return Profile{}, err
	}
	if abnormal && percentage == "" {
		err = checkCoverageStructure(profile, denominator, denominator.Mode)
	} else {
		err = CheckCoverage(profile, denominator, denominator.Mode, percentage)
	}
	return profile, err
}

func (r *routedRun) publishWorkerProfile(merged []byte) error {
	if err := publishAtomic(r.flags.CoverProfile, merged); err != nil {
		return failf("coverage: cannot publish profile")
	}
	return nil
}
