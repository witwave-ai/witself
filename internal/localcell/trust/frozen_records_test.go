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
					if name == "base" {
						t.Run("device-inode-max", func(t *testing.T) {
							data := bytes.Replace(data, []byte(`"device":1,"inode":12`),
								[]byte(`"device":18446744073709551615,"inode":18446744073709551615`), 1)
							if digestBytes(data) != "674ccafad7965f043333639107ca32b5fd018b0d98c32a8290fd4440a5d86043" {
								t.Fatal("F1 frozen journal with maximum device and inode differs from its frozen SHA-256")
							}
							journal, err := decodeHandoffJournal(data)
							if err != nil {
								t.Fatal("F1 frozen journal with maximum device and inode was refused")
							}
							want := frozenJournalMeaning("base")
							receipt := want.Generations["stable-2-0123456789abcdef"].Receipt
							receipt.Identity.Device, receipt.Identity.Inode = ^uint64(0), ^uint64(0)
							checkFrozenJournal(t, journal, want)
							t.Run("installed", func(t *testing.T) {
								checkInstalledFrozenJournal(t, data, want)
							})
						})
					}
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
	checkFrozenJournal(t, journal.journal, want)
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

// These bytes were captured from InstallGeneration after activating the
// positive built-dist fixture as UID 1000. Keep them independent of the writers.
const (
	frozenManifestDigest    = "2aa3faeb369ea41c6eea9609d52ed0be352c1dbb44cd68908c0c065ed437fd44"
	frozenEnvelopeDigest    = "22d7baf794a1844c71fd6ca144f815f9e69170eee0de62f79169a0e50b598151"
	frozenDelegationDigest  = "9277b10d3164c6c1a7537e559c65912eaad7a4f16d5c0305137c4f0af7317cae"
	frozenRootKeyID         = "67fb196d0f7b25ad22d9016330bcaf538fa8c34dff292208ce7c7a03ba43735c"
	frozenRootSPKI          = "MIIBojANBgkqhkiG9w0BAQEFAAOCAY8AMIIBigKCAYEA5qnjrMPOTs2ONIX2GB2BXuvcQhbIxOXdbLZMm9/tT3oHiEzKWRyp8Uu7eicOlpsh+selpvsmcGsECiPeo5MTnRKOccDml3HKzGaqWQ+X1ubxDOxa0P7njR7+O0W3JFFhU0Er85acRryU7oP8av3yNCX0tbblTQ5fnyW8lLywfuNnK+zXn1ge9uVBog+7d8CPHWyv0r303pEJbXnYoUu60zNvynaKuEjZpj7HHYv4VgTws6jZkW2DOidBtqp0M/e89Rg3BYwgg9LCZ0zql+QQAcnS0j5NqqQrewadEDlA1hk017DY0sg33L2dKW1VcFOfNVF2ghJHjGccQBni04bMqhINxjHurvzab89Msof5gtHo0Pf6KDtwKY6ZajOFognAMqifoctc8s1PpHSvkD4Xr2ZmCyEa6rR8E6gOqXkg6YlLi5NNeLyVye22MfeRf3mI+j+ar2afwyK8GecszJtocdPucsGEJMroUR3231x/vi8JjdzpoGAxhkU0yYdLvCYFAgMBAAE="
	frozenDelegatedKey1ID   = "57b97dafb80a61bdcb153151f865b40e5ab8b8d227d3b082936cc9e1018910df"
	frozenDelegatedKey1SPKI = "MIIBojANBgkqhkiG9w0BAQEFAAOCAY8AMIIBigKCAYEAwjTcorn5NfAIX3ThK7lT1V6bbumB0E7Ak6VopfGY0jNNvuhnn22vMYDjQgWbgJUjPTu4zlommbG8z9lEYNlOE5dByi9t0zm4ZFx7pzoSKbMTWojSAfqPTD1bQLmO8GCwMggX8+xW5g/2uktHRp563rbqTsw9HO0n/9hxvRBhxDU3kCom6PtZnZ/D8PGgbOdgp5xB2x5Yc5/xU41k8xPzWXo0cz+W0YmXCitivlXKklqP6Fc1FZuNkXbcEqSi0LsukPWV0IYAR1HO3xYTetdTNtBTqUd8v6k66ITaX85Cf2f9HBSjsSck93WaCA6EhSioN9CiArNQnQUox8Qri7nZxs1ZokoGB/5o+ZnZeBhx8+Sul6/+QQEU4woWDeJc5ARBDiqQxHIS+8nOuuhANoOmV3FMyOOLK1jxlOb1In03uxWJYGldMFtt2HYsfoF1q9QgcL3Vxlj39f9QV58DLFNjVDFHozLz1tHL6dnFzk1UyBSlGRkGRM9cHqcp+Hv1s6kHAgMBAAE="
	frozenDelegatedKey2ID   = "78f0b682010a64738b5ea452b4c2317b589e97fb1fdfb967a43fa7b054a44c84"
	frozenDelegatedKey2SPKI = "MIIBojANBgkqhkiG9w0BAQEFAAOCAY8AMIIBigKCAYEAvZK8lgrUY9Dj6s6Mve7ZBQhfuYj1WHxAxB4Dw5/wGfQfJuCtelKhkZLj1smem4CAsd+h+RVBJy01bkVTGKHuXssitVs9rYWIGBi7lKpXghgDU/io22LKQ4dpkwiwFfzbA84Pt2+AmC5joVTK0hsWDyq1SJyvONNdd1NNSRNZqWfVbIVq6T+D5vhaNE62+w5OqtgLKgTAAp3cipUmjlexgJyW3nyFuYDXR7yDpK/pbRYBWK63gP7OtaoZTI+N9xofOIOhC5IWW85uP+L6rZWA4xao4Wy1oODg7jrLvEwORz87EtS9RyfdEyNOFEnUSKIaH85BvbTS/ouBf+XltQFxtBrTOt5nM+UQ4iJqoA2MS6Pg5BQjlS3BWpdAfmoLV8Du4cLFeNXHHcP6ACkp+RXl9SgNPW5+8pDXMWE+N7LNIK0z6RpD9at77FSMPq45kgMHPdN4115l+WIFHLQV4lRrF/tNNWFRFkrASXW50r2d0iAjxk0I8KMeOEKhCMO4VCuXAgMBAAE="
	frozenDelegatedKey3ID   = "159fa708a0d0a23dc947cf9ee8e0e80efa0516c4ddfeaaa9839e7b438a950566"
	frozenDelegatedKey3SPKI = "MIIBojANBgkqhkiG9w0BAQEFAAOCAY8AMIIBigKCAYEArXGP56ubJRTbs2SX9vcVWrZHfB9GsXNP75Lx4azO7ETOI0yJkVKLXBSF2qhSz6x/AV8q5HWjwRLnT+AYCAEi9mdRF1ERb2yKUrIQAof1m+S0z8h8IOU8jdFALwxYu8Rc8XWVhWtcO/G3TeiiaEmyafK6rTc3lhrJR3Bm5AcmlBOC3guy7K7xsUsWRkeeg3KySK96sS6Ol7nFRBv/wbGXfvun5WRHuIjDhMrO5mQSNMDYJkop+fPa401Zo/A0YH5dfZAHnvF9YzM0xbZha2BvqmDvhFwERvn7FwrzX3J4dkryR9eGglZGlMaFyKA0p5/C4Tr8G+UFjQ9HH4mclY0zu6rn56TtKEFRfAiurmjWq5cBm4U42I9JNv/TEFyyjD3sB46mwJi5BW18eE++fczOGxsJPHBBZRnmYrI+UOQri8Tg0qOQb2h1K0WfCUlw/c0MT/R2S6rh3ET+e4tj3VOs5gKYLxfHueAFpkGtRWEWNanRYNIaz6hjAGP0SLHpKywjAgMBAAE="

	frozenChannelReceipt = `{` +
		`"channel":"unmanaged",` +
		`"owned_paths":[],` +
		`"installing_identity":"1000",` +
		`"declared_at":"2026-06-01T00:00:00Z",` +
		`"revision":1,` +
		`"component_set":{` +
		`"manifest_digest":"` + frozenManifestDigest + `",` +
		`"channel":"stable",` +
		`"sequence":1,` +
		`"tag":"v1.2.3"` +
		`}` +
		`}`
	frozenChannelReceiptSHA256        = "fdfbea44e75a63dbb3ab064a0f44c416eebdb90ae79303a15509528bb8e7bbd7"
	frozenChannelReceiptUnknownSHA256 = "8f852840df814c06abd5739e87264656ea354fe6aaf800737bc446eea9c8b978"

	frozenTrustState = `{` +
		`"format_version":1,` +
		`"initial_root_id":"` + frozenRootKeyID + `",` +
		`"root_sequence":1,` +
		`"root":{` +
		`"key_id":"` + frozenRootKeyID + `",` +
		`"spki":"` + frozenRootSPKI + `"` +
		`},` +
		`"root_history":[` +
		`"` + frozenRootKeyID + `"` +
		`],` +
		`"delegation_sequence":1,` +
		`"delegation_digest":"` + frozenDelegationDigest + `",` +
		`"delegation":{` +
		`"format_version":1,` +
		`"critical":[` +
		`"kind",` +
		`"keys"` +
		`],` +
		`"kind":"delegation",` +
		`"root_sequence":1,` +
		`"delegation_sequence":1,` +
		`"issued_at":"2026-01-01T00:00:00Z",` +
		`"expires_at":"2030-01-01T00:00:00Z",` +
		`"keys":[` +
		`{` +
		`"key_id":"` + frozenDelegatedKey1ID + `",` +
		`"spki":"` + frozenDelegatedKey1SPKI + `"` +
		`},` +
		`{` +
		`"key_id":"` + frozenDelegatedKey2ID + `",` +
		`"spki":"` + frozenDelegatedKey2SPKI + `"` +
		`},` +
		`{` +
		`"key_id":"` + frozenDelegatedKey3ID + `",` +
		`"spki":"` + frozenDelegatedKey3SPKI + `"` +
		`}` +
		`],` +
		`"revoked_key_ids":[]` +
		`},` +
		`"releases":{` +
		`"stable":{` +
		`"sequence":1,` +
		`"tag":"v1.2.3",` +
		`"digest":"` + frozenManifestDigest + `",` +
		`"allowed_targets":null` +
		`}` +
		`},` +
		`"installed":{` +
		`"` + frozenManifestDigest + `":{` +
		`"envelope_digest":"` + frozenEnvelopeDigest + `",` +
		`"key_id":"` + frozenDelegatedKey1ID + `",` +
		`"root_sequence":1,` +
		`"delegation_sequence":1,` +
		`"release_sequence":1,` +
		`"release_tag":"v1.2.3",` +
		`"os":"linux",` +
		`"arch":"amd64",` +
		`"issued_at":"2026-01-01T00:00:00Z",` +
		`"expires_at":"2030-01-01T00:00:00Z"` +
		`}` +
		`}` +
		`}`
	frozenTrustStateSHA256        = "199fa41a7ba7b4902cfbc12bb92d4cd5094c6a35f98663e2aecc63fa5b7d633b"
	frozenTrustStateUnknownSHA256 = "4c80c4d01173c4a2576a74fa93644412d1a27b5e5e2ac44aba221a8c079786ae"
)

