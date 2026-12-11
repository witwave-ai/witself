// Package operationinventory reconciles operation discovery and standalone
// policy assignments for tests. Product code must not import it.
package operationinventory

import (
	"os"
	"path/filepath"
	"strings"
)

const (
	policyPath      = "docs/research/local-cell/standalone-policy.md"
	matrixHeading   = "## Standalone operation matrix"
	matrixHeader    = "| Family and disposition | Authenticated actor; read/write authority | Feature/capacity gate | Conflict, fencing and idempotency | Deletion/retention | Offline dependency and CURRENT CODE evidence |"
	matrixDelimiter = "| --- | --- | --- | --- | --- | --- |"
)

// Policy retains the matrix header and clauses with their physical lines.
type Policy struct {
	Header     string
	HeaderLine int
	Clauses    []Clause
}

// Clause describes one family in the standalone matrix.
type Clause struct {
	Family      string
	Disposition string
	Line        int
}

// ReadPolicy reads and parses the standalone matrix below a repository root.
func ReadPolicy(root string) (Policy, error) {
	data, err := readPolicy(root)
	if err != nil {
		return Policy{}, err
	}
	return parsePolicy(data)
}

func readPolicy(root string) ([]byte, error) {
	return os.ReadFile(filepath.Join(root, filepath.FromSlash(policyPath)))
}

func parsePolicy(data []byte) (Policy, error) {
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	for i, line := range lines {
		if line != matrixHeading {
			continue
		}
		for j := i + 1; j < len(lines); j++ {
			if strings.HasPrefix(strings.TrimSpace(lines[j]), "|") {
				return parseMatrix(lines, j)
			}
			if strings.HasPrefix(strings.TrimSpace(lines[j]), "#") {
				break
			}
		}
		return Policy{}, fatal("missing matrix", "standalone policy table missing at %s:%d", policyPath, i+1)
	}
	return Policy{}, fatal("missing heading", "standalone policy heading missing at %s:1", policyPath)
}

func parseMatrix(lines []string, header int) (Policy, error) {
	if lines[header] != matrixHeader {
		return Policy{}, fatal("header", "standalone policy header mismatch at %s:%d", policyPath, header+1)
	}
	if header+1 == len(lines) || lines[header+1] != matrixDelimiter {
		return Policy{}, fatal("delimiter", "standalone policy delimiter mismatch at %s:%d", policyPath, min(header+2, len(lines)))
	}
	policy := Policy{Header: lines[header], HeaderLine: header + 1}
	seen := make(map[string]int)
	for i := header + 2; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "|") {
			break
		}
		cells := strings.Split(line, "|")
		family, disposition, split := strings.Cut(strings.TrimSpace(cells[1]), " — ")
		if len(cells) != 8 || !strings.HasSuffix(line, "|") || !split || family == "" || disposition == "" {
			return Policy{}, fatal("row", "malformed standalone policy row at %s:%d", policyPath, i+1)
		}
		if first, ok := seen[family]; ok {
			return Policy{}, fatal("duplicate clause", "duplicate standalone clause %q at %s:%d (first declared at %s:%d)", family, policyPath, i+1, policyPath, first)
		}
		seen[family] = i + 1
		policy.Clauses = append(policy.Clauses, Clause{Family: family, Disposition: disposition, Line: i + 1})
	}
	if len(policy.Clauses) == 0 {
		return Policy{}, fatal("empty matrix", "standalone policy table has no clauses at %s:%d", policyPath, header+1)
	}
	return policy, nil
}
