package main

import (
	"bytes"
	"math"
	"strings"
	"testing"
)

const (
	coverModeLine      = "mode: atomic\n"
	coverFixtureModule = "github.com/witwave-ai/witself/"
	coverFirst         = coverFixtureModule + "pkg/first.go:1.1,2.1"
	coverSecond        = coverFixtureModule + "pkg/second.go:2.1,3.1"
	coverExtra         = coverFixtureModule + "pkg/extra.go:1.1,1.9"
	coverFirstHit      = coverFirst + " 2 3\n"
	coverSecond0       = coverSecond + " 1 0\n"
)

func testProfile(t *testing.T, raw string) Profile {
	t.Helper()
	profile, err := ParseProfile([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return profile
}

func wantCoverageError(t *testing.T, err error, want string) {
	t.Helper()
	want = "store-runner: FAIL " + want
	if err == nil || err.Error() != want {
		t.Fatalf("got %v, want %s", err, want)
	}
}

func TestCheckCoverage(t *testing.T) {
	denominator := testProfile(t, coverModeLine+coverFirst+" 2 0\n"+coverSecond0)
	for _, tc := range []struct {
		name, worker, reported, want string
	}{
		{"missing", coverModeLine + coverFirstHit, "100.0", "coverage: block missing from worker profile: " + coverSecond},
		{"extra", coverModeLine + coverFirstHit + coverSecond0 + coverExtra + " 1 0\n", "66.7", "coverage: block not in test binary: " + coverExtra},
		{"mode", "mode: set\n" + coverFirstHit + coverSecond0, "66.7", "coverage: mode set, want atomic"},
		{"percentage", coverModeLine + coverFirstHit + coverSecond0, "66.6", "coverage: computed 66.7% differs from worker 66.6%"},
		{"invalid_percentage", coverModeLine + coverFirstHit + coverSecond0, "[no statements]", "coverage: invalid worker percentage"},
		{"order", coverModeLine + coverSecond0 + coverFirstHit, "66.7", "coverage: block order differs from test binary"},
		{"weight", coverModeLine + coverFirstHit + coverSecond + " 2 0\n", "50.0", "coverage: statement weight differs from test binary: " + coverSecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker := testProfile(t, tc.worker)
			wantCoverageError(t, CheckCoverage(worker, denominator, "atomic", tc.reported), tc.want)
		})
	}
	worker := testProfile(t, coverModeLine+coverFirstHit+coverSecond0)
	if err := CheckCoverage(worker, denominator, "atomic", "66.7"); err != nil {
		t.Fatal(err)
	}
	if total, covered := worker.Totals(); total != 3 || covered != 2 {
		t.Fatalf("got totals %d and %d, want 3 statements and 2 covered", total, covered)
	}
	zero := testProfile(t, coverModeLine+coverFirst+" 0 0\n")
	if err := CheckCoverage(zero, zero, "atomic", "[no statements]"); err != nil {
		t.Fatal(err)
	}
	if got := zero.Percentage(); got != "0.0" {
		t.Fatalf("got %s, want an empty profile percentage of 0.0", got)
	}
}

func TestCheckCoverageEmptyDenominator(t *testing.T) {
	// Go 1.27.4 reported coverage: [no statements] and wrote only the mode line
	// for a package with a test and no statements to instrument.
	zero := testProfile(t, coverModeLine)
	t.Run("no_statements", func(t *testing.T) {
		if err := CheckCoverage(zero, zero, "atomic", "[no statements]"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("numeric_zero", func(t *testing.T) {
		wantCoverageError(t, CheckCoverage(zero, zero, "atomic", "0.0"), "coverage: invalid worker percentage")
	})
}

func TestParseProfileErrors(t *testing.T) {
	for _, tc := range []struct {
		name, raw, want string
	}{
		{"missing_mode", "", "coverage: missing mode line"},
		{"invalid_mode", "mode: unknown\n", "coverage: invalid mode line"},
		{"invalid_block", coverModeLine + "bad line\n", "coverage: invalid block line"},
		{"count_above_unsigned_limit", coverModeLine + coverFirst + " 1 18446744073709551616\n", "coverage: invalid block number"},
		{"count_above_signed_limit", coverModeLine + coverFirst + " 1 9223372036854775808\n", "coverage: invalid block number"},
		{"weight_above_unsigned_limit", coverModeLine + coverFirst + " 18446744073709551616 1\n", "coverage: invalid block number"},
		{"weight_above_signed_limit", coverModeLine + coverFirst + " 9223372036854775808 1\n", "coverage: invalid block number"},
		{"statement_overflow", coverModeLine + coverFirst + " 9223372036854775807 1\n" + coverSecond + " 9223372036854775807 1\n" + coverExtra + " 2 0\n", "coverage: statement total overflow"},
		{"read_block_after_valid_row", coverModeLine + coverFirstHit + strings.Repeat("a", 64*1024), "coverage: invalid block line"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile, err := ParseProfile([]byte(tc.raw))
			wantCoverageError(t, err, tc.want)
			if profile.Mode != "" || profile.Blocks != nil || profile.raw != nil {
				t.Fatal("failed read returned a partial profile")
			}
		})
	}
}

func TestParseProfileLongRow(t *testing.T) {
	span := strings.Repeat("x", 64*1024) + ".go:2.1,3.1"
	raw := coverModeLine + coverFirstHit + span + " 1 4\r\n" + coverSecond0
	profile := testProfile(t, raw)
	if len(profile.Blocks) != 3 || profile.Blocks[1] != (CoverageBlock{span, 1, 4}) || profile.Blocks[2] != (CoverageBlock{coverSecond, 1, 0}) {
		t.Fatal("lost or misparsed a long profile row or the following row")
	}
	got, err := MergeProfiles(profile, []workerCoverage{{"0", profile}})
	if err != nil || string(got) != raw {
		t.Fatal("one-profile merge lost the original bytes of the long row")
	}
}

func TestParseProfileSignedLimits(t *testing.T) {
	for _, tc := range []struct {
		name, row        string
		statements, hits uint64
	}{
		{"weight_at_limit", " 9223372036854775807 1\n", math.MaxInt64, 1},
		{"count_at_limit", " 1 9223372036854775807\n", 1, math.MaxInt64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile := testProfile(t, coverModeLine+coverFirst+tc.row)
			if len(profile.Blocks) != 1 || profile.Blocks[0] != (CoverageBlock{coverFirst, tc.statements, tc.hits}) {
				t.Fatal("lost a block value at the signed limit")
			}
		})
	}
}

func TestRecordedDuplicateCoverage(t *testing.T) {
	// Go 1.27.4, direct test binary built with go test -c -covermode=atomic.
	// Both files use //line common.go:5:1 before equal-width Red and Blu functions.
	// TestColors calls both. The denominator used -test.run=^$ in its own coverage directory.
	const workerText = "mode: atomic\n" +
		"example.org/coverage/common.go:3.18,3.28 1 1\n" +
		"example.org/coverage/common.go:3.18,3.28 1 1\n"
	const denominatorText = "mode: atomic\n" +
		"example.org/coverage/common.go:3.18,3.28 1 0\n" +
		"example.org/coverage/common.go:3.18,3.28 1 0\n"
	worker, denominator := testProfile(t, workerText), testProfile(t, denominatorText)
	if len(worker.Blocks) != 2 || len(denominator.Blocks) != 2 || worker.Blocks[0] != worker.Blocks[1] {
		t.Fatal("recorded duplicate coverage rows were lost")
	}
	if err := CheckCoverage(worker, denominator, "atomic", "100.0"); err != nil {
		t.Fatal(err)
	}
	if got, err := MergeProfiles(denominator, []workerCoverage{{"0", worker}}); err != nil || string(got) != workerText {
		t.Fatal("one-profile merge lost the recorded bytes")
	}
}

func TestDuplicateCoverageStructure(t *testing.T) {
	duplicate := coverFixtureModule + "pkg/first.go:01.01,02.01"
	denominator := testProfile(t, coverModeLine+coverFirst+" 2 0\n"+coverSecond0+duplicate+" 3 0\n")
	for _, tc := range []struct {
		name, worker, want string
	}{
		{"equal", coverFirstHit + coverSecond0 + duplicate + " 3 1\n", ""},
		{"reordered_weights", duplicate + " 3 1\n" + coverFirstHit + coverSecond0, ""},
		{"missing_copy", coverFirstHit + coverSecond0, "coverage: block missing from worker profile: " + coverFirst},
		{"extra_copy", coverFirstHit + coverSecond0 + duplicate + " 3 1\n" + duplicate + " 3 1\n", "coverage: block not in test binary: " + coverFirst},
		{"moved_copy", coverSecond0 + coverFirstHit + duplicate + " 3 1\n", "coverage: block order differs from test binary"},
		{"second_weight", coverFirstHit + coverSecond0 + duplicate + " 2 1\n", "coverage: statement weight differs from test binary: " + coverFirst},
		{"same_total_different_weights", coverFirst + " 1 3\n" + coverSecond0 + duplicate + " 4 1\n", "coverage: statement weight differs from test binary: " + coverFirst},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker := testProfile(t, coverModeLine+tc.worker)
			err := CheckCoverage(worker, denominator, "atomic", "83.3")
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			wantCoverageError(t, err, tc.want)
		})
	}
}

