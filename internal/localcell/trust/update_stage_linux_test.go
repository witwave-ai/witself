package trust

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

type stageCutFixture struct {
	input    payloadFixtureInput
	setDir   string
	next     Generation
	marker   *InstallationHold
	pair     *localcell.UpdateHold
	records  map[string]update.StageMember
	request  UpdateStageRequest
	tickets  int
	steps    []update.StageStep
	stageErr error
}

func newStageCutFixture(t *testing.T) *stageCutFixture {
	t.Helper()
	return newStageCutFixtureAtSequence(t, 2)
}

func newStageCutFixtureAtSequence(t *testing.T, sequence uint64) *stageCutFixture {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	input := payloadInput(t)
	for n := uint64(1); n < sequence; n++ {
		_, err := StageGeneration(t.Context(), input.v, input.state, input.set, input.components, input.archives, input.root)
		requireInstallationPublishFixture(t, err)
		input = payloadNext(t, input, n+1)
	}
	next, err := checkStage(input.v, input.state, input.set, input.components, input.root)
	requireInstallationPublishFixture(t, err)
	archives := make(map[string]*os.File)
	for role, name := range input.archives {
		file, err := os.Open(name)
		requireInstallationPublishFixture(t, err)
		t.Cleanup(func() { requireInstallationPublishFixture(t, file.Close()) })
		archives[role] = file
	}
	for _, operation := range []string{sweepOrigin, sweepIssuer} {
		requireInstallationPublishFixture(t, os.MkdirAll(filepath.Join(input.root, "journal", "updates", operation), 0700))
	}
	marker, pair := updateSessionHolds(t, input.root)
	f := &stageCutFixture{input: input, setDir: writeUpdateInput(t, input), next: next, marker: marker, pair: pair, records: map[string]update.StageMember{}}
	f.request = UpdateStageRequest{
		Operation: sweepOrigin, Maintenance: 2, Set: input.set, Components: input.components,
		Archives: archives, Budget: DefaultPayloadBudget, CheckRoom: t.Context().Err,
		ReadMembers: func() (map[string]update.StageMember, error) { return maps.Clone(f.records), nil },
		WriteClaim: func(claim update.StageClaim) error {
			if _, exists := f.records[claim.Object()]; exists || !claim.Valid() {
				return ReasonStateInvalid
			}
			f.records[claim.Object()] = update.StageMember{Claims: []update.StageClaim{claim}}
			return nil
		},
		StageRecord: f.record,
	}
	return f
}

func (f *stageCutFixture) record(name string, member update.StageMember, o update.StageObservation, step update.StageStep) (update.StageMember, error) {
	f.steps = append(f.steps, step)
	if !reflect.DeepEqual(f.records[name], member) {
		return update.StageMember{}, ReasonStateInvalid
	}
	if step != update.StageSettle {
		if _, want := update.ClassifyStageClaim(member, o, false); step != want {
			return update.StageMember{}, ReasonStateInvalid
		}
	}
	switch step {
	case update.StageIssue:
		f.tickets++
		id := "update_" + strings.Repeat(string(rune('d'+f.tickets)), 16)
		member.Ticket = &update.StageTicket{ID: id, Operation: f.request.Operation, Digest: o.Digest, Claims: member.Claims}
		if !member.Ticket.Valid() {
			return update.StageMember{}, ReasonStateInvalid
		}
	case update.StageSettle:
		if member.Ticket == nil {
			return update.StageMember{}, ReasonStateInvalid
		}
		member.TicketDurable = true
	case update.StageConsume:
		if !o.StageAbsence(name, o.StageTicketID) {
			return update.StageMember{}, ReasonStateInvalid
		}
		if member.Ticket == nil {
			delete(f.records, name)
			return update.StageMember{}, nil
		}
		member.Absent, member.Consumed, member.Claims = true, true, nil
	case update.StageRetire, update.StageSweep:
		delete(f.records, name)
		return update.StageMember{}, nil
	default:
		return update.StageMember{}, ReasonStateInvalid
	}
	f.records[name] = member
	return member, nil
}

func stageStackContains(method string) bool {
	var pcs [32]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	for {
		frame, more := frames.Next()
		if strings.HasSuffix(frame.Function, "."+method) {
			return true
		}
		if !more {
			return false
		}
	}
}

func (f *stageCutFixture) useStagedTarget(t *testing.T) {
	t.Helper()
	j, err := loadHandoff(f.input.root)
	requireInstallationPublishFixture(t, err)
	if len(j.Generations) != 1 {
		t.Fatal("expected one previously staged generation")
	}
	for name := range j.Generations {
		f.next, err = LoadGeneration(f.input.root, name)
		requireInstallationPublishFixture(t, err)
	}
	f.request.Set = VerifiedSet{Document: f.next.Document, Envelope: f.next.Envelope}
	input := f.input
	input.set = f.request.Set
	f.setDir = writeUpdateInput(t, input)
	f.request.Components = nil
	for _, component := range f.next.Components {
		f.request.Components = append(f.request.Components, component.Component)
	}
	f.request.Archives = nil
}

func (f *stageCutFixture) resetHolds(t *testing.T) {
	t.Helper()
	requireInstallationPublishFixture(t, f.pair.Close())
	requireInstallationPublishFixture(t, f.marker.Close())
	var err error
	cell, err := localcell.New(localcell.Config{Root: f.input.root})
	requireInstallationPublishFixture(t, err)
	f.marker, err = HoldInstallation(t.Context(), f.input.root)
	requireInstallationPublishFixture(t, err)
	f.pair, err = cell.HoldUpdate(t.Context())
	requireInstallationPublishFixture(t, err)
	t.Cleanup(func() {
		requireInstallationPublishFixture(t, f.pair.Close())
		requireInstallationPublishFixture(t, f.marker.Close())
	})
}

func (f *stageCutFixture) run(t *testing.T, pair UpdateOperationPair, probe func(string) error) error {
	t.Helper()
	return WithUpdateSession(t.Context(), f.marker, pair, f.marker.ID(), func(s UpdateSession, state TrustState) error {
		bundle, err := s.ReadUpdateInput(f.setDir, updateInputRoots(t), f.input.clock, f.next.Tag, f.next.OS, f.next.Arch)
		if err != nil {
			return err
		}
		state.(*updateSession).stageProbe = probe
		request := f.request
		request.Verifier = bundle.Verifier
		g, err := s.StageUpdate(request)
		f.stageErr = err
		if err == nil && g.Name != f.next.Name {
			t.Fatal("staging returned the wrong generation")
		}
		return err
	})
}

type stageCutRow struct {
	effect, cut            string
	builder, final         update.StageObject
	claimBuild, claimFinal bool
}

