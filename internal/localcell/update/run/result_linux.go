package run

import (
	"context"
	"errors"
	"reflect"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// Finish gives the one answer of a run from two last readings. Call it once, after the last step, inside the
// callbacks of WithUpdateSession and WithCommandUpdate. It takes no lock, publishes nothing and has no second try.
// Hand in the context of the operation: with that of the work every reading after Ctrl-C would fail, and a proved
// update would be told as unfinished. If WithCommandUpdate returns an error after this answer, say lock_lost.
func Finish(operation context.Context, local port.Local, session trust.UpdateSession, ending Ending) Answer {
	var observed trust.UpdateObservation
	var settled trust.HandoffJournal
	observe := func() (err error) {
		if observed, err = session.Observe(); err != nil {
			err = errors.Join(errFinalObservation, err)
		}
		return err
	}
	journal := func(_ context.Context, seen port.Switch) (update.DiscardImage, error) {
		err := observe()
		if err == nil {
			_, settled, err = settleDiscardHandoff(session, observed)
		}
		if err != nil {
			return update.DiscardImageUnknown, err
		}
		generation, _ := trust.LoadGeneration(observed.Root, seen.Source) // A failed read has no signed host.
		source, err := trust.HandoffSignedHost(generation)
		read, _ := discardJournal(seen, settled, observed, source)
		return read.Image, err
	}
	// The private copy, the kept source and the permits are not read again. That the candidate has gone and which
	// database is selected rests on the terminal record: its writer proved both, and the direction compares all of it.
	settlement := func(ctx context.Context, seen port.Switch, closed update.NextOperation) (update.SettlementObservation, error) {
		direction, selected := update.ResultDirectionAbort, seen.Source
		if closed == update.NextClosedForward {
			direction, selected = update.ResultDirectionForward, seen.Target
		}
		if err := observe(); err != nil || closed != update.NextClosedForward && closed != update.NextClosedAbort {
			return update.SettlementObservation{}, err
		}
		exact, namesErr := session.LookIdleNames(observed.Journal)
		selection, err := session.ReadUpdateSelection(observed)
		if row := selection.Rows[selection.Generation.Name]; err == nil {
			_, err = local.ReadSource(ctx, port.Source{Generation: row.Generation, Receipt: row.Receipt, Commitment: row.Binding,
				PostgreSQL: selection.PostgreSQLVersion, Core: selection.CoreSchemaTarget})
		}
		return update.SettlementObservation{
			Direction:                            direction, // It stands for the closed log and the absent fence too.
			NoPendingUpdateFenceOrActivatingRow:  finalPresent[observed.Activating == ""],
			Selection:                            finalPresent[observed.Activated == selected && reflect.DeepEqual(observed.Journal, settled)],
			EntryAndApplicableBinding:            finalPresent[namesErr == nil && exact],
			DatabaseAndManifest:                  finalPresent[err == nil],
			RetainedReferenceAndTerminalEvidence: finalPresent[err == nil],
		}, nil
	}
	return finish(operation, finalReadings{
		final: local.ReadFinal, readSwitch: local.ReadSwitch, journal: journal, settled: settlement,
		activating: func(context.Context) (bool, error) { err := observe(); return observed.Activating != "", err },
		tags: func(_ context.Context, seen port.Switch) (string, string) {
			installed, _ := trust.LoadGeneration(observed.Root, seen.Source)
			target, _ := trust.LoadGeneration(observed.Root, seen.Target)
			return installed.Tag, target.Tag
		},
		hold: func(context.Context) error { return session.Revalidate(observed.Journal) },
	}, ending)
}