func TestCoverageOutputPaths(t *testing.T) {
	const positions = ":1.1,2.1"
	for _, tc := range []struct {
		name, file, want string
	}{
		{"module_file", coverFixtureModule + "pkg/first.go", coverFirst},
		{"outside_relative", "outside/opaque.go", "<external>" + positions},
		{"outside_absolute", "/outside/opaque.go", "<external>" + positions},
		{"similar_module", strings.TrimSuffix(coverFixtureModule, "/") + "-other/opaque.go", "<external>" + positions},
		{"parent_path", coverFixtureModule + "../opaque.go", "<external>" + positions},
		{"unsafe_file", coverFixtureModule + "non printable.go", "<external>" + positions},
	} {
		t.Run(tc.name, func(t *testing.T) {
			denominator := testProfile(t, coverModeLine+tc.file+positions+" 1 0\n")
			worker := testProfile(t, coverModeLine)
			wantCoverageError(t, CheckCoverage(worker, denominator, "atomic", "0.0"), "coverage: block missing from worker profile: "+tc.want)
		})
	}
	t.Run("malformed_position", func(t *testing.T) {
		if got := safeSpan(coverFixtureModule + "pkg/first.go:untrusted"); got != "<external>" {
			t.Fatal("malformed span text was disclosed")
		}
	})
}