func TestFrozenHostStartRecords(t *testing.T) {
	t.Run("channel-receipt", func(t *testing.T) {
		want := ChannelReceipt{
			Channel: "unmanaged", OwnedPaths: []string{}, InstallingIdentity: "1000",
			DeclaredAt: time.Date(2026, time.June, 1, 0, 0, 0, 0, time.UTC), Revision: 1,
			ComponentSet: &ComponentSetIdentity{ManifestDigest: frozenManifestDigest, Channel: "stable", Sequence: 1, Tag: "v1.2.3"},
		}
		checkFrozenHostStartRecord(t, filepath.Join("channel", "receipt.json"),
			frozenChannelReceipt, frozenChannelReceiptSHA256, frozenChannelReceiptUnknownSHA256, ReadChannelReceipt, want)
	})
	t.Run("trust-state", func(t *testing.T) {
		const issuedAt, expiresAt = "2026-01-01T00:00:00Z", "2030-01-01T00:00:00Z"
		want := StateSnapshot{
			FormatVersion: 1, InitialRootID: frozenRootKeyID, RootSequence: 1,
			Root: PublicKey{KeyID: frozenRootKeyID, SPKI: frozenRootSPKI}, RootHistory: []string{frozenRootKeyID},
			DelegationSequence: 1, DelegationDigest: frozenDelegationDigest,
			Delegation: &Delegation{
				FormatVersion: 1, Critical: []string{"kind", "keys"}, Kind: "delegation",
				RootSequence: 1, DelegationSequence: 1, IssuedAt: issuedAt, ExpiresAt: expiresAt,
				Keys: []PublicKey{
					{KeyID: frozenDelegatedKey1ID, SPKI: frozenDelegatedKey1SPKI},
					{KeyID: frozenDelegatedKey2ID, SPKI: frozenDelegatedKey2SPKI},
					{KeyID: frozenDelegatedKey3ID, SPKI: frozenDelegatedKey3SPKI},
				},
				RevokedKeyIDs: []string{},
			},
			Releases: map[string]ReleaseRecord{
				"stable": {Sequence: 1, Tag: "v1.2.3", Digest: frozenManifestDigest},
			},
			Installed: map[string]InstalledRecord{
				frozenManifestDigest: {
					EnvelopeDigest: frozenEnvelopeDigest, KeyID: frozenDelegatedKey1ID,
					RootSequence: 1, DelegationSequence: 1, ReleaseSequence: 1, ReleaseTag: "v1.2.3",
					OS: "linux", Arch: "amd64", IssuedAt: issuedAt, ExpiresAt: expiresAt,
				},
			},
		}
		checkFrozenHostStartRecord(t, filepath.Join("trust", "trust-state.json"),
			frozenTrustState, frozenTrustStateSHA256, frozenTrustStateUnknownSHA256, ReadInstallationTrust, want)
	})
}

