package trust

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func updateInputRoots(t *testing.T) []PublicKey {
	t.Helper()
	_, root := verifierFixtureKey(t, "root-a")
	return []PublicKey{root}
}

func updateInputVector(t *testing.T, name string) VerifiedSet {
	t.Helper()
	path := filepath.Join("testdata", "vectors", name+".json")
	doc, err := readTrustInput(path, MaxComponentSetBytes)
	requireInstallationPublishFixture(t, err)
	sig, err := readTrustInput(path+".sig.json", MaxEnvelopeBytes)
	requireInstallationPublishFixture(t, err)
	return VerifiedSet{Document: doc, Envelope: sig}
}

func writeUpdateInputPair(t *testing.T, dir, name string, pair VerifiedSet) {
	t.Helper()
	requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(dir, name), pair.Document, 0600))
	requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(dir, name+".sig.json"), pair.Envelope, 0600))
}

func writeUpdateInput(t *testing.T, input payloadFixtureInput) string {
	t.Helper()
	dir := t.TempDir()
	writeUpdateInputPair(t, dir, "component-set.json", input.set)
	writeUpdateInputPair(t, dir, "delegation.json", updateInputVector(t, "setup-delegation"))
	for _, name := range input.archives {
		raw, err := os.ReadFile(name)
		requireInstallationPublishFixture(t, err)
		requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(dir, filepath.Base(name)), raw, 0600))
	}
	return dir
}

func updateInputTag(t *testing.T, set VerifiedSet) string {
	t.Helper()
	manifest, err := ParseComponentSet(set.Document)
	requireInstallationPublishFixture(t, err)
	return manifest.ReleaseTag
}

func updateInputState(t *testing.T, s TrustState) StateSnapshot {
	t.Helper()
	snapshot, err := s.Load()
	requireInstallationPublishFixture(t, err)
	return snapshot
}

func readUpdateInput(t *testing.T, s UpdateSession, dir string, input payloadFixtureInput) (SetBundle, error) {
	t.Helper()
	return s.ReadUpdateInput(dir, updateInputRoots(t), input.clock, updateInputTag(t, input.set), "linux", "amd64")
}

func TestUpdateInputAcceptsAndStagesExactSet(t *testing.T) {
	f := newStageCutFixture(t)
	dir := f.setDir
	before, err := ReadInstallationTrust(f.input.root)
	requireInstallationPublishFixture(t, err)
	in := installationSnapshot(t, f.input.root)
	fresh, err := ReadSetDirectory(dir, "", updateInputRoots(t), f.input.clock, updateInputTag(t, f.input.set), "linux", "amd64", true)
	requireInstallationPublishFixture(t, err)
	freshState := updateInputState(t, fresh.State)
	var accepted StateSnapshot
	err = WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, state TrustState) error {
		bundle, err := readUpdateInput(t, s, dir, f.input)
		requireInstallationPublishFixture(t, err)
		accepted = updateInputState(t, bundle.State)
		if !reflect.DeepEqual(accepted, updateInputState(t, state)) {
			t.Fatal("accepted answer differs from session state")
		}
		if bundle.Verifier == nil || !reflect.DeepEqual(bundle.Set, fresh.Set) || !reflect.DeepEqual(bundle.Manifest, fresh.Manifest) || !reflect.DeepEqual(bundle.Platform, fresh.Platform) {
			t.Fatal("session and fresh readers differ on accepted signed material")
		}
		if len(before.Installed) != 1 || len(freshState.Installed) != 1 || len(accepted.Installed) != 2 {
			t.Fatal("accepted answer did not preserve the prior installed release")
		}
		comparison := cloneState(accepted)
		for digest, record := range before.Installed {
			if accepted.Installed[digest] != record {
				t.Fatal("session read changed the prior installed record")
			}
			delete(comparison.Installed, digest)
		}
		if !reflect.DeepEqual(comparison, freshState) {
			t.Fatal("session and fresh state differ beyond prior installed history")
		}
		if len(bundle.Archives) != len(bundle.Platform.Components) {
			t.Fatal("accepted answer lacks archive paths")
		}
		for _, component := range bundle.Platform.Components {
			if bundle.Archives[component.Archive.Name] != component.Archive.Name {
				t.Fatal("accepted answer did not return a directory-relative archive path")
			}
		}
		requireUnchangedInstallation(t, f.input.root, in)
		request := f.request
		request.Set, request.Components, request.Verifier = bundle.Set, bundle.Platform.Components, bundle.Verifier
		g, err := s.StageUpdate(request)
		requireInstallationPublishFixture(t, err)
		if g.Name != f.next.Name || !reflect.DeepEqual(g.Trust, accepted) {
			t.Fatal("staged generation differs from accepted answer")
		}
		return nil
	})
	requireInstallationPublishFixture(t, err)
	durable, err := ReadInstallationTrust(f.input.root)
	requireInstallationPublishFixture(t, err)
	if !reflect.DeepEqual(durable, accepted) {
		t.Fatal("staging did not persist the accepted trust state")
	}
}

