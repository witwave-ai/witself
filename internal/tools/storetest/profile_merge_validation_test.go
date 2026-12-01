package main

import "testing"

func TestMergeProfilesRejectsOverflowAfterFirstBlock(t *testing.T) {
	const first = "x.go:1.1,2.1 1 0\n"
	const second = "x.go:3.1,4.1 1 "
	for _, mode := range []string{"count", "atomic"} {
		t.Run(mode, func(t *testing.T) {
			prefix := "mode: " + mode + "\n" + first + second
			denominator := testProfile(t, prefix+"0\n")
			maximum := testProfile(t, prefix+"9223372036854775807\n")
			workers := []workerCoverage{{"exclusive", maximum}, {"a", maximum}, {"b", testProfile(t, prefix+"2\n")}}
			got, err := MergeProfiles(denominator, workers)
			const want = "store-runner: FAIL coverage: profile count overflow for worker a at block 2"
			if got != nil || err == nil || err.Error() != want {
				t.Fatalf("later-block overflow returned %q, %v; want nil, %q", got, err, want)
			}
		})
	}
}

func TestMergeProfilesValidatesMiddleWorker(t *testing.T) {
	denominator := testProfile(t, "mode: count\nx.go:1.1,2.1 1 0\n")
	middle := testProfile(t, "mode: count\nx.go:1.1,3.1 1 0\n")
	got, err := MergeProfiles(denominator, []workerCoverage{{"exclusive", denominator}, {"a", middle}, {"b", denominator}})
	const want = "store-runner: FAIL coverage: profile structure differs for worker a"
	if got != nil || err == nil || err.Error() != want {
		t.Fatalf("invalid middle worker returned %q, %v; want nil, %q", got, err, want)
	}
}