func TestUpdateStageCuts(t *testing.T) {
	rows := []stageCutRow{
		{"write stage claim", "11", update.StageAbsent, update.StageAbsent, false, false},
		{"create build parent", "11", update.StageAbsent, update.StageAbsent, true, false},
		{"create builder", "11", update.StageAbsent, update.StageAbsent, true, false},
	}
	archiveEffects := []string{"create component", "mkdir archive directory", "create archive file", "write archive file", "chmod archive file", "sync archive file"}
	for range 5 {
		for _, name := range archiveEffects {
			rows = append(rows, stageCutRow{name, "15", update.StagePartial, update.StageAbsent, true, false})
		}
	}
	rows[len(rows)-5*len(archiveEffects)].cut = "14"
	for _, name := range []string{"create metadata", "write metadata"} {
		rows = append(rows, stageCutRow{name, "15", update.StagePartial, update.StageAbsent, true, false})
	}
	rows = append(rows, stageCutRow{"sync metadata", "16", update.StageWhole, update.StageAbsent, true, false})
	for range 12 {
		rows = append(rows, stageCutRow{"sync builder directory", "16", update.StageWhole, update.StageAbsent, true, false})
	}
	rows = append(rows,
		stageCutRow{"sync operation directory", "16", update.StageWhole, update.StageAbsent, true, false},
		stageCutRow{"write stage claim", "17", update.StageWhole, update.StageAbsent, true, false},
		stageCutRow{"introduce generation", "17", update.StageWhole, update.StageAbsent, true, true},
		stageCutRow{"sync introduction parent", "17a", update.StageAbsent, update.StageUnsealed, true, true},
		stageCutRow{"sync introduction parent", "18a", update.StageAbsent, update.StageUnsealed, true, true},
		stageCutRow{"seal generation", "18", update.StageAbsent, update.StageUnsealed, true, true},
		stageCutRow{"sync sealed generation", "18", update.StageAbsent, update.StageWhole, true, true},
		stageCutRow{"sync sealed parent", "18", update.StageAbsent, update.StageWhole, true, true},
		stageCutRow{"return staged generation", "18", update.StageAbsent, update.StageWhole, true, true},
	)
	for index, row := range rows {
		t.Run(fmt.Sprintf("%02d_%s_%s", index+1, row.cut, row.effect), func(t *testing.T) {
			f := newStageCutFixture(t)
			lost := errors.New("staging effect lost its hold")
			seen, armed := 0, false
			last := index == len(rows)-1
			checksAfterLastProbe := 0
			pair := updatePairTestAdapter{f.pair, func(ctx context.Context, root string) error {
				if last && seen == index {
					checksAfterLastProbe++
					// The sync checks its holds, then checks the held parent before syncing.
					// The third check is the final proof, after the last actual effect.
					armed = checksAfterLastProbe >= 3
				}
				if armed {
					return lost
				}
				return f.pair.RevalidatePair(ctx, root)
			}}
			err := f.run(t, pair, func(effect string) error {
				if seen >= len(rows) {
					t.Fatal("staging attempted an unexpected effect")
				}
				if effect != rows[seen].effect {
					t.Fatalf("effect %d was %q, expected %q", seen+1, effect, rows[seen].effect)
				}
				armed = armed || seen == index
				seen++
				return nil
			})
			if err != lost || f.stageErr != lost || seen != min(index+1, len(rows)-1) {
				t.Fatalf("effect %d did not stop at the first lost hold (%v)", index+1, err)
			}
			f.resetHolds(t)
			f.checkCut(t, row)
			f.request.Operation, f.request.Maintenance = sweepIssuer, 3
			if err := f.run(t, f.pair, nil); err != nil {
				t.Fatalf("later staging stopped after issuing %d tickets, record decisions %v (%s)", f.tickets, f.steps, reasonOf(err))
			}
			if _, err := LoadGeneration(f.input.root, f.next.Name); err != nil {
				t.Fatal("later staging did not seal and verify the target")
			}
			introduced := f.records[f.next.Name].Claims
			if len(f.records) != 2 || len(f.records[sweepIssuer+"/"+f.next.Name].Claims) != 1 || len(introduced) != 1 || introduced[0].Operation != sweepIssuer {
				t.Fatal("later staging did not retire the earlier claims")
			}
		})
	}
}

// stageBuilderSync watches the syncs of a builder through the check that every
// one of them makes first: the object then stands open on a held handle.
type stageBuilderSync struct {
	parent, builder string
	seen            []string
}

// held names the object that is about to be synced and its open handles.
func (w *stageBuilderSync) held(t *testing.T) (string, []int) {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	requireInstallationPublishFixture(t, err)
	handles := map[string][]int{}
	name := w.parent
	for _, entry := range entries {
		link, err := os.Readlink("/proc/self/fd/" + entry.Name())
		if err != nil {
			continue // The handle that listed the folder is closed again.
		}
		fd, err := strconv.Atoi(entry.Name())
		requireInstallationPublishFixture(t, err)
		handles[link] = append(handles[link], fd)
		if strings.HasPrefix(link, w.builder+"/") {
			name = link
		}
	}
	// The walk holds the builder open all the time and once more for its sync.
	if name == w.parent && len(handles[w.builder]) == 2 {
		name = w.builder
	}
	return name, handles[name]
}

// order gives every file, every folder with the deepest first, and the parent.
func (w *stageBuilderSync) order(t *testing.T) []string {
	t.Helper()
	var files, folders []string
	requireInstallationPublishFixture(t, filepath.WalkDir(w.builder, func(name string, entry os.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			folders = append(folders, name)
		} else {
			files = append(files, name)
		}
		return err
	}))
	slices.SortStableFunc(folders, func(a, b string) int { return strings.Count(b, "/") - strings.Count(a, "/") })
	return append(append(files, folders...), w.parent)
}

// stoppedStageBuilder leaves the builder of a staging that ended before effect.
func stoppedStageBuilder(t *testing.T, effect string) (*stageCutFixture, *stageBuilderSync) {
	t.Helper()
	f := newStageCutFixture(t)
	stopped := errors.New("staging stopped")
	if err := f.run(t, f.pair, func(step string) error {
		if step == effect {
			return stopped
		}
		return nil
	}); err != stopped {
		t.Fatalf("fixture did not stop before %s: %v", effect, err)
	}
	f.nextStaging(t)
	parent := filepath.Join(f.input.root, "journal", "updates", sweepOrigin, "build")
	return f, &stageBuilderSync{parent: parent, builder: filepath.Join(parent, f.next.Name)}
}

func (f *stageCutFixture) nextStaging(t *testing.T) {
	t.Helper()
	f.resetHolds(t)
	f.request.Operation, f.request.Maintenance = sweepIssuer, 3
}

// atBuilderSync runs hook before each effect of the sync of a builder.
func (f *stageCutFixture) atBuilderSync(hook func() error) UpdateOperationPair {
	return updatePairTestAdapter{f.pair, func(ctx context.Context, root string) error {
		if stageStackContains("syncStageBuilder") {
			if err := hook(); err != nil {
				return err
			}
		}
		return f.pair.RevalidatePair(ctx, root)
	}}
}

func TestUpdateStageSyncsBuilderBeforeTicket(t *testing.T) {
	for _, effect := range []string{"write archive file", "sync archive file", "sync metadata"} {
		t.Run(effect, func(t *testing.T) {
			f, w := stoppedStageBuilder(t, effect)
			want := w.order(t)
			record := f.request.StageRecord
			f.request.StageRecord = func(name string, m update.StageMember, o update.StageObservation, step update.StageStep) (update.StageMember, error) {
				if step == update.StageIssue && !slices.Equal(w.seen, want) {
					seen := strings.ReplaceAll(strings.Join(w.seen, " "), w.parent+"/", "")
					t.Fatalf("the ticket followed %d syncs, want every file, every folder and the parent (%d): %s", len(w.seen), len(want), seen)
				}
				return record(name, m, o, step)
			}
			err := f.run(t, f.atBuilderSync(func() error {
				name, _ := w.held(t)
				w.seen = append(w.seen, name)
				return nil
			}), nil)
			if err != nil || f.tickets != 1 {
				t.Fatalf("later staging did not clear the stopped builder: %d tickets, %v", f.tickets, err)
			}
		})
	}
}

