package update

import (
	"math"
	"testing"
)

func budgetValue(value uint64) *uint64 { return &value }

func budgetFixture() (BudgetObservation, BudgetLimits) {
	const block = uint64(4096)
	targetPresent := false
	return BudgetObservation{
		Counter: budgetValue(7), JournalRevision: budgetValue(17), JournalRows: budgetValue(24),
		JournalImages: [4]*uint64{budgetValue(92), budgetValue(92), budgetValue(92), budgetValue(92)},
		TrustBytes:    budgetValue(67), GenerationFolders: budgetValue(3),
		GenerationBytes: budgetValue(49), TargetBytes: budgetValue(11), TargetExists: &targetPresent,
		RecordBytes: []*uint64{budgetValue(23), budgetValue(39)}, BindingRevision: budgetValue(13),
		BindingMoves: budgetValue(2), FreeBlocks: budgetValue(CheckpointReserve/block + 8 + 2 + 32 + 2),
		BlockSize: budgetValue(block), OtherBlocks: budgetValue(8), FreeInodes: budgetValue(15 + 35),
		NeededInodes: budgetValue(15), SourceBytes: budgetValue(block), MeasuredPeakBytes: budgetValue(0),
		SettlementBytes: budgetValue(32 * block),
	}, BudgetLimits{
		Counter: 8, JournalRevision: 20, JournalRows: 24, JournalImageBytes: 92, TrustBytes: 67,
		GenerationFolders: 4, GenerationBytes: 60, RecordBytes: []uint64{23, 39}, BindingRevision: 15,
	}
}

func requireBudget(t *testing.T, observation BudgetObservation, limits BudgetLimits, want BudgetReason) {
	t.Helper()
	if got := CheckBudget(observation, limits); got != want {
		t.Fatalf("budget = %q, want %q", got, want)
	}
}

func TestBudgetLimits(t *testing.T) {
	for _, test := range []struct {
		reason BudgetReason
		used   func(*BudgetObservation) *uint64
		at     func(*BudgetObservation)
		atWant BudgetReason
	}{
		{reason: BudgetCounter, used: func(o *BudgetObservation) *uint64 { return o.Counter }},
		{reason: BudgetJournalRevisions, used: func(o *BudgetObservation) *uint64 { return o.JournalRevision }},
		{reason: BudgetJournalRows, used: func(o *BudgetObservation) *uint64 { return o.JournalRows }},
		{reason: BudgetStageImage, used: func(o *BudgetObservation) *uint64 { return o.JournalImages[0] }},
		{reason: BudgetIntentImage, used: func(o *BudgetObservation) *uint64 { return o.JournalImages[1] }},
		{reason: BudgetCommitImage, used: func(o *BudgetObservation) *uint64 { return o.JournalImages[2] }},
		{reason: BudgetFaultImage, used: func(o *BudgetObservation) *uint64 { return o.JournalImages[3] }},
		{reason: BudgetTrust, used: func(o *BudgetObservation) *uint64 { return o.TrustBytes }},
		{reason: BudgetGenerationFolders, used: func(o *BudgetObservation) *uint64 { return o.GenerationFolders }},
		{reason: BudgetGenerationBytes, used: func(o *BudgetObservation) *uint64 { return o.TargetBytes }},
		{reason: BudgetRecords, used: func(o *BudgetObservation) *uint64 { return o.RecordBytes[1] }},
		{reason: BudgetBinding, used: func(o *BudgetObservation) *uint64 { return o.BindingMoves }},
		{
			reason: BudgetBlocks, used: func(o *BudgetObservation) *uint64 { return o.OtherBlocks },
			at: func(o *BudgetObservation) { *o.OtherBlocks = *o.FreeBlocks },
			// Existing work fits, but leaves no room for the private copy.
			atWant: BudgetPrivateCopy,
		},
		{reason: BudgetInodes, used: func(o *BudgetObservation) *uint64 { return o.NeededInodes }},
		{
			reason: BudgetPrivateCopy, used: func(o *BudgetObservation) *uint64 { return o.SourceBytes },
			at: func(o *BudgetObservation) {
				*o.FreeBlocks -= 32 + 2
			},
			// The working file fits exactly, leaving no room for settlement.
			atWant: BudgetSettlement,
		},
		{reason: BudgetSettlement, used: func(o *BudgetObservation) *uint64 { return o.SettlementBytes }},
	} {
		t.Run(string(test.reason), func(t *testing.T) {
			o, lim := budgetFixture()
			if test.at != nil {
				test.at(&o)
			}
			want := test.atWant
			if want == "" {
				want = BudgetFits
			}
			t.Run("at_limit", func(t *testing.T) { requireBudget(t, o, lim, want) })
			*test.used(&o)++
			t.Run("past_limit", func(t *testing.T) { requireBudget(t, o, lim, test.reason) })
		})
	}
}

