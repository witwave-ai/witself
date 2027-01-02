package trust

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

type selectionRelease struct {
	postgresql string
	target     uint64
	minimum    uint64
	other      uint64
}

var selectionSource = selectionRelease{"16.18", 1<<33 + 19, 4, 26}
var selectionTarget = selectionRelease{"16.21", 1<<33 + 37, 7, 43}

type selectionFixture struct {
	root             string
	manifest         ComponentSet
	source           Generation
	target           payloadFixtureInput
	targetDir        string
	targetGeneration string
	journal          HandoffJournal
	marker           *InstallationHold
	pair             UpdateOperationPair
}

func selectionSignRelease(t *testing.T, input payloadFixtureInput, sequence uint64, declaration selectionRelease) (payloadFixtureInput, ComponentSet) {
	t.Helper()
	manifest, err := ParseComponentSet(input.set.Document)
	managedTestOK(t, err)
	manifest.ReleaseSequence = sequence
	manifest.ReleaseTag = "v1.2." + strconv.FormatUint(sequence+2, 10)
	if sequence > 1 {
		manifest.Rollback.AllowedTargets = []uint64{1}
	}
	for i := range manifest.Platforms[0].Components {
		component := &manifest.Platforms[0].Components[i]
		switch component.Role {
		case "postgresql":
			component.Version = declaration.postgresql
			component.PostgreSQL.Version = declaration.postgresql
			component.PostgreSQL.RuntimeLibraries = []string{"lib/libpq.so"}
			component.Schema = Schema{Target: declaration.target, AcceptedMin: declaration.minimum, AcceptedMax: declaration.target + 1}
		case "app":
			component.DependsOn = []string{"server"}
			component.Schema = Schema{Target: declaration.other, AcceptedMin: 1, AcceptedMax: declaration.other + 1}
		case "worker":
			component.Ownership.PackageOwnedPaths = []string{component.Inventory[0].Path}
			component.Ownership.PrivatePayloadPaths = []string{}
		case "service_host":
			member := &component.Inventory[0]
			body := []byte("service-host executable for " + manifest.ReleaseTag)
			archive := payloadArchive(t, member.Path, body)
			member.Size, member.SHA256 = uint64(len(body)), digestBytes(body)
			component.Archive.Size, component.Archive.SHA256 = uint64(len(archive)), digestBytes(archive)
			managedTestOK(t, os.WriteFile(input.archives[component.Role], archive, 0600))
		}
	}
	key, _ := verifierFixtureKey(t, "release-1")
	input.set.Document, input.set.Envelope = verifierSign(t, manifest, "component_set", key)
	manifest, err = ParseComponentSet(input.set.Document)
	managedTestOK(t, err)
	input.components = manifest.Platforms[0].Components
	verifierAssertReason(t, input.v.AcceptSet(input.set.Document, input.set.Envelope, input.components), ReasonAccepted)
	return input, manifest
}

func newSelectionFixture(t *testing.T, declaration selectionRelease, later bool) selectionFixture {
	t.Helper()
	installationHoldUser(t)
	t.Setenv("WITSELF_HOME", t.TempDir())
	input := payloadInput(t)
	// Start with fresh verification state so the first activation carries the
	// deliberately different, signed component declarations.
	input.state = NewMemoryState()
	input.v = NewVerifier(Options{Roots: updateInputRoots(t), State: input.state, Clock: input.clock, OS: "linux", Arch: "amd64"})
	delegation := updateInputVector(t, "setup-delegation")
	verifierAssertReason(t, input.v.VerifyDelegation(delegation.Document, delegation.Envelope), ReasonAccepted)
	sequence := uint64(1)
	input, manifest := selectionSignRelease(t, input, sequence, declaration)
	act := func() Generation {
		g, err := StageGeneration(t.Context(), input.v, input.state, input.set, input.components, input.archives, input.root)
		managedTestOK(t, err)
		_, _, err = Activate(t.Context(), input.root, g.Name, input.clock)
		managedTestOK(t, err)
		return g
	}
	source := act()
	first := source.Name
	if later {
		sequence++
		input, manifest = selectionSignRelease(t, input, sequence, declaration)
		source = act()
	}
	target, _ := selectionSignRelease(t, input, sequence+1, selectionTarget)
	targetGeneration := ""
	if later {
		prestaged, err := StageGeneration(t.Context(), target.v, target.state, target.set, target.components, target.archives, input.root)
		managedTestOK(t, err)
		targetGeneration = prestaged.Name
	}
	journal, err := loadHandoff(input.root)
	managedTestOK(t, err)
	if later {
		state, err := ReadInstallationTrust(input.root)
		managedTestOK(t, err)
		for _, fixture := range []struct {
			name, state string
		}{
			{updateReadRetired, "retired"},
			{updateReadFaulted, "faulted"},
		} {
			funnelSetHandoffRow(&journal, fixture.name, fixture.state)
			row := journal.Generations[fixture.name]
			if fixture.state == "retired" {
				row.Revision = 1
				row.Receipt.Args = []string{"historical argument"}
			} else {
				row.Predecessor = &HandoffPredecessor{Generation: first, Revision: journal.Generations[first].Revision}
			}
			record := state.Installed[digestBytes(source.Document)]
			state.Installed[row.StagingAnchor.Document] = record
			row.StagingAnchor.Installed = installedCommitment(record)
			journal.Generations[fixture.name] = row
		}
		for _, name := range []string{first, source.Name, updateReadRetired, updateReadFaulted} {
			binding := digestBytes([]byte("selection binding " + name))
			row := journal.Generations[name]
			row.UpdateBinding = &binding
			journal.Generations[name] = row
		}
		updateReadWriteState(t, input.root, state)
		managedTestOK(t, fixtureSaveHandoff(t, input.root, &journal))
	}
	channel := channelTestReceipt(filepath.Dir(input.root), "shell")
	managedTestOK(t, WriteChannelReceipt(t.Context(), input.root, channel))
	marker, pair := updateSessionHolds(t, input.root)
	return selectionFixture{input.root, manifest, source, target, writeUpdateInput(t, target), targetGeneration, journal, marker, pair}
}

