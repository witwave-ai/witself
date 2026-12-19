package pgstage

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPostgres16CompactInterval(t *testing.T) {
	var first compactMeasurement
	widths := []struct{ u, w uint64 }{{9, 1}, {10, 2}, {99, 2}, {100, 3}, {2147483648, 10}}
	executed := 0
	for _, row := range widths {
		inv := fixtureInventory(nil)
		inv.Members = append(inv.Members, fixtureMember("postgresql/share/é&\u2028\u2029.sample", dataRole, nil))
		alias := fixtureTimezoneAlias(&inv, "symlink")
		inv.Members[0].Entry.Size = row.u
		inv.Bytes = row.u
		got, err := measureCompact(inv, []materializedAlias{alias}, schemaTarget)
		if err != nil {
			t.Fatalf("compact fixture: %v", err)
		}
		if got.Members != 13 || got.U != row.u || got.Lower != got.C+63+row.w ||
			got.Upper != got.C+73 || got.Placeholder != got.Upper ||
			(got.Lower == got.Upper) != (row.w == 10) {
			t.Fatal("compact fixture interval identity")
		}
		encoded, err := json.Marshal(inv.Members[len(inv.Members)-2].Entry.Path)
		if err != nil || string(encoded) != `"postgresql/share/é\u0026\u2028\u2029.sample"` {
			t.Fatal("compact fixture escaping")
		}
		if executed == 0 {
			first = got
		}
		executed++
	}
	if executed != 5 {
		t.Fatal("compact fixture byte-width census")
	}
	if first.receipt() != "pg16_stage_measure members=13 u=9 c=2969 placeholder=3042 lower=3033 upper=3042 decision=continue" {
		t.Fatal("compact fixture receipt formatter bytes mismatch")
	}
	bounds := []struct {
		c, u, lower, upper uint64
		decision           string
	}{
		{262143 - 64, 9, 262143, 262152, "straddle"},
		{262144 - 64, 9, 262144, 262153, "stop"},
		{262145 - 64, 9, 262145, 262154, "stop"},
		{262143 - 73, 9, 262134, 262143, "continue"},
		{262144 - 73, 9, 262135, 262144, "straddle"},
		{262145 - 73, 9, 262136, 262145, "straddle"},
	}
	executed = 0
	for _, row := range bounds {
		lower, upper, decision, err := interval(row.c, row.u)
		if err != nil || lower != row.lower || upper != row.upper || decision != row.decision {
			t.Fatal("compact boundary case mismatch")
		}
		executed++
	}
	if executed != 6 || !strings.HasSuffix(first.receipt(), " decision=continue") {
		t.Fatal("compact boundary census or receipt decision")
	}
}
