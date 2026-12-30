package hostentry

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
)

// These rows pin what the installed Linux host reads across an update. The
// generation path and binding can outlive the program that wrote them.
func TestFreezeLimits(t *testing.T) {
	t.Run("04", freezeHostGenerationName)
	t.Run("14", freezeHostBindingRecord)
}

func freezeHostGenerationName(t *testing.T) {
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
			root := t.TempDir()
			generation := exampleGeneration()
			generation.Name = "stable-" + row.sequence + "-" + row.digest
			path := filepath.Join(root, "payload", generation.Name, filepath.FromSlash(generation.Host))
			requireFixtureOK(t, os.MkdirAll(filepath.Dir(path), 0700))
			requireFixtureOK(t, os.WriteFile(path, []byte("synthetic host"), 0700))

			layout, err := Map(root, generation)
			derivedRoot, derivedGeneration, ok := ExecutableLayout(path)
			if !row.accept {
				if err != errInvalidLayout || layout.Host != "" || ok || derivedRoot != "" || derivedGeneration != "" {
					t.Fatalf("generation refusal gave mapper error %v and executable-layout acceptance %t", err, ok)
				}
				return
			}
			if err != nil || layout.Host != path || layout.Config.Root != root || !ok || derivedRoot != root || derivedGeneration != generation.Name {
				t.Fatalf("valid generation gave mapper error %v or wrong host or executable layout", err)
			}
		})
	}
}

func freezeHostBindingRecord(t *testing.T) {
	const generation = "stable-7-0123456789abcdef"
	const wire = `{"version":1,"generation":"` + generation + `","activation_revision":%s,"record_revision":%s}`
	raw := fmt.Sprintf(wire, "3", "4")
	for _, row := range []struct {
		name string
		size int
		want servicebinding.Record
	}{
		{"bytes_4096", 4096, servicebinding.Record{Generation: generation, ActivationRevision: 3, Revision: 4}},
		{"bytes_4097", 4097, servicebinding.Record{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			freezeReadPreparationBinding(t, raw+strings.Repeat(" ", row.size-len(raw)), row.want)
		})
	}
	for _, row := range []struct {
		name, value string
		revision    uint64
	}{
		{"revision_zero", "0", 0},
		{"revision_one", "1", 1},
		{"revision_uint64_max", "18446744073709551615", 1<<64 - 1},
		{"revision_uint64_plus_one", "18446744073709551616", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			var want servicebinding.Record
			if row.revision != 0 {
				want = servicebinding.Record{Generation: generation, ActivationRevision: row.revision, Revision: row.revision}
			}
			freezeReadPreparationBinding(t, fmt.Sprintf(wire, row.value, row.value), want)
		})
	}
}

func freezeReadPreparationBinding(t *testing.T, raw string, want servicebinding.Record) {
	t.Helper()
	path := filepath.Join(t.TempDir(), servicebinding.FileName)
	requireFixtureOK(t, os.WriteFile(path, []byte(raw), 0600))
	if got, err := readPreparationBinding(path); err != nil || got != want {
		t.Fatalf("host preparation binding gave %+v and %v, want %+v and no error", got, err, want)
	}
}