func (f selectionFixture) run(t *testing.T, work func(UpdateSession, *updateSession) error) error {
	t.Helper()
	return WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, state TrustState) error {
		return work(s, state.(*updateSession))
	})
}

func (f selectionFixture) journalPath() string {
	return filepath.Join(f.root, "payload", "handoff.json")
}

func (f selectionFixture) trustPath() string {
	return filepath.Join(f.root, "trust", "trust-state.json")
}

func (f selectionFixture) generationPath() string {
	return filepath.Join(f.root, "payload", f.source.Name, "generation.json")
}

func selectionObserve(t *testing.T, s UpdateSession) UpdateObservation {
	t.Helper()
	o, err := s.Observe()
	managedTestOK(t, err)
	return o
}

func selectionRead(t *testing.T, s UpdateSession, expected UpdateObservation, root string) UpdateSelectionInput {
	t.Helper()
	before := installationSnapshot(t, root)
	got, err := s.ReadUpdateSelection(expected)
	managedTestOK(t, err)
	requireUnchangedInstallation(t, root, before)
	return got
}

func selectionRefused(t *testing.T, got UpdateSelectionInput, err error, want error) {
	t.Helper()
	if err == nil {
		t.Fatal("selection admitted the refused source or session")
	}
	if want != nil && err != want {
		t.Fatalf("selection refusal = %v, want %v", err, want)
	}
	if !reflect.DeepEqual(got, UpdateSelectionInput{}) {
		t.Fatal("selection refusal returned a partial answer")
	}
}

func selectionEntryIdentity(generation, document string, entry InventoryEntry) string {
	var data []byte
	for _, member := range []string{
		"witself.localcell.update.entry.v1", generation, document, entry.Path,
		"service_host", string(binary.BigEndian.AppendUint64(nil, entry.Size)), entry.SHA256,
	} {
		data = binary.BigEndian.AppendUint64(data, uint64(len(member)))
		data = append(data, member...)
	}
	return digestBytes(data)
}

func selectionAssertSource(t *testing.T, f selectionFixture, want selectionRelease, got UpdateSelectionInput) {
	t.Helper()
	platform := f.manifest.Platforms[0]
	g := got.Generation
	if g.Name != f.source.Name || !bytes.Equal(g.Document, f.source.Document) || !bytes.Equal(g.Envelope, f.source.Envelope) {
		t.Fatal("selected generation lost its name or exact signed bytes")
	}
	document := digestBytes(f.source.Document)
	if g.ManifestDigest != document || g.Channel != f.manifest.Channel || g.Sequence != f.manifest.ReleaseSequence ||
		g.Tag != f.manifest.ReleaseTag || g.OS != platform.OS || g.Arch != platform.Arch {
		t.Fatal("selected generation lost its signed digest, release or platform")
	}
	if got.PostgreSQLVersion != want.postgresql {
		t.Fatal("selection PostgreSQLVersion differs from the signed PostgreSQL component")
	}
	if got.CoreSchemaTarget != want.target {
		t.Fatal("selection CoreSchemaTarget differs from the signed PostgreSQL target")
	}
	var signedHost InventoryEntry
	for _, c := range platform.Components {
		if c.Role == "service_host" {
			signedHost = c.Inventory[0]
		}
	}
	host := HandoffHostMember{Generation: g.Name, Document: document, Path: signedHost.Path, Role: "service_host", Size: signedHost.Size, Digest: signedHost.SHA256}
	if got.Host != host {
		t.Fatal("selected host differs from the signed executable member")
	}
	if got.ExpectedEntryText != "payload/"+g.Name+"/service_host/"+signedHost.Path {
		t.Fatal("selection entry text does not identify the selected signed host")
	}
	if got.Rows[g.Name].Entry != selectionEntryIdentity(g.Name, document, signedHost) {
		t.Fatal("selection entry identity does not commit to the signed host tuple")
	}
}

