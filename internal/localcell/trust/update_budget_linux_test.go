package trust

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

type stageBudgetFixture struct {
	stageFollowupFixture
	active  Generation
	journal HandoffJournal
}

func newStageBudgetFixture(t *testing.T, sequence uint64, staged, longTarget bool) stageBudgetFixture {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	input := payloadInput(t)
	var active, next Generation
	for n := uint64(1); n <= sequence; n++ {
		if n > 1 {
			if n == sequence && longTarget {
				input = stageBudgetLongInput(t, input, n)
			} else {
				input = payloadNext(t, input, n)
			}
		}
		var err error
		if n == sequence && !staged {
			next, err = checkStage(input.v, input.state, input.set, input.components, input.root)
		} else {
			next, err = StageGeneration(t.Context(), input.v, input.state, input.set, input.components, input.archives, input.root)
		}
		managedTestOK(t, err)
		if n == 1 {
			active = next
			_, _, err = Activate(t.Context(), input.root, active.Name, input.clock)
			managedTestOK(t, err)
		}
	}
	journal, err := loadHandoff(input.root)
	managedTestOK(t, err)
	archives := make(map[string]*os.File)
	for role, name := range input.archives {
		file, err := os.Open(name)
		managedTestOK(t, err)
		t.Cleanup(func() { managedTestOK(t, file.Close()) })
		archives[role] = file
	}
	for _, operation := range []string{sweepOrigin, sweepIssuer} {
		managedTestOK(t, os.MkdirAll(filepath.Join(input.root, "journal", "updates", operation), 0700))
	}
	marker, pair := updateSessionHolds(t, input.root)
	cut := &stageCutFixture{
		input: input, setDir: writeUpdateInput(t, input), next: next, marker: marker, pair: pair,
		records: make(map[string]update.StageMember),
	}
	cut.request = UpdateStageRequest{
		Operation: sweepIssuer, Maintenance: 3, Set: input.set, Components: input.components,
		Archives: archives, Budget: DefaultPayloadBudget,
		ReadMembers: func() (map[string]update.StageMember, error) { return maps.Clone(cut.records), nil },
		WriteClaim: func(claim update.StageClaim) error {
			cut.records[claim.Object()] = update.StageMember{Claims: []update.StageClaim{claim}}
			return nil
		},
		StageRecord: cut.record,
	}
	return stageBudgetFixture{stageFollowupFixture{stageCutFixture: cut, want: make(map[string][]update.StageStep)}, active, journal}
}

