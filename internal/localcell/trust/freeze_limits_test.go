package trust

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// These rows pin the limits a released host applies when it reads a later release's records.
// They use files on disk so a change to a storage guard or a decoder can change the observed outcome.
func TestFreezeLimits(t *testing.T) {
	for _, tc := range []struct {
		name string
		test func(*testing.T)
	}{
		{"02", freezeHandoffLimits},
		{"03", freezeActivationReceipt},
		{"04", freezeGenerationName},
		{"05", freezeHostFileSize},
		{"06", freezeTrustHistory},
		{"07", freezeGenerationMetadata},
		{"08", freezeChannelReceipt},
		{"19", freezeInstallationStructure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
				t.Skip("installed trust record and host readers require Unix private installation storage")
			}
			tc.test(t)
		})
	}
}

const freezeTrustRecordBytes = 8 << 20

func freezeInstall(t *testing.T) string {
	t.Helper()
	root := channelTestRoot(t)
	createTestInstallation(t, root)
	return root
}

func freezeWriteRecord(t *testing.T, root, name string, raw []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), raw, 0600); err != nil {
		t.Fatal("write private record fixture:", err)
	}
}

func freezePad(t *testing.T, raw []byte, size int) []byte {
	t.Helper()
	if len(raw) > size {
		t.Fatal("fixture already larger than target size")
	}
	return append(bytes.Clone(raw), bytes.Repeat([]byte(" "), size-len(raw))...)
}

func freezeRequireReason(t *testing.T, err error, want Reason) {
	t.Helper()
	if want == "" {
		if err != nil {
			t.Fatalf("reason = %q, want acceptance", reasonOf(err))
		}
		return
	}
	if got := reasonOf(err); got != want {
		t.Fatalf("reason = %q, want %q", got, want)
	}
}

func freezeStagedJournal(t *testing.T, names []string) []byte {
	t.Helper()
	row := json.RawMessage(handoffV2TestJSON(t, map[string]any{
		"state": "staged", "receipt": nil, "activation_revision": 0, "predecessor": nil, "update_binding": nil,
		"staging_anchor": map[string]string{"document": strings.Repeat("d", 64), "installed": strings.Repeat("e", 64)},
	}))
	rows := make(map[string]json.RawMessage, len(names))
	for _, name := range names {
		rows[name] = row
	}
	return handoffV2TestJSON(t, map[string]any{"version": 2, "revision": 1, "generations": rows})
}

func freezeHandoffLimits(t *testing.T) {
	root := freezeInstall(t)
	const handoff = "payload/handoff.json"
	for _, tc := range []struct {
		name string
		size int
		want Reason
	}{
		{"bytes-at-limit", freezeTrustRecordBytes, ""},
		{"bytes-over-limit", freezeTrustRecordBytes + 1, ReasonStateIO},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := handoffV2TestDocument(t, handoffV2TestJournal())
			freezeWriteRecord(t, root, handoff, freezePad(t, base, tc.size))
			got, err := readHostJournal(root)
			freezeRequireReason(t, err, tc.want)
			if tc.want == "" && (got.journal.Version != 2 || len(got.journal.Generations) != 1) {
				t.Fatal("read lost the version or generation row")
			}
		})
	}
	for _, tc := range []struct {
		count int
		want  Reason
	}{
		{1024, ""},
		{1025, ReasonStateInvalid},
	} {
		t.Run(fmt.Sprintf("rows-%d", tc.count), func(t *testing.T) {
			names := make([]string, tc.count)
			for i := range names {
				names[i] = fmt.Sprintf("stable-%d-abcdef0123456789", i+1)
			}
			freezeWriteRecord(t, root, handoff, freezeStagedJournal(t, names))
			got, err := readHostJournal(root)
			freezeRequireReason(t, err, tc.want)
			if tc.want == "" && len(got.journal.Generations) != tc.count {
				t.Fatalf("read %d rows, want %d", len(got.journal.Generations), tc.count)
			}
		})
	}
	for _, size := range []int{4096, 4097} {
		t.Run(fmt.Sprintf("local-text-%d", size), func(t *testing.T) {
			j := handoffV2TestJournal()
			j.generations[handoffV2TestName].receipt.Host = strings.Repeat("x", size)
			freezeWriteRecord(t, root, handoff, handoffV2TestDocument(t, j))
			got, err := readHostJournal(root)
			freezeRequireReason(t, err, "")
			if receipt := got.journal.Generations[handoffV2TestName].Receipt; receipt == nil || len(receipt.Host) != size {
				t.Fatal("read lost receipt text")
			}
		})
	}
	for _, tc := range []struct {
		depth int
		want  Reason
	}{
		{64, ""},
		{65, ReasonStateInvalid},
	} {
		t.Run(fmt.Sprintf("local-depth-%d", tc.depth), func(t *testing.T) {
			nested := strings.Repeat("[", tc.depth-4) + "null" + strings.Repeat("]", tc.depth-4)
			raw := handoffV2TestDocument(t, handoffV2TestJournal())
			raw = bytes.Replace(raw, []byte(`"args":null`), []byte(`"args":`+nested), 1)
			// No valid receipt field can contain arrays nested this far.
			freezeRequireReason(t, localJSONProfile(raw), tc.want)
			freezeWriteRecord(t, root, handoff, raw)
			_, err := readHostJournal(root)
			freezeRequireReason(t, err, ReasonStateInvalid)
		})
	}
	t.Run("signed-profile", freezeSignedProfile)
}

