package run

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

const (
	prepareSourceGeneration = "stable-31-aaaaaaaaaaaaaaaa"
	prepareOtherGeneration  = "stable-26-eeeeeeeeeeeeeeee"
	prepareTargetGeneration = "stable-61-b77922604cb37d20"
)

type prepareFixture struct {
	*admissionFixture
	input    port.Preparation
	prepared port.Prepared
}

func newPrepareFixture(t *testing.T) *prepareFixture {
	t.Helper()
	f := &prepareFixture{
		admissionFixture: newAdmissionFixture(t),
		prepared:         port.Prepared{UpdateID: "prepared-operation", Generation: 73},
	}
	f.observation.Activated = prepareSourceGeneration
	f.set.Manifest.Channel = "stable"
	f.selection.Rows = map[string]update.HandoffRow{
		prepareSourceGeneration: {Generation: "selected-row-generation", State: "activated", Entry: "selected-entry", Receipt: "selected-receipt", Binding: "selected-commitment"},
		prepareOtherGeneration:  {Generation: "other-row-generation", State: "staged", Entry: "other-entry", Receipt: "other-receipt"},
	}
	f.selection.TargetAnchor = &trust.HandoffAnchor{
		Document: strings.Repeat("1", 64), Installed: strings.Repeat("2", 64),
	}
	f.selection.Journal = trust.HandoffJournal{Version: 2, Revision: 53, Generations: map[string]trust.HandoffRecord{
		prepareSourceGeneration: {
			State: "activated", Revision: 51, Predecessor: &trust.HandoffPredecessor{},
			Receipt:       &trust.ActivationReceipt{Version: 1, Generation: prepareSourceGeneration, ActivatedAt: f.request.clock.Now},
			StagingAnchor: trust.HandoffAnchor{Document: strings.Repeat("a", 64), Installed: strings.Repeat("3", 64)},
		},
		prepareOtherGeneration: {
			State:         "staged",
			StagingAnchor: trust.HandoffAnchor{Document: strings.Repeat("e", 64), Installed: strings.Repeat("4", 64)},
		},
	}}
	f.encodeJournal(t)
	// Keep admitted pair identities distinct from the selection and metadata.
	f.pair.Source = update.Set{ManifestDigest: strings.Repeat("5", 64), Channel: "pair-source", Sequence: 63, Tag: "v3.2.7"}
	f.pair.Target = update.Set{ManifestDigest: strings.Repeat("6", 64), Channel: "pair-target", Sequence: 67, Tag: "v4.8.23"}
	f.pair.MigrationDigest = strings.Repeat("7", 64)
	f.port.Prepare = func(ctx context.Context, input port.Preparation) (port.Prepared, error) {
		admissionEqual(t, "prepare context", ctx, f.ctx)
		f.input = input
		if err := f.record("Prepare"); err != nil {
			return port.Prepared{}, err
		}
		return f.prepared, nil
	}
	f.port.Open = func(ctx context.Context) error {
		admissionEqual(t, "open context", ctx, f.ctx)
		return f.record("Open")
	}
	return f
}

func (f *prepareFixture) encodeJournal(t *testing.T) {
	t.Helper()
	canonical, err := trust.HandoffCanonical(f.selection.Journal)
	if err != nil {
		t.Fatal("could not encode preparation fixture journal")
	}
	f.selection.Canonical = canonical
}

func (f *prepareFixture) admitted(t *testing.T) admissionAnswer {
	t.Helper()
	answer, err := f.run()
	if err != nil || answer.kind != admissionMayStart {
		t.Fatalf("admission kind = %v, error = %v", answer.kind, err)
	}
	return answer
}

func prepareOtherRowsDigest() string {
	rows := fmt.Sprintf(`{"stable-26-eeeeeeeeeeeeeeee":{"activation_revision":0,"predecessor":null,"receipt":null,"staging_anchor":{"document":%q,"installed":%q},"state":"staged","update_binding":null}}`, strings.Repeat("e", 64), strings.Repeat("4", 64))
	return update.Digest([]byte(rows))
}

