//go:build linux || darwin

package trust

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

func requireHandoverStart(t *testing.T, got HostStart, err error, path string) {
	t.Helper()
	if err != nil || !reflect.DeepEqual(got, HostStart{Handover: path}) {
		t.Fatalf("expected only the replacement path, observation reason %s", reasonOf(err))
	}
}

func holdHandoverLock(t *testing.T, root string) {
	t.Helper()
	guard, err := lockfile.AcquireExisting(t.Context(), root, ".service-host.lock")
	if err != nil {
		t.Fatal("could not take the fixture lifetime lock")
	}
	t.Cleanup(func() {
		if guard.Close() != nil {
			t.Error("could not release the fixture lifetime lock")
		}
	})
}

func handoverJournalFixture(t *testing.T, root string) hostJournalRead {
	t.Helper()
	snapshot, err := readHostJournal(root)
	if err != nil {
		t.Fatalf("could not take the fixture journal reading: %s", reasonOf(err))
	}
	return snapshot
}

func writeHandoverFixture(t *testing.T, path string, raw []byte) {
	t.Helper()
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal("could not write fixture bytes")
	}
}

func observeMarkedHost(ctx context.Context, root string, claim runningHostClaim) (HostStart, error) {
	return observeRunningHost(ctx, root, claim.generation, claim.executable, true, func() (HostIdentity, error) { return claim.image, nil })
}

func TestHostHandoverDecision(t *testing.T) {
	for _, name := range []string{"superseded", "retired", "missing_target", "malformed_target", "own", "unknown", "wrong_revision"} {
		t.Run(name, func(t *testing.T) {
			root, own, prior, foreign := hostDecisionFixture(t)
			claim, want := prior, ReasonHandoverRepeated
			switch name {
			case "retired":
				retireHandoverFixture(t, root, prior)
			case "missing_target":
				if os.Remove(own.executable) != nil {
					t.Fatal("could not remove the marked start's target")
				}
			case "malformed_target", "wrong_revision":
				journal := handoverJournalFixture(t, root).journal
				active := journal.Generations[own.generation]
				if name == "malformed_target" {
					active.Receipt.Host = "relative"
				} else {
					active.Predecessor.Revision++
					want = ReasonPayloadIdentity
				}
				if fixtureSaveHandoff(t, root, &journal) != nil {
					t.Fatal("could not save the marked start's fixture journal")
				}
			case "unknown":
				claim, want = foreign, ReasonPayloadIdentity
			case "own":
				claim = own
				entryTestLink(t, root, installationEntryName, runningHostMember(t, root, prior))
			}
			holdHandoverLock(t, root)
			before := installationSnapshot(t, root)
			got, err := observeMarkedHost(t.Context(), root, claim)
			if name == "own" {
				active, fullErr := ObserveHostStart(t.Context(), root, own.generation, own.executable)
				if err != nil || fullErr != nil || !reflect.DeepEqual(got, active) {
					t.Fatal("the marked activated image did not take the full observation")
				}
			} else {
				requireRunningRefusal(t, "H1 "+name, got, err, want)
			}
			requireUnchangedInstallation(t, root, before)
		})
	}
}

func retireHandoverFixture(t *testing.T, root string, prior runningHostClaim) {
	t.Helper()
	if err := fixtureRetire(t.Context(), root, prior.generation, func(context.Context, string) (bool, error) {
		return false, nil
	}); err != nil {
		t.Fatal("could not retire the fixture predecessor")
	}
	if _, err := os.Lstat(prior.executable); !os.IsNotExist(err) {
		t.Fatal("retirement kept the named predecessor file")
	}
}

func TestHostHandoverRead(t *testing.T) {
	for _, name := range []string{"original", "device", "inode", "both", "retired"} {
		t.Run(name, func(t *testing.T) {
			root, own, prior, _ := hostDecisionFixture(t)
			journal := handoverJournalFixture(t, root).journal
			identity := &journal.Generations[own.generation].Receipt.Identity
			if name == "device" || name == "both" || name == "retired" {
				identity.Device++
			}
			if name == "inode" || name == "both" || name == "retired" {
				identity.Inode++
			}
			if fixtureSaveHandoff(t, root, &journal) != nil {
				t.Fatal("could not save the receipt used in H2")
			}
			if name == "retired" {
				retireHandoverFixture(t, root, prior)
			}
			holdHandoverLock(t, root)
			before := installationSnapshot(t, root)
			got, err := prior.observe(t.Context(), root)
			requireHandoverStart(t, got, err, own.executable)
			requireUnchangedInstallation(t, root, before)
		})
	}
}