func requireUpdateInputRefusal(t *testing.T, bundle SetBundle, err error, reason string) {
	t.Helper()
	if err == nil || err.Error() != reason {
		t.Fatalf("set input did not refuse with %s", reason)
	}
	if !reflect.DeepEqual(bundle, SetBundle{}) {
		t.Fatal("refusal returned a partial set answer")
	}
}

func TestUpdateInputRefusalsPreserveState(t *testing.T) {
	for _, row := range []struct {
		name, tag, system, processor string
		change                       func(*testing.T, *payloadFixtureInput, string)
		want                         string
	}{
		{"empty-tag", "", "linux", "amd64", nil, string(ReasonWrongTag)},
		{"wrong-tag", "v9.0.0", "linux", "amd64", nil, string(ReasonWrongTag)},
		{"wrong-system", "v1.2.3", "darwin", "amd64", nil, string(ReasonWrongPlatform)},
		{"wrong-processor", "v1.2.3", "linux", "arm64", nil, string(ReasonWrongPlatform)},
		{"expired-delegation", "v1.2.3", "linux", "amd64", func(_ *testing.T, in *payloadFixtureInput, _ string) {
			in.clock.Now = in.clock.Now.AddDate(5, 0, 0)
		}, string(ReasonExpired)},
		{"linked-document", "v1.2.3", "linux", "amd64", func(t *testing.T, _ *payloadFixtureInput, dir string) {
			name := filepath.Join(dir, "component-set.json")
			requireInstallationPublishFixture(t, os.Rename(name, name+".saved"))
			requireInstallationPublishFixture(t, os.Symlink(filepath.Base(name)+".saved", name))
		}, "input_unavailable"},
		{"oversize-document", "v1.2.3", "linux", "amd64", func(t *testing.T, _ *payloadFixtureInput, dir string) {
			requireInstallationPublishFixture(t, os.Truncate(filepath.Join(dir, "component-set.json"), MaxComponentSetBytes+1))
		}, "input_unavailable"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newStageCutFixture(t)
			dir := f.setDir
			if row.change != nil {
				row.change(t, &f.input, dir)
			}
			if row.tag != "" {
				_, err := ReadSetDirectory(dir, f.input.root, updateInputRoots(t), f.input.clock, row.tag, row.system, row.processor, true)
				if err == nil || err.Error() != row.want {
					t.Fatal("legacy directory reader no longer gives the expected refusal")
				}
			}
			before := installationSnapshot(t, f.input.root)
			err := WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, state TrustState) error {
				prior := updateInputState(t, state)
				bundle, err := s.ReadUpdateInput(dir, updateInputRoots(t), f.input.clock, row.tag, row.system, row.processor)
				requireUpdateInputRefusal(t, bundle, err, row.want)
				if !reflect.DeepEqual(updateInputState(t, state), prior) {
					t.Fatal("refused set changed session state")
				}
				return nil
			})
			requireInstallationPublishFixture(t, err)
			requireUnchangedInstallation(t, f.input.root, before)
		})
	}
}