func selectionAssertJournal(t *testing.T, f selectionFixture, got UpdateSelectionInput) {
	t.Helper()
	if len(got.Journal.Generations) != len(f.journal.Generations) || len(got.Rows) != len(f.journal.Generations) {
		t.Fatal("selection omitted a handoff row")
	}
	for name, want := range f.journal.Generations {
		row, present := got.Rows[name]
		if !present || row.Generation != name || row.State != want.State {
			t.Fatal("selection lost a handoff row or its state")
		}
		if !reflect.DeepEqual(got.Journal.Generations[name], want) {
			t.Fatal("selection lost the actual journal row, receipt, predecessor, anchor or revision")
		}
		var binding, receipt string
		if want.UpdateBinding != nil {
			binding = *want.UpdateBinding
		}
		if want.Receipt != nil {
			raw, err := json.Marshal(want.Receipt)
			managedTestOK(t, err)
			receipt = digestBytes(raw)
		}
		if row.Binding != binding {
			t.Fatal("selection lost a handoff update binding")
		}
		if row.Receipt != receipt {
			t.Fatal("selection lost the identity of the actual activation receipt")
		}
		if name != f.source.Name && row.Entry != "" {
			t.Fatal("selection invented a signed entry for an unrelated row")
		}
	}
	raw := switchNamedBytes(t, f.journalPath())
	if got.Journal.Version != f.journal.Version || got.Journal.Revision != f.journal.Revision || got.Canonical != raw {
		t.Fatal("selection lost the whole canonical handoff image")
	}
	var wire struct {
		Generations map[string]json.RawMessage
	}
	managedTestOK(t, json.Unmarshal([]byte(raw), &wire))
	delete(wire.Generations, f.source.Name)
	delete(wire.Generations, f.targetGeneration)
	want, err := json.Marshal(wire.Generations)
	managedTestOK(t, err)
	gotRemaining, err := HandoffRemaining(got.Canonical, f.source.Name, f.targetGeneration)
	managedTestOK(t, err)
	if gotRemaining != string(want) {
		t.Fatal("selection cannot recover the independently encoded remaining handoff rows")
	}
}

func TestUpdateSelectionSourceAndIntake(t *testing.T) {
	for _, row := range []struct {
		name string
		spec selectionRelease
	}{
		{"source", selectionSource},
		{"minor", selectionRelease{"16.19", selectionSource.target, selectionSource.minimum, selectionSource.other}},
		{"core-target", selectionRelease{selectionSource.postgresql, selectionSource.target + 3, selectionSource.minimum, selectionSource.other}},
		{"accepted-minimum", selectionRelease{selectionSource.postgresql, selectionSource.target, selectionSource.minimum + 3, selectionSource.other}},
		{"other-component", selectionRelease{selectionSource.postgresql, selectionSource.target, selectionSource.minimum, selectionSource.other + 13}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newSelectionFixture(t, row.spec, false)
			managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) error {
				o := selectionObserve(t, s)
				document := digestBytes(f.target.set.Document)
				if _, found := o.Trust.Installed[document]; found {
					t.Fatal("fixture target already present in installed trust")
				}
				first := selectionRead(t, s, o, f.root)
				selectionAssertSource(t, f, row.spec, first)
				selectionAssertJournal(t, f, first)
				if first.TargetAnchor != nil {
					t.Fatal("selection claims a target before intake")
				}
				bundle, err := readUpdateInput(t, s, f.targetDir, f.target)
				managedTestOK(t, err)
				accepted := updateInputState(t, private)
				record, found := accepted.Installed[document]
				if !found {
					t.Fatal("intake did not accept the exact target")
				}
				want := HandoffAnchor{Document: document, Installed: installedCommitment(record)}
				got := selectionRead(t, s, o, f.root)
				if got.TargetAnchor == nil || *got.TargetAnchor != want {
					t.Fatal("selection lost the exact intake anchor before target staging")
				}
				got.TargetAnchor = nil
				if !reflect.DeepEqual(got, first) {
					t.Fatal("in-memory acceptance changed the selected source")
				}
				selectionMutateBundle(t, bundle)
				managedTestOK(t, private.Update(func(state *StateSnapshot) error {
					changed := state.Installed[document]
					changed.KeyID = digestBytes([]byte("independent verifier state"))
					state.Installed[document] = changed
					return nil
				}))
				again := selectionRead(t, s, o, f.root)
				managedTestOK(t, private.Update(func(state *StateSnapshot) error {
					state.Installed[document] = record
					return nil
				}))
				if again.TargetAnchor == nil || *again.TargetAnchor != want || !reflect.DeepEqual(accepted, updateInputState(t, private)) {
					t.Fatal("selection used mutable verifier state or the mutated intake answer for its target anchor")
				}
				again.TargetAnchor = nil
				if !reflect.DeepEqual(again, first) {
					t.Fatal("mutating the intake answer changed the selected source")
				}
				return nil
			}))
		})
	}
}

func selectionMutateBundle(t *testing.T, bundle SetBundle) {
	t.Helper()
	bundle.Set.Document[0] = '!'
	bundle.Set.Envelope[0] = '!'
	bundle.Manifest.Platforms[0].Components[0].Inventory[0].Path = "mutated"
	bundle.Platform.Components[0].Ownership.PrivatePayloadPaths[0] = "mutated"
	clear(bundle.Archives)
	managedTestOK(t, bundle.State.Update(func(state *StateSnapshot) error {
		clear(state.Installed)
		state.RootHistory[0] = "mutated"
		state.Delegation.Keys[0] = PublicKey{}
		return nil
	}))
}

