package main

import (
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func requireStorePlan(t *testing.T, names []string, workers int, exclusive []inventoryEntry, pinned inventoryEntry, weights map[string]int) storePlan {
	t.Helper()
	plan, err := buildStorePlan(names, workers, exclusive, pinned, weights)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func checkStoreNames(t *testing.T, label string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s = %v, want %v", label, got, want)
	}
}

func TestStorePlanPacking(t *testing.T) {
	names := []string{"TestShort", "TestEqualB", "TestExtraB", "TestMatrix", "TestEqualA", "TestExclusive", "ExampleLong", "TestExtraA", "FuzzExclusive"}
	exclusive := []inventoryEntry{{name: "TestExclusive"}, {name: "FuzzExclusive"}}
	pinned := inventoryEntry{name: "TestMatrix"}
	weights := map[string]int{
		"TestMatrix": 600, "ExampleLong": 800, "TestEqualA": 400, "TestEqualB": 400,
		"TestExtraA": 200, "TestExtraB": 200, "TestShort": 100,
	}
	plan := requireStorePlan(t, names, 2, exclusive, pinned, weights)
	checkStoreNames(t, "exclusive phase", plan.exclusive().names(), "FuzzExclusive", "TestExclusive")
	want := [][]string{{"TestMatrix", "TestEqualA", "TestExtraA", "TestExtraB"}, {"ExampleLong", "TestEqualB", "TestShort"}}
	for i, names := range want {
		checkStoreNames(t, fmt.Sprintf("slot %d", i), plan.slot(i).names(), names...)
	}
	if slot, exclusive := plan.slot(1).expression(), plan.exclusive().expression(); slot != `^(ExampleLong|TestEqualB|TestShort)$` || exclusive != `^(FuzzExclusive|TestExclusive)$` {
		t.Errorf("slot 1 expression = %q, exclusive expression = %q", slot, exclusive)
	}

	unsortedExclusive := slices.Clone(exclusive)
	slices.Reverse(unsortedExclusive)
	for i := range names {
		rotated := append(slices.Clone(names[i:]), names[:i]...)
		if got := requireStorePlan(t, rotated, 2, unsortedExclusive, pinned, weights); !reflect.DeepEqual(plan, got) {
			t.Fatalf("rotating the listed names by %d and reversing exclusives changed the plan", i)
		}
	}
}

func TestStorePlanWeights(t *testing.T) {
	names := []string{"TestD", "TestC", "TestB", "TestA"}
	weights := map[string]int{"TestA": 900, "TestC": 200, "TestAbsentZ": 9999, "TestAbsentA": -1}
	plan := requireStorePlan(t, names, 2, nil, inventoryEntry{}, weights)
	checkStoreNames(t, "missing weights", plan.missingWeights(), "TestB", "TestD")
	checkStoreNames(t, "ignored weights", plan.ignoredWeights(), "TestAbsentA", "TestAbsentZ")
	checkStoreNames(t, "slot 0 with default weights", plan.slot(0).names(), "TestB", "TestA")
	checkStoreNames(t, "slot 1 with default weights", plan.slot(1).names(), "TestD", "TestC")
}

func TestStorePlanMedianWeight(t *testing.T) {
	for _, label := range []string{"exclusive", "stale"} {
		t.Run(label, func(t *testing.T) {
			names := []string{"TestAMid", "TestMMissing", "TestZHigh"}
			weights := map[string]int{"TestAMid": 2000, "TestZHigh": 4000}
			var exclusive []inventoryEntry
			if label == "exclusive" {
				names = append(names, "TestSolo")
				exclusive = []inventoryEntry{{name: "TestSolo"}}
				weights["TestSolo"] = 50
			} else {
				weights["TestStale"] = 10000
			}
			plan := requireStorePlan(t, names, 2, exclusive, inventoryEntry{}, weights)
			checkStoreNames(t, "slot 1 using the nonexclusive median", plan.slot(1).names(), "TestMMissing", "TestAMid")
		})
	}
}

func TestStorePlanFallbackWeight(t *testing.T) {
	const captureMixMatrixWeight = 12000
	for _, tc := range []struct {
		name  string
		known []int
		want  int
	}{
		{name: "odd", known: []int{2000, captureMixMatrixWeight, 6000}, want: 6000},
		{name: "even", known: []int{2000, captureMixMatrixWeight, 4000, 6000}, want: 5000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := fallbackStoreWeight(tc.known); got != tc.want {
				t.Errorf("fallback weight = %d ms, want %d ms", got, tc.want)
			}
		})
	}

	t.Run("pinned", func(t *testing.T) {
		names := []string{"TestCaptureMixMatrix", "TestALight", "TestMMissing", "TestZMeasured"}
		weights := map[string]int{
			"TestCaptureMixMatrix": captureMixMatrixWeight,
			"TestALight":           2000,
			"TestZMeasured":        6000,
		}
		pin := inventoryEntry{name: "TestCaptureMixMatrix"}
		plan := requireStorePlan(t, names, 2, nil, pin, weights)
		checkStoreNames(t, "slot 1 using the median that includes the pin's weight",
			plan.slot(1).names(), "TestMMissing", "TestZMeasured")
	})
}

