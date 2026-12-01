package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Event is the portion of a test2json event needed for accounting.
type Event struct {
	Action, Package, Test, Output, OutputType string
}

// ParseEvent reads one test2json object. Line is the caller's 1-based input line.
func ParseEvent(raw []byte, line int) (Event, error) {
	var event Event
	if json.Unmarshal(raw, &event) != nil || event.Action == "" {
		return Event{}, failf("events: invalid event on line %d", line)
	}
	return event, nil
}

// ParseEvents is the whole-stream convenience for callers that already hold the bytes.
func ParseEvents(data []byte) ([]Event, error) {
	var events []Event
	for line := 1; len(data) != 0; line++ {
		var raw []byte
		raw, data, _ = bytes.Cut(data, []byte("\n"))
		event, err := ParseEvent(raw, line)
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, nil
}

type counts struct{ pass, skip, fail int }

func (c *counts) add(status string) {
	switch status {
	case "pass":
		c.pass++
	case "skip":
		c.skip++
	case "fail":
		c.fail++
	}
}

type result struct {
	status                string
	skip                  textDigest
	notRun                diagnostics
	parent                *result
	startedAt, observedAt int
	failedChildAt         int
	skipPresent           bool
	lines                 outputLines
	longLine              longOutputLine
}

// For a skip, keep the last source-framed log line. A multi-line skip
// message is compared by its first line only.
// test2json cannot distinguish t.Skip("x") from t.Log("x") and t.SkipNow(),
// and logs from cleanup can follow either, so this is a convention.
func (r *result) finish(status string, raw *rawDiagnostics) {
	r.flushOutput(raw)
	r.status = status
	if status != "skip" {
		r.skip = textDigest{}
		r.skipPresent = false
	}
}

func terminalAction(action string) bool {
	return action == "pass" || action == "skip" || action == "fail"
}

func buildEvent(action string) bool {
	return action == "build-output" || action == "build-fail"
}

func testLabel(name string) string {
	top, _, sub := strings.Cut(name, "/")
	if sub {
		return "a subtest of " + safeName(top)
	}
	return safeName(top)
}

func subtestLabel(name string, index int) string {
	owner, _, _ := strings.Cut(name, "/")
	return fmt.Sprintf("a subtest of %s (event %d)", safeName(owner), index)
}

type Ledger struct {
	Tests            map[string]*result
	Top, Sub         counts
	ExitStatus       int
	listed, subtests []string
	rawNotRun        rawDiagnostics
}

// Accounting holds the observations for one streamed test2json run.
type Accounting struct {
	ledger                     Ledger
	packageName, packageStatus string
	inferListed                bool
	topStarts                  []string
	seedText                   string
	packageLines               outputLines
	packageLongLine            trimmedLine
	eventIndex                 int
	packageSeen, seedSeen      bool
	wrongSeed                  bool
	outsideRace                bool
	refusal                    error
	finished                   bool
	finishErr                  error
}

// NewAccounting constructs a ledger for the worker's package, ParseList names and shuffle seed.
func NewAccounting(packageName string, listed []string, seed int64) *Accounting {
	a := &Accounting{
		ledger:      Ledger{Tests: make(map[string]*result, len(listed)), listed: slices.Clone(listed)},
		packageName: packageName,
		seedText:    "-test.shuffle " + strconv.FormatInt(seed, 10),
	}
	for _, name := range listed {
		a.ledger.Tests[name] = &result{}
	}
	return a
}

// Add accepts one event, or returns the first refusal. After refusal, call Finish
// with the worker's actual exit status to obtain the partial ledger.
func (a *Accounting) Add(event Event) error {
	if a.finished {
		return failf("events: event after finish")
	}
	if a.refusal == nil {
		a.eventIndex++
		a.refusal = a.add(event)
	}
	return a.refusal
}

func (a *Accounting) add(event Event) error {
	if buildEvent(event.Action) {
		return nil
	}
	if a.inferListed && !a.packageSeen {
		a.packageName = event.Package
	}
	if a.packageName == "" || event.Package != a.packageName {
		if a.packageSeen && event.Package != "" {
			return failf("events: multiple packages")
		}
		return failf("events: unexpected package")
	}
	a.packageSeen = true
	if event.Action == "output" && strings.ContainsRune(event.Output, '\x16') {
		// A frame too long for the converter's buffer can survive as raw output.
		return failf("events: unconverted frame at event %d", a.eventIndex)
	}
	isTerminal := terminalAction(event.Action)
	if event.Test == "" && !isTerminal && event.Action != "run" && event.Action != "output" {
		return nil
	}
	if a.packageStatus != "" {
		if isTerminal && event.Test == "" {
			return failf("package results 2, want 1")
		}
		return failf("events: event after package result")
	}
	if event.Test != "" {
		return a.testEvent(event)
	}
	if isTerminal {
		a.packageLines.flush(a.packageLine, a.packageFragment)
		a.packageStatus = event.Action
	} else if event.Action == "output" {
		a.packageLines.write(event, a.packageLine, a.packageFragment)
	}
	if a.wrongSeed {
		return failf("worker did not report %s", a.seedText)
	}
	return nil
}

func (a *Accounting) packageLine(line, _ string) {
	a.ledger.rawNotRun.record(line)
	a.packageMarker(line)
}

func (a *Accounting) packageMarker(line string) {
	if a.seedText == "" {
		return
	}
	if strings.HasPrefix(line, "-test.shuffle ") {
		a.seedSeen = true
		a.wrongSeed = a.wrongSeed || line != a.seedText
	}
	if line == "testing: race detected outside of test execution" {
		a.outsideRace = true
	}
}

func (a *Accounting) testEvent(event Event) error {
	name := event.Test
	r := a.ledger.Tests[name]
	if r == nil {
		top, _, sub := strings.Cut(name, "/")
		parent := a.ledger.Tests[top]
		if parent == nil {
			switch {
			case a.inferListed:
				parent = new(result)
				a.ledger.Tests[top] = parent
				a.ledger.listed = append(a.ledger.listed, top)
			case sub:
				return failf("subtest has unknown parent: a subtest of <name> (event %d)", a.eventIndex)
			case terminalAction(event.Action):
				return failf("unlisted result: <name> (event %d)", a.eventIndex)
			default:
				return failf("unlisted event: <name> (event %d)", a.eventIndex)
			}
		}
		r = parent
		if sub {
			// A slash can occur inside one t.Run name. The only certain owner
			// is the top-level test before the first slash.
			r = &result{parent: parent, observedAt: a.eventIndex}
			a.ledger.Tests[name] = r
			a.ledger.subtests = append(a.ledger.subtests, name)
		}
	}
	switch event.Action {
	case "run":
		if r.startedAt != 0 {
			return failf("duplicate start: %s", a.eventLabel(name))
		}
		if r.parent != nil && (r.parent.startedAt == 0 || r.parent.status != "") {
			return failf("subtest started outside parent: %s", a.eventLabel(name))
		}
		r.startedAt = a.eventIndex
		if a.inferListed && r.parent == nil {
			a.topStarts = append(a.topStarts, name)
		}
	case "output":
		r.recordOutput(event, &a.ledger.rawNotRun)
	case "pass", "skip", "fail":
		return a.testResult(name, r, event.Action)
	}
	return nil
}

func (a *Accounting) eventLabel(name string) string {
	if strings.Contains(name, "/") {
		return subtestLabel(name, a.eventIndex)
	}
	return safeName(name)
}

func (a *Accounting) testResult(name string, r *result, action string) error {
	switch {
	case r.startedAt == 0:
		return failf("result without start: %s", a.eventLabel(name))
	case r.status != "":
		return failf("duplicate result: %s", a.eventLabel(name))
	case r.parent != nil && r.parent.status != "":
		return failf("subtest ended after parent: %s", a.eventLabel(name))
	case r.failedChildAt != 0 && action != "fail":
		return failf("parent of failed subtest did not fail: %s", subtestLabel(name, r.failedChildAt))
	}
	r.finish(action, &a.ledger.rawNotRun)
	if r.parent == nil {
		a.ledger.Top.add(action)
	} else {
		a.ledger.Sub.add(action)
		if action == "fail" && r.parent.failedChildAt == 0 {
			r.parent.failedChildAt = a.eventIndex
		}
	}
	return nil
}

// Finish records the worker exit status and returns the first Add refusal or
// the end-of-stream errors. Repeated calls return the original ledger and error.
func (a *Accounting) Finish(workerExit int) (Ledger, error) {
	if a.finished {
		return a.ledger, a.finishErr
	}
	a.finished = true
	for _, r := range a.ledger.Tests {
		r.flushOutput(&a.ledger.rawNotRun)
	}
	a.finishErr = a.refusal
	if a.refusal == nil {
		a.packageLines.flush(a.packageLine, a.packageFragment)
		missing := a.missingResults(workerExit)
		var packageErr error
		if a.packageStatus == "" {
			packageErr = failf("package results 0, want 1")
		} else if a.packageStatus == "pass" && a.ledger.Top.fail+a.ledger.Sub.fail != 0 {
			packageErr = failf("package passed with failed tests")
		} else if a.seedText != "" {
			packageErr = a.checkStatus(workerExit, missing == nil)
		}
		var seedErr error
		if a.seedText != "" && (!a.seedSeen || a.wrongSeed) {
			seedErr = failf("worker did not report %s", a.seedText)
		}
		a.finishErr = errors.Join(packageErr, missing, seedErr)
	}
	a.ledger.ExitStatus = workerExit
	if workerExit == 0 && a.finishErr != nil {
		a.ledger.ExitStatus = 1
	}
	return a.ledger, a.finishErr
}

// Account is the whole-stream wrapper around NewAccounting, Add and Finish.
func Account(packageName string, listed []string, events []Event, workerExit int, seed int64) (Ledger, error) {
	a := NewAccounting(packageName, listed, seed)
	for _, event := range events {
		if err := a.Add(event); err != nil {
			break
		}
	}
	return a.Finish(workerExit)
}

func (a *Accounting) missingResults(workerExit int) error {
	var missing []error
	for _, name := range a.ledger.subtests {
		r := a.ledger.Tests[name]
		if r.status == "" {
			missing = append(missing, failf("subtest without result: %s (%s; worker exited %d)",
				subtestLabel(name, r.observedAt), missingCause(r), workerExit))
		}
	}
	for _, name := range a.ledger.listed {
		r := a.ledger.Tests[name]
		if r.status == "" {
			missing = append(missing, failf("missing result: %s (%s; worker exited %d)", safeName(name), missingCause(r), workerExit))
		}
	}
	return errors.Join(missing...)
}

func missingCause(r *result) string {
	if r.startedAt != 0 {
		return "started, no result"
	}
	return "not started"
}

func (a *Accounting) checkStatus(workerExit int, complete bool) error {
	failed := a.ledger.Top.fail+a.ledger.Sub.fail > 0
	switch {
	case workerExit == 0 && failed:
		return failf("worker exited 0 with failed tests")
	case a.outsideRace && workerExit != 0:
		return failf("worker detected race outside test execution")
	case workerExit == 0 && a.packageStatus != "pass":
		return failf("worker exited 0 without package pass")
	case workerExit != 0 && !failed && complete:
		return failf("worker exited %d after every test passed", workerExit)
	case workerExit != 0 && a.packageStatus != "fail":
		return failf("worker exited %d without package failure", workerExit)
	}
	return nil
}

var publicSkipCode = regexp.MustCompile(`^NOT RUN [\p{L}\p{Nd}_-]+$`)

func publicSkipText(message []byte, size uint64, present bool) string {
	switch {
	case !present:
		return "(no reason)"
	case size == uint64(len(message)) && publicSkipCode.Match(message) && !hexValue.Match(message):
		return string(message)
	default:
		return fmt.Sprintf("(text withheld, %d bytes)", size)
	}
}

// FormatLedger renders counts for one worker using the supplied wall time and coverage totals.
func FormatLedger(ledger Ledger, seed int64, wall time.Duration, blocks int, statements, covered uint64) string {
	var out strings.Builder
	fmt.Fprintf(&out, "store-runner: listed=%d pass=%d skip=%d fail=%d subtests=%d subtest-pass=%d subtest-skip=%d subtest-fail=%d blocks=%d statements=%d covered-statements=%d seed=%d worker-wall=%s\n",
		len(ledger.listed), ledger.Top.pass, ledger.Top.skip, ledger.Top.fail,
		len(ledger.subtests), ledger.Sub.pass, ledger.Sub.skip, ledger.Sub.fail,
		blocks, statements, covered, seed, wall)
	for _, names := range [][]string{ledger.listed, ledger.subtests} {
		for _, name := range names {
			r := ledger.Tests[name]
			if r.status == "skip" {
				label := testLabel(name)
				if r.parent != nil {
					label = subtestLabel(name, r.startedAt)
				}
				fmt.Fprintf(&out, "%s: %s\n", label, publicSkipText(r.skip.prefix, r.skip.size, r.skipPresent))
			}
		}
	}
	return out.String()
}

type workerLocation struct {
	phase string
	index int
}

type testObservation struct {
	starts, terminals int
	status            string
}

type observations map[string]testObservation

func (o *observations) add(event Event) {
	if event.Test == "" || strings.Contains(event.Test, "/") || buildEvent(event.Action) {
		return
	}
	if *o == nil {
		*o = make(observations)
	}
	result := (*o)[event.Test]
	if result.status == "" {
		result.status = "-"
	}
	switch {
	case event.Action == "run":
		result.starts++
	case terminalAction(event.Action):
		result.terminals++
		result.status = event.Action
	}
	(*o)[event.Test] = result
}

type workerObservations struct {
	workerLocation
	tests observations
}

// writeAccounting keeps each source's rows intact even when the join fails.
func writeAccounting(out *strings.Builder, listed []string, plan storePlan, workers []workerObservations, valid bool) error {
	names := make(map[string]bool, len(listed))
	labels := make(map[string]bool, len(listed))
	assigned := make(map[string]workerLocation, len(listed))
	seen := make(map[string]bool, len(listed))
	var failure error
	note := func(reason string) {
		if failure == nil {
			failure = failf("accounting: %s", reason)
		}
	}
	for _, name := range listed {
		label := safeName(name)
		fmt.Fprintf(out, "listed %s\n", label)
		if labels[label] {
			note("duplicate listed name")
		}
		labels[label], names[name] = true, true
	}
	assign := func(location workerLocation, slot testSlot) {
		for _, name := range slot.names() {
			fmt.Fprintf(out, "assigned %s %d %s\n", location.phase, location.index, safeName(name))
			if !names[name] {
				note("unlisted assignment")
			}
			if _, exists := assigned[name]; exists {
				note("duplicate assignment")
			}
			assigned[name] = location
		}
	}
	exclusive := 0
	if first := plan.exclusive(); len(first.names()) != 0 {
		exclusive = 1
		assign(workerLocation{"exclusive", 0}, first)
	}
	for index := range plan.workers() {
		assign(workerLocation{"parallel", index}, plan.slot(index))
	}
	for _, worker := range workers {
		for _, name := range slices.Sorted(maps.Keys(worker.tests)) {
			result := worker.tests[name]
			fmt.Fprintf(out, "observed %s %d %s %d %d %s\n", worker.phase, worker.index, safeName(name), result.starts, result.terminals, result.status)
			location, exists := assigned[name]
			switch {
			case !exists:
				note("unexpected observation")
			case seen[name]:
				note("duplicate observation")
			case location != worker.workerLocation:
				note("wrong worker")
			case result.starts != 1:
				note("start count is not one")
			case result.terminals != 1:
				note("terminal count is not one")
			}
			seen[name] = true
		}
	}
	for _, name := range listed {
		if _, exists := assigned[name]; !exists {
			note("missing assignment")
		} else if !seen[name] {
			note("missing observation")
		}
	}
	if failure == nil && valid && len(listed) != 0 {
		fmt.Fprintf(out, "store-runner-accounting: listed=%d started=%d completed=%d duplicate=0 missing=0 unexpected=0 wrong-worker=0 parallel-workers=%d exclusive-workers=%d\n",
			len(listed), len(seen), len(seen), plan.workers(), exclusive)
	}
	return failure
}
