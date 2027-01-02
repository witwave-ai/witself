package update

import "math"

// BudgetObservation holds measured values. Nil means unknown. Zero measured
// peak means no additional peak applies. Generation totals include any
// existing target. TargetBytes is required for a new target. OtherBlocks
// excludes the copy and reserve. NeededInodes excludes the reserve's inodes.
type BudgetObservation struct {
	Counter, JournalRevision, JournalRows, TrustBytes            *uint64
	JournalImages                                                [4]*uint64 // S, I, C, X in order
	GenerationFolders, GenerationBytes, TargetBytes              *uint64
	TargetExists                                                 *bool
	RecordBytes                                                  []*uint64
	BindingRevision, BindingMoves                                *uint64
	FreeBlocks, BlockSize, OtherBlocks, FreeInodes, NeededInodes *uint64
	SourceBytes, MeasuredPeakBytes, SettlementBytes              *uint64
}

// BudgetLimits holds inclusive limits. RecordBytes is in observation order.
type BudgetLimits struct {
	Counter, JournalRevision, JournalRows, JournalImageBytes        uint64
	TrustBytes, GenerationFolders, GenerationBytes, BindingRevision uint64
	RecordBytes                                                     []uint64
}

// BudgetReason is a value-free outcome from CheckBudget.
type BudgetReason string

// BudgetFits and the refusal constants are the complete set of outcomes.
const (
	BudgetFits              BudgetReason = "fits"
	BudgetUnknown           BudgetReason = "unknown"
	BudgetCounter           BudgetReason = "counter"
	BudgetJournalRevisions  BudgetReason = "journal_revisions"
	BudgetJournalRows       BudgetReason = "journal_rows"
	BudgetStageImage        BudgetReason = "stage_image"
	BudgetIntentImage       BudgetReason = "intent_image"
	BudgetCommitImage       BudgetReason = "commit_image"
	BudgetFaultImage        BudgetReason = "fault_image"
	BudgetTrust             BudgetReason = "trust"
	BudgetGenerationFolders BudgetReason = "generation_folders"
	BudgetGenerationBytes   BudgetReason = "generation_bytes"
	BudgetRecords           BudgetReason = "records"
	BudgetBinding           BudgetReason = "binding"
	BudgetBlocks            BudgetReason = "blocks"
	BudgetInodes            BudgetReason = "inodes"
	BudgetPrivateCopy       BudgetReason = "private_copy"
	BudgetSettlement        BudgetReason = "settlement"

	// CheckpointReserve is the free space required beyond twice the source size.
	CheckpointReserve = 1 << 30

	// ReservePieces is the number of independently releasable files.
	ReservePieces = 32

	// FundedRecoveryStarts is the number of post-commit starts the reserve funds.
	FundedRecoveryStarts = 2
	reserveMetadata      = 2 // record and directory, one block and inode each
	reserveNames         = ReservePieces + 1 + reserveMetadata
)

// ReserveLayout holds block-aligned extents and the reserve's total volume use.
type ReserveLayout struct {
	WorkingBytes, PieceBytes, SettlementBytes, Blocks, Names uint64
}

// ReserveAllocation rounds each extent separately. On a settlement refusal,
// WorkingBytes still reports the valid working extent for budget ordering.
func ReserveAllocation(working, settlement, blockSize uint64) (ReserveLayout, BudgetReason) {
	if blockSize == 0 {
		return ReserveLayout{}, BudgetUnknown
	}
	workingBlocks := budgetBlocks(working, blockSize)
	if workingBlocks == 0 || workingBlocks > math.MaxInt64/blockSize {
		return ReserveLayout{}, BudgetPrivateCopy
	}
	layout := ReserveLayout{WorkingBytes: workingBlocks * blockSize}
	pieceBlocks := budgetBlocks(budgetBlocks(settlement, ReservePieces), blockSize)
	// The total's bound also keeps each of the equal files within MaxInt64.
	if pieceBlocks == 0 || pieceBlocks > math.MaxUint64/ReservePieces/blockSize {
		return layout, BudgetSettlement
	}
	settlementBlocks := pieceBlocks * ReservePieces
	if !budgetSumFits(workingBlocks+reserveMetadata, settlementBlocks, math.MaxUint64) {
		return layout, BudgetSettlement
	}
	layout.PieceBytes = pieceBlocks * blockSize
	layout.SettlementBytes = settlementBlocks * blockSize
	layout.Blocks = workingBlocks + settlementBlocks + reserveMetadata
	layout.Names = reserveNames
	return layout, BudgetFits
}