func stageBudgetLongInput(t *testing.T, input payloadFixtureInput, sequence uint64) payloadFixtureInput {
	t.Helper()
	manifest, err := ParseComponentSet(input.set.Document)
	managedTestOK(t, err)
	manifest.ReleaseSequence = sequence
	for i := range manifest.Platforms[0].Components {
		component := &manifest.Platforms[0].Components[i]
		if component.Role == "app" {
			member := &component.Inventory[0]
			body := bytes.Repeat([]byte("fixture"), 1<<16)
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
	return input
}

func (f stageBudgetFixture) withMeasurement(t *testing.T, run func(UpdateSession, *updateSession, UpdateObservation, UpdateStageMeasurementRequest)) {
	t.Helper()
	managedTestOK(t, f.measurementSession(t, run))
}

func (f stageBudgetFixture) measurementSession(t *testing.T, run func(UpdateSession, *updateSession, UpdateObservation, UpdateStageMeasurementRequest)) error {
	t.Helper()
	return f.measurementSessionWithPair(t, f.pair, run)
}

func (f stageBudgetFixture) measurementSessionWithPair(t *testing.T, pair UpdateOperationPair, run func(UpdateSession, *updateSession, UpdateObservation, UpdateStageMeasurementRequest)) error {
	t.Helper()
	return WithUpdateSession(t.Context(), f.marker, pair, f.marker.ID(), func(public UpdateSession, state TrustState) error {
		bundle, err := public.ReadUpdateInput(f.setDir, updateInputRoots(t), f.input.clock, f.next.Tag, f.next.OS, f.next.Arch)
		managedTestOK(t, err)
		before := stagePublishObservation(t, public)
		private := state.(*updateSession)
		host, err := HandoffSignedHost(f.next)
		managedTestOK(t, err)
		anchor := HandoffAnchor{
			Document: f.next.ManifestDigest, Installed: installedCommitment(private.input.state.Installed[f.next.ManifestDigest]),
		}
		members, err := f.request.ReadMembers()
		managedTestOK(t, err)
		run(public, private, before, UpdateStageMeasurementRequest{
			Set: bundle.Set, Components: f.request.Components, Verifier: bundle.Verifier,
			Host: host, Anchor: anchor, Budget: f.request.Budget, Members: members,
			Unit: 4096, Binding: bridgeTestDigest("1"),
		})
		return nil
	})
}

func (f stageBudgetFixture) checkReadOnly(t *testing.T) func() {
	t.Helper()
	root := f.input.root
	before, times, claims := installationSnapshot(t, root), bindingTestTimes(t, root), maps.Clone(f.records)
	for name, member := range claims {
		member.Claims = slices.Clone(member.Claims)
		if member.Ticket != nil {
			ticket := *member.Ticket
			ticket.Claims = slices.Clone(ticket.Claims)
			member.Ticket = &ticket
		}
		claims[name] = member
	}
	return func() {
		t.Helper()
		requireUnchangedInstallation(t, root, before)
		if !maps.Equal(times, bindingTestTimes(t, root)) || !reflect.DeepEqual(claims, f.records) {
			t.Fatal("measurement changed inode, timestamps or claim records")
		}
	}
}

func requireStageBudgetRefusal(t *testing.T, got UpdateStageMeasurement, err error, name string) {
	t.Helper()
	if err == nil || !reflect.DeepEqual(got, UpdateStageMeasurement{}) {
		t.Fatalf("measurement did not refuse %q with a zero result", name)
	}
	if name != "" {
		if !strings.Contains(name, "/") {
			name = "payload/" + name
		}
		if !strings.HasSuffix(err.Error(), strconv.Quote(name)) {
			t.Fatalf("refusal did not identify the exact relative object %q", name)
		}
	}
}

func (f stageBudgetFixture) putBinding(t *testing.T, name string, revision uint64) {
	t.Helper()
	raw := bindingTestEncode(t, servicebinding.Record{
		Generation: name, Revision: revision, ActivationRevision: f.journal.Generations[f.active.Name].Revision,
	})
	bindingTestPut(t, f.input.root, servicebinding.FileName, raw)
}

func (f stageBudgetFixture) putEntry(t *testing.T, name string) {
	t.Helper()
	entry := filepath.Join(f.input.root, installationEntryName)
	if err := os.Remove(entry); !errors.Is(err, os.ErrNotExist) {
		managedTestOK(t, err)
	}
	entryTestLink(t, f.input.root, installationEntryName, installationEntryText(name, f.active.Host))
}

func (f stageBudgetFixture) putDescriptor(t *testing.T, name string) {
	t.Helper()
	bindingTestPut(t, f.input.root, bindingTestDescriptorName,
		bindingTestDescriptor(bindingTestSystemd, name, filepath.Join(f.input.root, installationEntryName)))
}

func (f stageBudgetFixture) putDetached(t *testing.T, sequence uint64, location update.StageLocation, mode os.FileMode, claimed bool) Generation {
	t.Helper()
	input := payloadNext(t, payloadInput(t), sequence)
	g, err := StageGeneration(t.Context(), input.v, input.state, input.set, input.components, input.archives, input.root)
	managedTestOK(t, err)
	key := g.Name
	if claimed {
		key = f.claim(t, sweepOrigin, g, location).Object()
	}
	src, dst := filepath.Join(input.root, "payload", g.Name), f.object(t, key)
	managedTestOK(t, os.MkdirAll(filepath.Dir(dst), 0700))
	managedTestOK(t, os.Chmod(src, 0700))
	managedTestOK(t, os.Rename(src, dst))
	managedTestOK(t, os.Chmod(dst, mode))
	return g
}

func TestUpdateStageBudgetPredictsRealSweep(t *testing.T) {
	for _, row := range []struct {
		name         string
		sequence     uint64
		generations  int
		staged, fits bool
		occupied     bool
		seed         func(*testing.T, stageBudgetFixture)
	}{
		{"three_retained_and_sealed_leftover", 4, 3, false, true, false, func(t *testing.T, f stageBudgetFixture) {
			f.putDetached(t, 8, update.StageIntroduced, 0500, true)
		}},
		{"three_retained_and_unsealed_leftover", 4, 3, false, true, false, func(t *testing.T, f stageBudgetFixture) {
			f.putDetached(t, 8, update.StageIntroduced, 0700, true)
		}},
		{"four_retained_and_new_target", 5, 4, false, false, false, nil},
		{"four_including_staged_target", 4, 4, true, true, true, nil},
		{"removable_target", 2, 1, false, true, false, func(t *testing.T, f stageBudgetFixture) {
			f.putDetached(t, f.next.Sequence, update.StageIntroduced, 0500, true)
		}},
		{"descriptor_retains_rowless_target", 2, 2, false, false, true, func(t *testing.T, f stageBudgetFixture) {
			target := f.putDetached(t, f.next.Sequence, update.StageIntroduced, 0500, false)
			f.putDescriptor(t, target.Name)
		}},
		{"builder_ticket_temporaries", 2, 1, false, true, false, func(t *testing.T, f stageBudgetFixture) {
			seedStageTicketCut(t, &f.stageFollowupFixture, 2)
			protected := f.claim(t, sweepOrigin, f.active, update.StageBuilder)
			f.tree(t, protected.Object(), 0700, false)
			managedTestWrite(t, f.object(t, ".handoff-tmp-7"), "abandoned handoff")
			managedTestWrite(t, f.object(t, "trust/.trust-state.json.pending"), "abandoned trust")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newStageBudgetFixture(t, row.sequence, row.staged, false)
			if row.seed != nil {
				row.seed(t, f)
			}
			// The exact budget is another boundary, independent of the folder cap.
			f.request.Budget = uint64(row.generations) * f.next.InventoryBytes
			if !row.staged {
				f.request.Budget += f.next.InventoryBytes
			}
			f.withMeasurement(t, func(public UpdateSession, private *updateSession, before UpdateObservation, request UpdateStageMeasurementRequest) {
				unchanged := f.checkReadOnly(t)
				prediction, err := public.MeasureUpdateStage(t.Context(), before, request)
				managedTestOK(t, err)
				want := PayloadCapacity{
					Generations: row.generations, InventoryBytes: uint64(row.generations) * f.next.InventoryBytes,
					Staged: row.staged, Fits: row.fits,
				}
				if prediction.PayloadCapacity != want {
					t.Fatalf("predicted capacity = %+v, want %+v", prediction.PayloadCapacity, want)
				}
				newBytes := f.next.InventoryBytes
				if row.occupied {
					newBytes = 0
				}
				if prediction.NewInventoryBytes != newBytes {
					t.Fatalf("new target needs %d inventory bytes, want %d", prediction.NewInventoryBytes, newBytes)
				}
				request.Budget--
				smaller, err := public.MeasureUpdateStage(t.Context(), before, request)
				managedTestOK(t, err)
				if smaller.Fits || smaller.Staged != row.staged || smaller.Generations != row.generations || smaller.InventoryBytes != want.InventoryBytes {
					t.Fatal("one byte less room changed the census or admitted an over-budget tree")
				}
				unchanged()
				managedTestOK(t, public.RestoreIdleNames(before.Journal))
				managedTestOK(t, private.sweepUpdateStage(f.request, row.staged))
				observed, err := readGenerationCapacity(f.input.root, f.next, f.request.Budget, before.Journal)
				managedTestOK(t, err)
				if observed != prediction.PayloadCapacity {
					t.Fatalf("post-sweep capacity = %+v, prediction = %+v", observed, prediction.PayloadCapacity)
				}
			})
		})
	}
}

func TestUpdateStageBudgetCurrentReferences(t *testing.T) {
	const missing = "stable-9-0123456789abcdef"
	for _, row := range []struct {
		name string
		edit func(*testing.T, stageBudgetFixture) string
	}{
		{"activated", func(t *testing.T, f stageBudgetFixture) string {
			dir := f.object(t, f.active.Name)
			managedTestOK(t, os.Chmod(dir, 0700))
			managedTestOK(t, os.RemoveAll(dir))
			return ""
		}},
		{"entry", func(t *testing.T, f stageBudgetFixture) string {
			f.putEntry(t, missing)
			return missing
		}},
		{"binding", func(t *testing.T, f stageBudgetFixture) string {
			f.putBinding(t, missing, 7)
			return missing
		}},
		{"descriptor", func(t *testing.T, f stageBudgetFixture) string {
			f.putDescriptor(t, missing)
			return missing
		}},
		{"target_row", func(t *testing.T, f stageBudgetFixture) string {
			dir := f.object(t, f.next.Name)
			managedTestOK(t, os.Chmod(dir, 0700))
			managedTestOK(t, os.RemoveAll(dir))
			return f.next.Name
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newStageBudgetFixture(t, 2, row.name == "target_row", false)
			name := row.edit(t, f)
			f.withMeasurement(t, func(public UpdateSession, _ *updateSession, before UpdateObservation, request UpdateStageMeasurementRequest) {
				unchanged := f.checkReadOnly(t)
				census := false
				work := stageBudgetWork{t.Context(), func() { census = census || stageStackContains("stageCensus") }}
				got, err := public.MeasureUpdateStage(work, before, request)
				requireStageBudgetRefusal(t, got, err, name)
				if census != (row.name == "target_row") {
					t.Fatal("current-reference refusal did not occur at its first deciding read")
				}
				unchanged()
			})
		})
	}
	t.Run("retired_row_without_tree", func(t *testing.T) {
		f := newStageBudgetFixture(t, 2, false, false)
		funnelSetHandoffRow(&f.journal, missing, "retired")
		row := f.journal.Generations[missing]
		row.Revision = 1
		trust, err := ReadInstallationTrust(f.input.root)
		managedTestOK(t, err)
		installed := trust.Installed[f.active.ManifestDigest]
		trust.Installed[row.StagingAnchor.Document] = installed
		row.StagingAnchor.Installed = installedCommitment(installed)
		f.journal.Generations[missing] = row
		updateReadWriteState(t, f.input.root, trust)
		updateProjectionPutJournal(t, f.input.root, f.journal)
		f.withMeasurement(t, func(public UpdateSession, _ *updateSession, before UpdateObservation, request UpdateStageMeasurementRequest) {
			unchanged := f.checkReadOnly(t)
			got, err := public.MeasureUpdateStage(t.Context(), before, request)
			managedTestOK(t, err)
			if got.Generations != 1 || got.InventoryBytes != f.active.InventoryBytes || !got.Fits || got.Staged {
				t.Fatal("a missing retired tree occupied retained capacity")
			}
			unchanged()
		})
	})
}

func TestUpdateStageBudgetProjectedReferences(t *testing.T) {
	for _, source := range []string{"entry", "binding", "descriptor"} {
		for _, ask := range []string{"claimed", "unclaimed", "colliding_builder"} {
			if source == "descriptor" && ask == "colliding_builder" {
				continue
			}
			t.Run(source+"/"+ask, func(t *testing.T) {
				f := newStageBudgetFixture(t, 2, false, false)
				generation := f.putDetached(t, 8, update.StageIntroduced, 0500, ask != "unclaimed")
				switch source {
				case "entry":
					f.putEntry(t, generation.Name)
				case "binding":
					f.putBinding(t, generation.Name, 7)
				case "descriptor":
					f.putDescriptor(t, generation.Name)
				}
				if ask == "colliding_builder" {
					builder := f.claim(t, sweepOrigin, generation, update.StageBuilder)
					f.tree(t, builder.Object(), 0700, false)
				}
				f.withMeasurement(t, func(public UpdateSession, private *updateSession, before UpdateObservation, request UpdateStageMeasurementRequest) {
					unchanged := f.checkReadOnly(t)
					got, err := public.MeasureUpdateStage(t.Context(), before, request)
					if source != "descriptor" && ask != "claimed" {
						requireStageBudgetRefusal(t, got, err, generation.Name)
						unchanged()
						return
					}
					managedTestOK(t, err)
					count := 1
					if source == "descriptor" {
						count = 2
					}
					if got.Generations != count || got.InventoryBytes != uint64(count)*f.next.InventoryBytes || !got.Fits || got.Staged {
						t.Fatal("capacity did not use the names after idle restoration")
					}
					unchanged()
					managedTestOK(t, public.RestoreIdleNames(before.Journal))
					managedTestOK(t, private.sweepUpdateStage(f.request, false))
					physical, err := readGenerationCapacity(f.input.root, f.next, f.request.Budget, before.Journal)
					managedTestOK(t, err)
					if got.PayloadCapacity != physical {
						t.Fatal("projected retained names disagreed with the actual sweep")
					}
				})
			})
		}
	}
}

func TestUpdateStageBudgetBindingMovements(t *testing.T) {
	for _, row := range []struct {
		name              string
		binding           uint64
		stale, descriptor bool
		basis, movements  uint64
	}{
		{"absent_without_descriptor", 0, false, false, 0, 0},
		{"create_with_installed_descriptor", 0, false, true, 0, 2},
		{"exact_without_descriptor", 7, false, false, 7, 1},
		{"stale_without_descriptor", 7, true, false, 7, 2},
		{"stale_maximum_with_installed_descriptor", math.MaxUint64, true, true, 0, 2},
		{"exact_maximum_without_descriptor", math.MaxUint64, false, false, math.MaxUint64, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newStageBudgetFixture(t, 2, false, false)
			if row.binding != 0 {
				generation := f.active
				if row.stale {
					generation = f.putDetached(t, 8, update.StageIntroduced, 0500, true)
				}
				f.putBinding(t, generation.Name, row.binding)
			}
			if row.descriptor {
				f.putDescriptor(t, f.marker.ID()+"-1")
			}
			f.withMeasurement(t, func(public UpdateSession, _ *updateSession, before UpdateObservation, request UpdateStageMeasurementRequest) {
				unchanged := f.checkReadOnly(t)
				got, err := public.MeasureUpdateStage(t.Context(), before, request)
				managedTestOK(t, err)
				if got.BindingBasis != row.basis || got.BindingMovements != row.movements {
					t.Fatalf("binding basis/movements = %d/%d, want %d/%d", got.BindingBasis, got.BindingMovements, row.basis, row.movements)
				}
				unchanged()
			})
		})
	}
}

func TestUpdateStageBudgetReadsTwiceBeforeStaging(t *testing.T) {
	f := newStageBudgetFixture(t, 2, false, false)
	f.withMeasurement(t, func(public UpdateSession, private *updateSession, before UpdateObservation, request UpdateStageMeasurementRequest) {
		unchanged := f.checkReadOnly(t)
		first, err := public.MeasureUpdateStage(t.Context(), before, request)
		managedTestOK(t, err)
		second, err := public.MeasureUpdateStage(t.Context(), before, request)
		managedTestOK(t, err)
		if !reflect.DeepEqual(first, second) || !first.Fits || private.stageStarted || private.stagePublication != nil {
			t.Fatal("read-only measurements consumed staging authority or returned different capacity")
		}
		unchanged()
		stage := f.request
		stage.Verifier = request.Verifier
		stage.CheckRoom = func() error { return nil }
		target, err := public.StageUpdate(stage)
		managedTestOK(t, err)
		if target.Name != f.next.Name {
			t.Fatal("staging after repeated measurements did not introduce the target")
		}
		record, err := os.ReadFile(filepath.Join(f.input.root, "trust", "trust-state.json"))
		managedTestOK(t, err)
		if first.TrustBytes != uint64(len(record)) {
			t.Fatalf("trust budget = %d bytes, staged trust = %d bytes", first.TrustBytes, len(record))
		}
	})
}

func TestUpdateStageBudgetMeasuresAcceptedHandoffAndTrust(t *testing.T) {
	for _, row := range []struct {
		name      string
		prestaged bool
	}{
		{"new", false},
		{"prestaged", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newStageBudgetFixture(t, 2, row.prestaged, false)
			f.withMeasurement(t, func(public UpdateSession, private *updateSession, before UpdateObservation, request UpdateStageMeasurementRequest) {
				wantHandoff, err := MeasureUpdateHandoff(before, request.Host, request.Anchor, request.Binding)
				managedTestOK(t, err)
				trust, err := json.Marshal(private.input.state)
				managedTestOK(t, err)
				unchanged := f.checkReadOnly(t)
				// The public verifier identifies the accepted set. The measuring
				// session has its own checker and accepted roots.
				request.Verifier.options.Roots = nil
				got, err := public.MeasureUpdateStage(t.Context(), before, request)
				managedTestOK(t, err)
				if got.Handoff != wantHandoff || got.TrustBytes != uint64(len(trust)) {
					t.Fatalf("budget = (%+v, %d), want (%+v, %d)", got.Handoff, got.TrustBytes, wantHandoff, len(trust))
				}
				unchanged()
			})
		})
	}
}

