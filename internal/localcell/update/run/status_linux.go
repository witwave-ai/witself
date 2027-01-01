package run

import (
	"context"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// Status is one passive answer about the last update. It proves nothing.
type Status struct {
	Reading update.StatusReading
	Token   update.ResultToken
	Reason  update.ResultReason
}

// statusCell is (*localcell.Cell).ReadUpdateStatus, a value because that package's tests import this one.
type statusCell = func(context.Context, func(context.Context, port.Switch) (update.HandoffSelection, bool), func(context.Context) (uint64, bool)) (update.StatusReading, error)

// ReadStatus joins the cell's reading with the trust records and chooses the
// words. Its only error is an ended context.
func ReadStatus(ctx context.Context, installation string, busy bool, cell statusCell, observe func(context.Context) (trust.UpdateObservation, error)) (Status, error) {
	return readStatus(ctx, installation, busy, cell, observe, statusSource, trust.UpdateObservation.ObserveNames)
}

func statusSource(root, source string) (trust.HandoffHostMember, error) {
	generation, err := trust.LoadGeneration(root, source)
	if err != nil {
		return trust.HandoffHostMember{}, err
	}
	return trust.HandoffSignedHost(generation)
}

func readStatus(ctx context.Context, installation string, busy bool, cell statusCell, observe func(context.Context) (trust.UpdateObservation, error),
	source func(root, source string) (trust.HandoffHostMember, error),
	names func(observed trust.UpdateObservation, source, target string, member update.HostMember) (update.NextVersion, update.NextVersion, error)) (Status, error) {
	var kept trust.UpdateObservation // Of the last question: the cell can look twice.
	seen, err := cell(ctx, func(ctx context.Context, at port.Switch) (update.HandoffSelection, bool) {
		var err error
		if kept, err = observe(ctx); err == nil {
			if member, err := source(kept.Root, at.Source); err == nil {
				compared, _ := discardHandoff(at, kept.Journal, kept, member)
				return compared.Projection(), true // A refused comparison is the zero selection.
			}
		}
		return update.HandoffSelection{}, false
	}, func(ctx context.Context) (uint64, bool) {
		observed, err := observe(ctx)
		return observed.Journal.Revision, err == nil
	})
	if err != nil || seen.Installation != "" && seen.Installation != installation {
		return Status{}, err
	}
	var entry, binding update.NextVersion
	if seen.Closed { // An unread name is empty, and the other one still counts.
		entry, binding, _ = names(kept, seen.Source, seen.Target, seen.Member)
	}
	token, reason := update.JudgeUpdateStatus(seen, entry, binding, busy)
	if err := ctx.Err(); err != nil {
		return Status{}, err
	}
	return Status{seen, token, reason}, nil
}
