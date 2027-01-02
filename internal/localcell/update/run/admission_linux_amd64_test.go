package run

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

var admissionCalls = []string{
	"Observe", "Normalize", "ReadUpdateInput", "ReadUpdateSelection", "ReadSource", "Pair",
	"LookIdleNames", "AdmitCold", "Room", "Revalidate", "Reap", "RestoreIdleNames",
}

var errAdmissionRead = errors.New("injected admission failure")

type admissionFixture struct {
	ctx         context.Context
	cancel      context.CancelFunc
	calls       []string
	fail        map[string]error
	cancelAt    string
	observation trust.UpdateObservation
	opening     port.Opening
	set         trust.SetBundle
	selection   trust.UpdateSelectionInput
	layouts     port.Layouts
	pair        update.Pair
	schemas     update.Schemas
	pairReason  update.Reason
	exact       bool
	port        port.Local
	session     trust.UpdateSession
	request     admissionRequest
	seenPair    update.Observed
	seenSource  port.Source
	seenRoom    admissionAnswer
}

var admissionRoomAmounts = port.Room{WorkingBytes: 96, SettlementBytes: 160, BlockSize: 32, DueBlocks: 211, DueNames: 223, CopyNames: 227}

func newAdmissionFixture(t *testing.T) *admissionFixture {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	f := &admissionFixture{
		ctx: ctx, cancel: cancel, fail: make(map[string]error), exact: true,
		opening: port.Opening{Mark: update.NextAbsent, Operation: update.NextNoOperation, Fence: update.NextFenceAbsent},
		layouts: port.Layouts{Cell: 71, Principals: 81},
		schemas: update.Schemas{Core: 19, Sync: 29}, pairReason: update.ReasonAllowed,
	}
	f.request = admissionRequest{
		directory: "/supplied-set", tag: "v4.8.19",
		roots: []trust.PublicKey{{KeyID: "fixture-root"}},
		clock: trust.Clock{Now: time.Unix(1234567, 0).UTC(), Trusted: true},
		readRegistration: func(ctx context.Context) (string, string, error) {
			admissionEqual(t, "registration context", ctx, f.ctx)
			return "fixture-unit", "fixture-link", f.record("ReadRegistration")
		},
	}
	source := trust.Generation{
		Name: "selected", ManifestDigest: strings.Repeat("a", 64), Channel: "source-channel", Sequence: 31, Tag: "v3.2.1",
		OS: "source-os", Arch: "source-arch",
	}
	f.observation = trust.UpdateObservation{
		UID: 1701, Activated: source.Name,
		Journal: trust.HandoffJournal{Version: 1, Revision: 42},
		Channel: trust.ChannelReceipt{
			Channel: "unmanaged", InstallingIdentity: "1701", DeclaredAt: f.request.clock.Now, Revision: 1,
			ComponentSet: &trust.ComponentSetIdentity{
				ManifestDigest: strings.Repeat("b", 64), Channel: "installation-channel", Sequence: 12, Tag: "v2.1.0",
			},
		},
	}
	f.selection = trust.UpdateSelectionInput{
		Generation: source, PostgreSQLVersion: "16.11", CoreSchemaTarget: 19,
		Journal: trust.HandoffJournal{Version: 1, Revision: 53},
		Rows: map[string]update.HandoffRow{
			source.Name: {Generation: "selected-row-generation", Receipt: "selected-receipt", Binding: "selected-commitment"},
			"other":     {Generation: "other-row-generation", Receipt: "other-receipt", Binding: "other-commitment"},
		},
		TargetAnchor: &trust.HandoffAnchor{Document: "target-anchor"},
	}
	archive := trust.Archive{Size: 5, SHA256: strings.Repeat("c", 64), Format: "tar.gz"}
	entry := trust.InventoryEntry{Path: "bin/program", Size: 4, SHA256: strings.Repeat("d", 64), Mode: "0755", Executable: true}
	f.set = trust.SetBundle{
		Set:      trust.VerifiedSet{Document: []byte("accepted fixture document")},
		Manifest: trust.ComponentSet{Channel: "target-channel", ReleaseSequence: 61, ReleaseTag: f.request.tag},
		Platform: trust.Platform{OS: "linux", Arch: "amd64", Components: []trust.Component{
			{Role: "service_host", Version: "4.8.19", Archive: archive, Inventory: []trust.InventoryEntry{entry}},
			{Role: "postgresql", Version: "16.17", Schema: trust.Schema{Target: 23}, Archive: archive, Inventory: []trust.InventoryEntry{entry}},
		}},
	}
	f.pair = update.Pair{TargetSchemas: update.Schemas{Core: 23, Sync: 37}, PostgreSQLMajor: 16}
	f.installFakes(t)
	return f
}