func TestUpdateStageBudgetRefusesInvalidProspectiveImages(t *testing.T) {
	for _, row := range []struct {
		name      string
		prestaged bool
		change    func(*UpdateStageMeasurementRequest)
	}{
		{"binding_one_byte_short", false, func(r *UpdateStageMeasurementRequest) { r.Binding = r.Binding[1:] }},
		{"binding_one_byte_long", false, func(r *UpdateStageMeasurementRequest) { r.Binding += "1" }},
		{"unadmitted_anchor", false, func(r *UpdateStageMeasurementRequest) { r.Anchor.Installed = bridgeTestDigest("2") }},
		{"zero_unit_prestaged", true, func(r *UpdateStageMeasurementRequest) { r.Unit = 0 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newStageBudgetFixture(t, 2, row.prestaged, false)
			f.withMeasurement(t, func(public UpdateSession, _ *updateSession, before UpdateObservation, request UpdateStageMeasurementRequest) {
				unchanged := f.checkReadOnly(t)
				row.change(&request)
				got, err := public.MeasureUpdateStage(t.Context(), before, request)
				requireStageBudgetRefusal(t, got, err, "")
				unchanged()
			})
		})
	}
}

func TestUpdateStageBudgetAcceptedInputRefusals(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*UpdateObservation, *UpdateStageMeasurementRequest)
		reason Reason
	}{
		{"expected_observation", func(o *UpdateObservation, _ *UpdateStageMeasurementRequest) { o.Activated = "" }, ReasonStateInvalid},
		{"verifier", func(_ *UpdateObservation, r *UpdateStageMeasurementRequest) {
			other := *r.Verifier
			r.Verifier = &other
		}, ReasonNotInstalled},
		{"document", func(_ *UpdateObservation, r *UpdateStageMeasurementRequest) {
			r.Set.Document = bytes.Clone(r.Set.Document)
			r.Set.Document[0] ^= 1
		}, ReasonNotInstalled},
		{"envelope", func(_ *UpdateObservation, r *UpdateStageMeasurementRequest) {
			r.Set.Envelope = bytes.Clone(r.Set.Envelope)
			r.Set.Envelope[0] ^= 1
		}, ReasonNotInstalled},
		{"component", func(_ *UpdateObservation, r *UpdateStageMeasurementRequest) {
			r.Components = append([]Component(nil), r.Components...)
			r.Components[0].Version = "other"
		}, ReasonMixedSet},
		{"signed_host", func(_ *UpdateObservation, r *UpdateStageMeasurementRequest) { r.Host.Size++ }, ReasonPayloadIdentity},
		{"claims_missing", func(_ *UpdateObservation, r *UpdateStageMeasurementRequest) { r.Members = nil }, ReasonStateInvalid},
		{"claims_failed", func(_ *UpdateObservation, r *UpdateStageMeasurementRequest) {
			r.MembersErr = errors.New("pending claims read failed")
		}, ReasonStateInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newStageBudgetFixture(t, 2, false, false)
			f.withMeasurement(t, func(public UpdateSession, private *updateSession, before UpdateObservation, request UpdateStageMeasurementRequest) {
				unchanged := f.checkReadOnly(t)
				if row.reason == ReasonNotInstalled {
					// Calibrate a verifier-entry sentinel that refuses before
					// inspecting the document or envelope.
					private.input.checker.options.Roots = nil
					got, err := public.MeasureUpdateStage(t.Context(), before, request)
					requireStageBudgetRefusal(t, got, err, "")
					if reasonOf(err) != ReasonNoTrustRoot {
						t.Fatal("accepted-input fixture did not reach the verifier-entry sentinel")
					}
				}
				row.change(&before, &request)
				census := false
				work := stageBudgetWork{t.Context(), func() { census = census || stageStackContains("stageCensus") }}
				got, err := public.MeasureUpdateStage(work, before, request)
				requireStageBudgetRefusal(t, got, err, "")
				if census {
					t.Fatal("census started after an accepted-input or observation mismatch")
				}
				if reasonOf(err) != row.reason {
					t.Fatalf("refusal reason = %s, want %s at the changed operand", reasonOf(err), row.reason)
				}
				unchanged()
			})
		})
	}
	t.Run("equal_valued_other_issuer", func(t *testing.T) {
		f := newStageBudgetFixture(t, 2, false, false)
		var foreign UpdateObservation
		managedTestOK(t, WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(public UpdateSession, _ TrustState) error {
			foreign = stagePublishObservation(t, public)
			return nil
		}))
		f.withMeasurement(t, func(public UpdateSession, _ *updateSession, before UpdateObservation, request UpdateStageMeasurementRequest) {
			if !reflect.DeepEqual(foreign, before) || foreign.switchSeal.issuer == before.switchSeal.issuer {
				t.Fatal("fixture does not have two identical observations from different issuers")
			}
			unchanged := f.checkReadOnly(t)
			got, err := public.MeasureUpdateStage(t.Context(), foreign, request)
			requireStageBudgetRefusal(t, got, err, "")
			unchanged()
		})
	})
}

