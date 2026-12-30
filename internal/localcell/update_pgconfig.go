package localcell

import (
	"fmt"
	"path/filepath"
	"slices"
)

const (
	updatePGConfigDir                 = "postgres"
	updatePGSocketDir                 = "socket"
	updatePGSocketRelative            = "../../" + updatePGConfigDir + "/" + updatePGSocketDir
	updatePGMain                      = "postgresql.conf"
	updatePGHBA                       = "pg_hba.conf"
	updatePGRecoveryHBA               = "pg_hba.recovery.conf"
	updatePGIdent                     = "pg_ident.conf"
	updatePGPort                      = 5432
	updatePGSocketName                = ".s.PGSQL.5432"
	updateProofRole                   = "witself_update_proof"
	errUpdatePGProfile     fixedCause = "localcell: update PostgreSQL profile is invalid"
)

// These settings are recorded in the source control data and checked during
// recovery. Lowering them can prevent PostgreSQL from completing startup.
type updatePGSettings struct {
	connections, workers, walSenders, prepared, locks int
}

type updatePGRole uint8

const (
	updatePGBootstrap updatePGRole = iota + 1
	updatePGMigrator
	updatePGProof
)

func updatePGRoleName(role updatePGRole) (string, bool) {
	switch role {
	case updatePGBootstrap:
		name, err := credentialRole(credentialBootstrap)
		return name, err == nil
	case updatePGMigrator:
		return installerMigratorRole, true
	case updatePGProof:
		return updateProofRole, true
	default:
		return "", false
	}
}

type updatePGConfig struct{ main, hba, ident []byte }

func updatePGStartRoles(roles []updatePGRole, recovering bool) bool {
	if recovering {
		return slices.Equal(roles, []updatePGRole{updatePGBootstrap})
	}
	return slices.Contains(roles, updatePGBootstrap)
}

func renderUpdatePGConfig(settings updatePGSettings, roles []updatePGRole) (updatePGConfig, error) {
	if settings.connections < 1 || settings.workers < 0 || settings.walSenders < 0 || settings.prepared < 0 || settings.locks < 10 || len(roles) == 0 {
		return updatePGConfig{}, errUpdatePGProfile
	}
	seen := make(map[updatePGRole]bool, len(roles))
	var hba []byte
	for _, role := range roles {
		name, ok := updatePGRoleName(role)
		if !ok || seen[role] {
			return updatePGConfig{}, errUpdatePGProfile
		}
		seen[role] = true
		hba = append(hba, updatePGAccessLine(name)...)
	}
	main := fmt.Sprintf(`listen_addresses=''
port=%d
unix_socket_directories='%s'
unix_socket_permissions=0700
password_encryption='scram-sha-256'
%srestart_after_crash=off
autovacuum=off
wal_level='replica'
max_replication_slots=0
max_logical_replication_workers=0
reserved_connections=0
superuser_reserved_connections=0
max_connections=%d
max_worker_processes=%d
max_wal_senders=%d
max_prepared_transactions=%d
max_locks_per_transaction=%d
`, updatePGPort, updatePGSocketRelative, drillPrivateSettings, settings.connections, settings.workers, settings.walSenders, settings.prepared, settings.locks)
	return updatePGConfig{main: []byte(main), hba: hba, ident: []byte{}}, nil
}

// PostgreSQL still reads the automatic file from PGDATA when config_file is
// elsewhere. Allow only a file that cannot contribute any setting.
func updatePGAutomaticAllowed(data []byte) bool { return drillOldConfig(data, true) == "" }

func updatePGHBAName(recovering bool) string {
	if recovering {
		return updatePGRecoveryHBA
	}
	return updatePGHBA
}

func updatePGArgs(pgDir, configDir string, recovering bool) []string {
	return []string{
		"-D", pgDir,
		"-c", "data_directory=" + pgDir,
		"-c", "config_file=" + filepath.Join(configDir, updatePGMain),
		"-c", "hba_file=" + filepath.Join(configDir, updatePGHBAName(recovering)),
		"-c", "ident_file=" + filepath.Join(configDir, updatePGIdent),
	}
}

func updatePGAccessLine(role string) string {
	return fmt.Sprintf("local %s %s scram-sha-256\n", localDatabaseName, role)
}