func TestHostHandoverReceipt(t *testing.T) {
	root, own, _, _ := hostDecisionFixture(t)
	holdHandoverLock(t, root)
	before := handoverJournalFixture(t, root)
	base := *before.journal.Generations[own.generation].Receipt
	gen := filepath.Join(root, "payload", own.generation)
	deep := filepath.Join(filepath.Dir(own.executable), "future", "bin", "host")
	if os.MkdirAll(filepath.Dir(deep), 0700) != nil {
		t.Fatal("could not create the future member's layout")
	}
	raw, err := os.ReadFile(own.executable)
	if err != nil {
		t.Fatal("could not read the original host file")
	}
	writeHandoverFixture(t, deep, raw)
	sep := string(filepath.Separator)
	for _, row := range []struct {
		name, path string
		args       []string
		ok         bool
	}{
		{"empty", "", nil, false},
		{"relative", "relative", nil, false},
		{"root", root, nil, false},
		{"generation", gen, nil, false},
		{"sibling_prefix", gen + "x" + sep + "host", nil, false},
		{"another_generation", filepath.Join(root, "payload", "stable-9-0000000000000009", "host"), nil, false},
		{"dot_dot", gen + sep + "sub" + sep + ".." + sep + "host", nil, false},
		{"double_separator", gen + sep + sep + "host", nil, false},
		{"trailing_separator", deep + sep, nil, false},
		{"argument", deep, []string{"argument"}, false},
		{"empty_argument", deep, []string{""}, false},
		{"null_args", deep, nil, true},
		{"empty_args", deep, []string{}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			receipt := base
			receipt.Host, receipt.Args = row.path, row.args
			if ok := handoverReceipt(root, &receipt); ok != row.ok {
				t.Fatalf("H3 %s receipt accepted = %t, want %t", row.name, ok, row.ok)
			}
			got, err := checkHandover(root, before, &receipt)
			if row.ok {
				requireHandoverStart(t, got, err, row.path)
			} else {
				requireRunningRefusal(t, "H3 "+row.name, got, err, ReasonHandoverFailed)
			}
		})
	}
}

func TestHostHandoverFile(t *testing.T) {
	for _, name := range []string{"missing", "directory", "symlink", "ancestor_link", "equal_size", "size", "receipt_size", "receipt_digest", "sparse", "new_inode"} {
		t.Run(name, func(t *testing.T) {
			root, own, _, _ := hostDecisionFixture(t)
			holdHandoverLock(t, root)
			before := handoverJournalFixture(t, root)
			receipt := *before.journal.Generations[own.generation].Receipt
			raw, err := os.ReadFile(own.executable)
			if err != nil || len(raw) == 0 {
				t.Fatal("could not read the target fixture")
			}
			nameOnDisk := own.executable
			switch name {
			case "missing", "directory", "symlink":
				if os.Rename(nameOnDisk, nameOnDisk+".saved") != nil {
					t.Fatal("could not move the target aside")
				}
				if name == "directory" && os.Mkdir(nameOnDisk, 0700) != nil ||
					name == "symlink" && os.Symlink(nameOnDisk+".saved", nameOnDisk) != nil {
					t.Fatal("could not replace the target")
				}
			case "ancestor_link":
				dir := filepath.Dir(nameOnDisk)
				if os.Rename(dir, dir+".saved") != nil || os.Symlink(dir+".saved", dir) != nil {
					t.Fatal("could not replace the target parent with a link")
				}
			case "equal_size":
				raw[0] ^= 1
				writeHandoverFixture(t, nameOnDisk, raw)
			case "size":
				writeHandoverFixture(t, nameOnDisk, append(raw, 0))
			case "receipt_size":
				receipt.Identity.Size++
			case "receipt_digest":
				receipt.Identity.Digest = digestBytes([]byte("other bytes"))
			case "sparse":
				const tooLarge = 2147483649
				if os.Truncate(nameOnDisk, tooLarge) != nil {
					t.Fatal("could not set the sparse file size")
				}
				before, err := os.Lstat(nameOnDisk)
				if err != nil || before.Size() != tooLarge {
					t.Fatal("sparse file did not reach the required size")
				}
				if identity, err := readHostIdentity(nameOnDisk); identity != (HostIdentity{}) || reasonOf(err) != ReasonPayloadIdentity {
					t.Fatalf("H4 sparse identity was %s, want %s with a zero identity", reasonOf(err), ReasonPayloadIdentity)
				}
				got, err := checkHandover(root, handoverJournalFixture(t, root), &receipt)
				requireRunningRefusal(t, "H4 sparse", got, err, ReasonHandoverFailed)
				after, err := os.Lstat(nameOnDisk)
				if err != nil || !os.SameFile(before, after) || after.Size() != before.Size() || after.Mode() != before.Mode() {
					t.Fatal("handover changed the sparse file")
				}
				return
			case "new_inode":
				old, err := os.Lstat(nameOnDisk)
				if err != nil || os.Rename(nameOnDisk, nameOnDisk+".saved") != nil {
					t.Fatal("could not retain the old target inode")
				}
				writeHandoverFixture(t, nameOnDisk, raw)
				replacement, err := os.Lstat(nameOnDisk)
				if err != nil || os.SameFile(old, replacement) {
					t.Fatal("target was not replaced at the same name")
				}
			}
			tree := installationSnapshot(t, root)
			got, err := checkHandover(root, before, &receipt)
			if name == "new_inode" {
				requireHandoverStart(t, got, err, own.executable)
			} else {
				requireRunningRefusal(t, "H4 "+name, got, err, ReasonHandoverFailed)
			}
			requireUnchangedInstallation(t, root, tree)
		})
	}
}

