package trust

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type hostStartFixture struct {
	root       string
	generation Generation
	host       string
}

func hostStartFixtureFor(root string, g Generation) hostStartFixture {
	return hostStartFixture{
		root: root, generation: g,
		host: filepath.Join(root, "payload", g.Name, filepath.FromSlash(g.Host)),
	}
}

func activatedHostStartFixture(t *testing.T) hostStartFixture {
	t.Helper()
	root, g, clock := payloadFixture(t)
	if _, _, err := Activate(t.Context(), root, g.Name, clock); err != nil {
		t.Fatalf("fixture activation refused: %s", reasonOf(err))
	}
	return hostStartFixtureFor(root, g)
}

func nestedHostStartFixture(t *testing.T) hostStartFixture {
	t.Helper()
	f := payloadInput(t)
	set, err := ParseComponentSet(f.set.Document)
	if err != nil {
		t.Fatal("fixture manifest read failed")
	}
	set.ReleaseSequence++
	components := set.Platforms[0].Components
	for i := range components {
		c := &components[i]
		if c.Role != "service_host" {
			continue
		}
		c.Inventory[0].Path = "bin/nested/host"
		c.Ownership.PrivatePayloadPaths[0] = c.Inventory[0].Path
		archive := payloadArchive(t, c.Inventory[0].Path, []byte("data"))
		c.Archive.Size = uint64(len(archive))
		c.Archive.SHA256 = digestBytes(archive)
		if os.WriteFile(f.archives[c.Role], archive, 0600) != nil {
			t.Fatal("fixture nested archive write failed")
		}
	}
	release, _ := verifierFixtureKey(t, "release-1")
	f.set.Document, f.set.Envelope = verifierSign(t, set, "component_set", release)
	parsed, err := ParseComponentSet(f.set.Document)
	if err != nil {
		t.Fatal("fixture nested manifest read failed")
	}
	f.components = parsed.Platforms[0].Components
	if out := f.v.AcceptSet(f.set.Document, f.set.Envelope, f.components); !out.Accepted {
		t.Fatalf("fixture nested acceptance refused: %s", out.Reason)
	}
	g, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
	if err != nil {
		t.Fatalf("fixture nested stage refused: %s", reasonOf(err))
	}
	if _, _, err := Activate(t.Context(), f.root, g.Name, f.clock); err != nil {
		t.Fatalf("fixture nested activation refused: %s", reasonOf(err))
	}
	return hostStartFixtureFor(f.root, g)
}

func pendingHostStartFixture(t *testing.T) hostStartFixture {
	t.Helper()
	f := payloadInput(t)
	active, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
	if err != nil {
		t.Fatal("fixture active generation stage failed")
	}
	if _, _, err := Activate(t.Context(), f.root, active.Name, f.clock); err != nil {
		t.Fatal("fixture activation failed")
	}
	f = payloadNext(t, f, 2)
	pending, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
	if err != nil {
		t.Fatal("fixture pending generation stage failed")
	}
	fixture := hostStartFixtureFor(f.root, active)
	editHostStartJournal(t, fixture, func(j *HandoffJournal) {
		if handoffTransition(j, pending.Name, "activating") != nil {
			t.Fatal("fixture pending transition failed")
		}
		// SWAP1: an activating row needs a predecessor; recordActivatingIntent
		// is the production helper that records the claim.
		claim := HandoffPredecessor{Generation: active.Name, Revision: j.Generations[active.Name].Revision}
		recordActivatingIntent(j, pending.Name, claim)
	})
	return fixture
}

func editHostStartJournal(t *testing.T, f hostStartFixture, edit func(*HandoffJournal)) {
	t.Helper()
	j, err := loadHandoff(f.root)
	if err != nil {
		t.Fatal("fixture journal read failed")
	}
	edit(&j)
	if fixtureSaveHandoff(t, f.root, &j) != nil {
		t.Fatal("fixture journal write failed")
	}
}

// editHostStartJournalBytes edits the journal as raw JSON and writes the bytes
// directly so that a deliberately invalid journal (which the codec would
// refuse to encode) can land on disk for the loader to see.
func editHostStartJournalBytes(t *testing.T, f hostStartFixture, edit func(map[string]any)) {
	t.Helper()
	path := filepath.Join(f.root, "payload", "handoff.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("fixture bytes read failed")
	}
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil {
		t.Fatal("fixture bytes parse failed")
	}
	edit(fields)
	out, err := json.Marshal(fields)
	if err != nil {
		t.Fatal("fixture bytes marshal failed")
	}
	if os.WriteFile(path, out, 0600) != nil {
		t.Fatal("fixture bytes write failed")
	}
}