func TestUpdateInputTracksTwoSetsAndRefusesOlder(t *testing.T) {
	f := newStageCutFixture(t)
	old := f.input
	old.set = updateInputVector(t, "positive-built-dist")
	oldDir := writeUpdateInput(t, old)
	dir := f.setDir
	next := payloadNext(t, f.input, 3)
	nextDir := writeUpdateInput(t, next)
	before := installationSnapshot(t, f.input.root)
	err := WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, state TrustState) error {
		prior := updateInputState(t, state)
		existing, err := readUpdateInput(t, s, oldDir, old)
		if err != nil {
			t.Fatal("session refused the exact current installed set")
		}
		if !reflect.DeepEqual(prior, updateInputState(t, state)) || !reflect.DeepEqual(prior, updateInputState(t, existing.State)) {
			t.Fatal("rereading the exact current installed set changed state")
		}
		first, err := readUpdateInput(t, s, dir, f.input)
		requireInstallationPublishFixture(t, err)
		firstState := updateInputState(t, state)
		older, err := readUpdateInput(t, s, oldDir, old)
		requireUpdateInputRefusal(t, older, err, string(ReasonReplay))
		if !reflect.DeepEqual(firstState, updateInputState(t, state)) {
			t.Fatal("older set changed the current session state")
		}
		second, err := readUpdateInput(t, s, nextDir, next)
		requireInstallationPublishFixture(t, err)
		secondState := updateInputState(t, state)
		if firstState.Releases["stable"].Sequence != 2 || secondState.Releases["stable"].Sequence != 3 || len(secondState.Installed) != 3 ||
			!reflect.DeepEqual(firstState, updateInputState(t, first.State)) || !reflect.DeepEqual(secondState, updateInputState(t, second.State)) {
			t.Fatal("session did not retain ordered release history and independent answers")
		}
		request := f.request
		request.Set, request.Components, request.Verifier = first.Set, first.Platform.Components, first.Verifier
		if _, err := s.StageUpdate(request); err != ReasonNotInstalled {
			t.Fatal("staging admitted an earlier answer after another acceptance")
		}
		return nil
	})
	requireInstallationPublishFixture(t, err)
	requireUnchangedInstallation(t, f.input.root, before)
}

func TestUpdateInputRotation(t *testing.T) {
	for _, row := range []string{"new-rotation", "known-rotation", "expired-after-rotation"} {
		t.Run(row, func(t *testing.T) {
			f := newStageCutFixture(t)
			dir := f.setDir
			writeUpdateInputPair(t, dir, "root-rotation-1.json", updateInputVector(t, "positive-rotation"))
			manifest, err := ParseComponentSet(f.input.set.Document)
			requireInstallationPublishFixture(t, err)
			delegation, err := ParseDelegation(updateInputVector(t, "setup-delegation").Document)
			requireInstallationPublishFixture(t, err)
			root, _ := verifierFixtureKey(t, "root-b")
			key, _ := verifierFixtureKey(t, "release-1")
			delegation.RootSequence, delegation.DelegationSequence = 2, 2
			manifest.RootSequence, manifest.DelegationSequence = 2, 2
			if row == "expired-after-rotation" {
				delegation.ExpiresAt = "2026-02-01T00:00:00Z"
			}
			doc, envelope := verifierSign(t, delegation, "delegation", root)
			writeUpdateInputPair(t, dir, "delegation.json", VerifiedSet{Document: doc, Envelope: envelope})
			f.input.set.Document, f.input.set.Envelope = verifierSign(t, manifest, "component_set", key)
			writeUpdateInputPair(t, dir, "component-set.json", f.input.set)
			legacy, err := ReadSetDirectory(dir, f.input.root, updateInputRoots(t), f.input.clock, manifest.ReleaseTag, "linux", "amd64", true)
			if row == "expired-after-rotation" {
				if err != ReasonExpired {
					t.Fatal("legacy reader did not refuse the expired delegation")
				}
			} else {
				requireInstallationPublishFixture(t, err)
				if row == "known-rotation" {
					writeTrustState(t, f.input.root, updateInputState(t, legacy.State))
				}
			}
			before := installationSnapshot(t, f.input.root)
			err = WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, state TrustState) error {
				prior := updateInputState(t, state)
				bundle, err := readUpdateInput(t, s, dir, f.input)
				if row == "expired-after-rotation" {
					requireUpdateInputRefusal(t, bundle, err, string(ReasonExpired))
					if !reflect.DeepEqual(prior, updateInputState(t, state)) {
						t.Fatal("refused delegation leaked the accepted rotation")
					}
					return nil
				}
				if err != nil {
					t.Fatal("session refused the valid rotation chain")
				}
				after := updateInputState(t, state)
				if after.RootSequence != 2 || after.DelegationSequence != 2 ||
					!reflect.DeepEqual(after, updateInputState(t, bundle.State)) ||
					!reflect.DeepEqual(after, updateInputState(t, legacy.State)) {
					t.Fatal("rotation and delegation differ from legacy acceptance against the same history")
				}
				if row == "known-rotation" && !reflect.DeepEqual(prior, after) {
					t.Fatal("already accepted rotation changed the trust record")
				}
				return nil
			})
			requireInstallationPublishFixture(t, err)
			requireUnchangedInstallation(t, f.input.root, before)
		})
	}
}

