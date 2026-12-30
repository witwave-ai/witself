package trust

import (
	"math"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	switchTestSource     = "stable-10-aaaaaaaaaaaaaaaa"
	switchTestTarget     = "stable-11-bbbbbbbbbbbbbbbb"
	switchTestSuperseded = "stable-9-cccccccccccccccc"
	switchTestRetired    = "stable-8-dddddddddddddddd"
	switchTestFaulted    = "stable-12-eeeeeeeeeeeeeeee"
	switchTestStaged     = "stable-13-ffffffffffffffff"
	switchTestPending    = "stable-14-0000000000000000"
)

type switchTestInput struct {
	prior   HandoffJournal
	source  HandoffPredecessor
	target  string
	anchor  HandoffAnchor
	binding string
	root    string
	receipt ActivationReceipt
	member  HandoffHostMember
}

func switchTestAnchor(digit string) HandoffAnchor {
	return HandoffAnchor{Document: bridgeTestDigest(digit), Installed: bridgeTestDigest("0")}
}

func switchTestFixture(root, image string) switchTestInput {
	source := HandoffPredecessor{Generation: switchTestSource, Revision: 19}
	row := func(name, state, digit string, revision uint64, predecessor HandoffPredecessor) HandoffRecord {
		binding := bridgeTestDigest(digit)
		return HandoffRecord{State: state, Revision: revision, Receipt: bridgeTestReceipt(name),
			Predecessor: &predecessor, UpdateBinding: &binding, StagingAnchor: switchTestAnchor(digit)}
	}
	superseded := HandoffPredecessor{Generation: switchTestSuperseded, Revision: 17}
	retired := HandoffPredecessor{Generation: switchTestRetired, Revision: 13}
	prior := HandoffJournal{Version: 2, Revision: 28, Generations: map[string]HandoffRecord{
		switchTestSource:     row(switchTestSource, "activated", "1", source.Revision, superseded),
		switchTestSuperseded: row(switchTestSuperseded, "superseded", "2", superseded.Revision, retired),
		switchTestRetired:    row(switchTestRetired, "retired", "3", retired.Revision, HandoffPredecessor{}),
		switchTestFaulted:    {State: "faulted", Predecessor: &superseded, UpdateBinding: new(bridgeTestDigest("4")), StagingAnchor: switchTestAnchor("4")},
		switchTestStaged:     {State: "staged", StagingAnchor: switchTestAnchor("5")},
	}}
	anchor, binding := switchTestAnchor("6"), bridgeTestDigest("a")
	member := HandoffHostMember{Generation: switchTestTarget, Document: anchor.Document, Path: "bin/host",
		Role: "service_host", Digest: bridgeTestDigest("7"), Size: 17}
	receipt := *bridgeTestReceipt(switchTestTarget)
	receipt.Host = filepath.Join(root, "payload", member.Generation, member.Role, filepath.FromSlash(member.Path))
	receipt.Identity.Size, receipt.Identity.Digest = int64(member.Size), member.Digest
	receipt.Args = make([]string, 0, 1)

	switch image {
	case "S":
		prior.Generations[switchTestPending] = HandoffRecord{State: "activating", Predecessor: new(source),
			UpdateBinding: new(bridgeTestDigest("8")), StagingAnchor: switchTestAnchor("8")}
	case "I":
		prior.Generations[switchTestTarget] = HandoffRecord{State: "staged", StagingAnchor: anchor}
	case "C", "X":
		prior.Generations[switchTestTarget] = HandoffRecord{State: "activating", Predecessor: new(source),
			UpdateBinding: new(binding), StagingAnchor: anchor}
	}

	return switchTestInput{prior, source, switchTestTarget, anchor, binding, root, receipt, member}
}

func (input switchTestInput) build(image string) (HandoffJournal, error) {
	switch image {
	case "S":
		return HandoffUpdateStage(input.prior, input.target, input.anchor)
	case "I":
		return HandoffUpdateIntent(input.prior, input.source, input.target, input.binding)
	case "C":
		return HandoffUpdateCommit(input.prior, input.source, input.target, input.binding, input.root, input.receipt, input.member)
	case "X":
		return HandoffUpdateFault(input.prior, input.source, input.target, input.binding)
	default:
		panic("unknown update image")
	}
}