func checkFrozenHostStartRecord[T any](t *testing.T, name, fixture, sha256, unknownSHA256 string, read func(string) (T, error), want T) {
	t.Helper()
	write := func(t *testing.T, record, digest string) string {
		t.Helper()
		data := []byte(record)
		if digestBytes(data) != digest {
			t.Fatal("F1 host-start record differs from its frozen SHA-256")
		}
		root := newFrozenRecordInstallation(t)
		if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
			t.Fatal("F1 could not write the fixture host-start record")
		}
		return root
	}
	t.Run("accepted", func(t *testing.T) {
		root := write(t, fixture, sha256)
		got, err := read(root)
		if err != nil {
			t.Fatalf("F1 frozen host-start record was refused: %s", reasonOf(err))
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatal("F1 host-start record values differ from the frozen bytes")
		}
	})
	t.Run("unknown-member", func(t *testing.T) {
		record := strings.TrimSuffix(fixture, "}") + `,"unknown_member":true}`
		root := write(t, record, unknownSHA256)
		got, err := read(root)
		var zero T
		if err != ReasonStateInvalid || !reflect.DeepEqual(got, zero) {
			t.Fatalf("F1 frozen host-start record with an unknown member must return state_invalid and a zero value, got reason %q", reasonOf(err))
		}
	})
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