func TestStorePlanUnmeasuredPinUsesMedianWeight(t *testing.T) {
	names := []string{"TestPin", "TestA", "TestB", "TestC"}
	weights := map[string]int{"TestA": 2000, "TestB": 1500, "TestC": 1000}
	planned := requireStorePlan(t, names, 2, nil, inventoryEntry{name: "TestPin"}, weights)
	checkStoreNames(t, "slot 0 with an unmeasured pin", planned.slot(0).names(), "TestPin", "TestB")
}

func TestStorePlanFallbackWeightMinimumIsOneSecond(t *testing.T) {
	if got := fallbackStoreWeight([]int{1500, 0}); got != 1000 {
		t.Errorf("fallback for weights 1500 and 0 = %d ms, want 1000 ms", got)
	}
}

func TestStorePlanEvenMedianAvoidsOverflow(t *testing.T) {
	names := []string{"TestA", "TestB", "TestC"}
	weights := map[string]int{"TestB": math.MaxInt - 1, "TestC": math.MaxInt - 1}
	planned := requireStorePlan(t, names, 2, nil, inventoryEntry{}, weights)
	checkStoreNames(t, "slot 0 with large median inputs", planned.slot(0).names(), "TestA", "TestC")
}

func TestStorePlanWeightListsAreImmutable(t *testing.T) {
	names := []string{"TestMeasured", "TestMissing"}
	weights := map[string]int{"TestMeasured": 1000, "TestUnlisted": 2000}
	plan := requireStorePlan(t, names, 2, nil, inventoryEntry{}, weights)
	missing, ignored := plan.missingWeights(), plan.ignoredWeights()
	checkStoreNames(t, "missing weights", missing, "TestMissing")
	checkStoreNames(t, "ignored weights", ignored, "TestUnlisted")
	if t.Failed() {
		return
	}
	missing[0] = "TestChangedMissing"
	ignored[0] = "TestChangedIgnored"
	checkStoreNames(t, "missing weights after editing the returned slice", plan.missingWeights(), "TestMissing")
	checkStoreNames(t, "ignored weights after editing the returned slice", plan.ignoredWeights(), "TestUnlisted")
}

func TestStorePlanRejectsSlotWeightOverflow(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("slot weight overflow fixture requires 64-bit int weights")
	}
	names := []string{"TestA", "TestB", "TestC", "TestD", "TestE", "TestF"}
	weights := make(map[string]int, len(names))
	for _, name := range names {
		weights[name] = math.MaxInt
	}
	_, err := buildStorePlan(names, 2, nil, inventoryEntry{}, weights)
	wantError(t, err, "store-runner: FAIL invalid worker plan: slot 0 weight overflow")
}

func TestStorePlanMeasuredWeightFloor(t *testing.T) {
	for _, tc := range []struct {
		a, b int
		want string
	}{{9, 0, "TestA"}, {0, 10, "TestA"}, {0, 11, "TestB"}} {
		plan := requireStorePlan(t, []string{"TestB", "TestA"}, 2, nil, inventoryEntry{}, map[string]int{"TestA": tc.a, "TestB": tc.b})
		if got := plan.slot(0).names(); !slices.Equal(got, []string{tc.want}) || len(plan.missingWeights()) != 0 {
			t.Errorf("slot 0 with %d and %d ms = %v, want %s, missing weights = %v", tc.a, tc.b, got, tc.want, plan.missingWeights())
		}
	}
}

func TestStorePlanInvalid(t *testing.T) {
	for _, tc := range []struct {
		label   string
		names   []string
		workers int
		exclude []inventoryEntry
		pin     inventoryEntry
		weights map[string]int
		want    string
	}{
		{label: "zero workers", workers: 0, want: "invalid worker count"},
		{label: "too many workers", workers: 5, want: "invalid worker count"},
		{label: "empty list", workers: 1, want: "invalid worker plan: no listed names"},
		{label: "invalid listed name", names: []string{"Test+Bad"}, workers: 1, want: "invalid worker plan: invalid listed name"},
		{label: "benchmark listed name", names: []string{"BenchmarkA"}, workers: 1, want: "invalid worker plan: invalid listed name"},
		{label: "duplicate listed name", names: []string{"TestA", "TestA"}, workers: 1, want: "invalid worker plan: duplicate listed name TestA"},
		{label: "missing exclusive", names: []string{"TestA"}, workers: 2, exclude: []inventoryEntry{{name: "TestX"}}, want: "invalid worker plan: exclusive name TestX is not listed"},
		{label: "duplicate exclusive", names: []string{"TestA"}, workers: 2, exclude: []inventoryEntry{{name: "TestA"}, {name: "TestA"}}, want: "invalid worker plan: duplicate exclusive name TestA"},
		{label: "missing pin", names: []string{"TestA"}, workers: 2, pin: inventoryEntry{name: "TestX"}, want: "invalid worker plan: pinned name TestX is not listed"},
		{label: "exclusive pin", names: []string{"TestA"}, workers: 2, exclude: []inventoryEntry{{name: "TestA"}}, pin: inventoryEntry{name: "TestA"}, want: "invalid worker plan: pinned name TestA is exclusive"},
		{label: "empty slot", names: []string{"TestA"}, workers: 2, want: "invalid worker plan: empty slot 1"},
		{label: "negative listed weight", names: []string{"TestA"}, workers: 1, weights: map[string]int{"TestA": -1}, want: "invalid worker plan: invalid weight for TestA"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			_, err := buildStorePlan(tc.names, tc.workers, tc.exclude, tc.pin, tc.weights)
			wantError(t, err, "store-runner: FAIL "+tc.want)
		})
	}
}