func freezeSignedProfile(t *testing.T) {
	f := activatedHostStartFixture(t)
	record := filepath.Join("payload", f.generation.Name, "generation.json")
	for _, tc := range []struct {
		name, member string
		want         Reason
	}{
		{"depth-at-limit", `"boundary":` + strings.Repeat("[", 7) + "0" + strings.Repeat("]", 7), ReasonNotInstalled},
		{"depth-over-limit", `"boundary":` + strings.Repeat("[", 8) + "0" + strings.Repeat("]", 8), ReasonProfileViolation},
		{"text-at-limit", `"boundary":"` + strings.Repeat("x", 4096) + `"`, ReasonNotInstalled},
		{"text-over-limit", `"boundary":"` + strings.Repeat("x", 4097) + `"`, ReasonProfileViolation},
		{"key-at-limit", `"` + strings.Repeat("x", 4096) + `":0`, ReasonNotInstalled},
		{"key-over-limit", `"` + strings.Repeat("x", 4097) + `":0`, ReasonProfileViolation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := f.generation
			// An unknown top-level noncritical member reaches the signed profile.
			// Its new bytes are uncommitted, so a successful parse reaches not_installed.
			doc := bytes.TrimSpace(g.Document)
			if len(doc) == 0 || doc[len(doc)-1] != '}' {
				t.Fatal("fixture document is not a JSON object")
			}
			g.Document = append(bytes.Clone(doc[:len(doc)-1]), []byte(","+tc.member+"}")...)
			freezeWriteRecord(t, f.root, record, handoffV2TestJSON(t, g))
			_, err := LoadGeneration(f.root, g.Name)
			freezeRequireReason(t, err, tc.want)
		})
	}
}

func freezeActivationReceipt(t *testing.T) {
	root, previous, active := handoffSupersededFixture(t)
	activeStart := hostStartFixtureFor(root, active)
	previousStart := hostStartFixtureFor(root, previous)
	previousImage, err := readLoadedHost(previousStart.host)
	freezeRequireReason(t, err, "")
	const handoff = "payload/handoff.json"
	base, err := os.ReadFile(filepath.Join(root, handoff))
	if err != nil {
		t.Fatal("read activation receipt fixture:", err)
	}
	for _, tc := range []struct {
		name     string
		args     []string
		host     string
		accepted bool
	}{
		{"args-null", nil, activeStart.host, true},
		{"args-empty", []string{}, activeStart.host, true},
		{"args-one", []string{"start"}, activeStart.host, false},
		{"other-generation", nil, previousStart.host, false},
		{"unclean-path", nil, filepath.Dir(activeStart.host) + string(filepath.Separator) + "." + string(filepath.Separator) + filepath.Base(activeStart.host), false},
		{"relative-path", nil, filepath.Base(activeStart.host), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := handoffV2TestEdit(t, base, []string{"generations", active.Name, "receipt"}, func(fields map[string]json.RawMessage) []byte {
				fields["args"] = handoffV2TestJSON(t, tc.args)
				fields["host"] = handoffV2TestJSON(t, tc.host)
				return handoffV2TestJSON(t, fields)
			})
			freezeWriteRecord(t, root, handoff, raw)

			for _, r := range []struct {
				name string
				read func() (HostStart, error)
				want Reason
			}{
				{"current", func() (HostStart, error) {
					return ObserveHostStart(t.Context(), root, active.Name, activeStart.host)
				}, ReasonPayloadIdentity},
				{"handover", func() (HostStart, error) {
					return observeRunningHost(t.Context(), root, previous.Name, previousStart.host, false, func() (HostIdentity, error) {
						return previousImage, nil
					})
				}, ReasonHandoverFailed},
			} {
				t.Run(r.name, func(t *testing.T) {
					got, err := r.read()
					if !tc.accepted {
						freezeRequireReason(t, err, r.want)
						if !reflect.DeepEqual(got, HostStart{}) {
							t.Fatal("refusal returned a start decision")
						}
						return
					}
					freezeRequireReason(t, err, "")
					if r.name == "handover" && got.Handover != activeStart.host {
						t.Fatal("handover did not select the active host")
					}
					if r.name == "current" && got.Generation.Name != active.Name {
						t.Fatal("start did not select the active generation")
					}
				})
			}
		})
	}
}

