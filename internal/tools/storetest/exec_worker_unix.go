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
	selection, err := workerSelection(worker.names, r.names)
	if err != nil {
		return nil, "", err
	}
	if selection != "" {
		args = append(args, selection)
	}
	if r.flags.PanicOnExit0 {
		args = append(args, "-test.paniconexit0")
	}
	if r.flags.Shuffle != "" {
		args = append(args, "-test.shuffle="+strconv.FormatInt(r.seed, 10))
	}
	if r.flags.Count != 0 {
		args = append(args, "-test.count=1")
	}
	timeout := "0"
	if !r.deadline.IsZero() {
		remaining := time.Until(r.deadline)
		if remaining <= 0 {
			return nil, "", failf("worker: deadline exceeded")
		}
		timeout = remaining.String()
	}
	args = append(args, "-test.timeout="+timeout)
	phase := "worker-" + strconv.Itoa(worker.index)
	profile := filepath.Join(r.scratch, phase+".cover")
	if r.flags.CoverProfile != "" {
		args = append(args, "-test.coverprofile="+profile)
	}
	cmd, _, err := r.child(phase, workerEnv(worker.index), args...)
	return cmd, profile, err
}

func (r *routedRun) runWorker(worker workerPlan, denominator Profile) error {
	cmd, profile, err := r.workerCommand(worker)
	if err != nil {
		return err
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return failf("converter: cannot create pipe")
	}
	defer func() { _ = reader.Close() }()
	defer func() { _ = writer.Close() }()
	events := eventStream{accounting: NewAccounting(r.pkg, worker.names, r.seed)}
	if r.flags.Shuffle == "" {
		events.accounting.seedText = ""
	}
	if !r.flags.Test2JSON {
		events.renderer, err = newFailureRenderer(r.scratch)
		if err != nil {
			return err
		}
		defer func() { _ = events.renderer.file.Close() }()
	}
	converterCmd := exec.Command(r.converter, "-p", r.pkg)
	converterCmd.Stdin = reader
	converter, err := startProcess(converterCmd, r.runControl, &events, io.Discard, false)
	if err != nil {
		return failf("converter: cannot start")
	}
	_ = reader.Close()

	stopWrite := context.AfterFunc(r.output, func() { _ = writer.Close() })
	defer stopWrite()
	output := workerOutput{converter: writer, lastByte: '\n', delay: r.delay}
	if r.flags.Test2JSON {
		output.forward = r.stdout
	}
	result, wall, runErr := r.executeWorker(cmd, &output)
	closing := closingLine(r.pkg, result.status, wall)
	if runErr == nil {
		r.rows = append(r.rows, workerRow{worker, wall, result.status})
		if output.lastByte != '\n' {
			// Keep our summary separate from the worker's unchanged bytes.
			_, _ = output.Write([]byte{'\n'})
		}
		output.convert([]byte("\x16" + closing))
	}
	_ = writer.Close()
	converted := converter.wait(time.Now().Add(r.delay), r.delay)
	r.record(converterFailure(converted, output.pipeErr))
	r.observations = append(r.observations, workerObservations{worker.workerLocation, events.observed})
	if runErr != nil {
		return runErr
	}
	ledger, accountErr := events.finish(result.status, r.flags.Shuffle != "")
	r.ledger = ledger
	r.record(accountErr)
	r.record(workerFailure(result, &events, output.outputErr))
	if events.renderer != nil {
		replayContext := r.ctx
		if result.status != 0 {
			replayContext = r.output
		}
		if r.ctx.Err() != nil && result.status != 0 {
			// A failed worker's package footer can precede the interruption diagnostic,
			// and cmd/go adds its own.
			closing = ""
		}
		r.record(replayWorkers(replayContext, r.stdout, []workerTranscript{{worker.workerLocation, events.renderer, closing}}, false))
	}
	if r.flags.CoverProfile != "" && r.ctx.Err() == nil {
		r.record(r.checkWorkerProfile(profile, denominator, events.percentage, result.status != 0))
	}
	return nil
}

func (r *routedRun) executeWorker(cmd *exec.Cmd, out *workerOutput) (processResult, time.Duration, error) {
	started := time.Now()
	child, err := startProcess(cmd, r.runControl, out, nil, true)
	if err != nil {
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
	profile, err := readProfile(path, "worker")
	if err != nil {
		return err
	}
	if abnormal && percentage == "" {
		err = checkCoverageStructure(profile, denominator, denominator.Mode)
	} else {
		err = CheckCoverage(profile, denominator, denominator.Mode, percentage)
	}
	if err != nil {
		return err
	}
	r.workerProfile = profile
	// The legacy receipt check above admits Go's duplicate-span permutations.
	// This profile already passed that check. No other profile is being aligned.
	merged, err := MergeProfiles(profile, []workerCoverage{{id: "0", profile: profile}})
	if err != nil {
		return err
	}
	if err := publishAtomic(r.flags.CoverProfile, merged); err != nil {
		return failf("coverage: cannot publish profile")
	}
	return nil
}