func TestStorePlanRejectsNegativeWorkerCount(t *testing.T) {
	const want = "store-runner: FAIL invalid worker count"
	defer func() {
		if failure := recover(); failure != nil {
			t.Errorf("plan with -1 workers panicked: %v, want error %q", failure, want)
		}
	}()
	_, err := plan([]string{"TestA"}, -1)
	wantError(t, err, want)
}

func TestStorePlanSingleWorker(t *testing.T) {
	names := []string{"TestZ", "TestA", "TestMatrix", "TestB"}
	plan := requireStorePlan(t, names, 1, []inventoryEntry{{name: "TestA"}}, inventoryEntry{name: "TestMatrix"}, nil)
	if plan.workers() != 1 || len(plan.exclusive().names()) != 0 {
		t.Fatal("one worker must have one slot and no exclusive phase")
	}
	checkStoreNames(t, "one-worker order", plan.slot(0).names(), "TestZ", "TestA", "TestMatrix", "TestB")
	if got := plan.slot(0).expression(); got != "" {
		t.Errorf("one-worker expression = %q, want no selection", got)
	}
	names[0] = "TestChangedInput"
	plan.slot(0).names()[1] = "TestChangedOutput"
	if got := plan.slot(0).names(); got[0] != "TestZ" || got[1] != "TestA" {
		t.Errorf("changing an input or returned list changed the plan: %v", got)
	}
}

func TestStorePlanSelectionBounds(t *testing.T) {
	const limit = 64 << 10
	// A one-name anchored expression needs four bytes on top of the name.
	name := "Test" + strings.Repeat("A", limit-8)
	plan := requireStorePlan(t, []string{name, "TestSmall"}, 2, nil, inventoryEntry{}, nil)
	if got := len(plan.slot(0).expression()); got != limit || plan.exclusive().expression() != "" {
		t.Errorf("selection length = %d, want %d; empty exclusive selection = %q, want none", got, limit, plan.exclusive().expression())
	}
	names := []string{name + "A", "TestSmall"}
	_, err := buildStorePlan(names, 2, nil, inventoryEntry{}, nil)
	const want = "store-runner: FAIL worker: selection exceeds size limit"
	if err == nil || err.Error() != want {
		t.Fatalf("oversized selection error = %v, want %q", err, want)
	}
	_, err = buildStorePlan(append(slices.Clone(names), "TestTiny"), 2, []inventoryEntry{{name: names[0]}}, inventoryEntry{}, nil)
	if err == nil || err.Error() != want {
		t.Fatalf("oversized exclusive selection error = %v, want %q", err, want)
	}
	requireStorePlan(t, names, 1, nil, inventoryEntry{}, nil)
}

func TestStorePlanRealPartition(t *testing.T) {
	names := storeTestNames(t)
	for workers := 1; workers <= 4; workers++ {
		t.Run(fmt.Sprint(workers), func(t *testing.T) {
			partition, err := plan(names, workers)
			if err != nil {
				t.Fatal(err)
			}
			if got := partition.workers(); got != workers {
				t.Fatalf("worker count = %d, want %d", got, workers)
			}
			assigned := partition.exclusive().names()
			if workers > 1 && (len(assigned) != len(exclusiveStoreTests) || !slices.Contains(partition.slot(0).names(), pinnedStoreTest.name)) {
				t.Fatal("real exclusive inventory or slot 0 pin did not apply")
			}
			longest := len(partition.exclusive().expression())
			for i := 0; i < workers; i++ {
				slot := partition.slot(i)
				assigned = append(assigned, slot.names()...)
				longest = max(longest, len(slot.expression()))
			}
			if !slices.Equal(slices.Sorted(slices.Values(assigned)), slices.Sorted(slices.Values(names))) {
				t.Fatalf("plan is not a partition of the %d listed names (%d assigned)", len(names), len(assigned))
			}
			t.Logf("listed=%d longest-expression=%d bytes missing-weights=%d ignored-weights=%d", len(names), longest, len(partition.missingWeights()), len(partition.ignoredWeights()))
		})
	}
}