func TestUpdateSelectionFullJournalAndDetachment(t *testing.T) {
	f := newSelectionFixture(t, selectionSource, true)
	managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) error {
		o := selectionObserve(t, s)
		first := selectionRead(t, s, o, f.root)
		selectionAssertSource(t, f, selectionSource, first)
		selectionAssertJournal(t, f, first)
		if first.TargetAnchor != nil {
			t.Fatal("prestaging alone supplied a target anchor")
		}
		bundle, err := readUpdateInput(t, s, f.targetDir, f.target)
		managedTestOK(t, err)
		persisted := o.Trust.Installed[digestBytes(f.target.set.Document)]
		anchor := HandoffAnchor{Document: digestBytes(f.target.set.Document), Installed: installedCommitment(persisted)}
		accepted := updateInputState(t, private)
		clean := selectionRead(t, s, o, f.root)
		if clean.TargetAnchor == nil || *clean.TargetAnchor != anchor {
			t.Fatal("intake of the prestaged target did not return its exact anchor")
		}
		generationBefore, err := json.Marshal(clean.Generation)
		managedTestOK(t, err)
		mutated := selectionRead(t, s, o, f.root)
		selectionMutateBundle(t, bundle)
		selectionMutateAnswer(&mutated)
		again := selectionRead(t, s, o, f.root)
		generationAfter, err := json.Marshal(again.Generation)
		managedTestOK(t, err)
		if !reflect.DeepEqual(clean, again) || !bytes.Equal(generationBefore, generationAfter) {
			t.Fatal("mutating nested selection answers changed a clean read")
		}
		selectionAssertJournal(t, f, again)
		if again.TargetAnchor == nil || *again.TargetAnchor != anchor {
			t.Fatal("mutating nested selection answers changed the target anchor")
		}
		if !reflect.DeepEqual(accepted, updateInputState(t, private)) {
			t.Fatal("mutating nested selection answers changed the accepted session state")
		}
		return nil
	}))
}

func selectionMutateAnswer(answer *UpdateSelectionInput) {
	g := &answer.Generation
	g.Document[0], g.Envelope[0] = '!', '!'
	g.Roots[0] = PublicKey{}
	g.Trust.RootHistory[0] = "mutated"
	g.Trust.Delegation.Keys[0] = PublicKey{}
	if len(g.Trust.Delegation.Critical) > 0 {
		g.Trust.Delegation.Critical[0] = "mutated"
	}
	g.Trust.Delegation.RevokedKeyIDs = append(g.Trust.Delegation.RevokedKeyIDs, "mutated")
	g.Trust.Releases["stable"].AllowedTargets[0] = 123
	clear(g.Trust.Releases)
	clear(g.Trust.Installed)
	for i := range g.Components {
		c := &g.Components[i].Component
		c.Inventory[0].Path = "mutated"
		if len(c.DependsOn) != 0 {
			c.DependsOn[0] = "mutated"
		}
		c.RequiredExtensions = append(c.RequiredExtensions, Extension{Name: "mutated"})
		if len(c.Ownership.PackageOwnedPaths) != 0 {
			c.Ownership.PackageOwnedPaths[0] = "mutated"
		}
		if len(c.Ownership.PrivatePayloadPaths) != 0 {
			c.Ownership.PrivatePayloadPaths[0] = "mutated"
		}
		if c.PostgreSQL != nil {
			c.PostgreSQL.Version = "mutated"
			if len(c.PostgreSQL.RuntimeLibraries) != 0 {
				c.PostgreSQL.RuntimeLibraries[0] = "mutated"
			}
		}
	}
	for _, row := range answer.Journal.Generations {
		if row.Receipt != nil {
			row.Receipt.Identity.Size = 11
			if len(row.Receipt.Args) != 0 {
				row.Receipt.Args[0] = "mutated"
			}
		}
		if row.Predecessor != nil {
			row.Predecessor.Revision++
		}
		if row.UpdateBinding != nil {
			*row.UpdateBinding = "mutated"
		}
	}
	clear(answer.Journal.Generations)
	clear(answer.Rows)
	*answer.TargetAnchor = HandoffAnchor{}
}

func TestUpdateSelectionObservationRefusals(t *testing.T) {
	for _, name := range []string{
		"made-up", "foreign-session", "public-member", "journal-identity",
		"trust-identity", "same-revision", "changed-during-read",
	} {
		t.Run(name, func(t *testing.T) {
			f := newSelectionFixture(t, selectionSource, true)
			var foreign UpdateObservation
			if name == "foreign-session" {
				managedTestOK(t, f.run(t, func(s UpdateSession, _ *updateSession) error {
					foreign = selectionObserve(t, s)
					return nil
				}))
			}
			managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) error {
				o := selectionObserve(t, s)
				switch name {
				case "made-up":
					o.switchSeal = nil
					defer func() {
						if recover() != nil {
							t.Fatal("selection panicked on a refused observation")
						}
					}()
				case "foreign-session":
					o = foreign
				case "public-member":
					// This member is omitted from the default journal JSON.
					o.Journal.Generations[f.source.Name].Predecessor.Revision++
				case "journal-identity":
					selectionReplaceSameBytes(t, f.journalPath())
				case "trust-identity":
					selectionReplaceSameBytes(t, f.trustPath())
				case "same-revision":
					selectionChangeForeignRow(t, f, o)
				case "changed-during-read":
					check := private.checkOuter
					checks := 0
					private.checkOuter = func(ctx context.Context) error {
						checks++
						if checks == 4 {
							selectionChangeForeignRow(t, f, o)
						}
						return check(ctx)
					}
				}
				before := installationSnapshot(t, f.root)
				got, err := s.ReadUpdateSelection(o)
				selectionRefused(t, got, err, ReasonStateInvalid)
				if name == "changed-during-read" {
					after := installationSnapshot(t, f.root)
					entry := after["payload/handoff.json"]
					entry.data = before["payload/handoff.json"].data
					after["payload/handoff.json"] = entry
					if !maps.Equal(before, after) {
						t.Fatal("selection changed more than the injected journal bytes")
					}
				} else {
					requireUnchangedInstallation(t, f.root, before)
				}
				fresh := selectionObserve(t, s)
				selectionRead(t, s, fresh, f.root)
				return nil
			}))
		})
	}
}