type stageBudgetWork struct {
	context.Context
	check func()
}

func (w stageBudgetWork) Err() error {
	w.check()
	return w.Context.Err()
}

func TestUpdateStageBudgetObservationChangedDuringRead(t *testing.T) {
	f := newStageBudgetFixture(t, 2, false, false)
	f.withMeasurement(t, func(public UpdateSession, _ *updateSession, before UpdateObservation, request UpdateStageMeasurementRequest) {
		var unchanged func()
		work := stageBudgetWork{t.Context(), func() {
			if unchanged == nil && stageStackContains("stageCensus") {
				// Replace with the same bytes so only the held identity changes.
				selectionReplaceSameBytes(t, filepath.Join(f.input.root, "trust", "trust-state.json"))
				unchanged = f.checkReadOnly(t)
			}
		}}
		got, err := public.MeasureUpdateStage(work, before, request)
		if unchanged == nil {
			t.Fatal("measurement never reached the census in WORK")
		}
		requireStageBudgetRefusal(t, got, err, "")
		if reasonOf(err) != ReasonStateInvalid {
			t.Fatalf("changed held observation gave %s", reasonOf(err))
		}
		unchanged()
	})
}

func TestUpdateStageBudgetObservesHoldsAtBothEnds(t *testing.T) {
	for _, end := range []string{"initial", "final"} {
		for index, hold := range []string{"handoff", "trust", "channel", "host", "installation", "operation_pair"} {
			t.Run(end+"/"+hold, func(t *testing.T) {
				f := newStageBudgetFixture(t, 2, false, false)
				var losePair func() error
				pair := updatePairTestAdapter{UpdateOperationPair: f.pair, revalidate: func(ctx context.Context, root string) error {
					if losePair != nil {
						if err := losePair(); err != nil {
							return err
						}
					}
					return f.pair.RevalidatePair(ctx, root)
				}}
				sessionErr := f.measurementSessionWithPair(t, pair, func(public UpdateSession, private *updateSession, before UpdateObservation, request UpdateStageMeasurementRequest) {
					census := false
					work := stageBudgetWork{t.Context(), func() {
						census = census || stageStackContains("stageCensus")
					}}
					lost := errors.New("measurement lost a held fence")
					injected := 0
					loss := func() error {
						if stageStackContains("issueSwitchObservation") && (end == "final") == census {
							injected++
							return lost
						}
						return nil
					}
					switch hold {
					case "operation_pair":
						losePair = loss
					case "installation":
						original := private.checkOuter
						private.checkOuter = func(ctx context.Context) error {
							if err := loss(); err != nil {
								return err
							}
							return original(ctx)
						}
						defer func() { private.checkOuter = original }()
					default:
						guards := private.writer.fences.guards
						original := guards[index]
						guards[index] = selectionFenceHook{original, loss}
						defer func() { guards[index] = original }()
					}
					unchanged := f.checkReadOnly(t)
					got, err := public.MeasureUpdateStage(work, before, request)
					requireStageBudgetRefusal(t, got, err, "")
					if injected == 0 || census != (end == "final") {
						t.Fatal("measurement did not refuse at the chosen hold boundary")
					}
					unchanged()
				})
				if sessionErr == nil {
					t.Fatal("session exit did not retain the lost fence")
				}
			})
		}
	}
}

