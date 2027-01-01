//go:build !windows

package main

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// partsPackage is the one package whose tests run in parts: processes of its
// test program side by side, each with one line of the parts file as -test.run.
const partsPackage = "github.com/witwave-ai/witself/internal/localcell"

type testPart struct {
	pattern string
	output  []byte
	wall    time.Duration
	status  int
	red     string // Why the part is red; empty when it is green.
}

func runParts(path string, binary []string) int {
	flags, err := ParseFlags(binary[1:])
	if err == nil && flags.Test2JSON {
		err = failf("parts: test2json output is unsupported")
	}
	if err != nil {
		return execFailure(2, err)
	}
	control, look := interruptionContext(testDelay(flags.Timeout))
	defer control.stopTimer()
	run := routedRun{runControl: control, pkg: partsPackage, binary: binary[0], flags: flags}
	if flags.Timeout > 0 {
		run.deadline = time.Now().Add(flags.Timeout) // Of the listing: each part has the whole limit.
	}
	run.stdout, err = newConsumerOutput(os.Stdout, control)
	if err == nil {
		run.stderr, err = newConsumerOutput(os.Stderr, control)
	}
	if err != nil {
		return execFailure(1, failf("output: cannot open standard output or error"))
	}
	run.scratch, err = os.MkdirTemp("", "store-runner-")
	if err != nil {
		return execFailure(1, failf("cannot create scratch directory"))
	}
	status, err := run.runAllParts(path)
	run.record(err)
	if err := os.RemoveAll(run.scratch); err != nil {
		run.record(failf("cannot remove scratch directory"))
	}
	sig := look()
	if sig != nil {
		run.record(failf("interrupted by %s", sig))
	}
	if failures := errors.Join(run.errs...); failures != nil {
		// A broken standard output closes run.stderr too. Write past it then, but
		// not after a signal, when nobody may be reading.
		if _, err := fmt.Fprintln(run.stderr, failures); err != nil && sig == nil {
			_, _ = fmt.Fprintln(run.stderr.file, failures)
		}
		status = cmp.Or(status, 1)
	}
	return status
}

// runAllParts returns the status of the first red part, and as its error a
// failure of the runner itself or context.Canceled.
func (r *routedRun) runAllParts(path string) (int, error) {
	if err := r.listTests(); err != nil {
		return 1, err
	}
	parts, err := r.readParts(path)
	if err != nil {
		return 1, err
	}
	coverage := make([]workerCoverage, len(parts))
	var running sync.WaitGroup
	for i := range parts {
		running.Go(func() { coverage[i] = r.runPart(&parts[i], strconv.Itoa(i+1)) })
	}
	running.Wait()

	status, report := r.partsReport(parts)
	if status == 0 && r.flags.CoverProfile != "" {
		if err = r.mergeWorkerCoverage(coverage[0].profile, coverage); err == nil {
			fmt.Fprintf(report, "coverage: %s%% of statements\n", r.workerProfile.Percentage())
		}
	}
	if _, writeErr := r.stdout.Write(report.Bytes()); writeErr != nil {
		err = errors.Join(err, failf("output: cannot write the results of the parts"))
	}
	return status, err
}

// readParts refuses the file unless each line is the pattern that RunPattern
// makes of its names and the lines together hold each listed test once.
func (r *routedRun) readParts(path string) (parts []testPart, _ error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, failf("parts: cannot read file")
	}
	placed := make(map[string]bool, len(r.names)) // Each listed test, true once a part names it.
	for _, name := range r.names {
		placed[name] = false
	}
	for line := range strings.SplitSeq(strings.TrimSuffix(string(data), "\n"), "\n") {
		parts = append(parts, testPart{pattern: line})
		names := strings.Split(strings.TrimSuffix(strings.TrimPrefix(line, "^("), ")$"), "|")
		if RunPattern(names) != line {
			return nil, failf("parts: part %d is not an anchored pattern of names", len(parts))
		}
		if names[0] == "" {
			return nil, failf("parts: part %d names no test", len(parts))
		}
		for _, name := range names {
			again, listed := placed[name]
			if !listed {
				return nil, failf("parts: part %d names %s, which is not a listed test", len(parts), safeName(name))
			}
			if again {
				return nil, failf("parts: part %d names %s a second time", len(parts), safeName(name))
			}
			placed[name] = true
		}
	}
	for _, name := range r.names {
		if !placed[name] {
			return nil, failf("parts: no part names %s", safeName(name))
		}
	}
	return parts, nil
}

func (r *routedRun) runPart(part *testPart, id string) workerCoverage {
	coverage := workerCoverage{id: id}
	base := filepath.Join(r.scratch, "part-"+id)
	args := []string{"-test.run=" + part.pattern, "-test.timeout=" + r.flags.Timeout.String()}
	if r.flags.PanicOnExit0 {
		args = append(args, "-test.paniconexit0")
	}
	if r.flags.Shuffle != "" {
		args = append(args, "-test.shuffle="+r.flags.Shuffle)
	}
	if r.flags.CoverProfile != "" {
		args = append(args, "-test.coverprofile="+base+".cover")
	}
	part.red = "not started"
	cmd, _, err := r.child("part-"+id, os.Environ(), args...)
	if err != nil {
		return coverage
	}
	file, err := os.Create(base + ".out")
	if err != nil {
		return coverage
	}
	defer func() { _ = file.Close() }()
	started := time.Now()
	child, err := startProcess(cmd, r.runControl, file, nil, true)
	if err != nil {
		return coverage
	}
	// The test binary owns its timeout; cmd/go can still interrupt the runner.
	result := child.wait(time.Time{}, r.captureSilence())
	part.wall, part.status, part.red = time.Since(started), result.status, ""
	part.output, err = os.ReadFile(file.Name())
	lines := slices.Concat([]byte{'\n'}, part.output, []byte{'\n'})
	switch {
	case result.status != 0:
		part.red = "exit " + strconv.Itoa(result.status)
	case result.ioFailed || err != nil:
		part.red = "output not read to its end"
	case bytes.Contains(lines, []byte("\ntesting: warning: no tests to run\n")):
		part.red = "no tests to run" // Go itself passes such a run.
	case r.flags.CoverProfile != "":
		if coverage.profile, err = readProfile(base+".cover", "part"); err != nil {
			part.red = "no readable coverage profile"
		}
	}
	return coverage
}

// partsReport returns the status of the first red part and the text for go: a
// line for each part, then the output of each red one, or of all after a signal.
func (r *routedRun) partsReport(parts []testPart) (status int, text *bytes.Buffer) {
	text = new(bytes.Buffer)
	for i, part := range parts {
		result := "PASS"
		if part.red != "" {
			result = "FAIL (" + part.red + ")"
			status = cmp.Or(status, part.status, 1)
		}
		fmt.Fprintf(text, "localcell part %d of %d: %s %.1fs\n", i+1, len(parts), result, part.wall.Seconds())
	}
	for i, part := range parts {
		if part.red != "" || r.ctx.Err() != nil {
			output := bytes.TrimSuffix(part.output, []byte{'\n'})
			fmt.Fprintf(text, "localcell part %d of %d, its output:\n%s\n", i+1, len(parts), output)
		}
	}
	return status, text
}
