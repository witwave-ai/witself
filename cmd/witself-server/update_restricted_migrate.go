package main

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/store"
)

func runRestrictedMigration(ctx context.Context, config *pgx.ConnConfig, order update.MigrationOrder, deliver func(update.MigrationAnswer) error) error {
	return store.RunCandidateMigration(ctx, config, store.CandidateMigration{
		Before: store.MigrationVersions(order.From), After: store.MigrationVersions(order.To),
		Digest: order.Approval, Account: order.Account, Marker: order.Marker, PostmasterStart: order.PostmasterStart,
	}, func(result store.CandidateMigrationResult) error {
		return deliver(update.MigrationAnswer{
			MigrationRange: update.MigrationRange{From: update.Schemas(result.Before), To: update.Schemas(result.After), Approval: result.Digest},
			Account:        update.MigrationAccountFingerprint(result.Account), Repaired: result.RepairRows,
			BackendPID: result.BackendPID, PostmasterStart: result.PostmasterStart, Binding: order.Binding,
		})
	})
}
