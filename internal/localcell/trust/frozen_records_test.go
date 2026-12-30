package trust

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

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

const (
	frozenRecordRoot = "/srv/cell"
	frozenRecordUID  = "1000"
)

type frozenInstallationRecord struct {
	Format int    `json:"format"`
	Root   string `json:"root"`
	UID    string `json:"uid"`
	ID     string `json:"installation_id"`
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
				if !filepath.IsAbs(frozenRecordRoot) {
					t.Skip("NOT RUN: F1 installation record fixture needs /srv/cell to be absolute")
				}
				id, err := lockfile.DecodeInstallationRecord(data, frozenRecordRoot, frozenRecordUID)
				if (err == nil) != example.Accepted {
					t.Fatalf("F1 %s installation record acceptance differs from the frozen example", example.Name)
				}
				if example.Accepted {
					ids := map[string]string{
						"base":        "lc_abcdefghijklmnop",
						"id-1":        "a",
						"id-64":       "AZaz09_-AZaz09_-AZaz09_-AZaz09_-AZaz09_-AZaz09_-AZaz09_-AZaz09_-",
						"bytes-65536": "lc_abcdefghijklmnop",
					}
					want := frozenInstallationRecord{Format: 2, Root: frozenRecordRoot, UID: frozenRecordUID, ID: ids[name]}
					checkFrozenInstallationRecord(t, data, id, want)
					t.Run("installed", func(t *testing.T) {
						checkInstalledFrozenRecord(t, data, want)
					})
				}
			case "journal":
				journal, err := decodeHandoffJournal(data)
				if (err == nil) != example.Accepted {
					t.Fatalf("F1 %s journal acceptance differs from the frozen example", example.Name)
				}
				if err != nil && !reflect.DeepEqual(journal, HandoffJournal{}) {
					t.Fatalf("F1 %s refused journal returned a nonzero value", example.Name)
				}
				if name == "rows-1024" && len(journal.Generations) != 1024 {
					t.Fatalf("F1 %s returned the wrong row count", example.Name)
				}
				if name == "base" || name == "states" {
					want := frozenJournalMeaning(name)
					checkFrozenJournal(t, journal, want)
					t.Run("installed", func(t *testing.T) {
						checkInstalledFrozenJournal(t, data, want)
					})
					t.Run("args-null", func(t *testing.T) {
						nullData := frozenNullArgs(t, name, data)
						journal, err := decodeHandoffJournal(nullData)
						if err != nil {
							t.Fatal("F1 frozen journal with null args was refused")
						}
						checkFrozenJournal(t, journal, want)
						t.Run("installed", func(t *testing.T) {
							checkInstalledFrozenJournal(t, nullData, want)
						})
					})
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

func checkFrozenInstallationRecord(t *testing.T, data []byte, id string, want frozenInstallationRecord) {
	t.Helper()
	var got frozenInstallationRecord
	if json.Unmarshal(data, &got) != nil || got != want {
		t.Fatal("F1 installation record fields differ from their frozen values")
	}
	if id != want.ID {
		t.Fatal("F1 installation record returned a different installation ID")
	}
}

func checkInstalledFrozenRecord(t *testing.T, data []byte, want frozenInstallationRecord) {
	t.Helper()
	root := newFrozenRecordInstallation(t)
	// Only the root and UID must agree with this installation. Keep every
	// other member as supplied by the example, including limit-size padding.
	unpadded := bytes.TrimRight(data, " ")
	rootJSON, err := json.Marshal(root)
	if err != nil {
		t.Fatal("F1 could not quote the fixture installation root")
	}
	uid := strconv.Itoa(os.Geteuid())
	installed := bytes.Replace(unpadded, []byte(strconv.Quote(want.Root)), rootJSON, 1)
	installed = bytes.Replace(installed, []byte(strconv.Quote(want.UID)), []byte(strconv.Quote(uid)), 1)
	if len(unpadded) < len(data) {
		installed = append(installed, bytes.Repeat([]byte(" "), len(data)-len(installed))...)
	}
	path := filepath.Join(root, installationMarker)
	if os.WriteFile(path, installed, 0600) != nil {
		t.Fatal("F1 could not write the fixture installation record")
	}
	want.Root, want.UID = root, uid
	var id string
	if err := readInstallation(root, func(readID string) error {
		id = readID
		return nil
	}); err != nil {
		t.Fatal("F1 installed record reader refused the accepted record")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("F1 could not read the fixture installation record")
	}
	checkFrozenInstallationRecord(t, raw, id, want)
}

func newFrozenRecordInstallation(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("NOT RUN: F1 installed record reader requires Linux or Darwin")
	}
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal("F1 could not resolve the fixture installation parent")
	}
	root := filepath.Join(parent, "cell")
	if err := CreateInstallation(t.Context(), root, "lc_abcdefghijklmnop"); err != nil {
		t.Fatalf("F1 could not create the fixture installation: %s", reasonOf(err))
	}
	return root
}

func checkInstalledFrozenJournal(t *testing.T, data []byte, want HandoffJournal) {
	t.Helper()
	root := newFrozenRecordInstallation(t)
	if os.WriteFile(filepath.Join(root, "payload", "handoff.json"), data, 0600) != nil {
		t.Fatal("F1 could not write the fixture journal")
	}
	journal, err := readHostJournal(root)
	if err != nil {
		t.Fatal("F1 installed journal reader refused the accepted journal")
	}
	checkFrozenJournal(t, journal, want)
}