// Each sync in turn fails for real: the held handle becomes one on which the
// kernel answers fstat and refuses fsync.
func TestUpdateStageFailedBuilderSync(t *testing.T) {
	f, w := stoppedStageBuilder(t, "sync metadata")
	before := stageRefusalSnapshot(t, f.input.root)
	for index, target := range w.order(t) {
		name, err := filepath.Rel(filepath.Dir(w.parent), target)
		requireInstallationPublishFixture(t, err)
		t.Run(name, func(t *testing.T) {
			if index != 0 {
				f.nextStaging(t)
			}
			step := 0
			err := f.run(t, f.atBuilderSync(func() error {
				if step++; step != index+1 {
					return nil
				}
				held, handles := w.held(t)
				if held != target {
					t.Fatal("the sync to break is not the expected one")
				}
				path, err := unix.Open(target, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
				requireInstallationPublishFixture(t, err)
				for _, fd := range handles {
					requireInstallationPublishFixture(t, unix.Dup3(path, fd, unix.O_CLOEXEC))
				}
				return unix.Close(path)
			}), nil)
			if f.tickets != 0 || len(f.steps) != 0 {
				t.Fatal("a ticket followed a failed sync")
			}
			if err != ReasonStateIO || step != index+1 {
				t.Fatalf("the failed sync returned %v after %d effects", err, step)
			}
			after := stageRefusalSnapshot(t, f.input.root)
			for name, old := range before {
				if got, ok := after[name]; strings.HasPrefix(name, w.parent) && (!ok || got.body != old.body ||
					!os.SameFile(old.info, got.info) || old.info.Mode() != got.info.Mode() || !old.info.ModTime().Equal(got.info.ModTime())) {
					t.Fatal("the failed sync changed the builder")
				}
			}
		})
	}
	f.nextStaging(t)
	if err := f.run(t, f.pair, nil); err != nil || f.tickets != 1 {
		t.Fatalf("staging stayed closed after the failed syncs: %v", err)
	}
}

func TestUpdateStageBuilderSyncRefusals(t *testing.T) {
	lost := errors.New("the sync lost its hold")
	for _, row := range []struct {
		name string
		want error
	}{
		{"changed_after_measurement", ReasonStateIO},
		{"changed_before_its_sync", ReasonStateIO},
		{"lost_hold", lost},
	} {
		t.Run(row.name, func(t *testing.T) {
			f, w := stoppedStageBuilder(t, "sync metadata")
			grow := func() {
				file, err := os.OpenFile(filepath.Join(w.builder, "generation.json"), os.O_WRONLY|os.O_APPEND, 0)
				requireInstallationPublishFixture(t, err)
				_, err = file.WriteString(" ")
				requireInstallationPublishFixture(t, err)
				requireInstallationPublishFixture(t, file.Close())
			}
			syncs, grown := 0, false
			pair := f.atBuilderSync(func() error {
				syncs++
				if name, _ := w.held(t); row.name == "changed_before_its_sync" && !grown && filepath.Base(name) == "generation.json" {
					grown = true
					grow()
				}
				if row.name == "lost_hold" && syncs == 3 {
					return lost
				}
				return nil
			}).(updatePairTestAdapter)
			watched := pair.revalidate
			pair.revalidate = func(ctx context.Context, root string) error {
				// The census checks its holds before and after it measures. The
				// growth at the last check always follows the measurement.
				if row.name == "changed_after_measurement" && stageStackContains("observeStages") {
					grow()
				}
				return watched(ctx, root)
			}
			if err := f.run(t, pair, nil); err != row.want {
				t.Fatalf("the sync returned %v, want %v", err, row.want)
			}
			if f.tickets != 0 || !sweepExists(t, w.builder) {
				t.Fatal("a ticket names a builder that was not synced as it was measured")
			}
		})
	}
}

// Everything below payload/ was synced before the introduction.
func TestUpdateStageIntroducedGenerationNeedsNoSync(t *testing.T) {
	f, _ := stoppedStageBuilder(t, "seal generation")
	err := f.run(t, f.atBuilderSync(func() error {
		t.Fatal("an introduced generation was synced like a builder")
		return nil
	}), nil)
	if err != nil || f.tickets != 1 {
		t.Fatalf("later staging did not clear the introduced generation: %d tickets, %v", f.tickets, err)
	}
}

func (f *stageCutFixture) checkCut(t *testing.T, row stageCutRow) {
	t.Helper()
	requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
		view, err := s.Observe()
		requireInstallationPublishFixture(t, err)
		if view.Trust.Releases[f.next.Channel].Sequence != f.next.Sequence {
			t.Fatal("staging cut rolled back accepted trust")
		}
		if _, exists := view.Journal.Generations[f.next.Name]; exists {
			t.Fatal("cut introduced a handoff row before the final check")
		}
		all, err := s.ObserveStages(nil, f.records)
		requireInstallationPublishFixture(t, err)
		for _, item := range []struct {
			key, name string
			kind      update.StageObject
			claim     bool
		}{
			{sweepOrigin + "/" + f.next.Name, filepath.Join("journal", "updates", sweepOrigin, "build", f.next.Name), row.builder, row.claimBuild},
			{f.next.Name, filepath.Join("payload", f.next.Name), row.final, row.claimFinal},
		} {
			obs, present := all[item.key]
			member := f.records[item.key]
			if (len(member.Claims) == 1) != item.claim || obs.Kind != item.kind && (present || item.kind != update.StageAbsent) {
				t.Fatalf("cut %s did not leave the expected observation and claim", row.cut)
			}
			info, err := os.Lstat(filepath.Join(f.input.root, item.name))
			if item.kind == update.StageAbsent {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("cut %s did not leave the expected absent name", row.cut)
				}
				continue
			}
			requireInstallationPublishFixture(t, err)
			mode := os.FileMode(0700)
			if item.key == f.next.Name && item.kind == update.StageWhole {
				mode = 0500
			}
			if !info.IsDir() || info.Mode().Perm() != mode {
				t.Fatalf("cut %s did not leave the expected container mode", row.cut)
			}
			want := update.StageWB
			if item.key == f.next.Name {
				want = update.StageWR
			}
			if form, step := update.ClassifyStageClaim(member, obs, true); form != want || step != update.StageKeep {
				t.Fatalf("cut %s did not preserve the attributable tree for abort", row.cut)
			}
		}
		return nil
	}))
}

func TestUpdateStageRefusesMissingClaimProof(t *testing.T) {
	for _, location := range []update.StageLocation{update.StageBuilder, update.StageIntroduced} {
		t.Run(fmt.Sprint(location), func(t *testing.T) {
			f := newStageCutFixture(t)
			write := f.request.WriteClaim
			f.request.WriteClaim = func(claim update.StageClaim) error {
				if claim.Location == location {
					return nil
				}
				return write(claim)
			}
			if err := f.run(t, f.pair, nil); err != ReasonStateInvalid {
				t.Fatalf("missing claim reread returned %v", err)
			}
			if sweepExists(t, filepath.Join(f.input.root, "payload", f.next.Name)) {
				t.Fatal("introduction crossed a missing claim")
			}
			builder := filepath.Join(f.input.root, "journal", "updates", sweepOrigin, "build", f.next.Name)
			if want := location == update.StageIntroduced; sweepExists(t, builder) != want {
				t.Fatal("the builder crossed the missing proof or was removed on failure")
			}
		})
	}
}

func TestUpdateStageNoReplace(t *testing.T) {
	f := newStageCutFixture(t)
	final := filepath.Join(f.input.root, "payload", f.next.Name)
	var occupied os.FileInfo
	err := f.run(t, f.pair, func(step string) error {
		if step == "introduce generation" {
			requireInstallationPublishFixture(t, os.Mkdir(final, 0700))
			var err error
			occupied, err = os.Stat(final)
			requireInstallationPublishFixture(t, err)
		}
		return nil
	})
	after, inspectErr := os.Stat(final)
	if err == nil || inspectErr != nil || occupied == nil || !os.SameFile(occupied, after) {
		t.Fatal("occupied final name was replaced or accepted")
	}
	if !sweepExists(t, filepath.Join(f.input.root, "journal", "updates", sweepOrigin, "build", f.next.Name)) {
		t.Fatal("refused rename removed its private builder")
	}
}

func TestUpdateStageTrustMovedAfterClaim(t *testing.T) {
	f := newStageCutFixture(t)
	write := f.request.WriteClaim
	f.request.WriteClaim = func(claim update.StageClaim) error {
		if err := write(claim); err != nil {
			return err
		}
		if claim.Location == update.StageIntroduced {
			name := filepath.Join(f.input.root, "trust", "trust-state.json")
			raw, err := os.ReadFile(name)
			requireInstallationPublishFixture(t, err)
			requireInstallationPublishFixture(t, os.WriteFile(name+".substitute", raw, 0600))
			requireInstallationPublishFixture(t, os.Rename(name+".substitute", name))
		}
		return nil
	}
	if err := f.run(t, f.pair, nil); err != ReasonStateInvalid {
		t.Fatalf("exchanged trust inode returned %v", err)
	}
	if sweepExists(t, filepath.Join(f.input.root, "payload", f.next.Name)) {
		t.Fatal("introduction used the authority of an exchanged trust record")
	}
}