func (f *admissionFixture) installFakes(t *testing.T) {
	f.session = trust.UpdateSession{
		Observe: func() (trust.UpdateObservation, error) {
			return f.observation, f.record("Observe")
		},
		ReadUpdateInput: func(dir string, roots []trust.PublicKey, clock trust.Clock, tag, goos, arch string) (trust.SetBundle, error) {
			admissionEqual(t, "set directory", dir, f.request.directory)
			admissionEqual(t, "trust roots", roots, f.request.roots)
			admissionEqual(t, "clock", clock, f.request.clock)
			admissionEqual(t, "release tag", tag, f.request.tag)
			admissionEqual(t, "set OS", goos, "linux")
			admissionEqual(t, "set architecture", arch, "amd64")
			return f.set, f.record("ReadUpdateInput")
		},
		ReadUpdateSelection: func(observation trust.UpdateObservation) (trust.UpdateSelectionInput, error) {
			admissionEqual(t, "selection observation", observation, f.observation)
			return f.selection, f.record("ReadUpdateSelection")
		},
		LookIdleNames: func(journal trust.HandoffJournal) (bool, error) {
			admissionEqual(t, "look journal", journal, f.observation.Journal)
			return f.exact, f.record("LookIdleNames")
		},
		Revalidate: func(journal trust.HandoffJournal) error {
			admissionEqual(t, "revalidation journal", journal, f.observation.Journal)
			return f.record("Revalidate")
		},
		RestoreIdleNames: func(journal trust.HandoffJournal) error {
			admissionEqual(t, "restore journal", journal, f.observation.Journal)
			return f.record("RestoreIdleNames")
		},
	}
	f.port = port.Local{
		Normalize: func(ctx context.Context, subject port.Subject) (port.Opening, error) {
			admissionEqual(t, "normalize context", ctx, f.ctx)
			admissionEqual(t, "normalize subject", subject, port.Subject{})
			return f.opening, f.record("Normalize")
		},
		ReadSource: func(ctx context.Context, source port.Source) (port.Layouts, error) {
			admissionEqual(t, "source context", ctx, f.ctx)
			f.seenSource = source
			return f.layouts, f.record("ReadSource")
		},
		AdmitCold: func(ctx context.Context, register func(context.Context) (string, string, error)) error {
			admissionEqual(t, "cold context", ctx, f.ctx)
			if reflect.ValueOf(register).Pointer() != reflect.ValueOf(f.request.readRegistration).Pointer() {
				t.Error("registration reader was not forwarded")
			}
			return f.record("AdmitCold")
		},
		Reap: func(ctx context.Context) error {
			admissionEqual(t, "reap context", ctx, f.ctx)
			return f.record("Reap")
		},
	}
	f.request.admitPair = func(observed update.Observed) (update.Pair, update.Schemas, update.Reason) {
		f.seenPair = observed
		_ = f.record("Pair")
		return f.pair, f.schemas, f.pairReason
	}
	f.request.room = func(ctx context.Context, answer admissionAnswer) (port.Room, error) {
		admissionEqual(t, "room context", ctx, f.ctx)
		f.seenRoom = answer
		return admissionRoomAmounts, f.record("Room")
	}
}

func (f *admissionFixture) record(name string) error {
	f.calls = append(f.calls, name)
	if name == f.cancelAt {
		f.cancel()
	}
	return f.fail[name]
}

func (f *admissionFixture) run() (admissionAnswer, error) {
	return admitUpdate(f.ctx, f.port, f.session, f.request)
}