func freezeGenerationName(t *testing.T) {
	root := freezeInstall(t)
	const suffix = "abcdef0123456789"
	for _, tc := range []struct {
		label, sequence, digest string
		want                    Reason
	}{
		{"sequence-zero", "0", suffix, ReasonStateInvalid},
		{"sequence-one", "1", suffix, ""},
		{"uint64-max", "18446744073709551615", suffix, ""},
		{"uint64-max-plus-one", "18446744073709551616", suffix, ""},
		{"twenty-digits", "99999999999999999999", suffix, ""},
		{"twenty-one-digits", "100000000000000000000", suffix, ReasonStateInvalid},
		{"leading-zero", "01", suffix, ReasonStateInvalid},
		{"hex-fifteen", "1", "abcdef012345678", ReasonStateInvalid},
		{"hex-sixteen", "1", suffix, ""},
		{"hex-seventeen", "1", suffix + "0", ReasonStateInvalid},
		{"uppercase", "1", "Abcdef0123456789", ReasonStateInvalid},
	} {
		t.Run(tc.label, func(t *testing.T) {
			name := "stable-" + tc.sequence + "-" + tc.digest
			freezeWriteRecord(t, root, "payload/handoff.json", freezeStagedJournal(t, []string{name}))
			got, err := readHostJournal(root)
			freezeRequireReason(t, err, tc.want)
			if tc.want == "" && got.journal.Generations[name].State != "staged" {
				t.Fatal("read lost the generation row")
			}
		})
	}
}

func freezeHostFileSize(t *testing.T) {
	const hostBytes int64 = 2 << 30
	for _, r := range []struct {
		name string
		read func(string) (HostIdentity, error)
	}{
		{"loaded", readLoadedHost},
		{"on-disk", readHostIdentity},
	} {
		for _, tc := range []struct {
			name string
			size int64
			want Reason
		}{
			{"at-limit", hostBytes, ""},
			{"over-limit", hostBytes + 1, ReasonPayloadIdentity},
		} {
			t.Run(r.name+"/"+tc.name, func(t *testing.T) {
				name := filepath.Join(channelTestRoot(t), "host")
				f, err := os.Create(name)
				if err != nil {
					t.Fatal("create sparse host:", err)
				}
				sizeErr, closeErr := f.Truncate(tc.size), f.Close()
				if sizeErr != nil || closeErr != nil {
					t.Fatal("size and close sparse host:", sizeErr, closeErr)
				}
				got, err := r.read(name)
				freezeRequireReason(t, err, tc.want)
				if tc.want == "" && (got.Size != tc.size || !digestPattern.MatchString(got.Digest)) {
					t.Fatal("read did not return a digest for the full host")
				}
				if tc.want != "" && got != (HostIdentity{}) {
					t.Fatal("refusal returned a host identity")
				}
			})
		}
	}
}

