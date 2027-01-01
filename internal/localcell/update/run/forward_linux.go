package run

import (
	"context"
	"errors"
	"slices"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/bridge"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// ProgramLines are the version lines of the target's three programs.
type ProgramLines struct{ PostgreSQL, Server, Worker string }

// FinishCommitted runs inside the callbacks of WithUpdateSession and
// WithCommandUpdate. Open the session with operation so its checks still work
// when the command's work ends after the commit. The caller owns the holds.
func FinishCommitted(operation context.Context, local port.Local, session trust.UpdateSession, lines ProgramLines) (ForwardResult, error) {
	var observed trust.UpdateObservation
	var settled trust.UpdateHandoffSettlement
	var journal trust.HandoffJournal
	var seen port.Switch
	var source trust.HandoffHostMember
	var targetErr error
	errSettlement := errors.New("update forward handoff is unsettled")
	readTarget := func(ctx context.Context) error {
		selected, err := session.ReadUpdateSelection(observed)
		if err != nil {
			return err
		}
		control := forwardTargetDigest(selected.Generation)
		if selected.Generation.Name != seen.Target || control == "" {
			return errors.New("update forward target is unproved")
		}
		return local.UseTarget(ctx, port.Target{Control: control, PostgreSQL: lines.PostgreSQL, Server: lines.Server, Worker: lines.Worker})
	}
	observe := func(ctx context.Context) (facts update.NextFacts, err error) {
		if observed, err = session.Observe(); err != nil {
			return facts, err
		}
		if settled, journal, err = settleDiscardHandoff(session, observed); err != nil {
			return facts, err
		}
		if source.Generation == "" {
			seen, source, err = readDiscardSwitch(ctx, local, port.Subject{}, observed)
		} else {
			seen, err = local.ReadSwitch(ctx, port.Subject{})
		}
		if err != nil {
			return facts, err
		}
		plan, evidence, err := switchHandoff(seen, journal, observed, source)
		if err != nil {
			return facts, err
		}
		selection, reason := bridge.Selection(plan, observed, evidence, settled)
		facts.Selection = selection
		if selection != update.NextOtherSelection {
			if reason != "" {
				return facts, errSettlement
			}
			if facts.Entry, facts.Binding, err = session.ObserveNames(observed, seen.Source, seen.Target, seen.Member); err != nil {
				return facts, err
			}
		}
		if selection == update.NextCommit && readTarget != nil {
			targetErr = readTarget(ctx)
			readTarget = nil
		}
		if err := session.Revalidate(journal); err != nil {
			return facts, err
		}
		facts.Admission, facts.Asker = update.NextExact, update.NextCommand
		return facts, nil
	}
	judge := func(given port.Switch) (update.HandoffSelection, error) {
		journal, ok := observed.SettledHandoff(settled)
		if !ok {
			return update.HandoffSelection{}, errSettlement
		}
		compared, predecessor := discardHandoff(given, journal, observed, source)
		if predecessor.Generation == "" {
			return update.HandoffSelection{}, errSettlement
		}
		return compared.Projection(), nil
	}
	result, err := forward(operation, forwardCalls{
		Normalize: local.Normalize, Forward: local.Forward, Judge: judge,
		settleCalls: settleCalls{
			Settle: local.Settle, Observe: observe,
			Entry: func(_ context.Context, side update.ProjectionSide) error {
				return session.ProjectEntry(journal, seen.Source, seen.Target, side, seen.Member)
			},
			Binding: func(_ context.Context, side update.ProjectionSide) error {
				return session.ProjectBinding(journal, seen.Source, seen.Target, side, seen.Member)
			},
		},
	})
	result.Target = targetErr
	return result, err
}

// The inventory path is the PostgreSQL program layout in hostentry/mapping.go.
const forwardControlPath = "postgresql/bin/pg_controldata"

func forwardTargetDigest(generation trust.Generation) string {
	postgres := func(c trust.GenerationComponent) bool { return c.Component.Role == "postgresql" }
	components := generation.Components
	i := slices.IndexFunc(components, postgres)
	if i >= 0 && !slices.ContainsFunc(components[i+1:], postgres) {
		for _, entry := range components[i].Component.Inventory {
			if entry.Path == forwardControlPath {
				return entry.SHA256
			}
		}
	}
	return ""
}
