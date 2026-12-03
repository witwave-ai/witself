package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestStorePlanUsesEmbeddedWeights(t *testing.T) {
	t.Run("measured inventory", func(t *testing.T) {
		names := storeTestNames(t)
		p, err := plan(names, 2)
		if err != nil {
			t.Fatal(err)
		}
		weights, err := measuredStoreWeights()
		if err != nil {
			t.Fatal(err)
		}
		// The embedded table is the one the plan used. No exact count is pinned: a renamed or
		// removed store test leaves a stale line that the next regeneration drops.
		weighted := len(names) - len(p.missingWeights())
		if weighted == 0 || weighted != len(weights)-len(p.ignoredWeights()) {
			t.Errorf("listed names with measured weights = %d, table lines = %d, of them not listed = %d",
				weighted, len(weights), len(p.ignoredWeights()))
		}
		// A table that lost lines, or that has not been regenerated for a long time, still plans
		// (plan refuses only when the unweighted names outnumber the weighted ones), but unevenly.
		if weighted*5 < len(names)*4 {
			t.Errorf("%d of %d store tests have a measured weight, fewer than four fifths: regenerate %s as its header says",
				weighted, len(names), storeWeightsFile)
		}
	})

	t.Run("assignment", func(t *testing.T) {
		const migration = "TestMigration41Postgres"
		const usage = "TestUsagePostgresRoundTrip"
		names := []string{pinnedStoreTest.name, migration, usage}
		for _, entry := range exclusiveStoreTests {
			names = append(names, entry.name)
		}
		weighted, err := plan(names, 2)
		if err != nil {
			t.Fatal(err)
		}
		unweighted := requireStorePlan(t, names, 2, exclusiveStoreTests, pinnedStoreTest, nil)
		// The unmeasured pin takes the median of the two measured peers, so the
		// heavier peer fills slot 1 and the lighter joins the pin. With equal fallback
		// weights, the second peer goes into slot 0 to break the load tie.
		checkStoreNames(t, "with embedded weights, slot 0", weighted.slot(0).names(), pinnedStoreTest.name, migration)
		checkStoreNames(t, "with embedded weights, slot 1", weighted.slot(1).names(), usage)
		checkStoreNames(t, "without embedded weights, slot 0", unweighted.slot(0).names(), pinnedStoreTest.name, usage)
		checkStoreNames(t, "without embedded weights, slot 1", unweighted.slot(1).names(), migration)
	})
}

func TestStorePlanReturnsEmbeddedWeightsError(t *testing.T) {
	names := storeTestNames(t)
	original := storeWeightsData
	t.Cleanup(func() { storeWeightsData = original })
	storeWeightsData = "TestMalformed\tnonnumeric\n"

	const want = "store-runner: FAIL invalid measured weight on line 1"
	for workers := 2; workers <= 4; workers++ {
		planned, err := plan(names, workers)
		if err == nil || err.Error() != want || planned.workers() != 0 {
			t.Errorf("plan with %d workers returned %d slots and error %v, want zero slots and error %q", workers, planned.workers(), err, want)
		}
	}
}

func TestStorePlanCompilesEverySlot(t *testing.T) {
	names := []string{"TestA", "TestAB", "TestB", "FuzzVector", "ExampleOne", "TestC", "TestD", "TestE"}
	for _, workers := range []int{3, 4} {
		t.Run(fmt.Sprintf("workers=%d", workers), func(t *testing.T) {
			p := requireStorePlan(t, names, workers, nil, inventoryEntry{}, nil)
			for i := range workers {
				slot := p.slot(i)
				if slot.expression() == "" {
					t.Errorf("slot %d selection is empty", i)
					continue
				}
				selection, err := regexp.Compile(slot.expression())
				if err != nil {
					t.Errorf("slot %d selection did not compile: %v", i, err)
					continue
				}
				assigned := slot.names()
				for _, name := range names {
					want := slices.Contains(assigned, name)
					if got := selection.MatchString(name); got != want {
						t.Errorf("slot %d selection matches %q = %t, want %t", i, name, got, want)
					}
					if selection.MatchString("prefix"+name) || selection.MatchString(name+"Suffix") {
						t.Errorf("slot %d selection matches a prefix or suffix variant of %q", i, name)
					}
				}
			}
		})
	}
}

func TestStorePlanRejectsOversizeInEverySlot(t *testing.T) {
	const limit = 64 << 10
	const want = "store-runner: FAIL worker: selection exceeds size limit"
	for _, workers := range []int{3, 4} {
		for target := range workers {
			t.Run(fmt.Sprintf("workers=%d/slot=%d", workers, target), func(t *testing.T) {
				names := []string{"TestA", "TestB", "TestC", "TestD"}[:workers]
				// Equal weights give each slot one name in alphabetical order.
				// Extending any name preserves that order and its assigned slot.
				name := names[target]
				names[target] = name + strings.Repeat("X", limit-len("^()$")-len(name))
				accepted := requireStorePlan(t, names, workers, nil, inventoryEntry{}, nil)
				if got := accepted.slot(target).names(); len(got) != 1 || got[0] != names[target] {
					t.Fatalf("name at the byte limit did not land in slot %d", target)
				}

				names[target] += "X"
				_, err := buildStorePlan(names, workers, nil, inventoryEntry{}, nil)
				if err == nil || err.Error() != want {
					t.Errorf("oversized selection in slot %d: got %v, want %q", target, err, want)
				}
			})
		}
	}
}
