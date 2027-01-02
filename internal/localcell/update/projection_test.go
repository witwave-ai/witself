package update

import "testing"

func projectionFixture() ProjectionPair {
	return ProjectionPair{
		Source: ProjectionRow{
			Release:     ProjectionRelease{Generation: "source", Revision: 9, Entry: "payload/source/bin/host"},
			Predecessor: ProjectionRelease{Generation: "source-old", Revision: 3, Entry: "payload/source-old/bin/host"},
		},
		Target: ProjectionRow{
			Release:     ProjectionRelease{Generation: "target", Revision: 12, Entry: "payload/target/bin/host"},
			Predecessor: ProjectionRelease{Generation: "target-old", Revision: 7, Entry: "payload/target-old/bin/host"},
		},
	}
}

func TestProjectionProduct(t *testing.T) {
	pair := projectionFixture()
	for _, side := range []struct {
		name            string
		side            ProjectionSide
		selected, other ProjectionRow
	}{
		{"source", ProjectionSource, pair.Source, pair.Target},
		{"target", ProjectionTarget, pair.Target, pair.Source},
	} {
		t.Run(side.name, func(t *testing.T) {
			selected, other := side.selected, side.other
			for _, entry := range []struct {
				name string
				kind ProjectionObservation
				text string
				want ProjectionClass
			}{
				{"entry-right", ProjectionPresent, selected.Release.Entry, ProjectionRight},
				{"entry-other", ProjectionPresent, other.Release.Entry, ProjectionExplained},
				{"entry-predecessor", ProjectionPresent, selected.Predecessor.Entry, ProjectionExplained},
				{"entry-other-predecessor", ProjectionPresent, other.Predecessor.Entry, ProjectionForeign},
				{"entry-foreign-text", ProjectionPresent, selected.Release.Entry + "-other", ProjectionForeign},
				{"entry-foreign-object", ProjectionUnowned, selected.Release.Entry, ProjectionForeign},
				{"entry-missing", ProjectionMissing, "", ProjectionAbsentApplicable},
				{"entry-unread", ProjectionUnread, selected.Release.Entry, ProjectionUnknown},
			} {
				t.Run(entry.name, func(t *testing.T) {
					for _, binding := range []struct {
						name       string
						kind       ProjectionObservation
						release    ProjectionRelease
						descriptor ProjectionObservation
						want       ProjectionClass
					}{
						{"binding-right", ProjectionPresent, selected.Release, ProjectionUnread, ProjectionRight},
						{"binding-other", ProjectionPresent, other.Release, ProjectionMissing, ProjectionExplained},
						{"binding-predecessor", ProjectionPresent, selected.Predecessor, ProjectionMissing, ProjectionExplained},
						{"binding-other-predecessor", ProjectionPresent, other.Predecessor, ProjectionPresent, ProjectionForeign},
						{"binding-selected-wrong-revision", ProjectionPresent, ProjectionRelease{Generation: selected.Release.Generation, Revision: selected.Release.Revision + 1}, ProjectionPresent, ProjectionForeign},
						{"binding-other-wrong-revision", ProjectionPresent, ProjectionRelease{Generation: other.Release.Generation, Revision: other.Release.Revision + 1}, ProjectionPresent, ProjectionForeign},
						{"binding-predecessor-wrong-revision", ProjectionPresent, ProjectionRelease{Generation: selected.Predecessor.Generation, Revision: selected.Predecessor.Revision + 1}, ProjectionPresent, ProjectionForeign},
						{"binding-foreign-object", ProjectionUnowned, selected.Release, ProjectionPresent, ProjectionForeign},
						{"binding-missing-applicable", ProjectionMissing, ProjectionRelease{}, ProjectionPresent, ProjectionAbsentApplicable},
						{"binding-missing-inapplicable", ProjectionMissing, ProjectionRelease{}, ProjectionMissing, ProjectionAbsentNotApplicable},
						{"binding-missing-unread-descriptor", ProjectionMissing, ProjectionRelease{}, ProjectionUnread, ProjectionUnknown},
						{"binding-missing-foreign-descriptor", ProjectionMissing, ProjectionRelease{}, ProjectionUnowned, ProjectionForeign},
						{"binding-unread", ProjectionUnread, selected.Release, ProjectionPresent, ProjectionUnknown},
					} {
						t.Run(binding.name, func(t *testing.T) {
							if got := pair.ClassifyEntry(side.side, entry.kind, entry.text); got != entry.want {
								t.Errorf("entry class = %d, want %d", got, entry.want)
							}
							if got := pair.ClassifyBinding(side.side, binding.kind, binding.release.Generation, binding.release.Revision, binding.descriptor); got != binding.want {
								t.Errorf("binding class = %d, want %d", got, binding.want)
							}
						})
					}
				})
			}
		})
	}
}