func TestPrepareUpdateOrder(t *testing.T) {
	f := newPrepareFixture(t)
	answer := f.admitted(t)
	got, err := prepareUpdate(f.ctx, f.port, answer)
	if err != nil {
		t.Fatalf("prepareUpdate failed: %v", err)
	}
	admissionEqual(t, "prepared operation", got, f.prepared)
	admissionCheckCalls(t, f.admissionFixture, append(slices.Clone(admissionCalls), "Prepare", "Open"))
}

func TestPrepareUpdateValues(t *testing.T) {
	f := newPrepareFixture(t)
	answer := f.admitted(t)
	if _, err := prepareUpdate(f.ctx, f.port, answer); err != nil {
		t.Fatalf("prepareUpdate failed: %v", err)
	}
	want := port.Preparation{
		Journal:          f.selection.Canonical,
		Source:           update.Set{ManifestDigest: strings.Repeat("5", 64), Channel: "pair-source", Sequence: 63, Tag: "v3.2.7"},
		Target:           update.Set{ManifestDigest: strings.Repeat("6", 64), Channel: "pair-target", Sequence: 67, Tag: "v4.8.23"},
		SchemaFrom:       update.Schemas{Core: 19, Sync: 29},
		SchemaTo:         update.Schemas{Core: 23, Sync: 37},
		Migration:        strings.Repeat("7", 64),
		PostgreSQL:       "16.17",
		Channel:          "unmanaged",
		ChannelAction:    "none",
		SourceGeneration: "stable-31-aaaaaaaaaaaaaaaa",
		SourceEntry:      "selected-entry",
		SourceReceipt:    "selected-receipt",
		TargetGeneration: "stable-61-b77922604cb37d20",
		TargetDocument:   strings.Repeat("1", 64),
		TargetInstalled:  strings.Repeat("2", 64),
		Host:             update.HostMember{Path: "bin/program", Role: "service_host", Size: 4, Digest: strings.Repeat("d", 64)},
		OtherRows:        prepareOtherRowsDigest(),
		TargetStaged:     false,
		WorkingBytes:     96,
		SettlementBytes:  160,
		BlockSize:        32,
	}
	fields := reflect.TypeFor[port.Preparation]()
	for i := range fields.NumField() {
		admissionEqual(t, fields.Field(i).Name, reflect.ValueOf(f.input).Field(i).Interface(), reflect.ValueOf(want).Field(i).Interface())
	}
}

func TestPrepareUpdateTargetRow(t *testing.T) {
	for _, row := range []struct {
		name        string
		state       string
		wrongAnchor bool
		noJournal   bool
		wantStaged  bool
	}{
		{name: "same_anchor", state: "staged", wantStaged: true},
		{name: "different_anchor", state: "staged", wrongAnchor: true},
		{name: "absent_journal_row", state: "staged", noJournal: true},
		{name: "faulted", state: "faulted"},
		{name: "superseded", state: "superseded"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newPrepareFixture(t)
			anchor := *f.selection.TargetAnchor
			if row.wrongAnchor {
				anchor.Installed = strings.Repeat("8", 64)
			}
			record := trust.HandoffRecord{State: row.state, StagingAnchor: anchor}
			switch row.state {
			case "faulted":
				record.Predecessor = &trust.HandoffPredecessor{Generation: prepareSourceGeneration, Revision: 50}
			case "superseded":
				record.Revision = 48
				record.Predecessor = &trust.HandoffPredecessor{}
				record.Receipt = &trust.ActivationReceipt{Version: 1, Generation: prepareTargetGeneration, ActivatedAt: f.request.clock.Now}
			}
			f.selection.Rows[prepareTargetGeneration] = update.HandoffRow{Generation: prepareTargetGeneration, State: row.state}
			if row.noJournal {
				// Even when both anchor values are zero, a missing journal row cannot be staged.
				f.selection.TargetAnchor = &trust.HandoffAnchor{}
			} else {
				f.selection.Journal.Generations[prepareTargetGeneration] = record
				f.encodeJournal(t)
			}
			answer := f.admitted(t)
			f.calls = nil
			got, err := prepareUpdate(f.ctx, f.port, answer)
			if !row.wantStaged {
				_ = admissionRefused(t, err, update.ResultRefused, update.ReasonReleasePairNotSupported)
				admissionCheckCalls(t, f.admissionFixture, nil)
				return
			}
			if err != nil {
				t.Fatalf("prepareUpdate failed: %v", err)
			}
			admissionEqual(t, "prepared operation", got, f.prepared)
			admissionEqual(t, "TargetStaged", f.input.TargetStaged, true)
			admissionEqual(t, "OtherRows", f.input.OtherRows, prepareOtherRowsDigest())
			admissionCheckCalls(t, f.admissionFixture, []string{"Prepare", "Open"})
		})
	}
}

