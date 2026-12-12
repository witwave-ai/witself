package operationinventory

import (
	"fmt"
	"slices"
	"testing"
)

func TestJoinRefusals(t *testing.T) {
	const group = "[Example]\n"
	policy := Policy{Clauses: []Clause{{Family: "Example", Disposition: "proposed supported", Line: 4}}}
	first := Operation{"GET /first", []Site{{File: "example.go", Line: 8}}}
	last := Operation{"GET /last", []Site{{File: "example.go", Line: 9}}}
	three := Operation{first.Key, append(slices.Clone(first.Sites), last.Sites[0], Site{File: "example.go", Line: 10})}
	const classes = group + "GET /first\nGET /last"
	for _, row := range []struct {
		name, classes, kind, want string
		ops                       []Operation
	}{
		{"stale_first", classes, "stale", "stale HTTP assignment \"GET /first\" in http.classes\nassignment at http.classes:2", []Operation{last}},
		{"stale_last", classes, "stale", "stale HTTP assignment \"GET /last\" in http.classes\nassignment at http.classes:3", []Operation{first}},
		{"stale_singleton", group + "GET /last", "stale", "stale HTTP assignment \"GET /last\" in http.classes\nassignment at http.classes:2", nil},
		{"stale_no_discovery", classes, "stale", "stale HTTP assignment \"GET /first\" in http.classes\nassignment at http.classes:2", nil},
		{"duplicate_same_site", classes, "duplicate discovery", "duplicate discovered HTTP \"GET /first\" at example.go:8 (first declared at example.go:8)", []Operation{first, first, last}},
		{"duplicate_after_other_key", classes, "duplicate discovery", "duplicate discovered HTTP \"GET /first\" at example.go:8 (first declared at example.go:8)", []Operation{first, last, first}},
		{"duplicate_unequal_sites", group + "GET /first\t3", "duplicate discovery", "duplicate discovered HTTP \"GET /first\" at example.go:8 (first declared at example.go:8, example.go:9, example.go:10)", []Operation{three, first}},
		{"unclassified_one_site", group, "unclassified", "unclassified HTTP \"GET /first\" at example.go:8", []Operation{first}},
		{"unclassified_in_question_group", "# owner-question U04 — pending\n[owner-question U04]\n", "unclassified", "unclassified HTTP \"GET /first\" at example.go:8", []Operation{first}},
		{"one_byte_neighbour", group + "GET /firsx", "unclassified", "unclassified HTTP \"GET /first\" at example.go:8", []Operation{first}},
		{"unclassified_three_sites", group, "unclassified", "unclassified HTTP \"GET /first\" at example.go:8\nalso registered at example.go:9\nalso registered at example.go:10", []Operation{three}},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := Join(HTTP, row.ops, policy, httpClasses, []byte(row.classes))
			expectKind(t, row.name, row.kind, "operation inventory: "+row.want, err)
		})
	}
	for _, row := range []struct {
		name, assignment string
		actual, declared int
	}{
		{"one_against_three", "GET /first\t3", 1, 3},
		{"ten_against_one", "GET /first", 10, 1},
		{"one_against_eight", "GET /first\t8", 1, 8},
	} {
		t.Run(row.name, func(t *testing.T) {
			sites := slices.Repeat(first.Sites, row.actual)
			_, err := Join(HTTP, []Operation{{Key: first.Key, Sites: sites}}, policy, httpClasses, []byte(group+row.assignment))
			expectSiteCount(t, row.name, first.Key, sites, row.declared, err)
		})
	}
}

func TestIndependentPolicyBindings(t *testing.T) {
	count, got, want := literalPolicyBindings(t)
	checkBindings(t, count, got, want)
}