func stageBudgetNestedWalk() bool {
	var stack [32]uintptr
	n := runtime.Callers(2, stack[:])
	frames := runtime.CallersFrames(stack[:n])
	walkers := 0
	for {
		frame, more := frames.Next()
		if strings.HasSuffix(frame.Function, ".stageTree.func1") {
			walkers++
		}
		if !more {
			return walkers >= 2
		}
	}
}

func TestUpdateStageBudgetCancelsInsideCensus(t *testing.T) {
	for _, row := range []struct {
		name   string
		inside func() bool
		limit  int
	}{
		{"census", func() bool { return stageStackContains("stageCensus") && !stageStackContains("inspectStage") }, 1},
		{"nested_walk", stageBudgetNestedWalk, 1},
		{"same_long_file_hash", func() bool { return stageStackContains("Read") && stageStackContains("checkStageInventory") }, 8},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newStageBudgetFixture(t, 2, true, true)
			f.withMeasurement(t, func(public UpdateSession, _ *updateSession, before UpdateObservation, request UpdateStageMeasurementRequest) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				checks, continued := 0, 0
				work := stageBudgetWork{ctx, func() {
					if row.inside() {
						checks++
						if checks == row.limit {
							cancel()
						} else if checks > row.limit {
							continued++
						}
					}
				}}
				unchanged := f.checkReadOnly(t)
				got, err := public.MeasureUpdateStage(work, before, request)
				requireStageBudgetRefusal(t, got, err, "")
				if checks < row.limit || continued != 0 {
					t.Fatalf("WORK cancellation used %d boundary checks and %d checks after cancellation", checks, continued)
				}
				unchanged()
			})
		})
	}
}

func TestUpdateStageBudgetCensusRefusals(t *testing.T) {
	for _, row := range []struct {
		name   string
		seed   func(*testing.T, stageBudgetFixture) string
		staged bool
	}{
		{"actionable_before_foreign", func(t *testing.T, f stageBudgetFixture) string {
			managedTestWrite(t, f.object(t, ".handoff-tmp-7"), "actionable")
			const name = "zz-foreign"
			managedTestWrite(t, filepath.Join(f.input.root, "payload", name), "unexplained")
			return "payload/" + name
		}, false},
		{"foreign_builder", func(t *testing.T, f stageBudgetFixture) string {
			name := "journal/updates/" + sweepOrigin + "/build/sweep"
			dir := filepath.Join(f.input.root, filepath.FromSlash(name))
			managedTestOK(t, os.MkdirAll(dir, 0700))
			return name
		}, false},
		{"unclaimed_sweep_place", func(t *testing.T, f stageBudgetFixture) string {
			name := "journal/updates/" + sweepOrigin + "/sweep/unclaimed"
			dir := filepath.Join(f.input.root, filepath.FromSlash(name))
			managedTestOK(t, os.MkdirAll(dir, 0700))
			return name
		}, false},
		{"private_coverage_sorted", func(_ *testing.T, f stageBudgetFixture) string {
			for _, name := range []string{"z.json", "a.json"} {
				f.records[filepath.Join(f.input.root, "journal", "updates", sweepOrigin, "claims", name)] = update.StageMember{Invalid: true}
			}
			return "journal/updates/" + sweepOrigin + "/claims/a.json"
		}, false},
		{"partial_final", func(t *testing.T, f stageBudgetFixture) string {
			claim := f.claim(t, sweepOrigin, f.next, update.StageIntroduced)
			f.tree(t, claim.Object(), 0700, false)
			return f.next.Name
		}, false},
		{"retained_unsealed", func(t *testing.T, f stageBudgetFixture) string {
			for name := range f.journal.Generations {
				if name != f.active.Name {
					managedTestOK(t, os.Chmod(f.object(t, name), 0700))
					return name
				}
			}
			t.Fatal("fixture needs a retained non-target generation")
			return ""
		}, false},
		{"sealed_unclaimed_target_wrong_mode", func(t *testing.T, f stageBudgetFixture) string {
			file := filepath.Join(f.object(t, f.next.Name), filepath.FromSlash(f.next.Host))
			managedTestOK(t, os.Chmod(file, 0644))
			return f.next.Name
		}, true},
		{"sealed_unclaimed_target_wrong_size", func(t *testing.T, f stageBudgetFixture) string {
			file := filepath.Join(f.object(t, f.next.Name), filepath.FromSlash(f.next.Host))
			managedTestOK(t, os.Truncate(file, 1))
			return f.next.Name
		}, true},
		{"sealed_unclaimed_target_changed", func(t *testing.T, f stageBudgetFixture) string {
			file := filepath.Join(f.object(t, f.next.Name), filepath.FromSlash(f.next.Host))
			body, err := os.ReadFile(file)
			managedTestOK(t, err)
			body[0] ^= 1
			managedTestOK(t, os.WriteFile(file, body, 0755))
			return f.next.Name
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newStageBudgetFixture(t, 3, row.staged, false)
			name := row.seed(t, f)
			f.withMeasurement(t, func(public UpdateSession, _ *updateSession, before UpdateObservation, request UpdateStageMeasurementRequest) {
				unchanged := f.checkReadOnly(t)
				got, err := public.MeasureUpdateStage(t.Context(), before, request)
				requireStageBudgetRefusal(t, got, err, name)
				if strings.Contains(err.Error(), f.input.root) {
					t.Fatal("census refusal exposed an absolute private key")
				}
				unchanged()
			})
		})
	}
	t.Run("own_claim_depends_on_known_operation", func(t *testing.T) {
		f := newStageBudgetFixture(t, 2, false, false)
		f.claim(t, sweepIssuer, f.next, update.StageIntroduced)
		f.withMeasurement(t, func(public UpdateSession, _ *updateSession, before UpdateObservation, request UpdateStageMeasurementRequest) {
			unchanged := f.checkReadOnly(t)
			got, err := public.MeasureUpdateStage(t.Context(), before, request)
			managedTestOK(t, err)
			if !got.Fits || got.Staged {
				t.Fatal("unknown operation did not allow an attributable absent target")
			}
			request.Operation = sweepIssuer
			got, err = public.MeasureUpdateStage(t.Context(), before, request)
			requireStageBudgetRefusal(t, got, err, f.next.Name)
			unchanged()
		})
	})
}

