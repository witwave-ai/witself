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

	const (
		ungrouped   = "HTTP assignment outside a group at http.classes:1"
		malformed   = "malformed HTTP assignment at http.classes:"
		badCount    = "invalid HTTP registration site count at http.classes:2"
		badQuestion = "invalid owner-question definition at http.classes:"
	)
	for _, test := range []struct {
		name, classes, kind, want string
		surface                   Surface
		key                       string
	}{
		{"ungrouped", key, "ungrouped", "HTTP assignment outside a group at http.classes:1", HTTP, key},
		{"assignment row", group + "GET  /example", "assignment row", "malformed HTTP assignment at http.classes:2", HTTP, key},
		{"leading tab", group + "\t" + key, "assignment row", "malformed HTTP assignment at http.classes:2", HTTP, key},
		{"repeated group", group + key + "\n" + group, "duplicate group", "duplicate HTTP group \"Example family\" at http.classes:3 (first declared at http.classes:1)", HTTP, key},
		{"site annotation", group + key + "\t1", "site annotation", "invalid HTTP registration site count at http.classes:2", HTTP, key},
		{"non numeric annotation", group + key + "\tx", "site annotation", "invalid HTTP registration site count at http.classes:2", HTTP, key},
		{"noncanonical annotation", group + key + "\t02", "site annotation", "invalid HTTP registration site count at http.classes:2", HTTP, key},
		{"undeclared question", "[owner-question U08]\n" + key, "unknown clause", "unknown standalone clause \"owner-question U08\" in http.classes\ngroup at http.classes:1", HTTP, key},
		{"malformed question", "# owner-question U1 — question\n" + group + key, "question definition", "invalid owner-question definition at http.classes:1", HTTP, key},
		{"question marker", "# owner-question V01 — question\n" + group + key, "question definition", "invalid owner-question definition at http.classes:1", HTTP, key},
		{"question first digit", "# owner-question Ua1 — question\n" + group + key, "question definition", "invalid owner-question definition at http.classes:1", HTTP, key},
		{"question last digit", "# owner-question U0a — question\n" + group + key, "question definition", "invalid owner-question definition at http.classes:1", HTTP, key},
		{"empty question", "# owner-question U01 — \n" + group + key, "question definition", "invalid owner-question definition at http.classes:1", HTTP, key},
		{"missing question separator", "# owner-question U01\n" + group + key, "question definition", "invalid owner-question definition at http.classes:1", HTTP, key},
		{"redeclared question", "# owner-question U01 — first\n# owner-question U01 — second\n" + group + key, "question definition", badQuestion + "2", HTTP, key},
		{"whitespace_question", "# owner-question U01 —  \t\n" + group + key, "question definition", badQuestion + "1", HTTP, key},
		{"question_redeclared_after_group", "# owner-question U01 — first\n" + group + "# owner-question U01 — second\n" + key, "question definition", badQuestion + "3", HTTP, key},
		{"bom_group", "\ufeff" + group + key, "ungrouped", ungrouped, HTTP, key},
		{"missing_opening_bracket", " " + group[1:] + key, "ungrouped", ungrouped, HTTP, key},
		{"group_with_trailing_text", "[" + family + "] trailing\n" + key, "ungrouped", ungrouped, HTTP, key},
		{"malformed_group_after_group", group + key + "\n[Example] trailing", "assignment row", malformed + "3", HTTP, key},
		{"missing_closing_bracket", "[" + family + " \n" + key, "ungrouped", ungrouped, HTTP, key},
		{"unmarked_question", "# owner-question U01 — question\n[U01]\n" + key, "unknown clause", "unknown standalone clause \"U01\" in http.classes\ngroup at http.classes:2", HTTP, key},
		{"padded_family", "[ " + family + " ]\n" + key, "unknown clause", "unknown standalone clause \" Example family \" in http.classes\ngroup at http.classes:1", HTTP, key},
		{"empty_site_count", group + key + "\t", "site annotation", badCount, HTTP, key},
		{"zero_site_count", group + key + "\t0", "site annotation", badCount, HTTP, key},
		{"negative_site_count", group + key + "\t-1", "site annotation", badCount, HTTP, key},
		{"long_question", "# owner-question U999 — question\n" + group + key, "question definition", badQuestion + "1", HTTP, key},
		{"first_digit_below_zero", "# owner-question U/0 — question\n" + group + key, "question definition", badQuestion + "1", HTTP, key},
		{"first_digit_above_nine", "# owner-question U:0 — question\n" + group + key, "question definition", badQuestion + "1", HTTP, key},
		{"last_digit_below_zero", "# owner-question U0/ — question\n" + group + key, "question definition", badQuestion + "1", HTTP, key},
		{"last_digit_above_nine", "# owner-question U0: — question\n" + group + key, "question definition", badQuestion + "1", HTTP, key},
		{"empty_method", group + " /example", "assignment row", malformed + "2", HTTP, key},
		{"path_without_slash", group + "GET example", "assignment row", malformed + "2", HTTP, key},
		{"trailing_key_space", group + key + " ", "assignment row", malformed + "2", HTTP, key},
		{"carriage_return_in_key", group + "GET /exam\rple", "assignment row", malformed + "2", HTTP, key},
		{"empty_generic_key", group + "\t2", "assignment row", "malformed Example assignment at http.classes:2", Surface("Example"), ""},
		{"padded_generic_key", group + " example\t2", "assignment row", "malformed Example assignment at http.classes:2", Surface("Example"), " example"},
		{"whitespace_generic_key", group + " \t2", "assignment row", "malformed Example assignment at http.classes:2", Surface("Example"), " "},
	} {
		t.Run(test.name, func(t *testing.T) {
			op := Operation{Key: test.key, Sites: operation.Sites}
			if test.surface != HTTP {
				op.Sites = append(op.Sites, Site{File: "example.go", Line: 9})
			}
			_, err := Join(test.surface, []Operation{op}, policy, httpClasses, []byte(test.classes))
			expectKind(t, test.name, test.kind, "operation inventory: "+test.want, err)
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
	const (
		row     = "| Example — proposed supported | actor | gate | conflict | deletion | evidence |"
		heading = matrixHeading + "\n"
		header  = heading + matrixHeader + "\n"
		matrix  = header + matrixDelimiter + "\n"
	)
	for _, test := range []struct {
		name, document, kind, want string
		line                       int
	}{
		{"missing heading", "", "missing heading", "standalone policy heading missing", 0},
		{"title_suffix", matrixHeading + " appendix\n" + matrixHeader + "\n" + matrixDelimiter + "\n" + row, "missing heading", "standalone policy heading missing", 0},
		{"level_one_boundary", heading + "# Another section\n" + matrix[len(heading):] + row, "missing matrix", "standalone policy table missing", 1},
		{"level_three_boundary", heading + "### A subsection\n" + matrix[len(heading):] + row, "missing matrix", "standalone policy table missing", 1},
		{"header_suffix", heading + matrixHeader + " trailing\n" + matrixDelimiter + "\n" + row, "header", "standalone policy header mismatch", 2},
		{"delimiter_suffix", header + matrixDelimiter + " trailing\n" + row, "delimiter", "standalone policy delimiter mismatch", 3},
		{"extra_cell", matrix + "| Example — proposed supported | actor | gate | conflict | deletion | evidence | extra |", "row", "malformed standalone policy row", 4},
		{"escaped_pipe", matrix + "| Example — proposed supported | actor | gate | conflict | deletion | one \\| two |", "row", "malformed standalone policy row", 4},
		{"missing table", heading + "## Another section\n" + matrixHeader, "missing matrix", "standalone policy table missing", 1},
		{"missing delimiter", header + row, "delimiter", "standalone policy delimiter mismatch", 3},
		{"delimiter at EOF", heading + matrixHeader, "delimiter", "standalone policy delimiter mismatch", 2},
		{"wrong row shape", matrix + "| Example — proposed supported | actor |", "row", "malformed standalone policy row", 4},
		{"missing closing pipe", matrix + row + " trailing text", "row", "malformed standalone policy row", 4},
		{"row without separator", matrix + "| Example | actor | gate | conflict | deletion | evidence |", "row", "malformed standalone policy row", 4},
		{"empty table", matrix, "empty matrix", "standalone policy table has no clauses", 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := parsePolicy([]byte(test.document))
			location := " in " + policyPath
			if test.line != 0 {
				location = fmt.Sprintf(" at %s:%d", policyPath, test.line)
			}
			expectKind(t, test.name, test.kind, "operation inventory: "+test.want+location, err)
		})
	}
	t.Run("duplicate clause", func(t *testing.T) {
		_, err := parsePolicy([]byte(matrix + row + "\n" + row))
		expectFailure(t, "duplicate clause", "operation inventory: duplicate standalone clause \"Example\" at "+fmt.Sprintf("%s:5 (first declared at %s:4)", policyPath, policyPath), err)
	})
	t.Run("prose_with_pipe", func(t *testing.T) {
		got, err := parsePolicy([]byte(matrix + row + "\nAfter the table | in prose"))
		want := Clause{Family: "Example", Disposition: "proposed supported", Line: 4}
		if err != nil || got.HeaderLine != 2 || len(got.Clauses) != 1 || got.Clauses[0] != want {
			t.Fatalf("prose with pipe: got header line %d, clauses %+v, error %v, want header line 2 and clause %+v", got.HeaderLine, got.Clauses, err, want)
		}
	})
}

func TestValidInventoryInput(t *testing.T) {
	const key, group = "GET /example", "[Example family]\n"
	clause := Clause{Family: "Example family", Disposition: "proposed supported", Line: 3}
	policy := Policy{Clauses: []Clause{clause}}
	for _, test := range []struct {
		name, classes, question string
		sites                   int
	}{
		{"two_sites", group + key + "\t2", "", 2},
		{"question_u00", "# owner-question U00 — question\n[owner-question U00]\n" + key, "U00", 1},
		{"question_u99", "# owner-question U99 — question\n[owner-question U99]\n" + key, "U99", 1},
		{"crlf", "# owner-question U01 — question\r\n[owner-question U01]\r\nGET /example\r\n", "U01", 1},
		{"whitespace_line", " \t \n" + group + key, "", 1},
		{"bare_comment", "#\n" + group + key, "", 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			sites := []Site{{File: "example.go", Line: 8}, {File: "example.go", Line: 9}}
			got, err := Join(HTTP, []Operation{{Key: key, Sites: sites[:test.sites]}}, policy, httpClasses, []byte(test.classes))
			want := clause
			if test.question != "" {
				want = Clause{}
			}
			if err != nil || len(got) != 1 || got[0].Key != key || got[0].Clause != want || got[0].OwnerQuestion != test.question {
				t.Fatalf("%s: got %d classifications %+v, error %v, want one with key %q, clause %+v and question %q", test.name, len(got), got, err, key, want, test.question)
			}
		})
	}
}