func writeHostStartFence(t *testing.T, f hostStartFixture) {
	t.Helper()
	if os.WriteFile(filepath.Join(f.root, "payload", ".handoff.lock"), []byte("fixture fence"), 0600) != nil {
		t.Fatal("fixture fence write failed")
	}
}

func assertHostStartAccepted(t *testing.T, f hostStartFixture, got hostStartObservation, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("host observation refused: %s", reasonOf(err))
	}
	want, err := readHostIdentity(f.host)
	if err != nil || want == (HostIdentity{}) || got.identity != want ||
		got.InstallationID != "lc_abcdefghijklmnop" || !reflect.DeepEqual(got.Generation, f.generation) {
		t.Fatal("host observation differs from fixture identity")
	}
}

func assertHostStartRefused(t *testing.T, scenario string, got hostStartObservation, err error, want Reason) {
	t.Helper()
	if err != want {
		t.Fatalf("%s: host observation reason %s, want %s", scenario, reasonOf(err), want)
	}
	if !reflect.DeepEqual(got, hostStartObservation{}) {
		t.Fatalf("%s: refusal returned a usable observation", scenario)
	}
}

func TestObserveHostStart(t *testing.T) {
	f := activatedHostStartFixture(t)
	editHostStartJournal(t, f, func(j *HandoffJournal) { j.Revision += 7 })
	j, err := loadHandoff(f.root)
	if err != nil {
		t.Fatal("could not read fixture journal")
	}
	wantRevision := j.Generations[f.generation.Name].Revision
	if wantRevision == 0 || wantRevision == j.Revision {
		t.Fatal("fixture does not distinguish the row and journal revisions")
	}
	got, err := ObserveHostStart(t.Context(), f.root, f.generation.Name, f.host)
	if err != nil || got.InstallationID != "lc_abcdefghijklmnop" || !reflect.DeepEqual(got.Generation, f.generation) || got.Revision != wantRevision || got.Predecessor != (HandoffPredecessor{}) {
		t.Fatal("host start lost the installation or generation")
	}
	got, err = ObserveHostStart(t.Context(), f.root, f.generation.Name, f.host+".other")
	if err != ReasonPayloadIdentity || !reflect.DeepEqual(got, HostStart{}) {
		t.Fatal("wrong executable did not refuse with an empty result")
	}
}

