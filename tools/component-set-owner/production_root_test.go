//go:build linux || darwin

package main

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

// The owner's root file is valid in every row. Only the build's own answer
// decides whether that file may be used alone.
func TestEmbeddedOwnerRoot(t *testing.T) {
	const (
		printed   = "root key ID:"
		ownerOnly = "This build holds no production root."
		matched   = "This key is a production root of this build."
		detail    = "provider detail"
		invalid   = "authority: the production root in this build is not valid; use a corrected build"
		mismatch  = "authority: supply the production root of this build in root.pem"
	)
	base := fixtureFor(t, 0)
	match, other := []trust.PublicKey{base.pub(0)}, []trust.PublicKey{base.pub(2)}
	run := func(f *fixture, step int, roots []trust.PublicKey, rootErr error) (string, error) {
		p := programs{f.run, func() time.Time { return f.now }, func() ([]trust.PublicKey, error) { return roots, rootErr }, f.record}
		var out bytes.Buffer
		err := p.execute(f.t.Context(), f.step(step), &out)
		return out.String(), err
	}
	for _, row := range []struct {
		name    string
		roots   []trust.PublicKey
		err     error
		notice  string
		refusal string
	}{
		{"empty", nil, nil, ownerOnly, ""},
		{"match", match, nil, matched, ""},
		{"mismatch", other, nil, "", mismatch},
		// The checked provider reports malformed and fixture inputs this way.
		{"refused", nil, trust.ReasonInvalidKey, "", invalid},
		{"refused_empty_list", []trust.PublicKey{}, trust.ReasonInvalidKey, "", invalid},
		// An error wins even over a root that matches the owner's file.
		{"refused_with_match", match, trust.ReasonInvalidKey, "", invalid},
		{"refused_with_detail", nil, errors.New(detail), "", invalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := base.clone(t)
			out, err := run(f, 0, row.roots, row.err)
			for _, notice := range []string{ownerOnly, matched} {
				if strings.Contains(out, notice) != (notice == row.notice) {
					t.Fatal("the notice does not match the build's production root")
				}
			}
			if row.refusal == "" {
				must(t, err)
				if !strings.Contains(out, printed) {
					t.Fatal("the root key ID was not printed")
				}
				return
			}
			if refusal(t, err, "authority") != row.refusal {
				t.Fatal("the refusal is not the fixed sentence")
			}
			if row.err != nil && strings.Contains(out, printed) {
				t.Fatal("a refused build printed the owner's root")
			}
			if len(f.calls) > 2 {
				t.Fatal("GitHub contacted before authority passed")
			}
			if _, err = os.Stat(f.path("inputs")); !os.IsNotExist(err) {
				t.Fatal("pinned rejected inputs")
			}
		})
	}
	// A work folder prepared earlier gives a refused build no way around it.
	t.Run("later_step", func(t *testing.T) {
		f := base.clone(t)
		f.advance(0, 0)
		out, err := run(f, 1, nil, trust.ReasonInvalidKey)
		if refusal(t, err, "authority") != invalid || strings.Contains(out, ownerOnly) {
			t.Fatal("a refused build continued an earlier work folder")
		}
	})
}
