package operationinventory

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"strings"
	"testing"
)

func TestStandalonePolicyClauses(t *testing.T) {
	input, err := readHTTPInput()
	if err != nil {
		t.Fatal(err)
	}
	policy, policyErr := parsePolicy(input.document)
	if !t.Run("healthy", func(t *testing.T) {
		if policyErr != nil {
			t.Fatal(policyErr)
		}
		if len(policy.Clauses) != 12 {
			t.Fatalf("standalone matrix has %d clauses, want 12", len(policy.Clauses))
		}
		read, err := ReadPolicy(input.root)
		if err != nil || !reflect.DeepEqual(read, policy) {
			t.Fatalf("exported reader differs from the parsed matrix: %v", err)
		}
		if _, err := ReadPolicy(t.TempDir()); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("reader below a root without the document: %v", err)
		}
	}) {
		return
	}
	if policyErr != nil {
		t.Fatal(policyErr)
	}
	t.Run("header", func(t *testing.T) {
		header := lineOf(t, input.document, matrixHeader)
		edited := strings.Replace(matrixHeader, "Family and disposition", "Family and status", 1)
		_, err := parsePolicy(editLine(t, input.document, matrixHeader, edited))
		expectFailure(t, "changed matrix header", fmt.Sprintf("operation inventory: standalone policy header mismatch at %s:%d", policyPath, header), err)

		lf := bytes.ReplaceAll(input.document, []byte("\r\n"), []byte("\n"))
		crlf := bytes.ReplaceAll(lf, []byte("\n"), []byte("\r\n"))
		replayed, err := parsePolicy(crlf)
		if err != nil || !reflect.DeepEqual(replayed, policy) || policy.HeaderLine != header || len(policy.Clauses) != 12 {
			t.Fatalf("CRLF matrix or baseline provenance: %d clauses, %v", len(replayed.Clauses), err)
		}
		prefix := "| " + policy.Clauses[0].Family + " — "
		reworded, err := parsePolicy(bytes.Replace(lf, []byte(prefix+policy.Clauses[0].Disposition+" |"), []byte(prefix+"reworded proposal |"), 1))
		if err != nil || reworded.Clauses[0].Disposition != "reworded proposal" {
			t.Fatalf("reworded policy disposition: %v", err)
		}
		moved := append([]byte("\n"), lf...)
		shifted, err := parsePolicy(moved)
		if err != nil || shifted.HeaderLine != header+1 {
			t.Fatalf("moved matrix header: line %d, %v", shifted.HeaderLine, err)
		}
		for i, clause := range policy.Clauses {
			want := clause
			want.Line++
			if clause.Family == "" || clause.Disposition == "" || shifted.Clauses[i] != want {
				t.Fatalf("moved matrix clause: got %+v, want %+v", shifted.Clauses[i], want)
			}
		}
		_, err = parsePolicy(editLine(t, moved, matrixHeader, edited))
		expectFailure(t, "moved matrix diagnostic", fmt.Sprintf("operation inventory: standalone policy header mismatch at %s:%d", policyPath, header+1), err)
	})
	t.Run("unknown", func(t *testing.T) {
		const group = "[Transcripts and references]"
		line := lineOf(t, input.classes, group)
		edited := editLine(t, input.classes, group, "[Edited standalone clause]")
		_, err := Join(HTTP, input.operations, policy, httpClasses, edited)
		expectFailure(t, "unknown assignment clause", fmt.Sprintf("operation inventory: unknown standalone clause \"Edited standalone clause\" in http.classes\ngroup at http.classes:%d", line), err)

		const openKey = "ANY /sync-readyz"
		ops, i := copyOperation(t, input, openKey)
		joined, err := Join(HTTP, ops, policy, httpClasses, input.classes)
		if err != nil || joined[i].OwnerQuestion != "U04" || joined[i].Clause != (Clause{}) {
			t.Fatalf("declared owner question did not survive the Join: %v", err)
		}
		site := ops[i].Sites[0]
		_, err = Join(HTTP, ops, policy, httpClasses, editLine(t, input.classes, openKey, ""))
		expectFailure(t, "question group with missing key", fmt.Sprintf("operation inventory: unclassified HTTP %q at %s:%d", openKey, site.File, site.Line), err)
	})
}