func TestHostStartObservation(t *testing.T) {
	t.Run("accepted", func(t *testing.T) {
		f := activatedHostStartFixture(t)
		got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
		assertHostStartAccepted(t, f, got, err)

		state, closeState := fixtureState(t, f.root)
		root, public := verifierFixtureKey(t, "root-a")
		_, release := verifierFixtureKey(t, "release-1")
		v := NewVerifier(verifierOptions(public, state))
		verifierDelegate(t, v, root, release, func(d *Delegation) {
			d.DelegationSequence = 2
			d.RevokedKeyIDs = []string{release.KeyID}
		})
		closeState()
		got, err = observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
		assertHostStartAccepted(t, f, got, err)
	})
	t.Run("nested", func(t *testing.T) {
		f := nestedHostStartFixture(t)
		if f.generation.Host != "service_host/bin/nested/host" {
			t.Fatal("fixture did not stage the nested member")
		}
		got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
		assertHostStartAccepted(t, f, got, err)
	})
	t.Run("history", func(t *testing.T) {
		root, _, active := handoffSupersededFixture(t)
		f := hostStartFixtureFor(root, active)
		got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
		assertHostStartAccepted(t, f, got, err)
	})
	t.Run("absent", func(t *testing.T) {
		f := activatedHostStartFixture(t)
		if os.Remove(filepath.Join(f.root, "payload", "handoff.json")) != nil {
			t.Fatal("fixture journal removal failed")
		}
		got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
		assertHostStartRefused(t, "absent journal", got, err, ReasonInstallationInvalid)
	})
	t.Run("unreadable", func(t *testing.T) {
		for _, test := range []struct {
			name    string
			corrupt func(string) error
			want    Reason
		}{
			{"non-private journal", func(name string) error { return os.Chmod(name, 0644) }, ReasonInstallationInvalid},
			{"malformed journal", func(name string) error { return os.WriteFile(name, []byte("{"), 0600) }, ReasonStateInvalid},
		} {
			f := activatedHostStartFixture(t)
			if test.corrupt(filepath.Join(f.root, "payload", "handoff.json")) != nil {
				t.Fatal("fixture journal change failed")
			}
			got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
			assertHostStartRefused(t, test.name, got, err, test.want)
		}
	})
	t.Run("unsettled", func(t *testing.T) {
		f := pendingHostStartFixture(t)
		got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
		assertHostStartRefused(t, "active alongside pending", got, err, ReasonHandoffTransition)
	})
	t.Run("mismatch", func(t *testing.T) {
		root, previous, active := handoffSupersededFixture(t)
		f := hostStartFixtureFor(root, previous)
		got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
		assertHostStartRefused(t, "selection differs from active", got, err, ReasonHandoffTransition)

		for _, test := range []struct {
			name string
			want Reason
		}{
			// The codec refuses another generation or version in a receipt:
			// the bytes land on disk via a raw edit, then observeHostStart
			// reports state_invalid at load.
			{"receipt generation", ReasonStateInvalid},
			{"receipt version", ReasonStateInvalid},
			{"receipt path", ReasonPayloadIdentity},
		} {
			f := activatedHostStartFixture(t)
			switch test.name {
			case "receipt generation":
				editHostStartJournalBytes(t, f, func(fields map[string]any) {
					generations := fields["generations"].(map[string]any)
					row := generations[f.generation.Name].(map[string]any)
					receipt := row["receipt"].(map[string]any)
					receipt["generation"] = active.Name
				})
			case "receipt version":
				editHostStartJournalBytes(t, f, func(fields map[string]any) {
					generations := fields["generations"].(map[string]any)
					row := generations[f.generation.Name].(map[string]any)
					receipt := row["receipt"].(map[string]any)
					receipt["version"] = 2
				})
			case "receipt path":
				// A host-path change keeps the receipt codec-valid: the
				// bridge writes it and observeHostStart refuses at the
				// payload-identity check instead.
				editHostStartJournal(t, f, func(j *HandoffJournal) {
					j.Generations[f.generation.Name].Receipt.Host += ".other"
				})
			}
			got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
			assertHostStartRefused(t, test.name, got, err, test.want)
		}
	})
	t.Run("arguments", func(t *testing.T) {
		f := activatedHostStartFixture(t)
		editHostStartJournal(t, f, func(j *HandoffJournal) {
			j.Generations[f.generation.Name].Receipt.Args = []string{"fixture"}
		})
		got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
		assertHostStartRefused(t, "nonempty receipt arguments", got, err, ReasonPayloadIdentity)
	})
	t.Run("member", func(t *testing.T) {
		f := activatedHostStartFixture(t)
		other := filepath.Join(f.root, "other-host")
		if os.Link(f.host, other) != nil {
			t.Fatal("fixture hard link unavailable")
		}
		host, err := readHostIdentity(f.host)
		if err != nil {
			t.Fatal("fixture host identity read failed")
		}
		alias, err := readHostIdentity(other)
		if err != nil || alias != host {
			t.Fatal("alternate fixture path lacks the same identity")
		}
		got, err := observeHostStart(t.Context(), f.root, f.generation.Name, other)
		assertHostStartRefused(t, "different path with same identity", got, err, ReasonPayloadIdentity)

		if os.Remove(f.host) != nil {
			t.Fatal("fixture member removal failed")
		}
		got, err = observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
		assertHostStartRefused(t, "absent declared member", got, err, ExtractMissing)
	})
	t.Run("inventory", func(t *testing.T) {
		f := activatedHostStartFixture(t)
		var member string
		for _, component := range f.generation.Components {
			if component.Component.Role != "service_host" {
				member = filepath.Join(f.root, "payload", f.generation.Name, component.Directory,
					filepath.FromSlash(component.Component.Inventory[0].Path))
				break
			}
		}
		if member == "" || os.WriteFile(member, []byte("edit"), 0600) != nil {
			t.Fatal("fixture inventory change failed")
		}
		got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
		assertHostStartRefused(t, "same-size non-host content change", got, err, ExtractEntryDigest)
	})
	t.Run("replaced", func(t *testing.T) {
		f := activatedHostStartFixture(t)
		member, ok := hostStartMember(f.generation)
		if !ok {
			t.Fatal("fixture replacement needs a signed host member")
		}
		mode, ok := entryMode(member.Mode)
		if !ok {
			t.Fatal("fixture replacement needs a signed host mode")
		}
		candidate := filepath.Join(f.root, "replacement")
		if os.WriteFile(candidate, []byte("data"), mode) != nil || os.Chmod(candidate, mode) != nil {
			t.Fatal("fixture replacement write failed")
		}
		info, err := os.Stat(candidate)
		if err != nil || !inventoryModeMatches(info.Mode(), mode) {
			t.Fatal("fixture replacement does not have its signed mode")
		}
		before, err := readHostIdentity(f.host)
		if err != nil {
			t.Fatal("fixture original identity read failed")
		}
		if os.Rename(candidate, f.host) != nil {
			t.Fatal("fixture host replacement failed")
		}
		after, err := readHostIdentity(f.host)
		if err != nil || before == after || before.Digest != after.Digest || before.Size != after.Size {
			t.Fatal("fixture replacement did not isolate file identity")
		}
		got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
		if err != nil {
			t.Fatalf("R2 replaced host refused: %s", reasonOf(err))
		}
		assertHostStartAccepted(t, f, got, err)
	})
	t.Run("offline", func(t *testing.T) {
		for _, test := range []struct {
			name string
			edit func(*StateSnapshot, string)
			want Reason
		}{
			{"missing installation", func(s *StateSnapshot, digest string) { delete(s.Installed, digest) }, ReasonNotInstalled},
			{"wrong installed platform", func(s *StateSnapshot, digest string) {
				record := s.Installed[digest]
				record.Arch = "arm64"
				s.Installed[digest] = record
			}, ReasonWrongPlatform},
		} {
			f := activatedHostStartFixture(t)
			state, closeState := fixtureState(t, f.root)
			if state.Update(func(s *StateSnapshot) error {
				test.edit(s, f.generation.ManifestDigest)
				return nil
			}) != nil {
				t.Fatal("fixture current state change failed")
			}
			closeState()
			got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
			assertHostStartRefused(t, test.name, got, err, test.want)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		f := activatedHostStartFixture(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		got, err := observeHostStart(ctx, f.root, f.generation.Name, f.host)
		assertHostStartRefused(t, "canceled context", got, err, ReasonStateIO)
	})
	t.Run("fence", func(t *testing.T) {
		f := activatedHostStartFixture(t)
		writeHostStartFence(t, f)
		got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
		assertHostStartAccepted(t, f, got, err)
	})
	t.Run("channel_revision", func(t *testing.T) {
		f := activatedHostStartFixture(t)
		first := channelTestReceipt(f.root, "shell")
		first.OwnedPaths = []string{}
		if err := WriteChannelReceipt(t.Context(), f.root, first); err != nil {
			t.Fatalf("fixture initial channel receipt refused: %s", reasonOf(err))
		}
		got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
		assertHostStartAccepted(t, f, got, err)

		next := first
		next.Revision++
		var revisions []uint64
		got, err = observeHostStartWithReaders(t.Context(), f.root, f.generation.Name, f.host, readHostIdentity,
			func(root string) (ChannelReceipt, error) {
				receipt, err := ReadChannelReceipt(root)
				revisions = append(revisions, receipt.Revision)
				if err == nil && len(revisions) == 1 {
					if err := WriteChannelReceipt(t.Context(), root, next); err != nil {
						t.Fatalf("fixture channel revision advance refused: %s", reasonOf(err))
					}
				}
				return receipt, err
			}, nil)
		assertHostStartRefused(t, "changed channel revision", got, err, ReasonStateInvalid)
		if len(revisions) != 2 || revisions[0] != first.Revision || revisions[1] != next.Revision {
			t.Fatal("observation did not sample the two channel revisions in order")
		}
		persisted, err := ReadChannelReceipt(f.root)
		if err != nil || !reflect.DeepEqual(persisted, next) {
			t.Fatal("fixture did not commit only the channel revision change")
		}
		got, err = observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
		assertHostStartAccepted(t, f, got, err)
	})
	t.Run("renumbered", func(t *testing.T) {
		for _, row := range []struct {
			name string
			edit func(*HostIdentity)
		}{
			{"device", func(id *HostIdentity) { id.Device++ }},
			{"inode", func(id *HostIdentity) { id.Inode++ }},
			{"both", func(id *HostIdentity) { id.Device++; id.Inode++ }},
		} {
			t.Run(row.name, func(t *testing.T) {
				f := activatedHostStartFixture(t)
				editHostStartJournal(t, f, func(j *HandoffJournal) {
					row.edit(&j.Generations[f.generation.Name].Receipt.Identity)
				})
				got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
				if err != nil {
					t.Fatalf("R1 renumbered %s refused: %s", row.name, reasonOf(err))
				}
				assertHostStartAccepted(t, f, got, err)
			})
		}
	})
	t.Run("receipt", func(t *testing.T) {
		for _, row := range []struct {
			name string
			edit func(*HostIdentity)
		}{
			{"size", func(id *HostIdentity) { id.Size++ }},
			{"digest", func(id *HostIdentity) { id.Digest = strings.Repeat("0", 64) }},
		} {
			t.Run(row.name, func(t *testing.T) {
				f := activatedHostStartFixture(t)
				editHostStartJournal(t, f, func(j *HandoffJournal) {
					row.edit(&j.Generations[f.generation.Name].Receipt.Identity)
				})
				got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
				assertHostStartRefused(t, "R3 receipt "+row.name, got, err, ReasonPayloadIdentity)
			})
		}
	})
	t.Run("other_bytes", func(t *testing.T) {
		f := activatedHostStartFixture(t)
		if os.WriteFile(f.host, []byte("edit"), 0755) != nil {
			t.Fatal("R4 could not change host bytes in place")
		}
		got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
		assertHostStartRefused(t, "R4 other bytes", got, err, ExtractEntryDigest)
	})
	t.Run("journal_revision", func(t *testing.T) {
		f := activatedHostStartFixture(t)
		journal, err := loadHandoff(f.root)
		if err != nil {
			t.Fatal("R6 could not read fixture journal")
		}
		initialRevision := journal.Revision
		reads := 0
		got, err := observeHostStartWithReaders(t.Context(), f.root, f.generation.Name, f.host, readHostIdentity,
			func(root string) (ChannelReceipt, error) {
				reads++
				receipt, err := ReadChannelReceipt(root)
				if err == nil && reads == 2 && fixtureSaveHandoff(t, root, &journal) != nil {
					t.Fatal("R6 could not advance journal revision")
				}
				return receipt, err
			}, nil)
		assertHostStartRefused(t, "R6 changed journal revision", got, err, ReasonStateInvalid)
		if reads != 2 || journal.Revision != initialRevision+1 {
			t.Fatal("R6 did not advance the journal on the second read")
		}
	})
}

type hostStartFixtureEntry struct {
	info     fs.FileInfo
	contents []byte
}

func hostStartFixtureSnapshot(t *testing.T, root string) map[string]hostStartFixtureEntry {
	t.Helper()
	entries := map[string]hostStartFixtureEntry{}
	if err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		var contents []byte
		if !info.IsDir() {
			if !info.Mode().IsRegular() {
				return fs.ErrInvalid
			}
			contents, err = os.ReadFile(name)
			if err != nil {
				return err
			}
		}
		entries[relative] = hostStartFixtureEntry{info: info, contents: contents}
		return nil
	}); err != nil {
		t.Fatal("fixture snapshot failed")
	}
	return entries
}