func (f *admissionFixture) installed(t *testing.T) {
	t.Helper()
	target, err := f.set.GenerationMetadata()
	if err != nil {
		t.Fatal("invalid test set")
	}
	f.selection.Generation.ManifestDigest = target.ManifestDigest
}

func admissionEqual(t *testing.T, field string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s changed", field)
	}
}

func admissionCheckCalls(t *testing.T, f *admissionFixture, want []string) {
	t.Helper()
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls = %v, want %v", f.calls, want)
	}
}

func admissionRefused(t *testing.T, err error, token update.ResultToken, reason update.ResultReason) *update.Refusal {
	t.Helper()
	var got *update.Refusal
	if !errors.As(err, &got) {
		t.Fatalf("got admission error type %T, want %s/%s", err, token, reason)
	}
	if got.Token != token || got.Reason != reason {
		t.Errorf("admission = %s/%s, want %s/%s", got.Token, got.Reason, token, reason)
	}
	return got
}

func TestAdmitUpdateGood(t *testing.T) {
	for _, row := range []struct {
		name  string
		exact bool
	}{{"exact", true}, {"restorable", false}} {
		t.Run(row.name, func(t *testing.T) {
			f := newAdmissionFixture(t)
			f.exact = row.exact
			got, err := f.run()
			if err != nil || got.kind != admissionMayStart {
				t.Fatalf("admission kind = %v, error = %v", got.kind, err)
			}
			admissionCheckCalls(t, f, admissionCalls)
			target, err := f.set.GenerationMetadata()
			if err != nil {
				t.Fatal("invalid test set")
			}
			want := admissionAnswer{
				observation: f.observation, opening: f.opening, selection: f.selection, set: f.set,
				target: target, pair: f.pair, sourceSchemas: f.schemas,
			}
			admissionEqual(t, "room input", f.seenRoom, want)
			want.kind, want.room = admissionMayStart, admissionRoomAmounts
			admissionEqual(t, "answer", got, want)
		})
	}
}