func TestUpdateStageKeepsFirstCapacityFailure(t *testing.T) {
	for _, point := range []string{"create builder", "write metadata"} {
		t.Run(point, func(t *testing.T) {
			f := newStageCutFixture(t)
			err := f.run(t, f.pair, func(step string) error {
				if step == point {
					return unix.ENOSPC
				}
				return nil
			})
			if err != unix.ENOSPC {
				t.Fatalf("out-of-space cause replaced by %v", err)
			}
			builder := filepath.Join(f.input.root, "journal", "updates", sweepOrigin, "build", f.next.Name)
			if len(f.records) != 1 || sweepExists(t, builder) != (point == "write metadata") {
				t.Fatal("out-of-space changed builder custody")
			}
		})
	}
}

func TestUpdateStageUsesCallerArchiveHandles(t *testing.T) {
	f := newStageCutFixture(t)
	for _, name := range f.input.archives {
		requireInstallationPublishFixture(t, os.Remove(name))
		requireInstallationPublishFixture(t, os.WriteFile(name, []byte("foreign replacement"), 0600))
	}
	requireInstallationPublishFixture(t, f.run(t, f.pair, nil))
	requireInstallationPublishFixture(t, RecheckGeneration(f.input.root, f.next))
}

func TestUpdateStageCapacityBeforeClaim(t *testing.T) {
	f := newStageCutFixture(t)
	f.request.Budget = f.next.InventoryBytes
	err := f.run(t, f.pair, nil)
	if err != ReasonPayloadBudget || len(f.records) != 0 {
		t.Fatalf("capacity refusal returned %v after %d claims", err, len(f.records))
	}
	current, err := ReadInstallationTrust(f.input.root)
	requireInstallationPublishFixture(t, err)
	if current.Releases[f.next.Channel].Sequence >= f.next.Sequence {
		t.Fatal("capacity refusal published the target trust record")
	}
}

func TestUpdateStageChecksRoomAfterSweep(t *testing.T) {
	for _, target := range []string{"new", "prestaged"} {
		for _, row := range []string{"missing", "refusal", "changed-observation", "canceled-work"} {
			t.Run(target+"/"+row, func(t *testing.T) {
				testUpdateStageRoom(t, target == "prestaged", row)
			})
		}
	}
}

func testUpdateStageRoom(t *testing.T, prestaged bool, row string) {
	t.Helper()
	f := stageFollowupFixture{stageCutFixture: newStageCutFixture(t)}
	older := f.claim(t, sweepOrigin, f.next, update.StageBuilder)
	f.tree(t, older.Object(), 0700, false)
	leftover := f.object(t, older.Object())
	pending := f.object(t, ".handoff.json.pending")
	if prestaged {
		f.useStagedTarget(t)
	}
	f.request.Operation, f.request.Maintenance = sweepIssuer, 3

	work, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls int
	var reread bool
	pair := updatePairTestAdapter{f.pair, func(ctx context.Context, root string) error {
		if calls > 0 && stageStackContains("issueSwitchObservation") {
			reread = true
		}
		return f.pair.RevalidatePair(ctx, root)
	}}
	err := WithUpdateSession(t.Context(), f.marker, pair, f.marker.ID(), func(s UpdateSession, state TrustState) error {
		private := state.(*updateSession)
		var buildEffects int
		private.stageProbe = func(string) error {
			buildEffects++
			return nil
		}
		bundle, err := s.ReadUpdateInput(f.setDir, updateInputRoots(t), f.input.clock, f.next.Tag, f.next.OS, f.next.Arch)
		if err != nil {
			return err
		}
		before := stagePublishObservation(t, s)
		capacity, err := readGenerationCapacity(before.Root, f.next, f.request.Budget, before.Journal)
		if err != nil || !capacity.Fits || capacity.Staged != prestaged {
			t.Fatal("room fixture does not have ample generation capacity")
		}
		managedTestWrite(t, pending, "abandoned handoff publication")
		request := f.request
		request.Verifier = bundle.Verifier
		var snapshot map[string]installationEntry
		var restore func()
		defer func() {
			if restore != nil {
				restore()
			}
		}()
		wantCalls, wantReread := 1, row == "changed-observation"
		wantErr := error(ReasonStateInvalid)
		request.CheckRoom = func() error {
			workErr := work.Err()
			calls++
			if workErr != nil {
				return workErr
			}
			if sweepExists(t, leftover) || sweepExists(t, pending) || len(f.records) != 0 {
				t.Fatal("room reading preceded completed sweep")
			}
			if private.stagePublication != nil || f.pair.PublicationAttempted() {
				t.Fatal("room reading followed a staging publication")
			}
			snapshot = installationSnapshot(t, f.input.root)
			if err := s.HostSession.RevalidateHostSession(work, f.input.root); err != nil {
				t.Fatalf("room reading could not revalidate the session (%v)", err)
			}
			if row == "changed-observation" {
				restore = changeUpdateHostName(t, filepath.Join(f.input.root, "trust", "trust-state.json"), true)
				return nil
			}
			return unix.ENOSPC
		}
		switch row {
		case "missing":
			wantCalls = 0
			snapshot = installationSnapshot(t, f.input.root)
			request.CheckRoom = nil
			request.ReadMembers = func() (map[string]update.StageMember, error) {
				t.Fatal("missing room reading reached the sweep")
				return nil, nil
			}
		case "refusal":
			wantErr = unix.ENOSPC
		case "canceled-work":
			wantErr = context.Canceled
			request.ReadMembers = func() (map[string]update.StageMember, error) {
				if !sweepExists(t, leftover) && !sweepExists(t, pending) && len(f.records) == 0 {
					snapshot = installationSnapshot(t, f.input.root)
					cancel()
				}
				return f.request.ReadMembers()
			}
		}
		g, stageErr := s.StageUpdate(request)
		if calls != wantCalls {
			t.Fatalf("room reading called %d times, want %d", calls, wantCalls)
		}
		if stageErr != wantErr {
			t.Fatalf("staging returned %v, want room boundary result %v", stageErr, wantErr)
		}
		if !reflect.DeepEqual(g, Generation{}) {
			t.Fatal("room boundary returned a usable generation after refusal")
		}
		if reread != wantReread {
			t.Fatalf("post-room observation read = %v, want %v", reread, wantReread)
		}
		if restore != nil {
			restore()
			restore = nil
		}
		if buildEffects != 0 || private.stagePublication != nil || f.pair.PublicationAttempted() {
			t.Fatal("room refusal reached a staging effect after the sweep")
		}
		if row == "missing" {
			if len(f.steps) != 0 || !sweepExists(t, leftover) || !sweepExists(t, pending) {
				t.Fatal("missing room reading changed an actionable leftover")
			}
		} else if sweepExists(t, leftover) || sweepExists(t, pending) || len(f.records) != 0 ||
			!reflect.DeepEqual(f.steps, []update.StageStep{update.StageIssue, update.StageSettle, update.StageConsume, update.StageSettle, update.StageRetire}) {
			t.Fatal("room reading did not separate settled sweep claims from new staging claims")
		}
		requireUnchangedInstallation(t, f.input.root, snapshot)
		if err := s.HostSession.RevalidateHostSession(t.Context(), f.input.root); err != nil {
			t.Fatalf("room boundary poisoned the session (%v)", err)
		}
		return nil
	})
	managedTestOK(t, err)
}

func TestUpdateStageRechecksAfterSeal(t *testing.T) {
	f := newStageCutFixture(t)
	err := f.run(t, f.pair, func(step string) error {
		if step == "sync sealed parent" {
			final := filepath.Join(f.input.root, "payload", f.next.Name, f.next.Host)
			requireInstallationPublishFixture(t, os.WriteFile(final, []byte("edit"), 0755))
		}
		return nil
	})
	if err != ReasonGenerationInvalid {
		t.Fatalf("altered sealed generation returned %v", err)
	}
	if !sweepExists(t, filepath.Join(f.input.root, "payload", f.next.Name)) || len(f.records[f.next.Name].Claims) != 1 {
		t.Fatal("final-check refusal released the generation or its claim")
	}
}