func TestBudgetUnknown(t *testing.T) {
	for _, test := range []struct {
		name   string
		remove func(*BudgetObservation)
	}{
		{"counter", func(o *BudgetObservation) { o.Counter = nil }},
		{"journal_revision", func(o *BudgetObservation) { o.JournalRevision = nil }},
		{"journal_rows", func(o *BudgetObservation) { o.JournalRows = nil }},
		{"stage_image", func(o *BudgetObservation) { o.JournalImages[0] = nil }},
		{"intent_image", func(o *BudgetObservation) { o.JournalImages[1] = nil }},
		{"commit_image", func(o *BudgetObservation) { o.JournalImages[2] = nil }},
		{"fault_image", func(o *BudgetObservation) { o.JournalImages[3] = nil }},
		{"trust", func(o *BudgetObservation) { o.TrustBytes = nil }},
		{"generation_folders", func(o *BudgetObservation) { o.GenerationFolders = nil }},
		{"generation_bytes", func(o *BudgetObservation) { o.GenerationBytes = nil }},
		{"target_bytes", func(o *BudgetObservation) { o.TargetBytes = nil }},
		{"target_exists", func(o *BudgetObservation) { o.TargetExists = nil }},
		{"record_list", func(o *BudgetObservation) { o.RecordBytes = nil }},
		{"record_bytes", func(o *BudgetObservation) { o.RecordBytes[0] = nil }},
		{"binding_revision", func(o *BudgetObservation) { o.BindingRevision = nil }},
		{"binding_moves", func(o *BudgetObservation) { o.BindingMoves = nil }},
		{"free_blocks", func(o *BudgetObservation) { o.FreeBlocks = nil }},
		{"block_size", func(o *BudgetObservation) { o.BlockSize = nil }},
		{"zero_block_size", func(o *BudgetObservation) { *o.BlockSize = 0 }},
		{"other_blocks", func(o *BudgetObservation) { o.OtherBlocks = nil }},
		{"free_inodes", func(o *BudgetObservation) { o.FreeInodes = nil }},
		{"needed_inodes", func(o *BudgetObservation) { o.NeededInodes = nil }},
		{"source_bytes", func(o *BudgetObservation) { o.SourceBytes = nil }},
		{"measured_peak", func(o *BudgetObservation) { o.MeasuredPeakBytes = nil }},
		{"settlement_bytes", func(o *BudgetObservation) { o.SettlementBytes = nil }},
	} {
		t.Run(test.name, func(t *testing.T) {
			o, lim := budgetFixture()
			test.remove(&o)
			requireBudget(t, o, lim, BudgetUnknown)
		})
	}
	t.Run("missing_record_limit", func(t *testing.T) {
		o, lim := budgetFixture()
		lim.RecordBytes = lim.RecordBytes[:1]
		requireBudget(t, o, lim, BudgetUnknown)
	})
}

