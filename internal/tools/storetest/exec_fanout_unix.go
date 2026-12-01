//go:build !windows

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"strings"
	"sync"
)

func (r *routedRun) runSingleWorker(denominator Profile) {
	worker := workerPlan{workerLocation: workerLocation{"parallel", 0}, names: r.assignment.slot(0).names()}
	execution := r.runWorker(worker)
	transcript := execution.transcript
	if transcript.renderer != nil {
		defer func() { _ = transcript.renderer.file.Close() }()
	}
	if execution.observations.phase != "" {
		r.observations = append(r.observations, execution.observations)
	}
	r.record(execution.err)
	if execution.unstarted != nil {
		r.record(execution.unstarted)
		return
	}
	r.rows = append(r.rows, execution.row)
	r.ledger = execution.ledger
	if transcript.renderer != nil {
		replayContext := r.ctx
		if execution.row.status != 0 {
			replayContext = r.output
			if r.ctx.Err() != nil {
				transcript.closing = ""
			}
		}
		r.record(transcript.renderer.render(replayContext, r.stdout, transcript.closing))
	}
	if r.flags.CoverProfile != "" && r.ctx.Err() == nil {
		r.record(r.checkWorkerProfile(execution.profile, denominator, execution.percentage, execution.row.status != 0))
	}
}

func (r *routedRun) runFanout(denominator Profile) {
	workers := make([]workerPlan, r.workers+1)
	first := r.assignment.exclusive()
	workers[0] = workerPlan{workerLocation{"exclusive", 0}, first.names(), "-test.run=" + first.expression()}
	for index := range r.workers {
		slot := r.assignment.slot(index)
		workers[index+1] = workerPlan{workerLocation{"parallel", index}, slot.names(), "-test.run=" + slot.expression()}
	}
	executions := make([]workerExecution, len(workers))
	coverage := make([]workerCoverage, len(workers))
	run := func(i int) {
		execution := r.runWorker(workers[i])
		if execution.transcript.renderer != nil && execution.transcript.renderer.err != nil {
			worker := workers[i]
			execution.err = errors.Join(execution.err, failf("worker %s/%d output: cannot write spool", worker.phase, worker.index))
		}
		if r.flags.CoverProfile != "" && r.ctx.Err() == nil && execution.unstarted == nil {
			coverage[i], execution.err = r.collectWorkerCoverage(execution, denominator)
		}
		executions[i] = execution
	}
	run(0)
	switch first := executions[0]; {
	case r.ctx.Err() != nil:
		for i := 1; i < len(executions); i++ {
			executions[i].unstarted = r.ctx.Err()
		}
	case first.unstarted != nil || first.row.status != 0 || first.err != nil || first.ledger.Top.fail+first.ledger.Sub.fail != 0:
		for i := 1; i < len(executions); i++ {
			executions[i].unstarted = errors.New("exclusive phase failed")
		}
	default:
		var running sync.WaitGroup
		for i := 1; i < len(workers); i++ {
			running.Go(func() { run(i) })
		}
		running.Wait()
	}

	r.ledger = NewAccounting(r.pkg, r.names, r.seed).ledger
	var transcripts []workerTranscript
	for i, execution := range executions {
		r.record(execution.err)
		if execution.transcript.renderer != nil {
			transcript := execution.transcript
			defer func() { _ = transcript.renderer.file.Close() }()
			if execution.unstarted == nil {
				transcripts = append(transcripts, transcript)
			}
		}
		if execution.unstarted != nil {
			r.recordUnstarted(workers[i], execution.unstarted)
			continue
		}
		r.rows = append(r.rows, execution.row)
		r.observations = append(r.observations, execution.observations)
		r.ledger.joinWorker(execution.ledger)
	}
	if r.flags.CoverProfile != "" && r.ctx.Err() == nil {
		r.record(r.mergeWorkerCoverage(denominator, coverage))
	}
	r.replayFanout(r.stdout, transcripts)
}

func (r *routedRun) recordUnstarted(worker workerPlan, cause error) {
	reason := strings.TrimPrefix(cause.Error(), "store-runner: FAIL ")
	if errors.Is(cause, context.Canceled) {
		reason = "interrupted"
	} else if strings.HasPrefix(cause.Error(), "store-runner: FAIL ") {
		r.record(cause)
	}
	for _, name := range worker.names {
		r.record(failf("missing result: %s (not started; %s)", safeName(name), reason))
	}
}

func (ledger *Ledger) joinWorker(worker Ledger) {
	ledger.Top.pass += worker.Top.pass
	ledger.Top.skip += worker.Top.skip
	ledger.Top.fail += worker.Top.fail
	ledger.Sub.pass += worker.Sub.pass
	ledger.Sub.skip += worker.Sub.skip
	ledger.Sub.fail += worker.Sub.fail
	ledger.subtests = append(ledger.subtests, worker.subtests...)
	maps.Copy(ledger.Tests, worker.Tests)
}

func (r *routedRun) collectWorkerCoverage(execution workerExecution, denominator Profile) (workerCoverage, error) {
	id := fmt.Sprintf("%s/%d", execution.row.phase, execution.row.index)
	coverage := workerCoverage{id: id}
	if _, err := os.Stat(execution.profile); errors.Is(err, os.ErrNotExist) {
		return coverage, errors.Join(execution.err, failf("coverage: missing profile for worker %s", id))
	}
	profile, err := validatedWorkerProfile(execution.profile, denominator, execution.percentage, execution.row.status != 0)
	if err != nil {
		reason := strings.TrimPrefix(err.Error(), "store-runner: FAIL coverage: ")
		return coverage, errors.Join(execution.err, failf("coverage: worker %s: %s", id, reason))
	}
	coverage.profile = profile
	return coverage, execution.err
}

func (r *routedRun) mergeWorkerCoverage(denominator Profile, coverage []workerCoverage) error {
	for _, worker := range coverage {
		if worker.profile.Mode == "" {
			// A launch or per-worker validation already reported the cause.
			return nil
		}
	}
	merged, err := MergeProfiles(denominator, coverage)
	if err != nil {
		return err
	}
	r.workerProfile, err = ParseProfile(merged)
	if err != nil {
		return err
	}
	return r.publishWorkerProfile(merged)
}

func (r *routedRun) replayFanout(out io.Writer, transcripts []workerTranscript) {
	if len(transcripts) == 0 {
		return
	}
	if r.flags.Shuffle != "" {
		if _, err := fmt.Fprintf(out, "-test.shuffle %d\n", r.seed); err != nil {
			r.record(failf("output: cannot forward seed"))
			return
		}
	}
	mode, mark := replayText, ""
	if r.flags.Test2JSON {
		mode, mark = replayMarked, "\x16"
	}
	r.record(replayWorkers(r.output, out, transcripts, mode))
	status := "PASS"
	for _, row := range r.rows {
		if row.status != 0 {
			status = "FAIL"
		}
	}
	if len(r.errs) != 0 || r.ctx.Err() != nil {
		status = "FAIL"
	}
	if _, err := fmt.Fprintf(out, "%s%s\n", mark, status); err != nil {
		r.record(failf("output: cannot forward test result"))
		return
	}
	if r.workerProfile.Mode != "" {
		receipt := "coverage: " + r.workerProfile.Percentage() + "% of statements\n"
		if statements, _ := r.workerProfile.Totals(); statements == 0 {
			receipt = "coverage: [no statements]\n"
		}
		if _, err := fmt.Fprint(out, receipt); err != nil {
			r.record(failf("output: cannot forward coverage receipt"))
		}
	}
}