func TestPrepareUpdateBeforeEffects(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*admissionAnswer)
		token  update.ResultToken
		reason update.ResultReason
	}{
		{"no_anchor", func(a *admissionAnswer) { a.selection.TargetAnchor = nil }, update.ResultUnfinished, update.ReasonStateUnclear},
		{"no_host", func(a *admissionAnswer) { a.target.Host = "" }, update.ResultRefused, update.ReasonSetNotAccepted},
		{"unreadable_journal", func(a *admissionAnswer) { a.selection.Canonical = "{" }, update.ResultUnfinished, update.ReasonStateUnclear},
		{"already_open", func(a *admissionAnswer) { a.kind = admissionUpdateOpen }, update.ResultUnfinished, update.ReasonStateUnclear},
		{"names_due", func(a *admissionAnswer) { a.kind = admissionNamesDue }, update.ResultUnfinished, update.ReasonStateUnclear},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newPrepareFixture(t)
			answer := f.admitted(t)
			row.change(&answer)
			f.calls = nil
			got, err := prepareUpdate(f.ctx, f.port, answer)
			_ = admissionRefused(t, err, row.token, row.reason)
			admissionEqual(t, "prepared operation", got, port.Prepared{})
			admissionCheckCalls(t, f.admissionFixture, nil)
		})
	}
}

func TestPrepareUpdateEffects(t *testing.T) {
	prepareErr := &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonStopped}
	openErr := &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonLockLost}
	for _, row := range []struct {
		name         string
		failAt       string
		cancelAt     string
		wantErr      *update.Refusal
		wantCalls    []string
		wantPrepared bool
	}{
		{name: "prepare_error", failAt: "Prepare", wantErr: prepareErr, wantCalls: []string{"Prepare"}},
		{name: "prepare_ends_work", cancelAt: "Prepare", wantCalls: []string{"Prepare"}},
		{name: "open_error", failAt: "Open", wantErr: openErr, wantCalls: []string{"Prepare", "Open"}, wantPrepared: true},
		{name: "open_ends_work", cancelAt: "Open", wantCalls: []string{"Prepare", "Open"}, wantPrepared: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newPrepareFixture(t)
			answer := f.admitted(t)
			f.calls = nil
			if row.failAt != "" {
				f.fail[row.failAt] = row.wantErr
			}
			f.cancelAt = row.cancelAt
			got, err := prepareUpdate(f.ctx, f.port, answer)
			admissionCheckCalls(t, f.admissionFixture, row.wantCalls)
			if row.cancelAt == "Prepare" {
				stopped := admissionRefused(t, err, update.ResultRefused, update.ReasonStopped)
				if !errors.Is(stopped, context.Canceled) {
					t.Error("stopped refusal lost the canceled WORK cause")
				}
				return
			}
			if row.wantErr != nil {
				if err != row.wantErr {
					t.Errorf("%s refusal did not pass through unchanged", row.failAt)
				}
			} else if err != nil {
				t.Fatalf("prepareUpdate failed: %v", err)
			}
			want := port.Prepared{}
			if row.wantPrepared {
				want = f.prepared
			}
			admissionEqual(t, "prepared operation", got, want)
		})
	}
}