func selectionReplaceSameBytes(t *testing.T, path string) {
	t.Helper()
	prior := managedTestStat(t, path)
	raw := switchNamedBytes(t, path)
	managedTestOK(t, os.Rename(path, filepath.Join(t.TempDir(), "replaced")))
	managedTestWrite(t, path, raw)
	if os.SameFile(prior, managedTestStat(t, path)) || switchNamedBytes(t, path) != raw {
		t.Fatal("fixture did not exchange the file with the same bytes")
	}
}

func selectionChangeForeignRow(t *testing.T, f selectionFixture, o UpdateObservation) {
	t.Helper()
	j, err := loadHandoff(f.root)
	managedTestOK(t, err)
	j.Generations[updateReadRetired].Receipt.Args = []string{"changed without advancing revision"}
	updateProjectionPutJournal(t, f.root, j)
	if j.Revision != o.Journal.Revision || reflect.DeepEqual(j, o.Journal) {
		t.Fatal("fixture did not change a row at the same journal revision")
	}
}

func TestUpdateSelectionSourceRefusals(t *testing.T) {
	for _, name := range []string{
		"activating", "no-active", "damaged-envelope", "damaged-inventory", "changed-inventory-during-read",
		"installed-offline", "generation-offline", "another-document", "installed-commitment", "generation-commitment",
		"receipt-host", "receipt-size", "receipt-digest",
	} {
		t.Run(name, func(t *testing.T) {
			f := newSelectionFixture(t, selectionSource, false)
			failure := f.run(t, func(s UpdateSession, private *updateSession) error {
				if name == "installed-commitment" {
					expected := selectionObserve(t, s)
					selectionChangeSource(t, f, name)
					before := installationSnapshot(t, f.root)
					got, err := s.ReadUpdateSelection(expected)
					selectionRefused(t, got, err, ReasonInstallationRegressed)
					requireUnchangedInstallation(t, f.root, before)
					return nil
				}
				selectionChangeSource(t, f, name)
				o := selectionObserve(t, s)
				before := installationSnapshot(t, f.root)
				if name == "changed-inventory-during-read" {
					check := private.checkOuter
					checks := 0
					private.checkOuter = func(ctx context.Context) error {
						checks++
						if checks == 3 {
							selectionDamageInventory(t, f)
							before = installationSnapshot(t, f.root)
						}
						return check(ctx)
					}
				}
				got, err := s.ReadUpdateSelection(o)
				var want error
				if name == "activating" || name == "no-active" {
					want = ReasonHandoffTransition
				}
				selectionRefused(t, got, err, want)
				requireUnchangedInstallation(t, f.root, before)
				return nil
			})
			if name == "installed-commitment" {
				if failure == nil {
					t.Fatal("session lost the installed commitment refusal")
				}
			} else {
				managedTestOK(t, failure)
			}
		})
	}
}

func selectionChangeSource(t *testing.T, f selectionFixture, change string) {
	t.Helper()
	journal, err := loadHandoff(f.root)
	managedTestOK(t, err)
	row := journal.Generations[f.source.Name]
	g, err := LoadGeneration(f.root, f.source.Name)
	managedTestOK(t, err)
	state, err := ReadInstallationTrust(f.root)
	managedTestOK(t, err)
	switch change {
	case "activating":
		pending := updateReadActivating
		funnelSetHandoffRow(&journal, pending, "activating")
		intended := journal.Generations[pending]
		intended.StagingAnchor = row.StagingAnchor
		intended.Predecessor = &HandoffPredecessor{Generation: f.source.Name, Revision: row.Revision}
		journal.Revision++
		journal.Generations[pending] = intended
	case "no-active":
		funnelSetHandoffRow(&journal, f.source.Name, "staged")
	case "damaged-envelope":
		envelope, err := ParseEnvelope(g.Envelope)
		managedTestOK(t, err)
		sig := envelope.Signatures[0].Signature
		prefix := "A"
		if strings.HasPrefix(sig, prefix) {
			prefix = "B"
		}
		envelope.Signatures[0].Signature = prefix + sig[1:]
		g.Envelope, err = json.Marshal(envelope)
		managedTestOK(t, err)
		switchWriteJSON(t, f.generationPath(), g)
		return
	case "damaged-inventory":
		selectionDamageInventory(t, f)
		_, err := LoadGeneration(f.root, f.source.Name)
		managedTestOK(t, err)
		return
	case "changed-inventory-during-read":
		return
	case "installed-offline":
		state.RootHistory[0] = digestBytes([]byte("another trusted root history"))
		switchWriteJSON(t, f.trustPath(), state)
		return
	case "generation-offline":
		g.Trust.RootHistory[0] = digestBytes([]byte("another generation root history"))
		switchWriteJSON(t, f.generationPath(), g)
		return
	case "another-document":
		other := digestBytes([]byte("an independently admitted document"))
		record := state.Installed[g.ManifestDigest]
		state.Installed[other], g.Trust.Installed[other] = record, record
		row.StagingAnchor.Document = other
		journal.Generations[f.source.Name] = row
		switchWriteJSON(t, f.trustPath(), state)
		switchWriteJSON(t, f.generationPath(), g)
		_, err := LoadGeneration(f.root, f.source.Name)
		managedTestOK(t, err)
	case "installed-commitment":
		row.StagingAnchor.Installed = digestBytes([]byte("another installed commitment"))
		journal.Generations[f.source.Name] = row
	case "generation-commitment":
		record := g.Trust.Installed[g.ManifestDigest]
		record.KeyID = digestBytes([]byte("another signer"))
		g.Trust.Installed[g.ManifestDigest] = record
		switchWriteJSON(t, f.generationPath(), g)
		_, err := LoadGeneration(f.root, f.source.Name)
		managedTestOK(t, err)
		return
	case "receipt-host":
		row.Receipt.Host = filepath.Join(filepath.Dir(row.Receipt.Host), "other")
	case "receipt-size":
		row.Receipt.Identity.Size++
	case "receipt-digest":
		row.Receipt.Identity.Digest = digestBytes([]byte("another executable"))
	default:
		t.Fatal("unknown selection fixture change")
	}
	updateProjectionPutJournal(t, f.root, journal)
}

