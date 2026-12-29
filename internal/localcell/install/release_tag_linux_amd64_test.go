package install

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func TestInstallReleaseTag(t *testing.T) {
	shortRootParent(t)

	host := testHost()
	host.glibc = func(context.Context) string { return "2.9" }
	check := func(t *testing.T, r Request, host prerequisites, reason Reason, detail trust.Reason) {
		t.Helper()
		parent := filepath.Dir(r.Root)
		before := snapshot(t, parent)
		got, err := install(t.Context(), r, host)
		requireRefusal(t, got, err, reason, detail)
		if !reflect.DeepEqual(before, snapshot(t, parent)) {
			t.Fatal("release tag preflight changed the root parent")
		}
	}

	// The fixture's set is v1.2.3. A program kept from an earlier release must
	// refuse it as a newer program does.
	for name, tag := range map[string]string{"earlier_program": "v1.2.2", "later_program": "v1.2.4"} {
		t.Run(name, func(t *testing.T) {
			r, set := fixture(t, "")
			r.ReleaseTag = tag
			archive := filepath.Join(r.SetDir, set.Platforms[0].Components[0].Archive.Name)
			if err := os.Remove(archive); err != nil {
				t.Fatal("remove first archive for release refusal")
			}
			guarded := host
			guarded.glibc = func(context.Context) string {
				t.Error("wrong release reached the glibc check")
				return "2.9"
			}
			guarded.uid = func() int {
				t.Error("wrong release reached the user check")
				return 0
			}
			guarded.free = func(string) uint64 {
				t.Error("wrong release reached the space check")
				return 0
			}
			check(t, r, guarded, SetRefused, trust.ReasonWrongTag)
			if err := os.Mkdir(r.Root, 0700); err != nil {
				t.Fatal("create empty root for release refusal")
			}
			check(t, r, guarded, SetRefused, trust.ReasonWrongTag)
		})
	}

	for _, tc := range []struct{ name, tag string }{
		{"own_release", "v1.2.3"},
		{"any_release", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := fixture(t, "")
			r.ReleaseTag = tc.tag
			looks := 0
			accepted := host
			accepted.glibc = func(context.Context) string {
				looks++
				return "2.9"
			}
			check(t, r, accepted, PrerequisiteMissing, "")
			if looks != 1 {
				t.Fatalf("an accepted set reached the glibc check %d times, want 1", looks)
			}
		})
	}

	t.Run("forms", func(t *testing.T) {
		for _, tc := range []struct{ name, tag string }{
			{"bare_v", "v"},
			{"no_v", "1.2.3"},
			{"double_v", "vv1.2.3"},
			{"upper_v", "V1.2.3"},
			{"prerelease", "v1.2.3-rc.1"},
			{"space", "v1.2.3 "},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r, _ := fixture(t, "")
				r.ReleaseTag = tc.tag
				check(t, r, host, SetRefused, trust.ReasonWrongTag)
			})
		}
	})

	t.Run("expired", func(t *testing.T) {
		r, _ := fixture(t, "")
		r.Clock.Now = r.Clock.Now.Add(2 * time.Hour)
		r.ReleaseTag = "v1.2.3"
		check(t, r, host, SetRefused, trust.ReasonExpired)
		r.ReleaseTag = "v1.2.4"
		check(t, r, host, SetRefused, trust.ReasonWrongTag)
	})

	t.Run("signature", func(t *testing.T) {
		r, _ := fixture(t, "")
		r.ReleaseTag = "v1.2.4"
		doc := filepath.Join(r.SetDir, "component-set.json")
		fixtureWrite(t, doc, append(fixtureBytes(t, doc), ' '))
		check(t, r, host, SetRefused, trust.ReasonSignatureInvalid)
	})

	for _, tc := range []struct {
		name string
		want Reason
	}{
		{"finished", AlreadyInstalled},
		{"started", Unfinished},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := fixture(t, "")
			existing, _ := removeFixture(t)
			r.Root = existing.Root
			r.ReleaseTag = "v1.2.4"
			if tc.want == Unfinished && os.Remove(filepath.Join(r.Root, "manifest.json")) != nil {
				t.Fatal("remove manifest to model a started installation")
			}
			parent := filepath.Dir(r.Root)
			before := snapshot(t, parent)
			got, err := Install(t.Context(), r)
			requireRefusal(t, got, err, tc.want, "")
			if !reflect.DeepEqual(before, snapshot(t, parent)) {
				t.Fatal("existing installation refusal changed the root parent")
			}
		})
	}
}
