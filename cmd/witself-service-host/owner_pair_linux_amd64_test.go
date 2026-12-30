//go:build linux && amd64

package main

import (
	"bytes"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func TestOwnerPairFinish(t *testing.T) {
	// launch passes errors from hostentry.OpenRunning to finish before admission.
	for _, row := range []struct {
		name   string
		err    error
		stderr string
	}{
		{"lock_absent", lockfile.ErrAbsent, startRefused + "lock_absent\n"},
		{"handoff_transition_invalid", trust.ReasonHandoffTransition, startRefused + "handoff_transition_invalid\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var stderr bytes.Buffer
			if code := finish(t.Context(), &stderr, false, row.err); code != 6 {
				t.Errorf("exit = %d, want 6", code)
			}
			if stderr.String() != row.stderr {
				t.Error("unexpected pre-admission stderr")
			}
		})
	}
}
