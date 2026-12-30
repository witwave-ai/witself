package servicebinding

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// These rows pin how a program reads a binding written by a later release. Both
// the stored generation name and the revisions must keep their read boundaries.
func TestFreezeLimits(t *testing.T) {
	t.Run("04", freezeBindingGenerationName)
	t.Run("14", freezeBindingRecord)
}

func freezeBindingGenerationName(t *testing.T) {
	const digest = "0123456789abcdef"
	for _, row := range []struct {
		name, sequence, digest string
		accept                 bool
	}{
		{"zero", "0", digest, false},
		{"one_digest_16", "1", digest, true},
		{"uint64_max", "18446744073709551615", digest, true},
		{"uint64_plus_one", "18446744073709551616", digest, true},
		{"twenty_digits", "99999999999999999999", digest, true},
		{"twenty_one_digits", "100000000000000000000", digest, false},
		{"leading_zero", "01", digest, false},
		{"digest_15", "1", digest[:15], false},
		{"digest_17", "1", digest + "0", false},
		{"uppercase", "1", strings.ToUpper(digest), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			name := "stable-" + row.sequence + "-" + row.digest
			var want Record
			if row.accept {
				want = Record{Generation: name, ActivationRevision: 3, Revision: 4}
			}
			freezeBindingDecode(t, bindingTestWith(t, strconv.Quote(bindingTestGeneration), strconv.Quote(name)), want)
		})
	}
}

func freezeBindingRecord(t *testing.T) {
	good := Record{Generation: bindingTestGeneration, ActivationRevision: 3, Revision: 4}
	t.Run("bytes_4096", func(t *testing.T) {
		freezeBindingDecode(t, bindingTestGood+strings.Repeat(" ", 4096-len(bindingTestGood)), good)
	})
	t.Run("bytes_4097", func(t *testing.T) {
		freezeBindingDecode(t, bindingTestGood+strings.Repeat(" ", 4097-len(bindingTestGood)), Record{})
	})
	for _, member := range []struct{ name, field string }{
		{"activation_revision", `"activation_revision":3`},
		{"record_revision", `"record_revision":4`},
	} {
		t.Run(member.name, func(t *testing.T) {
			for _, row := range []struct {
				name, value string
				revision    uint64
			}{
				{"zero", "0", 0},
				{"one", "1", 1},
				{"uint64_max", "18446744073709551615", 1<<64 - 1},
				{"uint64_plus_one", "18446744073709551616", 0},
			} {
				t.Run(row.name, func(t *testing.T) {
					var want Record
					if row.revision != 0 {
						want = good
						if member.name == "activation_revision" {
							want.ActivationRevision = row.revision
						} else {
							want.Revision = row.revision
						}
					}
					freezeBindingDecode(t, bindingTestWith(t, member.field, strconv.Quote(member.name)+":"+row.value), want)
				})
			}
		})
	}
}

func freezeBindingDecode(t *testing.T, raw string, want Record) {
	t.Helper()
	path := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	wantOK := want != (Record{})
	if got, ok := Decode(data); ok != wantOK || got != want {
		t.Fatalf("binding decoder gave %+v and acceptance %t, want %+v and acceptance %t", got, ok, want, wantOK)
	}
}