type roomWork struct{}

type roomFixture struct {
	*prepareFixture
	work       context.Context
	claims     map[string]update.StageMember
	measured   trust.UpdateStageMeasurement
	measureErr error
	requests   []trust.UpdateStageMeasurementRequest
	seenValues port.Preparation
	stage      port.StageRoom
	stageErr   error
}

// newRoomFixture puts the real room function into the request. Only the port
// member and the measurement are fakes.
func newRoomFixture(t *testing.T) *roomFixture {
	t.Helper()
	f := &roomFixture{
		prepareFixture: newPrepareFixture(t),
		claims:         map[string]update.StageMember{"fixture-claim": {Invalid: true}},
		measured: trust.UpdateStageMeasurement{
			PayloadCapacity: trust.PayloadCapacity{Generations: 3, InventoryBytes: 5, Fits: true},
			Handoff:         trust.UpdateHandoffSizes{Revision: 7, Rows: 11, Images: [4]uint64{13, 17, 19, 23}},
			TrustBytes:      29, BindingBasis: 31, BindingMovements: 37, NewInventoryBytes: 41, TreeBlocks: 43, TreeInodes: 47,
		},
	}
	f.work = context.WithValue(f.ctx, roomWork{}, true)
	f.set.Verifier = trust.NewVerifier(trust.Options{OS: "fixture"})
	f.port.Room = func(ctx context.Context, values port.Preparation, measure func(context.Context, uint64, map[string]update.StageMember) (port.StageRoom, error)) (port.Room, error) {
		admissionEqual(t, "room context", ctx, f.ctx)
		f.seenValues = values
		f.stage, f.stageErr = measure(f.work, 8192, f.claims)
		return admissionRoomAmounts, f.record("Room")
	}
	f.request.room = admissionRoom(f.port, 104729, func(work context.Context, observed trust.UpdateObservation, r trust.UpdateStageMeasurementRequest) (trust.UpdateStageMeasurement, error) {
		if work != f.work {
			t.Error("the measurement did not get WORK from the call")
		}
		admissionEqual(t, "measured observation", observed, f.observation)
		f.requests = append(f.requests, r)
		return f.measured, f.measureErr
	})
	return f
}

func roomFields(t *testing.T, got, want any) {
	t.Helper()
	g, w := reflect.ValueOf(got), reflect.ValueOf(want)
	for i := range g.NumField() {
		admissionEqual(t, g.Type().Field(i).Name, g.Field(i).Interface(), w.Field(i).Interface())
	}
}

func TestAdmissionRoomMeasurement(t *testing.T) {
	f := newRoomFixture(t)
	answer := f.admitted(t)
	admissionEqual(t, "admission amounts", answer.room, admissionRoomAmounts)
	admissionCheckCalls(t, f.admissionFixture, admissionCalls)
	if len(f.requests) != 1 {
		t.Fatalf("the admission measured %d times, want once", len(f.requests))
	}
	got := f.requests[0]
	if !update.ValidDigest(got.Binding) {
		t.Error("the binding commitment has not the full width of a digest")
	}
	got.Binding = ""
	roomFields(t, got, trust.UpdateStageMeasurementRequest{
		Unit: 8192, Set: trust.VerifiedSet{Document: []byte("accepted fixture document")},
		Components: f.set.Platform.Components, Verifier: f.set.Verifier,
		Host: trust.HandoffHostMember{
			Generation: "stable-61-b77922604cb37d20", Document: update.Digest([]byte("accepted fixture document")),
			Path: "bin/program", Role: "service_host", Size: 4, Digest: strings.Repeat("d", 64),
		},
		Anchor: trust.HandoffAnchor{Document: strings.Repeat("1", 64), Installed: strings.Repeat("2", 64)},
		Budget: 104729, Members: f.claims,
	})
	// The amounts are not known yet. Every other value is the one of Prepare.
	want, err := updatePreparation(answer)
	if err != nil {
		t.Fatalf("the admitted answer gave no preparation: %v", err)
	}
	want.WorkingBytes, want.SettlementBytes, want.BlockSize = 0, 0, 0
	roomFields(t, f.seenValues, want)
}