func TestUpdateStageBudgetSharedExamination(t *testing.T) {
	const pending = ".handoff.json.pending"
	for _, row := range []struct {
		name   string
		key    string
		member update.StageMember
		seen   map[string]update.StageObservation
		synced map[string]bool
		step   update.StageStep
		refuse bool
		// leftover is the entry that the refusal gives to the person.
		leftover string
	}{
		{"missing_supplied_member", "stable-2-0011223344556677", update.StageMember{}, nil, nil, 0, true, ""},
		{"normalizes_present_temporary", pending, update.StageMember{}, map[string]update.StageObservation{
			pending: {Kind: update.StageWhole, Object: pending, PayloadTemporary: true},
		}, nil, update.StageDelete, false, ""},
		{"raw_absent_is_not_synced", pending, update.StageMember{}, map[string]update.StageObservation{
			pending: {Kind: update.StageAbsent, Object: pending, PayloadTemporary: true, OriginalSynced: true},
		}, nil, update.StageSync, false, ""},
		{"accepts_proved_absence", pending, update.StageMember{}, map[string]update.StageObservation{
			pending: {Kind: update.StageAbsent, Object: pending, PayloadTemporary: true},
		}, map[string]bool{pending: true}, update.StageKeep, false, ""},
		{"partial_final_even_when_retained", "stable-2-0011223344556677", update.StageMember{}, map[string]update.StageObservation{
			"stable-2-0011223344556677": {Kind: update.StagePartial, Retained: true},
		}, nil, 0, true, ""},
		{"foreign_entry", "stable-2-0011223344556677", update.StageMember{}, map[string]update.StageObservation{
			"stable-2-0011223344556677": {Kind: update.StageAbsent, Object: "stable-2-0011223344556677"},
			"someone-else":              {Kind: update.StageForeign},
		}, nil, 0, true, "payload/someone-else"},
		{"foreign_sweep_place", "stable-2-0011223344556677", update.StageMember{}, map[string]update.StageObservation{
			"stable-2-0011223344556677":               {Kind: update.StageAbsent, Object: "stable-2-0011223344556677"},
			"update_aaaaaaaaaaaaaaaa/sweep/something": {Kind: update.StageForeign, Object: "journal/updates/update_aaaaaaaaaaaaaaaa/sweep/something"},
		}, nil, 0, true, "journal/updates/update_aaaaaaaaaaaaaaaa/sweep/something"},
		{"own_recorded_entry", "stable-2-0011223344556677", update.StageMember{Invalid: true}, map[string]update.StageObservation{
			"stable-2-0011223344556677": {Kind: update.StageWhole},
		}, nil, 0, true, ""},
		{"own_partial_temporary", "stable-2-0011223344556677", update.StageMember{}, map[string]update.StageObservation{
			"stable-2-0011223344556677": {Kind: update.StageAbsent, Object: "stable-2-0011223344556677"},
			pending:                     {Kind: update.StageForeign, Object: pending, PayloadTemporary: true},
		}, nil, 0, true, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			key, step, err := examineStageCensus(t.Context(), t.TempDir(), "", false,
				map[string]update.StageMember{row.key: row.member}, row.seen, row.synced)
			if row.refuse {
				name := row.leftover
				if name == "" && !strings.HasPrefix(row.name, "own_partial") {
					name = row.key
				}
				if !errors.Is(err, ReasonStateInvalid) || !strings.Contains(err.Error(), name) {
					t.Fatal("shared examination did not identify the unexplained object")
				}
				var leftover UpdateStageLeftover
				if errors.As(err, &leftover); leftover.Object != row.leftover {
					t.Fatalf("the refusal gives the person %q, want %q", leftover.Object, row.leftover)
				}
				return
			}
			managedTestOK(t, err)
			if row.step != update.StageKeep && (step != row.step || key != row.key) || row.step == update.StageKeep && key != "" {
				t.Fatalf("shared examination action = %q/%v, want %q/%v", key, step, row.key, row.step)
			}
		})
	}
}

func TestUpdateStageBudgetStagedTreeComparisons(t *testing.T) {
	f := newStageBudgetFixture(t, 2, true, false)
	f.withMeasurement(t, func(public UpdateSession, _ *updateSession, before UpdateObservation, request UpdateStageMeasurementRequest) {
		unchanged := f.checkReadOnly(t)
		loaded, err := LoadGeneration(f.input.root, f.next.Name)
		managedTestOK(t, err)
		if !sameStagedUpdateGeneration(loaded, f.next, request.Anchor) {
			t.Fatal("fixture's exact staged tree does not match")
		}
		for _, row := range []struct {
			name   string
			change func(*Generation)
		}{
			{"document", func(g *Generation) { g.ManifestDigest = f.active.ManifestDigest }},
			{"inventory_digest", func(g *Generation) { g.InventoryDigest = digestBytes([]byte("changed inventory")) }},
			{"inventory_bytes", func(g *Generation) { g.InventoryBytes++ }},
			{"os", func(g *Generation) { g.OS = "darwin" }},
			{"architecture", func(g *Generation) { g.Arch = "arm64" }},
			{"retained_authority", func(g *Generation) { g.Trust.Installed = nil }},
		} {
			t.Run(row.name, func(t *testing.T) {
				changed := loaded
				row.change(&changed)
				if sameStagedUpdateGeneration(changed, f.next, request.Anchor) {
					t.Fatal("staged comparison admitted the changed operand")
				}
			})
		}
		row := before.Journal.Generations[f.next.Name]
		if !stagedUpdateRow(row, request.Anchor, f.next) {
			t.Fatal("fixture's exact staged row does not match")
		}
		t.Run("row_state", func(t *testing.T) {
			changed := row
			changed.State = "superseded"
			if stagedUpdateRow(changed, request.Anchor, f.next) {
				t.Fatal("staged comparison admitted a non-staged row")
			}
		})
		t.Run("row_anchor", func(t *testing.T) {
			changed := request
			changed.Anchor.Installed = digestBytes([]byte("wrong installed commitment"))
			got, err := public.MeasureUpdateStage(t.Context(), before, changed)
			requireStageBudgetRefusal(t, got, err, f.next.Name)
		})
		t.Run("row_anchor_operand", func(t *testing.T) {
			changed := row
			changed.StagingAnchor.Installed = digestBytes([]byte("wrong installed commitment"))
			if stagedUpdateRow(changed, request.Anchor, f.next) {
				t.Fatal("staged row comparison admitted a different row anchor")
			}
		})
		t.Run("anchor_document", func(t *testing.T) {
			changed := f.next
			changed.ManifestDigest = f.active.ManifestDigest
			if stagedUpdateRow(row, request.Anchor, changed) {
				t.Fatal("staged row comparison admitted the wrong target document")
			}
		})
		t.Run("anchor_authority", func(t *testing.T) {
			changed := f.next
			changed.Trust.Installed = nil
			if stagedUpdateRow(row, request.Anchor, changed) {
				t.Fatal("staged row comparison admitted missing target authority")
			}
		})
		unchanged()
	})
}