func selectionDamageInventory(t *testing.T, f selectionFixture) {
	t.Helper()
	host := filepath.Join(f.root, "payload", f.source.Name, filepath.FromSlash(f.source.Host))
	mode := managedTestStat(t, host).Mode().Perm()
	managedTestOK(t, os.Chmod(host, 0700))
	managedTestWrite(t, host, "evil")
	managedTestOK(t, os.Chmod(host, mode))
}

func TestUpdateSelectionHistoricalInode(t *testing.T) {
	f := newSelectionFixture(t, selectionSource, false)
	host := f.journal.Generations[f.source.Name].Receipt.Host
	parent := filepath.Dir(host)
	parentMode, hostMode := managedTestStat(t, parent).Mode().Perm(), managedTestStat(t, host).Mode().Perm()
	managedTestOK(t, os.Chmod(parent, 0700))
	raw := switchNamedBytes(t, host)
	managedTestOK(t, os.Rename(host, filepath.Join(t.TempDir(), "previous-host")))
	managedTestOK(t, os.WriteFile(host, []byte(raw), hostMode))
	managedTestOK(t, os.Chmod(parent, parentMode))
	now, err := readHostIdentity(host)
	managedTestOK(t, err)
	old := f.journal.Generations[f.source.Name].Receipt.Identity
	if now == old || now.Size != old.Size || now.Digest != old.Digest {
		t.Fatal("fixture did not replace the inode with the same authenticated host")
	}
	managedTestOK(t, f.run(t, func(s UpdateSession, _ *updateSession) error {
		got := selectionRead(t, s, selectionObserve(t, s), f.root)
		selectionAssertJournal(t, f, got)
		if got.Journal.Generations[f.source.Name].Receipt.Identity != old {
			t.Fatal("selection replaced the historical activation receipt")
		}
		return nil
	}))
}

type selectionFenceHook struct {
	sessionFenceGuard
	condition func() error
}

func (g selectionFenceHook) Revalidate(ctx context.Context) error {
	if err := g.condition(); err != nil {
		return err
	}
	return g.sessionFenceGuard.Revalidate(ctx)
}

func TestUpdateSelectionFenceChecks(t *testing.T) {
	for _, row := range []struct {
		name string
		fail int
	}{
		{"initial-outer", 1},
		{"initial-first", 2},
		{"initial-last", 3},
		{"final-first", 4},
		{"final-last", 5},
		{"final-outer", 6},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newSelectionFixture(t, selectionSource, false)
			injected := errors.New("transient session fence failure")
			err := f.run(t, func(s UpdateSession, private *updateSession) error {
				o := selectionObserve(t, s)
				guards := private.writer.fences.guards
				original := guards[0]
				checks := 0
				guards[0] = selectionFenceHook{original, func() error {
					checks++
					if checks == row.fail {
						return injected
					}
					return nil
				}}
				before := installationSnapshot(t, f.root)
				got, err := s.ReadUpdateSelection(o)
				guards[0] = original
				selectionRefused(t, got, err, ReasonInstallationInvalid)
				wantChecks := row.fail
				if row.fail > 1 && row.fail < 6 {
					wantChecks++
				}
				if checks != wantChecks {
					t.Fatalf("selection performed %d fence checks after transient failure, want %d", checks, wantChecks)
				}
				got, err = s.ReadUpdateSelection(o)
				selectionRefused(t, got, err, ReasonInstallationInvalid)
				requireUnchangedInstallation(t, f.root, before)
				return nil
			})
			if err != ReasonInstallationInvalid {
				t.Fatalf("callback exit lost the transient fence failure: %v", err)
			}
		})
	}
}

func TestUpdateSelectionFirstFenceFailure(t *testing.T) {
	f := newSelectionFixture(t, selectionSource, false)
	first, later := errors.New("first hold failure"), errors.New("later hold failure")
	err := f.run(t, func(s UpdateSession, private *updateSession) error {
		o := selectionObserve(t, s)
		check := private.checkOuter
		checks := 0
		private.checkOuter = func(ctx context.Context) error {
			checks++
			switch checks {
			case 2:
				return first
			case 3:
				return later
			default:
				return check(ctx)
			}
		}
		before := installationSnapshot(t, f.root)
		got, err := s.ReadUpdateSelection(o)
		private.checkOuter = check
		selectionRefused(t, got, err, first)
		got, err = s.ReadUpdateSelection(o)
		selectionRefused(t, got, err, first)
		requireUnchangedInstallation(t, f.root, before)
		return nil
	})
	if err != first {
		t.Fatal("callback exit did not keep the first hold failure")
	}
}