func TestUpdateInputChecksArchiveBeforeAcceptance(t *testing.T) {
	for _, row := range []struct {
		name string
		want string
	}{
		{"another-set", string(ExtractArchiveDigest)},
		{"larger", string(ExtractArchiveSize)},
		{"symlink", "input_unavailable"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newStageCutFixture(t)
			dir := f.setDir
			component := f.input.components[0]
			path := filepath.Join(dir, component.Archive.Name)
			switch row.name {
			case "another-set":
				other, err := ParseComponentSet(f.input.set.Document)
				requireInstallationPublishFixture(t, err)
				other.ReleaseSequence++
				member := &other.Platforms[0].Components[0]
				body := []byte("else")
				archive := payloadArchive(t, member.Inventory[0].Path, body)
				if uint64(len(archive)) != component.Archive.Size {
					t.Fatal("foreign archive must reach the digest check")
				}
				member.Archive.SHA256 = digestBytes(archive)
				member.Inventory[0].SHA256 = digestBytes(body)
				key, _ := verifierFixtureKey(t, "release-1")
				doc, envelope := verifierSign(t, other, "component_set", key)
				altDir := writeUpdateInput(t, f.input)
				writeUpdateInputPair(t, altDir, "component-set.json", VerifiedSet{Document: doc, Envelope: envelope})
				requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(altDir, component.Archive.Name), archive, 0600))
				alt, err := ReadSetDirectory(altDir, "", updateInputRoots(t), f.input.clock, other.ReleaseTag, "linux", "amd64", true)
				requireInstallationPublishFixture(t, err)
				if alt.Manifest.Platforms[0].Components[0].Archive.SHA256 == component.Archive.SHA256 {
					t.Fatal("foreign archive must belong to a different signed set")
				}
				requireInstallationPublishFixture(t, os.WriteFile(path, archive, 0600))
			case "larger":
				requireInstallationPublishFixture(t, os.Truncate(path, int64(component.Archive.Size+1)))
			case "symlink":
				requireInstallationPublishFixture(t, os.Rename(path, path+".saved"))
				requireInstallationPublishFixture(t, os.Symlink(component.Archive.Name+".saved", path))
			}
			err := WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, state TrustState) error {
				prior := updateInputState(t, state)
				bundle, err := readUpdateInput(t, s, dir, f.input)
				requireUpdateInputRefusal(t, bundle, err, row.want)
				if !reflect.DeepEqual(prior, updateInputState(t, state)) {
					t.Fatal("unverified archive changed the session state")
				}
				return nil
			})
			requireInstallationPublishFixture(t, err)
		})
	}
}

func TestUpdateInputChecksBothHoldsAroundReads(t *testing.T) {
	for _, phase := range []string{"before-read", "after-read"} {
		t.Run(phase, func(t *testing.T) {
			f := newStageCutFixture(t)
			dir := f.setDir
			before := installationSnapshot(t, f.input.root)
			checks, reads := 0, 0
			active := false
			pair := updatePairTestAdapter{f.pair, func(ctx context.Context, root string) error {
				if active {
					checks++
					if phase == "before-read" || checks == 2 {
						return ReasonInstallationInvalid
					}
				}
				return f.pair.RevalidatePair(ctx, root)
			}}
			err := WithUpdateSession(t.Context(), f.marker, pair, f.marker.ID(), func(s UpdateSession, state TrustState) error {
				prior := updateInputState(t, state)
				private := state.(*updateSession)
				private.inputProbe = func(string) { reads++ }
				active = true
				bundle, err := readUpdateInput(t, s, dir, f.input)
				active = false
				requireUpdateInputRefusal(t, bundle, err, string(ReasonInstallationInvalid))
				if phase == "before-read" && reads != 0 {
					t.Fatal("set input consumed files before checking the holds")
				}
				if phase == "after-read" && reads != 4+len(f.input.components) {
					t.Fatal("second hold check did not follow the last input read")
				}
				if !reflect.DeepEqual(prior, updateInputState(t, &private.verification)) {
					t.Fatal("lost hold changed the session state")
				}
				return err
			})
			if err != ReasonInstallationInvalid {
				t.Fatal("session did not return the lost-hold refusal")
			}
			requireUnchangedInstallation(t, f.input.root, before)
		})
	}
}