func TestAdmitUpdateRefusals(t *testing.T) {
	refused, unfinished := update.ResultRefused, update.ResultUnfinished
	rows := []struct {
		name   string
		change func(*admissionFixture)
		token  update.ResultToken
		reason update.ResultReason
		prefix int
		judge  bool
	}{
		{"development", func(f *admissionFixture) { f.request.tag = "" }, refused, update.ReasonDevelopmentBuild, 0, false},
		{"observe", func(f *admissionFixture) { f.fail["Observe"] = errAdmissionRead }, unfinished, update.ReasonRecordsNotReadable, 1, false},
		{"normalize", func(f *admissionFixture) { f.fail["Normalize"] = errAdmissionRead }, unfinished, update.ReasonRecordsNotReadable, 2, true},
		{"no_activated", func(f *admissionFixture) { f.observation.Activated = "" }, unfinished, update.ReasonStateUnclear, 2, false},
		{"activating", func(f *admissionFixture) { f.observation.Activating = "other" }, unfinished, update.ReasonStateUnclear, 2, false},
		{"installation", func(f *admissionFixture) { f.observation.UID++ }, refused, update.ReasonCellDiffers, 2, true},
		{"replay", func(f *admissionFixture) { f.fail["ReadUpdateInput"] = fmt.Errorf("set: %w", trust.ReasonReplay) }, refused, update.ReasonTargetNotNewer, 3, true},
		{"set", func(f *admissionFixture) { f.fail["ReadUpdateInput"] = trust.ReasonWrongTag }, refused, update.ReasonSetNotAccepted, 3, true},
		{"metadata", func(f *admissionFixture) {
			f.set.Platform.Components[0].Inventory = nil
			f.pair.TargetSchemas.Core = 0
		}, refused, update.ReasonSetNotAccepted, 3, true},
		{"selection", func(f *admissionFixture) { f.fail["ReadUpdateSelection"] = errAdmissionRead }, refused, update.ReasonCellDiffers, 4, true},
		{"source", func(f *admissionFixture) {
			f.fail["ReadSource"] = &update.Refusal{Token: refused, Reason: update.ReasonHistoryMissing}
		}, refused, update.ReasonHistoryMissing, 5, false},
		{"source_raw", func(f *admissionFixture) { f.fail["ReadSource"] = errAdmissionRead }, refused, update.ReasonCellDiffers, 5, true},
		{"pair", func(f *admissionFixture) { f.pairReason = update.ReasonLayout }, refused, update.ReasonReleasePairNotSupported, 6, false},
		{"target_core", func(f *admissionFixture) { f.pair.TargetSchemas.Core++ }, refused, update.ReasonReleasePairNotSupported, 6, false},
		{"target_core_negative", func(f *admissionFixture) {
			f.set.Platform.Components[1].Schema.Target = ^uint64(0)
			f.pair.TargetSchemas.Core = -1
		}, refused, update.ReasonReleasePairNotSupported, 6, false},
		{"default_pair", func(f *admissionFixture) { f.request.admitPair = nil }, refused, update.ReasonReleasePairNotSupported, 5, false},
		{"names", func(f *admissionFixture) { f.fail["LookIdleNames"] = errAdmissionRead }, refused, update.ReasonNamesNotOurs, 7, true},
		{"cold", func(f *admissionFixture) {
			f.fail["AdmitCold"] = &update.Refusal{Token: refused, Reason: update.ReasonBusy}
		}, refused, update.ReasonBusy, 8, false},
		{"cold_raw", func(f *admissionFixture) { f.fail["AdmitCold"] = errAdmissionRead }, refused, update.ReasonCellDiffers, 8, true},
		{"no_room_reader", func(f *admissionFixture) { f.request.room = nil }, unfinished, update.ReasonStateUnclear, 8, false},
		{"room_raw", func(f *admissionFixture) { f.fail["Room"] = errAdmissionRead }, refused, update.ReasonCellDiffers, 9, true},
		{"room_restorable_names", func(f *admissionFixture) {
			f.exact = false
			f.fail["Room"] = &update.Refusal{Token: refused, Reason: update.ReasonNotEnoughSpace}
		}, refused, update.ReasonNotEnoughSpace, 9, false},
		{"revalidate", func(f *admissionFixture) { f.fail["Revalidate"] = errAdmissionRead }, unfinished, update.ReasonLockLost, 10, false},
		{"revalidate_canceled", func(f *admissionFixture) { f.cancelAt = "Revalidate" }, refused, update.ReasonStopped, 10, false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			f := newAdmissionFixture(t)
			row.change(f)
			_, err := f.run()
			got := admissionRefused(t, err, row.token, row.reason)
			want := admissionCalls[:row.prefix]
			if row.judge {
				want = append(slices.Clone(want), "Revalidate")
			}
			admissionCheckCalls(t, f, want)
			if row.name == "pair" || row.name == "default_pair" {
				want := update.ReasonLayout
				if row.name == "default_pair" {
					want = update.ReasonEmpty
				}
				if got.Cause == nil || got.Cause.Error() != want.String() {
					t.Error("refusal lost the pair reason")
				}
			}
		})
	}
}

