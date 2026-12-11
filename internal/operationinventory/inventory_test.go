package operationinventory

import (
	"fmt"
	"testing"
)

func TestInvalidInventoryInput(t *testing.T) {
	const family = "Example family"
	const group = "[" + family + "]\n"
	const key = "GET /example"
	policy := Policy{Clauses: []Clause{{Family: family, Disposition: "proposed supported", Line: 3}}}
	operation := Operation{Key: key, Sites: []Site{{File: "example.go", Line: 8}}}

	for _, test := range []struct {
		name, classes, want string
	}{
		{"ungrouped", key, "HTTP assignment outside a group at http.classes:1"},
		{"assignment row", group + "GET  /example", "malformed HTTP assignment at http.classes:2"},
		{"leading tab", group + "\t" + key, "malformed HTTP assignment at http.classes:2"},
		{"repeated group", group + key + "\n" + group, "duplicate HTTP group \"Example family\" at http.classes:3 (first declared at http.classes:1)"},
		{"site annotation", group + key + "\t1", "invalid HTTP registration site count at http.classes:2"},
		{"non numeric annotation", group + key + "\tx", "invalid HTTP registration site count at http.classes:2"},
		{"noncanonical annotation", group + key + "\t02", "invalid HTTP registration site count at http.classes:2"},
		{"undeclared question", "[owner-question U08]\n" + key, "unknown standalone clause \"owner-question U08\" in http.classes\ngroup at http.classes:1"},
		{"malformed question", "# owner-question U1 — question\n" + group + key, "invalid owner-question definition at http.classes:1"},
		{"question marker", "# owner-question V01 — question\n" + group + key, "invalid owner-question definition at http.classes:1"},
		{"question first digit", "# owner-question Ua1 — question\n" + group + key, "invalid owner-question definition at http.classes:1"},
		{"question last digit", "# owner-question U0a — question\n" + group + key, "invalid owner-question definition at http.classes:1"},
		{"empty question", "# owner-question U01 — \n" + group + key, "invalid owner-question definition at http.classes:1"},
		{"missing question separator", "# owner-question U01\n" + group + key, "invalid owner-question definition at http.classes:1"},
		{"redeclared question", "# owner-question U01 — first\n# owner-question U01 — second\n" + group + key, "invalid owner-question definition at http.classes:2"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := Join(HTTP, []Operation{operation}, policy, httpClasses, []byte(test.classes))
			expectFailure(t, test.name, "operation inventory: "+test.want, err)
		})
	}
	t.Run("duplicate discovery", func(t *testing.T) {
		other := Operation{Key: key, Sites: []Site{{File: "example.go", Line: 9}}}
		result, err := Join(HTTP, []Operation{operation, other}, policy, httpClasses, []byte(group+key))
		expectFailure(t, "duplicate discovery", "operation inventory: duplicate discovered HTTP \"GET /example\" at example.go:9 (first declared at example.go:8)", err)
		if result != nil {
			t.Fatal("failed join returned a partial result")
		}
	})
	t.Run("missing site", func(t *testing.T) {
		_, err := Join(HTTP, []Operation{{Key: key}}, policy, httpClasses, []byte(group+key))
		expectFailure(t, "missing site", "operation inventory: HTTP \"GET /example\" has no registration site in discovery", err)
	})
}

func TestInvalidPolicyMatrix(t *testing.T) {
	const row = "| Example — proposed supported | actor | gate | conflict | deletion | evidence |"
	const heading = matrixHeading + "\n"
	const header = heading + matrixHeader + "\n"
	const matrix = header + matrixDelimiter + "\n"
	for _, test := range []struct {
		name, document, want string
		line                 int
	}{
		{"missing heading", "", "standalone policy heading missing", 1},
		{"missing table", heading + "## Another section\n" + matrixHeader, "standalone policy table missing", 1},
		{"missing delimiter", header + row, "standalone policy delimiter mismatch", 3},
		{"delimiter at EOF", heading + matrixHeader, "standalone policy delimiter mismatch", 2},
		{"wrong row shape", matrix + "| Example — proposed supported | actor |", "malformed standalone policy row", 4},
		{"missing closing pipe", matrix + row + " trailing text", "malformed standalone policy row", 4},
		{"row without separator", matrix + "| Example | actor | gate | conflict | deletion | evidence |", "malformed standalone policy row", 4},
		{"empty table", matrix, "standalone policy table has no clauses", 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := parsePolicy([]byte(test.document))
			expectFailure(t, test.name, "operation inventory: "+test.want+" at "+fmt.Sprintf("%s:%d", policyPath, test.line), err)
		})
	}
	t.Run("duplicate clause", func(t *testing.T) {
		_, err := parsePolicy([]byte(matrix + row + "\n" + row))
		expectFailure(t, "duplicate clause", "operation inventory: duplicate standalone clause \"Example\" at "+fmt.Sprintf("%s:5 (first declared at %s:4)", policyPath, policyPath), err)
	})
}