func TestUpdateInputRefusesExchangedSetDirectory(t *testing.T) {
	f := newStageCutFixture(t)
	dir, replacement := f.setDir, writeUpdateInput(t, f.input)
	doc := "component-set.json"
	sig := doc + ".sig.json"
	requireInstallationPublishFixture(t, os.Remove(filepath.Join(replacement, sig)))
	before := installationSnapshot(t, f.input.root)
	var exchanged, readHeldSignature bool
	err := WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, state TrustState) error {
		prior := updateInputState(t, state)
		state.(*updateSession).inputProbe = func(name string) {
			if exchanged && name == sig {
				readHeldSignature = true
			}
			if name != doc {
				return
			}
			requireInstallationPublishFixture(t, os.Rename(dir, dir+".held"))
			t.Cleanup(func() {
				requireInstallationPublishFixture(t, os.RemoveAll(dir+".held"))
			})
			requireInstallationPublishFixture(t, os.Rename(replacement, dir))
			exchanged = true
		}
		bundle, err := readUpdateInput(t, s, dir, f.input)
		requireUpdateInputRefusal(t, bundle, err, "input_unavailable")
		if !exchanged || !readHeldSignature {
			t.Fatal("the next read did not use the held directory after its replacement")
		}
		if !reflect.DeepEqual(prior, updateInputState(t, state)) {
			t.Fatal("exchanged directory did not leave session state intact")
		}
		return nil
	})
	requireInstallationPublishFixture(t, err)
	requireUnchangedInstallation(t, f.input.root, before)
}

func TestUpdateInputReturnsEveryWorkerArchive(t *testing.T) {
	f := newStageCutFixture(t)
	dir := f.setDir
	manifest, err := ParseComponentSet(f.input.set.Document)
	requireInstallationPublishFixture(t, err)
	platform := &manifest.Platforms[0]
	worker := platform.Components[3]
	if worker.Role != "worker" {
		t.Fatal("fixture needs a worker in the selected platform")
	}
	member := "bin/worker-two"
	archive := payloadArchive(t, member, []byte("data"))
	worker.Archive.Name, worker.Archive.Size, worker.Archive.SHA256 = "worker-two.tar.gz", uint64(len(archive)), digestBytes(archive)
	worker.Inventory = append([]InventoryEntry(nil), worker.Inventory...)
	worker.Inventory[0].Path = member
	worker.Ownership.PrivatePayloadPaths = []string{member}
	platform.Components = append(platform.Components, worker)
	key, _ := verifierFixtureKey(t, "release-1")
	f.input.set.Document, f.input.set.Envelope = verifierSign(t, manifest, "component_set", key)
	writeUpdateInputPair(t, dir, "component-set.json", f.input.set)
	requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(dir, worker.Archive.Name), archive, 0600))
	err = WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
		bundle, err := readUpdateInput(t, s, dir, f.input)
		requireInstallationPublishFixture(t, err)
		if bundle.Archives["worker.tar.gz"] != "worker.tar.gz" || bundle.Archives["worker-two.tar.gz"] != "worker-two.tar.gz" {
			t.Fatal("accepted answer dropped an archive for a repeated worker role")
		}
		return nil
	})
	requireInstallationPublishFixture(t, err)
}

func TestUpdateInputStageRequiresAcceptedAnswer(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*UpdateStageRequest)
		want   Reason
	}{
		{"without-answer", nil, ReasonNotInstalled},
		{"other-verifier", func(r *UpdateStageRequest) { r.Verifier = NewVerifier(r.Verifier.options) }, ReasonNotInstalled},
		{"altered-document", func(r *UpdateStageRequest) { r.Set.Document[0] = ' ' }, ReasonNotInstalled},
		{"altered-envelope", func(r *UpdateStageRequest) { r.Set.Envelope[0] = ' ' }, ReasonNotInstalled},
		{"other-components", func(r *UpdateStageRequest) { r.Components = r.Components[1:] }, ReasonMixedSet},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newStageCutFixture(t)
			dir := f.setDir
			before := installationSnapshot(t, f.input.root)
			err := WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, state TrustState) error {
				request := f.request
				if row.change == nil {
					request.Verifier = f.input.v
					requireInstallationPublishFixture(t, state.Update(func(snapshot *StateSnapshot) error {
						*snapshot = cloneState(f.next.Trust)
						return nil
					}))
				} else {
					bundle, err := readUpdateInput(t, s, dir, f.input)
					requireInstallationPublishFixture(t, err)
					request.Set, request.Components, request.Verifier = bundle.Set, bundle.Platform.Components, bundle.Verifier
					row.change(&request)
				}
				if _, err := s.StageUpdate(request); err != row.want {
					t.Fatalf("staging did not refuse with %s", row.want)
				}
				return nil
			})
			requireInstallationPublishFixture(t, err)
			requireUnchangedInstallation(t, f.input.root, before)
		})
	}
}