func TestUpdateStageReusesOrdinaryStagingWithoutEffects(t *testing.T) {
	f := newStageCutFixture(t)
	journalName := filepath.Join(f.input.root, "payload", "handoff.json")
	journal, err := loadHandoff(f.input.root)
	requireInstallationPublishFixture(t, err)
	if len(journal.Generations) != 1 {
		t.Fatal("expected one ordinary staged generation")
	}
	for name := range journal.Generations {
		f.next, err = LoadGeneration(f.input.root, name)
		requireInstallationPublishFixture(t, err)
	}
	identity, err := os.Stat(journalName)
	requireInstallationPublishFixture(t, err)
	f.request.Set = VerifiedSet{Document: f.next.Document, Envelope: f.next.Envelope}
	input := f.input
	input.set = f.request.Set
	f.setDir = writeUpdateInput(t, input)
	f.request.Components = nil
	for _, component := range f.next.Components {
		f.request.Components = append(f.request.Components, component.Component)
	}
	f.request.Archives = nil
	probe := func(string) error {
		t.Fatal("ordinary staged admission attempted a staging effect")
		return ReasonStateInvalid
	}
	requireInstallationPublishFixture(t, f.run(t, f.pair, probe))
	after, err := os.Stat(journalName)
	requireInstallationPublishFixture(t, err)
	reopened, err := loadHandoff(f.input.root)
	requireInstallationPublishFixture(t, err)
	if !os.SameFile(identity, after) || !reflect.DeepEqual(journal, reopened) || len(f.records) != 0 {
		t.Fatal("ordinary staging changed its handoff journal or custody")
	}
}

type stageFollowupFixture struct {
	*stageCutFixture
	want      map[string][]update.StageStep
	temporary []string
}

func (f stageFollowupFixture) claim(t *testing.T, operation string, g Generation, location update.StageLocation) update.StageClaim {
	t.Helper()
	c := update.StageClaim{Installation: f.marker.ID(), Operation: operation, Maintenance: 2,
		Generation: g.Name, Document: g.ManifestDigest, Location: location}
	if !c.Valid() {
		t.Fatal("invalid prior claim fixture")
	}
	requireInstallationPublishFixture(t, os.MkdirAll(filepath.Join(f.input.root, "journal", "updates", operation), 0700))
	f.records[c.Object()] = update.StageMember{Claims: []update.StageClaim{c}}
	return c
}

func (f stageFollowupFixture) object(t *testing.T, key string) string {
	t.Helper()
	dir, leaf, ok := stageObjectName(key)
	if !ok {
		t.Fatal("invalid prior object fixture")
	}
	return filepath.Join(f.input.root, dir, leaf)
}

func (f stageFollowupFixture) tree(t *testing.T, key string, mode os.FileMode, whole bool) {
	t.Helper()
	dst := f.object(t, key)
	requireInstallationPublishFixture(t, os.MkdirAll(filepath.Dir(dst), 0700))
	if whole {
		input := payloadNext(t, payloadInput(t), f.next.Sequence)
		g, err := StageGeneration(t.Context(), input.v, input.state, input.set, input.components, input.archives, input.root)
		requireInstallationPublishFixture(t, err)
		if g.Name != f.next.Name {
			t.Fatal("detached tree is for a different target")
		}
		src := filepath.Join(input.root, "payload", g.Name)
		requireInstallationPublishFixture(t, os.Chmod(src, 0700))
		requireInstallationPublishFixture(t, os.Rename(src, dst))
	} else {
		requireInstallationPublishFixture(t, os.Mkdir(dst, 0700))
		requireInstallationPublishFixture(t, os.Mkdir(filepath.Join(dst, "app"), 0700))
	}
	requireInstallationPublishFixture(t, os.Chmod(dst, mode))
}

func (f stageFollowupFixture) wantClaimSweep(c update.StageClaim, present bool) {
	steps := []update.StageStep{update.StageConsume}
	if present {
		steps = []update.StageStep{update.StageIssue, update.StageSettle, update.StageConsume, update.StageSettle, update.StageRetire}
	}
	f.want[c.Object()] = steps
}

func (f stageFollowupFixture) otherTarget(t *testing.T) {
	t.Helper()
	f.input = payloadNext(t, f.input, 3)
	f.request.Set, f.request.Components = f.input.set, f.input.components
	f.setDir = writeUpdateInput(t, f.input)
	next, err := checkStage(f.input.v, f.input.state, f.input.set, f.input.components, f.input.root)
	if err != nil {
		t.Fatalf("other target fixture check failed: %s", reasonOf(err))
	}
	f.next = next
}

func (f stageFollowupFixture) stage(t *testing.T, other bool) {
	t.Helper()
	f.resetHolds(t)
	if other {
		f.otherTarget(t)
	}
	f.request.Operation, f.request.Maintenance = sweepIssuer, 3
	journal := filepath.Join(f.input.root, "payload", "handoff.json")
	oldJournal, err := os.Stat(journal)
	requireInstallationPublishFixture(t, err)
	journalBytes, err := os.ReadFile(journal)
	requireInstallationPublishFixture(t, err)
	kept, err := loadHandoff(f.input.root)
	requireInstallationPublishFixture(t, err)
	stillKept := make(map[string]os.FileInfo)
	for name := range kept.Generations {
		info, err := os.Lstat(filepath.Join(f.input.root, "payload", name))
		requireInstallationPublishFixture(t, err)
		stillKept[name] = info
	}
	read := f.request.ReadMembers
	reads := 0
	f.request.ReadMembers = func() (map[string]update.StageMember, error) {
		reads++
		return read()
	}
	got := make(map[string][]update.StageStep)
	record := f.request.StageRecord
	f.request.StageRecord = func(key string, member update.StageMember, observation update.StageObservation, step update.StageStep) (update.StageMember, error) {
		got[key] = append(got[key], step)
		if step == update.StageConsume || step == update.StageRetire {
			var ticketID string
			if member.Ticket != nil {
				ticketID = member.Ticket.ID
			}
			if !observation.StageAbsence(key, ticketID) {
				t.Fatal("sweep record callback lacks both parent receipts")
			}
			if sweepExists(t, f.object(t, key)) {
				t.Fatal("sweep consumed a claim before removing its object")
			}
			if member.Ticket != nil && sweepExists(t, filepath.Join(f.input.root, "journal", "updates", member.Ticket.SweepPlace())) {
				t.Fatal("sweep advanced a ticket with its object still in the slot")
			}
		}
		return record(key, member, observation, step)
	}
	var made []update.StageClaim
	write := f.request.WriteClaim
	f.request.WriteClaim = func(c update.StageClaim) error {
		if !reflect.DeepEqual(got, f.want) {
			t.Fatalf("new claim preceded exact old sweep callbacks: got %v, want %v", got, f.want)
		}
		for key := range f.want {
			if member := f.records[key]; member.Ticket != nil || len(member.Claims) != 0 && member.Claims[0].Operation != sweepIssuer {
				t.Fatal("new claim preceded retirement of an older record")
			}
		}
		for _, name := range f.temporary {
			if sweepExists(t, f.object(t, name)) {
				t.Fatal("new claim preceded deletion of a handoff temporary")
			}
		}
		made = append(made, c)
		return write(c)
	}
	if err := f.run(t, f.pair, nil); err != nil {
		t.Fatalf("later staging failed with %s after %d reads and %d claims", reasonOf(err), reads, len(made))
	}
	if reads == 0 || len(made) != 2 || made[0].Location != update.StageBuilder || made[1].Location != update.StageIntroduced ||
		made[0].Operation != sweepIssuer || made[1].Operation != sweepIssuer || made[0].Generation != f.next.Name || made[1].Generation != f.next.Name {
		t.Fatal("later staging did not make the next pair of claims")
	}
	staged, err := LoadGeneration(f.input.root, f.next.Name)
	requireInstallationPublishFixture(t, err)
	requireInstallationPublishFixture(t, RecheckGeneration(f.input.root, staged))
	after, err := os.Stat(journal)
	requireInstallationPublishFixture(t, err)
	nextJournal, err := os.ReadFile(journal)
	requireInstallationPublishFixture(t, err)
	if !os.SameFile(oldJournal, after) || !bytes.Equal(journalBytes, nextJournal) {
		t.Fatal("staging with leftovers changed the handoff journal")
	}
	for name, before := range stillKept {
		after, err := os.Lstat(filepath.Join(f.input.root, "payload", name))
		requireInstallationPublishFixture(t, err)
		if !os.SameFile(before, after) || before.Mode() != after.Mode() || !before.ModTime().Equal(after.ModTime()) {
			t.Fatal("the sweep changed a tree kept by a row")
		}
		g, err := LoadGeneration(f.input.root, name)
		requireInstallationPublishFixture(t, err)
		requireInstallationPublishFixture(t, RecheckGeneration(f.input.root, g))
	}
}

