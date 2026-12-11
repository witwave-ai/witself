package operationinventory

import (
	"fmt"
	"strconv"
	"strings"
)

// Surface identifies the registry that discovered a set of keys.
type Surface string

// HTTP is the cell server's HTTP registry.
const HTTP Surface = "HTTP"

// Site is a physical registration location relative to the repository.
type Site struct {
	File string
	Line int
}

// Operation records a canonical key and every site that registers it.
type Operation struct {
	Key   string
	Sites []Site
}

// Classification pairs an operation with a clause or an open owner question.
type Classification struct {
	Operation
	Clause        Clause
	OwnerQuestion string
}

// Error identifies an invalid input and carries its source diagnostic.
type Error struct {
	Kind    string
	message string
}

func (e *Error) Error() string { return e.message }

func fatal(kind, format string, args ...any) *Error {
	return &Error{Kind: kind, message: fmt.Sprintf("operation inventory: "+format, args...)}
}

type assignment struct {
	clause   Clause
	question string
	line     int
	sites    int
}

// Join reconciles one surface by exact key and preserves every source site.
func Join(surface Surface, operations []Operation, policy Policy, file string, data []byte) ([]Classification, error) {
	assignments, order, err := parseAssignments(surface, policy, file, data)
	if err != nil {
		return nil, err
	}
	seen := make(map[string][]string)
	result := make([]Classification, 0, len(operations))
	for _, op := range operations {
		var cites []string
		for _, site := range op.Sites {
			cites = append(cites, fmt.Sprintf("%s:%d", site.File, site.Line))
		}
		a, ok := assignments[op.Key]
		if len(cites) == 0 {
			return nil, fatal("missing site", "%s %q has no registration site in discovery", surface, op.Key)
		}
		if first, ok := seen[op.Key]; ok {
			return nil, fatal("duplicate discovery", "duplicate discovered %s %q at %s (first declared at %s)", surface, op.Key, strings.Join(cites, ", "), strings.Join(first, ", "))
		}
		if !ok {
			return nil, fatal("unclassified", "unclassified %s %q at %s", surface, op.Key, strings.Join(cites, "\nalso registered at "))
		}
		if len(cites) != a.sites {
			return nil, fatal("site count", "%s %q has %d registration sites, %s says %d: %s", surface, op.Key, len(cites), file, a.sites, strings.Join(cites, ", "))
		}
		seen[op.Key] = cites
		result = append(result, Classification{Operation: op, Clause: a.clause, OwnerQuestion: a.question})
	}
	for _, key := range order {
		if _, ok := seen[key]; !ok {
			return nil, fatal("stale", "stale %s assignment %q in %s\nassignment at %s:%d", surface, key, file, file, assignments[key].line)
		}
	}
	return result, nil
}

const questionPrefix = "owner-question "

func parseAssignments(surface Surface, policy Policy, file string, data []byte) (map[string]assignment, []string, error) {
	clauses := make(map[string]Clause)
	for _, clause := range policy.Clauses {
		clauses[clause.Family] = clause
	}
	assignments := make(map[string]assignment)
	questions := make(map[string]bool)
	groups := make(map[string]int)
	var order []string
	var group assignment
	var grouped bool
	for i, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		lineNo := i + 1
		if definition, ok := strings.CutPrefix(line, "# "+questionPrefix); ok {
			question, description, split := strings.Cut(definition, " — ")
			if !split || strings.TrimSpace(description) == "" || !validQuestion(question) || questions[question] {
				return nil, nil, fatal("question definition", "invalid owner-question definition at %s:%d", file, lineNo)
			}
			questions[question] = true
			continue
		}
		switch {
		case strings.TrimSpace(line) == "", strings.HasPrefix(line, "#"):
			continue
		case strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]"):
			name := line[1 : len(line)-1]
			if first, ok := groups[name]; ok {
				return nil, nil, fatal("duplicate group", "duplicate %s group %q at %s:%d (first declared at %s:%d)", surface, name, file, lineNo, file, first)
			}
			groups[name] = lineNo
			if question, marked := strings.CutPrefix(name, questionPrefix); marked && questions[question] {
				group = assignment{question: question}
			} else if clause, ok := clauses[name]; ok {
				group = assignment{clause: clause}
			} else {
				return nil, nil, fatal("unknown clause", "unknown standalone clause %q in %s\ngroup at %s:%d", name, file, file, lineNo)
			}
			grouped = true
			continue
		}
		if !grouped {
			return nil, nil, fatal("ungrouped", "%s assignment outside a group at %s:%d", surface, file, lineNo)
		}
		key, count, annotated := strings.Cut(line, "\t")
		if !validKey(surface, key) {
			return nil, nil, fatal("assignment row", "malformed %s assignment at %s:%d", surface, file, lineNo)
		}
		group.sites = 1
		if annotated {
			sites, err := strconv.Atoi(count)
			if err != nil || sites < 2 || strconv.Itoa(sites) != count {
				return nil, nil, fatal("site annotation", "invalid %s registration site count at %s:%d", surface, file, lineNo)
			}
			group.sites = sites
		}
		if first, ok := assignments[key]; ok {
			return nil, nil, fatal("ambiguous", "ambiguous %s %q at %s:%d\nfirst declared at %s:%d", surface, key, file, lineNo, file, first.line)
		}
		group.line = lineNo
		assignments[key] = group
		order = append(order, key)
	}
	return assignments, order, nil
}

func validQuestion(question string) bool {
	return len(question) == 3 && question[0] == 'U' &&
		question[1] >= '0' && question[1] <= '9' && question[2] >= '0' && question[2] <= '9'
}

func validKey(surface Surface, key string) bool {
	if surface != HTTP {
		return key != "" && strings.TrimSpace(key) == key
	}
	method, path, split := strings.Cut(key, " ")
	return split && method != "" && strings.HasPrefix(path, "/") && !strings.ContainsAny(method+path, " \r\t")
}