func TestUpdateInputStageUsesSealedAuthority(t *testing.T) {
	for _, row := range []string{"overwrite-verifier", "overwrite-answer-state", "overwrite-session-state", "refused-second-read", "accepted-second-read"} {
		t.Run(row, func(t *testing.T) {
			f := newStageCutFixture(t)
			dir := f.setDir
			err := WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, state TrustState) error {
				bundle, err := readUpdateInput(t, s, dir, f.input)
				requireInstallationPublishFixture(t, err)
				accepted := updateInputState(t, bundle.State)
				switch row {
				case "overwrite-verifier":
					*bundle.Verifier = *NewVerifier(Options{})
				case "overwrite-answer-state":
					requireInstallationPublishFixture(t, bundle.State.Update(func(snapshot *StateSnapshot) error {
						*snapshot = emptyState()
						return nil
					}))
				case "overwrite-session-state":
					requireInstallationPublishFixture(t, state.Update(func(snapshot *StateSnapshot) error {
						*snapshot = emptyState()
						return nil
					}))
				case "refused-second-read":
					refused, err := s.ReadUpdateInput(dir, updateInputRoots(t), f.input.clock, "v9.0.0", "linux", "amd64")
					requireUpdateInputRefusal(t, refused, err, string(ReasonWrongTag))
				case "accepted-second-read":
					next := payloadNext(t, f.input, 3)
					bundle, err = readUpdateInput(t, s, writeUpdateInput(t, next), next)
					requireInstallationPublishFixture(t, err)
					accepted = updateInputState(t, bundle.State)
				}
				request := f.request
				request.Set, request.Components, request.Verifier = bundle.Set, bundle.Platform.Components, bundle.Verifier
				generation, err := s.StageUpdate(request)
				if err != nil || !reflect.DeepEqual(generation.Trust, accepted) {
					t.Fatal("staging did not use the privately sealed acceptance")
				}
				return nil
			})
			requireInstallationPublishFixture(t, err)
		})
	}
}

func TestUpdateInputRefusesSameInodeFileChange(t *testing.T) {
	f := newStageCutFixture(t)
	dir := f.setDir
	err := WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, state TrustState) error {
		prior := updateInputState(t, state)
		state.(*updateSession).inputProbe = func(name string) {
			if name != "component-set.json" {
				return
			}
			path := filepath.Join(dir, name)
			info, err := os.Stat(path)
			requireInstallationPublishFixture(t, err)
			body, err := os.ReadFile(path)
			requireInstallationPublishFixture(t, err)
			body[0] = ' '
			requireInstallationPublishFixture(t, os.WriteFile(path, body, 0600))
			changed := info.ModTime().Add(-time.Hour)
			requireInstallationPublishFixture(t, os.Chtimes(path, changed, changed))
		}
		bundle, err := readUpdateInput(t, s, dir, f.input)
		requireUpdateInputRefusal(t, bundle, err, "input_unavailable")
		if !reflect.DeepEqual(prior, updateInputState(t, state)) {
			t.Fatal("changed file did not leave session state intact")
		}
		return nil
	})
	requireInstallationPublishFixture(t, err)
}

func TestUpdateInputRefusesLinkedDirectoryAncestor(t *testing.T) {
	f := newStageCutFixture(t)
	link := filepath.Join(t.TempDir(), "linked-parent")
	requireInstallationPublishFixture(t, os.Symlink(filepath.Dir(f.setDir), link))
	dir := filepath.Join(link, filepath.Base(f.setDir))
	err := WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, state TrustState) error {
		prior := updateInputState(t, state)
		bundle, err := readUpdateInput(t, s, dir, f.input)
		requireUpdateInputRefusal(t, bundle, err, "input_unavailable")
		if !reflect.DeepEqual(prior, updateInputState(t, state)) {
			t.Fatal("linked set directory did not leave session state intact")
		}
		return nil
	})
	requireInstallationPublishFixture(t, err)
}
