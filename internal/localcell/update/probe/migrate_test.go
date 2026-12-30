package probe

import (
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

func fixtureMigrationOrder() programOrder {
	order := fixtureProgramOrder()
	order.Binding.Process.Role, order.Binding.Candidate.Role = MigratorRole, migrationLogin
	order.Migration = &update.MigrationRange{From: update.Schemas{Core: 51, Sync: 2}, To: update.Schemas{Core: 51, Sync: 2}, Approval: update.MigrationNone}
	return order
}

func TestMigrationProgramOrder(t *testing.T) {
	order := fixtureMigrationOrder()
	grant := Grant{order.Binding, order.Deadline}
	args, environment, prepared, err := BuildMigrationOrder(grant, order.Hold, order.Connection, *order.Migration, nil)
	if err != nil || len(args) != 1 || args[0] != orderArg || len(environment) != 1 {
		t.Fatal("migration did not use the single restricted word and private order")
	}
	raw, ok := strings.CutPrefix(environment[0], orderEnv+"=")
	decoded, valid := decodeProgramOrder(raw)
	if !ok || !valid || decoded.Migration == nil || *decoded.Migration != *order.Migration || decoded.migrationOrder() != prepared {
		t.Fatal("migration order did not round trip")
	}
	if args, environment, err := BuildProgramOrder(grant, order.Hold, order.Connection, nil); err == nil || args != nil || environment != nil {
		t.Fatal("proof order writer admitted a migrator without an approved range")
	}
	if order.Binding.Candidate.DefaultAccount != prepared.Account || order.Connection.PostmasterStart != prepared.PostmasterStart {
		t.Fatal("private order omitted the account or startup expectation")
	}
	order.Connection.Password = []byte("replacement fixture password")
	if order.migrationOrder() != prepared {
		t.Fatal("grant commitment depends on a password")
	}
}

func TestMigrationProgramOrderRefusals(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*programOrder)
	}{
		{"worker_role", func(o *programOrder) { o.Binding.Process.Role = WorkerRole }},
		{"server_proof_role", func(o *programOrder) { o.Binding.Process.Role = ServerRole }},
		{"foreign_login", func(o *programOrder) { o.Binding.Candidate.Role = "proof_reader" }},
		{"missing_approval", func(o *programOrder) { o.Migration.Approval = "" }},
		{"none_with_different_versions", func(o *programOrder) { o.Migration.To.Sync++ }},
	} {
		t.Run(row.name, func(t *testing.T) {
			order := fixtureMigrationOrder()
			row.change(&order)
			if _, ok := decodeProgramOrder(marshalProgramOrder(t, order)); ok {
				t.Fatal("reader admitted an invalid migration order")
			}
		})
	}
}