func TestAdmissionRoomResult(t *testing.T) {
	for _, staged := range []bool{false, true} {
		t.Run(fmt.Sprintf("staged_%t", staged), func(t *testing.T) {
			f := newRoomFixture(t)
			f.measured.Staged, f.measured.Fits = staged, !staged
			f.admitted(t)
			if f.stageErr != nil {
				t.Fatalf("a good measurement failed: %v", f.stageErr)
			}
			roomFields(t, f.stage, port.StageRoom{
				Folders: 3, FolderBytes: 5, Revision: 7, Rows: 11, Images: [4]uint64{13, 17, 19, 23},
				TrustBytes: 29, BindingBasis: 31, BindingMovements: 37, TargetBytes: 41, TreeBlocks: 43, TreeNames: 47,
				Staged: staged, Fits: !staged,
			})
		})
	}
}

func TestAdmissionRoomMeasurementError(t *testing.T) {
	for _, row := range []struct {
		name, object string
		err          error
	}{
		{"leftover", "payload/foreign \"name\"", trust.UpdateStageLeftover{Object: "payload/foreign \"name\""}},
		{"wrapped_leftover", "payload/foreign", fmt.Errorf("measurement: %w", trust.UpdateStageLeftover{Object: "payload/foreign"})},
		{"no_object", "", errAdmissionRead},
		{"reason_alone", "", trust.ReasonHandoffTransition},
		{"own_entry_only_named_in_the_text", "", fmt.Errorf("%w: %q", trust.ReasonStateIO, "payload/stable-2-0011223344556677")},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newRoomFixture(t)
			f.measureErr = row.err
			f.admitted(t)
			admissionEqual(t, "refused stage", f.stage, port.StageRoom{Object: row.object})
			want := row.err
			if row.object != "" {
				want = nil
			}
			if f.stageErr != want {
				t.Errorf("measurement error = %v, want %v", f.stageErr, want)
			}
		})
	}
}

func TestAdmitUpdateRoomRefusal(t *testing.T) {
	f := newRoomFixture(t)
	want := &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonLeftoverUnexplained, Object: "payload/foreign"}
	f.fail["Room"] = want
	if _, err := f.run(); err != want {
		t.Errorf("the refusal of Room changed: %v", err)
	}
	admissionCheckCalls(t, f.admissionFixture, admissionCalls[:9])
}

func TestAdmitUpdateFaultedTargetBeforeRoom(t *testing.T) {
	f := newRoomFixture(t)
	f.selection.Rows[prepareTargetGeneration] = update.HandoffRow{Generation: prepareTargetGeneration, State: "faulted"}
	f.selection.Journal.Generations[prepareTargetGeneration] = trust.HandoffRecord{
		State: "faulted", StagingAnchor: *f.selection.TargetAnchor,
		Predecessor: &trust.HandoffPredecessor{Generation: prepareSourceGeneration, Revision: 50},
	}
	f.encodeJournal(t)
	_, err := f.run()
	admissionCheckCalls(t, f.admissionFixture, admissionCalls[:8])
	_ = admissionRefused(t, err, update.ResultRefused, update.ReasonReleasePairNotSupported)
}

func TestAdmittedRoomReachesPrepare(t *testing.T) {
	f := newRoomFixture(t)
	if _, err := prepareUpdate(f.ctx, f.port, f.admitted(t)); err != nil {
		t.Fatalf("prepareUpdate failed: %v", err)
	}
	admissionEqual(t, "working bytes", f.input.WorkingBytes, uint64(96))
	admissionEqual(t, "settlement bytes", f.input.SettlementBytes, uint64(160))
	admissionEqual(t, "block size", f.input.BlockSize, uint64(32))
	admissionCheckCalls(t, f.admissionFixture, append(slices.Clone(admissionCalls), "Prepare", "Open"))
}