func TestMergeProfilesIdentity(t *testing.T) {
	raw := []byte("mode: atomic\r\npkg/first.go:01.1,2.1 02 003")
	want := bytes.Clone(raw)
	profile, err := ParseProfile(raw)
	if err != nil {
		t.Fatal(err)
	}
	raw[0] = '!'
	workers := []workerCoverage{{"0", profile}}
	got, err := MergeProfiles(profile, workers)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("one-profile merge lost byte identity")
	}
	got[0] = '!'
	got, err = MergeProfiles(profile, workers)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal("one-profile merge allowed its output to change the stored profile")
	}
}

func TestMergeProfilesErrors(t *testing.T) {
	_, err := MergeProfiles(Profile{}, nil)
	wantCoverageError(t, err, "coverage: no worker profiles")
	denominator := testProfile(t, "mode: atomic\n")
	got, err := MergeProfiles(denominator, []workerCoverage{{"0", denominator}, {"1", denominator}})
	if err != nil || string(got) != "mode: atomic\n" {
		t.Fatalf("empty merged profile = %q, %v; want mode header only", got, err)
	}
}

func TestMergeProfilesPositions(t *testing.T) {
	const first, other, third, last = "p/a.go:1.1,2.1", "p/b.go:3.1,4.1", "p/c.go:5.1,6.1", "p/d.go:7.1,8.1"
	wantCount := [3]string{
		first + " 2 3\n" + other + " 1 0\n" + first + " 3 6\n" + third + " 1 0\n" + last + " 1 0\n",
		first + " 2 11\n" + other + " 1 0\n" + first + " 3 6\n" + third + " 1 5\n" + last + " 1 0\n",
		first + " 2 15\n" + other + " 1 0\n" + first + " 3 7\n" + third + " 1 5\n" + last + " 1 2\n",
	}
	for _, tc := range []struct {
		mode string
		want [3]string
	}{
		{"count", wantCount},
		{"atomic", wantCount},
		{"set", [3]string{
			first + " 2 1\n" + other + " 1 0\n" + first + " 3 1\n" + third + " 1 0\n" + last + " 1 0\n",
			first + " 2 1\n" + other + " 1 0\n" + first + " 3 1\n" + third + " 1 1\n" + last + " 1 0\n",
			first + " 2 1\n" + other + " 1 0\n" + first + " 3 1\n" + third + " 1 1\n" + last + " 1 1\n",
		}},
	} {
		header := "mode: " + tc.mode + "\n"
		denominator := testProfile(t, header+first+" 2 0\n"+other+" 1 1\n"+first+" 3 0\n"+third+" 1 0\n"+last+" 1 0\n")
		workers := []workerCoverage{
			{"exclusive", testProfile(t, header+first+" 2 1\n"+other+" 1 0\n"+first+" 3 0\n"+third+" 1 0\n"+last+" 1 0\n")},
			{"0", testProfile(t, header+first+" 2 2\n"+other+" 1 0\n"+first+" 3 6\n"+third+" 1 0\n"+last+" 1 0\n")},
			{"1", testProfile(t, header+first+" 2 8\n"+other+" 1 0\n"+first+" 3 0\n"+third+" 1 5\n"+last+" 1 0\n")},
			{"2", testProfile(t, header+first+" 2 4\n"+other+" 1 0\n"+first+" 3 1\n"+third+" 1 0\n"+last+" 1 2\n")},
		}
		for i, name := range []string{"two", "three", "four"} {
			t.Run(tc.mode+"/"+name, func(t *testing.T) {
				got, err := MergeProfiles(denominator, workers[:i+2])
				if err != nil || string(got) != header+tc.want[i] {
					t.Fatalf("merged bytes = %q, %v; want %q", got, err, header+tc.want[i])
				}
			})
		}
	}
}