func literalPolicyBindings(t censusReporter) (int, []Classification, map[string]binding) {
	const classes = "# owner-question U08 — pending\n# owner-question U09 — follow-up\n[Alpha]\nGET /a\n[owner-question U08]\nGET /q\n[Beta]\nGET /b"
	policy := Policy{Clauses: []Clause{{Family: "Alpha", Disposition: "proposed supported", Line: 4}, {Family: "Beta", Disposition: "proposed blocked", Line: 5}}}
	ops := []Operation{
		{Key: "GET /b", Sites: []Site{{File: "example.go", Line: 8}}},
		{Key: "GET /a", Sites: []Site{{File: "example.go", Line: 9}}},
		{Key: "GET /q", Sites: []Site{{File: "example.go", Line: 10}}},
	}
	want := map[string]binding{
		"GET /a": {clause: Clause{Family: "Alpha", Disposition: "proposed supported", Line: 4}},
		"GET /b": {clause: Clause{Family: "Beta", Disposition: "proposed blocked", Line: 5}},
		"GET /q": {question: "U08"},
	}
	got, err := Join(HTTP, ops, policy, httpClasses, []byte(classes))
	if err != nil {
		t.Fatalf("literal policy bindings: %v", err)
	}
	return len(ops), got, want
}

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
		{"left_padded_family", "[ " + family + "]\n" + key, "unknown clause", "unknown standalone clause \" Example family\" in http.classes\ngroup at http.classes:1", HTTP, key},
		{"right_padded_family", "[" + family + " ]\n" + key, "unknown clause", "unknown standalone clause \"Example family \" in http.classes\ngroup at http.classes:1", HTTP, key},
		{"signed_site_count", group + key + "\t+2", "site annotation", badCount, HTTP, key},
		{"lowercase_question", "# owner-question u01 — question\n" + group + key, "question definition", badQuestion + "1", HTTP, key},
		{"late_question_definition", "# owner-question U09 — first\n# owner-question U08 — another\n" + group + key + "\n\n# owner-question U09 — again", "question definition", badQuestion + "6", HTTP, key},
		{"late_group", group + key + "\n# owner-question U08 — another\n[owner-question U08]\nGET /other\n" + group, "duplicate group", "duplicate HTTP group \"Example family\" at http.classes:6 (first declared at http.classes:1)", HTTP, key},
		{"family_then_question", "# owner-question U08 — question\n" + group + key + "\n[owner-question U08]\n" + key, "ambiguous", "ambiguous HTTP \"GET /example\" at http.classes:5\nfirst declared at http.classes:3", HTTP, key},
		{"question_then_family", "# owner-question U08 — question\n[owner-question U08]\n" + key + "\n" + group + key, "ambiguous", "ambiguous HTTP \"GET /example\" at http.classes:5\nfirst declared at http.classes:3", HTTP, key},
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
		{"padded_title", " " + matrixHeading + "\t\n" + matrix[len(heading):] + row, "missing heading", "standalone policy heading missing", 0},
		{"padded_header", heading + " " + matrixHeader + "\t\n" + matrixDelimiter + "\n" + row, "header", "standalone policy header mismatch", 2},
		{"padded_delimiter", header + " " + matrixDelimiter + "\t\n" + row, "delimiter", "standalone policy delimiter mismatch", 3},
		{"indented_boundary", heading + "  ## Another section\n" + matrix[len(heading):] + row, "missing matrix", "standalone policy table missing", 1},
		{"indented_pipe_row", heading + "  | different |\n" + matrixHeader + "\n" + matrixDelimiter + "\n" + row, "header", "standalone policy header mismatch", 2},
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
	t.Run("nonadjacent_duplicate", func(t *testing.T) {
		other := "| Other — proposed deferred | actor | gate | conflict | deletion | evidence |"
		_, err := parsePolicy([]byte(matrix + row + "\n" + other + "\n" + row))
		expectKind(t, "nonadjacent duplicate clause", "duplicate clause", fmt.Sprintf("operation inventory: duplicate standalone clause %q at %s:6 (first declared at %s:4)", "Example", policyPath, policyPath), err)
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
	t.Run("empty_inputs", func(t *testing.T) {
		got, err := Join(HTTP, nil, Policy{}, httpClasses, nil)
		if err != nil || len(got) != 0 {
			t.Fatalf("empty census: got %+v, error %v", got, err)
		}
	})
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