func freezeTrustHistory(t *testing.T) {
	root := freezeInstall(t)
	freezeWriteRecord(t, root, "payload/handoff.json", handoffV2TestDocument(t, handoffV2TestJournal()))
	const name = "trust/trust-state.json"
	raw, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatal("read trust history fixture:", err)
	}
	for _, tc := range []struct {
		name string
		data []byte
		want Reason
	}{
		{"bytes-at-limit", freezePad(t, raw, freezeTrustRecordBytes), ""},
		{"bytes-over-limit", freezePad(t, raw, freezeTrustRecordBytes+1), ReasonStateIO},
		{"version-one", raw, ""},
		{"version-two", bytes.Replace(raw, []byte(`"format_version":1`), []byte(`"format_version":2`), 1), ReasonStateInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			freezeWriteRecord(t, root, name, tc.data)
			records, err := readHostStartRecords(root, handoffV2TestName, ReadChannelReceipt, false)
			freezeRequireReason(t, err, tc.want)
			if tc.want == "" && records.state.FormatVersion != 1 {
				t.Fatal("disk reader did not return the original trust history format")
			}
			want := tc.want
			if want == "" {
				// A valid history lets the outer start reach the missing generation.
				want = ReasonGenerationInvalid
			}
			_, err = ObserveHostStart(t.Context(), root, handoffV2TestName, "")
			freezeRequireReason(t, err, want)
		})
	}
}

func freezeGenerationMetadata(t *testing.T) {
	f := activatedHostStartFixture(t)
	name := filepath.Join("payload", f.generation.Name, "generation.json")
	raw := handoffV2TestJSON(t, f.generation)
	for _, tc := range []struct {
		name string
		size int
		want Reason
	}{
		{"bytes-at-limit", freezeTrustRecordBytes, ""},
		{"bytes-over-limit", freezeTrustRecordBytes + 1, ReasonStateIO},
	} {
		t.Run(tc.name, func(t *testing.T) {
			freezeWriteRecord(t, f.root, name, freezePad(t, raw, tc.size))
			got, err := LoadGeneration(f.root, f.generation.Name)
			freezeRequireReason(t, err, tc.want)
			if tc.want == "" && got.Name != f.generation.Name {
				t.Fatal("read did not return the stored generation")
			}
		})
	}
	for _, tc := range []struct {
		count       int
		parseWant   Reason
		extractWant error
	}{
		{4096, "", nil},
		{4097, ReasonInventory, ExtractInvalidInventory},
	} {
		t.Run(fmt.Sprintf("inventory-%d", tc.count), func(t *testing.T) {
			set := verifierFixtureSet()
			c := &set.Platforms[0].Components[0]
			entry := c.Inventory[0]
			entry.Size = 0
			for i := 1; i < tc.count; i++ {
				entry.Path = fmt.Sprintf("app-%d", i)
				c.Inventory = append(c.Inventory, entry)
				c.Ownership.PrivatePayloadPaths = append(c.Ownership.PrivatePayloadPaths, entry.Path)
			}

			g := f.generation
			g.Document = handoffV2TestJSON(t, set)
			freezeWriteRecord(t, f.root, name, handoffV2TestJSON(t, g))
			_, err := LoadGeneration(f.root, g.Name)
			freezeRequireReason(t, err, ReasonGenerationInvalid)

			// The entry digests alone fill the signed document budget at this count.
			// JSON overhead puts the list beyond the byte cap.
			freezeRequireReason(t, ValidateComponent(*c), tc.parseWant)
			entries, _, err := inventoryMap(*c)
			if err != tc.extractWant {
				t.Fatalf("inventory reader returned %v, want %v", err, tc.extractWant)
			}
			if tc.extractWant == nil && len(entries) != tc.count {
				t.Fatalf("read %d entries, want %d", len(entries), tc.count)
			}
		})
	}
}