func testStageFollowup(t *testing.T, seed func(*testing.T, *stageFollowupFixture)) {
	t.Helper()
	for _, target := range []string{"same_target", "other_target"} {
		t.Run(target, func(t *testing.T) {
			f := stageFollowupFixture{stageCutFixture: newStageCutFixture(t), want: make(map[string][]update.StageStep)}
			seed(t, &f)
			f.stage(t, target == "other_target")
		})
	}
}

func TestUpdateStageSweepsAfterAbort(t *testing.T) {
	t.Run("no_claim", func(t *testing.T) {
		testStageFollowup(t, func(*testing.T, *stageFollowupFixture) {})
	})
	t.Run("kept_by_row", func(t *testing.T) {
		testStageFollowup(t, func(t *testing.T, f *stageFollowupFixture) {
			journal, err := loadHandoff(f.input.root)
			requireInstallationPublishFixture(t, err)
			for name := range journal.Generations {
				g, err := LoadGeneration(f.input.root, name)
				requireInstallationPublishFixture(t, err)
				f.claim(t, sweepOrigin, g, update.StageIntroduced)
			}
		})
	})
	t.Run("finished_update_claims", func(t *testing.T) {
		testStageFollowup(t, func(t *testing.T, f *stageFollowupFixture) {
			journal, err := loadHandoff(f.input.root)
			requireInstallationPublishFixture(t, err)
			for name := range journal.Generations {
				g, err := LoadGeneration(f.input.root, name)
				requireInstallationPublishFixture(t, err)
				f.wantClaimSweep(f.claim(t, sweepOrigin, g, update.StageBuilder), false)
				final := f.claim(t, sweepOrigin, g, update.StageIntroduced)
				t.Cleanup(func() {
					want := update.StageMember{Claims: []update.StageClaim{final}}
					if !reflect.DeepEqual(f.records[final.Object()], want) {
						t.Error("later staging changed the finished update's final claim")
					}
				})
			}
		})
	})
	for _, row := range []struct {
		name         string
		location     update.StageLocation
		mode         os.FileMode
		whole, empty bool
	}{
		{"empty_builder", update.StageBuilder, 0, false, false},
		{"empty_builder_directory", update.StageBuilder, 0700, false, true},
		{"partial_builder_0700", update.StageBuilder, 0700, false, false},
		{"partial_builder_0500", update.StageBuilder, 0500, false, false},
		{"whole_builder_0700", update.StageBuilder, 0700, true, false},
		{"whole_builder_0500", update.StageBuilder, 0500, true, false},
		{"empty_introduced_claim", update.StageIntroduced, 0, false, false},
		{"whole_introduction_0700", update.StageIntroduced, 0700, true, false},
		{"whole_introduction_0500", update.StageIntroduced, 0500, true, false},
	} {
		for _, prior := range []struct {
			name, operation string
			withOwn         bool
		}{
			{"own", sweepOrigin, false},
			{"older", sweepID, false},
			{"older_beside_own_claim", sweepID, true},
		} {
			t.Run(row.name+"/"+prior.name, func(t *testing.T) {
				testStageFollowup(t, func(t *testing.T, f *stageFollowupFixture) {
					c := f.claim(t, prior.operation, f.next, row.location)
					switch {
					case row.empty:
						requireInstallationPublishFixture(t, os.MkdirAll(f.object(t, c.Object()), row.mode))
					case row.mode != 0:
						f.tree(t, c.Object(), row.mode, row.whole)
					}
					f.wantClaimSweep(c, row.mode != 0)
					if prior.withOwn {
						g := f.next
						if row.location == update.StageIntroduced {
							// The two introduced claims need distinct final names.
							input := payloadNext(t, payloadInput(t), 3)
							var err error
							g, err = checkStage(input.v, input.state, input.set, input.components, input.root)
							requireInstallationPublishFixture(t, err)
						}
						own := f.claim(t, sweepOrigin, g, update.StageIntroduced)
						f.wantClaimSweep(own, false)
					}
				})
			})
			if row.location == update.StageIntroduced && !prior.withOwn {
				t.Run(row.name+"/"+prior.name+"/with_builder_claim", func(t *testing.T) {
					testStageFollowup(t, func(t *testing.T, f *stageFollowupFixture) {
						c := f.claim(t, prior.operation, f.next, row.location)
						if row.mode != 0 {
							f.tree(t, c.Object(), row.mode, row.whole)
						}
						f.wantClaimSweep(c, row.mode != 0)
						f.wantClaimSweep(f.claim(t, prior.operation, f.next, update.StageBuilder), false)
					})
				})
			}
		}
	}
	for _, name := range []string{".handoff.json.pending", ".handoff-tmp-7"} {
		t.Run(name, func(t *testing.T) {
			testStageFollowup(t, func(t *testing.T, f *stageFollowupFixture) {
				// This file is reclaimed by the actual sweep, independently of the claim callbacks.
				requireInstallationPublishFixture(t, os.WriteFile(f.object(t, name), []byte("partial publication"), 0600))
				f.temporary = append(f.temporary, name)
			})
		})
	}
}

func TestUpdateStageSweepsTicketCutsAfterAbort(t *testing.T) {
	for cut, name := range []string{
		"claim_published",
		"ticket_published",
		"whole_object_at_ticket",
		"object_partially_deleted",
		"object_absent_before_parent_sync",
		"object_parents_synced",
		"absence_mark_published",
		"claim_unlinked_before_parent_sync",
		"claim_parent_synced",
		"consumed_mark_published",
		"ticket_renamed_before_parent_sync",
		"absence_mark_unlinked_before_parent_sync",
		"consumed_mark_unlinked_before_parent_sync",
		"ticket_unlinked_before_parent_sync",
	} {
		t.Run(name, func(t *testing.T) {
			testStageFollowup(t, func(t *testing.T, f *stageFollowupFixture) {
				seedStageTicketCut(t, f, cut)
			})
			t.Run("already_staged", func(t *testing.T) {
				f := stageFollowupFixture{stageCutFixture: newStageCutFixture(t), want: make(map[string][]update.StageStep)}
				seedStageTicketCut(t, &f, cut)
				f.reuseAfterSweep(t)
			})
		})
	}
}