func frozenNullArgs(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	type nullForm struct {
		replacements int
		length       int
		sha256       string
	}
	form := map[string]nullForm{
		"base":   {2, 1394, "23d7307608a8dd0ef43bad2023ef0522ddd23dc8524c51337603cfd38dfce5ae"},
		"states": {3, 3246, "e6b19ecd004ae3c86ecda03f08b95996b20141cb19c9f71e298586038a71047a"},
	}[name]
	array := []byte(`"args":[]`)
	if bytes.Count(data, array) != form.replacements {
		t.Fatal("F1 frozen journal changed its number of empty args arrays")
	}
	replaced := bytes.ReplaceAll(data, array, []byte(`"args":null`))
	if len(replaced) != form.length || digestBytes(replaced) != form.sha256 {
		t.Fatal("F1 frozen journal with null args differs from its frozen size or SHA-256")
	}
	return replaced
}

func frozenJournalMeaning(name string) HandoffJournal {
	const (
		first  = "stable-1-0123456789abcdef"
		second = "stable-2-0123456789abcdef"
		third  = "stable-3-0123456789abcdef"
		fourth = "stable-4-0123456789abcdef"
		fifth  = "stable-5-0123456789abcdef"
		sixth  = "stable-6-0123456789abcdef"
	)
	anchor := HandoffAnchor{
		Document:  "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		Installed: "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
	}
	activatedAt := time.Date(2026, time.June, 1, 0, 0, 0, 0, time.UTC)
	one := HandoffRecord{
		State: "superseded", Revision: 3, Predecessor: &HandoffPredecessor{}, StagingAnchor: anchor,
		Receipt: &ActivationReceipt{
			Version: 1, Generation: first, ActivatedAt: activatedAt,
			Host:     "/srv/cell/payload/stable-1-0123456789abcdef/service_host/service_host/witself-service-host",
			Identity: HostIdentity{Device: 1, Inode: 11, Size: 4, Digest: "1111111111111111111111111111111111111111111111111111111111111111"},
		},
	}
	two := HandoffRecord{
		State: "activated", Revision: 7, Predecessor: &HandoffPredecessor{Generation: first, Revision: 3}, StagingAnchor: anchor,
		Receipt: &ActivationReceipt{
			Version: 1, Generation: second, ActivatedAt: activatedAt,
			Host:     "/srv/cell/payload/stable-2-0123456789abcdef/service_host/service_host/witself-service-host",
			Identity: HostIdentity{Device: 1, Inode: 12, Size: 4, Digest: "2222222222222222222222222222222222222222222222222222222222222222"},
		},
	}
	if name == "base" {
		return HandoffJournal{Version: 2, Revision: 7, Generations: map[string]HandoffRecord{first: one, second: two}}
	}
	one.State, two.State = "retired", "superseded"
	fourthBinding := "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	sixthBinding := "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	return HandoffJournal{Version: 2, Revision: 20, Generations: map[string]HandoffRecord{
		first:  one,
		second: two,
		third: {
			State: "activated", Revision: 12, Predecessor: &HandoffPredecessor{Generation: second, Revision: 7}, StagingAnchor: anchor,
			Receipt: &ActivationReceipt{
				Version: 1, Generation: third, ActivatedAt: activatedAt,
				Host:     "/srv/cell/payload/stable-3-0123456789abcdef/service_host/service_host/witself-service-host",
				Identity: HostIdentity{Device: 1, Inode: 13, Size: 4, Digest: "3333333333333333333333333333333333333333333333333333333333333333"},
			},
		},
		fourth: {
			State: "faulted", Predecessor: &HandoffPredecessor{Generation: third, Revision: 12}, StagingAnchor: anchor,
			UpdateBinding: &fourthBinding,
		},
		fifth: {State: "staged", StagingAnchor: anchor},
		sixth: {
			State: "activating", Predecessor: &HandoffPredecessor{Generation: third, Revision: 12}, StagingAnchor: anchor,
			UpdateBinding: &sixthBinding,
		},
	}}
}

func checkFrozenJournal(t *testing.T, got, want HandoffJournal) {
	t.Helper()
	if got.Version != want.Version || got.Revision != want.Revision || len(got.Generations) != len(want.Generations) {
		t.Fatal("F1 journal version, revision or row count differs from its frozen value")
	}
	for name, wantRow := range want.Generations {
		gotRow, ok := got.Generations[name]
		if !ok {
			t.Fatalf("F1 journal omitted frozen generation %s", name)
		}
		if gotRow.Receipt != nil {
			if len(gotRow.Receipt.Args) != 0 {
				t.Fatalf("F1 journal receipt for %s has arguments", name)
			}
			receipt := *gotRow.Receipt
			receipt.Args = nil
			gotRow.Receipt = &receipt
		}
		if !reflect.DeepEqual(gotRow, wantRow) {
			t.Fatalf("F1 journal row for %s differs from its frozen value", name)
		}
	}
}

func TestFrozenActivationWritesNullArgs(t *testing.T) {
	root, generation, clock := payloadFixture(t)
	if _, _, err := Activate(t.Context(), root, generation.Name, clock); err != nil {
		t.Fatal("F1 fixture activation was refused")
	}
	raw, err := os.ReadFile(filepath.Join(root, "payload", "handoff.json"))
	if err != nil {
		t.Fatal("F1 could not read the journal written by Activate")
	}
	var written struct {
		Generations map[string]struct {
			Receipt struct {
				Args json.RawMessage `json:"args"`
			} `json:"receipt"`
		} `json:"generations"`
	}
	if json.Unmarshal(raw, &written) != nil || string(written.Generations[generation.Name].Receipt.Args) != "null" {
		t.Fatal("F1 Activate must write null for a host receipt with no arguments")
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
