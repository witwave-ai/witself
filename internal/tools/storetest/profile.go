package main

import (
	"bytes"
	"fmt"
	"math"
	"math/big"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type CoverageBlock struct {
	Span              string
	Statements, Count uint64
}

// Profile retains the file order and the original bytes.
type Profile struct {
	Mode   string
	Blocks []CoverageBlock
	raw    []byte
}

const coverageLocation = `([0-9]{1,10})\.([0-9]{1,10}),([0-9]{1,10})\.([0-9]{1,10})`
const coverageModulePrefix = "github.com/witwave-ai/witself/"

var (
	coverageRow          = regexp.MustCompile(`^(.+):` + coverageLocation + ` ([0-9]+) ([0-9]+)$`)
	coveragePositionText = regexp.MustCompile(`^` + coverageLocation + `$`)
	coveragePercent      = regexp.MustCompile(`^(?:[0-9]{1,2}\.[0-9]|100\.0)$`)
	unsafeCoverageFile   = regexp.MustCompile(`[^A-Za-z0-9._/-]|[a-fA-F0-9]{64}`)
)

func coverageMode(mode string) bool {
	return mode == "set" || mode == "count" || mode == "atomic"
}

// ParseProfile decodes one Go coverage profile in its original order.
func ParseProfile(data []byte) (Profile, error) {
	if len(data) == 0 {
		return Profile{}, failf("coverage: missing mode line")
	}
	header, rows, _ := bytes.Cut(data, []byte{'\n'})
	mode, ok := strings.CutPrefix(strings.TrimSuffix(string(header), "\r"), "mode: ")
	if !ok || !coverageMode(mode) {
		return Profile{}, failf("coverage: invalid mode line")
	}
	profile := Profile{Mode: mode, raw: bytes.Clone(data)}
	var total uint64
	for len(rows) != 0 {
		line, rest, _ := bytes.Cut(rows, []byte{'\n'})
		rows = rest
		parts := coverageRow.FindStringSubmatch(strings.TrimSuffix(string(line), "\r"))
		if parts == nil {
			return Profile{}, failf("coverage: invalid block line")
		}
		span := parts[1] + ":" + normalizePosition(parts[2]) + "." + normalizePosition(parts[3]) + "," + normalizePosition(parts[4]) + "." + normalizePosition(parts[5])
		statements, stmtErr := strconv.ParseUint(parts[6], 10, 63)
		count, countErr := strconv.ParseUint(parts[7], 10, 63)
		if stmtErr != nil || countErr != nil {
			return Profile{}, failf("coverage: invalid block number")
		}
		if math.MaxUint64-total < statements {
			return Profile{}, failf("coverage: statement total overflow")
		}
		total += statements
		profile.Blocks = append(profile.Blocks, CoverageBlock{span, statements, count})
	}
	return profile, nil
}

func normalizePosition(digits string) string {
	if trimmed := strings.TrimLeft(digits, "0"); trimmed != "" {
		return trimmed
	}
	return "0"
}

// Totals returns statement weights for all blocks and for blocks hit at least once.
func (p Profile) Totals() (statements, covered uint64) {
	for _, block := range p.Blocks {
		statements += block.Statements
		if block.Count != 0 {
			covered += block.Statements
		}
	}
	return statements, covered
}

// Percentage formats the block-weighted ratio as a numeric percentage.
func (p Profile) Percentage() string {
	return coveragePercentage(p.Totals())
}

func coveragePercentage(statements, covered uint64) string {
	return fmt.Sprintf("%.1f", 100.0*float64(covered)/float64(max(statements, 1)))
}

// CheckCoverage checks the worker's profile against the denominator and its reported percentage.
// The reported percentage has no percent sign, or is [no statements] for an empty denominator.
func CheckCoverage(worker, denominator Profile, mode, workerPercentage string) error {
	if err := checkCoverageStructure(worker, denominator, mode); err != nil {
		return err
	}
	statements, covered := worker.Totals()
	if statements == 0 && workerPercentage == "[no statements]" {
		return nil
	}
	if statements == 0 || !coveragePercent.MatchString(workerPercentage) {
		return failf("coverage: invalid worker percentage")
	}
	computed := coveragePercentage(statements, covered)
	if computed != workerPercentage {
		return failf("coverage: computed %s%% differs from worker %s%%", computed, workerPercentage)
	}
	return nil
}

func checkCoverageStructure(worker, denominator Profile, mode string) error {
	if !coverageMode(mode) || !coverageMode(worker.Mode) {
		return failf("coverage: invalid mode line")
	}
	if worker.Mode != mode {
		return failf("coverage: mode %s, want %s", worker.Mode, mode)
	}
	return matchingCoverage(worker, denominator)
}

func matchingCoverage(worker, denominator Profile) error {
	missing, extra, order, weight := coverageStructure(summarizeCoverage(worker), summarizeCoverage(denominator))
	switch {
	case missing != "":
		return failf("coverage: block missing from worker profile: %s", safeSpan(missing))
	case extra != "":
		return failf("coverage: block not in test binary: %s", safeSpan(extra))
	case order:
		return failf("coverage: block order differs from test binary")
	case weight != "":
		return failf("coverage: statement weight differs from test binary: %s", safeSpan(weight))
	}
	return nil
}

type spanCoverage struct {
	weights []uint64
	count   big.Int
}

type coverageSummary struct {
	order []string
	spans map[string]*spanCoverage
}

// A source mapping can give multiple rows the same span. Keep their weights as a
// multiset and sum their counts without imposing a profile row's limit on the sum.
func summarizeCoverage(profile Profile) coverageSummary {
	summary := coverageSummary{spans: make(map[string]*spanCoverage, len(profile.Blocks))}
	var count big.Int
	for _, block := range profile.Blocks {
		span := summary.spans[block.Span]
		if span == nil {
			span = &spanCoverage{}
			summary.spans[block.Span] = span
			summary.order = append(summary.order, block.Span)
		}
		span.weights = append(span.weights, block.Statements)
		span.count.Add(&span.count, count.SetUint64(block.Count))
	}
	for _, span := range summary.spans {
		slices.Sort(span.weights)
	}
	return summary
}

func coverageStructure(a, b coverageSummary) (missing, extra string, order bool, weight string) {
	for _, name := range a.order {
		left, right := a.spans[name], b.spans[name]
		switch {
		case extra == "" && (right == nil || len(left.weights) > len(right.weights)):
			extra = name
		case weight == "" && right != nil && !slices.Equal(left.weights, right.weights):
			weight = name
		}
	}
	for _, name := range b.order {
		left, right := a.spans[name], b.spans[name]
		if left == nil || len(left.weights) < len(right.weights) {
			missing = name
			break
		}
	}
	return missing, extra, !slices.Equal(a.order, b.order), weight
}

type workerCoverage struct {
	id      string
	profile Profile
}

// MergeProfiles matches blocks positionally, including repeated spans, and
// returns a sole worker's original bytes after validation.
func MergeProfiles(denominator Profile, workers []workerCoverage) ([]byte, error) {
	if len(workers) == 0 {
		return nil, failf("coverage: no worker profiles")
	}
	counts := make([]uint64, len(denominator.Blocks))
	for _, worker := range workers {
		profile := worker.profile
		if len(profile.raw) == 0 {
			return nil, failf("coverage: missing profile for worker %s", worker.id)
		}
		if profile.Mode != denominator.Mode {
			return nil, failf("coverage: profile mode differs for worker %s", worker.id)
		}
		if !slices.EqualFunc(profile.Blocks, denominator.Blocks, func(a, b CoverageBlock) bool {
			return a.Span == b.Span && a.Statements == b.Statements
		}) {
			return nil, failf("coverage: profile structure differs for worker %s", worker.id)
		}
		if len(workers) == 1 {
			return bytes.Clone(profile.raw), nil
		}
		for i, block := range profile.Blocks {
			if denominator.Mode == "set" {
				if block.Count != 0 {
					counts[i] = 1
				}
				continue
			}
			if block.Count > math.MaxInt64-counts[i] {
				return nil, failf("coverage: profile count overflow for worker %s at block %d", worker.id, i+1)
			}
			counts[i] += block.Count
		}
	}
	var merged bytes.Buffer
	fmt.Fprintf(&merged, "mode: %s\n", denominator.Mode)
	for i, block := range denominator.Blocks {
		fmt.Fprintf(&merged, "%s %d %d\n", block.Span, block.Statements, counts[i])
	}
	return merged.Bytes(), nil
}

func safeSpan(span string) string {
	sep := strings.LastIndexByte(span, ':')
	if sep < 0 || !coveragePositionText.MatchString(span[sep+1:]) {
		return "<external>"
	}
	file := span[:sep]
	if strings.HasPrefix(file, coverageModulePrefix) && path.Clean(file) == file && !unsafeCoverageFile.MatchString(file) {
		return span
	}
	return "<external>" + span[sep:]
}
