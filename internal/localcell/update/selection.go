package update

// HandoffMeaning identifies the journal's role in this particular operation.
type HandoffMeaning uint8

// HandoffOld through HandoffFaulted are the operation-relative journal meanings.
const (
	HandoffOld HandoffMeaning = iota + 1
	HandoffPreStaged
	HandoffOwnStaged
	HandoffActivating
	HandoffCommitted
	HandoffFaulted
)

// HandoffRow holds the identifiers and state the decision model compares.
type HandoffRow struct{ Generation, Entry, State, Receipt, Binding string }

// HandoffProjection excludes anchors, own activation revisions and predecessors.
type HandoffProjection struct {
	Revision       uint64
	Source, Target HandoffRow
	Other          string
}

// HandoffSelection is the admitted projection of one journal observation.
// Its zero value carries no evidence. Receipt identifies the independently read
// commit receipt, and Revision identifies the journal the images came from.
type HandoffSelection struct {
	Current, Previous, Old HandoffProjection
	Meaning                HandoffMeaning
	Count, Revision        uint64
	Continuous             bool
	Receipt                string
}