func TestAdmitUpdateOpening(t *testing.T) {
	for _, row := range []struct {
		name      string
		opening   port.Opening
		kind      admissionKind
		token     update.ResultToken
		reason    update.ResultReason
		continues bool
	}{
		{name: "removing", opening: port.Opening{Mark: update.NextExact}, token: update.ResultRefused, reason: update.ReasonCellDiffers},
		{name: "unread_mark", token: update.ResultUnfinished, reason: update.ReasonStateUnclear},
		{name: "other_mark", opening: port.Opening{Mark: update.NextOther}, token: update.ResultUnfinished, reason: update.ReasonStateUnclear},
		{name: "open", opening: port.Opening{Mark: update.NextAbsent, Operation: update.NextOpen, Subject: port.Subject{ID: "pending", Generation: 3}}, kind: admissionUpdateOpen},
		{name: "torn", opening: port.Opening{Mark: update.NextAbsent, Operation: update.NextTornOpener}, token: update.ResultRefused, reason: update.ReasonCellDiffers},
		{name: "foreign", opening: port.Opening{Mark: update.NextAbsent, Operation: update.NextForeign}, token: update.ResultRefused, reason: update.ReasonCellDiffers},
		{name: "idle_fence", opening: port.Opening{Mark: update.NextAbsent, Operation: update.NextNoOperation, Fence: update.NextFenceForeign}, token: update.ResultUnfinished, reason: update.ReasonStateUnclear},
		{name: "closed_fence", opening: port.Opening{Mark: update.NextAbsent, Closed: true}, token: update.ResultUnfinished, reason: update.ReasonStateUnclear},
		{name: "unrecognized_operation", opening: port.Opening{Mark: update.NextAbsent, Operation: "unknown", Fence: update.NextFenceAbsent}, token: update.ResultUnfinished, reason: update.ReasonStateUnclear},
		{name: "absent_log", opening: port.Opening{Mark: update.NextAbsent}, kind: admissionMayStart, continues: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newAdmissionFixture(t)
			f.opening = row.opening
			if row.kind == admissionUpdateOpen {
				f.fail["ReadUpdateInput"] = trust.ReasonWrongTag
			}
			got, err := f.run()
			if row.token != "" {
				_ = admissionRefused(t, err, row.token, row.reason)
			} else {
				if err != nil || got.kind != row.kind {
					t.Fatalf("admission kind = %v, want %v, error = %v", got.kind, row.kind, err)
				}
				admissionEqual(t, "opening", got.opening, f.opening)
				admissionEqual(t, "observation", got.observation, f.observation)
			}
			want := admissionCalls[:2]
			if row.continues {
				want = admissionCalls
			}
			admissionCheckCalls(t, f, want)
		})
	}
}

func TestAdmitUpdateInstalled(t *testing.T) {
	for _, row := range []struct {
		name    string
		closed  bool
		exact   bool
		lookErr error
	}{
		{name: "closed_restorable", closed: true},
		{name: "closed_exact", closed: true, exact: true},
		{name: "closed_refused", closed: true, lookErr: errAdmissionRead},
		{name: "idle_restorable"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newAdmissionFixture(t)
			f.installed(t)
			if row.closed {
				f.opening.Closed, f.opening.Operation = true, ""
			}
			f.exact, f.fail["LookIdleNames"] = row.exact, row.lookErr
			got, err := f.run()
			want := slices.Clone(admissionCalls[:4])
			if row.closed {
				want = append(want, "LookIdleNames")
			}
			switch {
			case row.lookErr != nil:
				_ = admissionRefused(t, err, update.ResultRefused, update.ReasonNamesNotOurs)
				want = append(want, "Revalidate")
			case row.closed && !row.exact:
				if err != nil || got.kind != admissionNamesDue {
					t.Fatalf("admission kind = %v, want names due, error = %v", got.kind, err)
				}
				admissionEqual(t, "closed opening", got.opening, f.opening)
				admissionEqual(t, "names observation", got.observation, f.observation)
			default:
				_ = admissionRefused(t, err, update.ResultRefused, update.ReasonAlreadyInstalled)
			}
			admissionCheckCalls(t, f, want)
		})
	}
}

func TestAdmitUpdateInputs(t *testing.T) {
	f := newAdmissionFixture(t)
	got, err := f.run()
	if err != nil || got.kind != admissionMayStart {
		t.Fatalf("admission kind = %v, error = %v", got.kind, err)
	}
	for _, row := range []struct {
		name      string
		got, want any
	}{
		{"source_row_generation", f.seenSource.Generation, "selected-row-generation"},
		{"source_receipt", f.seenSource.Receipt, "selected-receipt"},
		{"source_commitment", f.seenSource.Commitment, "selected-commitment"},
		{"source_postgresql", f.seenSource.PostgreSQL, "16.11"},
		{"source_core", f.seenSource.Core, uint64(19)},
		{"pair_source_digest", f.seenPair.Source.ManifestDigest, f.selection.Generation.ManifestDigest},
		{"pair_source_channel", f.seenPair.Source.Channel, "source-channel"},
		{"pair_source_sequence", f.seenPair.Source.Sequence, uint64(31)},
		{"pair_source_tag", f.seenPair.Source.Tag, "v3.2.1"},
		{"pair_target_digest", f.seenPair.Target.ManifestDigest, got.target.ManifestDigest},
		{"pair_target_channel", f.seenPair.Target.Channel, "target-channel"},
		{"pair_target_sequence", f.seenPair.Target.Sequence, uint64(61)},
		{"pair_target_tag", f.seenPair.Target.Tag, "v4.8.19"},
		{"pair_platform_os", f.seenPair.Platform.OS, "linux"},
		{"pair_platform_arch", f.seenPair.Platform.Arch, "amd64"},
		{"pair_core", f.seenPair.InstalledSchemas.Core, 19},
		{"pair_sync", f.seenPair.InstalledSchemas.Sync, 0},
		{"pair_source_postgresql", f.seenPair.SourcePostgreSQL, "16.11"},
		{"pair_target_postgresql", f.seenPair.TargetPostgreSQL, "16.17"},
		{"pair_layout", f.seenPair.LayoutVersion, 71},
		{"pair_principal_layout", f.seenPair.PrincipalLayoutVersion, 81},
		{"pair_running_release", f.seenPair.RunningRelease, "4.8.19"},
	} {
		t.Run(row.name, func(t *testing.T) { admissionEqual(t, row.name, row.got, row.want) })
	}
}