func TestMergeProfilesRejectsWorker(t *testing.T) {
	const first, second, dup = "p/a.go:1.1,2.1 1 1\n", "p/b.go:3.1,4.1 3 2\n", "p/a.go:1.1,2.1 2 3\n"
	denominator := testProfile(t, coverModeLine+first+second+dup)
	for _, tc := range []struct {
		name, raw, problem string
	}{
		{"missing_block", coverModeLine + first + second, "structure differs"},
		{"extra_block", coverModeLine + first + second + dup + dup, "structure differs"},
		{"different_file", coverModeLine + first + "p/c.go:3.1,4.1 3 2\n" + dup, "structure differs"},
		{"different_span", coverModeLine + first + "p/b.go:3.1,5.1 3 2\n" + dup, "structure differs"},
		{"reordered_blocks", coverModeLine + second + first + dup, "structure differs"},
		{"reordered_duplicates", coverModeLine + dup + second + first, "structure differs"},
		{"different_weight", coverModeLine + first + second + "p/a.go:1.1,2.1 4 3\n", "structure differs"},
		{"mixed_modes", "mode: count\n" + first + second + dup, "mode differs"},
		{"missing_profile", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var worker Profile
			want := "coverage: missing profile for worker 17"
			if tc.raw != "" {
				worker = testProfile(t, tc.raw)
				want = "coverage: profile " + tc.problem + " for worker 17"
			}
			workers := []workerCoverage{{"0", denominator}, {"17", worker}}
			for _, set := range [][]workerCoverage{workers, workers[1:]} {
				_, err := MergeProfiles(denominator, set)
				wantCoverageError(t, err, want)
			}
		})
	}
}

func TestMergeProfilesSignedLimit(t *testing.T) {
	const block = "p/a.go:1.1,2.1 1 "
	for _, mode := range []string{"count", "atomic"} {
		header := "mode: " + mode + "\n"
		denominator := testProfile(t, header+block+"0\n")
		workers := []workerCoverage{
			{"exclusive", testProfile(t, header+block+"9223372036854775806\n")},
			{"0", testProfile(t, header+block+"1\n")},
			{"1", testProfile(t, header+block+"1\n")},
		}
		t.Run(mode+"/limit", func(t *testing.T) {
			got, err := MergeProfiles(denominator, workers[:2])
			want := header + block + "9223372036854775807\n"
			if err != nil || string(got) != want {
				t.Fatalf("merged bytes = %q, %v; want %q", got, err, want)
			}
		})
		t.Run(mode+"/overflow", func(t *testing.T) {
			_, err := MergeProfiles(denominator, workers)
			wantCoverageError(t, err, "coverage: profile count overflow for worker 1 at block 1")
		})
	}
}