func TestUpdateSelectionFenceAfterBadGeneration(t *testing.T) {
	f := newSelectionFixture(t, selectionSource, false)
	failed := errors.New("hold failure after generation refusal")
	err := f.run(t, func(s UpdateSession, private *updateSession) error {
		o := selectionObserve(t, s)
		selectionDamageInventory(t, f)
		check := private.checkOuter
		checks := 0
		private.checkOuter = func(ctx context.Context) error {
			checks++
			if checks == 6 {
				return failed
			}
			return check(ctx)
		}
		before := installationSnapshot(t, f.root)
		got, err := s.ReadUpdateSelection(o)
		private.checkOuter = check
		selectionRefused(t, got, err, failed)
		got, err = s.ReadUpdateSelection(o)
		selectionRefused(t, got, err, failed)
		requireUnchangedInstallation(t, f.root, before)
		return nil
	})
	if err != failed {
		t.Fatal("callback exit lost the hold failure after the generation refusal")
	}
}

func TestUpdateSelectionActualHoldLoss(t *testing.T) {
	for _, name := range append([]string{installationMarker, ".owner.lock", "run/operation.lock"}, sessionFenceTestNames()...) {
		t.Run(filepath.Base(name), func(t *testing.T) {
			f := newSelectionFixture(t, selectionSource, false)
			var failure error
			err := f.run(t, func(s UpdateSession, private *updateSession) error {
				o := selectionObserve(t, s)
				path := filepath.Join(f.root, name)
				saved := filepath.Join(t.TempDir(), "held-name")
				before := installationSnapshot(t, f.root)
				check := private.checkOuter
				checks := 0
				private.checkOuter = func(ctx context.Context) error {
					checks++
					if checks == 4 {
						if name == installationMarker {
							managedTestOK(t, f.marker.Close())
						} else {
							raw := switchNamedBytes(t, path)
							managedTestOK(t, os.Rename(path, saved))
							managedTestWrite(t, path, raw)
						}
					}
					return check(ctx)
				}
				got, err := s.ReadUpdateSelection(o)
				failure = err
				private.checkOuter = check
				if name != installationMarker {
					managedTestOK(t, os.Rename(saved, path))
				}
				selectionRefused(t, got, err, nil)
				got, err = s.ReadUpdateSelection(o)
				selectionRefused(t, got, err, failure)
				requireUnchangedInstallation(t, f.root, before)
				return nil
			})
			if err != failure || err == nil {
				t.Fatal("callback exit lost the original hold failure")
			}
		})
	}
}

func TestUpdateSelectionReentrant(t *testing.T) {
	f := newSelectionFixture(t, selectionSource, false)
	managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) error {
		expected := selectionObserve(t, s)
		check := private.checkOuter
		didReenter := false
		private.checkOuter = func(ctx context.Context) error {
			if !didReenter {
				didReenter = true
				got, err := s.ReadUpdateSelection(expected)
				selectionRefused(t, got, err, ReasonInstallationInvalid)
			}
			return check(ctx)
		}
		selectionRead(t, s, expected, f.root)
		if !didReenter {
			t.Fatal("fixture did not reenter selection")
		}
		return nil
	}))
}

func TestUpdateSelectionConcurrent(t *testing.T) {
	f := newSelectionFixture(t, selectionSource, false)
	managedTestOK(t, f.run(t, func(s UpdateSession, private *updateSession) error {
		expected := selectionObserve(t, s)
		before := installationSnapshot(t, f.root)
		check := private.checkOuter
		started, release := make(chan struct{}), make(chan struct{})
		first := true
		private.checkOuter = func(ctx context.Context) error {
			if first {
				first = false
				close(started)
				<-release
			}
			return check(ctx)
		}
		type finished struct {
			answer UpdateSelectionInput
			err    error
		}
		done := make(chan finished, 1)
		go func() {
			answer, err := s.ReadUpdateSelection(expected)
			done <- finished{answer, err}
		}()
		<-started
		got, err := s.ReadUpdateSelection(expected)
		close(release)
		winner := <-done
		private.checkOuter = check
		selectionRefused(t, got, err, ReasonInstallationInvalid)
		managedTestOK(t, winner.err)
		selectionAssertSource(t, f, selectionSource, winner.answer)
		requireUnchangedInstallation(t, f.root, before)
		return nil
	}))
}

func TestUpdateSelectionRetained(t *testing.T) {
	f := newSelectionFixture(t, selectionSource, false)
	var retained func(UpdateObservation) (UpdateSelectionInput, error)
	var expected UpdateObservation
	managedTestOK(t, f.run(t, func(s UpdateSession, _ *updateSession) error {
		expected = selectionObserve(t, s)
		retained = s.ReadUpdateSelection
		selectionRead(t, s, expected, f.root)
		return nil
	}))
	before := installationSnapshot(t, f.root)
	got, err := retained(expected)
	selectionRefused(t, got, err, ReasonInstallationInvalid)
	requireUnchangedInstallation(t, f.root, before)
}