func TestBudgetOverflow(t *testing.T) {
	for _, test := range []struct {
		reason BudgetReason
		over   func(*BudgetObservation, *BudgetLimits)
	}{
		{BudgetCounter, func(o *BudgetObservation, lim *BudgetLimits) {
			*o.Counter, lim.Counter = math.MaxUint64, math.MaxUint64
		}},
		{BudgetJournalRevisions, func(o *BudgetObservation, lim *BudgetLimits) {
			*o.JournalRevision, lim.JournalRevision = math.MaxUint64-2, math.MaxUint64
		}},
		{BudgetGenerationFolders, func(o *BudgetObservation, lim *BudgetLimits) {
			*o.GenerationFolders, lim.GenerationFolders = math.MaxUint64, math.MaxUint64
		}},
		{BudgetGenerationBytes, func(o *BudgetObservation, lim *BudgetLimits) {
			*o.GenerationBytes, lim.GenerationBytes = math.MaxUint64, math.MaxUint64
		}},
		{BudgetBinding, func(o *BudgetObservation, lim *BudgetLimits) {
			*o.BindingRevision, lim.BindingRevision = math.MaxUint64-1, math.MaxUint64
		}},
		{BudgetInodes, func(o *BudgetObservation, _ *BudgetLimits) {
			*o.FreeInodes, *o.NeededInodes = math.MaxUint64, math.MaxUint64
		}},
		{BudgetPrivateCopy, func(o *BudgetObservation, _ *BudgetLimits) { *o.SourceBytes = math.MaxUint64 }},
		{BudgetSettlement, func(o *BudgetObservation, _ *BudgetLimits) {
			*o.FreeBlocks, *o.BlockSize, *o.SettlementBytes = math.MaxUint64, 1, math.MaxUint64
		}},
	} {
		t.Run(string(test.reason), func(t *testing.T) {
			o, lim := budgetFixture()
			test.over(&o, &lim)
			requireBudget(t, o, lim, test.reason)
		})
	}
}

func TestBudgetAccounting(t *testing.T) {
	t.Run("positive_counter", func(t *testing.T) {
		o, lim := budgetFixture()
		*o.Counter = 0
		requireBudget(t, o, lim, BudgetCounter)
	})
	t.Run("native_counter", func(t *testing.T) {
		o, lim := budgetFixture()
		lim.Counter = math.MaxUint64
		*o.Counter = math.MaxInt - 1
		requireBudget(t, o, lim, BudgetFits)
		*o.Counter++
		requireBudget(t, o, lim, BudgetCounter)
	})
	t.Run("existing_target_once", func(t *testing.T) {
		o, lim := budgetFixture()
		*o.TargetExists, *o.GenerationFolders, *o.GenerationBytes = true, 4, 60
		requireBudget(t, o, lim, BudgetFits)
	})
	t.Run("three_revisions_even_when_staged", func(t *testing.T) {
		o, lim := budgetFixture()
		*o.TargetExists, *o.JournalRevision = true, lim.JournalRevision-2
		requireBudget(t, o, lim, BudgetJournalRevisions)
	})
	t.Run("higher_measured_peak", func(t *testing.T) {
		o, lim := budgetFixture()
		*o.MeasuredPeakBytes = (*o.FreeBlocks-*o.OtherBlocks)*(*o.BlockSize) + 1
		requireBudget(t, o, lim, BudgetPrivateCopy)
	})
	t.Run("lower_measured_peak", func(t *testing.T) {
		o, lim := budgetFixture()
		*o.MeasuredPeakBytes = 1
		*o.FreeBlocks = *o.OtherBlocks + 1
		requireBudget(t, o, lim, BudgetPrivateCopy)
	})
	t.Run("round_each_allocation", func(t *testing.T) {
		o, lim := budgetFixture()
		*o.MeasuredPeakBytes = CheckpointReserve + 2*(*o.SourceBytes) + 1
		*o.SettlementBytes = 1
		*o.FreeBlocks--
		requireBudget(t, o, lim, BudgetSettlement)
	})
	t.Run("maximum_rounded_allocation", func(t *testing.T) {
		o, lim := budgetFixture()
		const workingBlocks = math.MaxInt64 / 4096
		*o.MeasuredPeakBytes = workingBlocks * 4096
		*o.FreeBlocks = *o.OtherBlocks + workingBlocks + 32 + 2
		requireBudget(t, o, lim, BudgetFits)
		*o.MeasuredPeakBytes++
		requireBudget(t, o, lim, BudgetPrivateCopy)
	})
	t.Run("one_block_short", func(t *testing.T) {
		o, lim := budgetFixture()
		requireBudget(t, o, lim, BudgetFits)
		*o.FreeBlocks--
		requireBudget(t, o, lim, BudgetSettlement)
	})
	t.Run("one_name_short", func(t *testing.T) {
		o, lim := budgetFixture()
		*o.NeededInodes, *o.FreeInodes = 0, 35
		requireBudget(t, o, lim, BudgetFits)
		*o.FreeInodes--
		requireBudget(t, o, lim, BudgetInodes)
	})
	t.Run("zero_settlement", func(t *testing.T) {
		o, lim := budgetFixture()
		*o.SettlementBytes = 0
		requireBudget(t, o, lim, BudgetSettlement)
	})
	t.Run("known_empty_records", func(t *testing.T) {
		o, lim := budgetFixture()
		o.RecordBytes, lim.RecordBytes = []*uint64{}, nil
		requireBudget(t, o, lim, BudgetFits)
		o.RecordBytes = nil
		requireBudget(t, o, lim, BudgetUnknown)
	})
}