func TestHostHandoverDifference(t *testing.T) {
	for _, name := range []string{"revision", "anchor", "predecessor_revision", "id"} {
		t.Run(name, func(t *testing.T) {
			root, own, prior, _ := hostDecisionFixture(t)
			holdHandoverLock(t, root)
			before := handoverJournalFixture(t, root)
			receipt := before.journal.Generations[own.generation].Receipt
			if name == "id" {
				raw, err := lockfile.EncodeInstallationRecord(root, strconv.Itoa(os.Geteuid()), "lc_abcdefghijklmnox")
				if err != nil {
					t.Fatal("could not encode another legal installation id")
				}
				writeHandoverFixture(t, filepath.Join(root, installationMarker), raw)
			} else {
				edited := handoverJournalFixture(t, root).journal
				switch name {
				case "revision":
					edited.Revision++
				case "anchor":
					previous := edited.Generations[prior.generation]
					previous.StagingAnchor.Document = digestBytes([]byte("a different staging document"))
					edited.Generations[prior.generation] = previous
				case "predecessor_revision":
					edited.Generations[own.generation].Predecessor.Revision++
				}
				raw, err := encodeHandoffJournal(edited)
				if err != nil {
					t.Fatal("could not encode the changed journal")
				}
				if _, err := decodeHandoffJournal(raw); err != nil {
					t.Fatal("changed journal did not decode")
				}
				writeHandoverFixture(t, filepath.Join(root, "payload", "handoff.json"), raw)
			}
			handoverJournalFixture(t, root)
			got, err := checkHandover(root, before, receipt)
			requireRunningRefusal(t, "H5 "+name, got, err, ReasonStateInvalid)
		})
	}
}

func TestHostHandoverSecondRead(t *testing.T) {
	root, own, _, _ := hostDecisionFixture(t)
	holdHandoverLock(t, root)
	before := handoverJournalFixture(t, root)
	receipt := before.journal.Generations[own.generation].Receipt
	journal := filepath.Join(root, "payload", "handoff.json")
	genuine, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal("could not save the fixture journal")
	}
	for _, row := range []struct {
		name, raw string
		want      Reason
	}{
		{"missing_record", "", ReasonInstallationInvalid},
		{"broken_journal", "{", ReasonStateInvalid},
		{"damaged_target_and_broken_journal", "{", ReasonHandoverFailed},
		{"version_one", "{\"version\":1}", ReasonInstallationOutdated},
		{"whitespace", "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			switch row.name {
			case "missing_record":
				path := filepath.Join(root, "channel", "receipt.json")
				if os.Rename(path, path+".saved") != nil {
					t.Fatal("could not remove a required record")
				}
				t.Cleanup(func() {
					if os.Rename(path+".saved", path) != nil {
						t.Error("could not restore the required record")
					}
				})
			case "whitespace":
				writeHandoverFixture(t, journal, append(bytes.Clone(genuine), ' ', '\n', '\t'))
			default:
				writeHandoverFixture(t, journal, []byte(row.raw))
				t.Cleanup(func() { writeHandoverFixture(t, journal, genuine) })
			}
			if row.name == "damaged_target_and_broken_journal" {
				original, err := os.ReadFile(own.executable)
				if err != nil || len(original) == 0 {
					t.Fatal("could not read the target to damage it")
				}
				damaged := bytes.Clone(original)
				damaged[len(damaged)-1] ^= 1
				writeHandoverFixture(t, own.executable, damaged)
				t.Cleanup(func() { writeHandoverFixture(t, own.executable, original) })
			}
			got, err := checkHandover(root, before, receipt)
			if row.want == "" {
				requireHandoverStart(t, got, err, own.executable)
			} else {
				requireRunningRefusal(t, "H6 "+row.name, got, err, row.want)
			}
		})
	}
}