func TestUpdateSelectionSavedHandoff(t *testing.T) {
	binding := bridgeTestDigest("0")
	anchor := HandoffAnchor{Document: bridgeTestDigest("a"), Installed: bridgeTestDigest("b")}
	want := HandoffJournal{Version: 2, Revision: 9, Generations: map[string]HandoffRecord{
		bridgeTestFirst: {
			State: "activated", Receipt: bridgeTestReceipt(bridgeTestFirst), Revision: 5,
			Predecessor: &HandoffPredecessor{}, UpdateBinding: &binding, StagingAnchor: anchor,
		},
		bridgeTestSecond: {
			State: "faulted", Predecessor: &HandoffPredecessor{Generation: bridgeTestFirst, Revision: 5},
			UpdateBinding: &binding, StagingAnchor: anchor,
		},
	}}
	const header = `{"generations":{`
	anchorJSON := `"staging_anchor":{"document":"` + anchor.Document + `","installed":"` + anchor.Installed + `"}`
	saved := header + `"` + bridgeTestFirst + `":{"activation_revision":5,` +
		`"predecessor":{"activation_revision":0,"generation":""},` +
		`"receipt":{"version":1,"generation":"` + bridgeTestFirst + `","host":"bin/host","args":["serve","--quiet"],` +
		`"identity":{"device":7,"inode":13,"size":42,"digest":"` + bridgeTestDigest("9") + `"},"activated_at":"2026-12-01T02:03:04Z"},` +
		anchorJSON + `,"state":"activated","update_binding":"` + binding + `"},` +
		`"` + bridgeTestSecond + `":{"activation_revision":0,` +
		`"predecessor":{"activation_revision":5,"generation":"` + bridgeTestFirst + `"},"receipt":null,` +
		anchorJSON + `,"state":"faulted","update_binding":"` + binding + `"}},"revision":9,"version":2}`
	t.Run("complete-image", func(t *testing.T) {
		got, err := DecodeSavedHandoff(saved)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatal("saved reader did not return the full canonical image")
		}
	})

	noncanonical := strings.Replace(saved, header, "{ "+header[1:], 1)
	if _, err := decodeHandoffJournal([]byte(noncanonical)); err != nil {
		t.Fatal("noncanonical saved fixture must still decode with the live codec")
	}
	for _, row := range []struct{ name, data string }{
		{"truncated", saved[:len(saved)-1]},
		{"duplicate-member", strings.TrimSuffix(saved, "}") + `,"revision":9}`},
		{"wrong-version", strings.TrimSuffix(saved, `2}`) + `1}`},
		{"noncanonical", noncanonical},
		{"wrong-receipt-generation", strings.Replace(saved,
			`"generation":"`+bridgeTestFirst+`","host":`, `"generation":"`+bridgeTestThird+`","host":`, 1)},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := DecodeSavedHandoff(row.data)
			if err != ReasonStateInvalid || !reflect.DeepEqual(got, HandoffJournal{}) {
				t.Fatal("invalid saved bytes did not return a zero image and state refusal")
			}
		})
	}
}

func TestUpdateSelectionProspectiveHandoffAnchor(t *testing.T) {
	var record InstalledRecord
	var commitment string
	for _, vector := range installedCommitmentTestLoad(t).Vectors {
		if vector.Name == "typical-linux-amd64" {
			requireInstallationPublishFixture(t, installedCommitmentTestDecode(vector.Record, &record))
			commitment = vector.Commitment
			break
		}
	}
	if commitment == "" || record.RootSequence == 0 || record.DelegationSequence == 0 {
		t.Fatal("the independent installed commitment vector is unavailable")
	}
	doc := []byte("accepted update document")
	checksum := sha256.Sum256(doc)
	document := hex.EncodeToString(checksum[:])
	state := StateSnapshot{
		RootSequence: record.RootSequence, DelegationSequence: record.DelegationSequence,
		Installed:        map[string]InstalledRecord{document: record, bridgeTestDigest("d"): record},
		DelegationDigest: bridgeTestDigest("d"),
	}
	t.Run("installed-commitment", func(t *testing.T) {
		got, err := prospectiveHandoffAnchor(doc, state)
		if err != nil || got.Installed != commitment || got.Installed == state.DelegationDigest {
			t.Fatal("prospective anchor does not commit to the installed record")
		}
		if got.Document != document {
			t.Fatal("prospective anchor did not preserve the accepted document digest")
		}
	})
	for _, row := range []struct {
		name   string
		change func(*StateSnapshot)
		want   Reason
	}{
		{"missing-installed", func(s *StateSnapshot) { delete(s.Installed, document) }, ReasonStateInvalid},
		{"zero-installed", func(s *StateSnapshot) { s.Installed[document] = InstalledRecord{} }, ReasonStateInvalid},
		{"older-root", func(s *StateSnapshot) { s.RootSequence-- }, ReasonInstallationRegressed},
		{"older-delegation", func(s *StateSnapshot) { s.DelegationSequence-- }, ReasonInstallationRegressed},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := cloneState(state)
			row.change(&changed)
			got, err := prospectiveHandoffAnchor(doc, changed)
			if err != row.want || got != (HandoffAnchor{}) {
				t.Fatal("invalid target state did not return a zero anchor and state refusal")
			}
		})
	}
}