func seedStageTicketCut(t *testing.T, f *stageFollowupFixture, cut int) {
	t.Helper()
	// These callbacks represent the record names that survived the cut.
	// The tree, ticket slot and directory syncs belong to the actual sweep.
	c := f.claim(t, sweepOrigin, f.next, update.StageIntroduced)
	if cut == 13 {
		delete(f.records, c.Object())
		return
	}
	ticket := update.StageTicket{ID: sweepID, Operation: sweepID, Digest: update.Digest([]byte("already absent")), Claims: []update.StageClaim{c}}
	issuer := filepath.Join(f.input.root, "journal", "updates", ticket.Operation)
	requireInstallationPublishFixture(t, os.MkdirAll(issuer, 0700))
	if cut <= 3 {
		f.tree(t, c.Object(), 0700, true)
		requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
			seen, err := s.ObserveStages(nil, f.records)
			if err != nil {
				return err
			}
			if seen[c.Object()].Kind != update.StageUnsealed {
				t.Fatal("prior introduction failed the pre-move census")
			}
			ticket.Digest = seen[c.Object()].Digest
			return nil
		}))
	}
	if cut == 0 {
		f.wantClaimSweep(c, true)
		return
	}
	if cut == 2 || cut == 3 {
		slot := filepath.Join(f.input.root, "journal", "updates", ticket.SweepPlace())
		requireInstallationPublishFixture(t, os.MkdirAll(filepath.Dir(slot), 0700))
		requireInstallationPublishFixture(t, os.Rename(f.object(t, c.Object()), slot))
		if cut == 3 {
			requireInstallationPublishFixture(t, os.Remove(filepath.Join(slot, "generation.json")))
		}
	}
	if cut == 5 {
		slotParent := filepath.Join(issuer, "sweep")
		requireInstallationPublishFixture(t, os.Mkdir(slotParent, 0700))
		for _, name := range []string{filepath.Dir(f.object(t, c.Object())), slotParent} {
			parent, err := os.Open(name)
			requireInstallationPublishFixture(t, err)
			requireInstallationPublishFixture(t, parent.Sync())
			requireInstallationPublishFixture(t, parent.Close())
		}
	}
	member := update.StageMember{Ticket: &ticket, Absent: cut >= 6 && cut <= 10, Consumed: cut >= 9 && cut <= 11, Retiring: cut >= 10}
	if cut <= 6 {
		member.Claims = ticket.Claims
	}
	f.records[c.Object()] = member
	f.want[c.Object()] = []update.StageStep{update.StageSettle, update.StageConsume, update.StageSettle, update.StageRetire}
	if cut >= 9 {
		f.want[c.Object()] = []update.StageStep{update.StageSettle, update.StageRetire}
	}
}

type stageRefusalFile struct {
	info os.FileInfo
	body string
}

func stageRefusalSnapshot(t *testing.T, root string) map[string]stageRefusalFile {
	t.Helper()
	files := make(map[string]stageRefusalFile)
	for _, dir := range []string{"payload", "trust", "journal/updates"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(name string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			var body string
			switch {
			case info.Mode().IsRegular():
				raw, err := os.ReadFile(name)
				if err != nil {
					return err
				}
				body = string(raw)
			case info.Mode()&os.ModeSymlink != 0:
				body, err = os.Readlink(name)
				if err != nil {
					return err
				}
			}
			files[name] = stageRefusalFile{info, body}
			return nil
		})
		requireInstallationPublishFixture(t, err)
	}
	return files
}

func TestUpdateStageCensusRefusesLeftoversBeforeFirstEffect(t *testing.T) {
	for _, row := range []struct {
		name string
		seed func(*testing.T, stageFollowupFixture) string
	}{
		{"foreign_file", func(t *testing.T, f stageFollowupFixture) string {
			name := "zz-foreign"
			requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(f.input.root, "payload", name), []byte("foreign"), 0600))
			return name
		}},
		{"foreign_link_beside_consumable_claim", func(t *testing.T, f stageFollowupFixture) string {
			name := "zz-foreign-link"
			f.claim(t, sweepOrigin, f.next, update.StageIntroduced)
			requireInstallationPublishFixture(t, os.Symlink("handoff.json", filepath.Join(f.input.root, "payload", name)))
			return name
		}},
		{"incomplete_final_generation", func(t *testing.T, f stageFollowupFixture) string {
			c := f.claim(t, sweepOrigin, f.next, update.StageIntroduced)
			f.tree(t, c.Object(), 0700, false)
			return c.Object()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, target := range []string{"same_target", "other_target"} {
				t.Run(target, func(t *testing.T) {
					f := stageFollowupFixture{stageCutFixture: newStageCutFixture(t)}
					const removable = ".handoff-tmp-7"
					requireInstallationPublishFixture(t, os.WriteFile(f.object(t, removable), []byte("abandoned temporary"), 0600))
					foreign := row.seed(t, f)
					f.resetHolds(t)
					if target == "other_target" {
						f.otherTarget(t)
					}
					f.request.Operation, f.request.Maintenance = sweepIssuer, 3
					requireInstallationPublishFixture(t, WithUpdateSession(t.Context(), f.marker, f.pair, f.marker.ID(), func(s UpdateSession, _ TrustState) error {
						seen, err := s.ObserveStages(nil, f.records)
						if err != nil {
							return err
						}
						for _, check := range []struct {
							key  string
							want update.StageStep
						}{{removable, update.StageDelete}, {foreign, update.StageRefuse}} {
							observation, present := seen[check.key]
							member := f.records[check.key]
							member.Temporary = member.Temporary || observation.PayloadTemporary
							if _, step := update.ClassifyStageClaim(member, observation, false); !present || step != check.want {
								t.Fatalf("census at %q: present=%v got step %v, want %v", check.key, present, step, check.want)
							}
						}
						return nil
					}))
					if removable >= foreign {
						t.Fatal("the removable object must sort before the refusal")
					}
					before := stageRefusalSnapshot(t, f.input.root)
					f.request.WriteClaim = func(update.StageClaim) error {
						t.Fatal("a new claim preceded complete census refusal")
						return ReasonStateInvalid
					}
					f.request.StageRecord = func(string, update.StageMember, update.StageObservation, update.StageStep) (update.StageMember, error) {
						t.Fatal("a record write preceded complete census refusal")
						return update.StageMember{}, ReasonStateInvalid
					}
					pair := updatePairTestAdapter{f.pair, func(ctx context.Context, root string) error {
						if stageStackContains("stageSync") || stageStackContains("removeStageNode") {
							t.Fatal("a sweep sync or removal preceded complete census refusal")
						}
						return f.pair.RevalidatePair(ctx, root)
					}}
					err := f.run(t, pair, func(string) error {
						t.Fatal("a staging effect preceded complete census refusal")
						return ReasonStateInvalid
					})
					if err != ReasonStateInvalid || f.stageErr != ReasonStateInvalid {
						t.Fatalf("unexplained name returned %v after census", err)
					}
					after := stageRefusalSnapshot(t, f.input.root)
					if len(after) != len(before) {
						t.Fatal("census refusal changed staging names")
					}
					for name, old := range before {
						got, ok := after[name]
						if !ok || got.body != old.body || !os.SameFile(old.info, got.info) || old.info.Mode() != got.info.Mode() || !old.info.ModTime().Equal(got.info.ModTime()) {
							t.Fatalf("census refusal changed staging entry %q", filepath.Base(name))
						}
					}
				})
			}
		})
	}
}

func TestUpdateStageReusesAfterSweep(t *testing.T) {
	for _, mode := range []os.FileMode{0500, 0700} {
		t.Run(fmt.Sprintf("older_tree_%04o", mode), func(t *testing.T) {
			f := stageFollowupFixture{stageCutFixture: newStageCutFixture(t), want: make(map[string][]update.StageStep)}
			older := f.claim(t, sweepOrigin, f.next, update.StageIntroduced)
			f.tree(t, older.Object(), mode, true)
			f.wantClaimSweep(older, true)
			f.reuseAfterSweep(t)
		})
	}
	t.Run("finished_update_builder_claim", func(t *testing.T) {
		f := stageFollowupFixture{stageCutFixture: newStageCutFixture(t), want: make(map[string][]update.StageStep)}
		journal, err := loadHandoff(f.input.root)
		requireInstallationPublishFixture(t, err)
		for name := range journal.Generations {
			g, err := LoadGeneration(f.input.root, name)
			requireInstallationPublishFixture(t, err)
			f.wantClaimSweep(f.claim(t, sweepOrigin, g, update.StageBuilder), false)
		}
		f.reuseAfterSweep(t)
	})
}

