package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

// replaceStoreWeights stands in table for the embedded weight table until the test ends.
func replaceStoreWeights(t *testing.T, table string) {
	t.Helper()
	original := storeWeightsData
	t.Cleanup(func() { storeWeightsData = original })
	storeWeightsData = table
}

func TestStoreWeightTableNamesAreListable(t *testing.T) {
	weights, err := measuredStoreWeights()
	if err != nil {
		t.Fatal(err)
	}
	// The planner's own check of listed names: each name a test, fuzz target or example, and no duplicate.
	if _, err := buildStorePlan(slices.Sorted(maps.Keys(weights)), 1, nil, inventoryEntry{}, weights); err != nil {
		t.Fatalf("embedded weight table names a test that cannot be listed: %v", err)
	}
}

// guardNames lists the pinned test, the eleven exclusive tests and twelve others: 24 names.
func guardNames() (pinned, exclusive, others []string) {
	pinned = []string{pinnedStoreTest.name}
	for _, entry := range exclusiveStoreTests {
		exclusive = append(exclusive, entry.name)
	}
	for i := 1; i <= 12; i++ {
		others = append(others, fmt.Sprintf("TestGuard%02d", i))
	}
	return pinned, exclusive, others
}

func TestStorePlanRefusesDecayedWeightTable(t *testing.T) {
	pinned, exclusive, others := guardNames()
	names := slices.Concat(pinned, exclusive, others)
	const refusal = "store-runner: FAIL invalid worker plan: 13 listed names without a measured weight outnumber 11 with one; regenerate internal/tools/storetest/store-weights.tsv"
	// Lines of the table whose test is no longer listed: they are ignored, so they neither count
	// as measured weights nor switch the guard off.
	stale := []string{"TestGuardStale01", "TestGuardStale02", "TestGuardStale03", "TestGuardStale04", "TestGuardStale05"}
	// The pinned and the exclusive tests count like any other listed name, weighted or not.
	for _, tc := range []struct {
		name     string
		weighted []string
		want     string
	}{
		{"one below half", slices.Concat(pinned, exclusive, others[:1]), ""},
		{"exactly half", others, ""},
		{"one above half", others[:11], refusal},
		{"exactly half with stale lines", slices.Concat(others, stale), ""},
		{"one above half with stale lines", slices.Concat(others[:11], stale), refusal},
		{"one above half with one stale line", slices.Concat(others[:11], stale[:1]), refusal},
	} {
		for workers := 2; workers <= 4; workers++ {
			t.Run(fmt.Sprintf("%s/%d", tc.name, workers), func(t *testing.T) {
				replaceStoreWeights(t, weightTable(tc.weighted))
				p, err := plan(names, workers)
				if tc.want == "" {
					if err != nil || p.workers() != workers {
						t.Fatalf("%d table lines for %d names: plan has %d slots and error %v, want %d slots", len(tc.weighted), len(names), p.workers(), err, workers)
					}
					return
				}
				if err == nil || err.Error() != tc.want || p.workers() != 0 {
					t.Fatalf("%d table lines for %d names: plan has %d slots and error %v, want no slots and %q", len(tc.weighted), len(names), p.workers(), err, tc.want)
				}
			})
		}
	}
}

func TestStorePlanWithOneWorkerIgnoresWeightTable(t *testing.T) {
	pinned, exclusive, others := guardNames()
	names := slices.Concat(others, pinned, exclusive)
	for _, tc := range []struct{ name, table string }{
		{"empty", ""},
		{"malformed", "TestMalformed\tnonnumeric\n"},
		{"decayed", weightTable(others[:1])},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replaceStoreWeights(t, tc.table)
			p, err := plan(names, 1)
			if err != nil || p.workers() != 1 || !slices.Equal(p.slot(0).names(), names) || p.exclusive().expression() != "" {
				t.Fatalf("one worker with a %s table: plan has %d slots and error %v, want every name in one slot", tc.name, p.workers(), err)
			}
		})
	}
}

// weightTable weighs each of names at the planner's default weight, one line per name.
func weightTable(names []string) string {
	var table strings.Builder
	for _, name := range names {
		fmt.Fprintf(&table, "%s\t%d\n", name, defaultStoreWeight)
	}
	return table.String()
}