func freezeChannelReceipt(t *testing.T) {
	for _, tc := range []struct {
		count int
		want  Reason
	}{
		{64, ""},
		{65, ReasonChannelReceiptInvalid},
	} {
		t.Run(fmt.Sprintf("paths-%d", tc.count), func(t *testing.T) {
			root := freezeInstall(t)
			receipt := channelTestReceipt(root, "shell")
			receipt.OwnedPaths = nil
			for i := range tc.count {
				receipt.OwnedPaths = append(receipt.OwnedPaths, filepath.Join(root, fmt.Sprintf("owned-%d", i)))
			}
			freezeWriteRecord(t, root, "channel/receipt.json", handoffV2TestJSON(t, receipt))
			got, err := ReadChannelReceipt(root)
			freezeRequireReason(t, err, tc.want)
			if tc.want == "" && !reflect.DeepEqual(got, receipt) {
				t.Fatal("read changed the declaration")
			}
		})
	}
	for _, tc := range []struct {
		name   string
		setup  func(*testing.T) string
		remove bool
		want   Reason
	}{
		{"never-declared", channelTestRoot, false, ""},
		{"installed-undeclared", freezeInstall, false, ""},
		{"installed-file-missing", freezeInstall, true, ReasonInstallationInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := tc.setup(t)
			if tc.remove {
				if err := os.Remove(filepath.Join(root, "channel", "receipt.json")); err != nil {
					t.Fatal("remove receipt fixture:", err)
				}
			}
			got, err := ReadChannelReceipt(root)
			freezeRequireReason(t, err, tc.want)
			if tc.want == "" && !reflect.DeepEqual(got, ChannelReceipt{Channel: "unmanaged"}) {
				t.Fatal("absent declaration did not return the unmanaged receipt")
			}
		})
	}
}

func freezeInstallationStructure(t *testing.T) {
	root := channelTestRoot(t)
	for _, dir := range []string{"payload", "trust", "channel"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal("create installation fixture directory:", err)
		}
	}
	records, err := InitialInstallationRecords()
	freezeRequireReason(t, err, "")
	for name, raw := range map[string][]byte{
		".witself-installation.json": handoffV2TestJSON(t, map[string]any{
			"format": 2, "root": root, "uid": strconv.Itoa(os.Geteuid()), "installation_id": "test-installation",
		}),
		"payload/handoff.json": records.Journal, "trust/trust-state.json": records.State, "channel/receipt.json": records.Receipt,
		"payload/.handoff.lock": nil, "trust/.trust-state.lock": nil, "channel/.channel-receipt.lock": nil, ".service-host.lock": nil,
	} {
		freezeWriteRecord(t, root, name, raw)
	}
	for _, name := range []string{
		".witself-installation.json", "payload/handoff.json", "trust/trust-state.json", "channel/receipt.json",
		"payload/.handoff.lock", "trust/.trust-state.lock", "channel/.channel-receipt.lock", ".service-host.lock",
	} {
		path := filepath.Join(root, name)
		original, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("read installation fixture:", err)
		}
		for _, tc := range []struct {
			name   string
			change func(string) error
			want   Reason
		}{
			{"private-one-link", func(path string) error { return os.Chmod(path, 0600) }, ""},
			{"group-readable", func(path string) error { return os.Chmod(path, 0640) }, ReasonInstallationInvalid},
			{"two-links", func(path string) error { return os.Link(path, path+".other") }, ReasonInstallationInvalid},
			{"symlink", func(path string) error {
				other := path + ".other"
				if err := os.Rename(path, other); err != nil {
					return err
				}
				return os.Symlink(other, path)
			}, ReasonInstallationInvalid},
			{"directory", func(path string) error {
				if err := os.Remove(path); err != nil {
					return err
				}
				return os.Mkdir(path, 0700)
			}, ReasonInstallationInvalid},
			{"missing", os.Remove, ReasonInstallationInvalid},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				t.Cleanup(func() {
					for _, file := range []string{path, path + ".other"} {
						if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
							t.Fatal("clear installation fixture:", err)
						}
					}
					freezeWriteRecord(t, root, name, original)
				})
				if err := tc.change(path); err != nil {
					t.Fatal("prepare record fixture:", err)
				}
				_, err := readHostJournal(root)
				freezeRequireReason(t, err, tc.want)
			})
		}
	}
	for _, name := range []string{"root", "payload", "trust", "channel"} {
		for _, mode := range []os.FileMode{0700, 0750} {
			t.Run(fmt.Sprintf("%s/%04o", name, mode), func(t *testing.T) {
				path, want := filepath.Join(root, name), ReasonInstallationInvalid
				if name == "root" {
					path, want = root, ReasonStateIO
				}
				if mode == 0700 {
					want = ""
				}
				t.Cleanup(func() {
					if err := os.Chmod(path, 0700); err != nil {
						t.Fatal("restore installation folder fixture:", err)
					}
				})
				if err := os.Chmod(path, mode); err != nil {
					t.Fatal("prepare installation folder fixture:", err)
				}
				_, err := readHostJournal(root)
				freezeRequireReason(t, err, want)
			})
		}
	}
}