func (f stageFollowupFixture) reuseAfterSweep(t *testing.T) {
	t.Helper()
	f.useStagedTarget(t)
	f.request.Operation, f.request.Maintenance = sweepIssuer, 3
	own := f.claim(t, sweepIssuer, f.next, update.StageIntroduced)
	pending := filepath.Join(f.input.root, "journal", "updates", sweepOrigin, "claims", ".pending-7")
	requireInstallationPublishFixture(t, os.MkdirAll(filepath.Dir(pending), 0700))
	requireInstallationPublishFixture(t, os.WriteFile(pending, nil, 0600))
	f.records[pending] = update.StageMember{Temporary: true}
	f.want[pending] = []update.StageStep{update.StageSweep}
	for _, name := range []string{".handoff.json.pending", ".handoff-tmp-7", "trust/.trust-state.json.pending", "trust/.trust-state-7"} {
		requireInstallationPublishFixture(t, os.WriteFile(f.object(t, name), []byte("private leftover"), 0600))
		f.temporary = append(f.temporary, name)
	}
	protectedJournal := filepath.Join(f.input.root, "payload", "handoff.json")
	protectedTrust := filepath.Join(f.input.root, "trust", "trust-state.json")
	protectedTree := f.object(t, f.next.Name)
	before := stageRefusalSnapshot(t, f.input.root)
	got := make(map[string][]update.StageStep)
	f.request.StageRecord = func(key string, m update.StageMember, o update.StageObservation, step update.StageStep) (update.StageMember, error) {
		got[key] = append(got[key], step)
		if step == update.StageSweep {
			if key != pending || o.Object != pending || o.Kind != update.StageWhole || !m.Temporary || o.PayloadTemporary {
				t.Fatal("record sweep did not name the observed private temporary")
			}
			requireInstallationPublishFixture(t, os.Remove(key))
		}
		return f.record(key, m, o, step)
	}
	f.request.WriteClaim = func(update.StageClaim) error {
		t.Fatal("reuse wrote a new staging claim")
		return ReasonStateInvalid
	}
	err := f.run(t, f.pair, func(string) error {
		t.Fatal("reuse performed trust advance or a build effect")
		return ReasonStateInvalid
	})
	if !reflect.DeepEqual(f.want, got) || !reflect.DeepEqual(f.records, map[string]update.StageMember{own.Object(): {Claims: []update.StageClaim{own}}}) {
		t.Fatal("reuse did not settle the old records and retain only its own claim")
	}
	if err != nil {
		t.Fatalf("staged reuse did not finish the sweep: %v", err)
	}
	if f.pair.PublicationAttempted() {
		t.Fatal("reuse attempted trust or handoff publication")
	}
	for _, key := range append(f.temporary, pending) {
		name := key
		if !filepath.IsAbs(key) {
			name = f.object(t, key)
		}
		if sweepExists(t, name) {
			t.Fatal("reuse left a removable temporary")
		}
	}
	for key := range f.want {
		if key != pending && sweepExists(t, f.object(t, key)) {
			t.Fatal("reuse left an old staging object")
		}
	}
	after := stageRefusalSnapshot(t, f.input.root)
	for name, old := range before {
		if name != protectedJournal && name != protectedTrust && name != protectedTree && !strings.HasPrefix(name, protectedTree+"/") {
			continue
		}
		got, exists := after[name]
		if !exists || !os.SameFile(old.info, got.info) || got.body != old.body || got.info.Mode() != old.info.Mode() || !got.info.ModTime().Equal(old.info.ModTime()) {
			t.Fatal("reuse changed the staged tree, journal or trust record")
		}
	}
}

func TestUpdateStageCensusRefusesRetainedPartialAndOwnClaim(t *testing.T) {
	for _, row := range []string{"retained_partial", "own_claim_without_row", "invalid_temporary"} {
		t.Run(row, func(t *testing.T) {
			f := stageFollowupFixture{stageCutFixture: newStageCutFixture(t)}
			switch row {
			case "retained_partial":
				f.useStagedTarget(t)
				requireInstallationPublishFixture(t, os.Remove(filepath.Join(f.object(t, f.next.Name), f.next.Host)))
			case "own_claim_without_row":
				f.claim(t, f.request.Operation, f.next, update.StageIntroduced)
				f.tree(t, f.next.Name, 0500, true)
			case "invalid_temporary":
				key := filepath.Join(f.input.root, "journal", "updates", "tickets", ".pending-7")
				f.records[key] = update.StageMember{Invalid: true, Temporary: true}
			}
			removable := f.object(t, ".handoff.json.pending")
			requireInstallationPublishFixture(t, os.WriteFile(removable, nil, 0600))
			pair := updatePairTestAdapter{f.pair, func(ctx context.Context, root string) error {
				if stageStackContains("stageSync") || stageStackContains("removeStageNode") {
					t.Fatal("census did not refuse before the first sweep effect")
				}
				return f.pair.RevalidatePair(ctx, root)
			}}
			if err := f.run(t, pair, nil); err != ReasonStateInvalid || len(f.steps) != 0 || f.pair.PublicationAttempted() || !sweepExists(t, removable) {
				t.Fatal("census refusal changed the journal, trust record or sweep inputs")
			}
		})
	}
}

func TestUpdateStageStopsOnTemporaryRecordCallbackError(t *testing.T) {
	for _, row := range []string{"claims", "tickets"} {
		t.Run(row, func(t *testing.T) {
			f := newStageCutFixture(t)
			dir := filepath.Join(f.input.root, "journal", "updates", "tickets")
			if row == "claims" {
				dir = filepath.Join(f.input.root, "journal", "updates", sweepOrigin, "claims")
			}
			key := filepath.Join(dir, ".pending-7")
			requireInstallationPublishFixture(t, os.MkdirAll(dir, 0700))
			requireInstallationPublishFixture(t, os.WriteFile(key, nil, 0600))
			f.records[key] = update.StageMember{Temporary: true}
			cut := errors.New("private record unlink refused")
			var calls int
			f.request.StageRecord = func(name string, m update.StageMember, o update.StageObservation, step update.StageStep) (update.StageMember, error) {
				calls++
				if name != key || o.Object != key || o.Kind != update.StageWhole || !m.Temporary || step != update.StageSweep {
					t.Fatal("stage record callback did not receive the present temporary at its exact key")
				}
				return m, cut
			}
			if err := f.run(t, f.pair, nil); err != cut || calls != 1 || f.pair.PublicationAttempted() || !sweepExists(t, key) {
				t.Fatal("temporary record callback refusal did not stop staging at the first error")
			}
		})
	}
}

func TestUpdateStageNativeMoveBeforeSeal(t *testing.T) {
	t.Run("ordinary_owner", func(t *testing.T) {
		installationHoldUser(t)
		root, g, _ := payloadFixture(t)
		old, otherParent := filepath.Join(root, "payload", g.Name), filepath.Join(root, "other")
		requireInstallationPublishFixture(t, os.Mkdir(otherParent, 0700))
		moved := filepath.Join(otherParent, g.Name)
		if err := os.Rename(old, moved); !errors.Is(err, unix.EACCES) || !sweepExists(t, old) || sweepExists(t, moved) {
			t.Fatalf("sealed cross-parent move returned %v, want EACCES with the source intact", err)
		}
		requireInstallationPublishFixture(t, os.Chmod(old, 0700))
		requireInstallationPublishFixture(t, os.Rename(old, moved))
		dir, err := os.Open(moved)
		requireInstallationPublishFixture(t, err)
		t.Cleanup(func() { requireInstallationPublishFixture(t, dir.Close()) })
		_, err = verifyUpdateStageTree(t.Context(), dir, g, 0700)
		requireInstallationPublishFixture(t, err)
	})
	testStageFollowup(t, func(t *testing.T, f *stageFollowupFixture) {
		cut := errors.New("cut after introduction")
		if err := f.run(t, f.pair, func(step string) error {
			if step == "seal generation" {
				return cut
			}
			return nil
		}); err != cut {
			t.Fatalf("cut between introduction and seal returned %v", err)
		}
		for name, member := range f.records {
			c := member.Claims[0]
			if c.Location == update.StageIntroduced {
				info, err := os.Stat(f.object(t, name))
				requireInstallationPublishFixture(t, err)
				if info.Mode().Perm() != 0700 {
					t.Fatal("staging introduced a sealed or malformed tree")
				}
			}
			f.wantClaimSweep(c, c.Location == update.StageIntroduced)
		}
		if len(f.want) != 2 {
			t.Fatal("introduction cut lost a claim")
		}
	})
}