func TestProjectionUnactivatedHistory(t *testing.T) {
	pair := projectionFixture()
	pair.Target.Release.Revision = 0
	pair.Source.Predecessor.Revision = 0
	t.Run("other-entry", func(t *testing.T) {
		if got := pair.ClassifyEntry(ProjectionSource, ProjectionPresent, pair.Target.Release.Entry); got != ProjectionExplained {
			t.Fatalf("entry of unactivated other side = %d, want explained", got)
		}
	})
	t.Run("other-binding", func(t *testing.T) {
		if got := pair.ClassifyBinding(ProjectionSource, ProjectionPresent, pair.Target.Release.Generation, 0, ProjectionMissing); got != ProjectionForeign {
			t.Fatalf("binding of unactivated other side = %d, want foreign", got)
		}
	})
	t.Run("predecessor-entry", func(t *testing.T) {
		if got := pair.ClassifyEntry(ProjectionSource, ProjectionPresent, pair.Source.Predecessor.Entry); got != ProjectionForeign {
			t.Fatalf("entry without a recorded predecessor revision = %d, want foreign", got)
		}
	})
	t.Run("empty-entry", func(t *testing.T) {
		pair.Target = ProjectionRow{}
		if got := pair.ClassifyEntry(ProjectionSource, ProjectionPresent, ""); got != ProjectionForeign {
			t.Fatalf("observed empty text = %d, want foreign", got)
		}
	})
}

func TestProjectionLostCommitBinding(t *testing.T) {
	const discard = 12
	for _, row := range []struct {
		name                string
		side                ProjectionSide
		generation          string
		revision, discarded uint64
		change              func(*ProjectionPair)
		want                ProjectionClass
	}{
		{"exact-discard", ProjectionSource, "target", discard, discard, nil, ProjectionExplained},
		{"wrong-revision", ProjectionSource, "target", discard - 1, discard, nil, ProjectionForeign},
		{"no-discard", ProjectionSource, "target", 0, 0, nil, ProjectionForeign},
		{"wrong-generation", ProjectionSource, "unrelated", discard, discard, nil, ProjectionForeign},
		{"empty-generation", ProjectionSource, "", discard, discard, func(p *ProjectionPair) { p.Target.Release.Generation = "" }, ProjectionForeign},
		{"target-already-activated", ProjectionSource, "target", discard, discard, func(p *ProjectionPair) { p.Target.Release.Revision = discard - 1 }, ProjectionForeign},
		{"wrong-side", ProjectionTarget, "source", discard, discard, func(p *ProjectionPair) {
			p.Source.Release.Revision, p.Target.Release.Revision = 0, discard-1
		}, ProjectionForeign},
	} {
		t.Run(row.name, func(t *testing.T) {
			pair := projectionFixture()
			pair.Target.Release.Revision, pair.TargetDiscardRevision = 0, row.discarded
			if row.change != nil {
				row.change(&pair)
			}
			if got := pair.ClassifyBinding(row.side, ProjectionPresent, row.generation, row.revision, ProjectionMissing); got != row.want {
				t.Fatalf("lost-commit binding class = %d, want %d", got, row.want)
			}
		})
	}
}

func TestProjectionUnknownSelection(t *testing.T) {
	pair := projectionFixture()
	if got := pair.ClassifyEntry(0, ProjectionMissing, ""); got != ProjectionUnknown {
		t.Errorf("missing entry with unknown selection = %d, want unknown", got)
	}
	if got := pair.ClassifyBinding(0, ProjectionMissing, "", 0, ProjectionMissing); got != ProjectionUnknown {
		t.Errorf("missing binding with unknown selection = %d, want unknown", got)
	}
}