// CheckBudget returns the first refusal in budget order, or BudgetFits.
func CheckBudget(o BudgetObservation, lim BudgetLimits) BudgetReason {
	if o.Counter != nil && *o.Counter == 0 {
		return BudgetCounter
	}
	zero, one, three := uint64(0), uint64(1), uint64(3)
	var newFolders, newBytes *uint64
	if o.TargetExists != nil {
		newFolders, newBytes = &one, o.TargetBytes
		if *o.TargetExists {
			newFolders, newBytes = &zero, &zero
		}
	}
	for _, check := range [...]struct {
		size, add *uint64
		limit     uint64
		reason    BudgetReason
	}{
		{o.Counter, &one, min(lim.Counter, math.MaxInt), BudgetCounter},
		{o.JournalRevision, &three, lim.JournalRevision, BudgetJournalRevisions},
		{o.JournalRows, &zero, lim.JournalRows, BudgetJournalRows},
		{o.JournalImages[0], &zero, lim.JournalImageBytes, BudgetStageImage},
		{o.JournalImages[1], &zero, lim.JournalImageBytes, BudgetIntentImage},
		{o.JournalImages[2], &zero, lim.JournalImageBytes, BudgetCommitImage},
		{o.JournalImages[3], &zero, lim.JournalImageBytes, BudgetFaultImage},
		{o.TrustBytes, &zero, lim.TrustBytes, BudgetTrust},
		{o.GenerationFolders, newFolders, lim.GenerationFolders, BudgetGenerationFolders},
		{o.GenerationBytes, newBytes, lim.GenerationBytes, BudgetGenerationBytes},
	} {
		if check.size == nil || check.add == nil {
			return BudgetUnknown
		}
		if !budgetSumFits(*check.size, *check.add, check.limit) {
			return check.reason
		}
	}
	if o.RecordBytes == nil || len(o.RecordBytes) != len(lim.RecordBytes) {
		return BudgetUnknown
	}
	for i, size := range o.RecordBytes {
		if size == nil {
			return BudgetUnknown
		}
		if *size > lim.RecordBytes[i] {
			return BudgetRecords
		}
	}
	switch {
	case o.BindingRevision == nil || o.BindingMoves == nil:
		return BudgetUnknown
	case !budgetSumFits(*o.BindingRevision, *o.BindingMoves, lim.BindingRevision):
		return BudgetBinding
	case o.FreeBlocks == nil || o.BlockSize == nil || *o.BlockSize == 0 || o.OtherBlocks == nil:
		return BudgetUnknown
	case *o.OtherBlocks > *o.FreeBlocks:
		return BudgetBlocks
	case o.FreeInodes == nil || o.NeededInodes == nil:
		return BudgetUnknown
	case !budgetSumFits(*o.NeededInodes, reserveNames, *o.FreeInodes):
		return BudgetInodes
	case o.SourceBytes == nil || o.MeasuredPeakBytes == nil:
		return BudgetUnknown
	}
	copyBytes, ok := CheckpointSpace(*o.SourceBytes)
	if !ok {
		return BudgetPrivateCopy
	}
	settlement := uint64(0)
	if o.SettlementBytes != nil {
		settlement = *o.SettlementBytes
	}
	layout, reason := ReserveAllocation(max(copyBytes, *o.MeasuredPeakBytes), settlement, *o.BlockSize)
	freeBlocks := *o.FreeBlocks - *o.OtherBlocks
	switch {
	case reason == BudgetPrivateCopy || layout.WorkingBytes / *o.BlockSize > freeBlocks:
		return BudgetPrivateCopy
	case o.SettlementBytes == nil:
		return BudgetUnknown
	case reason != BudgetFits || layout.Blocks > freeBlocks:
		return BudgetSettlement
	}
	return BudgetFits
}

func budgetSumFits(value, add, limit uint64) bool {
	return value <= limit && add <= limit-value
}

func budgetBlocks(bytes, blockSize uint64) uint64 {
	return bytes/blockSize + min(bytes%blockSize, 1)
}

// CheckpointSpace returns the minimum working bytes for a full copy.
func CheckpointSpace(source uint64) (uint64, bool) {
	if source > (math.MaxUint64-CheckpointReserve)/2 {
		return 0, false
	}
	return 2*source + CheckpointReserve, true
}