func assertHostStartFixtureUnchanged(t *testing.T, before, after map[string]hostStartFixtureEntry) {
	t.Helper()
	if len(before) != len(after) {
		t.Fatal("fixture entry count changed")
	}
	for name, old := range before {
		current, ok := after[name]
		if !ok || old.info.Mode() != current.info.Mode() || !os.SameFile(old.info, current.info) ||
			!bytes.Equal(old.contents, current.contents) {
			t.Fatal("fixture entry, mode, identity, or contents changed")
		}
	}
}

func TestHostStartObservationReadOnly(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		f := activatedHostStartFixture(t)
		before := hostStartFixtureSnapshot(t, f.root)
		got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
		assertHostStartAccepted(t, f, got, err)
		assertHostStartFixtureUnchanged(t, before, hostStartFixtureSnapshot(t, f.root))
	})
	t.Run("refusal", func(t *testing.T) {
		f := activatedHostStartFixture(t)
		before := hostStartFixtureSnapshot(t, f.root)
		got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host+".other")
		assertHostStartRefused(t, "different candidate", got, err, ReasonPayloadIdentity)
		assertHostStartFixtureUnchanged(t, before, hostStartFixtureSnapshot(t, f.root))
	})
	t.Run("pending", func(t *testing.T) {
		f := pendingHostStartFixture(t)
		before := hostStartFixtureSnapshot(t, f.root)
		got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
		assertHostStartRefused(t, "unreconciled activation", got, err, ReasonHandoffTransition)
		assertHostStartFixtureUnchanged(t, before, hostStartFixtureSnapshot(t, f.root))
	})
	t.Run("missing_state", func(t *testing.T) {
		f := activatedHostStartFixture(t)
		if os.RemoveAll(filepath.Join(f.root, "trust")) != nil {
			t.Fatal("fixture trust directory removal failed")
		}
		before := hostStartFixtureSnapshot(t, f.root)
		got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
		assertHostStartRefused(t, "missing trust directory", got, err, ReasonInstallationInvalid)
		after := hostStartFixtureSnapshot(t, f.root)
		if _, ok := after["trust"]; ok {
			t.Fatal("observation created a trust directory")
		}
		assertHostStartFixtureUnchanged(t, before, after)
	})
	t.Run("drift", func(t *testing.T) {
		f := activatedHostStartFixture(t)
		alternate := filepath.Join(f.root, "alternate")
		if os.WriteFile(alternate, []byte("edit"), 0500) != nil {
			t.Fatal("fixture alternate bytes unavailable")
		}
		alternateIdentity, err := readHostIdentity(alternate)
		if err != nil {
			t.Fatal("fixture alternate observation failed")
		}
		before := hostStartFixtureSnapshot(t, f.root)
		reads := 0
		got, err := observeHostStartWithIdentity(t.Context(), f.root, f.generation.Name, f.host,
			func(name string) (HostIdentity, error) {
				reads++
				identity, err := readHostIdentity(name)
				if reads == 2 {
					if identity.Size != alternateIdentity.Size || identity.Digest == alternateIdentity.Digest {
						t.Fatal("fixture readings did not isolate changed bytes")
					}
					identity.Digest = alternateIdentity.Digest
				}
				return identity, err
			})
		assertHostStartRefused(t, "changed final read", got, err, ReasonPayloadIdentity)
		if reads != 2 {
			t.Fatal("observation did not perform both identity reads")
		}
		assertHostStartFixtureUnchanged(t, before, hostStartFixtureSnapshot(t, f.root))
	})
	t.Run("fence", func(t *testing.T) {
		f := activatedHostStartFixture(t)
		writeHostStartFence(t, f)
		before := hostStartFixtureSnapshot(t, f.root)
		got, err := observeHostStart(t.Context(), f.root, f.generation.Name, f.host)
		assertHostStartAccepted(t, f, got, err)
		after := hostStartFixtureSnapshot(t, f.root)
		name := filepath.Join("payload", ".handoff.lock")
		a, aOK := before[name]
		b, bOK := after[name]
		if !aOK || !bOK || !os.SameFile(a.info, b.info) || !bytes.Equal(a.contents, b.contents) {
			t.Fatal("observation removed, replaced, or changed the fence")
		}
		assertHostStartFixtureUnchanged(t, before, after)
	})
	t.Run("drift_numbers", func(t *testing.T) {
		for _, row := range []struct {
			name string
			edit func(*HostIdentity)
		}{
			{"device", func(id *HostIdentity) { id.Device++ }},
			{"inode", func(id *HostIdentity) { id.Inode++ }},
		} {
			t.Run(row.name, func(t *testing.T) {
				f := activatedHostStartFixture(t)
				before := hostStartFixtureSnapshot(t, f.root)
				reads := 0
				got, err := observeHostStartWithIdentity(t.Context(), f.root, f.generation.Name, f.host,
					func(name string) (HostIdentity, error) {
						reads++
						id, err := readHostIdentity(name)
						if reads == 2 {
							row.edit(&id)
						}
						return id, err
					})
				assertHostStartRefused(t, "R5 changed final "+row.name, got, err, ReasonPayloadIdentity)
				if reads != 2 {
					t.Fatalf("R5 %s did not perform both identity reads", row.name)
				}
				assertHostStartFixtureUnchanged(t, before, hostStartFixtureSnapshot(t, f.root))
			})
		}
	})
}
