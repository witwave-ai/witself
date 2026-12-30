package update

// ProjectionSide is the operation side selected by the journal.
type ProjectionSide uint8

// ProjectionSource and ProjectionTarget identify the two releases.
const (
	ProjectionSource ProjectionSide = iota + 1
	ProjectionTarget
)

// ProjectionRelease carries the generation, its own activation revision and
// exact entry text. A zero revision identifies a release that never activated.
type ProjectionRelease struct {
	Generation string
	Revision   uint64
	Entry      string
}

// ProjectionRow carries the release and its admitted immediate predecessor.
type ProjectionRow struct{ Release, Predecessor ProjectionRelease }

// ProjectionPair holds the detached source and target rows. A nonzero
// TargetDiscardRevision is the journal revision that faulted the target.
type ProjectionPair struct {
	Source, Target        ProjectionRow
	TargetDiscardRevision uint64
}

// ProjectionObservation describes what the reader established at one name.
type ProjectionObservation uint8

// ProjectionUnread through ProjectionUnowned are the possible observations.
const (
	ProjectionUnread ProjectionObservation = iota
	ProjectionMissing
	ProjectionPresent
	ProjectionUnowned
)

// ProjectionClass describes one name independently of the other name.
type ProjectionClass uint8

// ProjectionUnknown through ProjectionForeign are the independent decisions.
const (
	ProjectionUnknown ProjectionClass = iota
	ProjectionRight
	ProjectionExplained
	ProjectionAbsentApplicable
	ProjectionAbsentNotApplicable
	ProjectionForeign
)

// Rows returns the selected and other evidence rows for a known side.
func (p *ProjectionPair) Rows(side ProjectionSide) (selected, other *ProjectionRow) {
	switch side {
	case ProjectionSource:
		return &p.Source, &p.Target
	case ProjectionTarget:
		return &p.Target, &p.Source
	default:
		return nil, nil
	}
}

// ClassifyEntry classifies the exact observed relative link text.
func (p ProjectionPair) ClassifyEntry(side ProjectionSide, kind ProjectionObservation, text string) ProjectionClass {
	selected, other := p.Rows(side)
	switch {
	case selected == nil || selected.Release.Entry == "":
		return ProjectionUnknown
	case kind == ProjectionMissing:
		return ProjectionAbsentApplicable
	case kind == ProjectionUnowned:
		return ProjectionForeign
	case kind != ProjectionPresent:
		return ProjectionUnknown
	case text == selected.Release.Entry:
		return ProjectionRight
	case text != "" && (text == other.Release.Entry || (selected.Predecessor.Revision != 0 && text == selected.Predecessor.Entry)):
		return ProjectionExplained
	default:
		return ProjectionForeign
	}
}

// ClassifyBinding compares the observed generation and its own activation
// revision. A discarded target can explain a binding from a lost commit at
// the discard revision. Descriptor applicability matters only when absent.
func (p ProjectionPair) ClassifyBinding(side ProjectionSide, kind ProjectionObservation, generation string, revision uint64, descriptor ProjectionObservation) ProjectionClass {
	selected, other := p.Rows(side)
	switch {
	case selected == nil || selected.Release.Generation == "" || selected.Release.Revision == 0:
		return ProjectionUnknown
	case kind == ProjectionMissing && descriptor == ProjectionMissing:
		return ProjectionAbsentNotApplicable
	case kind == ProjectionMissing && descriptor == ProjectionPresent:
		return ProjectionAbsentApplicable
	case kind == ProjectionUnowned || kind == ProjectionMissing && descriptor == ProjectionUnowned:
		return ProjectionForeign
	case kind != ProjectionPresent:
		return ProjectionUnknown
	case selected.Release.matchesBinding(generation, revision):
		return ProjectionRight
	case other.Release.matchesBinding(generation, revision), selected.Predecessor.matchesBinding(generation, revision):
		return ProjectionExplained
	case side == ProjectionSource && other.Release.Revision == 0 && generation != "" &&
		generation == other.Release.Generation && revision != 0 && revision == p.TargetDiscardRevision:
		return ProjectionExplained
	default:
		return ProjectionForeign
	}
}

func (r ProjectionRelease) matchesBinding(generation string, revision uint64) bool {
	return generation != "" && revision != 0 && r.Generation == generation && r.Revision == revision
}
