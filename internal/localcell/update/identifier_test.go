package update

import (
	"math"
	"strings"
	"testing"
)

func TestValidOperationIdentifier(t *testing.T) {
	for _, row := range []struct {
		name, operation string
		generation      uint64
		want            bool
	}{
		{"shortest", "a", 2, true},
		{"longest", strings.Repeat("a", 128), 2, true},
		{"all-allowed-characters", "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_", 2, true},
		{"largest-generation", "op", math.MaxInt, true},
		{"empty", "", 2, false},
		{"too-long", strings.Repeat("a", 129), 2, false},
		{"punctuation", "op.1", 2, false},
		{"separator", "op/1", 2, false},
		{"newline", "op\n", 2, false},
		{"non-ascii", "opé", 2, false},
		{"invalid-utf8", "op\xff", 2, false},
		{"generation-zero", "op", 0, false},
		{"reserved-generation", "op", 1, false},
		{"generation-above-max-int", "op", uint64(math.MaxInt) + 1, false},
		{"largest-uint64", "op", math.MaxUint64, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := ValidOperationIdentifier(row.operation, row.generation); got != row.want {
				t.Fatalf("identifier valid = %t, want %t", got, row.want)
			}
		})
	}
}