func TestHostHandoverReadOnly(t *testing.T) {
	root, own, prior, _ := hostDecisionFixture(t)
	holdHandoverLock(t, root)
	journal := handoverJournalFixture(t, root).journal
	service := filepath.Join(root, "service")
	if os.Mkdir(service, 0700) != nil {
		t.Fatal("could not create the fixture service directory")
	}
	binding := filepath.Join(service, "binding.json")
	entry := filepath.Join(root, "witself-service-host")
	entryTarget := runningHostMember(t, root, prior)
	if !installationEntryShape(entryTarget) {
		t.Fatal("could not make the relative predecessor entry text")
	}
	for _, name := range []string{"active", "previous", "absent", "damaged", "entry_absent", "entry_foreign", "entry_absolute", "unreadable_records"} {
		t.Run(name, func(t *testing.T) {
			switch name {
			case "entry_foreign":
				requireInstallationPublishFixture(t, os.WriteFile(entry, nil, 0600))
			case "entry_absolute":
				requireInstallationPublishFixture(t, os.Symlink(prior.executable, entry))
			case "entry_absent":
			default:
				requireInstallationPublishFixture(t, os.Symlink(entryTarget, entry))
			}
			if name != "entry_absent" {
				t.Cleanup(func() {
					if os.Remove(entry) != nil {
						t.Error("could not restore the absent fixture entry")
					}
				})
			}
			switch name {
			case "active", "previous", "damaged", "entry_absent":
				bindingRaw := "{"
				if name != "damaged" {
					claim := own
					if name == "previous" || name == "entry_absent" {
						claim = prior
					}
					bindingRaw = "{\"version\":1,\"generation\":" + strconv.Quote(claim.generation) +
						",\"activation_revision\":" + strconv.FormatUint(journal.Generations[claim.generation].Revision, 10) + ",\"record_revision\":1}"
				}
				writeHandoverFixture(t, binding, []byte(bindingRaw))
				t.Cleanup(func() {
					if os.Remove(binding) != nil {
						t.Error("could not restore the absent fixture binding")
					}
				})
			case "unreadable_records":
				for _, path := range []string{"trust/trust-state.json", "channel/receipt.json"} {
					writeHandoverFixture(t, filepath.Join(root, path), []byte("{"))
				}
			}
			before := installationSnapshot(t, root)
			got, err := prior.observe(t.Context(), root)
			requireHandoverStart(t, got, err, own.executable)
			requireUnchangedInstallation(t, root, before)
			got, err = own.observe(t.Context(), root)
			switch name {
			case "unreadable_records":
				requireRunningRefusal(t, "H7 unreadable records for S", got, err, ReasonStateInvalid)
			case "entry_absent", "entry_foreign", "entry_absolute":
				requireRunningRefusal(t, "same entry for S", got, err, ReasonEntryInvalid)
			default:
				active, fullErr := ObserveHostStart(t.Context(), root, own.generation, own.executable)
				if err != nil || fullErr != nil || !reflect.DeepEqual(got, active) {
					t.Fatalf("the activated image did not accept the relative predecessor entry: %v, %v", err, fullErr)
				}
			}
			requireUnchangedInstallation(t, root, before)
		})
	}
}

const frozenHandoverReceipt = `{"version":1,"generation":"stable-3-0123456789abcdef","host":"/srv/cell/payload/stable-3-0123456789abcdef/future/bin/host","args":[],"identity":{"device":4,"inode":5,"size":4,"digest":"3a6eb0790f39ac87c94f3856b2dd2c5d110e6811602261a9a923d3bb23adc8b7"},"activated_at":"2026-06-01T00:00:00Z"}`

func TestFrozenHandoverReceipt(t *testing.T) {
	for _, row := range []struct {
		name, from, to, digest string
		size                   int
		want                   bool
	}{
		{"F3", "", "", "4355deba301a171a163eb9eb46d660500" + "7e5ebc0e5691c9bc7c1113c7af7ee9f", 290, true},
		{"F4", "ef/future", "efx/future", "4a185c132bb6db4df02203a8c06dad054" + "0844761c736d84e5bc157f1b5ad4c3e", 291, false},
		{"F4_argument", "[]", "[\"\"]", "003ac417302457d0079be3414330689b2" + "c49a693adbd92aba40dd4bc2545709d", 292, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			raw := frozenHandoverReceipt
			if row.from != "" {
				if strings.Count(raw, row.from) != 1 {
					t.Fatal("frozen receipt edit occurrence changed and needs a ruling")
				}
				raw = strings.Replace(raw, row.from, row.to, 1)
			}
			if len(raw) != row.size || digestBytes([]byte(raw)) != row.digest {
				t.Fatal("frozen receipt bytes changed and need a ruling")
			}
			var receipt ActivationReceipt
			if json.Unmarshal([]byte(raw), &receipt) != nil || handoverReceipt("/srv/cell", &receipt) != row.want {
				t.Fatalf("%s receipt answer changed and needs a ruling", row.name)
			}
		})
	}
}
