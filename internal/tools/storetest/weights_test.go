package main

import "testing"

func TestMeasuredStoreWeightsRejectsInvalidRows(t *testing.T) {
	const invalid = "store-runner: FAIL invalid measured weight on line 2"
	for _, tc := range []struct {
		name string
		row  string
		want string
	}{
		{"duplicate", "TestFirst\t20", "store-runner: FAIL duplicate measured weight on line 2"},
		{"negative", "TestSecond\t-1", invalid},
		{"nonnumeric", "TestSecond\tbad", invalid},
		{"missing column", "TestSecond", invalid},
		{"invalid name", "TestBad?\t20", invalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The embedded input is shared by the planner tests. Restore it before the next case.
			original := storeWeightsData
			t.Cleanup(func() { storeWeightsData = original })
			storeWeightsData = "TestFirst\t10\n" + tc.row + "\n"
			weights, err := measuredStoreWeights()
			if err == nil || err.Error() != tc.want || weights != nil {
				t.Fatalf("measuredStoreWeights returned weights %v, error %v; want no weights and %q", weights, err, tc.want)
			}
		})
	}
}