func TestReserveAllocation(t *testing.T) {
	const block = 4096
	for _, row := range []struct {
		name                              string
		working, settlement, blockSize    uint64
		piece, wantWorking, total, blocks uint64
		reason                            BudgetReason
	}{
		{"zero_block", 1, 1, 0, 0, 0, 0, 0, BudgetUnknown},
		{"zero_working", 0, 1, block, 0, 0, 0, 0, BudgetPrivateCopy},
		{"zero_settlement", 1, 0, block, 0, block, 0, 0, BudgetSettlement},
		{"one_block_per_piece", block, 1, block, block, block, 32 * block, 35, BudgetFits},
		{"round_working", block + 1, 32 * block, block, block, 2 * block, 32 * block, 36, BudgetFits},
		{"round_each_piece", block, 32*block + 1, block, 2 * block, block, 64 * block, 67, BudgetFits},
		{"working_offset", math.MaxInt64, 1, block, 0, 0, 0, 0, BudgetPrivateCopy},
		{"settlement_overflow", 1, math.MaxUint64, 1, 0, 1, 0, 0, BudgetSettlement},
		{"block_total_overflow", 31, math.MaxUint64 - 31, 1, 0, 31, 0, 0, BudgetSettlement},
		{"aggregate_exceeds_one_file", 1, math.MaxInt64 + 1, 1, 1 << 58, 1, 1 << 63, 1<<63 + 3, BudgetFits},
	} {
		t.Run(row.name, func(t *testing.T) {
			var names uint64
			if row.reason == BudgetFits {
				names = 35
			}
			want := ReserveLayout{WorkingBytes: row.wantWorking, PieceBytes: row.piece, SettlementBytes: row.total, Blocks: row.blocks, Names: names}
			if got, reason := ReserveAllocation(row.working, row.settlement, row.blockSize); got != want || reason != row.reason {
				t.Fatalf("reserve layout = (%+v, %q), want (%+v, %q)", got, reason, want, row.reason)
			}
		})
	}
}

func TestBudgetFirstRefusal(t *testing.T) {
	t.Run("exceeded_before_unknown", func(t *testing.T) {
		o, lim := budgetFixture()
		*o.Counter++
		o.JournalRevision = nil
		requireBudget(t, o, lim, BudgetCounter)
	})
	t.Run("unknown_before_exceeded", func(t *testing.T) {
		o, lim := budgetFixture()
		o.JournalImages[1] = nil
		*o.JournalImages[2]++
		requireBudget(t, o, lim, BudgetUnknown)
	})
	t.Run("image_order", func(t *testing.T) {
		o, lim := budgetFixture()
		*o.JournalImages[0]++
		*o.JournalImages[3]++
		requireBudget(t, o, lim, BudgetStageImage)
	})
	t.Run("inodes_before_copy", func(t *testing.T) {
		o, lim := budgetFixture()
		*o.NeededInodes++
		*o.SourceBytes = math.MaxUint64
		requireBudget(t, o, lim, BudgetInodes)
	})
}

func TestCheckpointSpace(t *testing.T) {
	const maxSource = (math.MaxUint64 - (1 << 30)) / 2
	for _, test := range []struct {
		name  string
		size  uint64
		bytes uint64
		fits  bool
	}{
		{"base", 0, 1 << 30, true},
		{"twice_source", 89, 1<<30 + 178, true},
		{"largest", maxSource, math.MaxUint64 - 1, true},
		{"overflow", maxSource + 1, 0, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got, ok := CheckpointSpace(test.size); got != test.bytes || ok != test.fits {
				t.Fatalf("checkpoint space = (%d, %v), want (%d, %v)", got, ok, test.bytes, test.fits)
			}
		})
	}
}