func TestUpdateStageBudgetWorkAtBothEnds(t *testing.T) {
	for _, end := range []string{"entry", "return"} {
		t.Run(end, func(t *testing.T) {
			f := newStageBudgetFixture(t, 2, false, false)
			f.withMeasurement(t, func(public UpdateSession, private *updateSession, before UpdateObservation, request UpdateStageMeasurementRequest) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				inCensus, entered, completed := false, false, false
				work := stageBudgetWork{ctx, func() {
					inCensus = inCensus || stageStackContains("stageCensus")
				}}
				original := private.checkOuter
				private.checkOuter = func(ctx context.Context) error {
					if stageStackContains("issueSwitchObservation") {
						if ctx != t.Context() {
							t.Fatal("measurement checked the held observation outside OPERATION")
						}
						entered = true
						if inCensus {
							completed = true
							cancel()
						}
					}
					return original(ctx)
				}
				defer func() { private.checkOuter = original }()
				if end == "entry" {
					cancel()
				}
				unchanged := f.checkReadOnly(t)
				got, err := public.MeasureUpdateStage(work, before, request)
				requireStageBudgetRefusal(t, got, err, "")
				if !errors.Is(err, context.Canceled) || entered != (end == "return") || completed != entered {
					t.Fatal("WORK did not stop the measurement at the requested boundary")
				}
				unchanged()
			})
		})
	}
}

func stageBudgetTreeFixture(t *testing.T, unit uint64) stageBudgetFixture {
	t.Helper()
	f := newStageBudgetFixture(t, 1, true, false)
	manifest, err := ParseComponentSet(f.input.set.Document)
	managedTestOK(t, err)
	manifest.ReleaseSequence = 2
	for i := range manifest.Platforms[0].Components {
		component := &manifest.Platforms[0].Components[i]
		if component.Role != "app" {
			continue
		}
		var packed bytes.Buffer
		gz, err := gzip.NewWriterLevel(&packed, gzip.NoCompression)
		managedTestOK(t, err)
		tw := tar.NewWriter(gz)
		component.Inventory = nil
		component.Ownership.PackageOwnedPaths = []string{}
		component.Ownership.PrivatePayloadPaths = nil
		for _, file := range []struct {
			name string
			size uint64
		}{
			{"shared/bin/large", unit + 1},
			{"shared/bin/small", 1},
			{"shared/empty", 0},
		} {
			body := bytes.Repeat([]byte("x"), int(file.size))
			managedTestOK(t, tw.WriteHeader(&tar.Header{
				Name: file.name, Size: int64(file.size), Mode: 0644, Format: tar.FormatUSTAR,
			}))
			_, err := tw.Write(body)
			managedTestOK(t, err)
			component.Inventory = append(component.Inventory, InventoryEntry{
				Path: file.name, Size: file.size, SHA256: digestBytes(body), Mode: "0644",
			})
			component.Ownership.PrivatePayloadPaths = append(component.Ownership.PrivatePayloadPaths, file.name)
		}
		managedTestOK(t, tw.Close())
		managedTestOK(t, gz.Close())
		component.Archive.Size, component.Archive.SHA256 = uint64(packed.Len()), digestBytes(packed.Bytes())
		archive := filepath.Join(t.TempDir(), component.Archive.Name)
		managedTestOK(t, os.WriteFile(archive, packed.Bytes(), 0600))
		f.input.archives[component.Role] = archive
		file, err := os.Open(archive)
		managedTestOK(t, err)
		t.Cleanup(func() { managedTestOK(t, file.Close()) })
		f.request.Archives[component.Role] = file
	}
	key, _ := verifierFixtureKey(t, "release-1")
	f.input.set.Document, f.input.set.Envelope = verifierSign(t, manifest, "component_set", key)
	manifest, err = ParseComponentSet(f.input.set.Document)
	managedTestOK(t, err)
	f.input.components = manifest.Platforms[0].Components
	verifierAssertReason(t, f.input.v.AcceptSet(f.input.set.Document, f.input.set.Envelope, f.input.components), ReasonAccepted)
	f.next, err = checkStage(f.input.v, f.input.state, f.input.set, f.input.components, f.input.root)
	managedTestOK(t, err)
	f.setDir = writeUpdateInput(t, f.input)
	f.request.Set, f.request.Components = f.input.set, f.input.components
	return f
}

