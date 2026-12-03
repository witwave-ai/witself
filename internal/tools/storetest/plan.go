package main

import (
	"cmp"
	"math"
	"slices"
	"strings"
)

const (
	maxTestRunBytes = 64 << 10
	minStoreWeight  = 10 // Measured durations are rounded to centiseconds.
)

type testSlot struct {
	assigned []string
	pattern  string
}

func (s testSlot) names() []string    { return slices.Clone(s.assigned) }
func (s testSlot) expression() string { return s.pattern }

type storePlan struct {
	first            testSlot
	slots            []testSlot
	missing, ignored []string
}

func (p storePlan) exclusive() testSlot      { return p.first }
func (p storePlan) slot(i int) testSlot      { return p.slots[i] }
func (p storePlan) workers() int             { return len(p.slots) }
func (p storePlan) missingWeights() []string { return slices.Clone(p.missing) }
func (p storePlan) ignoredWeights() []string { return slices.Clone(p.ignored) }

func plan(names []string, workers int) (storePlan, error) {
	if workers < 2 || workers > 4 {
		return buildStorePlan(names, workers, nil, inventoryEntry{}, nil)
	}
	weights, err := measuredStoreWeights()
	if err != nil {
		return storePlan{}, err
	}
	p, err := buildStorePlan(names, workers, exclusiveStoreTests, pinnedStoreTest, weights)
	if err != nil {
		return storePlan{}, err
	}
	// A table that has decayed balances fallback numbers, not durations: refuse it before any test runs.
	if missing, weighted := len(p.missing), len(names)-len(p.missing); missing > weighted {
		return storePlan{}, failf("invalid worker plan: %d listed names without a measured weight outnumber %d with one; regenerate %s",
			missing, weighted, storeWeightsFile)
	}
	return p, nil
}

func buildStorePlan(names []string, workers int, exclusive []inventoryEntry, pinned inventoryEntry, weights map[string]int) (storePlan, error) {
	if workers < 1 || workers > 4 {
		return storePlan{}, failf("invalid worker count")
	}
	if len(names) == 0 {
		return storePlan{}, failf("invalid worker plan: no listed names")
	}
	excluded := make(map[string]bool, len(names))
	for _, name := range names {
		if !listName.MatchString(name) || strings.HasPrefix(name, "Benchmark") {
			return storePlan{}, failf("invalid worker plan: invalid listed name")
		}
		if _, found := excluded[name]; found {
			return storePlan{}, failf("invalid worker plan: duplicate listed name %s", safeName(name))
		}
		excluded[name] = false
	}

	p := storePlan{slots: make([]testSlot, workers)}
	for _, entry := range exclusive {
		name := entry.name
		alreadyExcluded, found := excluded[name]
		if !found {
			return storePlan{}, failf("invalid worker plan: exclusive name %s is not listed", safeName(name))
		}
		if alreadyExcluded {
			return storePlan{}, failf("invalid worker plan: duplicate exclusive name %s", safeName(name))
		}
		excluded[name] = true
		p.first.assigned = append(p.first.assigned, name)
	}
	if pinned.name != "" {
		isExcluded, found := excluded[pinned.name]
		if !found {
			return storePlan{}, failf("invalid worker plan: pinned name %s is not listed", safeName(pinned.name))
		}
		if isExcluded {
			return storePlan{}, failf("invalid worker plan: pinned name %s is exclusive", safeName(pinned.name))
		}
	}

	known := make([]int, 0, len(weights))
	for name, weight := range weights {
		isExcluded, found := excluded[name]
		switch {
		case !found:
			p.ignored = append(p.ignored, name)
		case weight < 0:
			return storePlan{}, failf("invalid worker plan: invalid weight for %s", safeName(name))
		case !isExcluded:
			known = append(known, weight)
		}
	}
	var remaining []string
	for _, name := range names {
		if _, ok := weights[name]; !ok {
			p.missing = append(p.missing, name)
		}
		if !excluded[name] && name != pinned.name {
			remaining = append(remaining, name)
		}
	}
	slices.Sort(p.missing)
	slices.Sort(p.ignored)

	if workers == 1 {
		p.first = testSlot{}
		p.slots[0].assigned = slices.Clone(names)
		return p, nil
	}
	slices.Sort(p.first.assigned)
	fallback := fallbackStoreWeight(known)
	weightOf := func(name string) int {
		if weight, ok := weights[name]; ok {
			return max(minStoreWeight, weight)
		}
		return fallback
	}
	slices.SortFunc(remaining, func(a, b string) int {
		return cmp.Or(cmp.Compare(weightOf(b), weightOf(a)), cmp.Compare(a, b))
	})

	var load [4]uint64
	if pinned.name != "" {
		p.slots[0].assigned = append(p.slots[0].assigned, pinned.name)
		load[0] = uint64(weightOf(pinned.name))
	}
	for _, name := range remaining {
		lightest := 0
		for i := 1; i < workers; i++ {
			if load[i] < load[lightest] {
				lightest = i
			}
		}
		weight := uint64(weightOf(name))
		if load[lightest] > math.MaxUint64-weight {
			return storePlan{}, failf("invalid worker plan: slot %d weight overflow", lightest)
		}
		p.slots[lightest].assigned = append(p.slots[lightest].assigned, name)
		load[lightest] += weight
	}
	if err := p.first.compile(); err != nil {
		return storePlan{}, err
	}
	for i := range p.slots {
		slot := &p.slots[i]
		if len(slot.assigned) == 0 {
			return storePlan{}, failf("invalid worker plan: empty slot %d", i)
		}
		if err := slot.compile(); err != nil {
			return storePlan{}, err
		}
	}
	return p, nil
}

func fallbackStoreWeight(known []int) int {
	if len(known) == 0 {
		return defaultStoreWeight
	}
	slices.Sort(known)
	lower, upper := known[(len(known)-1)/2], known[len(known)/2]
	return max(defaultStoreWeight, lower+(upper-lower)/2)
}

func (s *testSlot) compile() (err error) {
	if len(s.assigned) != 0 {
		s.pattern, err = boundedRunPattern(s.assigned)
	}
	return err
}

func boundedRunPattern(names []string) (string, error) {
	pattern := RunPattern(names)
	if len(pattern) > maxTestRunBytes {
		return "", failf("worker: selection exceeds size limit")
	}
	return pattern, nil
}