func assertSwitchImage(t *testing.T, got, want HandoffJournal) {
	t.Helper()
	if got.Version != want.Version || got.Revision != want.Revision {
		t.Fatalf("journal header is v%d revision %d, want v%d revision %d",
			got.Version, got.Revision, want.Version, want.Revision)
	}
	if len(got.Generations) != len(want.Generations) {
		t.Fatalf("journal contains %d rows, want %d", len(got.Generations), len(want.Generations))
	}
	for name, expected := range want.Generations {
		if actual, ok := got.Generations[name]; !ok || !reflect.DeepEqual(actual, expected) {
			t.Errorf("generation %s (%s) differs from the expected row", name, expected.State)
		}
	}
}

func assertSwitchDetached(t *testing.T, got, prior HandoffJournal) {
	t.Helper()
	for name, old := range prior.Generations {
		row := got.Generations[name]
		if row.UpdateBinding != nil && row.UpdateBinding == old.UpdateBinding {
			t.Errorf("generation %s shares its update binding with the prior journal", name)
		}
		if row.Predecessor != nil && row.Predecessor == old.Predecessor {
			t.Errorf("generation %s shares its predecessor with the prior journal", name)
		}
		if row.Receipt != nil && row.Receipt == old.Receipt {
			t.Errorf("generation %s shares its receipt with the prior journal", name)
		}
		if row.Receipt != nil && old.Receipt != nil && len(row.Receipt.Args) > 0 && len(old.Receipt.Args) > 0 &&
			&row.Receipt.Args[0] == &old.Receipt.Args[0] {
			t.Errorf("generation %s shares its receipt args with the prior journal", name)
		}
	}
	delete(got.Generations, switchTestStaged)
	if _, ok := prior.Generations[switchTestStaged]; !ok {
		t.Error("deleting a result row deleted the prior row")
	}
}

func TestHandoffUpdateImages(t *testing.T) {
	root := filepath.Join(t.TempDir(), "unmaterialized")
	for _, image := range []string{"S", "I", "C", "X"} {
		t.Run(image, func(t *testing.T) {
			input := switchTestFixture(root, image)
			unchanged := switchTestFixture(root, image).prior
			expected := switchTestFixture(root, image).prior
			expected.Revision++
			row := expected.Generations[input.target]
			switch image {
			case "S":
				row = HandoffRecord{State: "staged", StagingAnchor: input.anchor}
			case "I":
				row.State, row.Predecessor, row.UpdateBinding = "activating", new(input.source), new(input.binding)
			case "C":
				source := expected.Generations[input.source.Generation]
				source.State = "superseded"
				expected.Generations[input.source.Generation] = source
				row.State, row.Revision, row.Receipt = "activated", expected.Revision, new(input.receipt)
			case "X":
				row.State = "faulted"
			}
			expected.Generations[input.target] = row

			got, err := input.build(image)
			if err != nil {
				t.Fatalf("building %s refused: %s", image, reasonOf(err))
			}
			assertSwitchImage(t, got, expected)
			if _, err := HandoffCanonical(got); err != nil {
				t.Fatalf("canonical image refused: %s", reasonOf(err))
			}
			assertSwitchImage(t, input.prior, unchanged)
			assertSwitchDetached(t, got, input.prior)
			if image == "C" {
				if receipt := got.Generations[input.target].Receipt; receipt != nil {
					_ = append(receipt.Args, "changed")
					if input.receipt.Args[:1][0] != "" {
						t.Error("committed receipt shares args capacity with its input receipt")
					}
				}
			}
		})
	}
}

func TestHandoffUpdateStageEmptyJournal(t *testing.T) {
	prior := HandoffJournal{Version: 2, Generations: map[string]HandoffRecord{}}
	anchor := switchTestAnchor("6")
	got, err := HandoffUpdateStage(prior, switchTestTarget, anchor)
	if err != nil {
		t.Fatalf("building S from an empty journal refused: %s", reasonOf(err))
	}
	assertSwitchImage(t, got, HandoffJournal{Version: 2, Revision: 1, Generations: map[string]HandoffRecord{
		switchTestTarget: {State: "staged", StagingAnchor: anchor},
	}})
	if len(prior.Generations) != 0 {
		t.Error("staging added a row to the prior empty journal")
	}
}