func TestUpdateStageBudgetTreeMatchesBuild(t *testing.T) {
	const unit uint64 = 512
	for _, row := range []struct {
		name, operation string
		parentExists    bool
	}{
		{"unknown_operation", "", false},
		{"new_parent", sweepIssuer, false},
		{"existing_parent", sweepIssuer, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := stageBudgetTreeFixture(t, unit)
			parent := filepath.Join(f.input.root, "journal", "updates", f.request.Operation, "build")
			if row.parentExists {
				managedTestOK(t, os.Mkdir(parent, 0700))
			}
			f.withMeasurement(t, func(public UpdateSession, _ *updateSession, before UpdateObservation, request UpdateStageMeasurementRequest) {
				request.Unit, request.Operation = unit, row.operation
				unchanged := f.checkReadOnly(t)
				got, err := public.MeasureUpdateStage(t.Context(), before, request)
				managedTestOK(t, err)
				if !got.Fits || got.Staged || got.NewInventoryBytes != f.next.InventoryBytes {
					t.Fatal("measurement did not retain the separate authenticated inventory amount")
				}
				unchanged()
				stage := f.request
				stage.Verifier = request.Verifier
				stage.CheckRoom = t.Context().Err
				g, err := public.StageUpdate(stage)
				managedTestOK(t, err)
				if g.Name != f.next.Name || !sweepExists(t, parent) {
					t.Fatal("staging did not build and introduce the measured generation")
				}
				var blocks, inodes uint64
				if !row.parentExists {
					blocks, inodes = 1, 1
				}
				managedTestOK(t, filepath.WalkDir(f.object(t, g.Name), func(_ string, entry fs.DirEntry, err error) error {
					if err != nil {
						return err
					}
					inodes++
					if entry.IsDir() {
						blocks++
						return nil
					}
					info, err := entry.Info()
					if err == nil {
						blocks += (uint64(info.Size()) + unit - 1) / unit
					}
					return err
				}))
				if got.TreeBlocks != blocks {
					t.Fatalf("predicted %d blocks, built tree uses %d", got.TreeBlocks, blocks)
				}
				if got.TreeInodes != inodes {
					t.Fatalf("predicted %d inodes, built tree uses %d", got.TreeInodes, inodes)
				}
			})
		})
	}
	t.Run("prestaged", func(t *testing.T) {
		f := newStageBudgetFixture(t, 2, true, false)
		f.withMeasurement(t, func(public UpdateSession, _ *updateSession, before UpdateObservation, request UpdateStageMeasurementRequest) {
			got, err := public.MeasureUpdateStage(t.Context(), before, request)
			managedTestOK(t, err)
			if !got.Staged || !got.Fits || got.NewInventoryBytes != 0 || got.TreeBlocks != 0 || got.TreeInodes != 0 {
				t.Fatal("an exact staged target was charged a second tree")
			}
		})
	})
}

func TestUpdateStageBudgetTreeWalkLimits(t *testing.T) {
	makeGeneration := func(paths []string) Generation {
		component := GenerationComponent{Directory: "app"}
		for _, name := range paths {
			if !ValidPath(name) {
				t.Fatal("fixture path is invalid before adding the component prefix")
			}
			component.Component.Inventory = append(component.Component.Inventory, InventoryEntry{Path: name})
		}
		return Generation{Components: []GenerationComponent{component}}
	}
	// The generation root is a node even though it has no relative path.
	// The component directory and metadata file take two more nodes.
	nodePaths := make([]string, (stageEntryLimit-3+stageDepthLimit-2)/(stageDepthLimit-1))
	remaining := stageEntryLimit - 3
	for i := range nodePaths {
		parts := min(remaining, stageDepthLimit-1)
		nodePaths[i] = strconv.Itoa(i) + "/" + strings.Repeat("p/", parts-2) + "leaf"
		remaining -= parts
	}
	longPrefix := strings.Repeat(strings.Repeat("p", 200)+"/", 5)
	for _, row := range []struct {
		name  string
		paths []string
	}{
		{"prefixed_path", []string{longPrefix + strings.Repeat("f", 1024-len("app/")-len(longPrefix))}},
		{"prefixed_depth", []string{strings.Repeat("p/", stageDepthLimit-2) + "file"}},
		{"total_nodes", nodePaths},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, _, err := measureUpdateStageTree(t.Context(), 512, false, makeGeneration(row.paths))
			managedTestOK(t, err)
			oneTooMany := slices.Clone(row.paths)
			last := len(oneTooMany) - 1
			if row.name == "prefixed_path" {
				oneTooMany[last] += "x"
			} else {
				oneTooMany[last] = "p/" + oneTooMany[last]
			}
			if _, _, err := measureUpdateStageTree(t.Context(), 512, false, makeGeneration(oneTooMany)); err == nil {
				t.Fatal("measurement admitted one more than the tree walk allows")
			}
		})
	}
	t.Run("zero_allocation_unit", func(t *testing.T) {
		if blocks, inodes, err := measureUpdateStageTree(t.Context(), 0, false, makeGeneration([]string{"file"})); err == nil || blocks != 0 || inodes != 0 {
			t.Fatal("invalid allocation unit returned usable amounts")
		}
	})
	t.Run("block_count_overflow", func(t *testing.T) {
		g := makeGeneration([]string{"file"})
		g.Components[0].Component.Inventory[0].Size = math.MaxUint64
		if blocks, inodes, err := measureUpdateStageTree(t.Context(), 1, false, g); err == nil || blocks != 0 || inodes != 0 {
			t.Fatal("overflowing tree allocation returned usable amounts")
		}
	})
	t.Run("duplicate_component_directory", func(t *testing.T) {
		first := GenerationComponent{Directory: "worker", Component: Component{Inventory: []InventoryEntry{{Path: "first"}}}}
		second := GenerationComponent{Directory: "worker", Component: Component{Inventory: []InventoryEntry{{Path: "second"}}}}
		g := Generation{Components: []GenerationComponent{first, second}}
		if blocks, inodes, err := measureUpdateStageTree(t.Context(), 512, false, g); err == nil || blocks != 0 || inodes != 0 {
			t.Fatal("measurement admitted a tree whose builder would create the same component directory twice")
		}
	})
}

func TestUpdateStageBudgetMetadataWriterLimit(t *testing.T) {
	f := newStageBudgetFixture(t, 2, false, false)
	f.withMeasurement(t, func(_ UpdateSession, private *updateSession, _ UpdateObservation, _ UpdateStageMeasurementRequest) {
		trust, err := json.Marshal(f.next.Trust)
		managedTestOK(t, err)
		if len(trust) >= MaxComponentSetBytes {
			t.Fatal("metadata limit fixture requires a small accepted trust state")
		}
		g := f.next
		raw, err := json.Marshal(g)
		managedTestOK(t, err)
		// Pad only the Generation supplied to the encoder so the two rows differ
		// by one byte and both carry unchanged accepted trust.
		g.Host += strings.Repeat("x", maxStateBytes-len(raw))
		for _, extra := range []string{"", "x"} {
			name := "at_limit"
			if extra != "" {
				name = "one_byte_over"
			}
			t.Run(name, func(t *testing.T) {
				candidate := g
				candidate.Host += extra
				raw, err := json.Marshal(candidate)
				managedTestOK(t, err)
				if len(raw) != maxStateBytes+len(extra) {
					t.Fatal("fixture did not hit the exact generation metadata boundary")
				}
				dir, err := os.Open(t.TempDir())
				managedTestOK(t, err)
				t.Cleanup(func() { managedTestOK(t, dir.Close()) })
				blocks, inodes, measureErr := measureUpdateStageTree(t.Context(), 512, false, candidate)
				writeErr := private.writeStageMetadata(dir, candidate)
				name := filepath.Join(dir.Name(), "generation.json")
				if extra == "" {
					managedTestOK(t, measureErr)
					managedTestOK(t, writeErr)
					info, err := os.Stat(name)
					managedTestOK(t, err)
					if info.Size() != maxStateBytes {
						t.Fatal("writer did not encode the complete boundary metadata")
					}
				} else if measureErr != ReasonStateInvalid || writeErr != ReasonStateInvalid || blocks != 0 || inodes != 0 || sweepExists(t, name) {
					t.Fatal("oversized generation metadata returned usable amounts or reached the writer")
				}
			})
		}
	})
}