func TestAdmitUpdateJudging(t *testing.T) {
	refused, unfinished := update.ResultRefused, update.ResultUnfinished
	typed := &update.Refusal{Token: refused, Reason: update.ReasonNamesNotOurs, Object: "fixture-name", Cause: errAdmissionRead}
	reap := &update.Refusal{Token: unfinished, Reason: update.ReasonLockLost, Cause: errAdmissionRead}
	for _, row := range []struct {
		name, step, cancelAt string
		err                  error
		loseHold             bool
		token                update.ResultToken
		reason               update.ResultReason
		prefix               int
		judge                bool
	}{
		{"lock_lost", "ReadUpdateSelection", "", errAdmissionRead, true, unfinished, update.ReasonLockLost, 4, true},
		{"lock_lost_canceled", "ReadUpdateSelection", "ReadUpdateSelection", errAdmissionRead, true, unfinished, update.ReasonLockLost, 4, true},
		{"stopped", "ReadUpdateSelection", "ReadUpdateSelection", errAdmissionRead, false, refused, update.ReasonStopped, 4, true},
		{"classified", "ReadUpdateSelection", "ReadUpdateSelection", fmt.Errorf("wrapped: %w", typed), true, refused, update.ReasonNamesNotOurs, 4, false},
		{"observe_canceled", "Observe", "Observe", errAdmissionRead, true, unfinished, update.ReasonRecordsNotReadable, 1, false},
		{"normalize_canceled", "Normalize", "Normalize", errAdmissionRead, false, unfinished, update.ReasonStateUnclear, 2, true},
		{"final_lock_lost_canceled", "Revalidate", "Revalidate", errAdmissionRead, false, unfinished, update.ReasonLockLost, 10, false},
		{"reap_refusal", "Reap", "", reap, false, unfinished, update.ReasonLockLost, 11, false},
		{"reap_canceled", "Reap", "Reap", nil, false, refused, update.ReasonStopped, 11, false},
		{"reap_error_canceled", "Reap", "Reap", errAdmissionRead, false, unfinished, update.ReasonStateUnclear, 11, true},
		{"restore_error", "RestoreIdleNames", "", errAdmissionRead, false, unfinished, update.ReasonStateUnclear, 12, false},
		{"restore_canceled", "RestoreIdleNames", "RestoreIdleNames", errAdmissionRead, false, unfinished, update.ReasonStateUnclear, 12, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newAdmissionFixture(t)
			f.fail[row.step], f.cancelAt = row.err, row.cancelAt
			if row.loseHold {
				f.fail["Revalidate"] = trust.ReasonInstallationInvalid
			}
			_, err := f.run()
			got := admissionRefused(t, err, row.token, row.reason)
			if want, explicit := map[string]*update.Refusal{"classified": typed, "reap_refusal": reap}[row.name]; explicit && got != want {
				t.Error("classified refusal changed")
			}
			want := admissionCalls[:row.prefix]
			if row.judge {
				want = append(slices.Clone(want), "Revalidate")
			}
			admissionCheckCalls(t, f, want)
		})
	}
}
