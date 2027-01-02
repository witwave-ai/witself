package probe

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

const (
	// MigratorRole is reserved for the target server.
	MigratorRole   = "migrator"
	migrationLogin = "witself_sync_migrator"
)

type migrationExecutor func(context.Context, *pgx.ConnConfig, update.MigrationOrder, func(update.MigrationAnswer) error) error

// MigrationRequest owns one server-only migration attempt.
type MigrationRequest struct{ run func(migrationExecutor) int }

// Run consumes the attempt. The executor delivers its answer before closing its connections.
func (r *MigrationRequest) Run(execute migrationExecutor) int {
	if r == nil || r.run == nil {
		return 1
	}
	return r.run(execute)
}

// BuildMigrationOrder returns the private launch inputs and grant commitment.
func BuildMigrationOrder(grant Grant, hold time.Time, connection ProgramConnection, migration update.MigrationRange, inherited []string) ([]string, []string, update.MigrationOrder, error) {
	order := programOrder{Version: orderVersion, Binding: grant.Binding, Deadline: grant.Expires.UTC(),
		Hold: hold.UTC(), Connection: connection, Migration: &migration}
	args, environment, err := buildProgramOrder(order, inherited)
	if err != nil {
		return nil, nil, update.MigrationOrder{}, err
	}
	return args, environment, order.migrationOrder(), nil
}

func (o programOrder) migrationOrder() update.MigrationOrder {
	o.Connection.Password = nil
	raw, _ := json.Marshal(o) // The launch order has already been encoded and validated.
	return update.MigrationOrder{MigrationRange: *o.Migration, Account: o.Binding.Candidate.DefaultAccount,
		Marker: string(o.Binding.Candidate.Marker), PostmasterStart: o.Connection.PostmasterStart, Binding: sha256.Sum256(raw)}
}
