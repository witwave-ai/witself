package trust

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
)

type frozenRecordExample struct {
	Name     string  `json:"name"`
	Accepted bool    `json:"accepted"`
	Text     *string `json:"text"`
	Base     string  `json:"base"`
	Old      string  `json:"old"`
	New      string  `json:"new"`
	Rows     int     `json:"rows"`
	Pad      int     `json:"pad"`
	Bytes    int     `json:"bytes"`
	SHA256   string  `json:"sha256"`
}

func TestFrozenRecords(t *testing.T) {
	raw, err := os.ReadFile("testdata/frozen/examples.json")
	if err != nil || digestBytes(raw) != "e4254b1b34620b99c0ad32a75015a7416591c6751852ec7a79a8026b5f593543" {
		t.Fatal("F1 a change to the frozen examples file needs a ruling (M589, part D)")
	}
	var fixture struct {
		Bases    map[string]string     `json:"bases"`
		Examples []frozenRecordExample `json:"examples"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&fixture) != nil || decoder.Decode(new(any)) != io.EOF {
		t.Fatal("F1 could not decode the frozen examples file")
	}
	if len(fixture.Examples) != 82 {
		t.Fatal("F1 expected 82 frozen examples")
	}
	seen := make(map[string]bool, len(fixture.Examples))
	counts := map[string]int{}
	for _, example := range fixture.Examples {
		kind, name, ok := strings.Cut(example.Name, "/")
		if !ok || name == "" || seen[example.Name] {
			t.Fatal("F1 frozen examples need distinct reader and example names")
		}
		seen[example.Name] = true
		counts[kind]++
		t.Run(example.Name, func(t *testing.T) {
			data := frozenExampleBytes(t, fixture.Bases, example)
			if len(data) != example.Bytes || digestBytes(data) != example.SHA256 {
				t.Fatalf("F1 %s materialized bytes differ from their frozen size or SHA-256", example.Name)
			}
			switch kind {
			case "record":
				const root = "/srv/cell"
				if !filepath.IsAbs(root) {
					t.Skip("NOT RUN: F1 installation record fixture needs /srv/cell to be absolute")
				}
				id, err := lockfile.DecodeInstallationRecord(data, root, "1000")
				if (err == nil) != example.Accepted {
					t.Fatalf("F1 %s installation record acceptance differs from the frozen example", example.Name)
				}
				if example.Accepted {
					var record struct {
						ID string `json:"installation_id"`
					}
					if json.Unmarshal(data, &record) != nil || id != record.ID {
						t.Fatalf("F1 %s returned a different installation ID", example.Name)
					}
				}
			case "journal":
				journal, err := decodeHandoffJournal(data)
				if (err == nil) != example.Accepted {
					t.Fatalf("F1 %s journal acceptance differs from the frozen example", example.Name)
				}
				if err != nil && !reflect.DeepEqual(journal, HandoffJournal{}) {
					t.Fatalf("F1 %s refused journal returned a nonzero value", example.Name)
				}
				rowCounts := map[string]int{"base": 2, "states": 6, "rows-1024": 1024}
				if count, ok := rowCounts[name]; ok && len(journal.Generations) != count {
					t.Fatalf("F1 %s returned the wrong row count", example.Name)
				}
			case "name":
				if validGenerationName(string(data)) != example.Accepted {
					t.Fatalf("F1 %s journal name acceptance differs from the frozen example", example.Name)
				}
				if servicebinding.ValidGeneration(string(data)) != example.Accepted {
					t.Fatalf("F1 %s binding name acceptance differs from the frozen example", example.Name)
				}
			default:
				t.Fatalf("F1 %s names an unknown frozen reader", example.Name)
			}
		})
	}
	if counts["record"] != 16 || counts["journal"] != 56 || counts["name"] != 10 {
		t.Fatal("F1 expected 16 record, 56 journal and 10 name examples")
	}
}

func frozenExampleBytes(t *testing.T, bases map[string]string, example frozenRecordExample) []byte {
	t.Helper()
	var value string
	if example.Text != nil {
		value = *example.Text
	} else {
		var ok bool
		value, ok = bases[example.Base]
		if !ok {
			t.Fatalf("F1 %s uses a missing frozen base", example.Name)
		}
	}
	if example.Old != "" {
		if strings.Count(value, example.Old) != 1 {
			t.Fatalf("F1 %s old text must occur once in the base", example.Name)
		}
		value = strings.Replace(value, example.Old, example.New, 1)
	}
	if example.Rows != 0 {
		body, ok := strings.CutSuffix(value, "}}")
		template := bases["row"]
		if !ok || strings.Count(template, "N") != 1 || example.Rows < 3 {
			t.Fatalf("F1 %s could not extend the frozen rows", example.Name)
		}
		var journal strings.Builder
		journal.WriteString(body)
		for i := 3; i <= example.Rows; i++ {
			journal.WriteByte(',')
			journal.WriteString(strings.Replace(template, "N", strconv.Itoa(i), 1))
		}
		journal.WriteString("}}")
		value = journal.String()
	}
	if example.Pad != 0 {
		if example.Pad < len(value) {
			t.Fatalf("F1 %s could not pad the frozen example", example.Name)
		}
		value += strings.Repeat(" ", example.Pad-len(value))
	}
	return []byte(value)
}