func TestHandoffUpdateRevisionHeadroom(t *testing.T) {
	for _, row := range []struct {
		image  string
		before uint64
	}{
		{"S", math.MaxUint64 - 1},
		{"I", math.MaxUint64 - 2},
		{"C", math.MaxUint64 - 1},
		{"X", math.MaxUint64 - 1},
	} {
		t.Run(row.image, func(t *testing.T) {
			input := switchTestFixture(filepath.Join(t.TempDir(), "unmaterialized"), row.image)
			// An activating row cannot survive in a terminal revision.
			delete(input.prior.Generations, switchTestPending)
			input.prior.Revision = row.before
			got, err := input.build(row.image)
			if err != nil || got.Revision != row.before+1 {
				t.Fatalf("last legal transition got revision %d with reason %q", got.Revision, reasonOf(err))
			}
		})
	}
}

func TestHandoffUpdateRefusals(t *testing.T) {
	root := filepath.Join(t.TempDir(), "unmaterialized")
	type refusal struct {
		name   string
		change func(*switchTestInput)
		want   Reason
	}
	noTarget := refusal{"missing_target", func(x *switchTestInput) { delete(x.prior.Generations, x.target) }, ReasonHandoffTransition}
	sourceAbsent := refusal{"missing_source", func(x *switchTestInput) { x.source.Generation = switchTestPending }, ReasonHandoffTransition}
	sourceInactive := refusal{"inactive_source", func(x *switchTestInput) {
		x.source = HandoffPredecessor{Generation: switchTestSuperseded, Revision: 17}
	}, ReasonHandoffTransition}
	sourceRevision := refusal{"source_revision", func(x *switchTestInput) { x.source.Revision-- }, ReasonHandoffTransition}
	changeTarget := func(change func(*HandoffRecord)) func(*switchTestInput) {
		return func(x *switchTestInput) {
			row := x.prior.Generations[x.target]
			change(&row)
			x.prior.Generations[x.target] = row
		}
	}
	exactIntent := []refusal{
		noTarget, sourceAbsent, sourceInactive, sourceRevision,
		{"source_row_revision", func(x *switchTestInput) {
			row := x.prior.Generations[x.source.Generation]
			row.Revision++
			x.prior.Generations[x.source.Generation] = row
		}, ReasonHandoffTransition},
		{"source_row_inactive", func(x *switchTestInput) {
			source := x.prior.Generations[x.source.Generation]
			source.State = "superseded"
			x.prior.Generations[x.source.Generation] = source
			other := x.prior.Generations[switchTestSuperseded]
			other.State, other.Revision = "activated", source.Revision+1
			x.prior.Generations[switchTestSuperseded] = other
		}, ReasonHandoffTransition},
		{"target_staged", changeTarget(func(row *HandoffRecord) {
			row.State, row.Predecessor, row.UpdateBinding = "staged", nil, nil
		}), ReasonHandoffTransition},
		{"target_faulted", changeTarget(func(row *HandoffRecord) { row.State = "faulted" }), ReasonHandoffTransition},
		{"predecessor_missing", changeTarget(func(row *HandoffRecord) { row.Predecessor = nil }), ReasonHandoffTransition},
		{"predecessor_empty", changeTarget(func(row *HandoffRecord) { *row.Predecessor = HandoffPredecessor{} }), ReasonHandoffTransition},
		{"predecessor_name", changeTarget(func(row *HandoffRecord) {
			row.Predecessor.Generation = switchTestSuperseded
		}), ReasonHandoffTransition},
		{"predecessor_revision", changeTarget(func(row *HandoffRecord) { row.Predecessor.Revision-- }), ReasonHandoffTransition},
		{"binding_missing", changeTarget(func(row *HandoffRecord) { row.UpdateBinding = nil }), ReasonHandoffTransition},
		{"binding_different", changeTarget(func(row *HandoffRecord) {
			*row.UpdateBinding = bridgeTestDigest("b")
		}), ReasonHandoffTransition},
	}
	rows := []struct {
		image    string
		refusals []refusal
	}{
		{"S", []refusal{
			{"target_present", func(x *switchTestInput) { x.target = switchTestStaged }, ReasonHandoffTransition},
			{"target_name", func(x *switchTestInput) { x.target = "invalid" }, ReasonStateInvalid},
			{"target_anchor", func(x *switchTestInput) { x.anchor.Installed = "invalid" }, ReasonStateInvalid},
			{"revision_exhausted", func(x *switchTestInput) {
				delete(x.prior.Generations, switchTestPending)
				x.prior.Revision = math.MaxUint64
			}, ReasonStateInvalid},
		}},
		{"I", []refusal{
			noTarget, sourceAbsent, sourceInactive, sourceRevision,
			{"target_faulted", func(x *switchTestInput) { x.target = switchTestFaulted }, ReasonHandoffTransition},
			{"staged_predecessor", changeTarget(func(row *HandoffRecord) { row.Predecessor = new(HandoffPredecessor{}) }), ReasonHandoffTransition},
			{"staged_binding", changeTarget(func(row *HandoffRecord) { row.UpdateBinding = new(bridgeTestDigest("b")) }), ReasonHandoffTransition},
			{"competing_intent", func(x *switchTestInput) {
				x.prior.Generations[switchTestPending] = switchTestFixture(root, "S").prior.Generations[switchTestPending]
			}, ReasonHandoffTransition},
			{"binding_short", func(x *switchTestInput) { x.binding = x.binding[1:] }, ReasonStateInvalid},
			{"binding_uppercase", func(x *switchTestInput) { x.binding = strings.ToUpper(x.binding) }, ReasonStateInvalid},
			{"binding_non_hex", func(x *switchTestInput) { x.binding = "z" + x.binding[1:] }, ReasonStateInvalid},
			{"revision_headroom", func(x *switchTestInput) { x.prior.Revision = math.MaxUint64 - 1 }, ReasonStateInvalid},
			{"prior_version", func(x *switchTestInput) { x.prior.Version = 1 }, ReasonStateInvalid},
		}},
		{"C", append(append([]refusal{}, exactIntent...),
			refusal{"two_active_rows", func(x *switchTestInput) {
				row := x.prior.Generations[switchTestSuperseded]
				row.State = "activated"
				x.prior.Generations[switchTestSuperseded] = row
			}, ReasonStateInvalid},
			refusal{"receipt_version", func(x *switchTestInput) { x.receipt.Version = 2 }, ReasonPayloadIdentity},
			refusal{"receipt_digest", func(x *switchTestInput) { x.receipt.Identity.Digest = bridgeTestDigest("8") }, ReasonPayloadIdentity},
			refusal{"receipt_size", func(x *switchTestInput) { x.receipt.Identity.Size++ }, ReasonPayloadIdentity},
			refusal{"receipt_path", func(x *switchTestInput) { x.receipt.Host += ".other" }, ReasonPayloadIdentity},
			refusal{"receipt_args", func(x *switchTestInput) { x.receipt.Args = []string{"invalid"} }, ReasonPayloadIdentity},
			refusal{"member_generation", func(x *switchTestInput) {
				x.member.Generation, x.receipt.Generation = switchTestStaged, switchTestStaged
				x.receipt.Host = filepath.Join(x.root, "payload", x.member.Generation, x.member.Role, filepath.FromSlash(x.member.Path))
			}, ReasonPayloadIdentity},
			refusal{"member_document", func(x *switchTestInput) {
				x.member.Document = x.prior.Generations[switchTestSource].StagingAnchor.Document
			}, ReasonPayloadIdentity},
			refusal{"member_role", func(x *switchTestInput) {
				x.member.Role = "other"
				x.receipt.Host = filepath.Join(x.root, "payload", x.member.Generation, x.member.Role, filepath.FromSlash(x.member.Path))
			}, ReasonPayloadIdentity},
		)},
		{"X", exactIntent},
	}
	for _, group := range rows {
		t.Run(group.image, func(t *testing.T) {
			for _, row := range group.refusals {
				t.Run(row.name, func(t *testing.T) {
					input := switchTestFixture(root, group.image)
					wantUnchanged := switchTestFixture(root, group.image)
					row.change(&input)
					row.change(&wantUnchanged)

					got, err := input.build(group.image)
					if err != row.want {
						t.Errorf("refusal reason %q, want %q", reasonOf(err), row.want)
					}
					if got.Version != 0 || got.Revision != 0 || got.Generations != nil {
						t.Error("refusal returned a journal")
					}
					assertSwitchImage(t, input.prior, wantUnchanged.prior)
				})
			}
		})
	}
}
