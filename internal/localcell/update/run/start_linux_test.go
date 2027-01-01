package run

import (
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

func TestStartNameWriters(t *testing.T) {
	for _, row := range []struct {
		name  string
		asker update.NextAsker
		want  bool
	}{
		{"command", update.NextCommand, true},
		{"host", update.NextHost, false},
		{"direct", update.NextDirect, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			calls, _ := commandForwardCalls(port.Local{}, trust.UpdateSession{}, row.asker, nil, nil)
			if (calls.Entry != nil) != row.want || (calls.Binding != nil) != row.want {
				t.Fatalf("name writers for %q: entry=%t binding=%t, want both %t", row.asker, calls.Entry != nil, calls.Binding != nil, row.want)
			}
		})
	}
}
